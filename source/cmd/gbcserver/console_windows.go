//go:build windows

package main

import "golang.org/x/sys/windows"

const windowsCodePageUTF8 = 65001

var (
	consoleKernel32        = windows.NewLazySystemDLL("kernel32.dll")
	procSetConsoleOutputCP = consoleKernel32.NewProc("SetConsoleOutputCP")
	procSetConsoleCP       = consoleKernel32.NewProc("SetConsoleCP")
)

// configurePlatformConsole 将 Windows 控制台输入输出代码页切换为 UTF-8，
// 避免在传统 cmd.exe / PowerShell 5.1 默认 GBK 代码页下中文日志乱码。
// 无控制台会话（如服务或重定向输出）下忽略返回错误。
func configurePlatformConsole() {
	if procSetConsoleOutputCP.Find() == nil {
		_, _, _ = procSetConsoleOutputCP.Call(uintptr(windowsCodePageUTF8))
	}
	if procSetConsoleCP.Find() == nil {
		_, _, _ = procSetConsoleCP.Call(uintptr(windowsCodePageUTF8))
	}
}
