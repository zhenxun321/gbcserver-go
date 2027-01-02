package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

const (
	// DefaultServerID 是未配置自定义 serverID 时的默认服务器标识。
	DefaultServerID = "default"
	// DefaultServerName 是首次初始化或自动迁移时的默认服务器显示名称。
	DefaultServerName = "默认服务器"
	// GlobalAlertTargetKey 是 status_alert_state 中兼容全局离线告警的默认目标键。
	GlobalAlertTargetKey = "__global__"
)

var (
	ErrInvalidServerID        = errors.New("服务器 ID 仅支持 1-64 位字母、数字及 ._-, 且必须以字母或数字开头")
	ErrInvalidServerName      = errors.New("服务器名称不能为空且长度不能超过 64 字符")
	ErrServerAlreadyExists    = errors.New("服务器 ID 已存在")
	ErrServerNotFound         = errors.New("服务器不存在")
	ErrCannotDeleteLastServer = errors.New("至少保留一个服务器节点，无法删除最后一个服务器")
)

var serverIDPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)

// ServerRecord 表示一个注册在统一控制台中的游戏服务器节点。
type ServerRecord struct {
	ServerID     string `json:"serverId"`
	Name         string `json:"name"`
	Description  string `json:"description"`
	Enabled      bool   `json:"enabled"`
	SortOrder    int    `json:"sortOrder"`
	AllowedCIDRs string `json:"allowedCidrs"`
	CreatedAt    int64  `json:"createdAt"`
	UpdatedAt    int64  `json:"updatedAt"`
}

// ServerItemCatalog 表示某个服务器节点上报或同步的物品 ID 目录。
type ServerItemCatalog struct {
	ServerID     string   `json:"serverId"`
	Source       string   `json:"source"`
	SourceDetail string   `json:"sourceDetail"`
	Items        []string `json:"items"`
	UpdatedAt    int64    `json:"updatedAt"`
}

// ValidateServerID 规范化并校验服务器 ID。
func ValidateServerID(raw string) (string, error) {
	cleaned := strings.TrimSpace(raw)
	if !serverIDPattern.MatchString(cleaned) {
		return "", ErrInvalidServerID
	}
	return cleaned, nil
}

func normalizeServerName(raw string) (string, error) {
	cleaned := strings.TrimSpace(raw)
	if cleaned == "" || len([]rune(cleaned)) > 64 || strings.ContainsAny(cleaned, "\r\n") {
		return "", ErrInvalidServerName
	}
	return cleaned, nil
}

func sanitizeSingleLine(raw string, maxRunes int) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	var b strings.Builder
	count := 0
	for _, r := range trimmed {
		if r < 0x20 || r == 0x7f {
			continue
		}
		if count >= maxRunes {
			break
		}
		b.WriteRune(r)
		count++
	}
	return strings.TrimSpace(b.String())
}

// ServerStore 负责服务器节点元数据及按服物品目录的持久化管理。
type ServerStore struct {
	DB     *sql.DB
	ReadDB *sql.DB
	Now    func() time.Time
}

// NewServerStore 创建绑定读写连接池的 ServerStore。
func NewServerStore(writeDB, readDB *sql.DB) ServerStore {
	return ServerStore{
		DB:     writeDB,
		ReadDB: readDB,
		Now:    time.Now,
	}
}

func (s ServerStore) readDB() *sql.DB {
	if s.ReadDB != nil {
		return s.ReadDB
	}
	return s.DB
}

func (s ServerStore) nowMillis() int64 {
	if s.Now != nil {
		return s.Now().UnixMilli()
	}
	return time.Now().UnixMilli()
}

// List 按 sort_order、created_at、server_id 顺序返回服务器节点列表。
func (s ServerStore) List(ctx context.Context, enabledOnly bool) ([]ServerRecord, error) {
	if s.DB == nil {
		return nil, errors.New("server store 未初始化")
	}
	query := `SELECT server_id, name, description, enabled, sort_order, allowed_cidrs, created_at, updated_at FROM servers`
	if enabledOnly {
		query += ` WHERE enabled = 1`
	}
	query += ` ORDER BY sort_order ASC, created_at ASC, server_id ASC`
	rows, err := s.readDB().QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := make([]ServerRecord, 0, 4)
	for rows.Next() {
		var rec ServerRecord
		var enabledInt int
		if err := rows.Scan(&rec.ServerID, &rec.Name, &rec.Description, &enabledInt, &rec.SortOrder, &rec.AllowedCIDRs, &rec.CreatedAt, &rec.UpdatedAt); err != nil {
			return nil, err
		}
		rec.Enabled = enabledInt != 0
		items = append(items, rec)
	}
	return items, rows.Err()
}

// Get 按 server_id 查询单个服务器节点。
func (s ServerStore) Get(ctx context.Context, serverID string) (ServerRecord, bool, error) {
	if s.DB == nil {
		return ServerRecord{}, false, errors.New("server store 未初始化")
	}
	serverID = strings.TrimSpace(serverID)
	if serverID == "" {
		return ServerRecord{}, false, nil
	}
	var rec ServerRecord
	var enabledInt int
	err := s.readDB().QueryRowContext(ctx, `
		SELECT server_id, name, description, enabled, sort_order, allowed_cidrs, created_at, updated_at
		FROM servers WHERE server_id = ? LIMIT 1`, serverID).
		Scan(&rec.ServerID, &rec.Name, &rec.Description, &enabledInt, &rec.SortOrder, &rec.AllowedCIDRs, &rec.CreatedAt, &rec.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ServerRecord{}, false, nil
	}
	if err != nil {
		return ServerRecord{}, false, err
	}
	rec.Enabled = enabledInt != 0
	return rec, true, nil
}

// IsEnabled 检查指定 server_id 是否存在且处于启用状态。
func (s ServerStore) IsEnabled(ctx context.Context, serverID string) (bool, error) {
	rec, ok, err := s.Get(ctx, serverID)
	if err != nil || !ok {
		return false, err
	}
	return rec.Enabled, nil
}

// DefaultServerID 解析默认服务器 ID：优先 app_config["serverID"]，其次 fallback，再其次首个已启用节点，最后回退 "default"。
func (s ServerStore) DefaultServerID(ctx context.Context, fallback string) (string, error) {
	if s.DB == nil {
		if trimmed := strings.TrimSpace(fallback); trimmed != "" {
			return trimmed, nil
		}
		return DefaultServerID, nil
	}
	cfgStore := NewConfigStore(s.DB, s.ReadDB)
	if configured, exists, err := cfgStore.Get(ctx, "serverID"); err == nil && exists && strings.TrimSpace(configured) != "" {
		return strings.TrimSpace(configured), nil
	}
	if trimmed := strings.TrimSpace(fallback); trimmed != "" {
		return trimmed, nil
	}
	var firstID string
	err := s.readDB().QueryRowContext(ctx, `
		SELECT server_id FROM servers
		ORDER BY enabled DESC, sort_order ASC, created_at ASC, server_id ASC
		LIMIT 1`).Scan(&firstID)
	if err == nil && strings.TrimSpace(firstID) != "" {
		return strings.TrimSpace(firstID), nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	return DefaultServerID, nil
}

// Ensure 幂等地确保指定服务器节点存在；若已存在则原样返回。
func (s ServerStore) Ensure(ctx context.Context, serverID, name string) (ServerRecord, error) {
	if s.DB == nil {
		return ServerRecord{}, errors.New("server store 未初始化")
	}
	validID, err := ValidateServerID(serverID)
	if err != nil {
		return ServerRecord{}, err
	}
	if existing, ok, err := s.Get(ctx, validID); err != nil {
		return ServerRecord{}, err
	} else if ok {
		return existing, nil
	}
	displayName := strings.TrimSpace(name)
	if displayName == "" {
		displayName = validID
	}
	validName, err := normalizeServerName(displayName)
	if err != nil {
		return ServerRecord{}, err
	}
	now := s.nowMillis()
	if _, err := s.DB.ExecContext(ctx, `
		INSERT OR IGNORE INTO servers(server_id, name, description, enabled, sort_order, allowed_cidrs, created_at, updated_at)
		VALUES(?, ?, '', 1, 0, '', ?, ?)`,
		validID, validName, now, now); err != nil {
		return ServerRecord{}, err
	}
	rec, ok, err := s.Get(ctx, validID)
	if err != nil {
		return ServerRecord{}, err
	}
	if !ok {
		return ServerRecord{}, ErrServerNotFound
	}
	return rec, nil
}

// Create 新增一个服务器节点；若 server_id 已存在返回 ErrServerAlreadyExists。
func (s ServerStore) Create(ctx context.Context, input ServerRecord) (ServerRecord, error) {
	return s.create(ctx, input, false)
}

// CreateAndSetDefault 在同一事务中创建节点并切换默认服务器。
func (s ServerStore) CreateAndSetDefault(ctx context.Context, input ServerRecord) (ServerRecord, error) {
	return s.create(ctx, input, true)
}

func (s ServerStore) create(ctx context.Context, input ServerRecord, setDefault bool) (ServerRecord, error) {
	if s.DB == nil {
		return ServerRecord{}, errors.New("server store 未初始化")
	}
	validID, err := ValidateServerID(input.ServerID)
	if err != nil {
		return ServerRecord{}, err
	}
	validName, err := normalizeServerName(input.Name)
	if err != nil {
		return ServerRecord{}, err
	}
	desc := sanitizeSingleLine(input.Description, 256)
	cidrs := sanitizeSingleLine(input.AllowedCIDRs, 512)
	enabledInt := 0
	if input.Enabled {
		enabledInt = 1
	}
	now := s.nowMillis()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return ServerRecord{}, err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx, `
		INSERT OR IGNORE INTO servers(server_id, name, description, enabled, sort_order, allowed_cidrs, created_at, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?)`,
		validID, validName, desc, enabledInt, input.SortOrder, cidrs, now, now)
	if err != nil {
		return ServerRecord{}, err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return ServerRecord{}, err
	}
	if affected == 0 {
		return ServerRecord{}, ErrServerAlreadyExists
	}
	if setDefault {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO app_config(key, value, updated_at) VALUES('serverID', ?, ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`, validID, now); err != nil {
			return ServerRecord{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return ServerRecord{}, err
	}
	if setDefault {
		NewConfigStore(s.DB, s.ReadDB).applyCacheUpdates(map[string]string{"serverID": validID})
	}
	return ServerRecord{
		ServerID:     validID,
		Name:         validName,
		Description:  desc,
		Enabled:      input.Enabled,
		SortOrder:    input.SortOrder,
		AllowedCIDRs: cidrs,
		CreatedAt:    now,
		UpdatedAt:    now,
	}, nil
}

// Update 更新已有服务器节点的名称、描述、启用状态、排序及可选 IP 白名单。
func (s ServerStore) Update(ctx context.Context, input ServerRecord) (ServerRecord, error) {
	return s.update(ctx, input, "")
}

// UpdateAndSetDefault 在同一事务中更新节点并切换默认服务器。
func (s ServerStore) UpdateAndSetDefault(ctx context.Context, input ServerRecord) (ServerRecord, error) {
	return s.update(ctx, input, input.ServerID)
}

func (s ServerStore) update(ctx context.Context, input ServerRecord, defaultServerID string) (ServerRecord, error) {
	if s.DB == nil {
		return ServerRecord{}, errors.New("server store 未初始化")
	}
	validID, err := ValidateServerID(input.ServerID)
	if err != nil {
		return ServerRecord{}, err
	}
	validName, err := normalizeServerName(input.Name)
	if err != nil {
		return ServerRecord{}, err
	}
	desc := sanitizeSingleLine(input.Description, 256)
	cidrs := sanitizeSingleLine(input.AllowedCIDRs, 512)
	enabledInt := 0
	if input.Enabled {
		enabledInt = 1
	}
	now := s.nowMillis()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return ServerRecord{}, err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx, `
		UPDATE servers
		SET name = ?, description = ?, enabled = ?, sort_order = ?, allowed_cidrs = ?, updated_at = ?
		WHERE server_id = ?`,
		validName, desc, enabledInt, input.SortOrder, cidrs, now, validID)
	if err != nil {
		return ServerRecord{}, err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return ServerRecord{}, err
	}
	if affected == 0 {
		return ServerRecord{}, ErrServerNotFound
	}
	if defaultServerID != "" {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO app_config(key, value, updated_at) VALUES('serverID', ?, ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`, validID, now); err != nil {
			return ServerRecord{}, err
		}
	}
	var rec ServerRecord
	var enabledValue int
	if err := tx.QueryRowContext(ctx, `
		SELECT server_id, name, description, enabled, sort_order, allowed_cidrs, created_at, updated_at
		FROM servers WHERE server_id = ?`, validID).
		Scan(&rec.ServerID, &rec.Name, &rec.Description, &enabledValue, &rec.SortOrder, &rec.AllowedCIDRs, &rec.CreatedAt, &rec.UpdatedAt); err != nil {
		return ServerRecord{}, err
	}
	rec.Enabled = enabledValue != 0
	if err := tx.Commit(); err != nil {
		return ServerRecord{}, err
	}
	if defaultServerID != "" {
		NewConfigStore(s.DB, s.ReadDB).applyCacheUpdates(map[string]string{"serverID": validID})
	}
	return rec, nil
}

// Delete 删除指定服务器节点；至少保留一个节点。
func (s ServerStore) Delete(ctx context.Context, serverID string) error {
	if s.DB == nil {
		return errors.New("server store 未初始化")
	}
	validID, err := ValidateServerID(serverID)
	if err != nil {
		return err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var total int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM servers").Scan(&total); err != nil {
		return err
	}
	var exists int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM servers WHERE server_id = ?", validID).Scan(&exists); err != nil {
		return err
	}
	if exists == 0 {
		return ErrServerNotFound
	}
	if total <= 1 {
		return ErrCannotDeleteLastServer
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM servers WHERE server_id = ?", validID); err != nil {
		return err
	}
	// 同步清理已删除节点对应的按服告警状态，避免残留孤立状态行。
	_, _ = tx.ExecContext(ctx, "DELETE FROM status_alert_state WHERE target_key = ?", "server:"+strings.ToLower(validID))

	// 若删除的正是当前默认服务器，在同一事务中将 app_config["serverID"] 自动切换到剩余首个节点。
	var currentDefault string
	var switchedDefault string
	if err := tx.QueryRowContext(ctx, "SELECT value FROM app_config WHERE key = 'serverID' LIMIT 1").Scan(&currentDefault); err == nil && strings.TrimSpace(currentDefault) == validID {
		var nextDefault string
		if qErr := tx.QueryRowContext(ctx, `
			SELECT server_id FROM servers
			ORDER BY enabled DESC, sort_order ASC, created_at ASC, server_id ASC
			LIMIT 1`).Scan(&nextDefault); qErr == nil && strings.TrimSpace(nextDefault) != "" {
			nextDefault = strings.TrimSpace(nextDefault)
			now := s.nowMillis()
			if _, upErr := tx.ExecContext(ctx, `
				INSERT INTO app_config(key, value, updated_at) VALUES('serverID', ?, ?)
				ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
				nextDefault, now); upErr != nil {
				return upErr
			}
			switchedDefault = nextDefault
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if switchedDefault != "" {
		NewConfigStore(s.DB, s.ReadDB).applyCacheUpdates(map[string]string{"serverID": switchedDefault})
	}
	return nil
}

// GetItemCatalog 读取指定服务器节点的物品目录。
func (s ServerStore) GetItemCatalog(ctx context.Context, serverID string) (ServerItemCatalog, bool, error) {
	if s.DB == nil {
		return ServerItemCatalog{}, false, errors.New("server store 未初始化")
	}
	serverID = strings.TrimSpace(serverID)
	if serverID == "" {
		return ServerItemCatalog{}, false, nil
	}
	var rec ServerItemCatalog
	var itemsJSON string
	err := s.readDB().QueryRowContext(ctx, `
		SELECT server_id, source, source_detail, items_json, updated_at
		FROM server_item_catalogs WHERE server_id = ? LIMIT 1`, serverID).
		Scan(&rec.ServerID, &rec.Source, &rec.SourceDetail, &itemsJSON, &rec.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ServerItemCatalog{}, false, nil
	}
	if err != nil {
		return ServerItemCatalog{}, false, err
	}
	if err := json.Unmarshal([]byte(itemsJSON), &rec.Items); err != nil {
		return ServerItemCatalog{}, false, fmt.Errorf("解析服务器物品目录失败: %w", err)
	}
	return rec, true, nil
}

// UpsertItemCatalog 保存或更新指定服务器节点的物品目录（节点必须已注册）。
func (s ServerStore) UpsertItemCatalog(ctx context.Context, catalog ServerItemCatalog) error {
	if s.DB == nil {
		return errors.New("server store 未初始化")
	}
	validID, err := ValidateServerID(catalog.ServerID)
	if err != nil {
		return err
	}
	if len(catalog.Items) == 0 {
		return errors.New("物品列表不能为空")
	}
	if _, ok, err := s.Get(ctx, validID); err != nil {
		return err
	} else if !ok {
		return ErrServerNotFound
	}
	source := strings.TrimSpace(catalog.Source)
	if source == "" {
		source = "plugin"
	}
	detail := sanitizeSingleLine(catalog.SourceDetail, 128)
	itemsBytes, err := json.Marshal(catalog.Items)
	if err != nil {
		return err
	}
	updatedAt := catalog.UpdatedAt
	if updatedAt <= 0 {
		updatedAt = s.nowMillis()
	}
	_, err = s.DB.ExecContext(ctx, `
		INSERT INTO server_item_catalogs(server_id, source, source_detail, items_json, updated_at)
		VALUES(?, ?, ?, ?, ?)
		ON CONFLICT(server_id) DO UPDATE SET
			source = excluded.source,
			source_detail = excluded.source_detail,
			items_json = excluded.items_json,
			updated_at = excluded.updated_at`,
		validID, source, detail, string(itemsBytes), updatedAt)
	return err
}

// DeleteItemCatalog 删除指定服务器节点的物品目录缓存。
func (s ServerStore) DeleteItemCatalog(ctx context.Context, serverID string) error {
	if s.DB == nil {
		return errors.New("server store 未初始化")
	}
	serverID = strings.TrimSpace(serverID)
	if serverID == "" {
		return nil
	}
	_, err := s.DB.ExecContext(ctx, "DELETE FROM server_item_catalogs WHERE server_id = ?", serverID)
	return err
}
