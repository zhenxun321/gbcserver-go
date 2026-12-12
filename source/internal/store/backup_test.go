package store

import (
	"archive/zip"
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCreateHotBackupZipListPruneAndRestoreReadable(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "gbcserver.db")
	db, err := OpenReadWrite(dbPath)
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	defer db.Close()

	ctx := context.Background()
	if err := Migrate(ctx, db); err != nil {
		t.Fatalf("初始化数据库失败: %v", err)
	}
	if err := (ConfigStore{DB: db}).Set(ctx, "serverID", "backup-test-server"); err != nil {
		t.Fatalf("写入测试配置失败: %v", err)
	}

	backupDir := filepath.Join(dir, "backups")
	base := time.Date(2026, 12, 12, 10, 0, 0, 0, time.Local)
	info1, err := CreateHotBackupZip(ctx, db, backupDir, base)
	if err != nil {
		t.Fatalf("创建第 1 份热备失败: %v", err)
	}
	info2, err := CreateHotBackupZip(ctx, db, backupDir, base.Add(2*time.Second))
	if err != nil {
		t.Fatalf("创建第 2 份热备失败: %v", err)
	}
	info3, err := CreateHotBackupZip(ctx, db, backupDir, base.Add(4*time.Second))
	if err != nil {
		t.Fatalf("创建第 3 份热备失败: %v", err)
	}

	// 验证 ZIP 内容解压后可作为完整 SQLite 数据库读取。
	zipPath, err := ResolveBackupFilePath(backupDir, info3.Filename)
	if err != nil {
		t.Fatalf("解析备份路径失败: %v", err)
	}
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		t.Fatalf("打开备份 ZIP 失败: %v", err)
	}
	if len(zr.File) != 1 || zr.File[0].Name != BackupEntryName {
		t.Fatalf("期望 ZIP 内仅包含 %s，实际 %d 个文件", BackupEntryName, len(zr.File))
	}
	rc, err := zr.File[0].Open()
	if err != nil {
		t.Fatalf("读取 ZIP 内数据库条目失败: %v", err)
	}
	extractedPath := filepath.Join(dir, "restored.db")
	out, err := os.Create(extractedPath)
	if err != nil {
		t.Fatalf("创建解压目标失败: %v", err)
	}
	if _, err := io.Copy(out, rc); err != nil {
		t.Fatalf("解压数据库失败: %v", err)
	}
	_ = out.Close()
	_ = rc.Close()
	_ = zr.Close()

	restoredDB, err := OpenReadOnly(extractedPath)
	if err != nil {
		t.Fatalf("打开解压后的备份数据库失败: %v", err)
	}
	defer restoredDB.Close()
	val, ok, err := (ConfigStore{DB: restoredDB}).Get(ctx, "serverID")
	if err != nil || !ok || val != "backup-test-server" {
		t.Fatalf("备份数据库数据不一致: val=%q ok=%v err=%v", val, ok, err)
	}

	// 验证列出顺序（最新在前）与保留份数清理。
	items, err := ListBackups(backupDir)
	if err != nil || len(items) != 3 {
		t.Fatalf("期望列出 3 份备份，实际 %d (err=%v)", len(items), err)
	}
	if items[0].Filename != info3.Filename || items[2].Filename != info1.Filename {
		t.Fatalf("备份排序不符合最新在前: %+v", items)
	}

	deleted, err := PruneBackups(backupDir, 2)
	if err != nil || deleted != 1 {
		t.Fatalf("期望清理 1 份旧备份，实际 deleted=%d err=%v", deleted, err)
	}
	remaining, err := ListBackups(backupDir)
	if err != nil || len(remaining) != 2 {
		t.Fatalf("期望保留 2 份备份，实际 %d (err=%v)", len(remaining), err)
	}
	if remaining[0].Filename != info3.Filename || remaining[1].Filename != info2.Filename {
		t.Fatalf("保留的备份不符合预期: %+v", remaining)
	}

	if err := DeleteBackup(backupDir, info2.Filename); err != nil {
		t.Fatalf("删除指定备份失败: %v", err)
	}
	if _, err := ResolveBackupFilePath(backupDir, "../evil.zip"); err == nil {
		t.Fatalf("路径穿越文件名应被拒绝")
	}
}
