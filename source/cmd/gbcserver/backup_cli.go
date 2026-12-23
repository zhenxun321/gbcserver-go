package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gbcserver/source/internal/store"
	"gbcserver/source/internal/version"
)

func runBackupCommand(args []string) int {
	if len(args) == 0 || args[0] == "--help" || args[0] == "-h" || args[0] == "-help" {
		printBackupUsage(os.Stdout)
		return 0
	}
	sub := strings.ToLower(strings.TrimSpace(args[0]))
	switch sub {
	case "export":
		return runBackupExport(args[1:])
	case "import":
		return runBackupImport(args[1:])
	default:
		cliFprintln(os.Stderr, "未知 backup 子命令；请使用 gbcserver backup export 或 gbcserver backup import")
		return 2
	}
}

func printBackupUsage(out *os.File) {
	if activeCLILanguage == cliLanguageEnglish {
		cliFprintln(out, `Usage: gbcserver backup <export|import> [options]
  export   Export database (and avatars/shop images by default) into a .zip archive
  import   Validate and restore a .zip or .db backup (auto-backs up current data first)

See subcommand options with:
  gbcserver backup export --help
  gbcserver backup import --help`)
		return
	}
	cliFprintln(out, `用法：gbcserver backup <export|import> [选项]
  export   导出完整数据备份压缩包（默认包含数据库、头像与商城图片）
  import   校验并导入恢复 .zip 或 .db 备份（导入前自动备份当前数据）

查看子命令选项：
  gbcserver backup export --help
  gbcserver backup import --help`)
}

func runBackupExport(args []string) int {
	flags := newCommandFlags("backup export", "[--data-dir <data目录>] [--output <输出.zip>] [--db-only]")
	dataDir := flags.String("data-dir", defaultDataDir(), "运行数据文件夹本身")
	output := flags.String("output", "", "导出 ZIP 输出路径；留空时默认写入 <data目录>/backups/")
	dbOnly := flags.Bool("db-only", false, "仅导出数据库，不打包头像与商城图片")
	if code, stop := parseCommandFlags(flags, args); stop {
		return code
	}
	if strings.TrimSpace(*dataDir) == "" {
		cliFprintln(os.Stderr, "--data-dir 不能为空")
		return 2
	}
	absDataDir, err := filepath.Abs(strings.TrimSpace(*dataDir))
	if err != nil {
		cliFprintln(os.Stderr, "解析 --data-dir 失败:", err)
		return 2
	}
	dbPath := filepath.Join(absDataDir, "gbcserver.db")
	if info, statErr := os.Stat(dbPath); statErr != nil || info.IsDir() {
		cliFprintln(os.Stderr, "数据库文件不存在:", dbPath)
		return 1
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	opts := store.ExportOptions{
		DBPath:      dbPath,
		AvatarDir:   filepath.Join(absDataDir, "avatars"),
		ShopItemDir: filepath.Join(absDataDir, "web", "items"),
		AppVersion:  version.Current,
		DBOnly:      *dbOnly,
		Now:         time.Now(),
	}

	var outPath string
	var info store.BackupInfo
	var manifest store.BackupManifest
	if strings.TrimSpace(*output) != "" {
		outPath, err = filepath.Abs(strings.TrimSpace(*output))
		if err != nil {
			cliFprintln(os.Stderr, "解析 --output 失败:", err)
			return 2
		}
		info, manifest, err = store.ExportBackupToFile(ctx, outPath, opts)
	} else {
		backupDir := filepath.Join(absDataDir, "backups")
		info, manifest, err = store.CreateFullBackupZip(ctx, backupDir, opts)
		outPath = filepath.Join(backupDir, info.Filename)
	}
	if err != nil {
		cliFprintln(os.Stderr, "导出备份失败:", err)
		return 1
	}
	cliFprintf(os.Stdout, "备份导出完成：%s（%d bytes, schema=%s, avatars=%d, shopItems=%d）\n",
		outPath, info.SizeBytes, manifest.SchemaVersion, manifest.AvatarCount, manifest.ShopItemCount)
	return 0
}

func runBackupImport(args []string) int {
	flags := newCommandFlags("backup import", "--file <备份.zip或.db> [--data-dir <data目录>] [--no-reload]")
	filePath := flags.String("file", "", "待导入的备份 .zip 或 .db 文件路径")
	dataDir := flags.String("data-dir", defaultDataDir(), "运行数据文件夹本身")
	noReload := flags.Bool("no-reload", false, "跳过在线重载通知，仅在离线模式下直接替换文件")
	if code, stop := parseCommandFlags(flags, args); stop {
		return code
	}
	if strings.TrimSpace(*filePath) == "" {
		cliFprintln(os.Stderr, "必须提供 --file")
		return 2
	}
	if strings.TrimSpace(*dataDir) == "" {
		cliFprintln(os.Stderr, "--data-dir 不能为空")
		return 2
	}
	absDataDir, err := filepath.Abs(strings.TrimSpace(*dataDir))
	if err != nil {
		cliFprintln(os.Stderr, "解析 --data-dir 失败:", err)
		return 2
	}
	absFile, err := filepath.Abs(strings.TrimSpace(*filePath))
	if err != nil {
		cliFprintln(os.Stderr, "解析 --file 失败:", err)
		return 2
	}
	if err := os.MkdirAll(absDataDir, 0o750); err != nil {
		cliFprintln(os.Stderr, "创建数据目录失败:", err)
		return 1
	}

	backupDir := filepath.Join(absDataDir, "backups")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	staged, err := store.StageBackupImport(ctx, absFile, backupDir)
	if err != nil {
		cliFprintln(os.Stderr, "备份校验失败:", err)
		return 1
	}

	dbPath := filepath.Join(absDataDir, "gbcserver.db")
	avatarDir := filepath.Join(absDataDir, "avatars")
	shopItemDir := filepath.Join(absDataDir, "web", "items")

	// 导入前若已有数据库，自动生成一份完整备份快照。
	if stat, statErr := os.Stat(dbPath); statErr == nil && !stat.IsDir() {
		preInfo, _, preErr := store.CreateFullBackupZip(ctx, backupDir, store.ExportOptions{
			DBPath:      dbPath,
			AvatarDir:   avatarDir,
			ShopItemDir: shopItemDir,
			AppVersion:  version.Current,
			Now:         time.Now(),
		})
		if preErr != nil {
			_ = os.RemoveAll(staged.StageDir)
			cliFprintln(os.Stderr, "导入前自动备份当前数据失败，已中止导入:", preErr)
			return 1
		}
		staged.PreImportBackupZip = preInfo.Filename
		cliFprintln(os.Stdout, "已自动备份当前数据至:", filepath.Join(backupDir, preInfo.Filename))
	}

	// 检查是否有运行中的实例：若存在管理通道且未指定 --no-reload，通过 reload 在关闭连接池后原子落盘。
	controlFile := filepath.Join(absDataDir, controlFileName)
	if !*noReload {
		if _, statErr := os.Stat(controlFile); statErr == nil {
			if err := store.WritePendingImport(absDataDir, staged); err != nil {
				_ = os.RemoveAll(staged.StageDir)
				cliFprintln(os.Stderr, "写入待应用导入任务失败:", err)
				return 1
			}
			if err := sendControlCommand(absDataDir, "reload"); err == nil {
				cliFprintf(os.Stdout, "已向运行中实例发送导入恢复与重载请求（schema=%s, avatars=%d, shopItems=%d）。\n",
					staged.MigratedToSchema, staged.AvatarCount, staged.ShopItemCount)
				return 0
			}
			// 控制通道不可达（例如残留状态文件），移除 pending 记录并转为离线替换。
			_, _ = store.ConsumePendingImport(absDataDir)
		}
	}

	if err := store.ApplyStagedImport(staged, dbPath, avatarDir, shopItemDir); err != nil {
		_ = os.RemoveAll(staged.StageDir)
		cliFprintln(os.Stderr, "应用备份导入失败:", err)
		return 1
	}
	_ = os.RemoveAll(staged.StageDir)
	fmt.Fprintf(os.Stdout, "备份导入完成（schema=%s, avatars=%d, shopItems=%d）。\n",
		staged.MigratedToSchema, staged.AvatarCount, staged.ShopItemCount)
	return 0
}
