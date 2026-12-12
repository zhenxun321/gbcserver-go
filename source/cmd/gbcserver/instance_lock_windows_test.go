//go:build windows

package main

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestWindowsInstanceLockExcludesAndReleases(t *testing.T) {
	name := fmt.Sprintf(`Global\GBCServer.Test.%d.%d`, os.Getpid(), time.Now().UnixNano())
	first, err := acquireWindowsInstanceLock(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := acquireWindowsInstanceLock(name); !errors.Is(err, errInstanceAlreadyRunning) {
		first.Release()
		t.Fatalf("同一命名事件应拒绝第二个实例: %v", err)
	}
	first.Release()
	third, err := acquireWindowsInstanceLock(name)
	if err != nil {
		t.Fatalf("关闭事件后应允许重新启动: %v", err)
	}
	third.Release()
}

func TestWindowsInstanceLockSDDLExcludesEveryone(t *testing.T) {
	sddl := windowsInstanceLockSDDL()
	if strings.Contains(sddl, ";;;WD") {
		t.Fatalf("Windows 单实例锁 SDDL 不得授予 Everyone(WD) 权限: %s", sddl)
	}
	if !strings.Contains(sddl, ";;;SY") || !strings.Contains(sddl, ";;;BA") {
		t.Fatalf("Windows 单实例锁 SDDL 应包含 SYSTEM(SY) 与 Administrators(BA): %s", sddl)
	}
	if _, err := windows.SecurityDescriptorFromString(sddl); err != nil {
		t.Fatalf("Windows 单实例锁 SDDL 解析失败: %v (%s)", err, sddl)
	}
}
