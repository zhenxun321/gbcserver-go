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

	_ "modernc.org/sqlite"
)

const DefaultBusyTimeoutMS = 5000

// OpenOptions 控制 SQLite 连接级 PRAGMA 与连接池参数。
type OpenOptions struct {
	ReadOnly      bool
	BusyTimeoutMS int
	MaxOpenConns  int
	DisableWAL    bool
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

	if trimmed == ":memory:" {
		if opts.ReadOnly {
			query.Set("mode", "ro")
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

	if opts.ReadOnly {
		query.Set("mode", "ro")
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

// OpenReadOnly 以只读模式打开 SQLite（自动注入 mode=ro、foreign_keys 与 busy_timeout）。
func OpenReadOnly(path string) (*sql.DB, error) {
	return OpenSQLite(path, OpenOptions{ReadOnly: true})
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
