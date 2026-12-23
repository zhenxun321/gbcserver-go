import type { Hono } from "hono";
import {
  base64ToBytes,
  decodeBase32,
  encodeBase32,
  generateTOTPSecret,
  hashPassword,
  matchingTOTPCounter,
  randomHex,
  randomToken,
  sha256Hex,
  timingSafeEqual,
  verifyPassword,
} from "../auth/crypto";
import { renderMailTemplate, sendMail, type MailScene } from "../mail/sender";
import { detectImageFormat, putMedia } from "../media/store";
import {
  BACKUP_AVATARS_PREFIX,
  BACKUP_DATA_ENTRY,
  BACKUP_FORMAT_VERSION,
  BACKUP_MANIFEST_ENTRY,
  BACKUP_SHOP_IMAGES_PREFIX,
  buildZipArchive,
  parseBackupArchive,
  type BackupManifest,
  type BackupZipEntryInput,
} from "../backup/archive";
import type { Env } from "../types";
import {
  getClientIp,
  getStore,
  paramString,
  requireAdminSession,
  isValidCloudflareDeployHookURL,
  isValidGitBranchName,
  isValidGitHubRepoSlug,
  validateAdminConfigEntry,
} from "./helpers";

export function registerAdminRoutes(app: Hono<{ Bindings: Env }>): void {
  // 管理员状态检查
  app.on(["GET", "POST"], "/api/admin/status", async (c) => {
    const store = getStore(c.env);
    const sessionToken = c.req.header("X-Admin-Session")?.trim() || undefined;
    const status = await store.getAdminStatus(sessionToken);
    return c.json(status);
  });

  // 首次管理员初始化（支持可选 ADMIN_SETUP_TOKEN 保护）
  app.post("/api/admin/setup", async (c) => {
    let body: { username?: string; password?: string; totpSecret?: string; setupToken?: string };
    try {
      body = await c.req.json();
    } catch {
      return c.json({ success: false, message: "请求格式无效" }, 400);
    }

    const requiredSetupToken = c.env.ADMIN_SETUP_TOKEN?.trim();
    if (requiredSetupToken) {
      const provided = (c.req.header("X-Setup-Token") || body.setupToken || "").trim();
      const enc = new TextEncoder();
      if (!provided || !timingSafeEqual(enc.encode(provided), enc.encode(requiredSetupToken))) {
        return c.json({ success: false, message: "缺少或无效的初始化令牌（ADMIN_SETUP_TOKEN）" }, 403);
      }
    }

    const username = (body.username || "").trim();
    const password = body.password || "";
    const totpSecret = (body.totpSecret || "").trim();
    const passwordBytes = new TextEncoder().encode(password).length;
    if (!username || passwordBytes < 8 || passwordBytes > 72) {
      return c.json({ success: false, message: "账户和密码不能为空，密码必须为 8-72 字节" }, 400);
    }
    if (totpSecret && !decodeBase32(totpSecret)) {
      return c.json({ success: false, message: "TOTP 密钥格式无效" }, 400);
    }

    const passwordHash = await hashPassword(password);
    const store = getStore(c.env);
    const res = await store.setupAdmin(username, passwordHash, totpSecret || undefined);
    return c.json({ success: res.ok, message: res.message }, res.status as 200 | 409);
  });

  // 管理员登录（兼容旧前端 name/passwd/totp 与新字段 username/password/totpCode）
  app.post("/api/adminLogin", async (c) => {
    const store = getStore(c.env);
    const clientIp = getClientIp(c.req.raw);
    const throttle = await store.checkAdminLoginThrottle(clientIp);
    if (throttle.locked) {
      c.header("Retry-After", String(throttle.retryAfterSec));
      return c.json({ success: false, message: "登录失败次数过多，请稍后再试" }, 429);
    }

    let body: {
      username?: string;
      password?: string;
      totpCode?: string;
      name?: string;
      passwd?: string;
      totp?: string;
    };
    try {
      body = await c.req.json();
    } catch {
      return c.json({ success: false, message: "请求格式无效" }, 400);
    }

    const authInfo = await store.getAdminAuthInfo();
    if (!authInfo.initialized) {
      return c.json({ success: false, message: "管理员尚未初始化" }, 400);
    }

    const username = (body.username ?? body.name ?? "").trim();
    const password = body.password ?? body.passwd ?? "";
    const passwordCheck = await verifyPassword(password, authInfo.passwordHash);
    if (passwordCheck.legacyBcrypt) {
      return c.json(
        { success: false, message: "检测到旧版 bcrypt 密码哈希，请先重置密码以适配 Cloudflare Workers" },
        400,
      );
    }

    if (username !== authInfo.username || !passwordCheck.ok) {
      const fail = await store.recordAdminLoginFailure(clientIp);
      if (fail.locked) {
        c.header("Retry-After", String(fail.retryAfterSec));
        return c.json({ success: false, message: "登录失败次数过多，请稍后再试" }, 429);
      }
      return c.json({ success: false, message: "用户名或密码错误" }, 401);
    }

    if (authInfo.totpSecret) {
      const totpCode = (body.totpCode ?? body.totp ?? "").trim();
      if (!totpCode) {
        return c.json({ success: false, totpRequired: true, message: "请输入 TOTP 验证码" }, 401);
      }
      const step = await matchingTOTPCounter(totpCode, authInfo.totpSecret);
      if (step === null) {
        await store.recordAdminLoginFailure(clientIp);
        return c.json({ success: false, totpRequired: true, message: "二步验证码无效" }, 401);
      }
      const secretHash = await sha256Hex(authInfo.totpSecret);
      const consumed = await store.consumeTotpStep(secretHash, step);
      if (!consumed) {
        await store.recordAdminLoginFailure(clientIp);
        return c.json({ success: false, totpRequired: true, message: "二步验证码已使用，请等待下一次刷新" }, 401);
      }
    }

    await store.resetAdminLoginFailure(clientIp);
    const session = await store.createAdminSession(authInfo.username);
    return c.json({
      success: true,
      session: session.session,
      expiresAt: session.expiresAt,
      username: authInfo.username,
      message: "管理员登录成功",
    });
  });

  // 管理员配置读取与更新（兼容 GET / PUT / POST {action:"get"|"update", values, currentPassword, currentTotpCode}）
  app.on(["GET", "POST", "PUT"], "/api/admin/config", async (c) => {
    const guard = await requireAdminSession(c.req.raw, c.env);
    if (!guard.ok) return guard.response;
    const store = getStore(c.env);

    let isUpdate = false;
    let input: Record<string, string> = {};
    let currentPassword = "";
    let currentTotpCode = "";

    if (c.req.method === "PUT" || c.req.method === "POST") {
      const raw = (await c.req.text().catch(() => "")).trim();
      if (raw && raw !== "{}") {
        let parsed: Record<string, unknown>;
        try {
          parsed = JSON.parse(raw) as Record<string, unknown>;
        } catch {
          return c.json({ success: false, message: "请求格式无效" }, 400);
        }
        const action = paramString(parsed.action).trim().toLowerCase();
        if (action === "get") {
          isUpdate = false;
        } else if (action === "update") {
          isUpdate = true;
          const values = (parsed.values && typeof parsed.values === "object" ? parsed.values : {}) as Record<
            string,
            unknown
          >;
          for (const [k, v] of Object.entries(values)) {
            input[k] = paramString(v);
          }
          currentPassword = paramString(parsed.currentPassword);
          currentTotpCode = paramString(parsed.currentTotpCode);
        } else {
          isUpdate = true;
          for (const [k, v] of Object.entries(parsed)) {
            input[k] = paramString(v);
          }
        }
      }
    }

    let reloadRequired = false;
    if (isUpdate) {
      if ("currentPassword" in input) {
        if (!currentPassword) currentPassword = input.currentPassword || "";
        delete input.currentPassword;
      }
      if ("currentTotpCode" in input) {
        if (!currentTotpCode) currentTotpCode = input.currentTotpCode || "";
        delete input.currentTotpCode;
      }
      if ("adminTOTPSecret" in input) {
        return c.json({ success: false, message: "请通过双重验证专用接口修改 TOTP 配置" }, 400);
      }
      if ("adminPasswordHash" in input) {
        return c.json({ success: false, message: "不能直接写入管理员密码哈希" }, 400);
      }

      const authInfo = await store.getAdminAuthInfo();
      const changingPassword = Boolean(input.adminPassword);
      const changingUsername =
        "adminUsername" in input && input.adminUsername!.trim() !== authInfo.username.trim();
      const credentialChange = changingPassword || changingUsername;

      if (credentialChange) {
        if (!currentPassword) {
          return c.json({ success: false, message: "修改管理员账户或密码需要验证当前管理员密码" }, 401);
        }
        const pwdCheck = await verifyPassword(currentPassword, authInfo.passwordHash);
        if (!pwdCheck.ok) {
          return c.json({ success: false, message: "当前管理员密码错误" }, 401);
        }
        if (authInfo.totpSecret) {
          const step = await matchingTOTPCounter(currentTotpCode, authInfo.totpSecret);
          if (step === null) {
            return c.json({ success: false, message: "已启用双重验证，当前 TOTP 验证码缺失或错误" }, 401);
          }
          const secretHash = await sha256Hex(authInfo.totpSecret);
          const ok = await store.consumeTotpStep(secretHash, step);
          if (!ok) {
            return c.json({ success: false, message: "已启用双重验证，当前 TOTP 验证码缺失或错误" }, 401);
          }
        }
      }

      const updates: Record<string, string> = {};
      for (const [key, value] of Object.entries(input)) {
        if (key === "adminPassword") {
          if (!value) continue;
          const bytes = new TextEncoder().encode(value).length;
          if (bytes < 8 || bytes > 72) {
            return c.json({ success: false, message: "管理员密码必须为 8-72 字节" }, 400);
          }
          updates.adminPasswordHash = await hashPassword(value);
          continue;
        }
        const validated = validateAdminConfigEntry(key, value);
        if (!validated.ok) {
          return c.json({ success: false, message: validated.error }, 400);
        }
        updates[key] = validated.value;
        if (key === "serverID") {
          updates.defaultServerId = validated.value;
        }
      }

      if (Object.keys(updates).length > 0) {
        await store.updateAdminConfig(updates, guard.sessionToken, credentialChange);
        reloadRequired = true;
      }
    }

    const config = await store.getAdminConfigSnapshot();
    return c.json({
      success: true,
      config,
      reloadRequired,
      updatedAt: Date.now(),
    });
  });

  // TOTP 绑定流程：开始
  app.post("/api/admin/totp/begin", async (c) => {
    const guard = await requireAdminSession(c.req.raw, c.env);
    if (!guard.ok) return guard.response;
    c.header("Cache-Control", "no-store");

    let body: { currentCode?: string; secret?: string } = {};
    try {
      body = (await c.req.json()) as { currentCode?: string; secret?: string };
    } catch {
      body = {};
    }

    const store = getStore(c.env);
    const authInfo = await store.getAdminAuthInfo();
    if (authInfo.totpSecret) {
      const step = await matchingTOTPCounter(body.currentCode || "", authInfo.totpSecret);
      if (step === null) {
        return c.json({ success: false, message: "当前验证码错误" }, 401);
      }
      const secretHash = await sha256Hex(authInfo.totpSecret);
      const consumed = await store.consumeTotpStep(secretHash, step);
      if (!consumed) {
        return c.json({ success: false, message: "当前验证码错误" }, 401);
      }
    }

    let secret = "";
    if (body.secret && body.secret.trim()) {
      const decoded = decodeBase32(body.secret.trim());
      if (!decoded) {
        return c.json({ success: false, message: "TOTP 密钥格式无效" }, 400);
      }
      secret = encodeBase32(decoded);
    } else {
      secret = generateTOTPSecret(20);
    }

    const { expiresAtSec } = await store.beginAdminTotpEnrollment(
      guard.sessionToken,
      secret,
      authInfo.totpSecret,
    );
    const label = encodeURIComponent(`Gbcserver-Go:${authInfo.username}`);
    const otpauthURI = `otpauth://totp/${label}?secret=${secret}&issuer=Gbcserver-Go&algorithm=SHA1&digits=6&period=30`;

    return c.json({
      success: true,
      secret,
      otpauthURI,
      expiresAt: expiresAtSec,
    });
  });

  // TOTP 绑定流程：确认
  app.post("/api/admin/totp/confirm", async (c) => {
    const guard = await requireAdminSession(c.req.raw, c.env);
    if (!guard.ok) return guard.response;
    c.header("Cache-Control", "no-store");

    let body: { code?: string };
    try {
      body = await c.req.json();
    } catch {
      return c.json({ success: false, message: "请求格式无效" }, 400);
    }

    const store = getStore(c.env);
    const enrollment = await store.getAdminTotpEnrollment(guard.sessionToken);
    if (!enrollment) {
      return c.json({ success: false, message: "双重验证绑定已过期，请重新生成密钥" }, 409);
    }
    const authInfo = await store.getAdminAuthInfo();
    if (authInfo.totpSecret !== enrollment.currentSecret) {
      return c.json({ success: false, message: "双重验证状态已变化，请重新生成密钥" }, 409);
    }

    const step = await matchingTOTPCounter(body.code || "", enrollment.secret);
    if (step === null) {
      return c.json({ success: false, message: "验证码错误" }, 401);
    }
    const secretHash = await sha256Hex(enrollment.secret);
    const consumed = await store.consumeTotpStep(secretHash, step);
    if (!consumed) {
      return c.json({ success: false, message: "验证码错误" }, 401);
    }

    await store.commitAdminTotpSecret(guard.sessionToken, enrollment.secret);
    return c.json({ success: true, enabled: true, message: "双重验证已启用" });
  });

  // TOTP 绑定流程：关闭
  app.post("/api/admin/totp/disable", async (c) => {
    const guard = await requireAdminSession(c.req.raw, c.env);
    if (!guard.ok) return guard.response;
    c.header("Cache-Control", "no-store");

    let body: { password?: string; code?: string };
    try {
      body = await c.req.json();
    } catch {
      return c.json({ success: false, message: "请求格式无效" }, 400);
    }

    const store = getStore(c.env);
    const authInfo = await store.getAdminAuthInfo();
    if (!authInfo.totpSecret) {
      return c.json({ success: false, message: "双重验证尚未启用" }, 409);
    }

    const pwdOk = await verifyPassword(body.password || "", authInfo.passwordHash);
    const step = await matchingTOTPCounter(body.code || "", authInfo.totpSecret);
    if (!pwdOk.ok || step === null) {
      return c.json({ success: false, message: "管理员密码或当前验证码错误" }, 401);
    }
    const secretHash = await sha256Hex(authInfo.totpSecret);
    const consumed = await store.consumeTotpStep(secretHash, step);
    if (!consumed) {
      return c.json({ success: false, message: "管理员密码或当前验证码错误" }, 401);
    }

    await store.commitAdminTotpSecret(guard.sessionToken, "");
    return c.json({ success: true, enabled: false, message: "双重验证已关闭" });
  });

  // 邮件模板预览
  app.post("/api/admin/mail/preview", async (c) => {
    const guard = await requireAdminSession(c.req.raw, c.env);
    if (!guard.ok) return guard.response;
    let body: { scene?: string; username?: string; code?: string } = {};
    try {
      body = await c.req.json();
    } catch {
      body = {};
    }
    const scene: MailScene =
      body.scene === "register" || body.scene === "reset" || body.scene === "test" ? body.scene : "register";
    const mailConfig = await getStore(c.env).getMailConfig();
    const rendered = renderMailTemplate(
      scene,
      { username: body.username || "Steve", code: body.code || "123456", ttlMinutes: 10, siteName: mailConfig.fromName },
      mailConfig.templatesJson,
    );
    return c.json({ success: true, scene, ...rendered });
  });

  // 邮件通道测试发送（仅在最外层无状态 Worker 中发信）
  app.post("/api/admin/mail/test", async (c) => {
    const guard = await requireAdminSession(c.req.raw, c.env);
    if (!guard.ok) return guard.response;
    let body: { to?: string; scene?: string };
    try {
      body = await c.req.json();
    } catch {
      return c.json({ success: false, message: "请求格式无效" }, 400);
    }
    const to = (body.to || "").trim();
    if (!/^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(to)) {
      return c.json({ success: false, message: "收件人邮箱格式不正确" }, 400);
    }
    const scene: MailScene =
      body.scene === "register" || body.scene === "reset" || body.scene === "test" ? body.scene : "test";
    const mailConfig = await getStore(c.env).getMailConfig();
    const res = await sendMail(mailConfig, { to, scene, username: "AdminTest", code: "654321", ttlMinutes: 10 });
    if (!res.ok) {
      return c.json({ success: false, provider: res.provider, message: res.error || "测试邮件发送失败" }, 400);
    }
    return c.json({ success: true, provider: res.provider, messageId: res.messageId, message: "测试邮件已发送" });
  });

  // 安全锁定查看与清理
  app.on(["GET", "POST"], "/api/admin/security/lockouts", async (c) => {
    const guard = await requireAdminSession(c.req.raw, c.env);
    if (!guard.ok) return guard.response;
    const store = getStore(c.env);
    if (c.req.method === "POST") {
      const raw = (await c.req.text().catch(() => "")).trim();
      if (raw && raw !== "{}") {
        try {
          const parsed = JSON.parse(raw) as { action?: string; scope?: string; key?: string };
          if (parsed.action === "clear") {
            const res = await store.clearSecurityLockouts(parsed.scope, parsed.key);
            return c.json({ ...res, message: `已清理 ${res.cleared} 条锁定记录` });
          }
        } catch {
          return c.json({ success: false, message: "请求格式无效" }, 400);
        }
      }
    }
    return c.json(await store.getSecurityLockouts());
  });

  // 多服管理（支持 GET + POST action: list/create/update/delete/configSnippet）
  app.get("/api/admin/servers", async (c) => {
    const guard = await requireAdminSession(c.req.raw, c.env);
    if (!guard.ok) return guard.response;
    const servers = await getStore(c.env).listServers(false);
    return c.json({ success: true, servers });
  });

  app.post("/api/admin/servers", async (c) => {
    const guard = await requireAdminSession(c.req.raw, c.env);
    if (!guard.ok) return guard.response;
    let body: {
      action?: string;
      serverId?: string;
      name?: string;
      description?: string;
      enabled?: boolean;
      sortOrder?: number;
      allowedCidrs?: string;
      isDefault?: boolean;
    };
    try {
      body = await c.req.json();
    } catch {
      return c.json({ success: false, message: "请求格式无效" }, 400);
    }
    const store = getStore(c.env);
    const action = (body.action || "").trim().toLowerCase();
    if (action === "list") {
      return c.json({ success: true, servers: await store.listServers(false) });
    }
    if (action === "delete") {
      const res = await store.deleteServer(body.serverId || "");
      return c.json({ success: res.ok, message: res.message }, res.ok ? 200 : 400);
    }
    if (action === "configsnippet") {
      const routing = await store.getRoutingConfig();
      const origin = new URL(c.req.url).origin;
      const sid = (body.serverId || "default").trim();
      const snippet = [
        `# GBCPlugin config.yml (Cloudflare Workers Public HTTPS)`,
        `api_base_url: "${origin}${routing.pluginPublicPath}"`,
        `server_id: "${sid}"`,
        `token: "<请在此填入签发的插件 Token>"`,
      ].join("\n");
      return c.json({ success: true, serverId: sid, snippet });
    }

    const res = await store.upsertServer({
      serverId: body.serverId || "",
      name: body.name || "",
      description: body.description,
      enabled: body.enabled,
      sortOrder: body.sortOrder,
      allowedCidrs: body.allowedCidrs,
    });
    if (!res.ok) return c.json({ success: false, message: res.error }, 400);
    if (body.isDefault && res.server) {
      await store.updateAdminConfig({ defaultServerId: res.server.serverId });
    }
    return c.json({ success: true, server: res.server });
  });

  app.post("/api/admin/servers/:serverId", async (c) => {
    const guard = await requireAdminSession(c.req.raw, c.env);
    if (!guard.ok) return guard.response;
    const serverId = c.req.param("serverId");
    let body: {
      action?: string;
      name?: string;
      description?: string;
      enabled?: boolean;
      sortOrder?: number;
      allowedCidrs?: string;
      isDefault?: boolean;
      setDefault?: boolean;
    };
    try {
      body = await c.req.json();
    } catch {
      return c.json({ success: false, message: "请求格式无效" }, 400);
    }
    const store = getStore(c.env);
    if ((body.action || "").trim().toLowerCase() === "delete") {
      const del = await store.deleteServer(serverId);
      return c.json({ success: del.ok, message: del.message }, del.ok ? 200 : 400);
    }
    const existingList = await store.listServers(false);
    const existing = existingList.find((s) => s.serverId === serverId);
    const res = await store.upsertServer({
      serverId,
      name: body.name ?? existing?.name ?? serverId,
      description: body.description ?? existing?.description,
      enabled: body.enabled ?? existing?.enabled,
      sortOrder: body.sortOrder ?? existing?.sortOrder,
      allowedCidrs: body.allowedCidrs ?? existing?.allowedCidrs,
    });
    if (!res.ok) return c.json({ success: false, message: res.error }, 400);
    if ((body.isDefault || body.setDefault) && res.server) {
      await store.updateAdminConfig({ defaultServerId: res.server.serverId });
    }
    return c.json({ success: true, server: res.server });
  });

  // 插件 Token 管理（兼容旧前端 POST {action:"list"} 与 POST /:tokenId 吊销）
  app.get("/api/admin/plugin-tokens", async (c) => {
    const guard = await requireAdminSession(c.req.raw, c.env);
    if (!guard.ok) return guard.response;
    const tokens = await getStore(c.env).listPluginTokens();
    return c.json({ success: true, tokens });
  });

  app.post("/api/admin/plugin-tokens", async (c) => {
    const guard = await requireAdminSession(c.req.raw, c.env);
    if (!guard.ok) return guard.response;
    let body: {
      action?: string;
      serverId?: string;
      server_id?: string;
      scope?: string;
      expiresAt?: string | number | null;
    };
    try {
      body = await c.req.json();
    } catch {
      return c.json({ success: false, message: "请求格式无效" }, 400);
    }
    const store = getStore(c.env);
    if ((body.action || "").trim().toLowerCase() === "list") {
      const tokens = await store.listPluginTokens();
      const nodes = await store.getPluginNodes();
      return c.json({ success: true, tokens, nodes });
    }
    const serverId = (body.serverId || body.server_id || "").trim();
    const scope = (body.scope || "all").trim();
    let expiresAtMs: number | null = null;
    if (body.expiresAt !== undefined && body.expiresAt !== null && body.expiresAt !== "") {
      const parsed = typeof body.expiresAt === "number" ? body.expiresAt : Date.parse(String(body.expiresAt));
      if (!Number.isFinite(parsed)) {
        return c.json({ success: false, message: "expiresAt 格式无效" }, 400);
      }
      expiresAtMs = parsed;
    }
    const secret = randomToken(32);
    const tokenHash = await sha256Hex(secret);
    const res = await store.issuePluginToken(serverId, scope, tokenHash, secret, expiresAtMs);
    if (!res.ok) return c.json({ success: false, message: res.error }, 400);
    return c.json({ success: true, token: res.token });
  });

  app.on(["DELETE", "POST"], "/api/admin/plugin-tokens/:tokenId", async (c) => {
    const guard = await requireAdminSession(c.req.raw, c.env);
    if (!guard.ok) return guard.response;
    await getStore(c.env).revokePluginToken(c.req.param("tokenId"));
    return c.json({ success: true, message: "令牌已吊销" });
  });

  // Cloudflare Workers 托管模式下的本地运维接口优雅降级（避免旧版 admin.html 解析 HTML 404 报错）
  app.on(["GET", "POST"], "/api/admin/backups/list", async (c) => {
    const guard = await requireAdminSession(c.req.raw, c.env);
    if (!guard.ok) return guard.response;
    return c.json({
      success: true,
      enabled: false,
      items: [],
      backups: [],
      unsupportedInCloudflare: true,
      supportsPortableBackup: true,
      message: "Cloudflare Workers Durable Objects SQLite 由平台自动持久化；支持随时导出完整跨端备份 ZIP 或导入 gbcserver-go v1.1.5+ 备份包",
    });
  });

  // 导出完整跨端备份 ZIP（包含 manifest.json + data.json + avatars/* + shop_images/*，可直接导入 Go 版 v1.1.5+）
  app.on(["GET", "POST"], "/api/admin/backups/export", async (c) => {
    const guard = await requireAdminSession(c.req.raw, c.env);
    if (!guard.ok) return guard.response;
    const store = getStore(c.env);
    const appVersion = c.env.APP_VERSION || "1.1.5-cf.1";
    const snapshot = await store.exportPortableBackupData(appVersion);
    const now = new Date();
    const encoder = new TextEncoder();

    const entries: BackupZipEntryInput[] = [
      {
        name: BACKUP_DATA_ENTRY,
        data: encoder.encode(JSON.stringify(snapshot, null, 2) + "\n"),
        modTime: now,
      },
    ];

    let avatarCount = 0;
    let shopItemCount = 0;

    if (c.env.MEDIA_BUCKET) {
      const avatarList = await c.env.MEDIA_BUCKET.list({ prefix: "avatars/" });
      for (const obj of avatarList.objects) {
        const body = await c.env.MEDIA_BUCKET.get(obj.key);
        if (!body) continue;
        const name = obj.key.slice("avatars/".length);
        if (!name || name.includes("/")) continue;
        entries.push({
          name: `${BACKUP_AVATARS_PREFIX}${name}`,
          data: new Uint8Array(await body.arrayBuffer()),
          modTime: obj.uploaded ?? now,
        });
        avatarCount++;
      }
      const itemList = await c.env.MEDIA_BUCKET.list({ prefix: "items/" });
      for (const obj of itemList.objects) {
        const body = await c.env.MEDIA_BUCKET.get(obj.key);
        if (!body) continue;
        const name = obj.key.slice("items/".length);
        if (!name || name.includes("/")) continue;
        entries.push({
          name: `${BACKUP_SHOP_IMAGES_PREFIX}${name}`,
          data: new Uint8Array(await body.arrayBuffer()),
          modTime: obj.uploaded ?? now,
        });
        shopItemCount++;
      }
    } else {
      const avatarBlobs = await store.listMediaBlobsByPrefix("avatars/");
      for (const blob of avatarBlobs) {
        const name = blob.key.slice("avatars/".length);
        if (!name || name.includes("/")) continue;
        entries.push({
          name: `${BACKUP_AVATARS_PREFIX}${name}`,
          data: blob.data,
          modTime: now,
        });
        avatarCount++;
      }
      const itemBlobs = await store.listMediaBlobsByPrefix("items/");
      for (const blob of itemBlobs) {
        const name = blob.key.slice("items/".length);
        if (!name || name.includes("/")) continue;
        entries.push({
          name: `${BACKUP_SHOP_IMAGES_PREFIX}${name}`,
          data: blob.data,
          modTime: now,
        });
        shopItemCount++;
      }
    }

    const manifest: BackupManifest = {
      formatVersion: BACKUP_FORMAT_VERSION,
      appVersion,
      schemaVersion: snapshot.schemaVersion,
      createdAt: now.getTime(),
      includesMedia: true,
      includesPortableData: true,
      avatarCount,
      shopItemCount,
    };
    entries.push({
      name: BACKUP_MANIFEST_ENTRY,
      data: encoder.encode(JSON.stringify(manifest, null, 2) + "\n"),
      modTime: now,
    });

    const zipBytes = buildZipArchive(entries);
    const stamp = now.toISOString().replace(/[-:]/g, "").replace(/\..+$/, "").replace("T", "-");
    const filename = `gbcserver-cf-backup-${stamp}.zip`;
    return new Response(zipBytes, {
      status: 200,
      headers: {
        "Content-Type": "application/zip",
        "Content-Disposition": `attachment; filename="${filename}"`,
        "Content-Length": String(zipBytes.byteLength),
        "Cache-Control": "no-store",
      },
    });
  });

  // 导入跨端备份（兼容 Go v1.1.5+ 完整 ZIP、CF 完整 ZIP 或裸 data.json）
  app.post("/api/admin/backups/import", async (c) => {
    const guard = await requireAdminSession(c.req.raw, c.env);
    if (!guard.ok) return guard.response;
    const store = getStore(c.env);

    const contentType = c.req.header("content-type") || "";
    let fileBytes: Uint8Array | null = null;
    if (contentType.includes("multipart/form-data")) {
      const form = await c.req.formData();
      const uploaded = form.get("file");
      if (!uploaded || typeof uploaded === "string") {
        return c.json({ success: false, message: "请选择要导入的备份文件（.zip 或 .json）" }, 400);
      }
      fileBytes = new Uint8Array(await (uploaded as File).arrayBuffer());
    } else if (contentType.includes("application/zip") || contentType.includes("application/octet-stream")) {
      fileBytes = new Uint8Array(await c.req.arrayBuffer());
    } else {
      const text = await c.req.text();
      if (!text.trim()) {
        return c.json({ success: false, message: "导入内容不能为空" }, 400);
      }
      fileBytes = new TextEncoder().encode(text);
    }

    let parsed;
    try {
      parsed = await parseBackupArchive(fileBytes);
    } catch (err) {
      return c.json({ success: false, message: err instanceof Error ? err.message : "备份解析失败" }, 400);
    }

    const result = await store.importPortableBackupData(parsed.portableData);

    let restoredAvatars = 0;
    let restoredShopImages = 0;
    for (const av of parsed.avatars) {
      const detected = detectImageFormat(av.data);
      const putRes = await putMedia(
        c.env,
        store,
        "avatar",
        av.filename,
        detected?.contentType || "application/octet-stream",
        av.data,
      );
      if (putRes.ok) restoredAvatars++;
    }
    for (const item of parsed.shopImages) {
      const detected = detectImageFormat(item.data);
      const putRes = await putMedia(
        c.env,
        store,
        "item",
        item.filename,
        detected?.contentType || "application/octet-stream",
        item.data,
      );
      if (putRes.ok) restoredShopImages++;
    }

    return c.json({
      success: true,
      reloading: false,
      importedTables: result.importedTables,
      avatarCount: restoredAvatars,
      shopItemCount: restoredShopImages,
      sourceSchema: parsed.portableData.schemaVersion || parsed.manifest?.schemaVersion || "",
      message: "跨端数据备份已成功导入 Cloudflare Workers；会话已刷新，请使用备份中的管理员账号重新登录。",
    });
  });

  app.on(["GET", "POST"], "/api/admin/backups/:action", async (c) => {
    const guard = await requireAdminSession(c.req.raw, c.env);
    if (!guard.ok) return guard.response;
    return c.json({
      success: false,
      unsupportedInCloudflare: true,
      supportsPortableBackup: true,
      message: "Cloudflare Workers 云端托管模式不支持本地磁盘备份列表操作，请使用「导出完整备份」或「导入/恢复备份」",
    });
  });

  app.on(["GET", "POST"], "/api/admin/update", async (c) => {
    const guard = await requireAdminSession(c.req.raw, c.env);
    if (!guard.ok) return guard.response;
    const store = getStore(c.env);
    let action = "status";
    if (c.req.method === "POST") {
      try {
        const body = (await c.req.json()) as { action?: string };
        if (typeof body?.action === "string" && body.action.trim()) {
          action = body.action.trim().toLowerCase();
        }
      } catch {
        // 忽略空请求体
      }
    }

    const currentVersion = (c.env.APP_VERSION || "1.1.5-cf.3").replace(/^v/i, "");
    const updCfg = await store.getCloudflareUpdateConfig();
    const hasDeployHook = Boolean(updCfg.deployHookURL && isValidCloudflareDeployHookURL(updCfg.deployHookURL));
    const hasGithubSync = Boolean(
      updCfg.githubRepo &&
        isValidGitHubRepoSlug(updCfg.githubRepo) &&
        isValidGitBranchName(updCfg.githubBranch || "cloudflare") &&
        updCfg.githubToken,
    );
    const canSelfUpdate = hasDeployHook || hasGithubSync;
    const updateChannelLabel =
      hasGithubSync && hasDeployHook
        ? `GitHub 上游同步 (${updCfg.githubRepo}) + Cloudflare Deploy Hook`
        : hasGithubSync
          ? `GitHub 上游同步 (${updCfg.githubRepo})`
          : hasDeployHook
            ? "Cloudflare Workers Deploy Hook"
            : "";

    if (action === "apply") {
      if (!canSelfUpdate) {
        return c.json(
          {
            success: false,
            message: "尚未配置更新通道。请填写「GitHub 同步仓库 + Token」（从上游 GitHub 拉取更新）或「Cloudflare Deploy Hook URL」（触发 Cloudflare 重新部署），保存后再试。",
          },
          400,
        );
      }

      const steps: string[] = [];

      if (hasGithubSync) {
        const ghHeaders = {
          Authorization: `Bearer ${updCfg.githubToken}`,
          Accept: "application/vnd.github+json",
          "Content-Type": "application/json",
          "User-Agent": `gbcserver-cloudflare/${currentVersion}`,
          "X-GitHub-Api-Version": "2022-11-28",
        };
        const branch = updCfg.githubBranch || "cloudflare";
        try {
          // 1) 优先调用 GitHub Fork 上游同步 API（适用于 Fork 仓库）
          const mergeResp = await fetch(`https://api.github.com/repos/${updCfg.githubRepo}/merge-upstream`, {
            method: "POST",
            headers: ghHeaders,
            body: JSON.stringify({ branch }),
          });
          if (mergeResp.ok) {
            const mergeData = (await mergeResp.json().catch(() => ({}))) as { message?: string };
            steps.push(`GitHub 上游同步完成（${mergeData.message || branch}）`);
          } else if (mergeResp.status === 404 || mergeResp.status === 422) {
            // 2) 非 Fork 仓库（如 Deploy to Cloudflare 创建的独立副本）：回退触发 sync-cloudflare.yml workflow
            const dispatchResp = await fetch(
              `https://api.github.com/repos/${updCfg.githubRepo}/actions/workflows/sync-cloudflare.yml/dispatches`,
              {
                method: "POST",
                headers: ghHeaders,
                body: JSON.stringify({
                  ref: branch,
                  inputs: {
                    upstream_repo: "zhenxun321/gbcserver-go",
                    upstream_branch: "cloudflare",
                  },
                }),
              },
            );
            if (dispatchResp.ok || dispatchResp.status === 204) {
              steps.push(`已触发 GitHub Actions 从上游拉取 ${branch} 分支`);
            } else {
              const errDetail = (await dispatchResp.text()).slice(0, 200);
              return c.json(
                {
                  success: false,
                  message: `GitHub 拉取上游更新失败（HTTP ${dispatchResp.status}；请确认 Token 具备 Contents & Actions 写权限）${errDetail ? `: ${errDetail}` : ""}`,
                },
                502,
              );
            }
          } else {
            const errDetail = (await mergeResp.text()).slice(0, 200);
            return c.json(
              {
                success: false,
                message: `GitHub merge-upstream 失败（HTTP ${mergeResp.status}）${errDetail ? `: ${errDetail}` : ""}`,
              },
              502,
            );
          }
        } catch (err) {
          return c.json(
            {
              success: false,
              message: `连接 GitHub API 失败: ${err instanceof Error ? err.message : "网络错误"}`,
            },
            502,
          );
        }
      }

      if (hasDeployHook) {
        try {
          const hookResp = await fetch(updCfg.deployHookURL, {
            method: "POST",
            redirect: "error",
            headers: {
              "User-Agent": `gbcserver-cloudflare/${currentVersion}`,
            },
          });
          if (!hookResp.ok) {
            const detail = (await hookResp.text()).slice(0, 200);
            return c.json(
              {
                success: false,
                message: `触发 Cloudflare Deploy Hook 失败（HTTP ${hookResp.status}）${detail ? `: ${detail}` : ""}`,
              },
              502,
            );
          }
          steps.push("已触发 Cloudflare Workers Builds 重新部署");
        } catch (err) {
          return c.json(
            {
              success: false,
              message: `请求 Cloudflare Deploy Hook 失败: ${err instanceof Error ? err.message : "网络错误"}`,
            },
            502,
          );
        }
      }

      const msg = `${steps.join("；")}，通常 1–2 分钟后自动生效。`;
      return c.json({
        success: true,
        message: msg,
        update: {
          currentVersion,
          latestVersion: "",
          latestTag: "",
          hasUpdate: false,
          canSelfUpdate: true,
          assetName: updateChannelLabel,
          releaseUrl: "https://github.com/zhenxun321/gbcserver-go/tree/cloudflare",
          checkedAt: Date.now(),
          updating: true,
          updateMessage: msg,
          deploymentMode: "cloudflare-workers",
        },
      });
    }

    let latestVersion = "";
    let latestTag = "";
    let releaseUrl = "https://github.com/zhenxun321/gbcserver-go/tree/cloudflare";
    let releaseNotes = "";
    let hasUpdate = false;
    let checkError = "";

    try {
      const pkgRes = await fetch(
        "https://raw.githubusercontent.com/zhenxun321/gbcserver-go/cloudflare/package.json",
        {
          headers: {
            "User-Agent": `gbcserver-cloudflare/${currentVersion}`,
            Accept: "application/json",
          },
        },
      );
      if (pkgRes.ok) {
        const pkg = (await pkgRes.json()) as { version?: string };
        if (typeof pkg.version === "string" && pkg.version.trim()) {
          latestVersion = pkg.version.trim().replace(/^v/i, "");
          latestTag = `v${latestVersion}`;
        }
      }
    } catch {
      // 回退到 Releases API
    }

    if (!latestVersion) {
      try {
        const res = await fetch("https://api.github.com/repos/zhenxun321/gbcserver-go/releases/latest", {
          headers: {
            "User-Agent": `gbcserver-cloudflare/${currentVersion}`,
            Accept: "application/vnd.github+json",
          },
        });
        if (res.ok) {
          const data = (await res.json()) as { tag_name?: string; html_url?: string; body?: string };
          latestVersion = String(data.tag_name || "").replace(/^v/i, "");
          latestTag = latestVersion ? `v${latestVersion}` : "";
          if (data.html_url) releaseUrl = String(data.html_url);
          releaseNotes = String(data.body || "");
        }
      } catch (err) {
        checkError = err instanceof Error ? err.message : "无法连接 GitHub";
      }
    }

    if (latestVersion && compareCloudflareVersions(latestVersion, currentVersion) > 0) {
      hasUpdate = true;
    }

    const message = hasUpdate
      ? canSelfUpdate
        ? `检测到新版本 ${latestTag}，可点击「手动拉取更新」通过 ${updateChannelLabel} 更新部署`
        : `检测到新版本 ${latestTag}；配置 GitHub 同步或 Cloudflare Deploy Hook 后可在后台一键拉取更新`
      : canSelfUpdate
        ? `当前已是最新版本（v${currentVersion}），可随时通过 ${updateChannelLabel} 手动拉取更新`
        : `当前已是最新版本（v${currentVersion}）；配置 GitHub 同步或 Cloudflare Deploy Hook 后可一键拉取更新`;

    return c.json({
      success: true,
      currentVersion,
      latestVersion,
      releaseURL: releaseUrl,
      releaseNotes,
      updateAvailable: hasUpdate,
      canSelfUpdate,
      message,
      update: {
        enabled: true,
        currentVersion,
        latestVersion,
        latestTag,
        hasUpdate,
        canSelfUpdate,
        assetName: updateChannelLabel,
        releaseUrl,
        checkedAt: Date.now(),
        updating: false,
        error: checkError || undefined,
        deploymentMode: "cloudflare-workers",
      },
    });
  });

  app.on(["GET", "POST"], "/api/admin/control", async (c) => {
    const guard = await requireAdminSession(c.req.raw, c.env);
    if (!guard.ok) return guard.response;
    return c.json({
      success: false,
      unsupportedInCloudflare: true,
      message: "Cloudflare Workers 为 Serverless 托管运行，无需手动重启或停止进程",
    });
  });

  app.post("/api/admin/alert/webhook/test", async (c) => {
    const guard = await requireAdminSession(c.req.raw, c.env);
    if (!guard.ok) return guard.response;
    return c.json({
      success: false,
      unsupportedInCloudflare: true,
      message: "Cloudflare Workers 版默认关闭服务器探活告警",
    });
  });

  // 实时插件节点状态快照
  app.get("/api/admin/plugin-nodes", async (c) => {
    const guard = await requireAdminSession(c.req.raw, c.env);
    if (!guard.ok) return guard.response;
    const nodes = await getStore(c.env).getPluginNodes();
    return c.json({ success: true, nodes });
  });

  // Minecraft 物品库管理
  app.get("/api/admin/minecraft-items", async (c) => {
    const guard = await requireAdminSession(c.req.raw, c.env);
    if (!guard.ok) return guard.response;
    const serverId = c.req.query("serverId") || "";
    return c.json(await getStore(c.env).listMinecraftItems(serverId));
  });

  app.post("/api/admin/minecraft-items/sync", async (c) => {
    const guard = await requireAdminSession(c.req.raw, c.env);
    if (!guard.ok) return guard.response;
    let body: { serverId?: string; items?: string[]; sourceDetail?: string } = {};
    try {
      body = await c.req.json();
    } catch {
      return c.json({ success: false, message: "请求格式无效" }, 400);
    }
    const res = await getStore(c.env).pluginSyncItems(
      (body.serverId || "default").trim(),
      body.sourceDetail || "admin-manual",
      Array.isArray(body.items) ? body.items : [],
    );
    return c.json({ success: res.ok, count: res.count, message: res.error || "物品库同步成功" }, res.ok ? 200 : 400);
  });

  app.post("/api/admin/minecraft-items/custom", async (c) => {
    const guard = await requireAdminSession(c.req.raw, c.env);
    if (!guard.ok) return guard.response;
    let body: { action?: string; itemId?: string };
    try {
      body = await c.req.json();
    } catch {
      return c.json({ success: false, message: "请求格式无效" }, 400);
    }
    const action = body.action === "delete" ? "delete" : "add";
    return c.json(await getStore(c.env).manageCustomMinecraftItem(action, body.itemId || ""));
  });

  // 商品图片上传（支持 multipart/form-data 与 JSON Data URI -> R2 或 SQLite media_blobs）
  app.post("/api/uploadItemImage", async (c) => {
    const guard = await requireAdminSession(c.req.raw, c.env);
    if (!guard.ok) return guard.response;

    let bytes: Uint8Array | null = null;
    const contentType = (c.req.header("Content-Type") || "").toLowerCase();

    if (contentType.includes("multipart/form-data")) {
      const form = await c.req.formData().catch(() => null);
      const file = form?.get("file") ?? form?.get("image");
      if (file && typeof file !== "string" && "arrayBuffer" in file) {
        bytes = new Uint8Array(await (file as Blob).arrayBuffer());
      }
    } else {
      let body: { image?: string };
      try {
        body = await c.req.json();
      } catch {
        return c.json({ success: false, message: "请求格式无效" }, 400);
      }
      const raw = (body.image || "").trim();
      const match = /^data:image\/(png|jpe?g|webp);base64,([A-Za-z0-9+/=\s]+)$/i.exec(raw);
      if (!match) {
        return c.json({ success: false, message: "图片必须是 PNG、JPEG 或 WebP 的 Base64 数据" }, 400);
      }
      try {
        bytes = base64ToBytes(match[2]!);
      } catch {
        return c.json({ success: false, message: "图片 Base64 解码失败" }, 400);
      }
    }

    if (!bytes || bytes.byteLength === 0) {
      return c.json({ success: false, message: "未收到有效的图片文件" }, 400);
    }

    const fmt = detectImageFormat(bytes);
    if (!fmt) {
      return c.json({ success: false, message: "仅支持 PNG、JPEG 或 WebP 格式图片" }, 400);
    }

    const filename = `item_${Date.now()}_${randomHex(4)}${fmt.ext}`;
    const saved = await putMedia(c.env, getStore(c.env), "item", filename, fmt.contentType, bytes);
    if (!saved.ok) {
      return c.json({ success: false, message: saved.error || "商品图片上传失败" }, 400);
    }

    return c.json({
      success: true,
      imageUrl: `/items/${filename}`,
      mediaMode: saved.mode,
      message: "商品图片上传成功",
    });
  });
}

function compareSemverSimple(a: string, b: string): number {
  const pa = a.split(/[^0-9]+/).filter(Boolean).map((n) => parseInt(n, 10));
  const pb = b.split(/[^0-9]+/).filter(Boolean).map((n) => parseInt(n, 10));
  const len = Math.max(pa.length, pb.length);
  for (let i = 0; i < len; i++) {
    const va = pa[i] ?? 0;
    const vb = pb[i] ?? 0;
    if (va !== vb) return va > vb ? 1 : -1;
  }
  return 0;
}

export function compareCloudflareVersions(a: string, b: string): number {
  const parse = (raw: string) => {
    const cleaned = raw.trim().replace(/^v/i, "");
    const [corePart = "", cfPart = ""] = cleaned.split(/-cf\./i);
    const core = corePart.split(".").map((n) => parseInt(n, 10) || 0);
    const cf = cfPart ? parseInt(cfPart, 10) || 0 : 0;
    return { core: [core[0] ?? 0, core[1] ?? 0, core[2] ?? 0] as const, cf };
  };
  const va = parse(a);
  const vb = parse(b);
  for (let i = 0; i < 3; i++) {
    if (va.core[i] !== vb.core[i]) return va.core[i]! > vb.core[i]! ? 1 : -1;
  }
  if (va.cf !== vb.cf) return va.cf > vb.cf ? 1 : -1;
  return 0;
}
