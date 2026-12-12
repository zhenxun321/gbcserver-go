//go:build linux

package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestLinuxInstanceLockExcludesAndReleases(t *testing.T) {
	path := filepath.Join(t.TempDir(), "instance.lock")
	first, err := acquireLinuxInstanceLockAt(path)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		first.Release()
		t.Fatalf("读取锁文件权限失败: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		first.Release()
		t.Fatalf("Linux 单实例锁文件权限应为 0600，实际为 %04o", perm)
	}
	if _, err := acquireLinuxInstanceLockAt(path); !errors.Is(err, errInstanceAlreadyRunning) {
		first.Release()
		t.Fatalf("同一锁文件应拒绝第二个实例: %v", err)
	}
	first.Release()
	third, err := acquireLinuxInstanceLockAt(path)
	if err != nil {
		t.Fatalf("释放锁后应允许重新启动: %v", err)
	}
	third.Release()
}
