export const SCHEMA_VERSION = "0010_multi_server_l2_cf1";
export const DEFAULT_SERVER_ID = "default";

/**
 * 与 gbcserver-go v1.1.4 (0010_multi_server_l2) 100% 对齐的 18 张规范化表，
 * 额外增加 media_blobs 表用于未绑定 R2 时的零绑卡图片回退存储。
 */
export const SCHEMA_STATEMENTS: readonly string[] = [
  `CREATE TABLE IF NOT EXISTS schema_migrations (
    version TEXT PRIMARY KEY,
    applied_at INTEGER NOT NULL
  )`,
  `CREATE TABLE IF NOT EXISTS users (
    id INTEGER PRIMARY KEY,
    name TEXT NOT NULL,
    name_key TEXT NOT NULL UNIQUE,
    uuid TEXT NOT NULL UNIQUE,
    password_hash TEXT NOT NULL,
    email TEXT NOT NULL,
    email_key TEXT NOT NULL UNIQUE,
    status TEXT NOT NULL CHECK (status IN ('active', 'inactive', 'banned')),
    join_date TEXT NOT NULL,
    online_time_ms INTEGER NOT NULL DEFAULT 0 CHECK (online_time_ms >= 0),
    last_login TEXT,
    avatar_filename TEXT,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
  )`,
  `CREATE TABLE IF NOT EXISTS sign_accounts (
    user_id INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    total_days INTEGER NOT NULL DEFAULT 0 CHECK (total_days >= 0),
    consecutive_days INTEGER NOT NULL DEFAULT 0 CHECK (consecutive_days >= 0),
    last_sign TEXT,
    points INTEGER NOT NULL DEFAULT 0 CHECK (points >= 0),
    updated_at INTEGER NOT NULL
  )`,
  `CREATE TABLE IF NOT EXISTS sign_history (
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    sign_date TEXT NOT NULL,
    signed_at INTEGER,
    PRIMARY KEY (user_id, sign_date)
  )`,
  `CREATE TABLE IF NOT EXISTS shop_items (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    item_id TEXT NOT NULL,
    amount INTEGER NOT NULL CHECK (amount >= 1),
    points INTEGER NOT NULL CHECK (points >= 0),
    stock INTEGER CHECK (stock IS NULL OR stock >= 0),
    image TEXT NOT NULL,
    description TEXT NOT NULL,
    server_id TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT
  )`,
  `CREATE INDEX IF NOT EXISTS idx_shop_items_server ON shop_items(server_id)`,
  `CREATE TABLE IF NOT EXISTS coupons (
    code TEXT PRIMARY KEY COLLATE NOCASE,
    type TEXT NOT NULL CHECK (type IN ('item', 'bundle')),
    designated_player TEXT,
    expires_at TEXT NOT NULL,
    one_time_use INTEGER NOT NULL CHECK (one_time_use IN (0, 1)),
    used INTEGER NOT NULL DEFAULT 0 CHECK (used IN (0, 1)),
    server_id TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at INTEGER NOT NULL
  )`,
  `CREATE INDEX IF NOT EXISTS idx_coupons_server ON coupons(server_id)`,
  `CREATE TABLE IF NOT EXISTS coupon_items (
    coupon_code TEXT NOT NULL REFERENCES coupons(code) ON DELETE CASCADE,
    position INTEGER NOT NULL,
    item_id TEXT NOT NULL,
    amount INTEGER NOT NULL CHECK (amount >= 1),
    PRIMARY KEY (coupon_code, position)
  )`,
  `CREATE TABLE IF NOT EXISTS coupon_usages (
    coupon_code TEXT NOT NULL REFERENCES coupons(code) ON DELETE CASCADE,
    username_key TEXT NOT NULL,
    username TEXT NOT NULL,
    used_at INTEGER,
    PRIMARY KEY (coupon_code, username_key)
  )`,
  `CREATE TABLE IF NOT EXISTS plugin_coupon_requests (
    server_id TEXT NOT NULL,
    request_id TEXT NOT NULL,
    payload_hash TEXT NOT NULL,
    status_code INTEGER NOT NULL,
    response_json TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    PRIMARY KEY (server_id, request_id)
  )`,
  `CREATE TABLE IF NOT EXISTS plugin_online_sessions (
    server_id TEXT NOT NULL,
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    authorized_until INTEGER NOT NULL,
    login_at INTEGER,
    last_seen_at INTEGER,
    lease_expires_at INTEGER,
    updated_at INTEGER NOT NULL,
    PRIMARY KEY (server_id, user_id)
  )`,
  `CREATE TABLE IF NOT EXISTS plugin_login_attempts (
    attempt_id TEXT PRIMARY KEY,
    server_id TEXT NOT NULL,
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    expires_at INTEGER NOT NULL,
    confirmed_at INTEGER,
    created_at INTEGER NOT NULL
  )`,
  `CREATE INDEX IF NOT EXISTS idx_plugin_login_attempts_expiry ON plugin_login_attempts(expires_at)`,
  `CREATE INDEX IF NOT EXISTS idx_plugin_login_attempts_server_user ON plugin_login_attempts(server_id, user_id)`,
  `CREATE TABLE IF NOT EXISTS ports (
    key TEXT PRIMARY KEY,
    port INTEGER NOT NULL CHECK (port BETWEEN 1 AND 65535),
    updated_at INTEGER NOT NULL
  )`,
  `CREATE TABLE IF NOT EXISTS plugin_tokens (
    token_id TEXT PRIMARY KEY,
    server_id TEXT NOT NULL,
    scope TEXT NOT NULL CHECK (scope IN ('whitelist', 'coupon.redeem', 'all')),
    token_hash TEXT NOT NULL UNIQUE,
    created_at INTEGER NOT NULL,
    expires_at INTEGER,
    revoked_at INTEGER
  )`,
  `CREATE INDEX IF NOT EXISTS idx_plugin_tokens_server_scope ON plugin_tokens(server_id, scope)`,
  `CREATE TABLE IF NOT EXISTS app_config (
    key TEXT PRIMARY KEY,
    value TEXT NOT NULL,
    updated_at INTEGER NOT NULL
  )`,
  `CREATE TABLE IF NOT EXISTS status_samples (
    id INTEGER PRIMARY KEY,
    server_key TEXT NOT NULL,
    server_name TEXT NOT NULL,
    host TEXT NOT NULL,
    port INTEGER NOT NULL,
    online INTEGER NOT NULL CHECK (online IN (0, 1)),
    latency_ms INTEGER,
    status_json TEXT NOT NULL,
    checked_at INTEGER NOT NULL
  )`,
  `CREATE INDEX IF NOT EXISTS idx_status_samples_checked_at ON status_samples(checked_at)`,
  `CREATE INDEX IF NOT EXISTS idx_status_samples_key_checked_online ON status_samples(server_key, checked_at DESC, online)`,
  `CREATE TABLE IF NOT EXISTS status_alert_state (
    target_key TEXT PRIMARY KEY,
    outage_started_at INTEGER,
    alert_sent_at INTEGER,
    updated_at INTEGER NOT NULL
  )`,
  `CREATE TABLE IF NOT EXISTS servers (
    server_id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    enabled INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
    sort_order INTEGER NOT NULL DEFAULT 0,
    allowed_cidrs TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
  )`,
  `CREATE TABLE IF NOT EXISTS server_item_catalogs (
    server_id TEXT PRIMARY KEY REFERENCES servers(server_id) ON DELETE CASCADE,
    source TEXT NOT NULL DEFAULT 'plugin',
    source_detail TEXT NOT NULL DEFAULT '',
    items_json TEXT NOT NULL,
    updated_at INTEGER NOT NULL
  )`,
  `CREATE TABLE IF NOT EXISTS user_server_stats (
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    server_id TEXT NOT NULL REFERENCES servers(server_id) ON DELETE CASCADE,
    online_time_ms INTEGER NOT NULL DEFAULT 0 CHECK (online_time_ms >= 0),
    last_login TEXT,
    updated_at INTEGER NOT NULL,
    PRIMARY KEY (user_id, server_id)
  )`,
  `CREATE INDEX IF NOT EXISTS idx_user_server_stats_server_online ON user_server_stats(server_id, online_time_ms DESC)`,
  `CREATE INDEX IF NOT EXISTS idx_sign_history_date ON sign_history(sign_date)`,
  `CREATE INDEX IF NOT EXISTS idx_users_status_online ON users(status, online_time_ms DESC)`,
  `CREATE INDEX IF NOT EXISTS idx_sign_accounts_points ON sign_accounts(points DESC)`,
  `CREATE INDEX IF NOT EXISTS idx_plugin_online_sessions_lease ON plugin_online_sessions(lease_expires_at) WHERE login_at IS NOT NULL`,
  // Cloudflare 零绑卡回退媒体存储表（受总容量护栏保护）
  `CREATE TABLE IF NOT EXISTS media_blobs (
    key TEXT PRIMARY KEY,
    content_type TEXT NOT NULL,
    size_bytes INTEGER NOT NULL CHECK (size_bytes >= 0),
    data BLOB NOT NULL,
    updated_at INTEGER NOT NULL
  )`,
];
