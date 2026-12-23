import { DurableObject } from "cloudflare:workers";
import { randomDigits, randomHex, randomIdentifier, randomToken } from "../auth/crypto";
import type { MailConfig } from "../mail/sender";
import { ipMatchesPrefixes, parseAllowedCidrs } from "../plugin/cidr";
import type {
  CouponResult,
  CouponReward,
  DailyQuotaSnapshot,
  Env,
  IssuedPluginToken,
  NodeStatus,
  PluginScope,
  PluginTokenRecord,
  ServerRecord,
} from "../types";
import { DEFAULT_SERVER_ID, SCHEMA_STATEMENTS, SCHEMA_VERSION } from "./schema";

const LOGIN_ATTEMPT_TTL_MS = 120_000;
const SESSION_LEASE_TTL_MS = 90_000;
const DEFAULT_ADMIN_SESSION_TTL_MS = 12 * 60 * 60 * 1000;
const DEFAULT_WEB_SESSION_TTL_MS = 24 * 60 * 60 * 1000;
const TOKEN_CACHE_TTL_MS = 30_000;
const MULTI_IP_CONFLICT_WINDOW_MS = 5 * 60 * 1000;
const DEFAULT_NODE_HEARTBEAT_TIMEOUT_MS = 90_000;
const COUPON_RATE_LIMIT_PER_MIN = 120;
const FREE_DAILY_REQUEST_LIMIT = 100_000;
const FREE_DAILY_WRITE_LIMIT = 100_000;
const MEDIA_BLOB_MAX_TOTAL_BYTES = 200 * 1024 * 1024;
const LEADERBOARD_CACHE_TTL_MS = 20_000;
const SHOP_ITEMS_CACHE_TTL_MS = 15_000;
const ADMIN_TOTP_ENROLLMENT_TTL_MS = 5 * 60 * 1000;
const PLUGIN_ITEM_ID_PATTERN = /^[a-z0-9_.-]+(?::[a-z0-9_.-]+)?$/;
const MINECRAFT_NAME_PATTERN = /^[A-Za-z0-9_]{3,16}$/;
const EMAIL_PATTERN = /^[^\s@]+@[^\s@]+\.[^\s@]+$/;

interface PendingVerification {
  scene: "register" | "reset";
  username: string;
  email: string;
  passwordHash?: string;
  code: string;
  expiresAt: number;
  attempts: number;
}

interface AdminTotpEnrollment {
  secret: string;
  currentSecret: string;
  expiresAt: number;
}

interface SessionEntry {
  username: string;
  expiresAt: number;
}

interface AuthFailureRecord {
  count: number;
  windowFrom: number;
  lockedUntil: number;
  lastSeen: number;
}

interface NodeRecord {
  serverId: string;
  serverVersion: string;
  pluginVersion: string;
  heartbeatIntervalSeconds: number;
  onlinePlayers: number;
  lastRemoteIp: string;
  lastEvent: string;
  lastSeenAt: number;
  recentIps: Map<string, number>;
}

interface CachedTokenEntry {
  tokenId: string;
  serverId: string;
  scope: PluginScope;
  expiresAt: number | null;
  revokedAt: number | null;
  cachedAt: number;
  rev: number;
}

export interface PluginAuthResult {
  ok: boolean;
  status: number;
  reason?: string;
  retryAfterSec?: number;
  principal?: {
    tokenId: string;
    serverId: string;
    scope: PluginScope;
  };
}

export interface PluginActivityInput {
  serverId: string;
  serverVersion: string;
  pluginVersion: string;
  heartbeatIntervalSeconds: number;
  onlinePlayers: number;
  remoteIp: string;
  event: "handshake" | "heartbeat";
}

function utcDateString(nowMs: number): string {
  return new Date(nowMs).toISOString().slice(0, 10);
}

function formatOffsetTimestamp(unixMs: number, offsetHours: number): string {
  const shifted = new Date(unixMs + offsetHours * 3600 * 1000);
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${shifted.getUTCFullYear()}-${pad(shifted.getUTCMonth() + 1)}-${pad(shifted.getUTCDate())} ${pad(shifted.getUTCHours())}:${pad(shifted.getUTCMinutes())}:${pad(shifted.getUTCSeconds())}`;
}

function formatOffsetDate(unixMs: number, offsetHours: number): string {
  const shifted = new Date(unixMs + offsetHours * 3600 * 1000);
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${shifted.getUTCFullYear()}-${pad(shifted.getUTCMonth() + 1)}-${pad(shifted.getUTCDate())}`;
}

function displayLastLogin(value: string | null, offsetHours: number): string | null {
  if (!value || !value.trim()) return null;
  const trimmed = value.trim();
  if (/^\d{4}-\d{2}-\d{2}T/.test(trimmed)) {
    const ms = Date.parse(trimmed);
    if (Number.isFinite(ms)) return formatOffsetTimestamp(ms, offsetHours);
  }
  return trimmed;
}

function normalizeOptionalServerScope(raw?: string | null): { ok: true; value: string } | { ok: false; error: string } {
  const trimmed = (raw ?? "").trim();
  if (!trimmed || trimmed === "*" || trimmed.toLowerCase() === "all") {
    return { ok: true, value: "" };
  }
  if (!/^[A-Za-z0-9_.-]{1,64}$/.test(trimmed)) {
    return { ok: false, error: "serverId 仅支持字母、数字、点、下划线和连字符（1-64 位）" };
  }
  return { ok: true, value: trimmed };
}

function normalizeShopImageForWrite(raw: string): { ok: boolean; value: string } {
  const trimmed = raw.trim();
  if (!trimmed) return { ok: true, value: "" };
  if (/^\/items\/[A-Za-z0-9_.-]{1,128}$/.test(trimmed)) return { ok: true, value: trimmed };
  if (/^https?:\/\/[^\s"'<>]+$/i.test(trimmed)) return { ok: true, value: trimmed };
  if (/^item_[A-Za-z0-9_.-]{1,128}$/.test(trimmed)) return { ok: true, value: `/items/${trimmed}` };
  return { ok: false, value: "" };
}

function validScope(scope: string): scope is PluginScope {
  return scope === "whitelist" || scope === "coupon.redeem" || scope === "all";
}

function scopeAllows(actual: PluginScope, required: PluginScope): boolean {
  if (actual === "all") return true;
  return actual === required;
}

function accountReason(status: string): string {
  return status === "banned" ? "account_banned" : "account_inactive";
}

function clampHeartbeatInterval(seconds: number): number {
  if (!Number.isFinite(seconds) || seconds <= 0) return 0;
  if (seconds < 10) return 10;
  if (seconds > 300) return 300;
  return Math.floor(seconds);
}

/**
 * 单例 SQLite-backed Durable Object。
 * 铁律：内部禁止执行任何外部 fetch()，仅执行毫秒级 SQLite 与内存态操作，
 * 以确保 Workers Free 的 13,000 GB-s/天与 100,000 行写/天额度长期稳定充裕。
 */
export class GbcStoreDO extends DurableObject<Env> {
  private readonly sql: SqlStorage;
  private adminSessions = new Map<string, SessionEntry>();
  private webSessions = new Map<string, SessionEntry>();
  private adminLoginFailures = new Map<string, AuthFailureRecord>();
  private webLoginFailures = new Map<string, AuthFailureRecord>();
  private pluginAuthFailures = new Map<string, AuthFailureRecord>();
  private pendingVerifications = new Map<string, PendingVerification>();
  private mailCooldowns = new Map<string, number>();
  private adminTotpEnrollments = new Map<string, AdminTotpEnrollment>();
  private pluginNodes = new Map<string, NodeRecord>();
  private couponRateWindows = new Map<string, { minute: number; count: number }>();
  private tokenCache = new Map<string, CachedTokenEntry>();
  private tokenCacheRev = 0;
  private leaderboardCache: { payload: Record<string, unknown>; expiresAt: number } | null = null;
  private shopItemsCache: { items: Array<Record<string, unknown>>; expiresAt: number } | null = null;
  private shopItemSeq = 0;
  private quotaDate = utcDateString(Date.now());
  private dailyRequests = 0;
  private dailyWrites = 0;

  constructor(ctx: DurableObjectState, env: Env) {
    super(ctx, env);
    this.sql = ctx.storage.sql;
    ctx.blockConcurrencyWhile(async () => {
      this.initSchema();
    });
  }

  private initSchema(): void {
    this.sql.exec("PRAGMA foreign_keys = ON");
    for (const stmt of SCHEMA_STATEMENTS) {
      this.sql.exec(stmt);
    }
    const now = Date.now();
    this.sql.exec(
      "INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES(?, ?)",
      SCHEMA_VERSION,
      now,
    );
    // 确保至少存在默认服务器节点
    const countRow = this.sql.exec<{ cnt: number }>("SELECT COUNT(*) AS cnt FROM servers").one();
    if (countRow.cnt === 0) {
      this.sql.exec(
        `INSERT OR IGNORE INTO servers(server_id, name, description, enabled, sort_order, allowed_cidrs, created_at, updated_at)
         VALUES(?, ?, ?, 1, 0, '', ?, ?)`,
        DEFAULT_SERVER_ID,
        "主服务器",
        "默认 Minecraft 服务器节点",
        now,
        now,
      );
    }
    // Cloudflare 部署默认开启公网 HTTPS 插件网关与基础默认值
    const defaults: Record<string, string> = {
      adminPath: "/admin",
      pluginPublicAccessEnabled: "true",
      pluginPublicPath: "/plugin-api",
      pluginPublicRequireHTTPS: "true",
      shopEnabled: "true",
      statusMonitorEnabled: "false",
      defaultServerId: DEFAULT_SERVER_ID,
      signTimezoneOffset: "8",
      mailProvider: "disabled",
    };
    for (const [k, v] of Object.entries(defaults)) {
      this.sql.exec(
        "INSERT OR IGNORE INTO app_config(key, value, updated_at) VALUES(?, ?, ?)",
        k,
        v,
        now,
      );
    }
  }

  private trackRequest(writes = 0): void {
    const today = utcDateString(Date.now());
    if (this.quotaDate !== today) {
      this.quotaDate = today;
      this.dailyRequests = 0;
      this.dailyWrites = 0;
    }
    this.dailyRequests++;
    this.dailyWrites += writes;
  }

  private getConfigRaw(key: string): string | null {
    const rows = this.sql
      .exec<{ value: string }>("SELECT value FROM app_config WHERE key = ? LIMIT 1", key)
      .toArray();
    return rows.length > 0 ? rows[0]!.value : null;
  }

  private getBoolConfig(key: string, fallback: boolean): boolean {
    const raw = this.getConfigRaw(key);
    if (raw === null) return fallback;
    const lowered = raw.trim().toLowerCase();
    if (lowered === "true" || lowered === "1") return true;
    if (lowered === "false" || lowered === "0") return false;
    return fallback;
  }

  private getIntConfig(key: string, fallback: number, min: number, max: number): number {
    const raw = this.getConfigRaw(key);
    if (raw === null) return fallback;
    const parsed = Number.parseInt(raw.trim(), 10);
    if (!Number.isFinite(parsed) || parsed < min || parsed > max) return fallback;
    return parsed;
  }

  async health(): Promise<{
    status: "ok";
    version: string;
    schemaVersion: string;
    deploymentMode: "cloudflare-workers";
    quota: DailyQuotaSnapshot;
  }> {
    this.trackRequest();
    this.sql.exec("SELECT 1").one();
    return {
      status: "ok",
      version: this.env.APP_VERSION || "1.1.4-cf.1",
      schemaVersion: SCHEMA_VERSION,
      deploymentMode: "cloudflare-workers",
      quota: {
        date: this.quotaDate,
        requests: this.dailyRequests,
        estimatedWrites: this.dailyWrites,
        freeRequestLimit: FREE_DAILY_REQUEST_LIMIT,
        freeWriteLimit: FREE_DAILY_WRITE_LIMIT,
      },
    };
  }

  async getPublicConfig(): Promise<Record<string, unknown>> {
    this.trackRequest();
    const defaultServerId = this.getConfigRaw("defaultServerId")?.trim() || DEFAULT_SERVER_ID;
    const servers = this.sql
      .exec<{ server_id: string; name: string; description: string }>(
        "SELECT server_id, name, description FROM servers WHERE enabled = 1 ORDER BY sort_order ASC, server_id ASC",
      )
      .toArray()
      .map((row) => ({
        serverId: row.server_id,
        name: row.name,
        description: row.description,
        isDefault: row.server_id === defaultServerId,
      }));
    const hasR2 = Boolean(this.env.MEDIA_BUCKET);
    const maxAvatarBytes = hasR2 ? 2 * 1024 * 1024 : 256 * 1024;
    const maxItemImageBytes = hasR2 ? 4 * 1024 * 1024 : 512 * 1024;
    return {
      success: true,
      version: this.env.APP_VERSION || "1.1.4-cf.1",
      deploymentMode: "cloudflare-workers",
      mediaMode: hasR2 ? "r2" : "sqlite-blob",
      shopEnabled: this.getBoolConfig("shopEnabled", true),
      statusMonitorEnabled: this.getBoolConfig("statusMonitorEnabled", false),
      defaultServerId,
      servers,
      limits: {
        maxAvatarBytes,
        maxItemImageBytes,
        maxCouponItemAmount: 6400,
        configuredMaxAvatarBytes: maxAvatarBytes,
        configuredMaxItemImageBytes: maxItemImageBytes,
        bodyLimitBytes: 1024 * 1024,
      },
    };
  }

  async getRoutingConfig(): Promise<{
    adminPath: string;
    pluginPublicAccessEnabled: boolean;
    pluginPublicPath: string;
    pluginPublicRequireHTTPS: boolean;
  }> {
    this.trackRequest();
    return {
      adminPath: this.getConfigRaw("adminPath")?.trim() || "/admin",
      pluginPublicAccessEnabled: this.getBoolConfig("pluginPublicAccessEnabled", true),
      pluginPublicPath: this.getConfigRaw("pluginPublicPath")?.trim() || "/plugin-api",
      pluginPublicRequireHTTPS: this.getBoolConfig("pluginPublicRequireHTTPS", true),
    };
  }

  async getAdminStatus(sessionToken?: string): Promise<Record<string, unknown>> {
    this.trackRequest();
    const username = this.getConfigRaw("adminUsername")?.trim() || "";
    const passwordHash = this.getConfigRaw("adminPasswordHash")?.trim() || "";
    const initialized = username !== "" && passwordHash !== "";
    const payload: Record<string, unknown> = {
      success: true,
      initialized,
      version: this.env.APP_VERSION || "1.1.4-cf.1",
      deploymentMode: "cloudflare-workers",
      mediaMode: this.env.MEDIA_BUCKET ? "r2" : "sqlite-blob",
      setupTokenRequired: Boolean(this.env.ADMIN_SETUP_TOKEN?.trim()),
    };
    if (sessionToken) {
      const sess = this.adminSessions.get(sessionToken);
      if (sess && sess.expiresAt > Date.now()) {
        const totpSecret = this.getConfigRaw("adminTOTPSecret")?.trim() || "";
        payload.totpEnabled = totpSecret !== "";
        payload.quota = {
          date: this.quotaDate,
          requests: this.dailyRequests,
          estimatedWrites: this.dailyWrites,
          freeRequestLimit: FREE_DAILY_REQUEST_LIMIT,
          freeWriteLimit: FREE_DAILY_WRITE_LIMIT,
        };
      }
    }
    return payload;
  }

  async setupAdmin(
    username: string,
    passwordHash: string,
    totpSecret?: string,
  ): Promise<{ ok: boolean; status: number; message: string }> {
    this.trackRequest(3);
    const existingUser = this.getConfigRaw("adminUsername")?.trim() || "";
    const existingHash = this.getConfigRaw("adminPasswordHash")?.trim() || "";
    if (existingUser !== "" && existingHash !== "") {
      return { ok: false, status: 409, message: "管理员已初始化" };
    }
    const now = Date.now();
    this.ctx.storage.transactionSync(() => {
      this.sql.exec(
        "INSERT INTO app_config(key, value, updated_at) VALUES('adminUsername', ?, ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at",
        username,
        now,
      );
      this.sql.exec(
        "INSERT INTO app_config(key, value, updated_at) VALUES('adminPasswordHash', ?, ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at",
        passwordHash,
        now,
      );
      if (totpSecret) {
        this.sql.exec(
          "INSERT INTO app_config(key, value, updated_at) VALUES('adminTOTPSecret', ?, ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at",
          totpSecret.toUpperCase().replace(/\s+/g, ""),
          now,
        );
      }
    });
    return { ok: true, status: 200, message: "管理员初始化完成" };
  }

  async getAdminAuthInfo(): Promise<{
    initialized: boolean;
    username: string;
    passwordHash: string;
    totpSecret: string;
  }> {
    this.trackRequest();
    const username = this.getConfigRaw("adminUsername")?.trim() || "";
    const passwordHash = this.getConfigRaw("adminPasswordHash")?.trim() || "";
    const totpSecret = this.getConfigRaw("adminTOTPSecret")?.trim() || "";
    return {
      initialized: username !== "" && passwordHash !== "",
      username,
      passwordHash,
      totpSecret,
    };
  }

  async checkAdminLoginThrottle(clientIp: string): Promise<{ locked: boolean; retryAfterSec: number }> {
    this.trackRequest();
    const rec = this.adminLoginFailures.get(clientIp);
    const now = Date.now();
    if (rec && rec.lockedUntil > now) {
      return { locked: true, retryAfterSec: Math.ceil((rec.lockedUntil - now) / 1000) };
    }
    return { locked: false, retryAfterSec: 0 };
  }

  async recordAdminLoginFailure(clientIp: string): Promise<{ locked: boolean; retryAfterSec: number }> {
    this.trackRequest();
    const now = Date.now();
    const windowMs = 10 * 60 * 1000;
    const lockMs = 15 * 60 * 1000;
    const maxFailures = 10;
    const existing = this.adminLoginFailures.get(clientIp);
    if (!existing || now - existing.windowFrom > windowMs) {
      this.adminLoginFailures.set(clientIp, { count: 1, windowFrom: now, lockedUntil: 0, lastSeen: now });
      return { locked: false, retryAfterSec: 0 };
    }
    existing.count++;
    existing.lastSeen = now;
    if (existing.count >= maxFailures) {
      existing.lockedUntil = now + lockMs;
      return { locked: true, retryAfterSec: Math.ceil(lockMs / 1000) };
    }
    return { locked: false, retryAfterSec: 0 };
  }

  async resetAdminLoginFailure(clientIp: string): Promise<void> {
    this.adminLoginFailures.delete(clientIp);
  }

  async createAdminSession(username: string): Promise<{ session: string; expiresAt: number }> {
    this.trackRequest();
    const token = randomToken(32);
    const expiresAt = Date.now() + DEFAULT_ADMIN_SESSION_TTL_MS;
    this.adminSessions.set(token, { username, expiresAt });
    return { session: token, expiresAt };
  }

  async validateAdminSession(token: string): Promise<{ valid: boolean; username?: string }> {
    this.trackRequest();
    if (!token) return { valid: false };
    const sess = this.adminSessions.get(token);
    if (!sess) return { valid: false };
    if (sess.expiresAt <= Date.now()) {
      this.adminSessions.delete(token);
      return { valid: false };
    }
    return { valid: true, username: sess.username };
  }

  async revokeAdminSession(token: string): Promise<void> {
    this.adminSessions.delete(token);
  }

  async listServers(onlyEnabled = false): Promise<ServerRecord[]> {
    this.trackRequest();
    const query = onlyEnabled
      ? "SELECT server_id, name, description, enabled, sort_order, allowed_cidrs, created_at, updated_at FROM servers WHERE enabled = 1 ORDER BY sort_order ASC, server_id ASC"
      : "SELECT server_id, name, description, enabled, sort_order, allowed_cidrs, created_at, updated_at FROM servers ORDER BY sort_order ASC, server_id ASC";
    return this.sql
      .exec<{
        server_id: string;
        name: string;
        description: string;
        enabled: number;
        sort_order: number;
        allowed_cidrs: string;
        created_at: number;
        updated_at: number;
      }>(query)
      .toArray()
      .map((r) => ({
        serverId: r.server_id,
        name: r.name,
        description: r.description,
        enabled: r.enabled === 1,
        sortOrder: r.sort_order,
        allowedCidrs: r.allowed_cidrs,
        createdAt: r.created_at,
        updatedAt: r.updated_at,
      }));
  }

  async upsertServer(input: {
    serverId: string;
    name: string;
    description?: string;
    enabled?: boolean;
    sortOrder?: number;
    allowedCidrs?: string;
  }): Promise<{ ok: boolean; error?: string; server?: ServerRecord }> {
    this.trackRequest(1);
    const serverId = input.serverId.trim();
    const name = input.name.trim() || serverId;
    if (!serverId || !/^[A-Za-z0-9_.-]{1,64}$/.test(serverId)) {
      return { ok: false, error: "serverId 仅支持字母、数字、点、下划线和连字符（1-64 位）" };
    }
    const allowedCidrs = (input.allowedCidrs ?? "").trim();
    if (allowedCidrs) {
      const parsed = parseAllowedCidrs(allowedCidrs);
      if (!parsed.ok) return { ok: false, error: parsed.error };
    }
    const now = Date.now();
    const enabled = input.enabled === false ? 0 : 1;
    const sortOrder = Number.isFinite(input.sortOrder) ? Math.floor(input.sortOrder!) : 0;
    const description = (input.description ?? "").trim();
    this.sql.exec(
      `INSERT INTO servers(server_id, name, description, enabled, sort_order, allowed_cidrs, created_at, updated_at)
       VALUES(?, ?, ?, ?, ?, ?, ?, ?)
       ON CONFLICT(server_id) DO UPDATE SET
         name = excluded.name,
         description = excluded.description,
         enabled = excluded.enabled,
         sort_order = excluded.sort_order,
         allowed_cidrs = excluded.allowed_cidrs,
         updated_at = excluded.updated_at`,
      serverId,
      name,
      description,
      enabled,
      sortOrder,
      allowedCidrs,
      now,
      now,
    );
    return {
      ok: true,
      server: {
        serverId,
        name,
        description,
        enabled: enabled === 1,
        sortOrder,
        allowedCidrs,
        createdAt: now,
        updatedAt: now,
      },
    };
  }

  async issuePluginToken(
    serverId: string,
    scope: string,
    tokenHash: string,
    secret: string,
    expiresAtMs: number | null,
  ): Promise<{ ok: boolean; error?: string; token?: IssuedPluginToken }> {
    this.trackRequest(1);
    const cleanServerId = serverId.trim();
    if (!cleanServerId || /[\r\n]/.test(cleanServerId)) {
      return { ok: false, error: "server_id 不合法" };
    }
    if (!validScope(scope)) {
      return { ok: false, error: "插件 token 权限范围不合法" };
    }
    const now = Date.now();
    if (expiresAtMs !== null && expiresAtMs <= now) {
      return { ok: false, error: "过期时间必须晚于当前时间" };
    }
    const tokenId = randomIdentifier("pt_");
    this.sql.exec(
      `INSERT INTO plugin_tokens(token_id, server_id, scope, token_hash, created_at, expires_at, revoked_at)
       VALUES(?, ?, ?, ?, ?, ?, NULL)`,
      tokenId,
      cleanServerId,
      scope,
      tokenHash,
      now,
      expiresAtMs,
    );
    return {
      ok: true,
      token: {
        token_id: tokenId,
        server_id: cleanServerId,
        scope,
        secret,
        expires_at: expiresAtMs ? new Date(expiresAtMs).toISOString() : null,
      },
    };
  }

  async listPluginTokens(): Promise<PluginTokenRecord[]> {
    this.trackRequest();
    return this.sql
      .exec<{
        token_id: string;
        server_id: string;
        scope: PluginScope;
        created_at: number;
        expires_at: number | null;
        revoked_at: number | null;
      }>("SELECT token_id, server_id, scope, created_at, expires_at, revoked_at FROM plugin_tokens ORDER BY created_at DESC")
      .toArray();
  }

  async revokePluginToken(tokenId: string): Promise<{ ok: boolean }> {
    this.trackRequest(1);
    const now = Date.now();
    this.sql.exec(
      "UPDATE plugin_tokens SET revoked_at = ? WHERE token_id = ? AND revoked_at IS NULL",
      now,
      tokenId.trim(),
    );
    this.tokenCacheRev++;
    this.tokenCache.clear();
    return { ok: true };
  }

  private getPluginAuthPolicy(): { maxFailures: number; windowMs: number; lockMs: number } {
    return {
      maxFailures: this.getIntConfig("pluginAuthMaxFailures", 15, 1, 200),
      windowMs: this.getIntConfig("pluginAuthFailureWindowSec", 600, 30, 86400) * 1000,
      lockMs: this.getIntConfig("pluginAuthLockSec", 900, 30, 86400) * 1000,
    };
  }

  private checkPluginAuthLocked(clientIp: string): { locked: boolean; retryAfterSec: number } {
    if (!clientIp) return { locked: false, retryAfterSec: 0 };
    const rec = this.pluginAuthFailures.get(clientIp);
    const now = Date.now();
    if (rec && rec.lockedUntil > now) {
      return { locked: true, retryAfterSec: Math.ceil((rec.lockedUntil - now) / 1000) };
    }
    return { locked: false, retryAfterSec: 0 };
  }

  private recordPluginAuthFailure(clientIp: string): { locked: boolean; retryAfterSec: number } {
    if (!clientIp) return { locked: false, retryAfterSec: 0 };
    const now = Date.now();
    const policy = this.getPluginAuthPolicy();
    if (this.pluginAuthFailures.size >= 10_000) {
      for (const [k, v] of this.pluginAuthFailures) {
        if (v.lockedUntil <= now && now - v.lastSeen > policy.windowMs * 2) {
          this.pluginAuthFailures.delete(k);
        }
      }
    }
    const existing = this.pluginAuthFailures.get(clientIp);
    if (!existing || now - existing.windowFrom > policy.windowMs) {
      this.pluginAuthFailures.set(clientIp, { count: 1, windowFrom: now, lockedUntil: 0, lastSeen: now });
      return { locked: false, retryAfterSec: 0 };
    }
    existing.count++;
    existing.lastSeen = now;
    if (existing.count >= policy.maxFailures) {
      existing.lockedUntil = now + policy.lockMs;
      return { locked: true, retryAfterSec: Math.ceil(policy.lockMs / 1000) };
    }
    return { locked: false, retryAfterSec: 0 };
  }

  async authenticatePlugin(
    tokenHash: string | null,
    requiredScopes: PluginScope[],
    clientIp: string,
  ): Promise<PluginAuthResult> {
    this.trackRequest();
    const lockCheck = this.checkPluginAuthLocked(clientIp);
    if (lockCheck.locked) {
      return {
        ok: false,
        status: 429,
        reason: "too_many_auth_failures",
        retryAfterSec: lockCheck.retryAfterSec,
      };
    }
    if (!tokenHash) {
      const fail = this.recordPluginAuthFailure(clientIp);
      if (fail.locked) {
        return { ok: false, status: 429, reason: "too_many_auth_failures", retryAfterSec: fail.retryAfterSec };
      }
      return { ok: false, status: 401, reason: "authentication_failed" };
    }

    const now = Date.now();
    let entry = this.tokenCache.get(tokenHash);
    if (!entry || entry.rev !== this.tokenCacheRev || now - entry.cachedAt >= TOKEN_CACHE_TTL_MS) {
      const rows = this.sql
        .exec<{
          token_id: string;
          server_id: string;
          scope: PluginScope;
          expires_at: number | null;
          revoked_at: number | null;
        }>(
          "SELECT token_id, server_id, scope, expires_at, revoked_at FROM plugin_tokens WHERE token_hash = ? LIMIT 1",
          tokenHash,
        )
        .toArray();
      if (rows.length === 0) {
        const fail = this.recordPluginAuthFailure(clientIp);
        if (fail.locked) {
          return { ok: false, status: 429, reason: "too_many_auth_failures", retryAfterSec: fail.retryAfterSec };
        }
        return { ok: false, status: 401, reason: "authentication_failed" };
      }
      const row = rows[0]!;
      entry = {
        tokenId: row.token_id,
        serverId: row.server_id,
        scope: row.scope,
        expiresAt: row.expires_at,
        revokedAt: row.revoked_at,
        cachedAt: now,
        rev: this.tokenCacheRev,
      };
      if (this.tokenCache.size >= 512) {
        this.tokenCache.clear();
      }
      this.tokenCache.set(tokenHash, entry);
    }

    if (entry.revokedAt !== null || (entry.expiresAt !== null && entry.expiresAt <= now)) {
      const fail = this.recordPluginAuthFailure(clientIp);
      if (fail.locked) {
        return { ok: false, status: 429, reason: "too_many_auth_failures", retryAfterSec: fail.retryAfterSec };
      }
      return { ok: false, status: 401, reason: "authentication_failed" };
    }

    const hasScope = requiredScopes.some((req) => scopeAllows(entry!.scope, req));
    if (!hasScope) {
      return { ok: false, status: 403, reason: "permission_denied" };
    }

    // 鉴权成功，清零失败计数并校验服务器注册/启用与单节点 CIDR 白名单
    this.pluginAuthFailures.delete(clientIp);
    const srvRows = this.sql
      .exec<{ enabled: number; allowed_cidrs: string }>(
        "SELECT enabled, allowed_cidrs FROM servers WHERE server_id = ? LIMIT 1",
        entry.serverId,
      )
      .toArray();
    if (srvRows.length === 0 || srvRows[0]!.enabled !== 1) {
      return { ok: false, status: 403, reason: "server_disabled" };
    }
    const allowedCidrs = srvRows[0]!.allowed_cidrs.trim();
    if (allowedCidrs) {
      const parsed = parseAllowedCidrs(allowedCidrs);
      if (!parsed.ok || !ipMatchesPrefixes(clientIp, parsed.prefixes)) {
        return { ok: false, status: 403, reason: "source_not_allowed" };
      }
    }

    return {
      ok: true,
      status: 200,
      principal: {
        tokenId: entry.tokenId,
        serverId: entry.serverId,
        scope: entry.scope,
      },
    };
  }

  /**
   * 仅更新内存态 NodeTracker，绝不写 SQLite，防止心跳消耗每日 10 万行免费写额度。
   */
  async recordPluginActivity(activity: PluginActivityInput): Promise<void> {
    const now = Date.now();
    const key = activity.serverId.trim();
    if (!key) return;
    const existing = this.pluginNodes.get(key);
    const recentIps = existing?.recentIps ?? new Map<string, number>();
    if (activity.remoteIp) {
      recentIps.set(activity.remoteIp, now);
    }
    for (const [ip, seenAt] of recentIps) {
      if (now - seenAt > MULTI_IP_CONFLICT_WINDOW_MS) {
        recentIps.delete(ip);
      }
    }
    this.pluginNodes.set(key, {
      serverId: key,
      serverVersion: activity.serverVersion || existing?.serverVersion || "",
      pluginVersion: activity.pluginVersion || existing?.pluginVersion || "",
      heartbeatIntervalSeconds:
        clampHeartbeatInterval(activity.heartbeatIntervalSeconds) || existing?.heartbeatIntervalSeconds || 30,
      onlinePlayers: activity.onlinePlayers >= 0 ? activity.onlinePlayers : (existing?.onlinePlayers ?? 0),
      lastRemoteIp: activity.remoteIp || existing?.lastRemoteIp || "",
      lastEvent: activity.event,
      lastSeenAt: now,
      recentIps,
    });
  }

  async getPluginNodes(): Promise<NodeStatus[]> {
    this.trackRequest();
    const now = Date.now();
    const list: NodeStatus[] = [];
    for (const rec of this.pluginNodes.values()) {
      const activeIps: string[] = [];
      for (const [ip, seenAt] of rec.recentIps) {
        if (now - seenAt <= MULTI_IP_CONFLICT_WINDOW_MS) {
          activeIps.push(ip);
        }
      }
      const timeoutMs = Math.max(
        DEFAULT_NODE_HEARTBEAT_TIMEOUT_MS,
        rec.heartbeatIntervalSeconds > 0 ? rec.heartbeatIntervalSeconds * 3 * 1000 : DEFAULT_NODE_HEARTBEAT_TIMEOUT_MS,
      );
      list.push({
        serverId: rec.serverId,
        online: now - rec.lastSeenAt <= timeoutMs,
        transport: "public",
        serverVersion: rec.serverVersion,
        pluginVersion: rec.pluginVersion,
        heartbeatIntervalSeconds: rec.heartbeatIntervalSeconds,
        onlinePlayers: rec.onlinePlayers,
        lastRemoteIp: rec.lastRemoteIp,
        lastEvent: rec.lastEvent,
        lastSeenAt: rec.lastSeenAt,
        multiIpConflict: activeIps.length > 1,
        recentIps: activeIps.sort(),
      });
    }
    return list.sort((a, b) => a.serverId.localeCompare(b.serverId));
  }

  async checkCouponRateLimit(serverId: string): Promise<boolean> {
    const minute = Math.floor(Date.now() / 60_000);
    const current = this.couponRateWindows.get(serverId);
    if (!current || current.minute !== minute) {
      this.couponRateWindows.set(serverId, { minute, count: 1 });
      return true;
    }
    if (current.count >= COUPON_RATE_LIMIT_PER_MIN) {
      return false;
    }
    current.count++;
    return true;
  }

  private accrueOnlineTime(userId: number, serverId: string, startAt: number, endAt: number): void {
    if (endAt <= startAt) return;
    const delta = endAt - startAt;
    const tzOffset = this.getIntConfig("signTimezoneOffset", 8, -12, 14);
    const lastLogin = formatOffsetTimestamp(endAt, tzOffset);
    this.sql.exec(
      "UPDATE users SET online_time_ms = online_time_ms + ?, last_login = ?, updated_at = ? WHERE id = ?",
      delta,
      lastLogin,
      endAt,
      userId,
    );
    this.sql.exec(
      `INSERT INTO user_server_stats(user_id, server_id, online_time_ms, last_login, updated_at)
       VALUES(?, ?, ?, ?, ?)
       ON CONFLICT(user_id, server_id) DO UPDATE SET
         online_time_ms = user_server_stats.online_time_ms + excluded.online_time_ms,
         last_login = excluded.last_login,
         updated_at = excluded.updated_at`,
      userId,
      serverId,
      delta,
      lastLogin,
      endAt,
    );
  }

  async authorizePlayer(
    serverId: string,
    username: string,
    durationMs: number,
  ): Promise<{ ok: boolean; error?: string }> {
    this.trackRequest(1);
    const cleanServerId = serverId.trim() || DEFAULT_SERVER_ID;
    const cleanUser = username.trim();
    if (!cleanUser || durationMs <= 0) {
      return { ok: false, error: "参数无效" };
    }
    const now = Date.now();
    const until = now + durationMs;
    return this.ctx.storage.transactionSync(() => {
      const rows = this.sql
        .exec<{ id: number; status: string }>(
          "SELECT id, status FROM users WHERE name_key = ? LIMIT 1",
          cleanUser.toLowerCase(),
        )
        .toArray();
      if (rows.length === 0) return { ok: false, error: "用户不存在" };
      if (rows[0]!.status !== "active") return { ok: false, error: "账号当前不可登录" };
      this.sql.exec(
        `INSERT INTO plugin_online_sessions(server_id, user_id, authorized_until, login_at, updated_at)
         VALUES(?, ?, ?, NULL, ?)
         ON CONFLICT(server_id, user_id) DO UPDATE SET
           authorized_until = excluded.authorized_until,
           updated_at = excluded.updated_at`,
        cleanServerId,
        rows[0]!.id,
        until,
        now,
      );
      return { ok: true };
    });
  }

  async pluginCheck(
    serverId: string,
    username: string,
  ): Promise<{ allowed: boolean; reason: string; loginAttemptId?: string; expiresAt?: number }> {
    this.trackRequest(1);
    const cleanServerId = serverId.trim();
    const cleanUser = username.trim();
    if (!cleanServerId || !cleanUser) {
      return { allowed: false, reason: "not_authorized" };
    }
    const now = Date.now();
    return this.ctx.storage.transactionSync(() => {
      const rows = this.sql
        .exec<{ id: number; status: string }>(
          `SELECT u.id, u.status
           FROM users u
           JOIN plugin_online_sessions s ON s.user_id = u.id
           WHERE u.name_key = ? AND s.server_id = ? AND s.authorized_until > ?
           LIMIT 1`,
          cleanUser.toLowerCase(),
          cleanServerId,
          now,
        )
        .toArray();
      if (rows.length === 0) {
        return { allowed: false, reason: "not_authorized" };
      }
      const user = rows[0]!;
      if (user.status !== "active") {
        return { allowed: false, reason: accountReason(user.status) };
      }
      const attemptId = randomToken(18);
      const expiresAt = now + LOGIN_ATTEMPT_TTL_MS;
      this.sql.exec(
        "DELETE FROM plugin_login_attempts WHERE server_id = ? AND user_id = ? AND confirmed_at IS NULL",
        cleanServerId,
        user.id,
      );
      this.sql.exec(
        `INSERT INTO plugin_login_attempts(attempt_id, server_id, user_id, expires_at, confirmed_at, created_at)
         VALUES(?, ?, ?, ?, NULL, ?)`,
        attemptId,
        cleanServerId,
        user.id,
        expiresAt,
        now,
      );
      return { allowed: true, reason: "authorized", loginAttemptId: attemptId, expiresAt };
    });
  }

  async pluginJoin(
    serverId: string,
    username: string,
    attemptId: string,
  ): Promise<{ confirmed: boolean; alreadyOpen: boolean; reason: string }> {
    this.trackRequest(2);
    const cleanServerId = serverId.trim();
    const cleanUser = username.trim();
    const cleanAttempt = attemptId.trim();
    if (!cleanServerId || !cleanUser || !cleanAttempt) {
      return { confirmed: false, alreadyOpen: false, reason: "login_attempt_invalid" };
    }
    const now = Date.now();
    return this.ctx.storage.transactionSync(() => {
      const rows = this.sql
        .exec<{
          user_id: number;
          status: string;
          expires_at: number;
          confirmed_at: number | null;
          authorized_until: number;
          login_at: number | null;
          lease_expires_at: number | null;
        }>(
          `SELECT a.user_id, u.status, a.expires_at, a.confirmed_at, s.authorized_until, s.login_at, s.lease_expires_at
           FROM plugin_login_attempts a
           JOIN users u ON u.id = a.user_id
           JOIN plugin_online_sessions s ON s.user_id = u.id AND s.server_id = a.server_id
           WHERE a.attempt_id = ? AND a.server_id = ? AND u.name_key = ?
           LIMIT 1`,
          cleanAttempt,
          cleanServerId,
          cleanUser.toLowerCase(),
        )
        .toArray();
      if (rows.length === 0) {
        return { confirmed: false, alreadyOpen: false, reason: "login_attempt_invalid" };
      }
      const row = rows[0]!;
      if (row.status !== "active") {
        return { confirmed: false, alreadyOpen: false, reason: accountReason(row.status) };
      }
      if (row.expires_at <= now || row.authorized_until <= now) {
        return { confirmed: false, alreadyOpen: false, reason: "login_attempt_invalid" };
      }
      if (row.confirmed_at !== null) {
        if (row.login_at === null || (row.lease_expires_at !== null && row.lease_expires_at <= now)) {
          return { confirmed: false, alreadyOpen: false, reason: "login_attempt_invalid" };
        }
        return { confirmed: true, alreadyOpen: true, reason: "already_open" };
      }
      if (row.login_at !== null) {
        let endAt = now;
        if (row.lease_expires_at !== null && row.lease_expires_at < endAt) {
          endAt = row.lease_expires_at;
        }
        if (endAt > row.login_at) {
          this.accrueOnlineTime(row.user_id, cleanServerId, row.login_at, endAt);
        }
      }
      this.sql.exec(
        "UPDATE plugin_login_attempts SET confirmed_at = ? WHERE attempt_id = ? AND confirmed_at IS NULL",
        now,
        cleanAttempt,
      );
      this.sql.exec(
        `UPDATE plugin_online_sessions
         SET login_at = ?, last_seen_at = ?, lease_expires_at = ?, updated_at = ?
         WHERE server_id = ? AND user_id = ?`,
        now,
        now,
        now + SESSION_LEASE_TTL_MS,
        now,
        cleanServerId,
        row.user_id,
      );
      return { confirmed: true, alreadyOpen: false, reason: "joined" };
    });
  }

  async pluginLogout(
    serverId: string,
    username: string,
  ): Promise<{ alreadyClosed: boolean; authorizationClosed: boolean }> {
    this.trackRequest(2);
    const cleanServerId = serverId.trim();
    const cleanUser = username.trim();
    if (!cleanServerId || !cleanUser) {
      return { alreadyClosed: true, authorizationClosed: false };
    }
    const now = Date.now();
    return this.ctx.storage.transactionSync(() => {
      const rows = this.sql
        .exec<{ id: number; login_at: number | null; lease_expires_at: number | null }>(
          `SELECT u.id, s.login_at, s.lease_expires_at
           FROM users u
           JOIN plugin_online_sessions s ON s.user_id = u.id
           WHERE u.name_key = ? AND s.server_id = ?
           LIMIT 1`,
          cleanUser.toLowerCase(),
          cleanServerId,
        )
        .toArray();
      if (rows.length === 0) {
        return { alreadyClosed: true, authorizationClosed: false };
      }
      const row = rows[0]!;
      const wasOnline = row.login_at !== null;
      if (wasOnline && row.login_at !== null) {
        let endAt = now;
        if (row.lease_expires_at !== null && row.lease_expires_at < endAt) {
          endAt = row.lease_expires_at;
        }
        if (endAt > row.login_at) {
          this.accrueOnlineTime(row.id, cleanServerId, row.login_at, endAt);
        }
      }
      this.sql.exec(
        "DELETE FROM plugin_online_sessions WHERE server_id = ? AND user_id = ?",
        cleanServerId,
        row.id,
      );
      return { alreadyClosed: !wasOnline, authorizationClosed: true };
    });
  }

  async pluginHeartbeat(
    serverId: string,
    usernames: string[],
  ): Promise<{ rejectedPlayers: string[] }> {
    const cleanServerId = serverId.trim();
    const ordered: { name: string; key: string }[] = [];
    const seen = new Set<string>();
    for (const raw of usernames) {
      const name = raw.trim();
      const key = name.toLowerCase();
      if (!name || seen.has(key)) continue;
      seen.add(key);
      ordered.push({ name, key });
    }
    if (ordered.length === 0) {
      this.trackRequest(0);
      return { rejectedPlayers: [] };
    }
    const now = Date.now();
    const nextLease = now + SESSION_LEASE_TTL_MS;
    const rejectedPlayers: string[] = [];
    let writeCount = 0;

    this.ctx.storage.transactionSync(() => {
      for (const item of ordered) {
        const rows = this.sql
          .exec<{
            id: number;
            status: string;
            login_at: number | null;
            last_seen_at: number | null;
            lease_expires_at: number | null;
          }>(
            `SELECT u.id, u.status, s.login_at, s.last_seen_at, s.lease_expires_at
             FROM users u
             JOIN plugin_online_sessions s ON s.user_id = u.id
             WHERE s.server_id = ? AND u.name_key = ?
             LIMIT 1`,
            cleanServerId,
            item.key,
          )
          .toArray();
        if (rows.length === 0 || rows[0]!.status !== "active") {
          rejectedPlayers.push(item.name);
          continue;
        }
        const rec = rows[0]!;
        if (rec.last_seen_at === null || rec.lease_expires_at === null) {
          continue;
        }
        if (rec.login_at !== null && rec.lease_expires_at > now) {
          // 仅在剩余租约不足 60 秒时才写盘续租，大幅减少高频心跳写入
          if (rec.lease_expires_at - now < 60_000) {
            this.sql.exec(
              "UPDATE plugin_online_sessions SET last_seen_at = ?, lease_expires_at = ?, updated_at = ? WHERE server_id = ? AND user_id = ?",
              now,
              nextLease,
              now,
              cleanServerId,
              rec.id,
            );
            writeCount++;
          }
          continue;
        }
        if (rec.login_at !== null && rec.lease_expires_at > rec.login_at) {
          this.accrueOnlineTime(rec.id, cleanServerId, rec.login_at, rec.lease_expires_at);
          writeCount += 2;
        }
        this.sql.exec(
          "UPDATE plugin_online_sessions SET login_at = ?, last_seen_at = ?, lease_expires_at = ?, updated_at = ? WHERE server_id = ? AND user_id = ?",
          now,
          now,
          nextLease,
          now,
          cleanServerId,
          rec.id,
        );
        writeCount++;
      }
    });
    this.trackRequest(writeCount);
    return { rejectedPlayers };
  }

  async pluginUseCoupon(
    serverId: string,
    username: string,
    code: string,
    requestId: string,
    payloadHash: string,
  ): Promise<CouponResult> {
    this.trackRequest(3);
    const cleanServerId = serverId.trim();
    const cleanUser = username.trim();
    const cleanCode = code.trim().toUpperCase();
    const cleanReqId = requestId.trim();
    const now = Date.now();

    return this.ctx.storage.transactionSync(() => {
      const existing = this.sql
        .exec<{ payload_hash: string; status_code: number; response_json: string }>(
          "SELECT payload_hash, status_code, response_json FROM plugin_coupon_requests WHERE server_id = ? AND request_id = ? LIMIT 1",
          cleanServerId,
          cleanReqId,
        )
        .toArray();
      if (existing.length > 0) {
        const rec = existing[0]!;
        if (rec.payload_hash !== payloadHash) {
          return { accepted: false, message: "request_id_conflict", items: [], httpStatus: 409 };
        }
        const snap = JSON.parse(rec.response_json) as {
          accepted: boolean;
          message: string;
          items: CouponReward[];
        };
        return {
          accepted: snap.accepted,
          message: snap.message,
          items: snap.items ?? [],
          httpStatus: rec.status_code,
        };
      }

      const result = this.consumeCouponTx(cleanServerId, cleanUser, cleanCode, now);
      const snapshotJson = JSON.stringify({
        accepted: result.accepted,
        message: result.message,
        items: result.items,
      });
      this.sql.exec(
        `INSERT INTO plugin_coupon_requests(server_id, request_id, payload_hash, status_code, response_json, created_at)
         VALUES(?, ?, ?, ?, ?, ?)`,
        cleanServerId,
        cleanReqId,
        payloadHash,
        result.httpStatus,
        snapshotJson,
        now,
      );
      return result;
    });
  }

  private consumeCouponTx(
    serverId: string,
    username: string,
    code: string,
    now: number,
  ): CouponResult {
    const deny = (message: string): CouponResult => ({
      accepted: false,
      message,
      items: [],
      httpStatus: 200,
    });
    const rows = this.sql
      .exec<{
        designated_player: string | null;
        expires_at: string;
        one_time_use: number;
        used: number;
        server_id: string;
      }>(
        "SELECT designated_player, expires_at, one_time_use, used, COALESCE(server_id, '') AS server_id FROM coupons WHERE code = ? LIMIT 1",
        code,
      )
      .toArray();
    if (rows.length === 0) return deny("兑换码无效");
    const coupon = rows[0]!;
    const couponServerId = coupon.server_id.trim();
    if (
      couponServerId !== "" &&
      couponServerId !== "*" &&
      couponServerId.toLowerCase() !== serverId.toLowerCase()
    ) {
      return deny(`该兑换码仅限服务器 ${couponServerId} 使用`);
    }
    const expiryMs = Date.parse(coupon.expires_at);
    if (!Number.isFinite(expiryMs) || expiryMs <= now) {
      return deny("兑换码已过期");
    }
    if (
      coupon.designated_player &&
      coupon.designated_player.trim() !== "" &&
      coupon.designated_player.trim().toLowerCase() !== username.toLowerCase()
    ) {
      return deny("该兑换码不属于您");
    }
    if (coupon.one_time_use === 1 && coupon.used === 1) {
      return deny("兑换码已被使用");
    }
    const usernameKey = username.toLowerCase();
    const usedBefore = this.sql
      .exec<{ ok: number }>(
        "SELECT 1 AS ok FROM coupon_usages WHERE coupon_code = ? AND username_key = ? LIMIT 1",
        code,
        usernameKey,
      )
      .toArray();
    if (usedBefore.length > 0) {
      return deny("您已使用过该兑换码");
    }
    const items = this.sql
      .exec<{ item_id: string; amount: number }>(
        "SELECT item_id, amount FROM coupon_items WHERE coupon_code = ? ORDER BY position ASC",
        code,
      )
      .toArray()
      .map((r) => ({ itemId: r.item_id, amount: r.amount }));
    if (items.length === 0) {
      return deny("兑换码没有可发放物品");
    }
    if (coupon.one_time_use === 1) {
      this.sql.exec("UPDATE coupons SET used = 1, updated_at = ? WHERE code = ? AND used = 0", now, code);
    }
    this.sql.exec(
      "INSERT INTO coupon_usages(coupon_code, username_key, username, used_at) VALUES(?, ?, ?, ?)",
      code,
      usernameKey,
      username,
      now,
    );
    return { accepted: true, message: "兑换成功", items, httpStatus: 200 };
  }

  async pluginSyncItems(
    serverId: string,
    serverVersion: string,
    items: string[],
  ): Promise<{ ok: boolean; count: number; error?: string }> {
    this.trackRequest(2);
    const seen = new Set<string>();
    const normalized: string[] = [];
    for (const raw of items) {
      let cleaned = raw.trim().toLowerCase().replace(/\s+/g, "_");
      if (!cleaned || cleaned.split(":").length > 2 || !PLUGIN_ITEM_ID_PATTERN.test(cleaned)) {
        continue;
      }
      if (!cleaned.includes(":")) {
        cleaned = `minecraft:${cleaned}`;
      }
      if (seen.has(cleaned)) continue;
      seen.add(cleaned);
      normalized.push(cleaned);
    }
    if (normalized.length === 0) {
      return { ok: false, count: 0, error: "没有有效的物品 ID" };
    }
    normalized.sort();
    const targetServerId = serverId.trim() || DEFAULT_SERVER_ID;
    const detail = (serverVersion.trim().slice(0, 96) || targetServerId || "Minecraft 插件");
    const now = Date.now();
    const itemsJson = JSON.stringify(normalized);

    this.ctx.storage.transactionSync(() => {
      const srvExists = this.sql
        .exec<{ ok: number }>("SELECT 1 AS ok FROM servers WHERE server_id = ? LIMIT 1", targetServerId)
        .toArray();
      if (srvExists.length > 0) {
        this.sql.exec(
          `INSERT INTO server_item_catalogs(server_id, source, source_detail, items_json, updated_at)
           VALUES(?, 'plugin', ?, ?, ?)
           ON CONFLICT(server_id) DO UPDATE SET
             source = excluded.source,
             source_detail = excluded.source_detail,
             items_json = excluded.items_json,
             updated_at = excluded.updated_at`,
          targetServerId,
          detail,
          itemsJson,
          now,
        );
      }
      const defaultId = this.getConfigRaw("defaultServerId")?.trim() || DEFAULT_SERVER_ID;
      if (srvExists.length === 0 || targetServerId === defaultId || targetServerId === DEFAULT_SERVER_ID) {
        const payload = JSON.stringify({
          items: normalized,
          source: "plugin",
          sourceDetail: detail,
          serverId: targetServerId,
          updatedAt: new Date(now).toISOString(),
        });
        this.sql.exec(
          `INSERT INTO app_config(key, value, updated_at) VALUES('minecraftItemsCatalog', ?, ?)
           ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
          payload,
          now,
        );
      }
    });
    return { ok: true, count: normalized.length };
  }

  /**
   * 创建玩家与兑换码的基础领域方法（Phase 1 供测试调用，Phase 2 复用于注册/管理后台）。
   */
  async createUser(input: {
    name: string;
    uuid: string;
    passwordHash: string;
    email: string;
    status?: "active" | "inactive" | "banned";
  }): Promise<{ ok: boolean; userId?: number; error?: string }> {
    this.trackRequest(2);
    const now = Date.now();
    const status = input.status ?? "active";
    const joinDate = new Date(now).toISOString();
    return this.ctx.storage.transactionSync(() => {
      this.sql.exec(
        `INSERT INTO users(name, name_key, uuid, password_hash, email, email_key, status, join_date, online_time_ms, created_at, updated_at)
         VALUES(?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?)`,
        input.name.trim(),
        input.name.trim().toLowerCase(),
        input.uuid.trim(),
        input.passwordHash,
        input.email.trim(),
        input.email.trim().toLowerCase(),
        status,
        joinDate,
        now,
        now,
      );
      const idRow = this.sql.exec<{ id: number }>("SELECT last_insert_rowid() AS id").one();
      this.sql.exec(
        "INSERT OR IGNORE INTO sign_accounts(user_id, total_days, consecutive_days, points, updated_at) VALUES(?, 0, 0, 0, ?)",
        idRow.id,
        now,
      );
      return { ok: true, userId: idRow.id };
    });
  }

  async createCoupon(input: {
    code: string;
    type?: "item" | "bundle";
    designatedPlayer?: string | null;
    expiresAt: string;
    oneTimeUse: boolean;
    serverId?: string;
    items: CouponReward[];
  }): Promise<{ ok: boolean }> {
    this.trackRequest(1 + input.items.length);
    const now = Date.now();
    const code = input.code.trim().toUpperCase();
    this.ctx.storage.transactionSync(() => {
      this.sql.exec(
        `INSERT INTO coupons(code, type, designated_player, expires_at, one_time_use, used, server_id, created_at, updated_at)
         VALUES(?, ?, ?, ?, ?, 0, ?, ?, ?)`,
        code,
        input.type ?? (input.items.length > 1 ? "bundle" : "item"),
        input.designatedPlayer ?? null,
        input.expiresAt,
        input.oneTimeUse ? 1 : 0,
        (input.serverId ?? "").trim(),
        new Date(now).toISOString(),
        now,
      );
      input.items.forEach((item, idx) => {
        this.sql.exec(
          "INSERT INTO coupon_items(coupon_code, position, item_id, amount) VALUES(?, ?, ?, ?)",
          code,
          idx,
          item.itemId,
          item.amount,
        );
      });
    });
    return { ok: true };
  }

  // ========================
  // Phase 2: 媒体 BLOB 存储（无 R2 时的 200MB 护栏回退）
  // ========================

  async putMediaBlob(input: {
    key: string;
    kind: "avatar" | "item";
    contentType: string;
    data: Uint8Array;
  }): Promise<{ ok: boolean; error?: string }> {
    this.trackRequest(1);
    const now = Date.now();
    const sizeBytes = input.data.byteLength;
    return this.ctx.storage.transactionSync(() => {
      const sumRow = this.sql
        .exec<{ total: number | null }>(
          "SELECT SUM(size_bytes) AS total FROM media_blobs WHERE key <> ?",
          input.key,
        )
        .one();
      const currentTotal = Number(sumRow.total ?? 0);
      if (currentTotal + sizeBytes > MEDIA_BLOB_MAX_TOTAL_BYTES) {
        return {
          ok: false,
          error: "内置媒体存储空间已达到 200 MB 安全上限，请清理旧图或绑定 Cloudflare R2",
        };
      }
      this.sql.exec(
        `INSERT INTO media_blobs(key, content_type, size_bytes, data, updated_at)
         VALUES(?, ?, ?, ?, ?)
         ON CONFLICT(key) DO UPDATE SET
           content_type = excluded.content_type,
           size_bytes = excluded.size_bytes,
           data = excluded.data,
           updated_at = excluded.updated_at`,
        input.key,
        input.contentType,
        sizeBytes,
        input.data,
        now,
      );
      return { ok: true };
    });
  }

  async getMediaBlob(key: string): Promise<{
    contentType: string;
    data: Uint8Array;
    sizeBytes: number;
    updatedAt: number;
  } | null> {
    this.trackRequest();
    const rows = this.sql
      .exec<{ content_type: string; data: ArrayBuffer; size_bytes: number; updated_at: number }>(
        "SELECT content_type, data, size_bytes, updated_at FROM media_blobs WHERE key = ? LIMIT 1",
        key,
      )
      .toArray();
    if (rows.length === 0) return null;
    const row = rows[0]!;
    return {
      contentType: row.content_type,
      data: new Uint8Array(row.data),
      sizeBytes: row.size_bytes,
      updatedAt: row.updated_at,
    };
  }

  async getOnlineMode(): Promise<boolean> {
    this.trackRequest();
    return this.getBoolConfig("onlineMode", false);
  }

  async deleteMediaBlob(key: string): Promise<void> {
    this.trackRequest(1);
    this.sql.exec("DELETE FROM media_blobs WHERE key = ?", key);
  }

  // ========================
  // Phase 2: 玩家门户认证与会话
  // ========================

  async getUserAuthByName(username: string): Promise<{
    id: number;
    name: string;
    passwordHash: string;
    status: string;
    email: string;
    avatarFilename: string | null;
  } | null> {
    this.trackRequest();
    const rows = this.sql
      .exec<{
        id: number;
        name: string;
        password_hash: string;
        status: string;
        email: string;
        avatar_filename: string | null;
      }>(
        "SELECT id, name, password_hash, status, email, avatar_filename FROM users WHERE name_key = ? LIMIT 1",
        username.trim().toLowerCase(),
      )
      .toArray();
    if (rows.length === 0) return null;
    const row = rows[0]!;
    return {
      id: row.id,
      name: row.name,
      passwordHash: row.password_hash,
      status: row.status,
      email: row.email,
      avatarFilename: row.avatar_filename,
    };
  }

  async checkWebLoginThrottle(clientIp: string, username: string): Promise<{ locked: boolean; retryAfterSec: number }> {
    this.trackRequest();
    if (!this.getBoolConfig("webLoginThrottleEnabled", true)) {
      return { locked: false, retryAfterSec: 0 };
    }
    const now = Date.now();
    const keys = [`ip:${clientIp}`, `user:${username.trim().toLowerCase()}`];
    let maxRetry = 0;
    for (const k of keys) {
      const rec = this.webLoginFailures.get(k);
      if (rec && rec.lockedUntil > now) {
        maxRetry = Math.max(maxRetry, Math.ceil((rec.lockedUntil - now) / 1000));
      }
    }
    return maxRetry > 0 ? { locked: true, retryAfterSec: maxRetry } : { locked: false, retryAfterSec: 0 };
  }

  async recordWebLoginFailure(clientIp: string, username: string): Promise<{ locked: boolean; retryAfterSec: number }> {
    this.trackRequest();
    if (!this.getBoolConfig("webLoginThrottleEnabled", true)) {
      return { locked: false, retryAfterSec: 0 };
    }
    const now = Date.now();
    const windowMs = this.getIntConfig("webLoginFailureWindowSec", 600, 30, 86400) * 1000;
    const lockMs = this.getIntConfig("webLoginLockSec", 900, 30, 86400) * 1000;
    const ipMax = this.getIntConfig("webLoginMaxFailures", 8, 1, 200);
    const accMax = this.getIntConfig("webAccountMaxFailures", 16, 1, 500);

    const targets: Array<[string, number]> = [
      [`ip:${clientIp}`, ipMax],
      [`user:${username.trim().toLowerCase()}`, accMax],
    ];
    let maxRetry = 0;
    for (const [key, maxFail] of targets) {
      const rec = this.webLoginFailures.get(key);
      if (!rec || now - rec.windowFrom > windowMs) {
        this.webLoginFailures.set(key, { count: 1, windowFrom: now, lockedUntil: 0, lastSeen: now });
      } else {
        rec.count++;
        rec.lastSeen = now;
        if (rec.count >= maxFail) {
          rec.lockedUntil = now + lockMs;
          maxRetry = Math.max(maxRetry, Math.ceil(lockMs / 1000));
        }
      }
    }
    return maxRetry > 0 ? { locked: true, retryAfterSec: maxRetry } : { locked: false, retryAfterSec: 0 };
  }

  async clearWebLoginFailures(clientIp: string, username: string): Promise<void> {
    this.webLoginFailures.delete(`ip:${clientIp}`);
    this.webLoginFailures.delete(`user:${username.trim().toLowerCase()}`);
  }

  async getLoginSecurityFlags(): Promise<{ hideLoginUserEnumeration: boolean; minPasswordLength: number }> {
    this.trackRequest();
    return {
      hideLoginUserEnumeration: this.getBoolConfig("hideLoginUserEnumeration", true),
      minPasswordLength: this.getIntConfig("minPasswordLength", 6, 6, 64),
    };
  }

  private revokeUserWebSessionsInMemory(username: string): void {
    const target = username.trim().toLowerCase();
    for (const [token, entry] of this.webSessions) {
      if (entry.username.toLowerCase() === target) {
        this.webSessions.delete(token);
      }
    }
  }

  async createWebSession(userId: number, canonicalName: string): Promise<{ session: string; username: string; expiresAt: number }> {
    this.trackRequest(1);
    const now = Date.now();
    const maxSessions = this.getIntConfig("maxSessionsPerUser", 5, 1, 50);
    const lower = canonicalName.toLowerCase();

    // 清理过期并按单用户最大会话数淘汰最早会话
    const userTokens: Array<{ token: string; expiresAt: number }> = [];
    for (const [tok, entry] of this.webSessions) {
      if (entry.expiresAt <= now) {
        this.webSessions.delete(tok);
      } else if (entry.username.toLowerCase() === lower) {
        userTokens.push({ token: tok, expiresAt: entry.expiresAt });
      }
    }
    if (userTokens.length >= maxSessions) {
      userTokens.sort((a, b) => a.expiresAt - b.expiresAt);
      const toRemove = userTokens.length - maxSessions + 1;
      for (let i = 0; i < toRemove; i++) {
        this.webSessions.delete(userTokens[i]!.token);
      }
    }

    const token = randomToken(32);
    const expiresAt = now + DEFAULT_WEB_SESSION_TTL_MS;
    this.webSessions.set(token, { username: canonicalName, expiresAt });

    const offset = this.getIntConfig("signTimezoneOffset", 8, -12, 14);
    this.sql.exec(
      "UPDATE users SET last_login = ?, updated_at = ? WHERE id = ?",
      formatOffsetTimestamp(now, offset),
      now,
      userId,
    );
    return { session: token, username: canonicalName, expiresAt };
  }

  async validateWebSession(token: string): Promise<{ valid: boolean; username?: string; userId?: number }> {
    this.trackRequest();
    if (!token) return { valid: false };
    const entry = this.webSessions.get(token);
    if (!entry) return { valid: false };
    if (entry.expiresAt <= Date.now()) {
      this.webSessions.delete(token);
      return { valid: false };
    }
    const rows = this.sql
      .exec<{ id: number; name: string; status: string }>(
        "SELECT id, name, status FROM users WHERE name_key = ? LIMIT 1",
        entry.username.toLowerCase(),
      )
      .toArray();
    if (rows.length === 0 || rows[0]!.status !== "active") {
      this.revokeUserWebSessionsInMemory(entry.username);
      return { valid: false };
    }
    return { valid: true, username: rows[0]!.name, userId: rows[0]!.id };
  }

  async revokeWebSession(token: string): Promise<void> {
    this.webSessions.delete(token);
  }

  async getUserInfo(username: string): Promise<Record<string, unknown> | null> {
    this.trackRequest();
    const now = Date.now();
    const offset = this.getIntConfig("signTimezoneOffset", 8, -12, 14);
    const defaultServerId = this.getConfigRaw("defaultServerId")?.trim() || DEFAULT_SERVER_ID;

    const rows = this.sql
      .exec<{
        id: number;
        name: string;
        status: string;
        join_date: string;
        online_time_ms: number;
        last_login: string | null;
        avatar_filename: string | null;
        points: number;
      }>(
        `SELECT u.id, u.name, u.status, u.join_date, u.online_time_ms, u.last_login, u.avatar_filename,
                COALESCE(sa.points, 0) AS points
         FROM users u
         LEFT JOIN sign_accounts sa ON sa.user_id = u.id
         WHERE u.name_key = ? LIMIT 1`,
        username.trim().toLowerCase(),
      )
      .toArray();
    if (rows.length === 0) return null;
    const u = rows[0]!;
    if (u.status !== "active") {
      this.revokeUserWebSessionsInMemory(u.name);
      return null;
    }

    const serverStatuses: Record<string, string> = {};
    const enabledServers = this.sql
      .exec<{ server_id: string }>("SELECT server_id FROM servers WHERE enabled = 1 ORDER BY sort_order ASC, server_id ASC")
      .toArray();
    for (const s of enabledServers) {
      serverStatuses[s.server_id] = "offline";
    }

    let serverStatus = "offline";
    const posRows = this.sql
      .exec<{ server_id: string; lease_expires_at: number | null; authorized_until: number | null }>(
        "SELECT server_id, lease_expires_at, authorized_until FROM plugin_online_sessions WHERE user_id = ?",
        u.id,
      )
      .toArray();
    for (const pos of posRows) {
      let st = "offline";
      if (pos.lease_expires_at !== null && pos.lease_expires_at > now) {
        st = "online";
        serverStatus = "online";
      } else if (pos.authorized_until !== null && pos.authorized_until > now) {
        st = "authorized";
        if (serverStatus !== "online") serverStatus = "authorized";
      }
      serverStatuses[pos.server_id] = st;
    }
    if (!serverStatuses[defaultServerId]) {
      serverStatuses[defaultServerId] = serverStatus;
    }

    return {
      success: true,
      username: u.name,
      points: u.points,
      joinDate: u.join_date,
      onlineTime: u.online_time_ms,
      lastLogin: displayLastLogin(u.last_login, offset),
      avatarPath: u.avatar_filename ? `/avatars/${u.avatar_filename}` : null,
      serverStatus,
      serverStatuses,
    };
  }

  async updateUserPassword(username: string, newPasswordHash: string): Promise<{ ok: boolean; message: string }> {
    this.trackRequest(1);
    const now = Date.now();
    const res = this.sql.exec(
      "UPDATE users SET password_hash = ?, updated_at = ? WHERE name_key = ?",
      newPasswordHash,
      now,
      username.trim().toLowerCase(),
    );
    if (res.rowsWritten === 0) {
      return { ok: false, message: "用户不存在" };
    }
    this.revokeUserWebSessionsInMemory(username);
    return { ok: true, message: "密码修改成功" };
  }

  async updateUserAvatar(username: string, filename: string): Promise<{ ok: boolean; oldAvatar: string | null }> {
    this.trackRequest(1);
    const key = username.trim().toLowerCase();
    const rows = this.sql
      .exec<{ avatar_filename: string | null }>("SELECT avatar_filename FROM users WHERE name_key = ? LIMIT 1", key)
      .toArray();
    if (rows.length === 0) return { ok: false, oldAvatar: null };
    const oldAvatar = rows[0]!.avatar_filename;
    this.sql.exec("UPDATE users SET avatar_filename = ?, updated_at = ? WHERE name_key = ?", filename, Date.now(), key);
    this.leaderboardCache = null;
    return { ok: true, oldAvatar };
  }

  // ========================
  // Phase 2: 邮箱注册 / 找回密码验证码（内存态，零无效写库）
  // ========================

  async getMailConfig(): Promise<MailConfig> {
    this.trackRequest();
    const providerRaw = (this.getConfigRaw("mailProvider") || "disabled").trim().toLowerCase();
    const provider: MailConfig["provider"] =
      providerRaw === "resend" || providerRaw === "webhook" ? providerRaw : "disabled";
    const enabled = this.getBoolConfig("mailEnabled", provider !== "disabled") && provider !== "disabled";
    return {
      provider,
      enabled,
      fromName: this.getConfigRaw("mailFromName")?.trim() || "Gbcserver-Go",
      fromAddress: this.getConfigRaw("mailFromAddress")?.trim() || "",
      apiKey: this.getConfigRaw("mailApiKey")?.trim() || "",
      webhookUrl: this.getConfigRaw("mailWebhookUrl")?.trim() || "",
      webhookSecret: this.getConfigRaw("mailWebhookSecret")?.trim() || "",
      templatesJson: this.getConfigRaw("mailTemplates") || "",
    };
  }

  async beginRegisterVerification(input: {
    username: string;
    email: string;
    passwordHash: string;
  }): Promise<{ ok: boolean; message?: string; code?: string; ttlMinutes?: number; mailConfig?: MailConfig }> {
    this.trackRequest();
    const username = input.username.trim();
    const email = input.email.trim();
    if (!MINECRAFT_NAME_PATTERN.test(username) || username.toLowerCase() === "admin") {
      return { ok: false, message: "用户名格式不合法（3-16位字母、数字或下划线）" };
    }
    if (!EMAIL_PATTERN.test(email)) {
      return { ok: false, message: "邮箱格式不正确" };
    }

    const now = Date.now();
    const cooldownSec = this.getIntConfig("mailSendCooldownSec", 60, 10, 3600);
    const cooldownKey = `register:${email.toLowerCase()}`;
    const nextAllowed = this.mailCooldowns.get(cooldownKey) ?? 0;
    if (nextAllowed > now) {
      const wait = Math.ceil((nextAllowed - now) / 1000);
      return { ok: false, message: `发送过于频繁，请在 ${wait} 秒后重试` };
    }

    const exists = this.sql
      .exec<{ cnt: number }>(
        "SELECT COUNT(*) AS cnt FROM users WHERE name_key = ? OR email_key = ?",
        username.toLowerCase(),
        email.toLowerCase(),
      )
      .one();
    if (exists.cnt > 0) {
      return { ok: false, message: "用户名或邮箱已被注册" };
    }

    const ttlSec = this.getIntConfig("verifyCodeTTLSec", 600, 60, 3600);
    const code = randomDigits(6);
    this.pendingVerifications.set(`register:${username.toLowerCase()}`, {
      scene: "register",
      username,
      email,
      passwordHash: input.passwordHash,
      code,
      expiresAt: now + ttlSec * 1000,
      attempts: 0,
    });
    this.mailCooldowns.set(cooldownKey, now + cooldownSec * 1000);

    return {
      ok: true,
      code,
      ttlMinutes: Math.max(1, Math.round(ttlSec / 60)),
      mailConfig: await this.getMailConfig(),
    };
  }

  async completeRegisterVerification(input: {
    username: string;
    code: string;
    uuid: string;
  }): Promise<{ ok: boolean; message: string }> {
    this.trackRequest(2);
    const key = `register:${input.username.trim().toLowerCase()}`;
    const pending = this.pendingVerifications.get(key);
    const now = Date.now();
    if (!pending || pending.expiresAt <= now) {
      this.pendingVerifications.delete(key);
      return { ok: false, message: "验证码不存在或已过期" };
    }
    const maxFailures = this.getIntConfig("verifyMaxFailures", 5, 1, 20);
    if (pending.code !== input.code.trim()) {
      pending.attempts++;
      if (pending.attempts >= maxFailures) {
        this.pendingVerifications.delete(key);
        return { ok: false, message: "验证码错误次数过多，请重新获取" };
      }
      return { ok: false, message: "验证码错误" };
    }

    const offset = this.getIntConfig("signTimezoneOffset", 8, -12, 14);
    try {
      this.ctx.storage.transactionSync(() => {
        this.sql.exec(
          `INSERT INTO users(name, name_key, uuid, password_hash, email, email_key, status, join_date, online_time_ms, created_at, updated_at)
           VALUES(?, ?, ?, ?, ?, ?, 'inactive', ?, 0, ?, ?)`,
          pending.username,
          pending.username.toLowerCase(),
          input.uuid,
          pending.passwordHash!,
          pending.email,
          pending.email.toLowerCase(),
          formatOffsetDate(now, offset),
          now,
          now,
        );
        const idRow = this.sql.exec<{ id: number }>("SELECT last_insert_rowid() AS id").one();
        this.sql.exec(
          "INSERT OR IGNORE INTO sign_accounts(user_id, total_days, consecutive_days, last_sign, points, updated_at) VALUES(?, 0, 0, NULL, 0, ?)",
          idRow.id,
          now,
        );
      });
    } catch {
      return { ok: false, message: "用户名、邮箱或 UUID 已被使用" };
    }
    this.pendingVerifications.delete(key);
    return { ok: true, message: "注册成功，请等待管理员激活账号" };
  }

  async beginResetVerification(input: {
    username: string;
    email: string;
  }): Promise<{ ok: boolean; message?: string; code?: string; ttlMinutes?: number; mailConfig?: MailConfig }> {
    this.trackRequest();
    const username = input.username.trim();
    const email = input.email.trim();
    const now = Date.now();
    const cooldownSec = this.getIntConfig("mailSendCooldownSec", 60, 10, 3600);
    const cooldownKey = `reset:${email.toLowerCase()}`;
    const nextAllowed = this.mailCooldowns.get(cooldownKey) ?? 0;
    if (nextAllowed > now) {
      const wait = Math.ceil((nextAllowed - now) / 1000);
      return { ok: false, message: `发送过于频繁，请在 ${wait} 秒后重试` };
    }

    const rows = this.sql
      .exec<{ name: string; email_key: string }>(
        "SELECT name, email_key FROM users WHERE name_key = ? LIMIT 1",
        username.toLowerCase(),
      )
      .toArray();
    if (rows.length === 0 || rows[0]!.email_key !== email.toLowerCase()) {
      return { ok: false, message: "用户名与邮箱不匹配" };
    }

    const ttlSec = this.getIntConfig("verifyCodeTTLSec", 600, 60, 3600);
    const code = randomDigits(6);
    this.pendingVerifications.set(`reset:${username.toLowerCase()}`, {
      scene: "reset",
      username: rows[0]!.name,
      email,
      code,
      expiresAt: now + ttlSec * 1000,
      attempts: 0,
    });
    this.mailCooldowns.set(cooldownKey, now + cooldownSec * 1000);

    return {
      ok: true,
      code,
      ttlMinutes: Math.max(1, Math.round(ttlSec / 60)),
      mailConfig: await this.getMailConfig(),
    };
  }

  async completeResetVerification(input: {
    username: string;
    code: string;
    newPasswordHash: string;
  }): Promise<{ ok: boolean; message: string }> {
    this.trackRequest(1);
    const key = `reset:${input.username.trim().toLowerCase()}`;
    const pending = this.pendingVerifications.get(key);
    const now = Date.now();
    if (!pending || pending.expiresAt <= now) {
      this.pendingVerifications.delete(key);
      return { ok: false, message: "验证码不存在或已过期" };
    }
    const maxFailures = this.getIntConfig("verifyMaxFailures", 5, 1, 20);
    if (pending.code !== input.code.trim()) {
      pending.attempts++;
      if (pending.attempts >= maxFailures) {
        this.pendingVerifications.delete(key);
        return { ok: false, message: "验证码错误次数过多，请重新获取" };
      }
      return { ok: false, message: "验证码错误" };
    }
    this.sql.exec(
      "UPDATE users SET password_hash = ?, updated_at = ? WHERE name_key = ?",
      input.newPasswordHash,
      now,
      pending.username.toLowerCase(),
    );
    this.pendingVerifications.delete(key);
    this.revokeUserWebSessionsInMemory(pending.username);
    return { ok: true, message: "密码重置成功，请使用新密码登录" };
  }

  // ========================
  // Phase 2: 签到、签到历史与排行榜
  // ========================

  private readSignState(userId: number, today: string, offsetHours: number): Record<string, unknown> {
    const accRows = this.sql
      .exec<{ total_days: number; consecutive_days: number; last_sign: string | null; points: number }>(
        "SELECT total_days, consecutive_days, last_sign, points FROM sign_accounts WHERE user_id = ? LIMIT 1",
        userId,
      )
      .toArray();
    const acc = accRows[0] ?? { total_days: 0, consecutive_days: 0, last_sign: null, points: 0 };
    const histRows = this.sql
      .exec<{ sign_date: string }>("SELECT sign_date FROM sign_history WHERE user_id = ? ORDER BY sign_date", userId)
      .toArray();
    const signHistory: Record<string, boolean> = {};
    for (const r of histRows) {
      signHistory[r.sign_date] = true;
    }
    return {
      today,
      timezoneOffsetHours: offsetHours,
      signHistory,
      consecutiveDays: acc.consecutive_days,
      totalDays: acc.total_days,
      points: acc.points,
      lastSign: acc.last_sign || "",
    };
  }

  async performSignIn(userId: number): Promise<Record<string, unknown>> {
    this.trackRequest(2);
    const now = Date.now();
    const offset = this.getIntConfig("signTimezoneOffset", 8, -12, 14);
    const today = formatOffsetDate(now, offset);
    const yesterday = formatOffsetDate(now - 24 * 3600 * 1000, offset);

    const outcome = this.ctx.storage.transactionSync(() => {
      const existing = this.sql
        .exec<{ cnt: number }>(
          "SELECT COUNT(*) AS cnt FROM sign_history WHERE user_id = ? AND sign_date = ?",
          userId,
          today,
        )
        .one();
      if (existing.cnt > 0) {
        return { alreadySigned: true, awarded: 0, totalPoints: 0 };
      }

      const accRows = this.sql
        .exec<{ total_days: number; consecutive_days: number; last_sign: string | null; points: number }>(
          "SELECT total_days, consecutive_days, last_sign, points FROM sign_accounts WHERE user_id = ? LIMIT 1",
          userId,
        )
        .toArray();
      let totalDays = accRows[0]?.total_days ?? 0;
      const prevStreak = accRows[0]?.consecutive_days ?? 0;
      const lastSign = accRows[0]?.last_sign ?? null;
      let points = accRows[0]?.points ?? 0;

      const streak = lastSign === yesterday ? prevStreak + 1 : 1;
      const bonusDays = Math.min(streak, 7);
      const awarded = 10 + bonusDays * 5;
      totalDays++;
      points += awarded;

      this.sql.exec(
        `INSERT INTO sign_accounts(user_id, total_days, consecutive_days, last_sign, points, updated_at)
         VALUES(?, ?, ?, ?, ?, ?)
         ON CONFLICT(user_id) DO UPDATE SET
           total_days = excluded.total_days,
           consecutive_days = excluded.consecutive_days,
           last_sign = excluded.last_sign,
           points = excluded.points,
           updated_at = excluded.updated_at`,
        userId,
        totalDays,
        streak,
        today,
        points,
        now,
      );
      this.sql.exec(
        "INSERT INTO sign_history(user_id, sign_date, signed_at) VALUES(?, ?, ?)",
        userId,
        today,
        now,
      );
      return { alreadySigned: false, awarded, totalPoints: points };
    });

    if (outcome.alreadySigned) {
      const state = this.readSignState(userId, today, offset);
      return { ...state, success: false, message: "今天已经签到过了" };
    }
    this.leaderboardCache = null;
    const state = this.readSignState(userId, today, offset);
    return {
      ...state,
      success: true,
      message: "签到成功",
      pointsAwarded: outcome.awarded,
      totalPoints: outcome.totalPoints,
    };
  }

  async getSignHistory(userId: number, username: string): Promise<Record<string, unknown>> {
    this.trackRequest();
    const offset = this.getIntConfig("signTimezoneOffset", 8, -12, 14);
    const today = formatOffsetDate(Date.now(), offset);
    const state = this.readSignState(userId, today, offset);
    return { ...state, success: true, username };
  }

  async getLeaderboard(): Promise<Record<string, unknown>> {
    this.trackRequest();
    const now = Date.now();
    if (this.leaderboardCache && this.leaderboardCache.expiresAt > now) {
      return this.leaderboardCache.payload;
    }
    const offset = this.getIntConfig("signTimezoneOffset", 8, -12, 14);
    const rows = this.sql
      .exec<{
        name: string;
        avatar_filename: string | null;
        online_time_ms: number;
        last_login: string | null;
        consecutive_days: number;
        points: number;
      }>(
        `SELECT u.name, u.avatar_filename, u.online_time_ms, u.last_login,
                COALESCE(a.consecutive_days, 0) AS consecutive_days,
                COALESCE(a.points, 0) AS points
         FROM users u
         LEFT JOIN sign_accounts a ON a.user_id = u.id
         WHERE u.status = 'active'
         ORDER BY COALESCE(a.points, 0) DESC, u.online_time_ms DESC, u.name COLLATE NOCASE ASC
         LIMIT 100`,
      )
      .toArray();
    const payload = {
      success: true,
      players: rows.map((r) => ({
        name: r.name,
        avatar: r.avatar_filename ? `/avatars/${r.avatar_filename}` : null,
        onlineTime: r.online_time_ms,
        lastLogin: displayLastLogin(r.last_login, offset),
        consecutiveDays: r.consecutive_days,
        points: r.points,
      })),
    };
    this.leaderboardCache = { payload, expiresAt: now + LEADERBOARD_CACHE_TTL_MS };
    return payload;
  }

  // ========================
  // Phase 2: 商城 CRUD 与原子兑换购买
  // ========================

  async getShopItems(isAdmin: boolean): Promise<Record<string, unknown>> {
    this.trackRequest();
    const shopEnabled = this.getBoolConfig("shopEnabled", true);
    if (!shopEnabled && !isAdmin) {
      return { success: false, disabled: true, shopEnabled: false, message: "管理员未启用商城" };
    }
    const now = Date.now();
    if (this.shopItemsCache && this.shopItemsCache.expiresAt > now) {
      return { success: true, shopEnabled, items: this.shopItemsCache.items };
    }
    const rows = this.sql
      .exec<{
        id: string;
        name: string;
        item_id: string;
        amount: number;
        points: number;
        stock: number | null;
        image: string;
        description: string;
        server_id: string;
        created_at: string;
        updated_at: string | null;
      }>(
        "SELECT id, name, item_id, amount, points, stock, image, description, COALESCE(server_id, '') AS server_id, created_at, updated_at FROM shop_items ORDER BY rowid",
      )
      .toArray();
    const items = rows.map((r) => {
      const obj: Record<string, unknown> = {
        id: r.id,
        name: r.name,
        itemId: r.item_id,
        amount: r.amount,
        points: r.points,
        stock: r.stock,
        image: r.image,
        description: r.description,
        serverId: r.server_id,
        createdAt: r.created_at,
      };
      if (r.updated_at) obj.updatedAt = r.updated_at;
      return obj;
    });
    this.shopItemsCache = { items, expiresAt: now + SHOP_ITEMS_CACHE_TTL_MS };
    return { success: true, shopEnabled, items };
  }

  private nextShopItemId(): string {
    const now = Date.now();
    this.shopItemSeq = now > this.shopItemSeq ? now : this.shopItemSeq + 1;
    return String(this.shopItemSeq);
  }

  async addShopItem(input: {
    name?: string;
    itemId?: string;
    amount?: unknown;
    points?: unknown;
    stock?: unknown;
    image?: string;
    description?: string;
    serverId?: string;
  }): Promise<Record<string, unknown>> {
    this.trackRequest(1);
    const name = (input.name || "").trim();
    const itemId = (input.itemId || "").trim();
    const points = Number.parseInt(String(input.points ?? ""), 10);
    if (!name || !itemId || !Number.isFinite(points) || points < 0) {
      return { success: false, message: "参数不完整或积分(points)不合法" };
    }
    const parsedAmount = Number.parseInt(String(input.amount ?? "1"), 10);
    const amount = Number.isFinite(parsedAmount) && parsedAmount > 0 ? parsedAmount : 1;
    let stock: number | null = null;
    if (input.stock !== undefined && input.stock !== null && String(input.stock).trim() !== "") {
      const s = Number.parseInt(String(input.stock), 10);
      if (!Number.isFinite(s) || s < 0) {
        return { success: false, message: "库存(stock)不合法" };
      }
      stock = s;
    }
    const imgRes = normalizeShopImageForWrite(input.image || "");
    if (!imgRes.ok) {
      return { success: false, message: "商品图片引用无效（仅支持已上传的 /items/ 路径或 http/https 链接）" };
    }
    const srvRes = normalizeOptionalServerScope(input.serverId);
    if (!srvRes.ok) {
      return { success: false, message: srvRes.error };
    }

    const id = this.nextShopItemId();
    const createdAt = new Date().toISOString();
    const description = (input.description || "").trim() || "暂无描述";
    this.sql.exec(
      `INSERT INTO shop_items(id, name, item_id, amount, points, stock, image, description, server_id, created_at, updated_at)
       VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL)`,
      id,
      name,
      itemId,
      amount,
      points,
      stock,
      imgRes.value,
      description,
      srvRes.value,
      createdAt,
    );
    this.shopItemsCache = null;
    const total = this.sql.exec<{ cnt: number }>("SELECT COUNT(*) AS cnt FROM shop_items").one().cnt;
    return {
      success: true,
      message: "商品添加成功",
      total,
      item: {
        id,
        name,
        itemId,
        amount,
        points,
        stock,
        image: imgRes.value,
        description,
        serverId: srvRes.value,
        createdAt,
      },
    };
  }

  async updateShopItem(input: {
    id?: string;
    name?: string;
    itemId?: string;
    amount?: unknown;
    points?: unknown;
    stock?: unknown;
    image?: string;
    description?: string;
    serverId?: string;
  }): Promise<Record<string, unknown>> {
    this.trackRequest(1);
    const id = (input.id || "").trim();
    if (!id) return { success: false, message: "缺少商品ID" };
    const points = Number.parseInt(String(input.points ?? ""), 10);
    if (!Number.isFinite(points) || points < 0) {
      return { success: false, message: "积分(points)不合法" };
    }
    let stock: number | null = null;
    if (input.stock !== undefined && input.stock !== null && String(input.stock).trim() !== "") {
      const s = Number.parseInt(String(input.stock), 10);
      if (!Number.isFinite(s) || s < 0) {
        return { success: false, message: "库存(stock)不合法" };
      }
      stock = s;
    }
    const parsedAmount = Number.parseInt(String(input.amount ?? "1"), 10);
    const amount = Number.isFinite(parsedAmount) && parsedAmount > 0 ? parsedAmount : 1;

    const rows = this.sql
      .exec<{
        name: string;
        item_id: string;
        image: string;
        description: string;
        server_id: string;
        created_at: string;
      }>("SELECT name, item_id, image, description, COALESCE(server_id, '') AS server_id, created_at FROM shop_items WHERE id = ? LIMIT 1", id)
      .toArray();
    if (rows.length === 0) return { success: false, message: "商品不存在" };
    const cur = rows[0]!;

    const name = (input.name || "").trim() || cur.name;
    const itemId = (input.itemId || "").trim() || cur.item_id;
    const rawImg = (input.image || "").trim() || cur.image;
    const imgRes = normalizeShopImageForWrite(rawImg);
    if (!imgRes.ok) {
      return { success: false, message: "商品图片引用无效" };
    }
    const description = (input.description || "").trim() || cur.description;
    let serverId = cur.server_id;
    if (input.serverId !== undefined) {
      const srvRes = normalizeOptionalServerScope(input.serverId);
      if (!srvRes.ok) return { success: false, message: srvRes.error };
      serverId = srvRes.value;
    }
    const updatedAt = new Date().toISOString();
    this.sql.exec(
      `UPDATE shop_items SET name = ?, item_id = ?, amount = ?, points = ?, stock = ?, image = ?, description = ?, server_id = ?, updated_at = ?
       WHERE id = ?`,
      name,
      itemId,
      amount,
      points,
      stock,
      imgRes.value,
      description,
      serverId,
      updatedAt,
      id,
    );
    this.shopItemsCache = null;
    return {
      success: true,
      message: "商品更新成功",
      item: {
        id,
        name,
        itemId,
        amount,
        points,
        stock,
        image: imgRes.value,
        description,
        serverId,
        createdAt: cur.created_at,
        updatedAt,
      },
    };
  }

  async deleteShopItem(id: string): Promise<Record<string, unknown>> {
    this.trackRequest(1);
    const res = this.sql.exec("DELETE FROM shop_items WHERE id = ?", id.trim());
    if (res.rowsWritten === 0) return { success: false, message: "商品不存在" };
    this.shopItemsCache = null;
    return { success: true, message: "商品删除成功" };
  }

  async purchaseShopItem(username: string, itemId: string): Promise<Record<string, unknown>> {
    this.trackRequest(4);
    if (!this.getBoolConfig("shopEnabled", true)) {
      return { success: false, disabled: true, message: "管理员未启用商城" };
    }
    const now = Date.now();
    const couponCode = randomHex(5).toUpperCase();
    const expiresAt = new Date(now + 72 * 3600 * 1000).toISOString();
    const createdAtIso = new Date(now).toISOString();

    const result = this.ctx.storage.transactionSync((): Record<string, unknown> => {
      const userRows = this.sql
        .exec<{ id: number; name: string; status: string; points: number }>(
          `SELECT u.id, u.name, u.status, COALESCE(a.points, 0) AS points
           FROM users u LEFT JOIN sign_accounts a ON a.user_id = u.id
           WHERE u.name_key = ? LIMIT 1`,
          username.trim().toLowerCase(),
        )
        .toArray();
      if (userRows.length === 0 || userRows[0]!.status !== "active") {
        return { success: false, message: "会话无效或已过期，请重新登录" };
      }
      const user = userRows[0]!;

      const itemRows = this.sql
        .exec<{
          id: string;
          name: string;
          item_id: string;
          amount: number;
          points: number;
          stock: number | null;
          image: string;
          description: string;
          server_id: string;
          created_at: string;
        }>(
          "SELECT id, name, item_id, amount, points, stock, image, description, COALESCE(server_id, '') AS server_id, created_at FROM shop_items WHERE id = ? LIMIT 1",
          itemId.trim(),
        )
        .toArray();
      if (itemRows.length === 0) {
        return { success: false, message: "商品不存在" };
      }
      const item = itemRows[0]!;
      if (item.stock !== null && item.stock <= 0) {
        return { success: false, message: "商品已售罄" };
      }
      if (user.points < item.points) {
        return { success: false, message: "积分不足" };
      }

      if (item.points > 0) {
        const deduct = this.sql.exec(
          "UPDATE sign_accounts SET points = points - ?, updated_at = ? WHERE user_id = ? AND points >= ?",
          item.points,
          now,
          user.id,
          item.points,
        );
        if (deduct.rowsWritten === 0) {
          return { success: false, message: "积分不足" };
        }
      }
      let nextStock: number | null = item.stock;
      if (item.stock !== null) {
        const stockRes = this.sql.exec("UPDATE shop_items SET stock = stock - 1 WHERE id = ? AND stock > 0", item.id);
        if (stockRes.rowsWritten === 0) {
          throw new Error("OUT_OF_STOCK");
        }
        nextStock = item.stock - 1;
      }

      this.sql.exec(
        `INSERT INTO coupons(code, type, designated_player, expires_at, one_time_use, used, server_id, created_at, updated_at)
         VALUES(?, 'item', ?, ?, 1, 0, ?, ?, ?)`,
        couponCode,
        user.name,
        expiresAt,
        item.server_id,
        createdAtIso,
        now,
      );
      this.sql.exec(
        "INSERT INTO coupon_items(coupon_code, position, item_id, amount) VALUES(?, 0, ?, ?)",
        couponCode,
        item.item_id,
        item.amount,
      );

      return {
        success: true,
        coupon: couponCode,
        message: "兑换成功！有效期3天，请尽快使用",
        item: {
          id: item.id,
          name: item.name,
          itemId: item.item_id,
          amount: item.amount,
          points: item.points,
          stock: nextStock,
          image: item.image,
          description: item.description,
          serverId: item.server_id,
          createdAt: item.created_at,
        },
      };
    });

    if (result.success) {
      this.leaderboardCache = null;
      this.shopItemsCache = null;
    }
    return result;
  }

  // ========================
  // Phase 2: 管理员用户与兑换码 CRUD
  // ========================

  async adminListUsers(params?: { limit?: number; offset?: number }): Promise<Record<string, unknown>> {
    this.trackRequest();
    const offsetHours = this.getIntConfig("signTimezoneOffset", 8, -12, 14);
    const paginated = typeof params?.limit === "number" && params.limit > 0;
    const limit = paginated ? Math.min(1000, Math.floor(params!.limit!)) : 0;
    const offset = paginated && typeof params?.offset === "number" && params.offset >= 0 ? Math.floor(params.offset) : 0;

    const query = paginated
      ? "SELECT name, email, status, join_date, online_time_ms, last_login, avatar_filename FROM users ORDER BY id LIMIT ? OFFSET ?"
      : "SELECT name, email, status, join_date, online_time_ms, last_login, avatar_filename FROM users ORDER BY id";
    const rows = (
      paginated
        ? this.sql.exec<{
            name: string;
            email: string;
            status: string;
            join_date: string;
            online_time_ms: number;
            last_login: string | null;
            avatar_filename: string | null;
          }>(query, limit, offset)
        : this.sql.exec<{
            name: string;
            email: string;
            status: string;
            join_date: string;
            online_time_ms: number;
            last_login: string | null;
            avatar_filename: string | null;
          }>(query)
    ).toArray();

    const users = rows.map((r) => ({
      name: r.name,
      email: r.email,
      status: r.status,
      joinDate: r.join_date,
      onlineTime: r.online_time_ms,
      lastLogin: displayLastLogin(r.last_login, offsetHours),
      avatarPath: r.avatar_filename ? `/avatars/${r.avatar_filename}` : null,
    }));

    const resp: Record<string, unknown> = { success: true, users };
    if (paginated) {
      resp.total = this.sql.exec<{ cnt: number }>("SELECT COUNT(*) AS cnt FROM users").one().cnt;
      resp.limit = limit;
      resp.offset = offset;
    }
    return resp;
  }

  async adminSetUserStatus(
    name: string,
    action: "activateUser" | "banUser" | "unbanUser",
  ): Promise<Record<string, unknown>> {
    this.trackRequest(1);
    const statusMap = { activateUser: "active", banUser: "banned", unbanUser: "active" } as const;
    const msgMap = { activateUser: "用户已激活", banUser: "用户已封禁", unbanUser: "用户已解封" } as const;
    const nextStatus = statusMap[action];
    const res = this.sql.exec(
      "UPDATE users SET status = ?, updated_at = ? WHERE name_key = ?",
      nextStatus,
      Date.now(),
      name.trim().toLowerCase(),
    );
    if (res.rowsWritten === 0) return { success: false, message: "用户不存在" };
    if (nextStatus === "banned") {
      this.revokeUserWebSessionsInMemory(name);
    }
    this.leaderboardCache = null;
    return { success: true, message: msgMap[action] };
  }

  async adminDeleteUser(name: string): Promise<{ success: boolean; message: string; oldAvatar: string | null }> {
    this.trackRequest(1);
    const key = name.trim().toLowerCase();
    const rows = this.sql
      .exec<{ name: string; avatar_filename: string | null }>(
        "SELECT name, avatar_filename FROM users WHERE name_key = ? LIMIT 1",
        key,
      )
      .toArray();
    if (rows.length === 0) {
      return { success: false, message: "用户不存在", oldAvatar: null };
    }
    const target = rows[0]!;
    this.sql.exec("DELETE FROM users WHERE name_key = ?", key);
    this.revokeUserWebSessionsInMemory(target.name);
    this.leaderboardCache = null;
    return { success: true, message: "用户已删除", oldAvatar: target.avatar_filename };
  }

  async adminUpdateUserEmail(name: string, newEmail: string): Promise<Record<string, unknown>> {
    this.trackRequest(1);
    const trimmed = newEmail.trim();
    if (!EMAIL_PATTERN.test(trimmed)) {
      return { success: false, message: "邮箱格式不正确" };
    }
    const emailKey = trimmed.toLowerCase();
    const nameKey = name.trim().toLowerCase();
    const exists = this.sql
      .exec<{ cnt: number }>("SELECT COUNT(*) AS cnt FROM users WHERE email_key = ? AND name_key <> ?", emailKey, nameKey)
      .one();
    if (exists.cnt > 0) {
      return { success: false, message: "该邮箱已被其他用户使用" };
    }
    const res = this.sql.exec(
      "UPDATE users SET email = ?, email_key = ?, updated_at = ? WHERE name_key = ?",
      trimmed,
      emailKey,
      Date.now(),
      nameKey,
    );
    if (res.rowsWritten === 0) return { success: false, message: "用户不存在" };
    return { success: true, message: "邮箱更新成功" };
  }

  async adminGenerateCoupon(input: {
    type?: string;
    items?: Array<{ itemId?: string; amount?: number }>;
    expiresAt?: string;
    designatedPlayer?: string;
    oneTimeUse?: unknown;
    serverId?: string;
  }): Promise<Record<string, unknown>> {
    this.trackRequest(2);
    const rawExpiry = (input.expiresAt || "").trim();
    let expiryIso = "";
    if (/^\d{4}-\d{2}-\d{2}$/.test(rawExpiry)) {
      const offset = this.getIntConfig("signTimezoneOffset", 8, -12, 14);
      const sign = offset >= 0 ? "+" : "-";
      const absH = String(Math.abs(offset)).padStart(2, "0");
      const parsed = Date.parse(`${rawExpiry}T23:59:59.999${sign}${absH}:00`);
      if (Number.isFinite(parsed)) expiryIso = new Date(parsed).toISOString();
    } else {
      const parsed = Date.parse(rawExpiry);
      if (Number.isFinite(parsed)) expiryIso = new Date(parsed).toISOString();
    }
    if (!expiryIso) return { success: false, message: "expiresAt 不合法" };

    const kind = input.type === "bundle" ? "bundle" : input.type === "item" ? "item" : "";
    if (!kind) return { success: false, message: "兑换码类型不合法" };

    const items = Array.isArray(input.items) ? input.items : [];
    if (items.length === 0 || (kind === "item" && items.length !== 1)) {
      return { success: false, message: "兑换码物品列表不合法" };
    }
    const cleanItems: CouponReward[] = [];
    for (const item of items) {
      const itemId = (item.itemId || "").trim();
      const amount = Number(item.amount);
      if (!itemId || !Number.isInteger(amount) || amount < 1 || amount > 6400) {
        return { success: false, message: "兑换码物品数量或物品ID不合法" };
      }
      cleanItems.push({ itemId, amount });
    }
    const srvRes = normalizeOptionalServerScope(input.serverId);
    if (!srvRes.ok) return { success: false, message: srvRes.error };

    const code = randomHex(5).toUpperCase();
    const oneTime = input.oneTimeUse === true || input.oneTimeUse === "true";
    const designated = (input.designatedPlayer || "").trim() || null;
    await this.createCoupon({
      code,
      type: kind,
      designatedPlayer: designated,
      expiresAt: expiryIso,
      oneTimeUse: oneTime,
      serverId: srvRes.value,
      items: cleanItems,
    });
    return { success: true, couponCode: code, serverId: srvRes.value, message: "兑换码生成成功" };
  }

  async adminListCoupons(params?: { limit?: number; offset?: number }): Promise<Record<string, unknown>> {
    this.trackRequest();
    const paginated = typeof params?.limit === "number" && params.limit > 0;
    const limit = paginated ? Math.min(1000, Math.floor(params!.limit!)) : 0;
    const offset = paginated && typeof params?.offset === "number" && params.offset >= 0 ? Math.floor(params.offset) : 0;

    const query = paginated
      ? "SELECT code, type, designated_player, expires_at, one_time_use, used, COALESCE(server_id, '') AS server_id, created_at FROM coupons ORDER BY rowid LIMIT ? OFFSET ?"
      : "SELECT code, type, designated_player, expires_at, one_time_use, used, COALESCE(server_id, '') AS server_id, created_at FROM coupons ORDER BY rowid";
    const couponRows = (
      paginated
        ? this.sql.exec<{
            code: string;
            type: string;
            designated_player: string | null;
            expires_at: string;
            one_time_use: number;
            used: number;
            server_id: string;
            created_at: string;
          }>(query, limit, offset)
        : this.sql.exec<{
            code: string;
            type: string;
            designated_player: string | null;
            expires_at: string;
            one_time_use: number;
            used: number;
            server_id: string;
            created_at: string;
          }>(query)
    ).toArray();

    const coupons = couponRows.map((c) => {
      const items = this.sql
        .exec<{ item_id: string; amount: number }>(
          "SELECT item_id, amount FROM coupon_items WHERE coupon_code = ? ORDER BY position",
          c.code,
        )
        .toArray()
        .map((i) => ({ itemId: i.item_id, amount: i.amount }));
      const usedBy = this.sql
        .exec<{ username: string }>(
          "SELECT username FROM coupon_usages WHERE coupon_code = ? ORDER BY used_at",
          c.code,
        )
        .toArray()
        .map((u) => u.username);
      return {
        code: c.code,
        type: c.type,
        items,
        designatedPlayer: c.designated_player,
        expiresAt: c.expires_at,
        oneTimeUse: c.one_time_use === 1,
        serverId: c.server_id,
        createdAt: c.created_at,
        used: c.used === 1,
        usedBy,
      };
    });

    const resp: Record<string, unknown> = { success: true, coupons };
    if (paginated) {
      resp.total = this.sql.exec<{ cnt: number }>("SELECT COUNT(*) AS cnt FROM coupons").one().cnt;
      resp.limit = limit;
      resp.offset = offset;
    }
    return resp;
  }

  async adminDeleteCoupon(code: string): Promise<Record<string, unknown>> {
    this.trackRequest(1);
    const res = this.sql.exec("DELETE FROM coupons WHERE code = ? COLLATE NOCASE", code.trim().toUpperCase());
    if (res.rowsWritten === 0) return { success: false, message: "兑换码不存在" };
    return { success: true, message: "兑换码删除成功" };
  }

  async deleteServer(serverId: string): Promise<{ ok: boolean; message: string }> {
    this.trackRequest(1);
    const clean = serverId.trim();
    const defaultServerId = this.getConfigRaw("defaultServerId")?.trim() || DEFAULT_SERVER_ID;
    if (clean === defaultServerId) {
      return { ok: false, message: "不能删除当前默认服务器，请先切换默认服务器" };
    }
    const count = this.sql.exec<{ cnt: number }>("SELECT COUNT(*) AS cnt FROM servers").one().cnt;
    if (count <= 1) {
      return { ok: false, message: "至少需要保留一个服务器节点" };
    }
    const res = this.sql.exec("DELETE FROM servers WHERE server_id = ?", clean);
    if (res.rowsWritten === 0) return { ok: false, message: "服务器节点不存在" };
    return { ok: true, message: "服务器节点已删除" };
  }

  // ========================
  // Phase 2: 管理员配置、TOTP 绑定、安全锁定与物品库
  // ========================

  async getAdminConfigSnapshot(): Promise<Record<string, unknown>> {
    this.trackRequest();
    const rows = this.sql.exec<{ key: string; value: string }>("SELECT key, value FROM app_config").toArray();
    const map = new Map<string, string>();
    for (const r of rows) {
      map.set(r.key, r.value);
    }
    const secretKeys = new Set([
      "adminPasswordHash",
      "adminTOTPSecret",
      "mailPassword",
      "mailApiKey",
      "mailWebhookSecret",
      "portWebhookSecret",
      "statusAlertWebhookURL",
      "statusAlertWebhookHeaders",
      "cfDeployHookURL",
      "cfGithubToken",
    ]);
    const defaults: Record<string, string> = {
      adminPath: "/admin",
      shopEnabled: "true",
      statusMonitorEnabled: "false",
      defaultServerId: DEFAULT_SERVER_ID,
      signTimezoneOffset: "8",
      pluginPublicAccessEnabled: "true",
      pluginPublicPath: "/plugin-api",
      pluginPublicRequireHTTPS: "true",
      pluginAllowedCIDRs: "",
      pluginAuthMaxFailures: "15",
      pluginAuthFailureWindowSec: "600",
      pluginAuthLockSec: "900",
      webLoginThrottleEnabled: "true",
      webLoginMaxFailures: "8",
      webLoginFailureWindowSec: "600",
      webLoginLockSec: "900",
      webAccountMaxFailures: "16",
      hideLoginUserEnumeration: "true",
      minPasswordLength: "6",
      maxSessionsPerUser: "5",
      verifyMaxFailures: "5",
      verifyCodeTTLSec: "600",
      mailSendCooldownSec: "60",
      mailEnabled: "false",
      mailProvider: "disabled",
      mailFromName: "Gbcserver-Go",
      mailFromAddress: "",
      mailWebhookUrl: "",
      mailTemplates: "",
      onlineMode: "false",
      cfGithubRepo: this.env.CF_GITHUB_REPO?.trim() || "",
      cfGithubBranch: this.env.CF_GITHUB_BRANCH?.trim() || "cloudflare",
    };

    const config: Record<string, unknown> = { ...defaults };
    for (const [k, v] of map) {
      if (k.startsWith("adminTOTPUsed:")) continue;
      if (secretKeys.has(k)) continue;
      config[k] = v;
    }
    config.adminPasswordConfigured = Boolean(map.get("adminPasswordHash")?.trim());
    config.adminTOTPConfigured = Boolean(map.get("adminTOTPSecret")?.trim());
    config.mailApiKeyConfigured = Boolean(map.get("mailApiKey")?.trim());
    config.mailWebhookSecretConfigured = Boolean(map.get("mailWebhookSecret")?.trim());
    config.mailPasswordConfigured = Boolean(map.get("mailPassword")?.trim());
    config.cfDeployHookConfigured = Boolean(map.get("cfDeployHookURL")?.trim() || this.env.CF_DEPLOY_HOOK_URL?.trim());
    config.cfGithubTokenConfigured = Boolean(map.get("cfGithubToken")?.trim() || this.env.CF_GITHUB_TOKEN?.trim());
    config.deploymentMode = "cloudflare-workers";
    config.mediaMode = this.env.MEDIA_BUCKET ? "r2" : "sqlite-blob";
    return config;
  }

  async updateAdminConfig(
    updates: Record<string, string>,
    keepSessionToken?: string,
    revokeOtherAdminSessions = false,
  ): Promise<void> {
    const entries = Object.entries(updates);
    this.trackRequest(entries.length);
    const now = Date.now();
    this.ctx.storage.transactionSync(() => {
      for (const [k, v] of entries) {
        this.sql.exec(
          `INSERT INTO app_config(key, value, updated_at) VALUES(?, ?, ?)
           ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
          k,
          v,
          now,
        );
      }
    });
    if (revokeOtherAdminSessions && keepSessionToken) {
      for (const tok of this.adminSessions.keys()) {
        if (tok !== keepSessionToken) {
          this.adminSessions.delete(tok);
        }
      }
    }
  }

  async consumeTotpStep(secretHashHex: string, step: number, nowMs = Date.now()): Promise<boolean> {
    this.trackRequest(1);
    const key = `adminTOTPUsed:${secretHashHex.slice(0, 16)}:${step}`;
    return this.ctx.storage.transactionSync(() => {
      const exists = this.sql
        .exec<{ ok: number }>("SELECT 1 AS ok FROM app_config WHERE key = ? LIMIT 1", key)
        .toArray();
      if (exists.length > 0) return false;
      this.sql.exec("INSERT INTO app_config(key, value, updated_at) VALUES(?, '1', ?)", key, nowMs);
      this.sql.exec(
        "DELETE FROM app_config WHERE key >= 'adminTOTPUsed:' AND key < 'adminTOTPUsed;' AND updated_at < ?",
        nowMs - 120_000,
      );
      return true;
    });
  }

  async beginAdminTotpEnrollment(
    sessionToken: string,
    newSecret: string,
    currentSecret: string,
  ): Promise<{ expiresAtSec: number }> {
    this.trackRequest();
    const now = Date.now();
    for (const [id, item] of this.adminTotpEnrollments) {
      if (item.expiresAt <= now) this.adminTotpEnrollments.delete(id);
    }
    const expiresAt = now + ADMIN_TOTP_ENROLLMENT_TTL_MS;
    this.adminTotpEnrollments.set(sessionToken, {
      secret: newSecret,
      currentSecret,
      expiresAt,
    });
    return { expiresAtSec: Math.floor(expiresAt / 1000) };
  }

  async getAdminTotpEnrollment(sessionToken: string): Promise<AdminTotpEnrollment | null> {
    this.trackRequest();
    const entry = this.adminTotpEnrollments.get(sessionToken);
    if (!entry || entry.expiresAt <= Date.now()) {
      this.adminTotpEnrollments.delete(sessionToken);
      return null;
    }
    return entry;
  }

  async commitAdminTotpSecret(sessionToken: string, secret: string): Promise<void> {
    this.trackRequest(1);
    const now = Date.now();
    this.sql.exec(
      `INSERT INTO app_config(key, value, updated_at) VALUES('adminTOTPSecret', ?, ?)
       ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
      secret,
      now,
    );
    this.adminTotpEnrollments.clear();
    for (const tok of this.adminSessions.keys()) {
      if (tok !== sessionToken) this.adminSessions.delete(tok);
    }
  }

  async getSecurityLockouts(): Promise<Record<string, unknown>> {
    this.trackRequest();
    const now = Date.now();
    const collect = (map: Map<string, AuthFailureRecord>) =>
      Array.from(map.entries())
        .filter(([, v]) => v.lockedUntil > now)
        .map(([key, v]) => ({
          key,
          failures: v.count,
          lockedUntil: new Date(v.lockedUntil).toISOString(),
          retryAfterSec: Math.ceil((v.lockedUntil - now) / 1000),
        }));
    return {
      success: true,
      adminLockouts: collect(this.adminLoginFailures),
      webLockouts: collect(this.webLoginFailures),
      pluginLockouts: collect(this.pluginAuthFailures),
    };
  }

  async clearSecurityLockouts(scope?: string, key?: string): Promise<{ success: boolean; cleared: number }> {
    this.trackRequest();
    let cleared = 0;
    const clearMap = (m: Map<string, AuthFailureRecord>) => {
      if (key) {
        if (m.delete(key)) cleared++;
      } else {
        cleared += m.size;
        m.clear();
      }
    };
    if (!scope || scope === "all" || scope === "admin") clearMap(this.adminLoginFailures);
    if (!scope || scope === "all" || scope === "web") clearMap(this.webLoginFailures);
    if (!scope || scope === "all" || scope === "plugin") clearMap(this.pluginAuthFailures);
    return { success: true, cleared };
  }

  async listMinecraftItems(serverId?: string): Promise<Record<string, unknown>> {
    this.trackRequest();
    const sid = (serverId || "").trim();
    const rows = (
      sid
        ? this.sql.exec<{ item_id: string; server_id: string; source: string }>(
            "SELECT item_id, server_id, source FROM minecraft_items WHERE server_id = ? OR server_id = '' ORDER BY item_id ASC",
            sid,
          )
        : this.sql.exec<{ item_id: string; server_id: string; source: string }>(
            "SELECT item_id, server_id, source FROM minecraft_items ORDER BY item_id ASC",
          )
    ).toArray();
    const unique = Array.from(new Set(rows.map((r) => r.item_id)));
    return {
      success: true,
      serverId: sid,
      count: unique.length,
      items: unique,
    };
  }

  async manageCustomMinecraftItem(action: "add" | "delete", itemId: string): Promise<Record<string, unknown>> {
    this.trackRequest(1);
    const clean = itemId.trim().toLowerCase();
    if (!PLUGIN_ITEM_ID_PATTERN.test(clean)) {
      return { success: false, message: "物品 ID 格式不合法" };
    }
    if (action === "add") {
      this.sql.exec(
        "INSERT OR IGNORE INTO minecraft_items(item_id, server_id, source, synced_at) VALUES(?, '', 'custom', ?)",
        clean,
        Date.now(),
      );
      return { success: true, message: "自定义物品已添加", itemId: clean };
    }
    this.sql.exec("DELETE FROM minecraft_items WHERE item_id = ? AND source = 'custom'", clean);
    return { success: true, message: "自定义物品已删除", itemId: clean };
  }

  async runMaintenance(nowMs = Date.now()): Promise<{ expiredAttempts: number; expiredLeases: number; prunedMemory: number }> {
    let expiredLeases = 0;
    let prunedMemory = 0;

    for (const [k, v] of this.adminSessions) {
      if (v.expiresAt <= nowMs) {
        this.adminSessions.delete(k);
        prunedMemory++;
      }
    }
    for (const [k, v] of this.webSessions) {
      if (v.expiresAt <= nowMs) {
        this.webSessions.delete(k);
        prunedMemory++;
      }
    }
    for (const [k, v] of this.pendingVerifications) {
      if (v.expiresAt <= nowMs) {
        this.pendingVerifications.delete(k);
        prunedMemory++;
      }
    }
    for (const [k, exp] of this.mailCooldowns) {
      if (exp <= nowMs) {
        this.mailCooldowns.delete(k);
        prunedMemory++;
      }
    }
    for (const [k, v] of this.adminTotpEnrollments) {
      if (v.expiresAt <= nowMs) {
        this.adminTotpEnrollments.delete(k);
        prunedMemory++;
      }
    }
    for (const [k, v] of this.adminLoginFailures) {
      if (v.lockedUntil <= nowMs && nowMs - v.lastSeen > 20 * 60 * 1000) {
        this.adminLoginFailures.delete(k);
        prunedMemory++;
      }
    }
    for (const [k, v] of this.webLoginFailures) {
      if (v.lockedUntil <= nowMs && nowMs - v.lastSeen > 20 * 60 * 1000) {
        this.webLoginFailures.delete(k);
        prunedMemory++;
      }
    }
    for (const [k, v] of this.pluginAuthFailures) {
      if (v.lockedUntil <= nowMs && nowMs - v.lastSeen > 30 * 60 * 1000) {
        this.pluginAuthFailures.delete(k);
        prunedMemory++;
      }
    }

    const expiredAttempts = this.ctx.storage.transactionSync(() => {
      const attemptsRes = this.sql.exec("DELETE FROM plugin_login_attempts WHERE expires_at <= ?", nowMs);
      const expiredRows = this.sql
        .exec<{ server_id: string; user_id: number; login_at: number; lease_expires_at: number }>(
          `SELECT server_id, user_id, login_at, lease_expires_at
           FROM plugin_online_sessions
           WHERE login_at IS NOT NULL AND lease_expires_at IS NOT NULL AND lease_expires_at <= ?`,
          nowMs,
        )
        .toArray();
      for (const row of expiredRows) {
        if (row.lease_expires_at > row.login_at) {
          this.accrueOnlineTime(row.user_id, row.server_id, row.login_at, row.lease_expires_at);
        }
        this.sql.exec(
          "UPDATE plugin_online_sessions SET login_at = NULL, updated_at = ? WHERE server_id = ? AND user_id = ? AND lease_expires_at <= ?",
          nowMs,
          row.server_id,
          row.user_id,
          nowMs,
        );
        expiredLeases++;
      }
      return attemptsRes.rowsWritten;
    });

    this.trackRequest(expiredAttempts + expiredLeases * 3);
    return { expiredAttempts, expiredLeases, prunedMemory };
  }

  /**
   * 列出内置 SQLite media_blobs 中指定前缀的所有文件（用于导出完整备份 ZIP）。
   */
  async getCloudflareUpdateConfig(): Promise<{
    deployHookURL: string;
    githubRepo: string;
    githubBranch: string;
    githubToken: string;
  }> {
    return {
      deployHookURL: this.getConfigRaw("cfDeployHookURL")?.trim() || this.env.CF_DEPLOY_HOOK_URL?.trim() || "",
      githubRepo: this.getConfigRaw("cfGithubRepo")?.trim() || this.env.CF_GITHUB_REPO?.trim() || "",
      githubBranch: this.getConfigRaw("cfGithubBranch")?.trim() || this.env.CF_GITHUB_BRANCH?.trim() || "cloudflare",
      githubToken: this.getConfigRaw("cfGithubToken")?.trim() || this.env.CF_GITHUB_TOKEN?.trim() || "",
    };
  }

  async getCloudflareDeployHookURL(): Promise<string> {
    return this.getConfigRaw("cfDeployHookURL")?.trim() || this.env.CF_DEPLOY_HOOK_URL?.trim() || "";
  }

  async listMediaBlobsByPrefix(prefix: string): Promise<Array<{ key: string; contentType: string; data: Uint8Array }>> {
    const safePrefix = prefix.trim();
    const rows = this.sql
      .exec<{ key: string; content_type: string; data: ArrayBuffer }>(
        "SELECT key, content_type, data FROM media_blobs WHERE key LIKE ? ORDER BY key ASC",
        `${safePrefix}%`,
      )
      .toArray();
    return rows.map((row) => ({
      key: row.key,
      contentType: row.content_type,
      data: new Uint8Array(row.data),
    }));
  }

  /**
   * 导出与 gbcserver-go v1.1.5+ 完全兼容的跨端 JSON 数据快照。
   */
  async exportPortableBackupData(appVersion: string): Promise<{
    formatVersion: number;
    schemaVersion: string;
    appVersion: string;
    exportedAt: number;
    tables: Record<string, Array<Record<string, string | number | null>>>;
  }> {
    const tablesToExport = [
      "schema_migrations",
      "servers",
      "server_item_catalogs",
      "users",
      "sign_accounts",
      "sign_history",
      "user_server_stats",
      "shop_items",
      "coupons",
      "coupon_items",
      "coupon_usages",
      "plugin_tokens",
      "ports",
      "app_config",
      "status_samples",
      "status_alert_state",
    ];
    const tables: Record<string, Array<Record<string, string | number | null>>> = {};
    for (const table of tablesToExport) {
      const existsRow = this.sql
        .exec<{ cnt: number }>("SELECT COUNT(*) AS cnt FROM sqlite_master WHERE type='table' AND name=?", table)
        .toArray()[0];
      if (!existsRow || existsRow.cnt === 0) continue;
      const rows = this.sql.exec<Record<string, string | number | null>>(`SELECT * FROM ${table}`).toArray();
      tables[table] = rows;
    }
    this.trackRequest(tablesToExport.length);
    return {
      formatVersion: 1,
      schemaVersion: SCHEMA_VERSION,
      appVersion: appVersion || "1.1.5-cf.1",
      exportedAt: Date.now(),
      tables,
    };
  }

  /**
   * 原子导入跨端 JSON 数据快照（兼容 Go 版导出及 CF 版导出）。
   * 会自动过滤各表不存在的列，并清理内存会话缓存使新数据立即生效。
   */
  async importPortableBackupData(snapshot: {
    tables: Record<string, Array<Record<string, string | number | null>>>;
  }): Promise<{ importedTables: Record<string, number> }> {
    const orderedTables = [
      "servers",
      "server_item_catalogs",
      "users",
      "sign_accounts",
      "sign_history",
      "user_server_stats",
      "shop_items",
      "coupons",
      "coupon_items",
      "coupon_usages",
      "plugin_tokens",
      "ports",
      "app_config",
      "status_samples",
      "status_alert_state",
    ];
    const importedTables: Record<string, number> = {};

    this.ctx.storage.transactionSync(() => {
      this.sql.exec("PRAGMA foreign_keys = OFF");
      try {
        for (const table of orderedTables) {
          const rows = snapshot.tables[table];
          if (!Array.isArray(rows)) continue;

          const colRows = this.sql.exec<{ name: string }>(`PRAGMA table_info(${table})`).toArray();
          const allowedCols = new Set(colRows.map((c) => c.name));
          if (allowedCols.size === 0) continue;

          this.sql.exec(`DELETE FROM ${table}`);
          let count = 0;
          for (const row of rows) {
            if (!row || typeof row !== "object") continue;
            const cols: string[] = [];
            const vals: Array<string | number | null> = [];
            for (const [k, v] of Object.entries(row)) {
              if (!allowedCols.has(k)) continue;
              cols.push(k);
              vals.push(v === undefined ? null : (v as string | number | null));
            }
            if (cols.length === 0) continue;
            const placeholders = cols.map(() => "?").join(", ");
            this.sql.exec(
              `INSERT OR REPLACE INTO ${table} (${cols.join(", ")}) VALUES (${placeholders})`,
              ...vals,
            );
            count++;
          }
          importedTables[table] = count;
        }
      } finally {
        this.sql.exec("PRAGMA foreign_keys = ON");
      }
      this.adminSessions.clear();
      this.webSessions.clear();
      this.adminTotpEnrollments.clear();
    });

    this.trackRequest(Object.values(importedTables).reduce((a, b) => a + b, 1));
    return { importedTables };
  }
}
