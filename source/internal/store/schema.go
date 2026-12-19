package store

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Schema 是 Go 版规范化 SQLite 的最新完整结构。
const Schema = `CREATE TABLE schema_migrations (
    version TEXT PRIMARY KEY,
    applied_at INTEGER NOT NULL
);
CREATE TABLE users (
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
);
CREATE TABLE sign_accounts (
    user_id INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    total_days INTEGER NOT NULL DEFAULT 0 CHECK (total_days >= 0),
    consecutive_days INTEGER NOT NULL DEFAULT 0 CHECK (consecutive_days >= 0),
    last_sign TEXT,
    points INTEGER NOT NULL DEFAULT 0 CHECK (points >= 0),
    updated_at INTEGER NOT NULL
);
CREATE TABLE sign_history (
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    sign_date TEXT NOT NULL,
    signed_at INTEGER,
    PRIMARY KEY (user_id, sign_date)
);
CREATE TABLE shop_items (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    item_id TEXT NOT NULL,
    amount INTEGER NOT NULL CHECK (amount >= 1),
    points INTEGER NOT NULL CHECK (points >= 0),
    stock INTEGER CHECK (stock IS NULL OR stock >= 0),
    image TEXT NOT NULL,
    description TEXT NOT NULL,
    created_at TEXT NOT NULL,
    updated_at TEXT
);
CREATE TABLE coupons (
    code TEXT PRIMARY KEY COLLATE NOCASE,
    type TEXT NOT NULL CHECK (type IN ('item', 'bundle')),
    designated_player TEXT,
    expires_at TEXT NOT NULL,
    one_time_use INTEGER NOT NULL CHECK (one_time_use IN (0, 1)),
    used INTEGER NOT NULL DEFAULT 0 CHECK (used IN (0, 1)),
    created_at TEXT NOT NULL,
    updated_at INTEGER NOT NULL
);
CREATE TABLE coupon_items (
    coupon_code TEXT NOT NULL REFERENCES coupons(code) ON DELETE CASCADE,
    position INTEGER NOT NULL,
    item_id TEXT NOT NULL,
    amount INTEGER NOT NULL CHECK (amount >= 1),
    PRIMARY KEY (coupon_code, position)
);
CREATE TABLE coupon_usages (
    coupon_code TEXT NOT NULL REFERENCES coupons(code) ON DELETE CASCADE,
    username_key TEXT NOT NULL,
    username TEXT NOT NULL,
    used_at INTEGER,
    PRIMARY KEY (coupon_code, username_key)
);
CREATE TABLE plugin_coupon_requests (
    server_id TEXT NOT NULL,
    request_id TEXT NOT NULL,
    payload_hash TEXT NOT NULL,
    status_code INTEGER NOT NULL,
    response_json TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    PRIMARY KEY (server_id, request_id)
);
CREATE TABLE plugin_online_sessions (
    server_id TEXT NOT NULL,
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    authorized_until INTEGER NOT NULL,
    login_at INTEGER,
    last_seen_at INTEGER,
    lease_expires_at INTEGER,
    updated_at INTEGER NOT NULL,
    PRIMARY KEY (server_id, user_id)
);
CREATE TABLE plugin_login_attempts (
    attempt_id TEXT PRIMARY KEY,
    server_id TEXT NOT NULL,
    user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    expires_at INTEGER NOT NULL,
    confirmed_at INTEGER,
    created_at INTEGER NOT NULL
);
CREATE INDEX idx_plugin_login_attempts_expiry ON plugin_login_attempts(expires_at);
CREATE INDEX idx_plugin_login_attempts_server_user ON plugin_login_attempts(server_id,user_id);
CREATE TABLE ports (
    key TEXT PRIMARY KEY,
    port INTEGER NOT NULL CHECK (port BETWEEN 1 AND 65535),
    updated_at INTEGER NOT NULL
);
CREATE TABLE plugin_tokens (
    token_id TEXT PRIMARY KEY,
    server_id TEXT NOT NULL,
    scope TEXT NOT NULL CHECK (scope IN ('whitelist', 'coupon.redeem', 'all')),
    token_hash TEXT NOT NULL UNIQUE,
    created_at INTEGER NOT NULL,
    expires_at INTEGER,
    revoked_at INTEGER
);
CREATE INDEX idx_plugin_tokens_server_scope ON plugin_tokens(server_id, scope);
CREATE TABLE app_config (
    key TEXT PRIMARY KEY,
    value TEXT NOT NULL,
    updated_at INTEGER NOT NULL
);
CREATE TABLE status_samples (
    id INTEGER PRIMARY KEY,
    server_key TEXT NOT NULL,
    server_name TEXT NOT NULL,
    host TEXT NOT NULL,
    port INTEGER NOT NULL,
    online INTEGER NOT NULL CHECK (online IN (0, 1)),
    latency_ms INTEGER,
    status_json TEXT NOT NULL,
    checked_at INTEGER NOT NULL
);
CREATE INDEX idx_status_samples_checked_at ON status_samples(checked_at);
CREATE INDEX idx_status_samples_key_checked_online ON status_samples(server_key, checked_at DESC, online);
CREATE TABLE status_alert_state (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    outage_started_at INTEGER,
    alert_sent_at INTEGER,
    updated_at INTEGER NOT NULL
);
CREATE INDEX idx_sign_history_date ON sign_history(sign_date);
CREATE INDEX idx_users_status_online ON users(status, online_time_ms DESC);
CREATE INDEX idx_sign_accounts_points ON sign_accounts(points DESC);
CREATE INDEX idx_plugin_online_sessions_lease ON plugin_online_sessions(lease_expires_at) WHERE login_at IS NOT NULL;
`

const (
	// SchemaVersion 是当前程序要求的最新 SQLite schema 版本。
	SchemaVersion = "0009_compact_status_samples"
	// SchemaUserVersion 是与 SchemaVersion 对应的 SQLite PRAGMA user_version 序号。
	SchemaUserVersion = 9
)

type schemaMigrationStep struct {
	Version     string
	UserVersion int
	Apply       func(ctx context.Context, tx *sql.Tx) error
}

// orderedSchemaMigrations 定义按顺序递增的规范化 schema 演进链路。
// 后续版本新增表或字段时，只需在此追加一步并更新 Schema / SchemaVersion / SchemaUserVersion，
// 程序启动时即可自动识别旧库、备份并按序升级。
var orderedSchemaMigrations = []schemaMigrationStep{
	{
		Version:     "0001_normalized",
		UserVersion: 1,
	},
	{
		Version:     "0002_plugin_login_attempts_leases",
		UserVersion: 2,
		Apply:       applyMigration0002,
	},
	{
		Version:     "0003_app_config",
		UserVersion: 3,
		Apply:       applyMigration0003,
	},
	{
		Version:     "0004_status_monitor",
		UserVersion: 4,
		Apply:       applyMigration0004,
	},
	{
		Version:     "0005_v105_auto_migration",
		UserVersion: 5,
		Apply:       applyMigration0005,
	},
	{
		Version:     "0006_v107_perf_indexes",
		UserVersion: 6,
		Apply:       applyMigration0006,
	},
	{
		Version:     "0007_plugin_scope_all",
		UserVersion: 7,
		Apply:       applyMigration0007,
	},
	{
		Version:     "0008_v110_perf_indexes",
		UserVersion: 8,
		Apply:       applyMigration0008,
	},
	{
		Version:     "0009_compact_status_samples",
		UserVersion: 9,
		Apply:       applyMigration0009,
	},
}

// AutoMigrateResult 描述自动检测并升级旧数据库的结果。
type AutoMigrateResult struct {
	PreviousVersion string
	CurrentVersion  string
	BackupPath      string
	Upgraded        bool
}

func schemaVersionIndex(version string) int {
	trimmed := strings.TrimSpace(version)
	for i, step := range orderedSchemaMigrations {
		if step.Version == trimmed {
			return i
		}
	}
	return -1
}

// IsKnownSchemaVersion 判断版本号是否在当前程序支持的演进链路中。
func IsKnownSchemaVersion(version string) bool {
	return schemaVersionIndex(version) >= 0
}

// CurrentSchemaVersion 读取当前数据库的最新 schema_migrations 版本号。
func CurrentSchemaVersion(ctx context.Context, db *sql.DB) (string, bool, error) {
	var migrationTable int
	if err := db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='schema_migrations'").Scan(&migrationTable); err != nil {
		return "", false, err
	}
	if migrationTable == 0 {
		return "", false, nil
	}
	var currentVersion string
	if err := db.QueryRowContext(ctx,
		"SELECT version FROM schema_migrations ORDER BY applied_at DESC, rowid DESC LIMIT 1").Scan(&currentVersion); err != nil {
		return "", true, err
	}
	return strings.TrimSpace(currentVersion), true, nil
}

// Migrate 创建新 schema，或把任意已知旧版规范化 schema 按序升级到当前版本。
func Migrate(ctx context.Context, db *sql.DB) error {
	currentVersion, hasTable, err := CurrentSchemaVersion(ctx, db)
	if err != nil {
		return err
	}
	if hasTable {
		currentIdx := schemaVersionIndex(currentVersion)
		if currentIdx < 0 {
			return fmt.Errorf("不支持的 SQLite schema 版本（可能高于当前程序版本）: %s", currentVersion)
		}
		targetIdx := len(orderedSchemaMigrations) - 1
		if currentIdx == targetIdx {
			_, _ = db.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", SchemaUserVersion))
			return nil
		}
		for idx := currentIdx + 1; idx <= targetIdx; idx++ {
			step := orderedSchemaMigrations[idx]
			if err := runMigrationStep(ctx, db, step); err != nil {
				return fmt.Errorf("升级数据库 schema 到 %s 失败: %w", step.Version, err)
			}
		}
		return nil
	}
	var existingTables int
	if err := db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'").Scan(&existingTables); err != nil {
		return err
	}
	if existingTables != 0 {
		return fmt.Errorf("SQLite 文件已有业务表但缺少 schema_migrations；拒绝初始化覆盖")
	}
	return createInitialSchema(ctx, db)
}

// BackupAndAutoMigrate 检测已初始化数据库是否为旧版本；若是，先执行 WAL checkpoint 与自动备份，再升级到当前最新版本。
func BackupAndAutoMigrate(ctx context.Context, dbPath string, db *sql.DB) (AutoMigrateResult, error) {
	currentVersion, hasTable, err := CurrentSchemaVersion(ctx, db)
	if err != nil {
		return AutoMigrateResult{}, fmt.Errorf("读取数据库 schema 版本失败: %w", err)
	}
	if !hasTable {
		return AutoMigrateResult{}, fmt.Errorf("数据库缺少规范化 schema_migrations，未初始化")
	}
	currentIdx := schemaVersionIndex(currentVersion)
	if currentIdx < 0 {
		return AutoMigrateResult{}, fmt.Errorf("数据库 schema 版本不受支持（可能来自更高版本程序）: %s", currentVersion)
	}
	if currentVersion == SchemaVersion {
		_, _ = db.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", SchemaUserVersion))
		return AutoMigrateResult{
			PreviousVersion: currentVersion,
			CurrentVersion:  SchemaVersion,
			Upgraded:        false,
		}, nil
	}

	var backupPath string
	trimmedPath := strings.TrimSpace(dbPath)
	if trimmedPath != "" && trimmedPath != ":memory:" {
		_ = CheckpointWAL(ctx, db, "TRUNCATE")
		backupPath, err = backupSQLiteFile(trimmedPath, currentVersion)
		if err != nil {
			return AutoMigrateResult{}, fmt.Errorf("升级前自动备份旧数据库失败: %w", err)
		}
	}

	if err := Migrate(ctx, db); err != nil {
		return AutoMigrateResult{
			PreviousVersion: currentVersion,
			BackupPath:      backupPath,
		}, err
	}
	return AutoMigrateResult{
		PreviousVersion: currentVersion,
		CurrentVersion:  SchemaVersion,
		BackupPath:      backupPath,
		Upgraded:        true,
	}, nil
}

func backupSQLiteFile(dbPath, oldVersion string) (string, error) {
	abs, err := filepath.Abs(dbPath)
	if err != nil {
		return "", err
	}
	safeVer := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			return r
		}
		return '_'
	}, oldVersion)
	if safeVer == "" {
		safeVer = "legacy"
	}
	stamp := time.Now().Format("20060102-150405")
	backupPath := fmt.Sprintf("%s.bak-%s-%s", abs, safeVer, stamp)
	for suffix := 1; ; suffix++ {
		if _, statErr := os.Stat(backupPath); os.IsNotExist(statErr) {
			break
		}
		backupPath = fmt.Sprintf("%s.bak-%s-%s-%d", abs, safeVer, stamp, suffix)
	}

	src, err := os.Open(abs)
	if err != nil {
		return "", err
	}
	defer src.Close()

	tmpPath := backupPath + ".tmp"
	dst, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(dst, src); err != nil {
		_ = dst.Close()
		_ = os.Remove(tmpPath)
		return "", err
	}
	if err := dst.Sync(); err != nil {
		_ = dst.Close()
		_ = os.Remove(tmpPath)
		return "", err
	}
	if err := dst.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	if err := os.Rename(tmpPath, backupPath); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	return backupPath, nil
}

func runMigrationStep(ctx context.Context, db *sql.DB, step schemaMigrationStep) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if step.Apply != nil {
		if err := step.Apply(ctx, tx); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx,
		"INSERT OR REPLACE INTO schema_migrations(version, applied_at) VALUES(?, unixepoch('subsec') * 1000)",
		step.Version); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if step.UserVersion > 0 {
		_, _ = db.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", step.UserVersion))
	}
	return nil
}

func createInitialSchema(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	for _, statement := range strings.Split(Schema, ";") {
		if strings.TrimSpace(statement) == "" {
			continue
		}
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx,
		"INSERT INTO schema_migrations(version, applied_at) VALUES(?, unixepoch('subsec') * 1000)",
		SchemaVersion); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	_, _ = db.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", SchemaUserVersion))
	return nil
}

func columnExists(ctx context.Context, tx *sql.Tx, table, column string) (bool, error) {
	rows, err := tx.QueryContext(ctx, fmt.Sprintf("PRAGMA table_info(%s)", table))
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid, notNull, pk int
		var name, colType string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			return false, err
		}
		if strings.EqualFold(name, column) {
			return true, nil
		}
	}
	return false, rows.Err()
}

func applyMigration0002(ctx context.Context, tx *sql.Tx) error {
	for _, col := range []string{"last_seen_at", "lease_expires_at"} {
		exists, err := columnExists(ctx, tx, "plugin_online_sessions", col)
		if err != nil {
			return err
		}
		if !exists {
			if _, err := tx.ExecContext(ctx, "ALTER TABLE plugin_online_sessions ADD COLUMN "+col+" INTEGER"); err != nil {
				return err
			}
		}
	}
	for _, statement := range []string{
		"UPDATE plugin_online_sessions SET login_at = NULL,last_seen_at = NULL,lease_expires_at = NULL",
		`CREATE TABLE IF NOT EXISTS plugin_login_attempts (
			attempt_id TEXT PRIMARY KEY,
			server_id TEXT NOT NULL,
			user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			expires_at INTEGER NOT NULL,
			confirmed_at INTEGER,
			created_at INTEGER NOT NULL
		)`,
		"CREATE INDEX IF NOT EXISTS idx_plugin_login_attempts_expiry ON plugin_login_attempts(expires_at)",
		"CREATE INDEX IF NOT EXISTS idx_plugin_login_attempts_server_user ON plugin_login_attempts(server_id,user_id)",
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

func applyMigration0003(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS app_config (key TEXT PRIMARY KEY,value TEXT NOT NULL,updated_at INTEGER NOT NULL)")
	return err
}

func applyMigration0004(ctx context.Context, tx *sql.Tx) error {
	for _, statement := range []string{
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
		"CREATE INDEX IF NOT EXISTS idx_status_samples_server_time ON status_samples(server_key, checked_at DESC)",
		"CREATE INDEX IF NOT EXISTS idx_status_samples_checked_at ON status_samples(checked_at)",
		`CREATE TABLE IF NOT EXISTS status_alert_state (
			id INTEGER PRIMARY KEY CHECK (id = 1),
			outage_started_at INTEGER,
			alert_sent_at INTEGER,
			updated_at INTEGER NOT NULL
		)`,
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

func applyMigration0005(ctx context.Context, tx *sql.Tx) error {
	// v1.0.5 引入自动识别旧库并按序升级机制：确保基础配置表与索引完整存在，不修改已有业务数据。
	for _, statement := range []string{
		"CREATE TABLE IF NOT EXISTS app_config (key TEXT PRIMARY KEY,value TEXT NOT NULL,updated_at INTEGER NOT NULL)",
		"CREATE INDEX IF NOT EXISTS idx_status_samples_server_time ON status_samples(server_key, checked_at DESC)",
		"CREATE INDEX IF NOT EXISTS idx_status_samples_checked_at ON status_samples(checked_at)",
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

func tableExists(ctx context.Context, tx *sql.Tx, table string) (bool, error) {
	var count int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?", table).Scan(&count); err != nil {
		return false, err
	}
	return count > 0, nil
}

func applyMigration0006(ctx context.Context, tx *sql.Tx) error {
	// v1.0.7 高负载索引优化：加速排行榜排序与插件在线租约扫描，兼容精简旧库测试。
	if ok, err := tableExists(ctx, tx, "users"); err != nil {
		return err
	} else if ok {
		hasStatus, err := columnExists(ctx, tx, "users", "status")
		if err != nil {
			return err
		}
		hasOnline, err := columnExists(ctx, tx, "users", "online_time_ms")
		if err != nil {
			return err
		}
		if hasStatus && hasOnline {
			if _, err := tx.ExecContext(ctx, "CREATE INDEX IF NOT EXISTS idx_users_status_online ON users(status, online_time_ms DESC)"); err != nil {
				return err
			}
		}
	}
	if ok, err := tableExists(ctx, tx, "sign_accounts"); err != nil {
		return err
	} else if ok {
		if _, err := tx.ExecContext(ctx, "CREATE INDEX IF NOT EXISTS idx_sign_accounts_points ON sign_accounts(points DESC)"); err != nil {
			return err
		}
	}
	if ok, err := tableExists(ctx, tx, "plugin_online_sessions"); err != nil {
		return err
	} else if ok {
		hasLease, err := columnExists(ctx, tx, "plugin_online_sessions", "lease_expires_at")
		if err != nil {
			return err
		}
		hasLogin, err := columnExists(ctx, tx, "plugin_online_sessions", "login_at")
		if err != nil {
			return err
		}
		if hasLease && hasLogin {
			if _, err := tx.ExecContext(ctx, "CREATE INDEX IF NOT EXISTS idx_plugin_online_sessions_lease ON plugin_online_sessions(lease_expires_at) WHERE login_at IS NOT NULL"); err != nil {
				return err
			}
		}
	}
	return nil
}

func applyMigration0007(ctx context.Context, tx *sql.Tx) error {
	// 扩展 plugin_tokens.scope 允许统一插件的 'all' 权限，同时完整保留历史双插件令牌。
	ok, err := tableExists(ctx, tx, "plugin_tokens")
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	for _, statement := range []string{
		`CREATE TABLE plugin_tokens_new (
			token_id TEXT PRIMARY KEY,
			server_id TEXT NOT NULL,
			scope TEXT NOT NULL CHECK (scope IN ('whitelist', 'coupon.redeem', 'all')),
			token_hash TEXT NOT NULL UNIQUE,
			created_at INTEGER NOT NULL,
			expires_at INTEGER,
			revoked_at INTEGER
		)`,
		`INSERT INTO plugin_tokens_new (token_id, server_id, scope, token_hash, created_at, expires_at, revoked_at)
		 SELECT token_id, server_id, scope, token_hash, created_at, expires_at, revoked_at FROM plugin_tokens`,
		`DROP TABLE plugin_tokens`,
		`ALTER TABLE plugin_tokens_new RENAME TO plugin_tokens`,
		`CREATE INDEX IF NOT EXISTS idx_plugin_tokens_server_scope ON plugin_tokens(server_id, scope)`,
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

func applyMigration0008(ctx context.Context, tx *sql.Tx) error {
	// v1.1.0 性能优化索引：为状态监控 7 天在线率统计增加覆盖索引，为登录尝试定点清理增加联合索引。
	if ok, err := tableExists(ctx, tx, "status_samples"); err != nil {
		return err
	} else if ok {
		if _, err := tx.ExecContext(ctx, "CREATE INDEX IF NOT EXISTS idx_status_samples_key_checked_online ON status_samples(server_key, checked_at DESC, online)"); err != nil {
			return err
		}
	}
	if ok, err := tableExists(ctx, tx, "plugin_login_attempts"); err != nil {
		return err
	} else if ok {
		if _, err := tx.ExecContext(ctx, "CREATE INDEX IF NOT EXISTS idx_plugin_login_attempts_server_user ON plugin_login_attempts(server_id, user_id)"); err != nil {
			return err
		}
	}
	return nil
}

func applyMigration0009(ctx context.Context, tx *sql.Tx) error {
	// 精简 status_samples 历史样本的冗余 status_json（仅保留每条线路最新 1 条完整 JSON），
	// 并移除已被覆盖索引 idx_status_samples_key_checked_online 包含的冗余索引 idx_status_samples_server_time。
	ok, err := tableExists(ctx, tx, "status_samples")
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	if _, err := tx.ExecContext(ctx, "DROP INDEX IF EXISTS idx_status_samples_server_time"); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE status_samples
		SET status_json = '{}'
		WHERE status_json != '{}'
		  AND id NOT IN (
			SELECT id FROM (
				SELECT id, ROW_NUMBER() OVER (PARTITION BY server_key ORDER BY checked_at DESC, id DESC) AS rn
				FROM status_samples
			) WHERE rn = 1
		  )`); err != nil {
		return err
	}
	return nil
}
