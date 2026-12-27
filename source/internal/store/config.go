package store

import (
	"context"
	"database/sql"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type configSnapshot struct {
	values map[string]string
}

type configCache struct {
	snap    atomic.Pointer[configSnapshot]
	loadMu  sync.Mutex
	version atomic.Uint64
}

// configCacheRegistry 按主写句柄 *sql.DB 关联内存缓存，确保任意 store.ConfigStore{DB: db}.Set 都能同步刷新缓存。
var configCacheRegistry sync.Map // map[*sql.DB]*configCache

// ConfigStore 保存运行时配置；所有值都以字符串存储，类型转换由调用方完成。
// 通过 NewConfigStore 构造时自动启用内存快照缓存（写时更新、读时无锁）。
type ConfigStore struct {
	DB     *sql.DB
	ReadDB *sql.DB
	cache  *configCache
}

// NewConfigStore 创建带内存快照缓存与可选只读连接池的 ConfigStore。
func NewConfigStore(writeDB, readDB *sql.DB) ConfigStore {
	var cache *configCache
	if writeDB != nil {
		if existing, ok := configCacheRegistry.Load(writeDB); ok {
			cache = existing.(*configCache)
		} else {
			created := &configCache{}
			actual, _ := configCacheRegistry.LoadOrStore(writeDB, created)
			cache = actual.(*configCache)
		}
	}
	return ConfigStore{
		DB:     writeDB,
		ReadDB: readDB,
		cache:  cache,
	}
}

func (s ConfigStore) readDB() *sql.DB {
	if s.ReadDB != nil {
		return s.ReadDB
	}
	return s.DB
}

// Version 返回当前缓存的写版本号，供上层按需缓存派生解析结果（如 trustedProxies CIDR）。
func (s ConfigStore) Version() uint64 {
	if s.cache == nil {
		return 0
	}
	return s.cache.version.Load()
}

// Invalidate 清空内存快照，下一次读取时重新从数据库加载。
func (s ConfigStore) Invalidate() {
	if s.cache == nil {
		return
	}
	s.cache.snap.Store(nil)
	s.cache.version.Add(1)
}

func (s ConfigStore) loadSnapshot(ctx context.Context) (*configSnapshot, error) {
	if snap := s.cache.snap.Load(); snap != nil {
		return snap, nil
	}
	s.cache.loadMu.Lock()
	defer s.cache.loadMu.Unlock()
	if snap := s.cache.snap.Load(); snap != nil {
		return snap, nil
	}
	rows, err := s.readDB().QueryContext(ctx, "SELECT key, value FROM app_config")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	values := make(map[string]string, 32)
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		values[k] = v
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	snap := &configSnapshot{values: values}
	s.cache.snap.Store(snap)
	return snap, nil
}

func (s ConfigStore) Get(ctx context.Context, key string) (string, bool, error) {
	if s.cache != nil {
		snap, err := s.loadSnapshot(ctx)
		if err != nil {
			return "", false, err
		}
		val, ok := snap.values[key]
		return val, ok, nil
	}
	var value string
	err := s.readDB().QueryRowContext(ctx, "SELECT value FROM app_config WHERE key=?", key).Scan(&value)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	return value, err == nil, err
}

// GetAll 返回全部配置项的只读拷贝。
func (s ConfigStore) GetAll(ctx context.Context) (map[string]string, error) {
	if s.cache != nil {
		snap, err := s.loadSnapshot(ctx)
		if err != nil {
			return nil, err
		}
		copied := make(map[string]string, len(snap.values))
		for k, v := range snap.values {
			copied[k] = v
		}
		return copied, nil
	}
	rows, err := s.readDB().QueryContext(ctx, "SELECT key, value FROM app_config")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	values := make(map[string]string, 32)
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		values[k] = v
	}
	return values, rows.Err()
}

func (s ConfigStore) Set(ctx context.Context, key, value string) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO app_config(key,value,updated_at) VALUES(?,?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value,updated_at=excluded.updated_at`, key, value, time.Now().UnixMilli())
	if err != nil {
		return err
	}
	s.applyCacheUpdates(map[string]string{key: value})
	return nil
}

// SetMany 在单一数据库事务中原子写入多个配置项，并同步刷新内存快照缓存。
func (s ConfigStore) SetMany(ctx context.Context, values map[string]string) error {
	if len(values) == 0 {
		return nil
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	now := time.Now().UnixMilli()
	for key, value := range values {
		if _, err := tx.ExecContext(ctx, `INSERT INTO app_config(key,value,updated_at) VALUES(?,?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value,updated_at=excluded.updated_at`, key, value, now); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.applyCacheUpdates(values)
	return nil
}

func (s ConfigStore) applyCacheUpdates(updates map[string]string) {
	if len(updates) == 0 {
		return
	}
	cache := s.cache
	if cache == nil && s.DB != nil {
		if existing, ok := configCacheRegistry.Load(s.DB); ok {
			cache = existing.(*configCache)
		}
	}
	if cache != nil {
		cache.loadMu.Lock()
		if prev := cache.snap.Load(); prev != nil {
			next := make(map[string]string, len(prev.values)+len(updates))
			for k, v := range prev.values {
				next[k] = v
			}
			for k, v := range updates {
				next[k] = v
			}
			cache.snap.Store(&configSnapshot{values: next})
		}
		cache.version.Add(1)
		cache.loadMu.Unlock()
	}
}

func (s ConfigStore) SetDefaults(ctx context.Context, values map[string]string) error {
	for key, value := range values {
		if current, exists, err := s.Get(ctx, key); err != nil {
			return err
		} else if !exists || strings.TrimSpace(current) == "" {
			if err := s.Set(ctx, key, value); err != nil {
				return err
			}
		}
	}
	return nil
}
