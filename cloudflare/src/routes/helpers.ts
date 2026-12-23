import { offlineMinecraftUuid } from "../auth/crypto";
import type { GbcStoreDO } from "../do/gbc_store";
import { parseAllowedCidrs } from "../plugin/cidr";
import type { Env } from "../types";

export function getStore(env: Env): DurableObjectStub<GbcStoreDO> {
  return env.GBC_STORE.getByName("primary");
}

export function getClientIp(req: Request): string {
  return (
    req.headers.get("CF-Connecting-IP")?.trim() ||
    req.headers.get("X-Forwarded-For")?.split(",")[0]?.trim() ||
    "127.0.0.1"
  );
}

export function paramString(value: unknown): string {
  if (value === null || value === undefined) return "";
  if (typeof value === "string") return value;
  if (typeof value === "number" || typeof value === "boolean") return String(value);
  return String(value);
}

/**
 * 兼容旧版 Go / Express 的参数解析：合并 query + JSON / form body + session header。
 */
export async function parseLegacyParams(req: Request): Promise<Record<string, unknown>> {
  const params: Record<string, unknown> = {};
  const url = new URL(req.url);
  for (const [k, v] of url.searchParams.entries()) {
    params[k] = v;
  }

  if (req.method !== "GET" && req.method !== "HEAD") {
    const contentType = (req.headers.get("Content-Type") || "").toLowerCase();
    const raw = await req.text().catch(() => "");
    const trimmed = raw.trim();
    if (trimmed) {
      if (contentType.includes("application/json") || trimmed.startsWith("{")) {
        try {
          const parsed = JSON.parse(trimmed);
          if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) {
            Object.assign(params, parsed);
          }
        } catch {
          // 忽略非法 JSON
        }
      } else if (contentType.includes("application/x-www-form-urlencoded")) {
        const sp = new URLSearchParams(trimmed);
        for (const [k, v] of sp.entries()) {
          params[k] = v;
        }
      }
    }
  }

  const adminHeader = req.headers.get("X-Admin-Session")?.trim();
  const webHeader = req.headers.get("X-Web-Session")?.trim();
  if (!params.session) {
    if (adminHeader) params.session = adminHeader;
    else if (webHeader) params.session = webHeader;
  }
  return params;
}

export async function requireAdminSession(
  req: Request,
  env: Env,
): Promise<{ ok: true; username: string; sessionToken: string } | { ok: false; response: Response }> {
  const token = req.headers.get("X-Admin-Session")?.trim() || "";
  if (!token) {
    return {
      ok: false,
      response: new Response(JSON.stringify({ success: false, message: "管理员会话无效或已过期" }), {
        status: 401,
        headers: { "Content-Type": "application/json; charset=utf-8" },
      }),
    };
  }
  const store = getStore(env);
  const check = await store.validateAdminSession(token);
  if (!check.valid || !check.username) {
    return {
      ok: false,
      response: new Response(JSON.stringify({ success: false, message: "管理员会话无效或已过期" }), {
        status: 401,
        headers: { "Content-Type": "application/json; charset=utf-8" },
      }),
    };
  }
  return { ok: true, username: check.username, sessionToken: token };
}

export async function requireWebSession(
  req: Request,
  env: Env,
  fallbackSession?: string,
): Promise<{ ok: true; username: string; userId: number; sessionToken: string } | { ok: false; response: Response }> {
  const token = req.headers.get("X-Web-Session")?.trim() || fallbackSession?.trim() || "";
  if (!token) {
    return {
      ok: false,
      response: new Response(JSON.stringify({ success: false, message: "会话无效或已过期，请重新登录" }), {
        status: 401,
        headers: { "Content-Type": "application/json; charset=utf-8" },
      }),
    };
  }
  const store = getStore(env);
  const check = await store.validateWebSession(token);
  if (!check.valid || !check.username || !check.userId) {
    return {
      ok: false,
      response: new Response(JSON.stringify({ success: false, message: "会话无效或已过期，请重新登录" }), {
        status: 401,
        headers: { "Content-Type": "application/json; charset=utf-8" },
      }),
    };
  }
  return { ok: true, username: check.username, userId: check.userId, sessionToken: token };
}

/**
 * 仅在最外层无状态 Worker 中查询 Mojang API（onlineMode=true 时），默认直接计算离线 UUIDv3。
 */
export async function resolveMinecraftUuid(username: string, onlineMode: boolean): Promise<string> {
  if (!onlineMode) {
    return offlineMinecraftUuid(username);
  }
  try {
    const resp = await fetch(
      `https://api.mojang.com/users/profiles/minecraft/${encodeURIComponent(username)}`,
      { signal: AbortSignal.timeout(5000) },
    );
    if (resp.ok) {
      const data = (await resp.json()) as { id?: string };
      if (data.id && /^[0-9a-f]{32}$/i.test(data.id)) {
        const id = data.id.toLowerCase();
        return `${id.slice(0, 8)}-${id.slice(8, 12)}-${id.slice(12, 16)}-${id.slice(16, 20)}-${id.slice(20)}`;
      }
    }
  } catch {
    // 回退离线 UUID
  }
  return offlineMinecraftUuid(username);
}

const EDITABLE_CONFIG_KEYS = new Set([
  "adminPath",
  "adminUsername",
  "shopEnabled",
  "statusMonitorEnabled",
  "defaultServerId",
  "serverID",
  "signTimezoneOffset",
  "onlineMode",
  "pluginAllowedCIDRs",
  "pluginPublicAccessEnabled",
  "pluginPublicPath",
  "pluginPublicRequireHTTPS",
  "pluginAuthMaxFailures",
  "pluginAuthFailureWindowSec",
  "pluginAuthLockSec",
  "webLoginThrottleEnabled",
  "webLoginMaxFailures",
  "webLoginFailureWindowSec",
  "webLoginLockSec",
  "webAccountMaxFailures",
  "hideLoginUserEnumeration",
  "minPasswordLength",
  "maxSessionsPerUser",
  "verifyMaxFailures",
  "verifyCodeTTLSec",
  "mailSendCooldownSec",
  "mailEnabled",
  "mailProvider",
  "mailApiKey",
  "mailWebhookUrl",
  "mailWebhookSecret",
  "mailFromName",
  "mailFromAddress",
  "mailTemplates",
  "mailHost",
  "mailPort",
  "mailUsername",
  "mailPassword",
  "mailSecure",
  "allowLegacyQuerySession",
  "allowLegacyGetApi",
  "cfDeployHookURL",
  "cfGithubRepo",
  "cfGithubBranch",
  "cfGithubToken",
]);

export function validateAdminConfigEntry(key: string, rawValue: string): { ok: true; value: string } | { ok: false; error: string } {
  if (!EDITABLE_CONFIG_KEYS.has(key)) {
    return { ok: false, error: `不允许修改配置键 "${key}"` };
  }
  if (key === "mailTemplates") {
    const trimmed = rawValue.trim();
    if (trimmed) {
      try {
        JSON.parse(trimmed);
      } catch {
        return { ok: false, error: "mailTemplates 必须是有效的 JSON 字符串" };
      }
    }
    return { ok: true, value: trimmed };
  }
  if (/[\r\n]/.test(rawValue)) {
    return { ok: false, error: `配置键 ${key} 不能包含换行` };
  }
  const trimmed = rawValue.trim();

  if (key === "adminPath" || key === "pluginPublicPath") {
    const cleaned = "/" + trimmed.replace(/^\/+/, "").replace(/\/+$/, "");
    if (cleaned === "/" || /[ ?#]/.test(trimmed)) {
      return { ok: false, error: `${key} 必须是非根路径且不能包含空格、? 或 #` };
    }
    return { ok: true, value: cleaned };
  }
  if (key === "pluginAllowedCIDRs") {
    if (!trimmed) return { ok: true, value: "" };
    const parsed = parseAllowedCidrs(trimmed);
    if (!parsed.ok) return { ok: false, error: `pluginAllowedCIDRs 无效: ${parsed.error}` };
    return { ok: true, value: trimmed };
  }
  if (key === "mailProvider") {
    const lowered = trimmed.toLowerCase();
    if (!["disabled", "resend", "webhook"].includes(lowered)) {
      return { ok: false, error: "mailProvider 仅支持 disabled、resend 或 webhook" };
    }
    return { ok: true, value: lowered };
  }
  if (key === "cfGithubRepo") {
    if (!trimmed) return { ok: true, value: "" };
    if (!isValidGitHubRepoSlug(trimmed)) {
      return { ok: false, error: "cfGithubRepo 格式应为 owner/repo（例如 yourname/gbcserver-go）" };
    }
    return { ok: true, value: trimmed };
  }
  if (key === "cfGithubBranch") {
    if (!trimmed) return { ok: true, value: "cloudflare" };
    if (!isValidGitBranchName(trimmed)) {
      return { ok: false, error: "cfGithubBranch 分支名称不合法" };
    }
    return { ok: true, value: trimmed };
  }
  if (key === "cfGithubToken") {
    return { ok: true, value: trimmed };
  }
  if (key === "cfDeployHookURL") {
    if (!trimmed) return { ok: true, value: "" };
    if (!isValidCloudflareDeployHookURL(trimmed)) {
      return { ok: false, error: "cfDeployHookURL 必须是有效的 Cloudflare Deploy Hook HTTPS 地址（https://api.cloudflare.com/client/v4/...）" };
    }
    return { ok: true, value: trimmed };
  }
  if (key === "mailWebhookUrl" && trimmed && !/^https?:\/\//i.test(trimmed)) {
    return { ok: false, error: "mailWebhookUrl 必须是有效的 HTTP/HTTPS 地址" };
  }
  if (key === "signTimezoneOffset") {
    const n = Number.parseInt(trimmed, 10);
    if (!Number.isInteger(n) || n < -12 || n > 14) {
      return { ok: false, error: "signTimezoneOffset 必须在 -12 到 14 之间" };
    }
    return { ok: true, value: String(n) };
  }
  if (
    [
      "shopEnabled",
      "statusMonitorEnabled",
      "onlineMode",
      "pluginPublicAccessEnabled",
      "pluginPublicRequireHTTPS",
      "webLoginThrottleEnabled",
      "hideLoginUserEnumeration",
      "mailEnabled",
      "mailSecure",
      "allowLegacyQuerySession",
      "allowLegacyGetApi",
    ].includes(key)
  ) {
    const lowered = trimmed.toLowerCase();
    if (lowered !== "true" && lowered !== "false") {
      return { ok: false, error: `${key} 必须是 true 或 false` };
    }
    return { ok: true, value: lowered };
  }
  return { ok: true, value: trimmed };
}

export function isValidCloudflareDeployHookURL(raw: string): boolean {
  const trimmed = raw.trim();
  if (!trimmed || trimmed.length > 512) return false;
  try {
    const parsed = new URL(trimmed);
    if (parsed.protocol !== "https:") return false;
    if (parsed.hostname.toLowerCase() !== "api.cloudflare.com") return false;
    if (!parsed.pathname.startsWith("/client/v4/")) return false;
    return true;
  } catch {
    return false;
  }
}

export function isValidGitHubRepoSlug(raw: string): boolean {
  const trimmed = raw.trim();
  if (!trimmed || trimmed.length > 200) return false;
  return /^[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+$/.test(trimmed) && !trimmed.includes("..");
}

export function isValidGitBranchName(raw: string): boolean {
  const trimmed = raw.trim();
  if (!trimmed || trimmed.length > 120) return false;
  return /^[A-Za-z0-9_./-]+$/.test(trimmed) && !trimmed.startsWith("/") && !trimmed.endsWith("/") && !trimmed.includes("..");
}
