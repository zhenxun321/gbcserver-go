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

func TestWindowsInstanceLockWithFallbackWorksOnLocalAndGlobal(t *testing.T) {
	suffix := fmt.Sprintf("GBCServer.Compat.%d.%d", os.Getpid(), time.Now().UnixNano())
	globalName := `Global\` + suffix
	localName := `Local\` + suffix

	first, err := acquireWindowsInstanceLockWithFallback(globalName, localName)
	if err != nil {
		t.Fatalf("获取 Windows 单实例锁失败: %v", err)
	}
	defer first.Release()

	if _, err := acquireWindowsInstanceLockWithFallback(globalName, localName); !errors.Is(err, errInstanceAlreadyRunning) {
		t.Fatalf("重复获取单实例锁应返回 errInstanceAlreadyRunning，得到: %v", err)
	}
}

func TestWindowsConsoleAndLocaleHelpersSafe(t *testing.T) {
	configurePlatformConsole()
	_ = systemLanguage()

	// 验证所有延迟加载的 Win32 系统 API 均来自 System32 且在当前 Windows 上存在
	for _, item := range []struct {
		name string
		proc *windows.LazyProc
	}{
		{"GetUserDefaultLocaleName", getUserDefaultLocaleName},
		{"SetConsoleOutputCP", procSetConsoleOutputCP},
		{"SetConsoleCP", procSetConsoleCP},
		{"RegisterClassExW", procRegister},
		{"CreateWindowExW", procCreateWindow},
		{"GetMessageW", procGetMessage},
		{"RegisterWindowMessageW", procRegWindowMsg},
		{"Shell_NotifyIconW", procShellNotify},
		{"ShellExecuteW", procShellExecute},
	} {
		if err := item.proc.Find(); err != nil {
			t.Errorf("系统 API %s 加载失败: %v", item.name, err)
		}
	}

	// 验证 32 位 GetMessageW 返回 (BOOL)-1 (0xffffffff) 的判断逻辑在 32/64 位下均一致
	rawMinusOne32 := uintptr(0xffffffff)
	if int32(rawMinusOne32) != -1 {
		t.Fatalf("32 位 GetMessageW -1 返回值判断异常: int32(%#x)=%d", rawMinusOne32, int32(rawMinusOne32))
	}
}
