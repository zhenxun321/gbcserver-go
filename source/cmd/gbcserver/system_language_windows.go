//go:build windows

package main

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	langKernel32             = windows.NewLazySystemDLL("kernel32.dll")
	getUserDefaultLocaleName = langKernel32.NewProc("GetUserDefaultLocaleName")
)

func systemLanguage() string {
	if err := getUserDefaultLocaleName.Find(); err != nil {
		return ""
	}
	buffer := make([]uint16, 85)
	result, _, _ := getUserDefaultLocaleName.Call(uintptr(unsafe.Pointer(&buffer[0])), uintptr(len(buffer)))
	if result == 0 {
		return ""
	}
	return windows.UTF16ToString(buffer)
}
