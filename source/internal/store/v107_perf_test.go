package store

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestOpenReadWritePoolAndConcurrentReads(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "pool.db")

	writeDB, readDB, err := OpenReadWritePool(dbPath)
	if err != nil {
		t.Fatalf("OpenReadWritePool 失败: %v", err)
	}
	defer CloseReadWritePool(writeDB, readDB)

	if writeDB == readDB {
		t.Fatal("文件型数据库应分离 writeDB 与 readDB 句柄")
	}
	if err := Migrate(ctx, writeDB); err != nil {
		t.Fatalf("Migrate 失败: %v", err)
	}
	if err := (ConfigStore{DB: writeDB}).Set(ctx, "siteName", "GBC-107"); err != nil {
		t.Fatal(err)
	}

	// readDB 必须禁止写入（mode=ro + query_only=1）
	if _, err := readDB.ExecContext(ctx, "INSERT INTO app_config(key,value,updated_at) VALUES('ro_test','1',1)"); err == nil {
		t.Fatal("只读连接池不应允许写入")
	}

	// 并发读验证
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var val string
			if err := readDB.QueryRowContext(ctx, "SELECT value FROM app_config WHERE key='siteName'").Scan(&val); err != nil {
				errs <- err
				return
			}
			if val != "GBC-107" {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("并发只读查询失败: %v", err)
		}
	}

	// 非阻塞路径热备验证
	backupDir := filepath.Join(t.TempDir(), "backups")
	info, err := CreateHotBackupZipFromPath(ctx, dbPath, writeDB, backupDir, time.Now())
	if err != nil {
		t.Fatalf("CreateHotBackupZipFromPath 失败: %v", err)
	}
	if info.SizeBytes <= 0 {
		t.Fatalf("备份文件大小异常: %+v", info)
	}
}

func TestMigration0006CreatesPerfIndexes(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "idx.db")
	db, err := OpenReadWrite(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if err := Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}

	var userVersion int
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&userVersion); err != nil {
		t.Fatal(err)
	}
	if userVersion != SchemaUserVersion {
		t.Fatalf("user_version=%d, want %d", userVersion, SchemaUserVersion)
	}

	for _, idxName := range []string{
		"idx_users_status_online",
		"idx_sign_accounts_points",
		"idx_plugin_online_sessions_lease",
	} {
		var count int
		if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name=?", idxName).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 1 {
			t.Fatalf("缺少 v1.0.7 性能索引: %s", idxName)
		}
	}
}

func TestConfigStoreSnapshotCacheAndCrossInstanceInvalidation(t *testing.T) {
	ctx := context.Background()
	db, err := OpenReadWrite(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}

	cached := NewConfigStore(db, db)
	if err := cached.Set(ctx, "trustedProxies", "127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	v1 := cached.Version()
	val, ok, err := cached.Get(ctx, "trustedProxies")
	if err != nil || !ok || val != "127.0.0.1" {
		t.Fatalf("首次读取缓存失败: val=%q ok=%v err=%v", val, ok, err)
	}

	// 通过未显式持有 cache 的普通结构体实例写入，必须自动同步刷新缓存与版本号
	plain := ConfigStore{DB: db}
	if err := plain.Set(ctx, "trustedProxies", "10.0.0.0/8"); err != nil {
		t.Fatal(err)
	}
	if cached.Version() <= v1 {
		t.Fatalf("跨实例 Set 后版本号未递增: before=%d after=%d", v1, cached.Version())
	}
	val2, ok2, err := cached.Get(ctx, "trustedProxies")
	if err != nil || !ok2 || val2 != "10.0.0.0/8" {
		t.Fatalf("跨实例 Set 后缓存未更新: val=%q ok=%v err=%v", val2, ok2, err)
	}
}
