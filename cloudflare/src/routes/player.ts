import type { Hono } from "hono";
import { base64ToBytes, hashPassword, randomHex, verifyPassword } from "../auth/crypto";
import { sendMail } from "../mail/sender";
import { cleanupPlayerAvatars, deleteMedia, detectImageFormat, playerAvatarPrefix, putMedia } from "../media/store";
import type { Env } from "../types";
import {
  getClientIp,
  getStore,
  paramString,
  parseLegacyParams,
  requireWebSession,
  resolveMinecraftUuid,
} from "./helpers";

const NO_SPACE_KEYS = ["method", "name", "username", "session", "code", "token", "itemId", "id"];

export function registerPlayerRoutes(app: Hono<{ Bindings: Env }>): void {
  // 玩家 Web 门户登录
  app.post("/api/webLogin", async (c) => {
    const params = await parseLegacyParams(c.req.raw);
    const username = paramString(params.username || params.name).trim();
    const password = paramString(params.password || params.passwd);
    if (!username || !password) {
      return c.json({ success: false, message: "用户名和密码不能为空" }, 400);
    }

    const store = getStore(c.env);
    const clientIp = getClientIp(c.req.raw);
    const throttle = await store.checkWebLoginThrottle(clientIp, username);
    if (throttle.locked) {
      c.header("Retry-After", String(throttle.retryAfterSec));
      return c.json(
        { success: false, message: `登录尝试次数过多，请在 ${throttle.retryAfterSec} 秒后再试` },
        429,
      );
    }

    const flags = await store.getLoginSecurityFlags();
    const user = await store.getUserAuthByName(username);

    const recordFailure = async (defaultMessage: string) => {
      const fail = await store.recordWebLoginFailure(clientIp, username);
      if (fail.locked) {
        c.header("Retry-After", String(fail.retryAfterSec));
        return c.json(
          { success: false, message: `登录尝试次数过多，请在 ${fail.retryAfterSec} 秒后再试` },
          429,
        );
      }
      return c.json({ success: false, message: defaultMessage }, 200);
    };

    if (!user) {
      return recordFailure(flags.hideLoginUserEnumeration ? "用户名或密码错误" : "用户不存在");
    }

    const check = await verifyPassword(password, user.passwordHash);
    if (check.legacyBcrypt) {
      return c.json({
        success: false,
        message: "检测到旧版密码格式，请通过忘记密码或联系管理员重置密码",
      });
    }
    if (!check.ok) {
      return recordFailure(flags.hideLoginUserEnumeration ? "用户名或密码错误" : "密码错误");
    }
    if (user.status === "banned") {
      return c.json({ success: false, message: "账号已被封禁" });
    }
    if (user.status === "inactive") {
      return c.json({ success: false, message: "账号未激活" });
    }

    await store.clearWebLoginFailures(clientIp, username);
    const session = await store.createWebSession(user.id, user.name);
    return c.json({
      success: true,
      session: session.session,
      username: session.username,
      message: "登录成功",
    });
  });

  // 玩家退出登录
  app.post("/api/webLogout", async (c) => {
    const params = await parseLegacyParams(c.req.raw);
    const token = c.req.header("X-Web-Session")?.trim() || paramString(params.session).trim();
    if (token) {
      await getStore(c.env).revokeWebSession(token);
    }
    return c.json({ success: true, message: "已退出登录" });
  });

  // 玩家信息查询
  app.on(["GET", "POST"], "/api/userInfo", async (c) => {
    const params = await parseLegacyParams(c.req.raw);
    const guard = await requireWebSession(c.req.raw, c.env, paramString(params.session));
    if (!guard.ok) return guard.response;

    const requested = paramString(params.username).trim();
    if (requested && requested.toLowerCase() !== guard.username.toLowerCase()) {
      return c.json({ success: false, message: "会话无效或已过期，请重新登录" }, 401);
    }

    const info = await getStore(c.env).getUserInfo(guard.username);
    if (!info) {
      return c.json({ success: false, message: "用户不存在" }, 200);
    }
    return c.json(info);
  });

  // 每日签到
  app.post("/api/sign", async (c) => {
    const params = await parseLegacyParams(c.req.raw);
    const guard = await requireWebSession(c.req.raw, c.env, paramString(params.session));
    if (!guard.ok) return guard.response;

    const requested = paramString(params.username).trim();
    if (requested && requested.toLowerCase() !== guard.username.toLowerCase()) {
      return c.json({ success: false, message: "会话无效或已过期，请重新登录" }, 401);
    }
    const result = await getStore(c.env).performSignIn(guard.userId);
    return c.json(result);
  });

  // 签到历史
  app.on(["GET", "POST"], "/api/signHistory", async (c) => {
    const params = await parseLegacyParams(c.req.raw);
    const guard = await requireWebSession(c.req.raw, c.env, paramString(params.session));
    if (!guard.ok) return guard.response;

    const requested = paramString(params.username).trim();
    if (requested && requested.toLowerCase() !== guard.username.toLowerCase()) {
      return c.json({ success: false, message: "会话无效或已过期，请重新登录" }, 401);
    }
    const result = await getStore(c.env).getSignHistory(guard.userId, guard.username);
    return c.json(result);
  });

  // 积分排行榜（玩家或管理员会话均可访问）
  app.on(["GET", "POST"], "/api/leaderboard", async (c) => {
    const store = getStore(c.env);
    const adminToken = c.req.header("X-Admin-Session")?.trim() || "";
    const webToken = c.req.header("X-Web-Session")?.trim() || "";
    let allowed = false;
    if (adminToken) {
      const check = await store.validateAdminSession(adminToken);
      if (check.valid) allowed = true;
    }
    if (!allowed && webToken) {
      const check = await store.validateWebSession(webToken);
      if (check.valid) allowed = true;
    }
    if (!allowed) {
      return c.json({ success: false, message: "会话无效或已过期，请重新登录" }, 401);
    }
    const payload = await store.getLeaderboard();
    return c.json(payload);
  });

  // 玩家上传头像（支持 PNG/JPEG Base64 Data URI 或 multipart/form-data -> R2 或 SQLite media_blobs；单玩家仅保留一个头像）
  app.post("/api/uploadAvatar", async (c) => {
    const contentType = (c.req.header("content-type") || "").toLowerCase();
    const saveAvatarForUser = async (username: string, bytes: Uint8Array) => {
      const fmt = detectImageFormat(bytes);
      if (!fmt || (fmt.contentType !== "image/png" && fmt.contentType !== "image/jpeg")) {
        return c.json({ success: false, message: "仅支持标准 PNG/JPG/JPEG 头像图片" }, 400);
      }
      const store = getStore(c.env);
      const prefix = await playerAvatarPrefix(username);
      const filename = `${prefix}${Date.now()}_${randomHex(4)}${fmt.ext}`;
      const saved = await putMedia(c.env, store, "avatar", filename, fmt.contentType, bytes);
      if (!saved.ok) {
        return c.json({ success: false, message: saved.error || "头像上传失败" }, 400);
      }
      const origin = new URL(c.req.url).origin;
      try {
        const updated = await store.updateUserAvatar(username, filename);
        await cleanupPlayerAvatars(c.env, store, username, filename, updated.oldAvatar, origin);
      } catch {
        await deleteMedia(c.env, store, "avatar", filename, origin);
        return c.json({ success: false, message: "头像上传失败" }, 500);
      }
      return c.json({
        success: true,
        avatarUrl: `/avatars/${filename}`,
        mediaMode: saved.mode,
        message: "头像上传成功",
      });
    };

    if (contentType.includes("multipart/form-data")) {
      let form: FormData;
      try {
        form = await c.req.formData();
      } catch {
        return c.json({ success: false, message: "头像数据不合法或过大" }, 400);
      }
      const requested = paramString(form.get("username")).trim();
      const sessionParam = paramString(form.get("session")).trim();
      const guard = await requireWebSession(c.req.raw, c.env, sessionParam);
      if (!guard.ok) return guard.response;
      if (requested && requested.toLowerCase() !== guard.username.toLowerCase()) {
        return c.json({ success: false, message: "会话无效或已过期，请重新登录" }, 401);
      }
      const fileEntry = form.get("file") ?? form.get("avatar");
      if (!fileEntry || typeof fileEntry === "string") {
        return c.json({ success: false, message: "请选择头像图片文件" }, 400);
      }
      const bytes = new Uint8Array(await (fileEntry as File).arrayBuffer());
      return saveAvatarForUser(guard.username, bytes);
    }

    let body: { username?: string; avatar?: string; session?: string };
    try {
      body = await c.req.json();
    } catch {
      return c.json({ success: false, message: "请求格式无效" }, 400);
    }
    const guard = await requireWebSession(c.req.raw, c.env, body.session);
    if (!guard.ok) return guard.response;

    const requested = (body.username || "").trim();
    if (requested && requested.toLowerCase() !== guard.username.toLowerCase()) {
      return c.json({ success: false, message: "会话无效或已过期，请重新登录" }, 401);
    }
    const rawAvatar = (body.avatar || "").trim();
    const match = /^data:image\/(png|jpe?g);base64,([A-Za-z0-9+/=\s]+)$/i.exec(rawAvatar);
    if (!match) {
      return c.json({ success: false, message: "仅支持 PNG/JPG/JPEG 格式的 Base64 头像数据" }, 400);
    }
    let bytes: Uint8Array;
    try {
      bytes = base64ToBytes(match[2]!);
    } catch {
      return c.json({ success: false, message: "头像 Base64 解码失败" }, 400);
    }
    return saveAvatarForUser(guard.username, bytes);
  });

  // 服务器状态页接口（Workers 版默认关闭外部探活，返回干净 JSON 供前端展示）
  app.on(["GET", "POST"], "/api/serverStatus", async (c) => {
    return c.json({
      success: true,
      enabled: false,
      disabled: true,
      servers: [],
      message: "Cloudflare Workers 版默认关闭服务器状态探活",
    });
  });

  // 商城列表独立路径（与 /api?method=getShopItems 一致）
  app.on(["GET", "POST"], "/api/shop/items", async (c) => {
    const store = getStore(c.env);
    const adminToken = c.req.header("X-Admin-Session")?.trim() || "";
    const isAdmin = adminToken ? (await store.validateAdminSession(adminToken)).valid : false;
    c.header("Cache-Control", "no-store, no-cache, must-revalidate");
    return c.json(await store.getShopItems(isAdmin));
  });

  // 兼容旧版 /api 总调度入口（覆盖前端所有玩家端与管理端 method）
  app.on(["GET", "POST"], "/api", async (c) => {
    const params = await parseLegacyParams(c.req.raw);
    const method = paramString(params.method).trim();
    if (!method) {
      return c.text("缺少 method 参数", 400);
    }
    if ("uuid" in params || "loginTime" in params || "onlineTime" in params) {
      return c.json({ success: false, message: "禁止传入受保护参数" }, 400);
    }
    for (const k of NO_SPACE_KEYS) {
      const val = paramString(params[k]);
      if (val && /\s/.test(val)) {
        return c.json({ success: false, message: `参数 ${k} 不能包含空白字符` }, 400);
      }
    }

    const store = getStore(c.env);

    // 1. 公开/玩家方法
    if (method === "getShopItems") {
      const adminToken = c.req.header("X-Admin-Session")?.trim() || "";
      const isAdmin = adminToken ? (await store.validateAdminSession(adminToken)).valid : false;
      c.header("Cache-Control", "no-store, no-cache, must-revalidate");
      return c.json(await store.getShopItems(isAdmin));
    }

    if (method === "useCoupon") {
      return c.json({ success: false, message: "兑换接口需要独立令牌，请使用游戏内插件通道" }, 401);
    }

    // 授权进入 MC 服务器（纯文本返回兼容旧前端）
    if (method === "login") {
      const name = paramString(params.name || params.username).trim();
      const passwd = paramString(params.passwd || params.password);
      const serverId = paramString(params.serverId).trim() || undefined;
      if (!name || !passwd) {
        return c.text("用户名和密码不能为空", 400);
      }
      const user = await store.getUserAuthByName(name);
      if (!user) return c.text("用户不存在", 200);
      const check = await verifyPassword(passwd, user.passwordHash);
      if (!check.ok) return c.text("密码错误", 200);
      if (user.status === "banned") return c.text("账号已被封禁", 200);
      if (user.status === "inactive") return c.text("账号未激活", 200);
      const auth = await store.authorizePlayer(serverId || "default", user.name, 120_000);
      if (!auth.ok) return c.text(auth.error || "授权失败", 200);
      return c.text("登录成功，请在2分钟内进入服务器", 200);
    }

    // 退出 MC 服务器授权状态
    if (method === "logout") {
      const name = paramString(params.name || params.username).trim();
      if (!name) return c.text("缺少用户名", 400);
      return c.text("已退出登录", 200);
    }

    // 玩家注册申请验证码
    if (method === "regist") {
      const name = paramString(params.name || params.username).trim();
      const passwd = paramString(params.passwd || params.password);
      const email = paramString(params.email).trim();
      const flags = await store.getLoginSecurityFlags();
      const pwdBytes = new TextEncoder().encode(passwd).length;
      if (pwdBytes < flags.minPasswordLength || pwdBytes > 72) {
        return c.json({ success: false, message: `密码长度必须为 ${flags.minPasswordLength}-72 字节` });
      }
      const passwordHash = await hashPassword(passwd);
      const res = await store.beginRegisterVerification({ username: name, email, passwordHash });
      if (!res.ok || !res.code || !res.mailConfig) {
        return c.json({ success: false, message: res.message || "发送验证码失败" });
      }
      const sent = await sendMail(res.mailConfig, {
        to: email,
        scene: "register",
        username: name,
        code: res.code,
        ttlMinutes: res.ttlMinutes,
      });
      if (!sent.ok) {
        return c.json({ success: false, message: sent.error || "邮件发送失败" });
      }
      return c.json({ success: true, message: "验证码已发送至邮箱，请查收" });
    }

    // 玩家确认注册验证码
    if (method === "verifyRegist") {
      const name = paramString(params.name || params.username).trim();
      const code = paramString(params.code).trim();
      const onlineMode = await store.getOnlineMode();
      const uuid = await resolveMinecraftUuid(name, onlineMode);
      const res = await store.completeRegisterVerification({ username: name, code, uuid });
      return c.json({ success: res.ok, message: res.message });
    }

    // 玩家忘记密码申请验证码
    if (method === "repasswd") {
      const name = paramString(params.name || params.username).trim();
      const email = paramString(params.email).trim();
      const res = await store.beginResetVerification({ username: name, email });
      if (!res.ok || !res.code || !res.mailConfig) {
        return c.json({ success: false, message: res.message || "发送验证码失败" });
      }
      const sent = await sendMail(res.mailConfig, {
        to: email,
        scene: "reset",
        username: name,
        code: res.code,
        ttlMinutes: res.ttlMinutes,
      });
      if (!sent.ok) {
        return c.json({ success: false, message: sent.error || "邮件发送失败" });
      }
      return c.json({ success: true, message: "重置验证码已发送至邮箱，请查收" });
    }

    // 玩家确认重置密码
    if (method === "verifyCode") {
      const name = paramString(params.name || params.username).trim();
      const code = paramString(params.code).trim();
      const newPasswd = paramString(params.newpasswd || params.passwd || params.password);
      const flags = await store.getLoginSecurityFlags();
      const pwdBytes = new TextEncoder().encode(newPasswd).length;
      if (pwdBytes < flags.minPasswordLength || pwdBytes > 72) {
        return c.json({ success: false, message: `新密码长度必须为 ${flags.minPasswordLength}-72 字节` });
      }
      const newPasswordHash = await hashPassword(newPasswd);
      const res = await store.completeResetVerification({ username: name, code, newPasswordHash });
      return c.json({ success: res.ok, message: res.message });
    }

    // 玩家修改密码（需 Web 会话）
    if (method === "changePassword") {
      const webToken = c.req.header("X-Web-Session")?.trim() || paramString(params.session).trim();
      const check = await store.validateWebSession(webToken);
      const requestedName = paramString(params.name || params.username).trim();
      if (!check.valid || !check.username || !requestedName || requestedName.toLowerCase() !== check.username.toLowerCase()) {
        return c.json({ success: false, message: "会话无效或已过期，请重新登录" });
      }
      const oldPasswd = paramString(params.oldpasswd);
      const newPasswd = paramString(params.newpasswd);
      const flags = await store.getLoginSecurityFlags();
      const pwdBytes = new TextEncoder().encode(newPasswd).length;
      if (pwdBytes < flags.minPasswordLength || pwdBytes > 72) {
        return c.json({ success: false, message: `新密码长度必须为 ${flags.minPasswordLength}-72 字节` });
      }
      const user = await store.getUserAuthByName(check.username);
      if (!user) return c.json({ success: false, message: "用户不存在" });
      const oldOk = await verifyPassword(oldPasswd, user.passwordHash);
      if (!oldOk.ok) return c.json({ success: false, message: "原密码错误" });
      const newHash = await hashPassword(newPasswd);
      const res = await store.updateUserPassword(user.name, newHash);
      return c.json({ success: res.ok, message: res.message });
    }

    // 玩家商城积分兑换（需 Web 会话）
    if (method === "purchaseItem") {
      const webToken = c.req.header("X-Web-Session")?.trim() || paramString(params.session).trim();
      const check = await store.validateWebSession(webToken);
      const requestedUser = paramString(params.username || params.name).trim();
      const itemId = paramString(params.itemId).trim();
      if (!check.valid || !check.username || (requestedUser && requestedUser.toLowerCase() !== check.username.toLowerCase())) {
        return c.json({ success: false, message: "会话无效或已过期，请重新登录" });
      }
      return c.json(await store.purchaseShopItem(check.username, itemId));
    }

    // 2. 管理员旧版方法（需 X-Admin-Session 或 session 参数）
    const adminToken = c.req.header("X-Admin-Session")?.trim() || paramString(params.session).trim();
    const adminCheck = await store.validateAdminSession(adminToken);
    if (!adminCheck.valid) {
      const msg = method === "getCoupons" ? "需要有效的管理员会话" : "管理员会话无效或已过期";
      return c.json({ success: false, message: msg });
    }

    const parsePagination = () => {
      const rawLimit = Number.parseInt(paramString(params.limit), 10);
      const rawOffset = Number.parseInt(paramString(params.offset), 10);
      return Number.isFinite(rawLimit) && rawLimit > 0
        ? { limit: rawLimit, offset: Number.isFinite(rawOffset) && rawOffset >= 0 ? rawOffset : 0 }
        : undefined;
    };

    switch (method) {
      case "getAllUsers":
        return c.json(await store.adminListUsers(parsePagination()));

      case "createUser": {
        const name = paramString(params.name).trim();
        const passwd = paramString(params.passwd);
        const email = paramString(params.email).trim();
        if (!/^[A-Za-z0-9_]{3,16}$/.test(name) || name.toLowerCase() === "admin") {
          return c.json({ success: false, message: "用户名格式不合法" });
        }
        if (!/^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(email)) {
          return c.json({ success: false, message: "邮箱格式不合法" });
        }
        if (!passwd) {
          return c.json({ success: false, message: "初始密码不能为空" });
        }
        const onlineMode = await store.getOnlineMode();
        const uuid = await resolveMinecraftUuid(name, onlineMode);
        const passwordHash = await hashPassword(passwd);
        try {
          await store.createUser({ name, uuid, passwordHash, email, status: "active" });
          return c.json({ success: true, message: "用户已创建并激活" });
        } catch {
          return c.json({ success: false, message: "用户名、邮箱或 UUID 已被使用" });
        }
      }

      case "activateUser":
      case "banUser":
      case "unbanUser":
        return c.json(await store.adminSetUserStatus(paramString(params.name), method));

      case "deleteUser": {
        const targetName = paramString(params.name);
        const res = await store.adminDeleteUser(targetName);
        if (res.success) {
          await cleanupPlayerAvatars(c.env, store, targetName, "", res.oldAvatar, new URL(c.req.url).origin);
        }
        return c.json({ success: res.success, message: res.message });
      }

      case "updateEmail":
        return c.json(await store.adminUpdateUserEmail(paramString(params.name), paramString(params.newEmail)));

      case "addShopItem":
        return c.json(
          await store.addShopItem({
            name: paramString(params.name),
            itemId: paramString(params.itemId),
            amount: params.amount,
            points: params.points,
            stock: params.stock,
            image: paramString(params.image),
            description: paramString(params.description),
            serverId: params.serverId !== undefined ? paramString(params.serverId) : undefined,
          }),
        );

      case "updateShopItem":
        return c.json(
          await store.updateShopItem({
            id: paramString(params.id),
            name: paramString(params.name),
            itemId: paramString(params.itemId),
            amount: params.amount,
            points: params.points,
            stock: params.stock,
            image: paramString(params.image),
            description: paramString(params.description),
            serverId: params.serverId !== undefined ? paramString(params.serverId) : undefined,
          }),
        );

      case "deleteShopItem":
        return c.json(await store.deleteShopItem(paramString(params.itemId || params.id)));

      case "generateCoupon":
        return c.json(
          await store.adminGenerateCoupon({
            type: paramString(params.type),
            items: Array.isArray(params.items)
              ? (params.items as Array<{ itemId?: string; amount?: number }>)
              : undefined,
            expiresAt: paramString(params.expiresAt),
            designatedPlayer: paramString(params.designatedPlayer),
            oneTimeUse: params.oneTimeUse,
            serverId: paramString(params.serverId),
          }),
        );

      case "getCoupons":
        c.header("Cache-Control", "no-store, no-cache, must-revalidate");
        return c.json(await store.adminListCoupons(parsePagination()));

      case "deleteCoupon":
        return c.json(await store.adminDeleteCoupon(paramString(params.code)));

      default:
        return c.json({ success: false, message: `未知方法: ${method}` }, 400);
    }
  });
}
