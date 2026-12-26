package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

const AdminAPIKeyPrefix = "gbc_ak_"

// AdminAPIScope 表示第三方管理员 API 密钥的功能权限分组。
const (
	AdminScopeUsers   = "users"
	AdminScopeShop    = "shop"
	AdminScopeCoupons = "coupons"
	AdminScopeServers = "servers"
	AdminScopeConfig  = "config"
	AdminScopeBackups = "backups"
)

var validAdminAPIScopes = map[string]struct{}{
	AdminScopeUsers:   {},
	AdminScopeShop:    {},
	AdminScopeCoupons: {},
	AdminScopeServers: {},
	AdminScopeConfig:  {},
	AdminScopeBackups: {},
}

// AllAdminAPIScopes 按固定顺序返回所有支持的第三方管理员 API 权限。
func AllAdminAPIScopes() []string {
	return []string{
		AdminScopeUsers,
		AdminScopeShop,
		AdminScopeCoupons,
		AdminScopeServers,
		AdminScopeConfig,
		AdminScopeBackups,
	}
}

// NormalizeAdminAPIScopes 校验、去重并按字典序排序权限列表。
func NormalizeAdminAPIScopes(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, errors.New("至少需要选择一个权限 Scope")
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		s := strings.ToLower(strings.TrimSpace(item))
		if s == "" {
			continue
		}
		if _, ok := validAdminAPIScopes[s]; !ok {
			return nil, fmt.Errorf("不支持的权限 Scope: %s", item)
		}
		if _, dup := seen[s]; dup {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	if len(out) == 0 {
		return nil, errors.New("至少需要选择一个权限 Scope")
	}
	sort.Strings(out)
	return out, nil
}

// AdminAPIKeyRecord 描述落库的第三方管理员 API 密钥元数据（绝不含明文密钥）。
type AdminAPIKeyRecord struct {
	KeyID        string   `json:"keyId"`
	KeyPrefix    string   `json:"keyPrefix"`
	Name         string   `json:"name"`
	Scopes       []string `json:"scopes"`
	AllowedCIDRs string   `json:"allowedCidrs"`
	CreatedAt    int64    `json:"createdAt"`
	ExpiresAt    *int64   `json:"expiresAt,omitempty"`
	RevokedAt    *int64   `json:"revokedAt,omitempty"`
	LastUsedAt   *int64   `json:"lastUsedAt,omitempty"`
	LastUsedIP   string   `json:"lastUsedIp,omitempty"`
}

// HasScope 检查密钥是否拥有指定权限。
func (r AdminAPIKeyRecord) HasScope(scope string) bool {
	target := strings.ToLower(strings.TrimSpace(scope))
	if target == "" {
		return false
	}
	for _, s := range r.Scopes {
		if s == target {
			return true
		}
	}
	return false
}

// AdminAPIKeyStore 管理 admin_api_keys 表中的第三方管理员 API 密钥。
type AdminAPIKeyStore struct {
	DB     *sql.DB
	ReadDB *sql.DB
}

func NewAdminAPIKeyStore(db, readDB *sql.DB) AdminAPIKeyStore {
	if readDB == nil {
		readDB = db
	}
	return AdminAPIKeyStore{DB: db, ReadDB: readDB}
}

func (s AdminAPIKeyStore) reader() *sql.DB {
	if s.ReadDB != nil {
		return s.ReadDB
	}
	return s.DB
}

var (
	ErrAdminAPIKeyInvalid = errors.New("管理员 API 密钥无效")
	ErrAdminAPIKeyRevoked = errors.New("管理员 API 密钥已撤销")
	ErrAdminAPIKeyExpired = errors.New("管理员 API 密钥已过期")
)

func hashAdminAPIKey(rawKey string) string {
	sum := sha256.Sum256([]byte(rawKey))
	return hex.EncodeToString(sum[:])
}

func parseAdminAPIKeyID(rawKey string) (string, bool) {
	trimmed := strings.TrimSpace(rawKey)
	if !strings.HasPrefix(trimmed, AdminAPIKeyPrefix) {
		return "", false
	}
	rest := strings.TrimPrefix(trimmed, AdminAPIKeyPrefix)
	keyID, secret, ok := strings.Cut(rest, "_")
	if !ok || len(keyID) < 8 || len(keyID) > 32 || len(secret) < 24 {
		return "", false
	}
	return keyID, true
}

func splitScopes(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if s := strings.TrimSpace(p); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// Issue 签发一把新的第三方管理员 API 密钥，返回元数据与仅展示一次的明文密钥。
func (s AdminAPIKeyStore) Issue(ctx context.Context, name string, scopes []string, allowedCIDRs string, expiresAt *int64) (AdminAPIKeyRecord, string, error) {
	cleanName := strings.TrimSpace(name)
	if cleanName == "" || len([]rune(cleanName)) > 64 {
		return AdminAPIKeyRecord{}, "", errors.New("密钥名称不能为空且长度不能超过 64 个字符")
	}
	normalizedScopes, err := NormalizeAdminAPIScopes(scopes)
	if err != nil {
		return AdminAPIKeyRecord{}, "", err
	}
	idBytes := make([]byte, 6)
	if _, err := rand.Read(idBytes); err != nil {
		return AdminAPIKeyRecord{}, "", err
	}
	secretBytes := make([]byte, 24)
	if _, err := rand.Read(secretBytes); err != nil {
		return AdminAPIKeyRecord{}, "", err
	}
	keyID := hex.EncodeToString(idBytes)
	plaintext := AdminAPIKeyPrefix + keyID + "_" + hex.EncodeToString(secretBytes)
	keyHash := hashAdminAPIKey(plaintext)
	now := time.Now().UnixMilli()

	var exp any
	if expiresAt != nil && *expiresAt > 0 {
		exp = *expiresAt
	}
	_, err = s.DB.ExecContext(ctx, `
		INSERT INTO admin_api_keys(key_id, name, key_hash, scopes, allowed_cidrs, created_at, expires_at)
		VALUES(?, ?, ?, ?, ?, ?, ?)
	`, keyID, cleanName, keyHash, strings.Join(normalizedScopes, ","), strings.TrimSpace(allowedCIDRs), now, exp)
	if err != nil {
		return AdminAPIKeyRecord{}, "", err
	}
	rec := AdminAPIKeyRecord{
		KeyID:        keyID,
		KeyPrefix:    AdminAPIKeyPrefix + keyID,
		Name:         cleanName,
		Scopes:       normalizedScopes,
		AllowedCIDRs: strings.TrimSpace(allowedCIDRs),
		CreatedAt:    now,
	}
	if expiresAt != nil && *expiresAt > 0 {
		v := *expiresAt
		rec.ExpiresAt = &v
	}
	return rec, plaintext, nil
}

// List 返回所有第三方管理员 API 密钥元数据（按创建时间倒序，不含明文或哈希）。
func (s AdminAPIKeyStore) List(ctx context.Context) ([]AdminAPIKeyRecord, error) {
	rows, err := s.reader().QueryContext(ctx, `
		SELECT key_id, name, scopes, allowed_cidrs, created_at, expires_at, revoked_at, last_used_at, last_used_ip
		FROM admin_api_keys
		ORDER BY created_at DESC, key_id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]AdminAPIKeyRecord, 0)
	for rows.Next() {
		var rec AdminAPIKeyRecord
		var scopesRaw string
		var expiresAt, revokedAt, lastUsedAt sql.NullInt64
		if err := rows.Scan(&rec.KeyID, &rec.Name, &scopesRaw, &rec.AllowedCIDRs, &rec.CreatedAt, &expiresAt, &revokedAt, &lastUsedAt, &rec.LastUsedIP); err != nil {
			return nil, err
		}
		rec.KeyPrefix = AdminAPIKeyPrefix + rec.KeyID
		rec.Scopes = splitScopes(scopesRaw)
		if expiresAt.Valid {
			v := expiresAt.Int64
			rec.ExpiresAt = &v
		}
		if revokedAt.Valid {
			v := revokedAt.Int64
			rec.RevokedAt = &v
		}
		if lastUsedAt.Valid {
			v := lastUsedAt.Int64
			rec.LastUsedAt = &v
		}
		items = append(items, rec)
	}
	return items, rows.Err()
}

// Revoke 撤销指定 keyID 的密钥。
func (s AdminAPIKeyStore) Revoke(ctx context.Context, keyID string) (bool, error) {
	id := strings.TrimSpace(keyID)
	if id == "" {
		return false, errors.New("密钥 ID 不能为空")
	}
	now := time.Now().UnixMilli()
	res, err := s.DB.ExecContext(ctx, `
		UPDATE admin_api_keys
		SET revoked_at = COALESCE(revoked_at, ?)
		WHERE key_id = ?
	`, now, id)
	if err != nil {
		return false, err
	}
	affected, err := res.RowsAffected()
	return affected > 0, err
}

// Authenticate 使用常量时间比对校验明文密钥，检查撤销与过期状态。
func (s AdminAPIKeyStore) Authenticate(ctx context.Context, rawKey string, now time.Time) (*AdminAPIKeyRecord, error) {
	keyID, ok := parseAdminAPIKeyID(rawKey)
	if !ok {
		return nil, ErrAdminAPIKeyInvalid
	}
	var rec AdminAPIKeyRecord
	var storedHash, scopesRaw string
	var expiresAt, revokedAt, lastUsedAt sql.NullInt64
	err := s.reader().QueryRowContext(ctx, `
		SELECT key_id, name, key_hash, scopes, allowed_cidrs, created_at, expires_at, revoked_at, last_used_at, last_used_ip
		FROM admin_api_keys
		WHERE key_id = ?
	`, keyID).Scan(&rec.KeyID, &rec.Name, &storedHash, &scopesRaw, &rec.AllowedCIDRs, &rec.CreatedAt, &expiresAt, &revokedAt, &lastUsedAt, &rec.LastUsedIP)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrAdminAPIKeyInvalid
		}
		return nil, err
	}
	providedHash := hashAdminAPIKey(strings.TrimSpace(rawKey))
	if subtle.ConstantTimeCompare([]byte(storedHash), []byte(providedHash)) != 1 {
		return nil, ErrAdminAPIKeyInvalid
	}
	if revokedAt.Valid {
		return nil, ErrAdminAPIKeyRevoked
	}
	if expiresAt.Valid && expiresAt.Int64 > 0 && now.UnixMilli() >= expiresAt.Int64 {
		return nil, ErrAdminAPIKeyExpired
	}
	rec.KeyPrefix = AdminAPIKeyPrefix + rec.KeyID
	rec.Scopes = splitScopes(scopesRaw)
	if expiresAt.Valid {
		v := expiresAt.Int64
		rec.ExpiresAt = &v
	}
	if lastUsedAt.Valid {
		v := lastUsedAt.Int64
		rec.LastUsedAt = &v
	}
	return &rec, nil
}

// TouchUsage 更新密钥最近使用时间与来源 IP。
func (s AdminAPIKeyStore) TouchUsage(ctx context.Context, keyID, clientIP string, now time.Time) {
	if s.DB == nil || strings.TrimSpace(keyID) == "" {
		return
	}
	_, _ = s.DB.ExecContext(ctx, `
		UPDATE admin_api_keys
		SET last_used_at = ?, last_used_ip = ?
		WHERE key_id = ?
	`, now.UnixMilli(), strings.TrimSpace(clientIP), strings.TrimSpace(keyID))
}
