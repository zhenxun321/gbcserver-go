package store

import (
	"archive/zip"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestFullBackupExportAndImportRoundTrip(t *testing.T) {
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
	if err := os.WriteFile(filepath.Join(srcAvatars, "steve.png"), []byte("avatar-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcItems, "diamond.webp"), []byte("item-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}

	db, err := OpenReadWrite(srcDBPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO app_config(key,value,updated_at) VALUES('testKey','exportedVal',123)`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	exportZip := filepath.Join(t.TempDir(), "full-export.zip")
	info, manifest, err := ExportBackupToFile(ctx, exportZip, ExportOptions{
		DBPath:      srcDBPath,
		AvatarDir:   srcAvatars,
		ShopItemDir: srcItems,
		AppVersion:  "1.1.5",
		Now:         time.Now(),
	})
	if err != nil {
		t.Fatalf("ExportBackupToFile failed: %v", err)
	}
	if info.SizeBytes == 0 || !manifest.IncludesMedia || manifest.AvatarCount != 1 || manifest.ShopItemCount != 1 {
		t.Fatalf("unexpected export manifest: %+v", manifest)
	}

	// 导入到全新目标目录
	dstRoot := t.TempDir()
	dstDBPath := filepath.Join(dstRoot, "gbcserver.db")
	dstAvatars := filepath.Join(dstRoot, "avatars")
	dstItems := filepath.Join(dstRoot, "web", "items")

	staged, err := StageBackupImport(ctx, exportZip, filepath.Join(dstRoot, "backups"))
	if err != nil {
		t.Fatalf("StageBackupImport failed: %v", err)
	}
	defer os.RemoveAll(staged.StageDir)

	if !staged.HasAvatars || staged.AvatarCount != 1 || !staged.HasShopItems || staged.ShopItemCount != 1 {
		t.Fatalf("unexpected staged import metadata: %+v", staged)
	}
	if err := ApplyStagedImport(staged, dstDBPath, dstAvatars, dstItems); err != nil {
		t.Fatalf("ApplyStagedImport failed: %v", err)
	}

	// 验证数据库内容与媒体文件均已恢复
	verifyDB, err := OpenReadOnly(dstDBPath)
	if err != nil {
		t.Fatal(err)
	}
	defer verifyDB.Close()
	var val string
	if err := verifyDB.QueryRowContext(ctx, "SELECT value FROM app_config WHERE key='testKey'").Scan(&val); err != nil || val != "exportedVal" {
		t.Fatalf("expected exportedVal, got %q (err=%v)", val, err)
	}
	avatarData, err := os.ReadFile(filepath.Join(dstAvatars, "steve.png"))
	if err != nil || string(avatarData) != "avatar-bytes" {
		t.Fatalf("avatar not restored: %q err=%v", string(avatarData), err)
	}
	itemData, err := os.ReadFile(filepath.Join(dstItems, "diamond.webp"))
	if err != nil || string(itemData) != "item-bytes" {
		t.Fatalf("shop item image not restored: %q err=%v", string(itemData), err)
	}
}

func TestStageBackupImportRejectsInvalidAndZipSlip(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	// 1. 非法文本文件
	badText := filepath.Join(tmp, "bad.db")
	_ = os.WriteFile(badText, []byte("not a sqlite or zip"), 0o600)
	if _, err := StageBackupImport(ctx, badText, tmp); err == nil {
		t.Fatalf("expected invalid file to fail")
	}

	// 2. Zip Slip 路径穿越
	slipZip := filepath.Join(tmp, "slip.zip")
	f, err := os.Create(slipZip)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, _ := zw.Create("../evil.txt")
	_, _ = w.Write([]byte("evil"))
	_ = zw.Close()
	_ = f.Close()

	if _, err := StageBackupImport(ctx, slipZip, tmp); err == nil {
		t.Fatalf("expected zip-slip archive to be rejected")
	}
}

func TestPendingImportWriteAndConsume(t *testing.T) {
	dir := t.TempDir()
	if pending, err := ConsumePendingImport(dir); err != nil || pending != nil {
		t.Fatalf("expected nil pending import, got %+v err=%v", pending, err)
	}
	want := StagedImport{
		StageDir:         filepath.Join(dir, "stage"),
		DBFile:           filepath.Join(dir, "stage", "gbcserver.db"),
		MigratedToSchema: SchemaVersion,
	}
	if err := WritePendingImport(dir, want); err != nil {
		t.Fatalf("WritePendingImport failed: %v", err)
	}
	got, err := ConsumePendingImport(dir)
	if err != nil || got == nil || got.DBFile != want.DBFile {
		t.Fatalf("ConsumePendingImport mismatch: got=%+v err=%v", got, err)
	}
	if again, err := ConsumePendingImport(dir); err != nil || again != nil {
		t.Fatalf("expected consumed pending import to be removed, got=%+v err=%v", again, err)
	}
}
