package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenReadWriteAppliesConnectionPragmas(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "test.db")
	db, err := OpenReadWrite(dbPath)
	if err != nil {
		t.Fatalf("OpenReadWrite failed: %v", err)
	}
	defer db.Close()

	var foreignKeys int
	if err := db.QueryRow("PRAGMA foreign_keys").Scan(&foreignKeys); err != nil {
		t.Fatalf("query foreign_keys failed: %v", err)
	}
	if foreignKeys != 1 {
		t.Fatalf("expected foreign_keys=1, got %d", foreignKeys)
	}

	var busyTimeout int
	if err := db.QueryRow("PRAGMA busy_timeout").Scan(&busyTimeout); err != nil {
		t.Fatalf("query busy_timeout failed: %v", err)
	}
	if busyTimeout != DefaultBusyTimeoutMS {
		t.Fatalf("expected busy_timeout=%d, got %d", DefaultBusyTimeoutMS, busyTimeout)
	}

	var journalMode string
	if err := db.QueryRow("PRAGMA journal_mode").Scan(&journalMode); err != nil {
		t.Fatalf("query journal_mode failed: %v", err)
	}
	if !strings.EqualFold(journalMode, "wal") {
		t.Fatalf("expected journal_mode=wal, got %q", journalMode)
	}

	var synchronous int
	if err := db.QueryRow("PRAGMA synchronous").Scan(&synchronous); err != nil {
		t.Fatalf("query synchronous failed: %v", err)
	}
	if synchronous != 1 {
		t.Fatalf("expected synchronous=1 (NORMAL), got %d", synchronous)
	}

	// 验证池中旧连接回收后新建连接仍保持 PRAGMA。
	db.SetMaxIdleConns(0)
	if err := db.QueryRow("PRAGMA foreign_keys").Scan(&foreignKeys); err != nil {
		t.Fatalf("query foreign_keys on fresh conn failed: %v", err)
	}
	if foreignKeys != 1 {
		t.Fatalf("expected foreign_keys=1 after reconnect, got %d", foreignKeys)
	}

	if err := Migrate(context.Background(), db); err != nil {
		t.Fatalf("Migrate failed: %v", err)
	}
	if err := CheckpointWAL(context.Background(), db, "PASSIVE"); err != nil {
		t.Fatalf("CheckpointWAL PASSIVE failed: %v", err)
	}
	if err := CheckpointWAL(context.Background(), db, "TRUNCATE"); err != nil {
		t.Fatalf("CheckpointWAL TRUNCATE failed: %v", err)
	}
}

func TestOpenReadOnlyRejectsWrites(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "ro.db")
	rw, err := OpenReadWrite(dbPath)
	if err != nil {
		t.Fatalf("OpenReadWrite failed: %v", err)
	}
	if err := Migrate(context.Background(), rw); err != nil {
		rw.Close()
		t.Fatalf("Migrate failed: %v", err)
	}
	if err := rw.Close(); err != nil {
		t.Fatalf("close rw failed: %v", err)
	}

	ro, err := OpenReadOnly(dbPath)
	if err != nil {
		t.Fatalf("OpenReadOnly failed: %v", err)
	}
	defer ro.Close()

	var foreignKeys int
	if err := ro.QueryRow("PRAGMA foreign_keys").Scan(&foreignKeys); err != nil {
		t.Fatalf("query foreign_keys failed: %v", err)
	}
	if foreignKeys != 1 {
		t.Fatalf("expected foreign_keys=1 in readonly mode, got %d", foreignKeys)
	}

	if _, err := ro.Exec("INSERT INTO app_config(key,value,updated_at) VALUES('k','v',1)"); err == nil {
		t.Fatal("expected write on read-only connection to fail")
	}
}

func TestCheckpointWALRejectsInvalidMode(t *testing.T) {
	db, err := OpenSQLite(":memory:", OpenOptions{})
	if err != nil {
		t.Fatalf("OpenSQLite(:memory:) failed: %v", err)
	}
	defer db.Close()

	if err := CheckpointWAL(context.Background(), db, "PASSIVE"); err != nil {
		t.Fatalf("CheckpointWAL on :memory: failed: %v", err)
	}
	if err := CheckpointWAL(context.Background(), db, "DROP TABLE users"); err == nil {
		t.Fatal("expected invalid checkpoint mode to fail")
	}
}
