package store

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func TestMigration0010MultiServerL2UpgradesV9Database(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "v9.db")

	db, err := OpenSQLite(dbPath, OpenOptions{MaxOpenConns: 1, BusyTimeoutMS: 5000})
	if err != nil {
		t.Fatalf("打开 SQLite 失败: %v", err)
	}
	defer db.Close()

	// 构造接近真实的 0009_compact_status_samples 旧库
	for _, stmt := range []string{
		`CREATE TABLE schema_migrations (version TEXT PRIMARY KEY, applied_at INTEGER NOT NULL)`,
		`INSERT INTO schema_migrations(version, applied_at) VALUES('0009_compact_status_samples', 1)`,
		`PRAGMA user_version = 9`,
		`CREATE TABLE users (
			id INTEGER PRIMARY KEY,
			name TEXT NOT NULL,
			name_key TEXT NOT NULL UNIQUE,
			uuid TEXT NOT NULL UNIQUE,
			password_hash TEXT NOT NULL,
			email TEXT NOT NULL,
			email_key TEXT NOT NULL UNIQUE,
			status TEXT NOT NULL,
			join_date TEXT NOT NULL,
			online_time_ms INTEGER NOT NULL DEFAULT 0,
			last_login TEXT,
			avatar_filename TEXT,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		)`,
		`CREATE TABLE app_config (key TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at INTEGER NOT NULL)`,
		`INSERT INTO app_config(key, value, updated_at) VALUES('serverID', 'survival-main', 100)`,
		`INSERT INTO app_config(key, value, updated_at) VALUES('minecraftItemsCatalog', '{"items":["minecraft:diamond","minecraft:emerald"],"source":"plugin","sourceDetail":"Paper 1.21.4","serverId":"survival-main","updatedAt":"2026-12-20T00:00:00Z"}', 100)`,
		`CREATE TABLE plugin_tokens (
			token_id TEXT PRIMARY KEY,
			server_id TEXT NOT NULL,
			scope TEXT NOT NULL,
			token_hash TEXT NOT NULL UNIQUE,
			created_at INTEGER NOT NULL,
			expires_at INTEGER,
			revoked_at INTEGER
		)`,
		`INSERT INTO plugin_tokens(token_id, server_id, scope, token_hash, created_at) VALUES('pt_1', 'survival-main', 'all', 'hash1', 100)`,
		`INSERT INTO plugin_tokens(token_id, server_id, scope, token_hash, created_at) VALUES('pt_2', 'mod-pack', 'all', 'hash2', 101)`,
		`CREATE TABLE shop_items (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			item_id TEXT NOT NULL,
			amount INTEGER NOT NULL,
			points INTEGER NOT NULL,
			stock INTEGER,
			image TEXT NOT NULL,
			description TEXT NOT NULL,
			created_at TEXT NOT NULL,
			updated_at TEXT
		)`,
		`INSERT INTO shop_items(id, name, item_id, amount, points, stock, image, description, created_at) VALUES('item-1', '钻石', 'minecraft:diamond', 1, 10, 5, '', '', '2026-12-20T00:00:00Z')`,
		`CREATE TABLE coupons (
			code TEXT PRIMARY KEY COLLATE NOCASE,
			type TEXT NOT NULL,
			designated_player TEXT,
			expires_at TEXT NOT NULL,
			one_time_use INTEGER NOT NULL,
			used INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL,
			updated_at INTEGER NOT NULL
		)`,
		`INSERT INTO coupons(code, type, expires_at, one_time_use, used, created_at, updated_at) VALUES('WELCOME', 'item', '2027-01-01T00:00:00Z', 1, 0, '2026-12-20T00:00:00Z', 100)`,
		`CREATE TABLE status_alert_state (
			id INTEGER PRIMARY KEY CHECK (id = 1),
			outage_started_at INTEGER,
			alert_sent_at INTEGER,
			updated_at INTEGER NOT NULL
		)`,
		`INSERT INTO status_alert_state(id, outage_started_at, alert_sent_at, updated_at) VALUES(1, 1111, 2222, 3333)`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("构造 v9 旧库失败 (%s): %v", stmt, err)
		}
	}

	res, err := BackupAndAutoMigrate(ctx, dbPath, db)
	if err != nil {
		t.Fatalf("自动迁移 0010 失败: %v", err)
	}
	if !res.Upgraded || res.CurrentVersion != SchemaVersion {
		t.Fatalf("迁移结果不符合预期: %+v", res)
	}

	servers := NewServerStore(db, db)
	list, err := servers.List(ctx, false)
	if err != nil {
		t.Fatalf("读取迁移后服务器列表失败: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("期望迁移出 2 个服务器节点，实际得到 %d: %+v", len(list), list)
	}
	if list[0].ServerID != "survival-main" || list[0].Name != DefaultServerName {
		t.Fatalf("默认节点不符合预期: %+v", list[0])
	}
	if list[1].ServerID != "mod-pack" {
		t.Fatalf("历史令牌中的第二节点未自动迁移: %+v", list[1])
	}

	cat, ok, err := servers.GetItemCatalog(ctx, "survival-main")
	if err != nil || !ok {
		t.Fatalf("历史物品目录未迁移到 server_item_catalogs: ok=%v err=%v", ok, err)
	}
	if len(cat.Items) != 2 || cat.SourceDetail != "Paper 1.21.4" {
		t.Fatalf("迁移后的物品目录内容不符: %+v", cat)
	}

	var shopServerID, couponServerID string
	if err := db.QueryRowContext(ctx, "SELECT server_id FROM shop_items WHERE id='item-1'").Scan(&shopServerID); err != nil || shopServerID != "" {
		t.Fatalf("shop_items.server_id 默认值不符: %q err=%v", shopServerID, err)
	}
	if err := db.QueryRowContext(ctx, "SELECT server_id FROM coupons WHERE code='WELCOME'").Scan(&couponServerID); err != nil || couponServerID != "" {
		t.Fatalf("coupons.server_id 默认值不符: %q err=%v", couponServerID, err)
	}

	var outageAt, alertAt, updatedAt int64
	if err := db.QueryRowContext(ctx, "SELECT outage_started_at, alert_sent_at, updated_at FROM status_alert_state WHERE target_key=?", GlobalAlertTargetKey).
		Scan(&outageAt, &alertAt, &updatedAt); err != nil {
		t.Fatalf("旧全局告警状态未迁移至 __global__: %v", err)
	}
	if outageAt != 1111 || alertAt != 2222 || updatedAt != 3333 {
		t.Fatalf("迁移后的告警时间戳不符: outage=%d alert=%d updated=%d", outageAt, alertAt, updatedAt)
	}
	if _, err := db.ExecContext(ctx, "INSERT INTO status_alert_state(target_key, outage_started_at, alert_sent_at, updated_at) VALUES('mod-pack', 4444, NULL, 5555)"); err != nil {
		t.Fatalf("重构后的 status_alert_state 应支持按子服独立插入: %v", err)
	}
}

func TestServerStoreCRUDAndItemCatalog(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "fresh.db")

	db, err := OpenSQLite(dbPath, OpenOptions{MaxOpenConns: 1, BusyTimeoutMS: 5000})
	if err != nil {
		t.Fatalf("打开 SQLite 失败: %v", err)
	}
	defer db.Close()

	if err := Migrate(ctx, db); err != nil {
		t.Fatalf("初始化 schema 失败: %v", err)
	}

	for _, invalid := range []string{"", " ", "-bad", "a/b", "has space", strings.Repeat("a", 65)} {
		if _, err := ValidateServerID(invalid); !errors.Is(err, ErrInvalidServerID) {
			t.Fatalf("ValidateServerID(%q) 应返回 ErrInvalidServerID，实际: %v", invalid, err)
		}
	}

	ss := NewServerStore(db, db)

	// 初始化新库应自动存在 default 节点
	def, ok, err := ss.Get(ctx, DefaultServerID)
	if err != nil || !ok || !def.Enabled {
		t.Fatalf("新库应包含启用的 default 节点: rec=%+v ok=%v err=%v", def, ok, err)
	}

	// 不能删除最后一个节点
	if err := ss.Delete(ctx, DefaultServerID); !errors.Is(err, ErrCannotDeleteLastServer) {
		t.Fatalf("删除最后一个节点应返回 ErrCannotDeleteLastServer，实际: %v", err)
	}

	// 新增第二个节点
	created, err := ss.Create(ctx, ServerRecord{
		ServerID:     "mod-1.20.1",
		Name:         "模组生存服",
		Description:  "科技魔法整合包",
		Enabled:      true,
		SortOrder:    10,
		AllowedCIDRs: "10.0.0.0/24",
	})
	if err != nil {
		t.Fatalf("Create 失败: %v", err)
	}
	if created.ServerID != "mod-1.20.1" || created.AllowedCIDRs != "10.0.0.0/24" {
		t.Fatalf("创建结果不符: %+v", created)
	}
	if _, err := ss.Create(ctx, ServerRecord{ServerID: "mod-1.20.1", Name: "重复"}); !errors.Is(err, ErrServerAlreadyExists) {
		t.Fatalf("重复创建应返回 ErrServerAlreadyExists，实际: %v", err)
	}

	// 物品目录写入与读取
	if err := ss.UpsertItemCatalog(ctx, ServerItemCatalog{
		ServerID:     "not-exists",
		Items:        []string{"minecraft:stone"},
		Source:       "plugin",
		SourceDetail: "Forge",
	}); !errors.Is(err, ErrServerNotFound) {
		t.Fatalf("为不存在节点写入物品目录应返回 ErrServerNotFound，实际: %v", err)
	}
	if err := ss.UpsertItemCatalog(ctx, ServerItemCatalog{
		ServerID:     "mod-1.20.1",
		Items:        []string{"create:brass_ingot", "minecraft:diamond"},
		Source:       "plugin",
		SourceDetail: "Forge 1.20.1",
	}); err != nil {
		t.Fatalf("UpsertItemCatalog 失败: %v", err)
	}
	cat, ok, err := ss.GetItemCatalog(ctx, "mod-1.20.1")
	if err != nil || !ok || len(cat.Items) != 2 {
		t.Fatalf("GetItemCatalog 失败: cat=%+v ok=%v err=%v", cat, ok, err)
	}

	// 禁用节点后 enabledOnly=true 不返回该节点，IsEnabled 返回 false
	updated, err := ss.Update(ctx, ServerRecord{
		ServerID:     "mod-1.20.1",
		Name:         "模组服（维护中）",
		Description:  "暂停接入",
		Enabled:      false,
		SortOrder:    20,
		AllowedCIDRs: "",
	})
	if err != nil || updated.Enabled || updated.Name != "模组服（维护中）" {
		t.Fatalf("Update 结果不符: rec=%+v err=%v", updated, err)
	}
	if enabled, err := ss.IsEnabled(ctx, "mod-1.20.1"); err != nil || enabled {
		t.Fatalf("禁用节点 IsEnabled 应为 false: enabled=%v err=%v", enabled, err)
	}
	enabledList, err := ss.List(ctx, true)
	if err != nil || len(enabledList) != 1 || enabledList[0].ServerID != DefaultServerID {
		t.Fatalf("List(enabledOnly=true) 结果不符: %+v err=%v", enabledList, err)
	}

	// 删除节点后应级联清理 server_item_catalogs
	if err := ss.Delete(ctx, "mod-1.20.1"); err != nil {
		t.Fatalf("Delete 失败: %v", err)
	}
	if _, ok, err := ss.GetItemCatalog(ctx, "mod-1.20.1"); err != nil || ok {
		t.Fatalf("删除服务器节点后应级联清理其物品目录: ok=%v err=%v", ok, err)
	}

	// DefaultServerID 优先级检查
	cfg := NewConfigStore(db, db)
	if err := cfg.Set(ctx, "serverID", "configured-primary"); err != nil {
		t.Fatal(err)
	}
	if got, err := ss.DefaultServerID(ctx, "fallback-id"); err != nil || got != "configured-primary" {
		t.Fatalf("DefaultServerID 应优先返回 app_config.serverID: got=%q err=%v", got, err)
	}
}
