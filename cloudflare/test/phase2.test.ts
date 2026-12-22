import { env, SELF } from "cloudflare:test";
import { describe, expect, it } from "vitest";
import { computeTOTPAtStep } from "../src/auth/crypto";
import { sendMail } from "../src/mail/sender";
import type { Env } from "../src/types";

const typedEnv = env as unknown as Env;

// 合法的 1x1 透明 PNG（67 字节）
const TINY_PNG_BASE64 =
  "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkYAAAAAYAAjCB0C8AAAAASUVORK5CYII=";
const TINY_PNG_DATA_URI = `data:image/png;base64,${TINY_PNG_BASE64}`;

async function jsonPost(path: string, body: unknown, headers: Record<string, string> = {}) {
  const res = await SELF.fetch(`https://example.com${path}`, {
    method: "POST",
    headers: { "Content-Type": "application/json", ...headers },
    body: JSON.stringify(body),
  });
  return { status: res.status, headers: res.headers, data: (await res.json()) as Record<string, any> };
}

describe("Cloudflare Workers Phase 2: 全量业务闭环与媒体/发信验证", () => {
  it("完成管理配置、TOTP 绑定/防重放/关闭、玩家签到/排行/商城原子兑换、媒体 BLOB 上传与读取", async () => {
    // 1. 初始化管理员并使用旧前端字段 name/passwd 登录
    const setup = await jsonPost("/api/admin/setup", {
      username: "owner",
      password: "OwnerPassword123!",
    });
    expect(setup.status).toBe(200);
    expect(setup.data.success).toBe(true);

    const adminLogin = await jsonPost("/api/adminLogin", {
      name: "owner",
      passwd: "OwnerPassword123!",
    });
    expect(adminLogin.status).toBe(200);
    expect(adminLogin.data.success).toBe(true);
    const adminSession = adminLogin.data.session as string;
    const adminHeaders = { "X-Admin-Session": adminSession };

    // 2. 管理配置读取与安全校验
    const cfgGet = await jsonPost("/api/admin/config", { action: "get" }, adminHeaders);
    expect(cfgGet.status).toBe(200);
    expect(cfgGet.data.config.deploymentMode).toBe("cloudflare-workers");
    expect(cfgGet.data.config.mediaMode).toBe("sqlite-blob");

    // 禁止通过 /api/admin/config 直接写入 adminTOTPSecret
    const badTotpWrite = await jsonPost(
      "/api/admin/config",
      { action: "update", values: { adminTOTPSecret: "JBSWY3DPEHPK3PXP" } },
      adminHeaders,
    );
    expect(badTotpWrite.status).toBe(400);

    // 3. TOTP 绑定 -> 确认 -> 登录验码 -> 防重放 -> 关闭
    const totpBegin = await jsonPost("/api/admin/totp/begin", {}, adminHeaders);
    expect(totpBegin.status).toBe(200);
    const totpSecret = totpBegin.data.secret as string;
    expect(totpSecret.length).toBeGreaterThan(10);

    const stepNow = Math.floor(Date.now() / 1000 / 30);
    const code1 = (await computeTOTPAtStep(totpSecret, stepNow))!;
    const totpConfirm = await jsonPost("/api/admin/totp/confirm", { code: code1 }, adminHeaders);
    expect(totpConfirm.status).toBe(200);
    expect(totpConfirm.data.enabled).toBe(true);

    // 同一时间步的 TOTP 码不可重放登录
    const replayLogin = await jsonPost("/api/adminLogin", {
      name: "owner",
      passwd: "OwnerPassword123!",
      totp: code1,
    });
    expect(replayLogin.status).toBe(401);

    // 使用相邻时间步（+1）关闭 TOTP
    const code2 = (await computeTOTPAtStep(totpSecret, stepNow + 1))!;
    const totpDisable = await jsonPost(
      "/api/admin/totp/disable",
      { password: "OwnerPassword123!", code: code2 },
      adminHeaders,
    );
    expect(totpDisable.status).toBe(200);
    expect(totpDisable.data.enabled).toBe(false);

    // 4. 管理员创建玩家 -> 玩家 Web 登录 -> 查询信息 -> 每日签到 -> 排行榜
    const createPlayer = await jsonPost(
      "/api/",
      {},
    ).catch(() => null);
    void createPlayer;

    const createRes = await jsonPost(
      "/api",
      { method: "createUser", name: "Alex_MC", passwd: "PlayerPass123", email: "alex@example.com" },
      adminHeaders,
    );
    expect(createRes.data.success).toBe(true);

    const webLogin = await jsonPost("/api/webLogin", {
      username: "Alex_MC",
      password: "PlayerPass123",
    });
    expect(webLogin.status).toBe(200);
    expect(webLogin.data.success).toBe(true);
    const webSession = webLogin.data.session as string;
    const webHeaders = { "X-Web-Session": webSession };

    const sign1 = await jsonPost("/api/sign", {}, webHeaders);
    expect(sign1.data.success).toBe(true);
    expect(sign1.data.pointsAwarded).toBe(15);
    expect(sign1.data.totalPoints).toBe(15);

    const sign2 = await jsonPost("/api/sign", {}, webHeaders);
    expect(sign2.data.success).toBe(false);
    expect(sign2.data.message).toContain("今天已经签到过了");

    const userInfo = await SELF.fetch("https://example.com/api/userInfo", { headers: webHeaders });
    const userInfoJson = (await userInfo.json()) as Record<string, any>;
    expect(userInfoJson.success).toBe(true);
    expect(userInfoJson.points).toBe(15);

    const lbRes = await SELF.fetch("https://example.com/api/leaderboard", { headers: webHeaders });
    const lbJson = (await lbRes.json()) as Record<string, any>;
    expect(lbJson.success).toBe(true);
    expect(lbJson.players[0].name).toBe("Alex_MC");
    expect(lbJson.players[0].points).toBe(15);

    // 5. 头像与商品图片上传（SQLite BLOB 回退模式）及 GET 读取
    const avatarUpload = await jsonPost(
      "/api/uploadAvatar",
      { username: "Alex_MC", avatar: TINY_PNG_DATA_URI },
      webHeaders,
    );
    expect(avatarUpload.status).toBe(200);
    expect(avatarUpload.data.success).toBe(true);
    const avatarUrl = avatarUpload.data.avatarUrl as string;
    expect(avatarUrl.startsWith("/avatars/")).toBe(true);

    const avatarGet = await SELF.fetch(`https://example.com${avatarUrl}`);
    expect(avatarGet.status).toBe(200);
    expect(avatarGet.headers.get("Content-Type")).toBe("image/png");
    expect(avatarGet.headers.get("Cache-Control")).toContain("immutable");

    const itemImgUpload = await jsonPost(
      "/api/uploadItemImage",
      { image: TINY_PNG_DATA_URI },
      adminHeaders,
    );
    expect(itemImgUpload.status).toBe(200);
    const itemImageUrl = itemImgUpload.data.imageUrl as string;
    expect(itemImageUrl.startsWith("/items/")).toBe(true);

    const itemImgGet = await SELF.fetch(`https://example.com${itemImageUrl}`);
    expect(itemImgGet.status).toBe(200);
    expect(itemImgGet.headers.get("Content-Type")).toBe("image/png");

    // 6. 商城添加商品 -> 玩家原子兑换 -> 库存耗尽拦截 -> 插件核销该兑换码
    const addShop = await jsonPost(
      "/api",
      {
        method: "addShopItem",
        name: "钻石礼包",
        itemId: "minecraft:diamond",
        amount: 3,
        points: 10,
        stock: 1,
        image: itemImageUrl,
        description: "限时 1 份",
      },
      adminHeaders,
    );
    expect(addShop.data.success).toBe(true);
    const shopItemId = addShop.data.item.id as string;

    const buy1 = await jsonPost(
      "/api",
      { method: "purchaseItem", username: "Alex_MC", itemId: shopItemId },
      webHeaders,
    );
    expect(buy1.data.success).toBe(true);
    const purchasedCoupon = buy1.data.coupon as string;
    expect(purchasedCoupon).toHaveLength(10);

    // 再次购买应提示售罄
    const buy2 = await jsonPost(
      "/api",
      { method: "purchaseItem", username: "Alex_MC", itemId: shopItemId },
      webHeaders,
    );
    expect(buy2.data.success).toBe(false);
    expect(buy2.data.message).toBe("商品已售罄");

    // 签发插件 Token 并核销该商城兑换码
    const tokenRes = await jsonPost(
      "/api/admin/plugin-tokens",
      { serverId: "default", scope: "all" },
      adminHeaders,
    );
    const pluginSecret = tokenRes.data.token.secret as string;
    const redeemRes = await jsonPost(
      "/plugin-api/api",
      { method: "useCoupon", code: purchasedCoupon, username: "Alex_MC", requestId: "req-phase2-001" },
      { Authorization: `Bearer ${pluginSecret}`, "X-Request-ID": "req-phase2-001" },
    );
    expect(redeemRes.status).toBe(200);
    expect(redeemRes.data.success).toBe(true);
    expect(redeemRes.data.items).toEqual([{ itemId: "minecraft:diamond", amount: 3 }]);

    // 7. 封禁用户应立即吊销 Web 会话，删除用户应清理旧头像 BLOB
    const banRes = await jsonPost("/api", { method: "banUser", name: "Alex_MC" }, adminHeaders);
    expect(banRes.data.success).toBe(true);

    const afterBanInfo = await SELF.fetch("https://example.com/api/userInfo", { headers: webHeaders });
    expect(afterBanInfo.status).toBe(401);

    const delRes = await jsonPost("/api", { method: "deleteUser", name: "Alex_MC" }, adminHeaders);
    expect(delRes.data.success).toBe(true);

    const deletedAvatar = await SELF.fetch(`https://example.com${avatarUrl}`);
    expect(deletedAvatar.status).toBe(404);

    // 8. 邮件模板预览、前端兼容路由二次校验 & 维护任务清理
    const preview = await jsonPost("/api/admin/mail/preview", { scene: "register", username: "Steve" }, adminHeaders);
    expect(preview.status).toBe(200);
    expect(preview.data.success).toBe(true);
    expect(preview.data.text).toContain("Steve");

    const tokenListPost = await jsonPost("/api/admin/plugin-tokens", { action: "list" }, adminHeaders);
    expect(tokenListPost.status).toBe(200);
    expect(Array.isArray(tokenListPost.data.tokens)).toBe(true);
    expect(tokenListPost.data.tokens.length).toBeGreaterThanOrEqual(1);

    const tokenId = tokenListPost.data.tokens[0].token_id as string;
    const revokePost = await jsonPost(`/api/admin/plugin-tokens/${encodeURIComponent(tokenId)}`, {}, adminHeaders);
    expect(revokePost.status).toBe(200);
    expect(revokePost.data.success).toBe(true);

    const statusRes = await jsonPost("/api/serverStatus", {});
    expect(statusRes.status).toBe(200);
    expect(statusRes.data.success).toBe(true);
    expect(statusRes.data.disabled).toBe(true);

    const backupsRes = await jsonPost("/api/admin/backups/list", {}, adminHeaders);
    expect(backupsRes.status).toBe(200);
    expect(backupsRes.data.unsupportedInCloudflare).toBe(true);

    const store = typedEnv.GBC_STORE.getByName("primary");
    const maint = await store.runMaintenance(Date.now() + 3600 * 1000);
    expect(maint.prunedMemory).toBeGreaterThanOrEqual(0);
  });

  it("HTTP 邮件模块支持 Resend 与通用 Webhook 并正确传递载荷", async () => {
    const calls: Array<{ url: string; init: RequestInit }> = [];
    const mockFetch: typeof fetch = async (input, init) => {
      calls.push({ url: String(input), init: init || {} });
      return new Response(JSON.stringify({ id: "msg_test_123" }), { status: 200 });
    };

    const resendRes = await sendMail(
      {
        provider: "resend",
        enabled: true,
        fromName: "TestMC",
        fromAddress: "noreply@example.com",
        apiKey: "re_test_key",
        webhookUrl: "",
        webhookSecret: "",
        templatesJson: "",
      },
      { to: "player@example.com", scene: "register", username: "Notch", code: "888999", ttlMinutes: 10 },
      mockFetch,
    );
    expect(resendRes.ok).toBe(true);
    expect(resendRes.messageId).toBe("msg_test_123");
    expect(calls[0]?.url).toBe("https://api.resend.com/emails");

    const webhookRes = await sendMail(
      {
        provider: "webhook",
        enabled: true,
        fromName: "TestMC",
        fromAddress: "noreply@example.com",
        apiKey: "",
        webhookUrl: "https://hooks.example.com/mail",
        webhookSecret: "wh_secret",
        templatesJson: "",
      },
      { to: "player@example.com", scene: "reset", username: "Notch", code: "112233", ttlMinutes: 10 },
      mockFetch,
    );
    expect(webhookRes.ok).toBe(true);
    expect(calls[1]?.url).toBe("https://hooks.example.com/mail");
  });
});
