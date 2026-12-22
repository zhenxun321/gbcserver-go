import { sha256Hex } from "../auth/crypto";
import type { GbcStoreDO } from "../do/gbc_store";
import type { PluginScope } from "../types";

const CURRENT_PROTOCOL = 2;

function jsonResponse(body: Record<string, unknown>, status = 200, extraHeaders?: Record<string, string>): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: {
      "Content-Type": "application/json; charset=utf-8",
      "X-GBC-Protocol": String(CURRENT_PROTOCOL),
      ...extraHeaders,
    },
  });
}

function getClientIp(req: Request): string {
  const cfIp = req.headers.get("CF-Connecting-IP")?.trim();
  if (cfIp) return cfIp;
  const xff = req.headers.get("X-Forwarded-For")?.split(",")[0]?.trim();
  if (xff) return xff;
  return "127.0.0.1";
}

function isHttpsRequest(req: Request): boolean {
  const proto = req.headers.get("X-Forwarded-Proto")?.trim().toLowerCase();
  if (proto === "https") return true;
  if (proto === "http") return false;
  try {
    return new URL(req.url).protocol === "https:";
  } catch {
    return false;
  }
}

function extractRawToken(req: Request): string | null {
  const auth = req.headers.get("Authorization")?.trim() || "";
  if (auth.toLowerCase().startsWith("bearer ")) {
    const token = auth.slice(7).trim();
    if (token) return token;
  }
  const headerToken = req.headers.get("X-Plugin-Token")?.trim();
  return headerToken || null;
}

function extractPathUsername(subPath: string, prefix: string): string | null {
  if (!subPath.startsWith(prefix)) return null;
  const raw = subPath.slice(prefix.length);
  if (!raw || raw.includes("/")) return null;
  let decoded: string;
  try {
    decoded = decodeURIComponent(raw).trim();
  } catch {
    return null;
  }
  if (!decoded || decoded.length > 128 || /[\r\n]/.test(decoded)) return null;
  return decoded;
}

function isJsonContentType(req: Request): boolean {
  const ct = req.headers.get("Content-Type") || "";
  const mediaType = ct.split(";")[0]?.trim().toLowerCase();
  return mediaType === "application/json";
}

function authErrorBody(endpoint: string, reason: string): Record<string, unknown> {
  if (endpoint === "check") return { allowed: false, reason };
  if (endpoint === "coupon") return { success: false, message: reason };
  return { ok: false, reason };
}

async function authenticate(
  req: Request,
  store: DurableObjectStub<GbcStoreDO>,
  scopes: PluginScope[],
  endpoint: string,
  requireHttps: boolean,
): Promise<{ ok: true; serverId: string; clientIp: string } | { ok: false; response: Response }> {
  if (requireHttps && !isHttpsRequest(req)) {
    return { ok: false, response: jsonResponse(authErrorBody(endpoint, "https_required"), 403) };
  }
  const clientIp = getClientIp(req);
  const rawToken = extractRawToken(req);
  const tokenHash = rawToken ? await sha256Hex(rawToken) : null;
  const result = await store.authenticatePlugin(tokenHash, scopes, clientIp);
  if (!result.ok || !result.principal) {
    const headers: Record<string, string> = {};
    if (result.retryAfterSec && result.retryAfterSec > 0) {
      headers["Retry-After"] = String(result.retryAfterSec);
    }
    return {
      ok: false,
      response: jsonResponse(authErrorBody(endpoint, result.reason || "authentication_failed"), result.status, headers),
    };
  }
  return { ok: true, serverId: result.principal.serverId, clientIp };
}

/**
 * 公网 HTTPS 统一插件网关（与 gbcserver-go v1.1.4 public_plugin.go + plugin/handler.go 协议完全对齐）。
 */
export async function handlePublicPluginRequest(
  req: Request,
  subPath: string,
  store: DurableObjectStub<GbcStoreDO>,
  requireHttps: boolean,
): Promise<Response> {
  const url = new URL(req.url);
  if (url.searchParams.has("token") || url.searchParams.has("session")) {
    return jsonResponse(
      {
        success: false,
        error: "query_auth_forbidden",
        message: "公网插件入口禁止通过 URL 查询参数传递认证令牌",
      },
      400,
    );
  }

  // 1. POST /handshake
  if (subPath === "/handshake") {
    if (req.method !== "POST") {
      return jsonResponse({ ok: false, reason: "method_not_allowed" }, 405);
    }
    const ct = req.headers.get("Content-Type")?.trim();
    if (ct && !isJsonContentType(req)) {
      return jsonResponse({ ok: false, reason: "unsupported_media_type" }, 415);
    }
    const auth = await authenticate(req, store, ["whitelist", "coupon.redeem"], "handshake", requireHttps);
    if (!auth.ok) return auth.response;

    let body: { serverVersion?: string; pluginVersion?: string; heartbeatIntervalSeconds?: number } = {};
    const rawText = await req.text();
    if (rawText.length > 16 * 1024) {
      return jsonResponse({ ok: false, reason: "request_too_large" }, 413);
    }
    if (rawText.trim()) {
      try {
        body = JSON.parse(rawText) as typeof body;
      } catch {
        return jsonResponse({ ok: false, reason: "invalid_request" }, 400);
      }
    }
    const pluginVersion = (body.pluginVersion || req.headers.get("X-Plugin-Version") || "").trim().slice(0, 64);
    await store.recordPluginActivity({
      serverId: auth.serverId,
      serverVersion: (body.serverVersion || "").trim().slice(0, 128),
      pluginVersion,
      heartbeatIntervalSeconds: Number(body.heartbeatIntervalSeconds || 0),
      onlinePlayers: -1,
      remoteIp: auth.clientIp,
      event: "handshake",
    });
    return jsonResponse({ ok: true, serverId: auth.serverId, protocol: CURRENT_PROTOCOL });
  }

  // 2. POST /heartbeat
  if (subPath === "/heartbeat") {
    if (req.method !== "POST") {
      return jsonResponse({ ok: false, reason: "method_not_allowed" }, 405);
    }
    const auth = await authenticate(req, store, ["whitelist"], "heartbeat", requireHttps);
    if (!auth.ok) return auth.response;
    if (!isJsonContentType(req)) {
      return jsonResponse({ ok: false, reason: "unsupported_media_type" }, 415);
    }
    const rawText = await req.text();
    if (rawText.length > 1024 * 1024) {
      return jsonResponse({ ok: false, reason: "request_too_large" }, 413);
    }
    let body: { players?: unknown; serverVersion?: string; heartbeatIntervalSeconds?: number };
    try {
      body = JSON.parse(rawText) as typeof body;
    } catch {
      return jsonResponse({ ok: false, reason: "invalid_request" }, 400);
    }
    if (!Array.isArray(body.players)) {
      return jsonResponse({ ok: false, reason: "players_required" }, 400);
    }
    if (body.players.length > 5000) {
      return jsonResponse({ ok: false, reason: "too_many_players" }, 413);
    }
    const players: string[] = [];
    for (const p of body.players) {
      if (typeof p !== "string" || !p.trim() || p.length > 128 || /[\r\n]/.test(p)) {
        return jsonResponse({ ok: false, reason: "invalid_player_name" }, 400);
      }
      players.push(p);
    }
    const result = await store.pluginHeartbeat(auth.serverId, players);
    await store.recordPluginActivity({
      serverId: auth.serverId,
      serverVersion: (body.serverVersion || "").trim().slice(0, 128),
      pluginVersion: (req.headers.get("X-Plugin-Version") || "").trim().slice(0, 64),
      heartbeatIntervalSeconds: Number(body.heartbeatIntervalSeconds || 0),
      onlinePlayers: players.length,
      remoteIp: auth.clientIp,
      event: "heartbeat",
    });
    return jsonResponse({ ok: true, rejectedPlayers: result.rejectedPlayers });
  }

  // 3. POST /check/:username
  if (subPath.startsWith("/check/")) {
    if (req.method !== "POST") {
      return jsonResponse({ allowed: false, reason: "method_not_allowed" }, 405);
    }
    const auth = await authenticate(req, store, ["whitelist"], "check", requireHttps);
    if (!auth.ok) return auth.response;
    const username = extractPathUsername(subPath, "/check/");
    if (!username) {
      return jsonResponse({ allowed: false, reason: "invalid_username" }, 400);
    }
    const result = await store.pluginCheck(auth.serverId, username);
    if (!result.allowed) {
      return jsonResponse({ allowed: false, reason: result.reason || "not_authorized" }, 403);
    }
    return jsonResponse({
      allowed: true,
      reason: result.reason || "authorized",
      loginAttemptId: result.loginAttemptId,
      expiresAt: result.expiresAt,
    });
  }

  // 4. POST /join/:username
  if (subPath.startsWith("/join/")) {
    if (req.method !== "POST") {
      return jsonResponse({ ok: false, reason: "method_not_allowed" }, 405);
    }
    const auth = await authenticate(req, store, ["whitelist"], "join", requireHttps);
    if (!auth.ok) return auth.response;
    const username = extractPathUsername(subPath, "/join/");
    const attemptId = (req.headers.get("X-Login-Attempt-ID") || "").trim();
    if (!username || !attemptId || attemptId.length > 128 || /[\r\n]/.test(attemptId)) {
      return jsonResponse({ ok: false, reason: "invalid_login_attempt" }, 400);
    }
    const result = await store.pluginJoin(auth.serverId, username, attemptId);
    if (!result.confirmed) {
      return jsonResponse({ ok: false, reason: result.reason || "login_attempt_invalid" }, 403);
    }
    return jsonResponse({ ok: true, alreadyOpen: result.alreadyOpen });
  }

  // 5. POST /logout/:username
  if (subPath.startsWith("/logout/")) {
    if (req.method !== "POST") {
      return jsonResponse({ ok: false, reason: "method_not_allowed" }, 405);
    }
    const auth = await authenticate(req, store, ["whitelist"], "logout", requireHttps);
    if (!auth.ok) return auth.response;
    const username = extractPathUsername(subPath, "/logout/");
    if (!username) {
      return jsonResponse({ ok: false, reason: "invalid_username" }, 400);
    }
    const result = await store.pluginLogout(auth.serverId, username);
    return jsonResponse({ ok: true, alreadyClosed: result.alreadyClosed });
  }

  // 6. POST /api (useCoupon)
  if (subPath === "/api") {
    if (req.method !== "POST") {
      return jsonResponse({ success: false, message: "method_not_allowed" }, 405);
    }
    if (!isJsonContentType(req)) {
      return jsonResponse({ success: false, message: "unsupported_media_type" }, 415);
    }
    const auth = await authenticate(req, store, ["coupon.redeem"], "coupon", requireHttps);
    if (!auth.ok) return auth.response;
    const allowed = await store.checkCouponRateLimit(auth.serverId);
    if (!allowed) {
      return jsonResponse({ success: false, message: "rate_limited" }, 429);
    }
    const rawText = await req.text();
    if (rawText.length > 64 * 1024) {
      return jsonResponse({ success: false, message: "request_too_large" }, 413);
    }
    let body: { method?: string; username?: string; code?: string; requestId?: string };
    try {
      body = JSON.parse(rawText) as typeof body;
    } catch {
      return jsonResponse({ success: false, message: "请求格式不正确" }, 400);
    }
    const username = (body.username || "").trim();
    const code = (body.code || "").trim();
    const requestId = (body.requestId || "").trim();
    const headerReqId = (req.headers.get("X-Request-ID") || "").trim();
    if (
      body.method !== "useCoupon" ||
      !username ||
      !code ||
      !requestId ||
      username.length > 128 ||
      code.length > 512 ||
      requestId.length > 128 ||
      /[\r\n]/.test(requestId) ||
      (headerReqId !== "" && headerReqId !== requestId)
    ) {
      return jsonResponse({ success: false, message: "参数不完整" }, 400);
    }
    const payloadHash = await sha256Hex(`${username.toLowerCase()}\u0000${code.toUpperCase()}`);
    const result = await store.pluginUseCoupon(auth.serverId, username, code, requestId, payloadHash);
    if (!result.accepted) {
      return jsonResponse({ success: false, message: result.message || "兑换失败" }, result.httpStatus);
    }
    return jsonResponse(
      { success: true, message: result.message || "兑换成功", items: result.items },
      result.httpStatus,
    );
  }

  // 7. POST /items/sync
  if (subPath === "/items/sync") {
    if (req.method !== "POST") {
      return jsonResponse({ ok: false, reason: "method_not_allowed" }, 405);
    }
    if (!isJsonContentType(req)) {
      return jsonResponse({ ok: false, reason: "unsupported_media_type" }, 415);
    }
    const auth = await authenticate(req, store, ["coupon.redeem", "whitelist"], "items_sync", requireHttps);
    if (!auth.ok) return auth.response;
    const rawText = await req.text();
    if (rawText.length > 2 * 1024 * 1024) {
      return jsonResponse({ ok: false, reason: "request_too_large" }, 413);
    }
    let body: { serverVersion?: string; items?: unknown };
    try {
      body = JSON.parse(rawText) as typeof body;
    } catch {
      return jsonResponse({ ok: false, reason: "invalid_request" }, 400);
    }
    if (!Array.isArray(body.items) || body.items.length === 0 || body.items.length > 20_000) {
      return jsonResponse({ ok: false, reason: "invalid_items" }, 400);
    }
    const items = body.items.filter((i): i is string => typeof i === "string");
    const result = await store.pluginSyncItems(auth.serverId, body.serverVersion || "", items);
    if (!result.ok) {
      return jsonResponse({ ok: false, reason: "invalid_items" }, 400);
    }
    return jsonResponse({ ok: true, count: result.count });
  }

  return jsonResponse({ success: false, message: "not found" }, 404);
}
