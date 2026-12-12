//go:build windows

package main

import (
	"fmt"
	"os"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

type windowsInstanceLock struct {
	handle windows.Handle
}

func acquireInstanceLock(_ string) (instanceLock, error) {
	return acquireWindowsInstanceLock(`Global\GBCServer.Instance`)
}

func windowsInstanceLockSDDL() string {
	tokenUser, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err == nil && tokenUser != nil && tokenUser.User.Sid != nil {
		sid := strings.TrimSpace(tokenUser.User.Sid.String())
		if sid != "" {
			return fmt.Sprintf("D:P(A;;GA;;;SY)(A;;GA;;;BA)(A;;GA;;;%s)", sid)
		}
	}
	return "D:P(A;;GA;;;SY)(A;;GA;;;BA)(A;;GA;;;OW)"
}

func acquireWindowsInstanceLock(instanceName string) (instanceLock, error) {
	name, err := windows.UTF16PtrFromString(instanceName)
	if err != nil {
		return nil, fmt.Errorf("构造系统单实例锁名称失败: %w", err)
	}
	descriptor, err := windows.SecurityDescriptorFromString(windowsInstanceLockSDDL())
	if err != nil {
		return nil, fmt.Errorf("设置系统单实例锁权限失败: %w", err)
	}
	attributes := &windows.SecurityAttributes{
		Length:             uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
		SecurityDescriptor: descriptor,
	}
	handle, err := windows.CreateEvent(attributes, 1, 0, name)
	if err != nil {
		if err == windows.ERROR_ALREADY_EXISTS {
			_ = windows.CloseHandle(handle)
			return nil, errInstanceAlreadyRunning
		}
		return nil, fmt.Errorf("创建系统单实例事件失败: %w", err)
	}
	return &windowsInstanceLock{handle: handle}, nil
}

func (lock *windowsInstanceLock) Release() {
	if lock != nil && lock.handle != 0 {
		_ = windows.CloseHandle(lock.handle)
		lock.handle = 0
	}
}

func (lock *windowsInstanceLock) BackgroundFile() *os.File { return nil }
