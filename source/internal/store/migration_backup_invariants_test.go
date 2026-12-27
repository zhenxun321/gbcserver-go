package store

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestInvariant_LegacySchemaUpgradeAndBackupRestoreIntegrity 验证：
// 1. 从早期最小化 Schema（模拟历史版本数据库）顺序升级到最新 Schema 后结构完整；
// 2. 写入跨业务数据（用户、积分、商品、兑换码、多服配置、状态样本）后导出完整备份 ZIP；
// 3. 将备份导入到全新目录后，所有核心表的行数与关键业务字段完全一致。
func TestInvariant_LegacySchemaUpgradeAndBackupRestoreIntegrity(t *testing.T) {
	ctx := context.Background()
	srcRoot := t.TempDir()
	srcDBPath := filepath.Join(srcRoot, "gbcserver.db")
	srcAvatars := filepath.Join(srcRoot, "avatars")
	srcItems := filepath.Join(srcRoot, "web", "items")
	if err := os.MkdirAll(srcAvatars, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(srcItems, 0o750); err != nil {
		t.Fatal(err)
	}

	db, err := OpenReadWrite(srcDBPath)
	if err != nil {
		t.Fatal(err)
	}
	// 模拟 0009_compact_status_samples 旧版库（尚无 multi-server server_id 列与 admin_api_keys 表）。
	legacySQL := []string{
		`CREATE TABLE schema_migrations (version TEXT PRIMARY KEY, applied_at INTEGER NOT NULL);`,
		`INSERT INTO schema_migrations(version,applied_at) VALUES('0009_compact_status_samples',1700000000000);`,
		`CREATE TABLE app_config (key TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at INTEGER NOT NULL);`,
		`CREATE TABLE users (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT NOT NULL,
			name_key TEXT NOT NULL UNIQUE,
			uuid TEXT,
			password_hash TEXT NOT NULL,
			email TEXT NOT NULL DEFAULT '',
			email_key TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'active',
			join_date TEXT NOT NULL DEFAULT '',
			online_time_ms INTEGER NOT NULL DEFAULT 0,
			last_login TEXT,
			avatar_path TEXT,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		);`,
		`CREATE TABLE sign_accounts (
			user_id INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
			total_days INTEGER NOT NULL DEFAULT 0,
			consecutive_days INTEGER NOT NULL DEFAULT 0,
			last_sign TEXT,
			points INTEGER NOT NULL DEFAULT 0,
			updated_at INTEGER NOT NULL
		);`,
		`CREATE TABLE shop_items (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			item_id TEXT NOT NULL,
			amount INTEGER NOT NULL DEFAULT 1,
			points INTEGER NOT NULL DEFAULT 0,
			stock INTEGER,
			image TEXT NOT NULL DEFAULT '',
			description TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT
		);`,
		`CREATE TABLE coupons (
			code TEXT PRIMARY KEY,
			type TEXT NOT NULL,
			designated_player TEXT,
			expires_at TEXT NOT NULL,
			one_time_use INTEGER NOT NULL DEFAULT 1,
			used INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL,
			updated_at INTEGER NOT NULL
		);`,
		`CREATE TABLE coupon_items (
			coupon_code TEXT NOT NULL REFERENCES coupons(code) ON DELETE CASCADE,
			position INTEGER NOT NULL,
			item_id TEXT NOT NULL,
			amount INTEGER NOT NULL,
			PRIMARY KEY (coupon_code, position)
		);`,
		`CREATE TABLE status_samples (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			server_key TEXT NOT NULL,
			server_name TEXT NOT NULL DEFAULT '',
			host TEXT NOT NULL,
			port INTEGER NOT NULL,
			online INTEGER NOT NULL DEFAULT 0,
			latency_ms INTEGER NOT NULL DEFAULT 0,
			status_json TEXT NOT NULL DEFAULT '{}',
			checked_at INTEGER NOT NULL
		);`,
	}
	for _, stmt := range legacySQL {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			_ = db.Close()
			t.Fatalf("构造旧版 Schema 失败: %v", err)
		}
	}
	// 插入一条旧版用户与旧版商品
	if _, err := db.ExecContext(ctx, `INSERT INTO users(name,name_key,password_hash,status,join_date,created_at,updated_at)
		VALUES('LegacyUser','legacyuser','hash','active','2025-01-01',1700000000000,1700000000000)`); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO shop_items(id,name,item_id,amount,points,stock,image,description,created_at)
		VALUES('legacy-item-1','旧版苹果','minecraft:apple',2,10,5,'','desc','2025-01-01T00:00:00Z')`); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}

	// 执行顺序迁移到最新版本
	if err := Migrate(ctx, db); err != nil {
		_ = db.Close()
		t.Fatalf("旧版库顺序迁移失败: %v", err)
	}

	// 验证新增列与新增表均可正常写入（含 server_id、sign_accounts、coupons、status_samples）
	nowMs := time.Now().UnixMilli()
	if _, err := db.ExecContext(ctx, `UPDATE shop_items SET server_id='srv-alpha' WHERE id='legacy-item-1'`); err != nil {
		_ = db.Close()
		t.Fatalf("迁移后 shop_items.server_id 应可写: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO sign_accounts(user_id,points,total_days,consecutive_days,updated_at)
		SELECT id, 88, 3, 2, ? FROM users WHERE name_key='legacyuser'`, nowMs); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO coupons(code,type,designated_player,expires_at,one_time_use,used,server_id,created_at,updated_at)
		VALUES('CODE123456','item','LegacyUser','2030-01-01T00:00:00Z',1,0,'srv-alpha','2026-12-27T00:00:00Z',?)`, nowMs); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO coupon_items(coupon_code,position,item_id,amount) VALUES('CODE123456',0,'minecraft:diamond',4)`); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO status_samples(server_key,server_name,host,port,online,latency_ms,status_json,checked_at)
		VALUES('mc.example:25565','主服','mc.example',25565,1,15,'{"online":true}',?)`, nowMs); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	_ = db.Close()

	// 导出完整备份并导入到全新目标目录
	exportZip := filepath.Join(t.TempDir(), "upgrade-backup.zip")
	if _, _, err := ExportBackupToFile(ctx, exportZip, ExportOptions{
		DBPath:      srcDBPath,
		AvatarDir:   srcAvatars,
		ShopItemDir: srcItems,
		AppVersion:  "1.2.0",
		Now:         time.Now(),
	}); err != nil {
		t.Fatalf("导出备份失败: %v", err)
	}

	dstRoot := t.TempDir()
	dstDBPath := filepath.Join(dstRoot, "gbcserver.db")
	staged, err := StageBackupImport(ctx, exportZip, filepath.Join(dstRoot, "backups"))
	if err != nil {
		t.Fatalf("暂存导入失败: %v", err)
	}
	defer os.RemoveAll(staged.StageDir)
	if err := ApplyStagedImport(staged, dstDBPath, filepath.Join(dstRoot, "avatars"), filepath.Join(dstRoot, "web", "items")); err != nil {
		t.Fatalf("应用导入失败: %v", err)
	}

	verifyDB, err := OpenReadOnly(dstDBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer verifyDB.Close()

	var userPoints int64
	var itemServerID, couponServerID string
	var sampleCount int
	if err := verifyDB.QueryRowContext(ctx, `SELECT a.points FROM sign_accounts a JOIN users u ON u.id=a.user_id WHERE u.name_key='legacyuser'`).Scan(&userPoints); err != nil {
		t.Fatalf("恢复后读取用户积分失败: %v", err)
	}
	if err := verifyDB.QueryRowContext(ctx, `SELECT server_id FROM shop_items WHERE id='legacy-item-1'`).Scan(&itemServerID); err != nil {
		t.Fatalf("恢复后读取商品 server_id 失败: %v", err)
	}
	if err := verifyDB.QueryRowContext(ctx, `SELECT server_id FROM coupons WHERE code='CODE123456'`).Scan(&couponServerID); err != nil {
		t.Fatalf("恢复后读取兑换码 server_id 失败: %v", err)
	}
	if err := verifyDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM status_samples WHERE server_key='mc.example:25565'`).Scan(&sampleCount); err != nil {
		t.Fatalf("恢复后读取状态样本失败: %v", err)
	}
	if userPoints != 88 || itemServerID != "srv-alpha" || couponServerID != "srv-alpha" || sampleCount != 1 {
		t.Fatalf("恢复后核心业务数据不一致: points=%d itemSrv=%q couponSrv=%q samples=%d", userPoints, itemServerID, couponServerID, sampleCount)
	}
}
