package logging

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	DefaultMaxSizeMB  = 10
	MinMaxSizeMB      = 1
	MaxMaxSizeMB      = 500
	DefaultMaxBackups = 5
	MinMaxBackups     = 0
	MaxMaxBackups     = 100
	DefaultMaxAgeDays = 14
	MinMaxAgeDays     = 1
	MaxMaxAgeDays     = 365

	defaultCleanupInterval = time.Hour
)

// Config 控制运行日志文件的单文件上限与历史日志自动清理策略。
type Config struct {
	MaxSizeMB  int
	MaxBackups int
	MaxAgeDays int
}

// DefaultConfig 返回推荐的默认日志轮转与清理配置。
func DefaultConfig() Config {
	return Config{
		MaxSizeMB:  DefaultMaxSizeMB,
		MaxBackups: DefaultMaxBackups,
		MaxAgeDays: DefaultMaxAgeDays,
	}
}

// NormalizeConfig 将配置值钳制到安全范围内。
func NormalizeConfig(cfg Config) Config {
	if cfg.MaxSizeMB < MinMaxSizeMB {
		cfg.MaxSizeMB = DefaultMaxSizeMB
	} else if cfg.MaxSizeMB > MaxMaxSizeMB {
		cfg.MaxSizeMB = MaxMaxSizeMB
	}
	if cfg.MaxBackups < MinMaxBackups {
		cfg.MaxBackups = DefaultMaxBackups
	} else if cfg.MaxBackups > MaxMaxBackups {
		cfg.MaxBackups = MaxMaxBackups
	}
	if cfg.MaxAgeDays < MinMaxAgeDays {
		cfg.MaxAgeDays = DefaultMaxAgeDays
	} else if cfg.MaxAgeDays > MaxMaxAgeDays {
		cfg.MaxAgeDays = MaxMaxAgeDays
	}
	return cfg
}

// ParseConfig 从配置字符串解析日志配置，空值或非法值回退默认值。
func ParseConfig(maxSizeMB, maxBackups, maxAgeDays string) Config {
	cfg := DefaultConfig()
	if v, err := strconv.Atoi(strings.TrimSpace(maxSizeMB)); err == nil && v >= MinMaxSizeMB && v <= MaxMaxSizeMB {
		cfg.MaxSizeMB = v
	}
	if v, err := strconv.Atoi(strings.TrimSpace(maxBackups)); err == nil && v >= MinMaxBackups && v <= MaxMaxBackups {
		cfg.MaxBackups = v
	}
	if v, err := strconv.Atoi(strings.TrimSpace(maxAgeDays)); err == nil && v >= MinMaxAgeDays && v <= MaxMaxAgeDays {
		cfg.MaxAgeDays = v
	}
	return cfg
}

// RotatingFileWriter 是线程安全、跨平台（Windows/Linux）的定额轮转日志写入器。
// 每次超过单文件上限时先关闭句柄再重命名归档，随后按保留份数与保留天数自动清理旧日志。
type RotatingFileWriter struct {
	mu               sync.Mutex
	path             string
	dir              string
	basePrefix       string
	ext              string
	cfg              Config
	file             *os.File
	size             int64
	now              func() time.Time
	maxBytesOverride int64 // 仅用于单元测试
}

// NewRotatingFileWriter 创建并初始化一个日志轮转写入器，并在启动时执行一次过期清理。
func NewRotatingFileWriter(path string, cfg Config) (*RotatingFileWriter, error) {
	cleaned := filepath.Clean(strings.TrimSpace(path))
	if cleaned == "" || cleaned == "." {
		return nil, fmt.Errorf("日志文件路径无效")
	}
	absPath, err := filepath.Abs(cleaned)
	if err != nil {
		return nil, fmt.Errorf("解析日志路径失败: %w", err)
	}
	dir := filepath.Dir(absPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("创建日志目录失败: %w", err)
	}
	filename := filepath.Base(absPath)
	ext := filepath.Ext(filename)
	base := strings.TrimSuffix(filename, ext)

	w := &RotatingFileWriter{
		path:       absPath,
		dir:        dir,
		basePrefix: base + "-",
		ext:        ext,
		cfg:        NormalizeConfig(cfg),
		now:        time.Now,
	}
	if err := w.openOrRotateLocked(0); err != nil {
		return nil, err
	}
	_, _ = w.cleanupLocked(w.now())
	return w, nil
}

// Path 返回当前主日志文件的绝对路径。
func (w *RotatingFileWriter) Path() string {
	return w.path
}

// Config 返回当前生效的轮转与清理配置副本。
func (w *RotatingFileWriter) Config() Config {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.cfg
}

// UpdateConfig 动态更新日志上限与清理策略，并立即检查是否需要轮转或清理旧日志。
func (w *RotatingFileWriter) UpdateConfig(cfg Config) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.cfg = NormalizeConfig(cfg)
	if w.file != nil && w.size >= w.maxBytesLocked() {
		if err := w.rotateLocked(); err != nil {
			return 0, err
		}
	}
	return w.cleanupLocked(w.now())
}

// Write 写入日志数据，若写入后超过单文件上限则自动轮转并触发旧日志清理。
func (w *RotatingFileWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()

	if err := w.openOrRotateLocked(int64(len(p))); err != nil {
		return 0, err
	}
	n, err := w.file.Write(p)
	w.size += int64(n)
	return n, err
}

// Cleanup 手动执行一次历史日志清理（按保留份数与保留天数）。
func (w *RotatingFileWriter) Cleanup() (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.cleanupLocked(w.now())
}

// StartAutoCleanup 启动后台定时清理协程，周期性删除超过保留天数的历史日志。
func (w *RotatingFileWriter) StartAutoCleanup(ctx context.Context, interval time.Duration) {
	if w == nil || ctx == nil {
		return
	}
	if interval <= 0 {
		interval = defaultCleanupInterval
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				_, _ = w.Cleanup()
			}
		}
	}()
}

// Close 关闭当前日志文件句柄。
func (w *RotatingFileWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file == nil {
		return nil
	}
	err := w.file.Close()
	w.file = nil
	w.size = 0
	return err
}

func (w *RotatingFileWriter) maxBytesLocked() int64 {
	if w.maxBytesOverride > 0 {
		return w.maxBytesOverride
	}
	return int64(w.cfg.MaxSizeMB) * 1024 * 1024
}

func (w *RotatingFileWriter) openOrRotateLocked(incoming int64) error {
	maxBytes := w.maxBytesLocked()
	if w.file == nil {
		if info, err := os.Stat(w.path); err == nil && !info.IsDir() {
			if info.Size() > 0 && info.Size()+incoming > maxBytes {
				if err := w.rotateExistingLocked(); err != nil {
					return err
				}
			}
		}
		return w.openLocked()
	}
	if w.size > 0 && w.size+incoming > maxBytes {
		return w.rotateLocked()
	}
	return nil
}

func (w *RotatingFileWriter) openLocked() error {
	if err := os.MkdirAll(w.dir, 0o700); err != nil {
		return fmt.Errorf("创建日志目录失败: %w", err)
	}
	file, err := os.OpenFile(w.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("打开日志文件失败: %w", err)
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return fmt.Errorf("读取日志文件状态失败: %w", err)
	}
	w.file = file
	w.size = info.Size()
	return nil
}

func (w *RotatingFileWriter) rotateLocked() error {
	if w.file != nil {
		_ = w.file.Close()
		w.file = nil
		w.size = 0
	}
	if err := w.rotateExistingLocked(); err != nil {
		return err
	}
	return w.openLocked()
}

func (w *RotatingFileWriter) rotateExistingLocked() error {
	now := w.now()
	if w.cfg.MaxBackups == 0 {
		if err := os.Remove(w.path); err != nil && !os.IsNotExist(err) {
			// 若外部程序占用文件导致删除失败，退化为截断清空，避免日志无限增长。
			if truncErr := os.Truncate(w.path, 0); truncErr != nil {
				return fmt.Errorf("清理超限日志失败: %w", err)
			}
		}
		_, _ = w.cleanupLocked(now)
		return nil
	}

	target := w.nextBackupPathLocked(now)
	if err := os.Rename(w.path, target); err != nil && !os.IsNotExist(err) {
		// Windows 上若被编辑器临时锁定导致 Rename 失败，退化为截断清空，确保服务不中断。
		if truncErr := os.Truncate(w.path, 0); truncErr != nil {
			return fmt.Errorf("轮转日志文件失败: %w", err)
		}
	}
	_, _ = w.cleanupLocked(now)
	return nil
}

func (w *RotatingFileWriter) nextBackupPathLocked(now time.Time) string {
	stamp := now.Format("20060102-150405.000")
	candidate := filepath.Join(w.dir, w.basePrefix+stamp+w.ext)
	if _, err := os.Stat(candidate); os.IsNotExist(err) {
		return candidate
	}
	for i := 1; i <= 1000; i++ {
		next := filepath.Join(w.dir, fmt.Sprintf("%s%s-%d%s", w.basePrefix, stamp, i, w.ext))
		if _, err := os.Stat(next); os.IsNotExist(err) {
			return next
		}
	}
	return candidate
}

type backupEntry struct {
	name    string
	path    string
	modTime time.Time
}

func (w *RotatingFileWriter) cleanupLocked(now time.Time) (int, error) {
	entries, err := os.ReadDir(w.dir)
	if err != nil {
		return 0, err
	}
	backups := make([]backupEntry, 0)
	activeName := filepath.Base(w.path)
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if name == activeName {
			continue
		}
		if !strings.HasPrefix(name, w.basePrefix) || (w.ext != "" && !strings.HasSuffix(name, w.ext)) {
			continue
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			continue
		}
		backups = append(backups, backupEntry{
			name:    name,
			path:    filepath.Join(w.dir, name),
			modTime: info.ModTime(),
		})
	}

	// 按修改时间从新到旧排序（同时间戳按文件名降序）
	sort.Slice(backups, func(i, j int) bool {
		if !backups[i].modTime.Equal(backups[j].modTime) {
			return backups[i].modTime.After(backups[j].modTime)
		}
		return backups[i].name > backups[j].name
	})

	cutoff := now.Add(-time.Duration(w.cfg.MaxAgeDays) * 24 * time.Hour)
	removed := 0
	for idx, item := range backups {
		overCount := idx >= w.cfg.MaxBackups
		expired := w.cfg.MaxAgeDays > 0 && item.modTime.Before(cutoff)
		if overCount || expired {
			if err := os.Remove(item.path); err == nil {
				removed++
			}
		}
	}
	return removed, nil
}
