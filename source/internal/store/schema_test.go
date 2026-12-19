package store

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

func TestMigrateFromInitialNormalizedSchema(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	for _, statement := range []string{
		"CREATE TABLE schema_migrations(version TEXT PRIMARY KEY, applied_at INTEGER NOT NULL)",
		"INSERT INTO schema_migrations(version,applied_at) VALUES('0001_normalized',1)",
		"CREATE TABLE users(id INTEGER PRIMARY KEY)",
		"CREATE TABLE plugin_online_sessions(server_id TEXT NOT NULL,user_id INTEGER NOT NULL,authorized_until INTEGER NOT NULL,login_at INTEGER,updated_at INTEGER NOT NULL,PRIMARY KEY(server_id,user_id))",
		"INSERT INTO plugin_online_sessions(server_id,user_id,authorized_until,login_at,updated_at) VALUES('survival-1',1,9999999999999,1234,1234)",
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}

	if err := Migrate(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	var version string
	if err := db.QueryRow("SELECT version FROM schema_migrations ORDER BY applied_at DESC,rowid DESC LIMIT 1").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != SchemaVersion {
		t.Fatalf("schema version=%q, want %q", version, SchemaVersion)
	}
	columns := map[string]bool{}
	rows, err := db.Query("PRAGMA table_info(plugin_online_sessions)")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var ordinal, notNull, primaryKey int
		var name, columnType string
		var defaultValue sql.NullString
		if err := rows.Scan(&ordinal, &name, &columnType, &notNull, &defaultValue, &primaryKey); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		columns[name] = true
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	if !columns["last_seen_at"] || !columns["lease_expires_at"] {
		t.Fatalf("session lease columns missing: %#v", columns)
	}
	var legacyLoginAt sql.NullInt64
	if err := db.QueryRow("SELECT login_at FROM plugin_online_sessions WHERE server_id='survival-1'").Scan(&legacyLoginAt); err != nil {
		t.Fatal(err)
	}
	if legacyLoginAt.Valid {
		t.Fatalf("early prototype session must not be treated as confirmed online: %d", legacyLoginAt.Int64)
	}
	var attemptsTable int
	if err := db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='plugin_login_attempts'").Scan(&attemptsTable); err != nil {
		t.Fatal(err)
	}
	if attemptsTable != 1 {
		t.Fatal("login-attempt table was not created")
	}
}

func TestMigrateFrom0003AddsStatusMonitorTables(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	for _, statement := range []string{
		"CREATE TABLE schema_migrations(version TEXT PRIMARY KEY, applied_at INTEGER NOT NULL)",
		"INSERT INTO schema_migrations(version,applied_at) VALUES('0003_app_config',1)",
		"CREATE TABLE app_config(key TEXT PRIMARY KEY,value TEXT NOT NULL,updated_at INTEGER NOT NULL)",
		"INSERT INTO app_config(key,value,updated_at) VALUES('siteName','嘎嘣脆综合管理系统',1)",
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := Migrate(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"status_samples", "status_alert_state"} {
		var count int
		if err := db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?", table).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 1 {
			t.Fatalf("迁移后缺少表 %s", table)
		}
	}
	var value string
	if err := db.QueryRow("SELECT value FROM app_config WHERE key='siteName'").Scan(&value); err != nil || value != "嘎嘣脆综合管理系统" {
		t.Fatalf("迁移不应改动管理员配置: value=%q err=%v", value, err)
	}
}

func TestBackupAndAutoMigrateUpgradesLegacySchema(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "gbcserver.db")

	db, err := OpenSQLite(dbPath, OpenOptions{MaxOpenConns: 1, BusyTimeoutMS: 5000})
	if err != nil {
		t.Fatalf("打开 SQLite 失败: %v", err)
	}
	defer db.Close()

	if err := Migrate(ctx, db); err != nil {
		t.Fatalf("初始化 schema 失败: %v", err)
	}

	// 写入业务数据并模拟 v1.0.4 (0004_status_monitor) 旧库状态
	if err := (ConfigStore{DB: db}).Set(ctx, "serverID", "survival-legacy"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "UPDATE schema_migrations SET version = '0004_status_monitor' WHERE version = ?", SchemaVersion); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "PRAGMA user_version = 4"); err != nil {
		t.Fatal(err)
	}

	res, err := BackupAndAutoMigrate(ctx, dbPath, db)
	if err != nil {
		t.Fatalf("自动升级旧库失败: %v", err)
	}
	if !res.Upgraded {
		t.Fatalf("期望 Upgraded=true，得到 %+v", res)
	}
	if res.PreviousVersion != "0004_status_monitor" || res.CurrentVersion != SchemaVersion {
		t.Fatalf("版本转换不符合预期: %+v", res)
	}
	if res.BackupPath == "" || !strings.Contains(filepath.Base(res.BackupPath), ".bak-0004_status_monitor-") {
		t.Fatalf("备份文件路径不符合预期: %q", res.BackupPath)
	}
	info, err := os.Stat(res.BackupPath)
	if err != nil || info.Size() == 0 {
		t.Fatalf("备份文件应存在且非空: err=%v info=%v", err, info)
	}

	var userVersion int
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&userVersion); err != nil {
		t.Fatal(err)
	}
	if userVersion != SchemaUserVersion {
		t.Fatalf("PRAGMA user_version=%d，期望 %d", userVersion, SchemaUserVersion)
	}

	val, ok, err := (ConfigStore{DB: db}).Get(ctx, "serverID")
	if err != nil || !ok || val != "survival-legacy" {
		t.Fatalf("升级后业务数据丢失: val=%q ok=%v err=%v", val, ok, err)
	}

	// 再次执行应幂等，不再重复升级或备份
	second, err := BackupAndAutoMigrate(ctx, dbPath, db)
	if err != nil {
		t.Fatalf("幂等检测失败: %v", err)
	}
	if second.Upgraded || second.BackupPath != "" || second.CurrentVersion != SchemaVersion {
		t.Fatalf("最新版本库不应再次触发升级或备份: %+v", second)
	}
}

func TestBackupAndAutoMigrateRejectsUnknownFutureSchema(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "future.db")

	db, err := OpenSQLite(dbPath, OpenOptions{MaxOpenConns: 1, BusyTimeoutMS: 5000})
	if err != nil {
		t.Fatalf("打开 SQLite 失败: %v", err)
	}
	defer db.Close()

	if err := Migrate(ctx, db); err != nil {
		t.Fatalf("初始化 schema 失败: %v", err)
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO schema_migrations(version, applied_at) VALUES('9999_future_schema', 9999999999999)"); err != nil {
		t.Fatal(err)
	}

	if _, err := BackupAndAutoMigrate(ctx, dbPath, db); err == nil {
		t.Fatal("未知/更高版本 schema 应被安全拒绝")
	}
}

func TestMigration0009CompactsHistoricalStatusSamplesAndDropsRedundantIndex(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "v8.db")

	db, err := OpenSQLite(dbPath, OpenOptions{MaxOpenConns: 1, BusyTimeoutMS: 5000})
	if err != nil {
		t.Fatalf("打开 SQLite 失败: %v", err)
	}
	defer db.Close()

	for _, statement := range []string{
		"CREATE TABLE schema_migrations(version TEXT PRIMARY KEY, applied_at INTEGER NOT NULL)",
		"INSERT INTO schema_migrations(version, applied_at) VALUES('0008_v110_perf_indexes', 1)",
		"PRAGMA user_version = 8",
		`CREATE TABLE status_samples (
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
		"CREATE INDEX idx_status_samples_server_time ON status_samples(server_key, checked_at DESC)",
		"CREATE INDEX idx_status_samples_checked_at ON status_samples(checked_at)",
		"CREATE INDEX idx_status_samples_key_checked_online ON status_samples(server_key, checked_at DESC, online)",
		`INSERT INTO status_samples(id,server_key,server_name,host,port,online,latency_ms,status_json,checked_at) VALUES
			(1,'a:25565','A','a',25565,1,12,'{"online":true,"motd":"old-a"}',1000),
			(2,'a:25565','A','a',25565,1,15,'{"online":true,"motd":"latest-a"}',2000),
			(3,'b:25565','B','b',25565,0,0,'{"online":false,"error":"old-b"}',1500),
			(4,'b:25565','B','b',25565,1,20,'{"online":true,"motd":"latest-b"}',2500)`,
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatalf("准备 v8 测试库失败: %v", err)
		}
	}

	res, err := BackupAndAutoMigrate(ctx, dbPath, db)
	if err != nil {
		t.Fatalf("自动迁移失败: %v", err)
	}
	if !res.Upgraded || res.CurrentVersion != SchemaVersion {
		t.Fatalf("迁移结果不符合预期: %+v", res)
	}

	var redundantIdx int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name='idx_status_samples_server_time'").Scan(&redundantIdx); err != nil {
		t.Fatal(err)
	}
	if redundantIdx != 0 {
		t.Fatalf("冗余索引 idx_status_samples_server_time 应被移除，实际=%d", redundantIdx)
	}

	expected := map[int]string{
		1: "{}",
		2: `{"online":true,"motd":"latest-a"}`,
		3: "{}",
		4: `{"online":true,"motd":"latest-b"}`,
	}
	for id, want := range expected {
		var got string
		if err := db.QueryRowContext(ctx, "SELECT status_json FROM status_samples WHERE id=?", id).Scan(&got); err != nil {
			t.Fatalf("读取样本 %d 失败: %v", id, err)
		}
		if got != want {
			t.Fatalf("样本 %d status_json 不符: got=%q want=%q", id, got, want)
		}
	}
}
