package store

import (
	"archive/zip"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	BackupFilePrefix = "gbcserver-backup-"
	BackupFileSuffix = ".zip"
	BackupEntryName  = "gbcserver.db"
)

// BackupInfo 描述单个数据库备份压缩包。
type BackupInfo struct {
	Filename  string `json:"filename"`
	SizeBytes int64  `json:"sizeBytes"`
	CreatedAt int64  `json:"createdAt"`
}

// IsValidBackupFilename 严格校验备份文件名，防止路径穿越和误删非备份文件。
func IsValidBackupFilename(name string) bool {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" || trimmed != name {
		return false
	}
	if strings.ContainsAny(trimmed, `/\`) || strings.Contains(trimmed, "..") {
		return false
	}
	if filepath.Base(trimmed) != trimmed {
		return false
	}
	if !strings.HasPrefix(trimmed, BackupFilePrefix) || !strings.HasSuffix(trimmed, BackupFileSuffix) {
		return false
	}
	if len(trimmed) <= len(BackupFilePrefix)+len(BackupFileSuffix) {
		return false
	}
	for _, r := range trimmed {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			continue
		}
		return false
	}
	return true
}

// CreateHotBackupZipFromPath 在文件型 SQLite 场景下使用独立临时连接执行 VACUUM INTO，
// 避免占用主写连接池（MaxOpenConns=1）导致在线请求与插件鉴权阻塞；内存库或未传路径时回退到 fallbackDB。
func CreateHotBackupZipFromPath(ctx context.Context, dbPath string, fallbackDB *sql.DB, backupDir string, now time.Time) (BackupInfo, error) {
	trimmedPath := strings.TrimSpace(dbPath)
	if trimmedPath != "" && trimmedPath != ":memory:" {
		if tempDB, err := OpenSQLite(trimmedPath, OpenOptions{MaxOpenConns: 1}); err == nil {
			defer tempDB.Close()
			return CreateHotBackupZip(ctx, tempDB, backupDir, now)
		}
	}
	return CreateHotBackupZip(ctx, fallbackDB, backupDir, now)
}

// CreateHotBackupZip 使用 SQLite 在线热备（VACUUM INTO）生成独立一致的 .db 快照，再压缩为 .zip 归档。
func CreateHotBackupZip(ctx context.Context, db *sql.DB, backupDir string, now time.Time) (BackupInfo, error) {
	if db == nil {
		return BackupInfo{}, fmt.Errorf("数据库未初始化")
	}
	trimmedDir := strings.TrimSpace(backupDir)
	if trimmedDir == "" {
		return BackupInfo{}, fmt.Errorf("备份目录不能为空")
	}
	absDir, err := filepath.Abs(trimmedDir)
	if err != nil {
		return BackupInfo{}, fmt.Errorf("解析备份目录失败: %w", err)
	}
	if err := os.MkdirAll(absDir, 0o750); err != nil {
		return BackupInfo{}, fmt.Errorf("创建备份目录失败: %w", err)
	}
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

	tmpDBFile, err := os.CreateTemp(absDir, ".gbcserver-hot-backup-*.db")
	if err != nil {
		return BackupInfo{}, fmt.Errorf("创建临时快照路径失败: %w", err)
	}
	tmpDBPath := tmpDBFile.Name()
	_ = tmpDBFile.Close()
	// VACUUM INTO 要求目标文件不存在。
	_ = os.Remove(tmpDBPath)
	defer func() { _ = os.Remove(tmpDBPath) }()

	escaped := strings.ReplaceAll(tmpDBPath, "'", "''")
	if _, err := db.ExecContext(ctx, "VACUUM INTO '"+escaped+"'"); err != nil {
		return BackupInfo{}, fmt.Errorf("执行 SQLite 在线热备失败: %w", err)
	}

	tmpZipPath := finalPath + ".tmp"
	_ = os.Remove(tmpZipPath)
	if err := compressDBToZip(tmpDBPath, tmpZipPath, now); err != nil {
		_ = os.Remove(tmpZipPath)
		return BackupInfo{}, err
	}
	_ = os.Chmod(tmpZipPath, 0o600)

	if err := os.Rename(tmpZipPath, finalPath); err != nil {
		_ = os.Remove(tmpZipPath)
		return BackupInfo{}, fmt.Errorf("保存备份压缩包失败: %w", err)
	}
	_ = os.Chtimes(finalPath, now, now)

	stat, err := os.Stat(finalPath)
	if err != nil {
		return BackupInfo{}, fmt.Errorf("读取备份文件信息失败: %w", err)
	}
	return BackupInfo{
		Filename:  filename,
		SizeBytes: stat.Size(),
		CreatedAt: stat.ModTime().UnixMilli(),
	}, nil
}

func compressDBToZip(srcDBPath, dstZipPath string, modTime time.Time) error {
	src, err := os.Open(srcDBPath)
	if err != nil {
		return fmt.Errorf("打开临时快照失败: %w", err)
	}
	defer src.Close()

	dst, err := os.OpenFile(dstZipPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("创建临时备份压缩包失败: %w", err)
	}

	zw := zip.NewWriter(dst)
	header := &zip.FileHeader{
		Name:     BackupEntryName,
		Method:   zip.Deflate,
		Modified: modTime,
	}
	header.SetMode(0o600)
	entryWriter, err := zw.CreateHeader(header)
	if err != nil {
		_ = zw.Close()
		_ = dst.Close()
		return fmt.Errorf("写入备份压缩包条目失败: %w", err)
	}
	if _, err := io.Copy(entryWriter, src); err != nil {
		_ = zw.Close()
		_ = dst.Close()
		return fmt.Errorf("压缩数据库快照失败: %w", err)
	}
	if err := zw.Close(); err != nil {
		_ = dst.Close()
		return fmt.Errorf("封装备份压缩包失败: %w", err)
	}
	if err := dst.Sync(); err != nil {
		_ = dst.Close()
		return fmt.Errorf("刷新备份压缩包到磁盘失败: %w", err)
	}
	if err := dst.Close(); err != nil {
		return fmt.Errorf("关闭备份压缩包失败: %w", err)
	}
	return nil
}

// ListBackups 列出备份目录下所有合法备份压缩包（按最新在前排序）。
func ListBackups(backupDir string) ([]BackupInfo, error) {
	trimmedDir := strings.TrimSpace(backupDir)
	if trimmedDir == "" {
		return nil, fmt.Errorf("备份目录不能为空")
	}
	entries, err := os.ReadDir(trimmedDir)
	if errors.Is(err, os.ErrNotExist) {
		return []BackupInfo{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("读取备份目录失败: %w", err)
	}
	items := make([]BackupInfo, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !IsValidBackupFilename(entry.Name()) {
			continue
		}
		info, statErr := entry.Info()
		if statErr != nil || !info.Mode().IsRegular() {
			continue
		}
		items = append(items, BackupInfo{
			Filename:  entry.Name(),
			SizeBytes: info.Size(),
			CreatedAt: info.ModTime().UnixMilli(),
		})
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].CreatedAt != items[j].CreatedAt {
			return items[i].CreatedAt > items[j].CreatedAt
		}
		return items[i].Filename > items[j].Filename
	})
	return items, nil
}

// PruneBackups 保留最新的 keepCount 份备份，自动删除更旧的备份文件。
func PruneBackups(backupDir string, keepCount int) (int, error) {
	if keepCount <= 0 {
		return 0, nil
	}
	items, err := ListBackups(backupDir)
	if err != nil {
		return 0, err
	}
	if len(items) <= keepCount {
		return 0, nil
	}
	absDir, err := filepath.Abs(strings.TrimSpace(backupDir))
	if err != nil {
		return 0, fmt.Errorf("解析备份目录失败: %w", err)
	}
	deleted := 0
	for _, item := range items[keepCount:] {
		target := filepath.Join(absDir, item.Filename)
		if removeErr := os.Remove(target); removeErr == nil {
			deleted++
		} else if !errors.Is(removeErr, os.ErrNotExist) {
			return deleted, fmt.Errorf("清理旧备份 %s 失败: %w", item.Filename, removeErr)
		}
	}
	return deleted, nil
}

// ResolveBackupFilePath 校验并返回目标备份文件的安全绝对路径。
func ResolveBackupFilePath(backupDir, filename string) (string, error) {
	if !IsValidBackupFilename(filename) {
		return "", fmt.Errorf("备份文件名无效")
	}
	trimmedDir := strings.TrimSpace(backupDir)
	if trimmedDir == "" {
		return "", fmt.Errorf("备份目录不能为空")
	}
	absDir, err := filepath.Abs(trimmedDir)
	if err != nil {
		return "", fmt.Errorf("解析备份目录失败: %w", err)
	}
	fullPath := filepath.Join(absDir, filename)
	if filepath.Dir(fullPath) != absDir {
		return "", fmt.Errorf("备份文件路径越界")
	}
	info, err := os.Lstat(fullPath)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("目标不是常规备份文件")
	}
	return fullPath, nil
}

// DeleteBackup 删除指定备份文件。
func DeleteBackup(backupDir, filename string) error {
	fullPath, err := ResolveBackupFilePath(backupDir, filename)
	if err != nil {
		return err
	}
	return os.Remove(fullPath)
}
