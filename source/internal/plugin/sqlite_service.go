package plugin

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"regexp"
	"sort"
	"strings"
	"time"

	"gbcserver/source/internal/modules/shop"
	"gbcserver/source/internal/store"
)

// SQLiteService 将白名单在线状态和兑换码事务落在规范化 SQLite 中。
type SQLiteService struct {
	DB                       *sql.DB
	ReadDB                   *sql.DB
	Shop                     *shop.Service
	Now                      func() time.Time
	LoginTimezoneOffsetHours int
}

const (
	LoginAttemptTTL = 120 * time.Second
	SessionLeaseTTL = 90 * time.Second
)

// NewSQLiteService 创建 SQLite 插件领域服务。
func NewSQLiteService(db *sql.DB) *SQLiteService {
	return &SQLiteService{DB: db, Now: time.Now, LoginTimezoneOffsetHours: 8}
}

func (s *SQLiteService) readDB() *sql.DB {
	if s.ReadDB != nil {
		return s.ReadDB
	}
	return s.DB
}

// AuthorizePlayer 由经过网页会话验证的 Web API 调用，创建或延长入服授权。
func (s *SQLiteService) AuthorizePlayer(ctx context.Context, serverID, username string, duration time.Duration) error {
	if s == nil || s.DB == nil {
		return errors.New("plugin SQLite service 未初始化")
	}
	serverID = strings.TrimSpace(serverID)
	username = strings.TrimSpace(username)
	if serverID == "" || username == "" {
		return errors.New("server_id 和用户名不能为空")
	}
	if duration <= 0 {
		return errors.New("授权时长必须大于零")
	}
	now := s.now()
	until := now.Add(duration)
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var userID int64
	var status string
	err = tx.QueryRowContext(ctx,
		"SELECT id, status FROM users WHERE name_key = ? LIMIT 1",
		strings.ToLower(username)).Scan(&userID, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("用户不存在")
	}
	if err != nil {
		return err
	}
	if status != "active" {
		return errors.New("账号当前不可登录")
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO plugin_online_sessions(server_id,user_id,authorized_until,login_at,updated_at)
		VALUES(?,?,?,NULL,?)
		ON CONFLICT(server_id,user_id) DO UPDATE SET
			authorized_until = excluded.authorized_until,
			updated_at = excluded.updated_at`,
		serverID, userID, until.UnixMilli(), now.UnixMilli())
	if err != nil {
		return err
	}
	return tx.Commit()
}

// Check 验证网页授权并签发短期尝试 ID，不开始在线时长计时。
func (s *SQLiteService) Check(ctx context.Context, serverID, username string) (CheckResult, error) {
	if s == nil || s.DB == nil {
		return CheckResult{}, errors.New("plugin SQLite service 未初始化")
	}
	serverID = strings.TrimSpace(serverID)
	username = strings.TrimSpace(username)
	if serverID == "" || username == "" {
		return CheckResult{Allowed: false, Reason: "not_authorized"}, nil
	}
	nowTime := s.now()
	now := nowTime.UnixMilli()
	// 先通过只读连接校验授权，未授权或禁用账号直接返回，避免无谓抢占写锁。
	var userID int64
	var status string
	err := s.readDB().QueryRowContext(ctx, `
		SELECT u.id, u.status
		FROM users u
		JOIN plugin_online_sessions s ON s.user_id = u.id
		WHERE u.name_key = ? AND s.server_id = ? AND s.authorized_until > ?
		LIMIT 1`, strings.ToLower(username), serverID, now).Scan(&userID, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return CheckResult{Allowed: false, Reason: "not_authorized"}, nil
	}
	if err != nil {
		return CheckResult{}, err
	}
	if status != "active" {
		return CheckResult{Allowed: false, Reason: accountReason(status)}, nil
	}

	secret := make([]byte, 18)
	if _, err := rand.Read(secret); err != nil {
		return CheckResult{}, err
	}
	attemptID := base64.RawURLEncoding.EncodeToString(secret)
	expiresAt := nowTime.Add(LoginAttemptTTL)

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return CheckResult{}, err
	}
	defer tx.Rollback()
	// 全局过期清理由后台 ExpireSessionLeases 统一执行，登录热路径仅定向清理当前玩家未确认的旧尝试。
	if _, err := tx.ExecContext(ctx,
		"DELETE FROM plugin_login_attempts WHERE server_id = ? AND user_id = ? AND confirmed_at IS NULL",
		serverID, userID); err != nil {
		return CheckResult{}, err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO plugin_login_attempts(attempt_id,server_id,user_id,expires_at,confirmed_at,created_at)
		VALUES(?,?,?,?,NULL,?)`, attemptID, serverID, userID, expiresAt.UnixMilli(), now); err != nil {
		return CheckResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return CheckResult{}, err
	}
	return CheckResult{Allowed: true, Reason: "authorized", LoginAttemptID: attemptID, ExpiresAt: expiresAt.UnixMilli()}, nil
}

// Join 消费预登录尝试并在实际入服后才开始计时；同一请求重放是幂等的。
func (s *SQLiteService) Join(ctx context.Context, serverID, username, attemptID string) (JoinResult, error) {
	if s == nil || s.DB == nil {
		return JoinResult{}, errors.New("plugin SQLite service 未初始化")
	}
	serverID = strings.TrimSpace(serverID)
	username = strings.TrimSpace(username)
	attemptID = strings.TrimSpace(attemptID)
	if serverID == "" || username == "" || attemptID == "" {
		return JoinResult{Confirmed: false, Reason: "login_attempt_invalid"}, nil
	}
	nowTime := s.now()
	now := nowTime.UnixMilli()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return JoinResult{}, err
	}
	defer tx.Rollback()
	var userID int64
	var status string
	var expiresAt int64
	var confirmedAt sql.NullInt64
	var authorizedUntil int64
	var previousLoginAt, previousLeaseExpiry sql.NullInt64
	err = tx.QueryRowContext(ctx, `
		SELECT a.user_id,u.status,a.expires_at,a.confirmed_at,s.authorized_until,s.login_at,s.lease_expires_at
		FROM plugin_login_attempts a
		JOIN users u ON u.id = a.user_id
		JOIN plugin_online_sessions s ON s.user_id = u.id AND s.server_id = a.server_id
		WHERE a.attempt_id = ? AND a.server_id = ? AND u.name_key = ?
		LIMIT 1`, attemptID, serverID, strings.ToLower(username)).
		Scan(&userID, &status, &expiresAt, &confirmedAt, &authorizedUntil, &previousLoginAt, &previousLeaseExpiry)
	if errors.Is(err, sql.ErrNoRows) {
		return JoinResult{Confirmed: false, Reason: "login_attempt_invalid"}, nil
	}
	if err != nil {
		return JoinResult{}, err
	}
	if status != "active" {
		return JoinResult{Confirmed: false, Reason: accountReason(status)}, nil
	}
	if expiresAt <= now || authorizedUntil <= now {
		return JoinResult{Confirmed: false, Reason: "login_attempt_invalid"}, nil
	}
	if confirmedAt.Valid {
		if !previousLoginAt.Valid || (previousLeaseExpiry.Valid && previousLeaseExpiry.Int64 <= now) {
			return JoinResult{Confirmed: false, Reason: "login_attempt_invalid"}, nil
		}
		if err := tx.Commit(); err != nil {
			return JoinResult{}, err
		}
		return JoinResult{Confirmed: true, AlreadyOpen: true, Reason: "already_open"}, nil
	}
	if previousLoginAt.Valid {
		endAt := now
		if previousLeaseExpiry.Valid && previousLeaseExpiry.Int64 < endAt {
			endAt = previousLeaseExpiry.Int64
		}
		if endAt > previousLoginAt.Int64 {
			if err := s.accrueOnlineTime(ctx, tx, serverID, userID, previousLoginAt.Int64, endAt); err != nil {
				return JoinResult{}, err
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE plugin_login_attempts SET confirmed_at = ?
		WHERE attempt_id = ? AND confirmed_at IS NULL`, now, attemptID); err != nil {
		return JoinResult{}, err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE plugin_online_sessions
		SET login_at = ?,last_seen_at = ?,lease_expires_at = ?,updated_at = ?
		WHERE server_id = ? AND user_id = ?`, now, now, nowTime.Add(SessionLeaseTTL).UnixMilli(), now, serverID, userID); err != nil {
		return JoinResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return JoinResult{}, err
	}
	return JoinResult{Confirmed: true, AlreadyOpen: false, Reason: "joined"}, nil
}

// Logout 累计到明确退出时间或最近租约边界；无记录与重复退出均安全返回。
func (s *SQLiteService) Logout(ctx context.Context, serverID, username string) (LogoutResult, error) {
	if s == nil || s.DB == nil {
		return LogoutResult{}, errors.New("plugin SQLite service 未初始化")
	}
	serverID = strings.TrimSpace(serverID)
	username = strings.TrimSpace(username)
	if serverID == "" || username == "" {
		return LogoutResult{AlreadyClosed: true}, nil
	}
	now := s.now()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return LogoutResult{}, err
	}
	defer tx.Rollback()
	var userID int64
	var loginAt sql.NullInt64
	var leaseExpiresAt sql.NullInt64
	err = tx.QueryRowContext(ctx, `
		SELECT u.id, s.login_at,s.lease_expires_at
		FROM users u
		JOIN plugin_online_sessions s ON s.user_id = u.id
		WHERE u.name_key = ? AND s.server_id = ?
		LIMIT 1`, strings.ToLower(username), serverID).Scan(&userID, &loginAt, &leaseExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		if err := tx.Commit(); err != nil {
			return LogoutResult{}, err
		}
		return LogoutResult{AlreadyClosed: true}, nil
	}
	if err != nil {
		return LogoutResult{}, err
	}
	wasOnline := loginAt.Valid
	if wasOnline {
		endAt := now.UnixMilli()
		if leaseExpiresAt.Valid && leaseExpiresAt.Int64 < endAt {
			endAt = leaseExpiresAt.Int64
		}
		if endAt > loginAt.Int64 {
			if err := s.accrueOnlineTime(ctx, tx, serverID, userID, loginAt.Int64, endAt); err != nil {
				return LogoutResult{}, err
			}
		}
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM plugin_online_sessions WHERE server_id = ? AND user_id = ?", serverID, userID); err != nil {
		return LogoutResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return LogoutResult{}, err
	}
	return LogoutResult{AlreadyClosed: !wasOnline, AuthorizationClosed: true}, nil
}

// Heartbeat 续租服务器仍确认在线的玩家，并拒绝无效账号或会话。 / Heartbeat renews active sessions and rejects invalid accounts or sessions.
func (s *SQLiteService) Heartbeat(ctx context.Context, serverID string, usernames []string) (HeartbeatResult, error) {
	if s == nil || s.DB == nil {
		return HeartbeatResult{}, errors.New("plugin SQLite service 未初始化")
	}
	serverID = strings.TrimSpace(serverID)
	if serverID == "" {
		return HeartbeatResult{}, errors.New("server_id 不能为空")
	}
	result := HeartbeatResult{RejectedPlayers: []string{}}
	type playerEntry struct {
		name string
		key  string
	}
	ordered := make([]playerEntry, 0, len(usernames))
	seen := make(map[string]struct{}, len(usernames))
	for _, raw := range usernames {
		name := strings.TrimSpace(raw)
		key := strings.ToLower(name)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		ordered = append(ordered, playerEntry{name: name, key: key})
	}
	if len(ordered) == 0 {
		return result, nil
	}

	nowTime := s.now()
	now := nowTime.UnixMilli()
	nextLease := nowTime.Add(SessionLeaseTTL).UnixMilli()

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return HeartbeatResult{}, err
	}
	defer tx.Rollback()

	type sessionRow struct {
		userID         int64
		status         string
		loginAt        sql.NullInt64
		lastSeenAt     sql.NullInt64
		leaseExpiresAt sql.NullInt64
	}
	rowsByKey := make(map[string]sessionRow, len(ordered))
	const batchSize = 200
	for start := 0; start < len(ordered); start += batchSize {
		end := start + batchSize
		if end > len(ordered) {
			end = len(ordered)
		}
		chunk := ordered[start:end]
		placeholders := strings.Repeat("?,", len(chunk))
		placeholders = placeholders[:len(placeholders)-1]
		args := make([]any, 0, len(chunk)+1)
		args = append(args, serverID)
		for _, item := range chunk {
			args = append(args, item.key)
		}
		rows, queryErr := tx.QueryContext(ctx, `
			SELECT u.name_key, u.id, u.status, s.login_at, s.last_seen_at, s.lease_expires_at
			FROM users u JOIN plugin_online_sessions s ON s.user_id = u.id
			WHERE s.server_id = ? AND u.name_key IN (`+placeholders+`)`, args...)
		if queryErr != nil {
			return HeartbeatResult{}, queryErr
		}
		for rows.Next() {
			var key string
			var rec sessionRow
			if scanErr := rows.Scan(&key, &rec.userID, &rec.status, &rec.loginAt, &rec.lastSeenAt, &rec.leaseExpiresAt); scanErr != nil {
				rows.Close()
				return HeartbeatResult{}, scanErr
			}
			rowsByKey[key] = rec
		}
		if rowsErr := rows.Err(); rowsErr != nil {
			rows.Close()
			return HeartbeatResult{}, rowsErr
		}
		rows.Close()
	}

	renewKeepLoginIDs := make([]int64, 0, len(ordered))
	renewResetLoginIDs := make([]int64, 0)
	for _, item := range ordered {
		rec, exists := rowsByKey[item.key]
		if !exists || rec.status != "active" {
			result.RejectedPlayers = append(result.RejectedPlayers, item.name)
			continue
		}
		// 没有历史入服确认的授权记录不能只靠心跳开启计时。
		if !rec.lastSeenAt.Valid || !rec.leaseExpiresAt.Valid {
			continue
		}
		if rec.loginAt.Valid && rec.leaseExpiresAt.Int64 > now {
			renewKeepLoginIDs = append(renewKeepLoginIDs, rec.userID)
			continue
		}
		if rec.loginAt.Valid && rec.leaseExpiresAt.Int64 > rec.loginAt.Int64 {
			if err := s.accrueOnlineTime(ctx, tx, serverID, rec.userID, rec.loginAt.Int64, rec.leaseExpiresAt.Int64); err != nil {
				return HeartbeatResult{}, err
			}
		}
		renewResetLoginIDs = append(renewResetLoginIDs, rec.userID)
	}

	for start := 0; start < len(renewKeepLoginIDs); start += batchSize {
		end := start + batchSize
		if end > len(renewKeepLoginIDs) {
			end = len(renewKeepLoginIDs)
		}
		chunk := renewKeepLoginIDs[start:end]
		placeholders := strings.Repeat("?,", len(chunk))
		placeholders = placeholders[:len(placeholders)-1]
		args := make([]any, 0, len(chunk)+4)
		args = append(args, now, nextLease, now, serverID)
		for _, uid := range chunk {
			args = append(args, uid)
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE plugin_online_sessions
			SET last_seen_at = ?, lease_expires_at = ?, updated_at = ?
			WHERE server_id = ? AND user_id IN (`+placeholders+`)`, args...); err != nil {
			return HeartbeatResult{}, err
		}
	}

	for start := 0; start < len(renewResetLoginIDs); start += batchSize {
		end := start + batchSize
		if end > len(renewResetLoginIDs) {
			end = len(renewResetLoginIDs)
		}
		chunk := renewResetLoginIDs[start:end]
		placeholders := strings.Repeat("?,", len(chunk))
		placeholders = placeholders[:len(placeholders)-1]
		args := make([]any, 0, len(chunk)+5)
		args = append(args, now, now, nextLease, now, serverID)
		for _, uid := range chunk {
			args = append(args, uid)
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE plugin_online_sessions
			SET login_at = ?, last_seen_at = ?, lease_expires_at = ?, updated_at = ?
			WHERE server_id = ? AND user_id IN (`+placeholders+`)`, args...); err != nil {
			return HeartbeatResult{}, err
		}
	}

	if err := tx.Commit(); err != nil {
		return HeartbeatResult{}, err
	}
	return result, nil
}

// ExpireSessionLeases 在超出租约后封闭计时段，保留授权记录供下次心跳恢复。
func (s *SQLiteService) ExpireSessionLeases(ctx context.Context) error {
	if s == nil || s.DB == nil {
		return errors.New("plugin SQLite service 未初始化")
	}
	now := s.now().UnixMilli()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "DELETE FROM plugin_login_attempts WHERE expires_at <= ?", now); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT server_id,user_id,login_at,lease_expires_at
		FROM plugin_online_sessions
		WHERE login_at IS NOT NULL AND lease_expires_at IS NOT NULL AND lease_expires_at <= ?`, now)
	if err != nil {
		return err
	}
	type expiredSession struct {
		serverID string
		userID   int64
		loginAt  int64
		leaseAt  int64
	}
	expired := []expiredSession{}
	for rows.Next() {
		var session expiredSession
		if err := rows.Scan(&session.serverID, &session.userID, &session.loginAt, &session.leaseAt); err != nil {
			rows.Close()
			return err
		}
		expired = append(expired, session)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, session := range expired {
		if session.leaseAt > session.loginAt {
			if err := s.accrueOnlineTime(ctx, tx, session.serverID, session.userID, session.loginAt, session.leaseAt); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE plugin_online_sessions SET login_at = NULL,updated_at = ?
			WHERE server_id = ? AND user_id = ? AND lease_expires_at <= ?`,
			now, session.serverID, session.userID, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *SQLiteService) accrueOnlineTime(ctx context.Context, tx *sql.Tx, serverID string, userID, startAt, endAt int64) error {
	if endAt <= startAt {
		return nil
	}
	delta := endAt - startAt
	lastLogin := time.UnixMilli(endAt).UTC().Add(time.Duration(s.LoginTimezoneOffsetHours) * time.Hour).Format("2006-01-02 15:04:05")
	if _, err := tx.ExecContext(ctx, `
		UPDATE users SET online_time_ms = online_time_ms + ?,last_login = ?,updated_at = ? WHERE id = ?`,
		delta, lastLogin, endAt, userID); err != nil {
		return err
	}
	trimmedServerID := strings.TrimSpace(serverID)
	if trimmedServerID != "" {
		// 仅当目标 server_id 已在 servers 表注册时同步累计分服在线时长，避免未注册节点的旧测试触发外键约束错误。
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO user_server_stats(user_id, server_id, online_time_ms, last_login, updated_at)
			SELECT ?, server_id, ?, ?, ? FROM servers WHERE server_id = ?
			ON CONFLICT(user_id, server_id) DO UPDATE SET
				online_time_ms = online_time_ms + excluded.online_time_ms,
				last_login = excluded.last_login,
				updated_at = excluded.updated_at`,
			userID, delta, lastLogin, endAt, trimmedServerID); err != nil {
			return err
		}
	}
	return nil
}

func accountReason(status string) string {
	if status == "banned" {
		return "account_banned"
	}
	return "account_inactive"
}

// UseCoupon 委托 shop.Service 以单事务幂等消费兑换码，统一网页端与插件端的核销规则。
func (s *SQLiteService) UseCoupon(ctx context.Context, serverID, username, code, requestID string) (CouponResult, error) {
	if s == nil || s.DB == nil {
		return CouponResult{}, errors.New("plugin SQLite service 未初始化")
	}
	svc := s.Shop
	if svc == nil {
		svc = shop.NewService(s.DB, s.ReadDB)
	}
	res, err := svc.RedeemCouponAt(ctx, serverID, username, code, requestID, s.now())
	if err != nil {
		return CouponResult{}, err
	}
	items := make([]CouponReward, 0, len(res.Items))
	for _, item := range res.Items {
		items = append(items, CouponReward{ItemID: item.ItemID, Amount: item.Amount})
	}
	return CouponResult{
		Accepted:   res.Accepted,
		Message:    res.Message,
		Items:      items,
		HTTPStatus: res.HTTPStatus,
	}, nil
}

func (s *SQLiteService) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

var pluginItemIDPattern = regexp.MustCompile(`^[a-z0-9_.-]+(?::[a-z0-9_.-]+)?$`)

type syncedItemCatalogPayload struct {
	Items        []string `json:"items"`
	Source       string   `json:"source"`
	SourceDetail string   `json:"sourceDetail"`
	ServerID     string   `json:"serverId,omitempty"`
	UpdatedAt    string   `json:"updatedAt"`
}

// SyncItemCatalog 将 Minecraft 插件上报的服务端实时物品 ID 列表规范化后持久化到 app_config。
func (s *SQLiteService) SyncItemCatalog(ctx context.Context, serverID, serverVersion string, items []string) (int, error) {
	if s == nil || s.DB == nil {
		return 0, errors.New("plugin SQLite service 未初始化")
	}
	seen := make(map[string]struct{}, len(items))
	normalized := make([]string, 0, len(items))
	for _, raw := range items {
		cleaned := strings.ToLower(strings.TrimSpace(raw))
		cleaned = strings.Join(strings.Fields(cleaned), "_")
		if cleaned == "" || strings.Count(cleaned, ":") > 1 || !pluginItemIDPattern.MatchString(cleaned) {
			continue
		}
		if !strings.Contains(cleaned, ":") {
			cleaned = "minecraft:" + cleaned
		}
		if _, exists := seen[cleaned]; exists {
			continue
		}
		seen[cleaned] = struct{}{}
		normalized = append(normalized, cleaned)
	}
	if len(normalized) == 0 {
		return 0, errors.New("没有有效的物品 ID")
	}
	sort.Strings(normalized)
	detail := strings.TrimSpace(serverVersion)
	if len(detail) > 96 {
		detail = detail[:96]
	}
	if detail == "" {
		detail = strings.TrimSpace(serverID)
	}
	if detail == "" {
		detail = "Minecraft 插件"
	}
	nowTime := s.now().UTC()
	targetServerID := strings.TrimSpace(serverID)
	if targetServerID == "" {
		targetServerID = store.DefaultServerID
	}
	serverStore := store.NewServerStore(s.DB, s.ReadDB)
	serverRegistered := true
	if err := serverStore.UpsertItemCatalog(ctx, store.ServerItemCatalog{
		ServerID:     targetServerID,
		Items:        normalized,
		Source:       "plugin",
		SourceDetail: detail,
		UpdatedAt:    nowTime.UnixMilli(),
	}); errors.Is(err, store.ErrServerNotFound) {
		serverRegistered = false
	} else if err != nil {
		return 0, err
	}
	defaultID, _ := serverStore.DefaultServerID(ctx, store.DefaultServerID)
	if !serverRegistered || defaultID == "" || targetServerID == defaultID || targetServerID == store.DefaultServerID {
		payload, err := json.Marshal(syncedItemCatalogPayload{
			Items:        normalized,
			Source:       "plugin",
			SourceDetail: detail,
			ServerID:     targetServerID,
			UpdatedAt:    nowTime.Format(time.RFC3339),
		})
		if err != nil {
			return 0, err
		}
		cfgStore := store.NewConfigStore(s.DB, s.ReadDB)
		if err := cfgStore.Set(ctx, "minecraftItemsCatalog", string(payload)); err != nil {
			return 0, err
		}
	}
	return len(normalized), nil
}

var _ WhitelistService = (*SQLiteService)(nil)
var _ CouponService = (*SQLiteService)(nil)
var _ ItemCatalogService = (*SQLiteService)(nil)
