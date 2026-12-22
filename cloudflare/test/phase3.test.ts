import { SELF } from "cloudflare:test";
import { describe, expect, it } from "vitest";

async function jsonPost(
  path: string,
  body: Record<string, unknown>,
  headers: Record<string, string> = {}
): Promise<{ status: number; data: Record<string, any> }> {
  const resp = await SELF.fetch(`https://example.com${path}`, {
    method: "POST",
    headers: {
      "Content-Type": "application/json",
      ...headers,
    },
    body: JSON.stringify(body),
  });
  const data = (await resp.json()) as Record<string, any>;
  return { status: resp.status, data };
}

describe("Phase 3: Static Assets, Admin Path Isolation & Cloudflare HTTP Mail UI Config", () => {
  it("redirects / to /login.html, blocks /admin.html & /embed.go, supports custom adminPath & HTTP mail config round-trip", async () => {
    // 1. Root path redirects 302 to /login.html (parity with Go server.go)
    const rootResp = await SELF.fetch("https://example.com/", { redirect: "manual" });
    expect(rootResp.status).toBe(302);
    expect(rootResp.headers.get("Location")).toBe("/login.html");

    const loginResp = await SELF.fetch("https://example.com/login.html");
    expect(loginResp.status).toBe(200);
    const loginHtml = await loginResp.text();
    expect(loginHtml.length).toBeGreaterThan(100);

    // 2. Direct /admin.html, /admin-config.js and /embed.go must be blocked (404)
    expect((await SELF.fetch("https://example.com/admin.html")).status).toBe(404);
    expect((await SELF.fetch("https://example.com/admin-config.js")).status).toBe(404);
    expect((await SELF.fetch("https://example.com/embed.go")).status).toBe(404);

    // 3. /admin redirects to /admin/, which serves admin.html + /admin/admin-config.js
    const adminRedirect = await SELF.fetch("https://example.com/admin", { redirect: "manual" });
    expect(adminRedirect.status).toBe(302);
    expect(adminRedirect.headers.get("Location")).toBe("/admin/");

    const adminPageResp = await SELF.fetch("https://example.com/admin/");
    expect(adminPageResp.status).toBe(200);
    const adminHtml = await adminPageResp.text();
    expect(adminHtml).toContain('id="cf-hosting-banner"');
    expect(adminHtml).toContain('id="mailProvider"');
    expect(adminHtml).toContain('id="mailApiKey"');
    expect(adminHtml).toContain('id="mailWebhookUrl"');

    const adminJsResp = await SELF.fetch("https://example.com/admin/admin-config.js");
    expect(adminJsResp.status).toBe(200);
    expect(await adminJsResp.text()).toContain("applyDeploymentModeUI");

    // 4. Initialize admin & login
    const init = await jsonPost("/api/admin/setup", {
      username: "admin",
      password: "Password123!",
    });
    expect(init.status).toBe(200);
    expect(init.data.success).toBe(true);
    const login = await jsonPost("/api/adminLogin", {
      name: "admin",
      passwd: "Password123!",
    });
    expect(login.status).toBe(200);
    expect(login.data.success).toBe(true);
    const adminSession = login.data.session as string;
    expect(adminSession).toBeTruthy();

    // 5. Admin status exposes deploymentMode, mediaMode, and quota
    const status = await jsonPost(
      "/api/admin/status",
      {},
      { "X-Admin-Session": adminSession }
    );
    expect(status.status).toBe(200);
    expect(status.data.deploymentMode).toBe("cloudflare-workers");
    expect(status.data.mediaMode).toBe("sqlite-blob");
    expect(status.data.quota?.freeRequestLimit).toBe(100000);

    // 6. Update custom adminPath + Cloudflare HTTP mail settings
    const updateCfg = await jsonPost(
      "/api/admin/config",
      {
        action: "update",
        values: {
          adminPath: "/secret-panel",
          mailEnabled: "true",
          mailProvider: "resend",
          mailApiKey: "re_test_secret_12345",
          mailWebhookUrl: "https://mailer.example.com/send",
          mailWebhookSecret: "hook_secret_67890",
          mailFromName: "GBC Server",
          mailFromAddress: "noreply@example.com",
        },
      },
      { "X-Admin-Session": adminSession }
    );
    expect(updateCfg.status).toBe(200);
    expect(updateCfg.data.success).toBe(true);
    expect(updateCfg.data.config.deploymentMode).toBe("cloudflare-workers");
    expect(updateCfg.data.config.mailProvider).toBe("resend");
    expect(updateCfg.data.config.mailApiKeyConfigured).toBe(true);
    expect(updateCfg.data.config.mailWebhookSecretConfigured).toBe(true);
    // Secrets must never be echoed back in plaintext
    expect(updateCfg.data.config.mailApiKey).toBeUndefined();
    expect(updateCfg.data.config.mailWebhookSecret).toBeUndefined();

    // 7. Old /admin & /admin/ now return 404, new /secret-panel/ returns 200
    expect((await SELF.fetch("https://example.com/admin", { redirect: "manual" })).status).toBe(404);
    expect((await SELF.fetch("https://example.com/admin/")).status).toBe(404);

    const newAdminRedirect = await SELF.fetch("https://example.com/secret-panel", { redirect: "manual" });
    expect(newAdminRedirect.status).toBe(302);
    expect(newAdminRedirect.headers.get("Location")).toBe("/secret-panel/");

    const newAdminResp = await SELF.fetch("https://example.com/secret-panel/");
    expect(newAdminResp.status).toBe(200);
    expect(await newAdminResp.text()).toContain('id="cf-hosting-banner"');
    expect((await SELF.fetch("https://example.com/secret-panel/admin-config.js")).status).toBe(200);
  });
});
