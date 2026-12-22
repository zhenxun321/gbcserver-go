import { SELF, env } from "cloudflare:test";
import { describe, expect, it } from "vitest";
import { hashPassword } from "../src/auth/crypto";
import type { Env } from "../src/types";

const typedEnv = env as unknown as Env;

describe("GBC Server Cloudflare Phase 1", () => {
  it("exposes healthz, publicConfig, and blocks direct /admin.html", async () => {
    const healthRes = await SELF.fetch("https://gbc.example.test/healthz");
    expect(healthRes.status).toBe(200);
    const health = (await healthRes.json()) as Record<string, unknown>;
    expect(health.status).toBe("ok");
    expect(health.deploymentMode).toBe("cloudflare-workers");

    const pubRes = await SELF.fetch("https://gbc.example.test/api/publicConfig");
    expect(pubRes.status).toBe(200);
    const pub = (await pubRes.json()) as {
      success: boolean;
      deploymentMode: string;
      mediaMode: string;
      defaultServerId: string;
      servers: { serverId: string }[];
    };
    expect(pub.success).toBe(true);
    expect(pub.deploymentMode).toBe("cloudflare-workers");
    expect(pub.mediaMode).toBe("sqlite-blob");
    expect(pub.defaultServerId).toBe("default");
    expect(pub.servers.some((s) => s.serverId === "default")).toBe(true);

    const directAdmin = await SELF.fetch("https://gbc.example.test/admin.html");
    expect(directAdmin.status).toBe(404);
  });

  it("handles admin setup, PBKDF2 login, multi-server CRUD, token issue, and full GBCPlugin flow", async () => {
    // 1. Admin setup
    const setupRes = await SELF.fetch("https://gbc.example.test/api/admin/setup", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ username: "admin", password: "StrongPassword123!" }),
    });
    expect(setupRes.status).toBe(200);

    // Duplicate setup blocked
    const dupRes = await SELF.fetch("https://gbc.example.test/api/admin/setup", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ username: "admin2", password: "StrongPassword123!" }),
    });
    expect(dupRes.status).toBe(409);

    // Wrong password rejected
    const badLogin = await SELF.fetch("https://gbc.example.test/api/adminLogin", {
      method: "POST",
      headers: { "Content-Type": "application/json", "CF-Connecting-IP": "198.51.100.10" },
      body: JSON.stringify({ username: "admin", password: "WrongPassword!" }),
    });
    expect(badLogin.status).toBe(401);

    // Valid login
    const loginRes = await SELF.fetch("https://gbc.example.test/api/adminLogin", {
      method: "POST",
      headers: { "Content-Type": "application/json", "CF-Connecting-IP": "198.51.100.10" },
      body: JSON.stringify({ username: "admin", password: "StrongPassword123!" }),
    });
    expect(loginRes.status).toBe(200);
    const loginData = (await loginRes.json()) as { success: boolean; session: string };
    expect(loginData.success).toBe(true);
    const adminSession = loginData.session;

    // 2. Register a second server with CIDR restriction
    const srvRes = await SELF.fetch("https://gbc.example.test/api/admin/servers", {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-Admin-Session": adminSession },
      body: JSON.stringify({
        serverId: "survival-1",
        name: "生存一服",
        enabled: true,
        allowedCidrs: "203.0.113.0/24",
      }),
    });
    expect(srvRes.status).toBe(200);

    // 3. Issue plugin token for survival-1
    const tokRes = await SELF.fetch("https://gbc.example.test/api/admin/plugin-tokens", {
      method: "POST",
      headers: { "Content-Type": "application/json", "X-Admin-Session": adminSession },
      body: JSON.stringify({ serverId: "survival-1", scope: "all" }),
    });
    expect(tokRes.status).toBe(200);
    const tokData = (await tokRes.json()) as {
      success: boolean;
      token: { token_id: string; secret: string };
    };
    const pluginSecret = tokData.token.secret;
    const tokenId = tokData.token.token_id;

    // 4. Query param token must be rejected
    const queryTokRes = await SELF.fetch(
      `https://gbc.example.test/plugin-api/handshake?token=${pluginSecret}`,
      { method: "POST" },
    );
    expect(queryTokRes.status).toBe(400);

    // 5. Non-HTTPS rejected
    const httpRes = await SELF.fetch("http://gbc.example.test/plugin-api/handshake", {
      method: "POST",
      headers: {
        Authorization: `Bearer ${pluginSecret}`,
        "CF-Connecting-IP": "203.0.113.5",
      },
    });
    expect(httpRes.status).toBe(403);

    // 6. Non-matching CIDR IP rejected
    const badIpRes = await SELF.fetch("https://gbc.example.test/plugin-api/handshake", {
      method: "POST",
      headers: {
        Authorization: `Bearer ${pluginSecret}`,
        "CF-Connecting-IP": "198.51.100.99",
      },
    });
    expect(badIpRes.status).toBe(403);

    // 7. Valid Handshake
    const hsRes = await SELF.fetch("https://gbc.example.test/plugin-api/handshake", {
      method: "POST",
      headers: {
        Authorization: `Bearer ${pluginSecret}`,
        "Content-Type": "application/json",
        "CF-Connecting-IP": "203.0.113.5",
      },
      body: JSON.stringify({
        serverVersion: "Paper 1.21.4",
        pluginVersion: "1.1.4",
        heartbeatIntervalSeconds: 30,
      }),
    });
    expect(hsRes.status).toBe(200);
    const hsData = (await hsRes.json()) as { ok: boolean; serverId: string; protocol: number };
    expect(hsData).toEqual({ ok: true, serverId: "survival-1", protocol: 2 });

    // 8. Seed user + authorize + check -> join -> heartbeat -> logout
    const store = typedEnv.GBC_STORE.getByName("primary");
    const pwHash = await hashPassword("PlayerPass123!");
    await store.createUser({
      name: "Steve",
      uuid: "069a79f4-44e9-4726-a5be-fca90e38aaf5",
      passwordHash: pwHash,
      email: "steve@example.test",
    });

    const unauthCheck = await SELF.fetch("https://gbc.example.test/plugin-api/check/Steve", {
      method: "POST",
      headers: { Authorization: `Bearer ${pluginSecret}`, "CF-Connecting-IP": "203.0.113.5" },
    });
    expect(unauthCheck.status).toBe(403);

    await store.authorizePlayer("survival-1", "Steve", 300_000);
    const authCheck = await SELF.fetch("https://gbc.example.test/plugin-api/check/Steve", {
      method: "POST",
      headers: { Authorization: `Bearer ${pluginSecret}`, "CF-Connecting-IP": "203.0.113.5" },
    });
    expect(authCheck.status).toBe(200);
    const checkData = (await authCheck.json()) as { allowed: boolean; loginAttemptId: string };
    expect(checkData.allowed).toBe(true);
    expect(checkData.loginAttemptId).toBeTruthy();

    const joinRes = await SELF.fetch("https://gbc.example.test/plugin-api/join/Steve", {
      method: "POST",
      headers: {
        Authorization: `Bearer ${pluginSecret}`,
        "X-Login-Attempt-ID": checkData.loginAttemptId,
        "CF-Connecting-IP": "203.0.113.5",
      },
    });
    expect(joinRes.status).toBe(200);
    expect(await joinRes.json()).toEqual({ ok: true, alreadyOpen: false });

    // Idempotent join replay
    const joinReplay = await SELF.fetch("https://gbc.example.test/plugin-api/join/Steve", {
      method: "POST",
      headers: {
        Authorization: `Bearer ${pluginSecret}`,
        "X-Login-Attempt-ID": checkData.loginAttemptId,
        "CF-Connecting-IP": "203.0.113.5",
      },
    });
    expect(joinReplay.status).toBe(200);
    expect(await joinReplay.json()).toEqual({ ok: true, alreadyOpen: true });

    // Heartbeat with Steve (valid) and Alex (unauthorized)
    const hbRes = await SELF.fetch("https://gbc.example.test/plugin-api/heartbeat", {
      method: "POST",
      headers: {
        Authorization: `Bearer ${pluginSecret}`,
        "Content-Type": "application/json",
        "CF-Connecting-IP": "203.0.113.5",
      },
      body: JSON.stringify({ players: ["Steve", "Alex"], heartbeatIntervalSeconds: 30 }),
    });
    expect(hbRes.status).toBe(200);
    expect(await hbRes.json()).toEqual({ ok: true, rejectedPlayers: ["Alex"] });

    // Check NodeTracker snapshot via admin API
    const nodesRes = await SELF.fetch("https://gbc.example.test/api/admin/plugin-nodes", {
      headers: { "X-Admin-Session": adminSession },
    });
    expect(nodesRes.status).toBe(200);
    const nodesData = (await nodesRes.json()) as {
      nodes: { serverId: string; online: boolean; onlinePlayers: number }[];
    };
    expect(nodesData.nodes[0]?.serverId).toBe("survival-1");
    expect(nodesData.nodes[0]?.online).toBe(true);
    expect(nodesData.nodes[0]?.onlinePlayers).toBe(2);

    // 9. Coupon redemption + idempotency + conflict
    await store.createCoupon({
      code: "WELCOME2026",
      expiresAt: new Date(Date.now() + 3600_000).toISOString(),
      oneTimeUse: true,
      serverId: "survival-1",
      items: [{ itemId: "minecraft:diamond", amount: 5 }],
    });

    const redeem1 = await SELF.fetch("https://gbc.example.test/plugin-api/api", {
      method: "POST",
      headers: {
        Authorization: `Bearer ${pluginSecret}`,
        "Content-Type": "application/json",
        "X-Request-ID": "req-001",
        "CF-Connecting-IP": "203.0.113.5",
      },
      body: JSON.stringify({
        method: "useCoupon",
        username: "Steve",
        code: "WELCOME2026",
        requestId: "req-001",
      }),
    });
    expect(redeem1.status).toBe(200);
    expect(await redeem1.json()).toEqual({
      success: true,
      message: "兑换成功",
      items: [{ itemId: "minecraft:diamond", amount: 5 }],
    });

    // Idempotent replay with same requestId
    const redeemReplay = await SELF.fetch("https://gbc.example.test/plugin-api/api", {
      method: "POST",
      headers: {
        Authorization: `Bearer ${pluginSecret}`,
        "Content-Type": "application/json",
        "X-Request-ID": "req-001",
        "CF-Connecting-IP": "203.0.113.5",
      },
      body: JSON.stringify({
        method: "useCoupon",
        username: "Steve",
        code: "WELCOME2026",
        requestId: "req-001",
      }),
    });
    expect(redeemReplay.status).toBe(200);
    expect(((await redeemReplay.json()) as { success: boolean }).success).toBe(true);

    // Conflict with same requestId + different payload
    const redeemConflict = await SELF.fetch("https://gbc.example.test/plugin-api/api", {
      method: "POST",
      headers: {
        Authorization: `Bearer ${pluginSecret}`,
        "Content-Type": "application/json",
        "X-Request-ID": "req-001",
        "CF-Connecting-IP": "203.0.113.5",
      },
      body: JSON.stringify({
        method: "useCoupon",
        username: "Alex",
        code: "WELCOME2026",
        requestId: "req-001",
      }),
    });
    expect(redeemConflict.status).toBe(409);

    // 10. Item catalog sync
    const syncRes = await SELF.fetch("https://gbc.example.test/plugin-api/items/sync", {
      method: "POST",
      headers: {
        Authorization: `Bearer ${pluginSecret}`,
        "Content-Type": "application/json",
        "CF-Connecting-IP": "203.0.113.5",
      },
      body: JSON.stringify({
        serverVersion: "Paper 1.21.4",
        items: ["diamond", "minecraft:emerald", "DIAMOND"],
      }),
    });
    expect(syncRes.status).toBe(200);
    expect(await syncRes.json()).toEqual({ ok: true, count: 2 });

    // 11. Logout & Token Revocation
    const logoutRes = await SELF.fetch("https://gbc.example.test/plugin-api/logout/Steve", {
      method: "POST",
      headers: { Authorization: `Bearer ${pluginSecret}`, "CF-Connecting-IP": "203.0.113.5" },
    });
    expect(logoutRes.status).toBe(200);
    expect(await logoutRes.json()).toEqual({ ok: true, alreadyClosed: false });

    const revokeRes = await SELF.fetch(`https://gbc.example.test/api/admin/plugin-tokens/${tokenId}`, {
      method: "DELETE",
      headers: { "X-Admin-Session": adminSession },
    });
    expect(revokeRes.status).toBe(200);

    const afterRevoke = await SELF.fetch("https://gbc.example.test/plugin-api/handshake", {
      method: "POST",
      headers: { Authorization: `Bearer ${pluginSecret}`, "CF-Connecting-IP": "203.0.113.5" },
    });
    expect(afterRevoke.status).toBe(401);
  });
});
