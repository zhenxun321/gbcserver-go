package main

import (
	"errors"
	"os"
	"strings"
)

var errInstanceAlreadyRunning = errors.New("GBC Server 已有实例运行")

type instanceLock interface {
	Release()
	BackgroundFile() *os.File
}

func extractDataDirFlag(args []string) string {
	for i := 0; i < len(args); i++ {
		arg := strings.TrimSpace(args[i])
		if arg == "--data-dir" && i+1 < len(args) {
			if value := strings.TrimSpace(args[i+1]); value != "" {
				return value
			}
		}
		if strings.HasPrefix(arg, "--data-dir=") {
			if value := strings.TrimSpace(strings.TrimPrefix(arg, "--data-dir=")); value != "" {
				return value
			}
		}
	}
	return defaultDataDir()
}
