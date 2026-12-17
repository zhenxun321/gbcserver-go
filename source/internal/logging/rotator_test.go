package logging

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRotatingFileWriterRotatesBySizeAndPrunesByCount(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "gbcserver.log")

	w, err := NewRotatingFileWriter(logPath, Config{
		MaxSizeMB:  1,
		MaxBackups: 2,
		MaxAgeDays: 14,
	})
	if err != nil {
		t.Fatalf("创建轮转写入器失败: %v", err)
	}
	defer w.Close()

	baseTime := time.Date(2026, 12, 17, 23, 0, 0, 0, time.UTC)
	step := 0
	w.mu.Lock()
	w.maxBytesOverride = 64
	w.now = func() time.Time {
		step++
		return baseTime.Add(time.Duration(step) * time.Second)
	}
	w.mu.Unlock()

	line := strings.Repeat("a", 40) + "\n"
	for i := 0; i < 6; i++ {
		if _, err := w.Write([]byte(line)); err != nil {
			t.Fatalf("第 %d 次写入失败: %v", i, err)
		}
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var backups []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "gbcserver-") && strings.HasSuffix(entry.Name(), ".log") {
			backups = append(backups, entry.Name())
		}
	}
	if len(backups) != 2 {
		t.Fatalf("期望保留 2 份历史日志，实际=%d (%v)", len(backups), backups)
	}
}

func TestRotatingFileWriterPrunesExpiredBackupsByAge(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "gbcserver.log")

	oldBackup := filepath.Join(dir, "gbcserver-20261101-000000.000.log")
	freshBackup := filepath.Join(dir, "gbcserver-20261216-000000.000.log")
	otherFile := filepath.Join(dir, "unrelated.log")
	for _, p := range []string{oldBackup, freshBackup, otherFile} {
		if err := os.WriteFile(p, []byte("sample\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	oldTime := time.Now().Add(-30 * 24 * time.Hour)
	freshTime := time.Now().Add(-2 * 24 * time.Hour)
	if err := os.Chtimes(oldBackup, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(freshBackup, freshTime, freshTime); err != nil {
		t.Fatal(err)
	}

	w, err := NewRotatingFileWriter(logPath, Config{
		MaxSizeMB:  10,
		MaxBackups: 10,
		MaxAgeDays: 7,
	})
	if err != nil {
		t.Fatalf("创建轮转写入器失败: %v", err)
	}
	defer w.Close()

	if _, err := os.Stat(oldBackup); !os.IsNotExist(err) {
		t.Fatal("超过保留天数的旧日志应被自动清理")
	}
	if _, err := os.Stat(freshBackup); err != nil {
		t.Fatalf("未过期的历史日志不应被删除: %v", err)
	}
	if _, err := os.Stat(otherFile); err != nil {
		t.Fatalf("非 gbcserver 日志文件不应被误删: %v", err)
	}

	// 动态调小保留份数为 0 并立即生效
	removed, err := w.UpdateConfig(Config{
		MaxSizeMB:  10,
		MaxBackups: 0,
		MaxAgeDays: 7,
	})
	if err != nil {
		t.Fatalf("UpdateConfig 失败: %v", err)
	}
	if removed != 1 {
		t.Fatalf("调小 MaxBackups=0 后期望清理 1 份，实际=%d", removed)
	}
	if _, err := os.Stat(freshBackup); !os.IsNotExist(err) {
		t.Fatal("MaxBackups=0 后所有历史日志均应清理")
	}
}

func TestParseConfigBoundsAndDefaults(t *testing.T) {
	cfg := ParseConfig("", "", "")
	if cfg != DefaultConfig() {
		t.Fatalf("空字符串应回退默认配置: got=%+v want=%+v", cfg, DefaultConfig())
	}
	cfg = ParseConfig("25", "0", "30")
	if cfg.MaxSizeMB != 25 || cfg.MaxBackups != 0 || cfg.MaxAgeDays != 30 {
		t.Fatalf("合法配置解析不符合预期: %+v", cfg)
	}
	cfg = ParseConfig("9999", "-3", "0")
	if cfg != DefaultConfig() {
		t.Fatalf("越界字符串应回退默认值: got=%+v", cfg)
	}
}
