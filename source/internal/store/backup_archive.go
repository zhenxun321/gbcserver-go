package store

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

const (
	BackupManifestEntryName = "manifest.json"
	BackupDataEntryName     = "data.json"
	BackupAvatarsPrefix     = "avatars/"
	BackupShopItemsPrefix   = "shop_images/"

	PendingImportFileName = ".pending-import.json"

	maxImportArchiveBytes      = 512 * 1024 * 1024 // 512 MiB
	maxImportSingleFileBytes   = 256 * 1024 * 1024 // 256 MiB
	maxImportEntryCount        = 50000
	sqliteHeaderMagic          = "SQLite format 3\x00"
	backupArchiveFormatVersion = 1
)

// portableBackupTables 按外键依赖顺序排列的可跨端迁移业务表（兼容 Go SQLite 与 Cloudflare Workers DO SQLite）。
var portableBackupTables = []string{
	"schema_migrations",
	"servers",
	"server_item_catalogs",
	"users",
	"sign_accounts",
	"sign_history",
	"user_server_stats",
	"shop_items",
	"coupons",
	"coupon_items",
	"coupon_usages",
	"plugin_tokens",
	"admin_api_keys",
	"ports",
	"app_config",
	"status_samples",
	"status_alert_state",
}

// PortableBackupData 描述跨端通用的 JSON 数据快照（供 Go 版与 Cloudflare Workers 版互通导入导出）。
type PortableBackupData struct {
	FormatVersion int                         `json:"formatVersion"`
	SchemaVersion string                      `json:"schemaVersion"`
	AppVersion    string                      `json:"appVersion,omitempty"`
	ExportedAt    int64                       `json:"exportedAt"`
	Tables        map[string][]map[string]any `json:"tables"`
}

// BackupManifest 描述完整数据备份包的元数据。
type BackupManifest struct {
	FormatVersion        int    `json:"formatVersion"`
	AppVersion           string `json:"appVersion"`
	SchemaVersion        string `json:"schemaVersion"`
	CreatedAt            int64  `json:"createdAt"`
	IncludesMedia        bool   `json:"includesMedia"`
	IncludesPortableData bool   `json:"includesPortableData,omitempty"`
	AvatarCount          int    `json:"avatarCount"`
	ShopItemCount        int    `json:"shopItemCount"`
}

// ExportOptions 控制备份导出的内容与输出位置。
type ExportOptions struct {
	DBPath      string
	FallbackDB  *sql.DB
	AvatarDir   string
	ShopItemDir string
	AppVersion  string
	DBOnly      bool
	Now         time.Time
}

// StagedImport 描述已经过完整性校验、等待原子落盘的导入暂存包。
type StagedImport struct {
	StageDir           string `json:"stageDir"`
	DBFile             string `json:"dbFile"`
	AvatarsDir         string `json:"avatarsDir,omitempty"`
	ShopItemsDir       string `json:"shopItemsDir,omitempty"`
	HasAvatars         bool   `json:"hasAvatars"`
	HasShopItems       bool   `json:"hasShopItems"`
	AvatarCount        int    `json:"avatarCount"`
	ShopItemCount      int    `json:"shopItemCount"`
	SourceSchema       string `json:"sourceSchema"`
	MigratedToSchema   string `json:"migratedToSchema"`
	PreImportBackupZip string `json:"preImportBackupZip,omitempty"`
	CreatedAt          int64  `json:"createdAt"`
}

// ExportBackupToFile 导出数据库（及可选的头像与商城图片）到指定 .zip 文件。
func ExportBackupToFile(ctx context.Context, outputPath string, opts ExportOptions) (BackupInfo, BackupManifest, error) {
	trimmedOut := strings.TrimSpace(outputPath)
	if trimmedOut == "" {
		return BackupInfo{}, BackupManifest{}, fmt.Errorf("导出路径不能为空")
	}
	absOut, err := filepath.Abs(trimmedOut)
	if err != nil {
		return BackupInfo{}, BackupManifest{}, fmt.Errorf("解析导出路径失败: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(absOut), 0o750); err != nil {
		return BackupInfo{}, BackupManifest{}, fmt.Errorf("创建导出目录失败: %w", err)
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}

	tmpDBFile, err := os.CreateTemp(filepath.Dir(absOut), ".gbcserver-export-*.db")
	if err != nil {
		return BackupInfo{}, BackupManifest{}, fmt.Errorf("创建临时数据库快照失败: %w", err)
	}
	tmpDBPath := tmpDBFile.Name()
	_ = tmpDBFile.Close()
	_ = os.Remove(tmpDBPath)
	defer func() { _ = os.Remove(tmpDBPath) }()

	if err := vacuumDatabaseSnapshot(ctx, opts.DBPath, opts.FallbackDB, tmpDBPath); err != nil {
		return BackupInfo{}, BackupManifest{}, err
	}

	tmpZipPath := absOut + ".tmp"
	_ = os.Remove(tmpZipPath)
	manifest, err := writeBackupArchive(tmpZipPath, tmpDBPath, opts, now)
	if err != nil {
		_ = os.Remove(tmpZipPath)
		return BackupInfo{}, BackupManifest{}, err
	}
	_ = os.Chmod(tmpZipPath, 0o600)
	if err := os.Rename(tmpZipPath, absOut); err != nil {
		_ = os.Remove(tmpZipPath)
		return BackupInfo{}, BackupManifest{}, fmt.Errorf("保存导出压缩包失败: %w", err)
	}
	_ = os.Chtimes(absOut, now, now)

	stat, err := os.Stat(absOut)
	if err != nil {
		return BackupInfo{}, BackupManifest{}, fmt.Errorf("读取导出文件信息失败: %w", err)
	}
	return BackupInfo{
		Filename:  filepath.Base(absOut),
		SizeBytes: stat.Size(),
		CreatedAt: stat.ModTime().UnixMilli(),
	}, manifest, nil
}

// CreateFullBackupZip 在 backupDir 内生成一份包含数据库与媒体文件的完整备份 ZIP。
func CreateFullBackupZip(ctx context.Context, backupDir string, opts ExportOptions) (BackupInfo, BackupManifest, error) {
	trimmedDir := strings.TrimSpace(backupDir)
	if trimmedDir == "" {
		return BackupInfo{}, BackupManifest{}, fmt.Errorf("备份目录不能为空")
	}
	absDir, err := filepath.Abs(trimmedDir)
	if err != nil {
		return BackupInfo{}, BackupManifest{}, fmt.Errorf("解析备份目录失败: %w", err)
	}
	if err := os.MkdirAll(absDir, 0o750); err != nil {
		return BackupInfo{}, BackupManifest{}, fmt.Errorf("创建备份目录失败: %w", err)
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	stamp := now.Format("20060102-150405")
	filename := BackupFilePrefix + stamp + BackupFileSuffix
	finalPath := filepath.Join(absDir, filename)
	for suffix := 1; suffix < 1000; suffix++ {
		if _, statErr := os.Stat(finalPath); errors.Is(statErr, os.ErrNotExist) {
			break
		}
		filename = fmt.Sprintf("%s%s-%d%s", BackupFilePrefix, stamp, suffix, BackupFileSuffix)
		finalPath = filepath.Join(absDir, filename)
	}
	opts.Now = now
	return ExportBackupToFile(ctx, finalPath, opts)
}

func vacuumDatabaseSnapshot(ctx context.Context, dbPath string, fallbackDB *sql.DB, dstDBPath string) error {
	runVacuum := func(db *sql.DB) error {
		if db == nil {
			return fmt.Errorf("数据库未初始化")
		}
		escaped := strings.ReplaceAll(dstDBPath, "'", "''")
		if _, err := db.ExecContext(ctx, "VACUUM INTO '"+escaped+"'"); err != nil {
			return fmt.Errorf("执行 SQLite 在线热备失败: %w", err)
		}
		return nil
	}
	trimmedPath := strings.TrimSpace(dbPath)
	if trimmedPath != "" && trimmedPath != ":memory:" {
		if tempDB, err := OpenSQLite(trimmedPath, OpenOptions{MaxOpenConns: 1}); err == nil {
			defer tempDB.Close()
			return runVacuum(tempDB)
		}
	}
	return runVacuum(fallbackDB)
}

func writeBackupArchive(dstZipPath, srcDBPath string, opts ExportOptions, modTime time.Time) (BackupManifest, error) {
	dst, err := os.OpenFile(dstZipPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return BackupManifest{}, fmt.Errorf("创建临时导出压缩包失败: %w", err)
	}
	zw := zip.NewWriter(dst)
	cleanup := func(cause error) (BackupManifest, error) {
		_ = zw.Close()
		_ = dst.Close()
		return BackupManifest{}, cause
	}

	if err := addFileToZip(zw, srcDBPath, BackupEntryName, modTime); err != nil {
		return cleanup(fmt.Errorf("写入数据库快照到压缩包失败: %w", err))
	}

	includesPortableData := false
	if portableBytes, err := exportPortableJSONFromSQLite(context.Background(), srcDBPath, opts.AppVersion, modTime); err == nil {
		dh := &zip.FileHeader{
			Name:     BackupDataEntryName,
			Method:   zip.Deflate,
			Modified: modTime,
		}
		dh.SetMode(0o600)
		dw, err := zw.CreateHeader(dh)
		if err != nil {
			return cleanup(fmt.Errorf("写入跨端数据快照头失败: %w", err))
		}
		if _, err := dw.Write(append(portableBytes, '\n')); err != nil {
			return cleanup(fmt.Errorf("写入跨端数据快照失败: %w", err))
		}
		includesPortableData = true
	}

	avatarCount := 0
	shopItemCount := 0
	if !opts.DBOnly {
		if strings.TrimSpace(opts.AvatarDir) != "" {
			n, err := addDirFilesToZip(zw, opts.AvatarDir, BackupAvatarsPrefix)
			if err != nil {
				return cleanup(fmt.Errorf("打包头像目录失败: %w", err))
			}
			avatarCount = n
		}
		if strings.TrimSpace(opts.ShopItemDir) != "" {
			n, err := addDirFilesToZip(zw, opts.ShopItemDir, BackupShopItemsPrefix)
			if err != nil {
				return cleanup(fmt.Errorf("打包商城图片目录失败: %w", err))
			}
			shopItemCount = n
		}
	}

	manifest := BackupManifest{
		FormatVersion:        backupArchiveFormatVersion,
		AppVersion:           strings.TrimSpace(opts.AppVersion),
		SchemaVersion:        SchemaVersion,
		CreatedAt:            modTime.UnixMilli(),
		IncludesMedia:        !opts.DBOnly,
		IncludesPortableData: includesPortableData,
		AvatarCount:          avatarCount,
		ShopItemCount:        shopItemCount,
	}
	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return cleanup(fmt.Errorf("编码备份清单失败: %w", err))
	}
	mh := &zip.FileHeader{
		Name:     BackupManifestEntryName,
		Method:   zip.Deflate,
		Modified: modTime,
	}
	mh.SetMode(0o600)
	mw, err := zw.CreateHeader(mh)
	if err != nil {
		return cleanup(fmt.Errorf("写入备份清单失败: %w", err))
	}
	if _, err := mw.Write(append(manifestBytes, '\n')); err != nil {
		return cleanup(fmt.Errorf("写入备份清单内容失败: %w", err))
	}

	if err := zw.Close(); err != nil {
		_ = dst.Close()
		return BackupManifest{}, fmt.Errorf("封装导出压缩包失败: %w", err)
	}
	if err := dst.Sync(); err != nil {
		_ = dst.Close()
		return BackupManifest{}, fmt.Errorf("刷新导出压缩包到磁盘失败: %w", err)
	}
	if err := dst.Close(); err != nil {
		return BackupManifest{}, fmt.Errorf("关闭导出压缩包失败: %w", err)
	}
	return manifest, nil
}

func addFileToZip(zw *zip.Writer, srcPath, entryName string, modTime time.Time) error {
	src, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer src.Close()
	if modTime.IsZero() {
		if info, statErr := src.Stat(); statErr == nil {
			modTime = info.ModTime()
		}
	}
	header := &zip.FileHeader{
		Name:     entryName,
		Method:   zip.Deflate,
		Modified: modTime,
	}
	header.SetMode(0o600)
	w, err := zw.CreateHeader(header)
	if err != nil {
		return err
	}
	_, err = io.Copy(w, src)
	return err
}

func addDirFilesToZip(zw *zip.Writer, dirPath, zipPrefix string) (int, error) {
	entries, err := os.ReadDir(dirPath)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	count := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".tmp") {
			continue
		}
		fullPath := filepath.Join(dirPath, name)
		info, lstatErr := os.Lstat(fullPath)
		if lstatErr != nil || !info.Mode().IsRegular() {
			continue
		}
		if err := addFileToZip(zw, fullPath, zipPrefix+name, info.ModTime()); err != nil {
			return count, err
		}
		count++
	}
	return count, nil
}

// StageBackupImport 校验并解压待导入的备份文件（兼容完整 ZIP、旧版纯库 ZIP 或裸 .db），
// 并在临时目录中将其 schema 升级至当前最新版本。调用方可在关闭数据库句柄后调用 ApplyStagedImport 落盘。
func StageBackupImport(ctx context.Context, archivePath, stagingRoot string) (StagedImport, error) {
	trimmedArchive := strings.TrimSpace(archivePath)
	if trimmedArchive == "" {
		return StagedImport{}, fmt.Errorf("导入文件路径不能为空")
	}
	stat, err := os.Stat(trimmedArchive)
	if err != nil || !stat.Mode().IsRegular() {
		return StagedImport{}, fmt.Errorf("导入文件不存在或不是常规文件")
	}
	if stat.Size() <= 0 || stat.Size() > maxImportArchiveBytes {
		return StagedImport{}, fmt.Errorf("导入文件大小无效或超过上限（最大 %d MB）", maxImportArchiveBytes/(1024*1024))
	}

	absRoot, err := filepath.Abs(strings.TrimSpace(stagingRoot))
	if err != nil {
		return StagedImport{}, fmt.Errorf("解析暂存目录失败: %w", err)
	}
	if err := os.MkdirAll(absRoot, 0o750); err != nil {
		return StagedImport{}, fmt.Errorf("创建暂存目录失败: %w", err)
	}
	stageDir, err := os.MkdirTemp(absRoot, ".import-stage-*")
	if err != nil {
		return StagedImport{}, fmt.Errorf("创建导入暂存工作目录失败: %w", err)
	}
	cleanupOnErr := func(cause error) (StagedImport, error) {
		_ = os.RemoveAll(stageDir)
		return StagedImport{}, cause
	}

	format, err := detectBackupFormat(trimmedArchive)
	if err != nil {
		return cleanupOnErr(err)
	}

	staged := StagedImport{
		StageDir:  stageDir,
		DBFile:    filepath.Join(stageDir, BackupEntryName),
		CreatedAt: time.Now().UnixMilli(),
	}

	switch format {
	case "zip":
		if err := extractBackupZipToStage(ctx, trimmedArchive, &staged); err != nil {
			return cleanupOnErr(err)
		}
	case "sqlite":
		if err := copyFileAtomic(trimmedArchive, staged.DBFile, 0o600); err != nil {
			return cleanupOnErr(fmt.Errorf("复制 SQLite 文件到暂存目录失败: %w", err))
		}
	case "json":
		raw, err := os.ReadFile(trimmedArchive)
		if err != nil {
			return cleanupOnErr(fmt.Errorf("读取 JSON 备份文件失败: %w", err))
		}
		if err := buildSQLiteFromPortableJSON(ctx, raw, staged.DBFile); err != nil {
			return cleanupOnErr(err)
		}
	default:
		return cleanupOnErr(fmt.Errorf("不支持的备份文件格式"))
	}

	if err := validateAndMigrateStagedDB(ctx, &staged); err != nil {
		return cleanupOnErr(err)
	}
	return staged, nil
}

func detectBackupFormat(filePath string) (string, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return "", fmt.Errorf("打开导入文件失败: %w", err)
	}
	defer f.Close()
	header := make([]byte, 64)
	n, err := io.ReadFull(f, header)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		return "", fmt.Errorf("读取导入文件头失败: %w", err)
	}
	if n >= 4 && header[0] == 'P' && header[1] == 'K' && (header[2] == 3 || header[2] == 5 || header[2] == 7) {
		return "zip", nil
	}
	if n >= len(sqliteHeaderMagic) && bytes.Equal(header[:len(sqliteHeaderMagic)], []byte(sqliteHeaderMagic)) {
		return "sqlite", nil
	}
	trimmed := bytes.TrimSpace(header[:n])
	if len(trimmed) > 0 && trimmed[0] == '{' {
		return "json", nil
	}
	return "", fmt.Errorf("不支持的备份文件格式；仅支持备份 .zip 压缩包、跨端 .json 快照或 SQLite .db 文件")
}

func extractBackupZipToStage(ctx context.Context, zipPath string, staged *StagedImport) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return fmt.Errorf("无法打开 ZIP 备份文件: %w", err)
	}
	defer zr.Close()

	if len(zr.File) == 0 || len(zr.File) > maxImportEntryCount {
		return fmt.Errorf("备份压缩包条目数量异常")
	}

	var totalExtracted int64
	var foundDB bool
	var portableJSON []byte
	var manifest BackupManifest
	hasManifest := false

	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		if f.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("备份压缩包包含不允许的符号链接: %s", f.Name)
		}
		normalized := path.Clean(strings.ReplaceAll(f.Name, "\\", "/"))
		normalized = strings.TrimPrefix(normalized, "./")
		if normalized == "" || normalized == "." || strings.HasPrefix(normalized, "/") || strings.HasPrefix(normalized, "../") || strings.Contains(normalized, "/../") {
			return fmt.Errorf("备份压缩包包含非法路径: %s", f.Name)
		}

		switch {
		case normalized == BackupEntryName:
			if foundDB {
				return fmt.Errorf("备份压缩包包含重复的数据库条目")
			}
			n, err := extractZipEntryBounded(f, staged.DBFile, maxImportSingleFileBytes, &totalExtracted)
			if err != nil {
				return fmt.Errorf("解压数据库文件失败: %w", err)
			}
			if n < int64(len(sqliteHeaderMagic)) {
				return fmt.Errorf("备份压缩包内的数据库文件无效")
			}
			foundDB = true

		case normalized == BackupDataEntryName:
			rc, err := f.Open()
			if err != nil {
				return fmt.Errorf("读取跨端数据快照失败: %w", err)
			}
			raw, readErr := io.ReadAll(io.LimitReader(rc, maxImportSingleFileBytes+1))
			_ = rc.Close()
			if readErr != nil {
				return fmt.Errorf("读取跨端数据快照内容失败: %w", readErr)
			}
			if int64(len(raw)) > maxImportSingleFileBytes {
				return fmt.Errorf("跨端数据快照超过大小上限")
			}
			portableJSON = raw

		case normalized == BackupManifestEntryName:
			rc, err := f.Open()
			if err != nil {
				return fmt.Errorf("读取备份清单失败: %w", err)
			}
			raw, readErr := io.ReadAll(io.LimitReader(rc, 64*1024))
			_ = rc.Close()
			if readErr == nil && json.Unmarshal(raw, &manifest) == nil {
				hasManifest = true
			}

		case strings.HasPrefix(normalized, BackupAvatarsPrefix):
			base := strings.TrimPrefix(normalized, BackupAvatarsPrefix)
			if !isSafeFlatMediaName(base) {
				continue
			}
			if staged.AvatarsDir == "" {
				staged.AvatarsDir = filepath.Join(staged.StageDir, "avatars")
				if err := os.MkdirAll(staged.AvatarsDir, 0o750); err != nil {
					return err
				}
			}
			if _, err := extractZipEntryBounded(f, filepath.Join(staged.AvatarsDir, base), 32*1024*1024, &totalExtracted); err != nil {
				return fmt.Errorf("解压头像文件 %s 失败: %w", base, err)
			}
			staged.HasAvatars = true
			staged.AvatarCount++

		case strings.HasPrefix(normalized, BackupShopItemsPrefix):
			base := strings.TrimPrefix(normalized, BackupShopItemsPrefix)
			if !isSafeFlatMediaName(base) {
				continue
			}
			if staged.ShopItemsDir == "" {
				staged.ShopItemsDir = filepath.Join(staged.StageDir, "shop_images")
				if err := os.MkdirAll(staged.ShopItemsDir, 0o750); err != nil {
					return err
				}
			}
			if _, err := extractZipEntryBounded(f, filepath.Join(staged.ShopItemsDir, base), 32*1024*1024, &totalExtracted); err != nil {
				return fmt.Errorf("解压商城图片 %s 失败: %w", base, err)
			}
			staged.HasShopItems = true
			staged.ShopItemCount++
		}
	}

	if !foundDB {
		if len(portableJSON) > 0 {
			if err := buildSQLiteFromPortableJSON(ctx, portableJSON, staged.DBFile); err != nil {
				return err
			}
			foundDB = true
		} else {
			return fmt.Errorf("备份压缩包中缺少 %s 或 %s", BackupEntryName, BackupDataEntryName)
		}
	}
	if hasManifest && manifest.IncludesMedia {
		// 即使媒体目录原本为空，只要 manifest 标明这是完整包，也保留 HasAvatars/HasShopItems 标记语义：
		// 仅当包内确实包含对应文件时替换对应目录，避免空目录意外清空现有媒体。
		_ = manifest
	}
	return nil
}

func isSafeFlatMediaName(name string) bool {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) || strings.Contains(name, "..") || strings.HasPrefix(name, ".") {
		return false
	}
	if len(name) > 180 {
		return false
	}
	for _, r := range name {
		if r < 32 || r == 127 {
			return false
		}
	}
	return true
}

func extractZipEntryBounded(f *zip.File, dstPath string, singleLimit int64, total *int64) (int64, error) {
	rc, err := f.Open()
	if err != nil {
		return 0, err
	}
	defer rc.Close()

	dst, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return 0, err
	}
	limited := io.LimitReader(rc, singleLimit+1)
	n, err := io.Copy(dst, limited)
	if err != nil {
		_ = dst.Close()
		_ = os.Remove(dstPath)
		return 0, err
	}
	if n > singleLimit {
		_ = dst.Close()
		_ = os.Remove(dstPath)
		return 0, fmt.Errorf("单个文件超过解压大小上限")
	}
	*total += n
	if *total > maxImportArchiveBytes {
		_ = dst.Close()
		_ = os.Remove(dstPath)
		return 0, fmt.Errorf("备份解压总大小超过上限")
	}
	if err := dst.Sync(); err != nil {
		_ = dst.Close()
		_ = os.Remove(dstPath)
		return 0, err
	}
	if err := dst.Close(); err != nil {
		_ = os.Remove(dstPath)
		return 0, err
	}
	return n, nil
}

func validateAndMigrateStagedDB(ctx context.Context, staged *StagedImport) error {
	f, err := os.Open(staged.DBFile)
	if err != nil {
		return fmt.Errorf("打开暂存数据库失败: %w", err)
	}
	magic := make([]byte, len(sqliteHeaderMagic))
	n, _ := io.ReadFull(f, magic)
	_ = f.Close()
	if n != len(sqliteHeaderMagic) || !bytes.Equal(magic, []byte(sqliteHeaderMagic)) {
		return fmt.Errorf("备份中的 gbcserver.db 不是有效的 SQLite 数据库文件")
	}

	db, err := OpenSQLite(staged.DBFile, OpenOptions{MaxOpenConns: 1, DisableWAL: true})
	if err != nil {
		return fmt.Errorf("打开待导入 SQLite 数据库失败: %w", err)
	}
	defer db.Close()

	var integrity string
	if err := db.QueryRowContext(ctx, "PRAGMA quick_check").Scan(&integrity); err != nil {
		return fmt.Errorf("校验待导入数据库完整性失败: %w", err)
	}
	if !strings.EqualFold(strings.TrimSpace(integrity), "ok") {
		return fmt.Errorf("待导入数据库完整性检查未通过: %s", integrity)
	}

	ver, hasTable, err := CurrentSchemaVersion(ctx, db)
	if err != nil {
		return fmt.Errorf("读取待导入数据库 schema 版本失败: %w", err)
	}
	if !hasTable {
		return fmt.Errorf("待导入数据库缺少 schema_migrations 表，不是规范化 GBC Server 数据库")
	}
	if !IsKnownSchemaVersion(ver) {
		return fmt.Errorf("待导入数据库 schema 版本不受支持（可能来自更高版本）: %s", ver)
	}
	staged.SourceSchema = ver
	if ver != SchemaVersion {
		if err := Migrate(ctx, db); err != nil {
			return fmt.Errorf("自动升级待导入数据库至 %s 失败: %w", SchemaVersion, err)
		}
	}
	staged.MigratedToSchema = SchemaVersion

	var usersTable int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='users'").Scan(&usersTable); err != nil || usersTable != 1 {
		return fmt.Errorf("待导入数据库缺少核心业务表 users")
	}
	return nil
}

// ApplyStagedImport 将已校验的暂存导入包原子应用到目标数据库与媒体目录。
// 调用前必须确保目标 SQLite 的所有连接均已关闭（尤其在 Windows 上）。
func ApplyStagedImport(staged StagedImport, targetDBPath, targetAvatarDir, targetShopItemDir string) error {
	if strings.TrimSpace(staged.DBFile) == "" || strings.TrimSpace(targetDBPath) == "" {
		return fmt.Errorf("无效的导入参数")
	}
	absDB, err := filepath.Abs(targetDBPath)
	if err != nil {
		return fmt.Errorf("解析目标数据库路径失败: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(absDB), 0o750); err != nil {
		return fmt.Errorf("创建目标数据库目录失败: %w", err)
	}

	// 清理可能残留的 WAL/SHM，避免旧 WAL 污染新导入数据库。
	_ = os.Remove(absDB + "-wal")
	_ = os.Remove(absDB + "-shm")

	if err := replaceFileAtomic(staged.DBFile, absDB, 0o600); err != nil {
		return fmt.Errorf("替换数据库文件失败: %w", err)
	}

	if staged.HasAvatars && strings.TrimSpace(targetAvatarDir) != "" && strings.TrimSpace(staged.AvatarsDir) != "" {
		if err := replaceFlatMediaDir(staged.AvatarsDir, targetAvatarDir); err != nil {
			return fmt.Errorf("恢复头像目录失败: %w", err)
		}
	}
	if staged.HasShopItems && strings.TrimSpace(targetShopItemDir) != "" && strings.TrimSpace(staged.ShopItemsDir) != "" {
		if err := replaceFlatMediaDir(staged.ShopItemsDir, targetShopItemDir); err != nil {
			return fmt.Errorf("恢复商城图片目录失败: %w", err)
		}
	}
	return nil
}

// WritePendingImport 将已暂存的导入记录持久化到 dataDir，供重载关闭数据库连接后立即应用。
func WritePendingImport(dataDir string, staged StagedImport) error {
	path := filepath.Join(dataDir, PendingImportFileName)
	data, err := json.Marshal(staged)
	if err != nil {
		return err
	}
	tmpPath := path + ".tmp"
	if err := os.WriteFile(tmpPath, append(data, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}

// ConsumePendingImport 检查并读取待应用的导入任务；若不存在返回 nil。
func ConsumePendingImport(dataDir string) (*StagedImport, error) {
	path := filepath.Join(dataDir, PendingImportFileName)
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var staged StagedImport
	if err := json.Unmarshal(raw, &staged); err != nil {
		_ = os.Remove(path)
		return nil, fmt.Errorf("解析待应用导入状态失败: %w", err)
	}
	_ = os.Remove(path)
	return &staged, nil
}

func replaceFlatMediaDir(srcDir, dstDir string) error {
	if err := os.MkdirAll(dstDir, 0o750); err != nil {
		return err
	}
	// 移除目标目录下原有常规文件，再写入备份中的文件。
	existing, err := os.ReadDir(dstDir)
	if err == nil {
		for _, entry := range existing {
			if entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
				continue
			}
			_ = os.Remove(filepath.Join(dstDir, entry.Name()))
		}
	}
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() || !isSafeFlatMediaName(entry.Name()) {
			continue
		}
		src := filepath.Join(srcDir, entry.Name())
		dst := filepath.Join(dstDir, entry.Name())
		if err := copyFileAtomic(src, dst, 0o600); err != nil {
			return err
		}
	}
	return nil
}

func copyFileAtomic(srcPath, dstPath string, perm os.FileMode) error {
	src, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer src.Close()
	tmpPath := dstPath + ".tmp"
	dst, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	if _, err := io.Copy(dst, src); err != nil {
		_ = dst.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := dst.Sync(); err != nil {
		_ = dst.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := dst.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

func replaceFileAtomic(srcPath, dstPath string, perm os.FileMode) error {
	if err := os.Rename(srcPath, dstPath); err == nil {
		_ = os.Chmod(dstPath, perm)
		return nil
	}
	return copyFileAtomic(srcPath, dstPath, perm)
}

func exportPortableJSONFromSQLite(ctx context.Context, dbPath, appVersion string, now time.Time) ([]byte, error) {
	db, err := OpenSQLite(dbPath, OpenOptions{MaxOpenConns: 1, DisableWAL: true})
	if err != nil {
		return nil, err
	}
	defer db.Close()

	ver, _, _ := CurrentSchemaVersion(ctx, db)
	if ver == "" {
		ver = SchemaVersion
	}
	snapshot := PortableBackupData{
		FormatVersion: backupArchiveFormatVersion,
		SchemaVersion: ver,
		AppVersion:    strings.TrimSpace(appVersion),
		ExportedAt:    now.UnixMilli(),
		Tables:        make(map[string][]map[string]any, len(portableBackupTables)),
	}

	for _, table := range portableBackupTables {
		var exists int
		if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?", table).Scan(&exists); err != nil || exists == 0 {
			continue
		}
		rows, err := db.QueryContext(ctx, "SELECT * FROM "+table)
		if err != nil {
			continue
		}
		cols, err := rows.Columns()
		if err != nil {
			_ = rows.Close()
			continue
		}
		list := make([]map[string]any, 0)
		for rows.Next() {
			rawVals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range rawVals {
				ptrs[i] = &rawVals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				_ = rows.Close()
				return nil, fmt.Errorf("导出表 %s 失败: %w", table, err)
			}
			rowMap := make(map[string]any, len(cols))
			for i, col := range cols {
				if b, ok := rawVals[i].([]byte); ok {
					rowMap[col] = string(b)
				} else {
					rowMap[col] = rawVals[i]
				}
			}
			list = append(list, rowMap)
		}
		_ = rows.Close()
		snapshot.Tables[table] = list
	}
	return json.Marshal(snapshot)
}

func buildSQLiteFromPortableJSON(ctx context.Context, rawJSON []byte, dstDBPath string) error {
	var snapshot PortableBackupData
	if err := json.Unmarshal(rawJSON, &snapshot); err != nil {
		return fmt.Errorf("解析跨端 data.json 快照失败: %w", err)
	}
	if len(snapshot.Tables) == 0 {
		return fmt.Errorf("跨端 data.json 快照不包含任何数据表")
	}
	// 创建全新的规范化 SQLite 数据库并执行最新迁移。
	db, err := OpenSQLite(dstDBPath, OpenOptions{MaxOpenConns: 1, DisableWAL: true})
	if err != nil {
		return fmt.Errorf("创建临时 SQLite 数据库失败: %w", err)
	}
	defer db.Close()

	if err := Migrate(ctx, db); err != nil {
		return fmt.Errorf("初始化临时 SQLite 表结构失败: %w", err)
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("开启导入事务失败: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, "PRAGMA foreign_keys = OFF"); err != nil {
		return fmt.Errorf("禁用外键检查失败: %w", err)
	}

	// 读取每个目标表的真实列名集合，兼容跨端额外字段（如 CF 版 app_config 键或不同版本的列）。
	for _, table := range portableBackupTables {
		if table == "schema_migrations" {
			continue
		}
		rows, ok := snapshot.Tables[table]
		if !ok || len(rows) == 0 {
			continue
		}
		allowedCols, err := queryTableColumns(ctx, tx, table)
		if err != nil || len(allowedCols) == 0 {
			continue
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+table); err != nil {
			return fmt.Errorf("清空目标表 %s 失败: %w", table, err)
		}
		for _, row := range rows {
			cols := make([]string, 0, len(row))
			placeholders := make([]string, 0, len(row))
			args := make([]any, 0, len(row))
			for k, v := range row {
				if _, valid := allowedCols[k]; !valid {
					continue
				}
				cols = append(cols, k)
				placeholders = append(placeholders, "?")
				args = append(args, v)
			}
			if len(cols) == 0 {
				continue
			}
			stmt := fmt.Sprintf("INSERT OR REPLACE INTO %s (%s) VALUES (%s)", table, strings.Join(cols, ", "), strings.Join(placeholders, ", "))
			if _, err := tx.ExecContext(ctx, stmt, args...); err != nil {
				return fmt.Errorf("导入表 %s 记录失败: %w", table, err)
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("提交跨端数据导入事务失败: %w", err)
	}
	_, _ = db.ExecContext(ctx, "PRAGMA foreign_keys = ON")
	return nil
}

func queryTableColumns(ctx context.Context, tx *sql.Tx, table string) (map[string]struct{}, error) {
	rows, err := tx.QueryContext(ctx, "PRAGMA table_info("+table+")")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols := make(map[string]struct{})
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err == nil && name != "" {
			cols[name] = struct{}{}
		}
	}
	return cols, nil
}
