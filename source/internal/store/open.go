package store

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

const (
	DefaultBusyTimeoutMS       = 5000
	defaultWriteCacheKB        = 8000             // 8 MiB
	defaultReadCacheKB         = 2000             // 2 MiB per read connection
	defaultMmapSizeBytes64     = 64 * 1024 * 1024 // 64 MiB on 64-bit
	defaultReadMaxIdleConns    = 2
	defaultReadConnMaxIdleTime = 2 * time.Minute
	is64BitArch                = ^uint(0)>>63 == 1
)

// OpenOptions 控制 SQLite 连接级 PRAGMA 与连接池参数。
type OpenOptions struct {
	ReadOnly      bool
	BusyTimeoutMS int
	MaxOpenConns  int
	DisableWAL    bool
}

// DefaultReadMaxOpenConns 返回推荐的只读连接池并发上限（4 ~ 8，按 CPU 核心数自适应）。
func DefaultReadMaxOpenConns() int {
	n := runtime.NumCPU()
	if n < 4 {
		return 4
	}
	if n > 8 {
		return 8
	}
	return n
}

// BuildSQLiteDSN 生成携带连接级 _pragma 参数的 SQLite URI，确保连接重建后仍自动启用外键与忙等待超时。
func BuildSQLiteDSN(path string, opts OpenOptions) (string, error) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return "", fmt.Errorf("数据库路径不能为空")
	}

	busyTimeout := opts.BusyTimeoutMS
	if busyTimeout <= 0 {
		busyTimeout = DefaultBusyTimeoutMS
	}

	query := url.Values{}
	query.Add("_pragma", "foreign_keys(1)")
	query.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", busyTimeout))
	query.Add("_pragma", "temp_store(MEMORY)")
	if opts.ReadOnly {
		query.Add("_pragma", fmt.Sprintf("cache_size(-%d)", defaultReadCacheKB))
	} else {
		query.Add("_pragma", fmt.Sprintf("cache_size(-%d)", defaultWriteCacheKB))
	}

	if trimmed == ":memory:" {
		if opts.ReadOnly {
			query.Set("mode", "ro")
			query.Add("_pragma", "query_only(1)")
		}
		return "file::memory:?" + query.Encode(), nil
	}

	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return "", fmt.Errorf("解析数据库路径失败: %w", err)
	}
	uriPath := filepath.ToSlash(abs)
	if runtime.GOOS == "windows" && !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath
	}

	if is64BitArch {
		query.Add("_pragma", fmt.Sprintf("mmap_size(%d)", defaultMmapSizeBytes64))
	}

	if opts.ReadOnly {
		query.Set("mode", "ro")
		query.Add("_pragma", "query_only(1)")
	} else {
		if !opts.DisableWAL {
			query.Add("_pragma", "journal_mode(WAL)")
		}
		query.Add("_pragma", "synchronous(NORMAL)")
	}

	uriURL := url.URL{
		Scheme:   "file",
		Path:     uriPath,
		RawQuery: query.Encode(),
	}
	return uriURL.String(), nil
}

// OpenSQLite 按统一 DSN 打开 SQLite 数据库并验证连接可用。
func OpenSQLite(path string, opts OpenOptions) (*sql.DB, error) {
	dsn, err := BuildSQLiteDSN(path, opts)
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	maxConns := opts.MaxOpenConns
	if maxConns <= 0 {
		maxConns = 1
	}
	db.SetMaxOpenConns(maxConns)
	if opts.ReadOnly && maxConns > defaultReadMaxIdleConns {
		db.SetMaxIdleConns(defaultReadMaxIdleConns)
		db.SetConnMaxIdleTime(defaultReadConnMaxIdleTime)
	} else {
		db.SetMaxIdleConns(maxConns)
	}
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

// OpenReadWrite 以读写模式打开 SQLite（自动注入 foreign_keys、busy_timeout、WAL 与 synchronous=NORMAL）。
func OpenReadWrite(path string) (*sql.DB, error) {
	return OpenSQLite(path, OpenOptions{})
}

// OpenReadOnly 以只读模式打开 SQLite（自动注入 mode=ro、query_only、foreign_keys 与 busy_timeout）。
func OpenReadOnly(path string) (*sql.DB, error) {
	return OpenSQLite(path, OpenOptions{ReadOnly: true})
}

// OpenReadPool 以只读并发连接池模式打开文件型 SQLite（WAL 模式下可与单写连接并发读）。
func OpenReadPool(path string, maxConns int) (*sql.DB, error) {
	if maxConns <= 0 {
		maxConns = DefaultReadMaxOpenConns()
	}
	return OpenSQLite(path, OpenOptions{
		ReadOnly:     true,
		MaxOpenConns: maxConns,
	})
}

// OpenReadWritePool 同时打开单写连接池与并发只读连接池；内存库复用同一句柄。
func OpenReadWritePool(path string) (writeDB, readDB *sql.DB, err error) {
	writeDB, err = OpenReadWrite(path)
	if err != nil {
		return nil, nil, err
	}
	if strings.TrimSpace(path) == ":memory:" {
		return writeDB, writeDB, nil
	}
	readDB, err = OpenReadPool(path, 0)
	if err != nil {
		_ = writeDB.Close()
		return nil, nil, err
	}
	return writeDB, readDB, nil
}

// CloseReadWritePool 安全关闭读写连接池（自动去重相同句柄）。
func CloseReadWritePool(writeDB, readDB *sql.DB) {
	if readDB != nil && readDB != writeDB {
		_ = readDB.Close()
	}
	if writeDB != nil {
		configCacheRegistry.Delete(writeDB)
		_ = writeDB.Close()
	}
}

// CheckpointWAL 执行指定模式的 WAL checkpoint（默认 PASSIVE），防止 WAL 文件无限增长。
func CheckpointWAL(ctx context.Context, db *sql.DB, mode string) error {
	if db == nil {
		return fmt.Errorf("数据库未初始化")
	}
	normalized := strings.ToUpper(strings.TrimSpace(mode))
	if normalized == "" {
		normalized = "PASSIVE"
	}
	switch normalized {
	case "PASSIVE", "FULL", "RESTART", "TRUNCATE":
	default:
		return fmt.Errorf("不支持的 WAL checkpoint 模式: %s", strconv.Quote(mode))
	}
	_, err := db.ExecContext(ctx, "PRAGMA wal_checkpoint("+normalized+")")
	return err
}
