package admin_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"gbcserver/source/internal/modules/account"
	"gbcserver/source/internal/modules/admin"
	"gbcserver/source/internal/store"
)

func openTestAdminDB(t *testing.T) (*sql.DB, *sql.DB) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "admin.db")
	db, err := store.OpenReadWrite(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := store.Migrate(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	readDB, err := store.OpenReadOnly(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = readDB.Close() })
	return db, readDB
}

func TestAdminSessionIsolationAndTOTPEnrollmentPrune(t *testing.T) {
	db, readDB := openTestAdminDB(t)
	playerSessions := account.NewSessionStore()
	adminSvc := admin.NewService(db, readDB, nil)

	now := time.Now()
	playerSessions.Put("player-tok", "Steve", now.Add(time.Hour))
	adminSvc.Sessions().Put("admin-tok", "admin", now.Add(time.Hour))

	if _, ok := adminSvc.Sessions().Get("player-tok"); ok {
		t.Fatal("玩家会话不应出现在管理员会话存储中")
	}
	if _, ok := playerSessions.Get("admin-tok"); ok {
		t.Fatal("管理员会话不应出现在玩家会话存储中")
	}

	adminSvc.PutTOTPEnrollment("sess-active", admin.TOTPEnrollment{
		Secret:    "JBSWY3DPEHPK3PXP",
		ExpiresAt: now.Add(5 * time.Minute),
	})
	adminSvc.PutTOTPEnrollment("sess-expired", admin.TOTPEnrollment{
		Secret:    "OLDSECRET",
		ExpiresAt: now.Add(-time.Second),
	})
	if _, ok := adminSvc.GetTOTPEnrollment("sess-expired", now); ok {
		t.Fatal("过期的 TOTP 绑定草稿不应被读取")
	}
	adminSvc.PutTOTPEnrollment("sess-expired-2", admin.TOTPEnrollment{
		Secret:    "OLDSECRET2",
		ExpiresAt: now.Add(-time.Second),
	})
	if removed := adminSvc.PruneExpiredEnrollments(now); removed != 1 {
		t.Fatalf("PruneExpiredEnrollments 应清理 1 条过期记录，实际=%d", removed)
	}
	if got, ok := adminSvc.GetTOTPEnrollment("sess-active", now); !ok || got.Secret != "JBSWY3DPEHPK3PXP" {
		t.Fatalf("有效 TOTP 绑定草稿读取异常: got=%+v ok=%v", got, ok)
	}
}

func TestAdminTypedConfigSnapshotUpdatesWithConfigVersion(t *testing.T) {
	db, readDB := openTestAdminDB(t)
	adminSvc := admin.NewService(db, readDB, nil)
	ctx := context.Background()
	cfgStore := store.NewConfigStore(db, readDB)

	snap1, err := adminSvc.LoadConfigSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !snap1.Shop.Enabled || !snap1.Status.MonitorEnabled || !snap1.Backup.Enabled {
		t.Fatalf("默认快照开关应与运行时默认一致（true）: %+v", snap1)
	}
	if snap1.Security.AllowLegacyGetAPI {
		t.Fatalf("默认 allowLegacyGetApi 应为 false: %+v", snap1)
	}
	if snap1.Shop.EnabledConfigured || snap1.Status.MonitorEnabledConfigured || snap1.Backup.EnabledConfigured || snap1.Update.EnabledConfigured {
		t.Fatalf("未写入数据库的默认值不应标记为已配置: %+v", snap1)
	}

	if err := cfgStore.Set(ctx, "shopEnabled", "false"); err != nil {
		t.Fatal(err)
	}
	if err := cfgStore.Set(ctx, "statusMonitorEnabled", "false"); err != nil {
		t.Fatal(err)
	}
	if err := cfgStore.Set(ctx, "allowLegacyGetApi", "true"); err != nil {
		t.Fatal(err)
	}
	if err := cfgStore.Set(ctx, "dbBackupKeepCount", "14"); err != nil {
		t.Fatal(err)
	}
	if err := cfgStore.Set(ctx, "dbBackupIntervalHours", "48"); err != nil {
		t.Fatal(err)
	}
	if err := cfgStore.Set(ctx, "dbBackupEnabled", "false"); err != nil {
		t.Fatal(err)
	}
	if err := cfgStore.Set(ctx, "updateCheckEnabled", "false"); err != nil {
		t.Fatal(err)
	}
	if err := cfgStore.Set(ctx, "updateCheckIntervalHours", "36"); err != nil {
		t.Fatal(err)
	}

	snap2, err := adminSvc.LoadConfigSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if snap2.Shop.Enabled || snap2.Status.MonitorEnabled || !snap2.Security.AllowLegacyGetAPI || snap2.Backup.Enabled || snap2.Backup.KeepCount != 14 || snap2.Backup.IntervalHours != 48 || snap2.Update.Enabled || snap2.Update.IntervalHours != 36 {
		t.Fatalf("配置更新后快照未刷新: %+v", snap2)
	}
	if !snap2.Shop.EnabledConfigured || !snap2.Status.MonitorEnabledConfigured || !snap2.Backup.EnabledConfigured || !snap2.Update.EnabledConfigured {
		t.Fatalf("配置写入后应标记快照字段已配置: %+v", snap2)
	}
}
