package account

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"gbcserver/source/internal/modules/checkin"
	"gbcserver/source/internal/store"
	"golang.org/x/crypto/bcrypt"
)

var (
	// ErrServiceNotInitialized 表示账户服务未绑定数据库。
	ErrServiceNotInitialized = errors.New("account service 未初始化")
	// ErrUserNotFound 表示用户不存在。
	ErrUserNotFound = errors.New("用户不存在")
	// ErrInvalidPassword 表示密码不匹配。
	ErrInvalidPassword = errors.New("密码错误")
	// ErrUserBanned 表示账号已被封禁。
	ErrUserBanned = errors.New("账号已被封禁")
	// ErrUserInactive 表示账号未激活。
	ErrUserInactive = errors.New("账号未激活")
)

var (
	dummyBcryptOnce sync.Once
	dummyBcryptHash []byte
)

// DummyBcryptCompare 在用户不存在时执行等价耗时的 bcrypt 校验，消除时序枚举侧信道。
func DummyBcryptCompare(password string) {
	dummyBcryptOnce.Do(func() {
		dummyBcryptHash, _ = bcrypt.GenerateFromPassword([]byte("gbc-dummy-timing-guard"), bcrypt.DefaultCost)
	})
	_ = bcrypt.CompareHashAndPassword(dummyBcryptHash, []byte(password))
}

// Options 描述账户服务的初始化参数。
type Options struct {
	WebSessionTTL       time.Duration
	TimezoneOffsetHours int
	DefaultServerID     string
	Sessions            *SessionStore
}

// LoginOptions 描述单次登录的安全策略参数。
type LoginOptions struct {
	HideUserEnumeration bool
	MaxSessionsPerUser  int
}

// LoginResult 描述一次玩家网页登录的结果。
type LoginResult struct {
	SessionID string
	Username  string
}

// ProfileResult 描述玩家资料与跨服在线状态聚合结果。
type ProfileResult struct {
	Username       string
	Points         int64
	JoinDate       string
	OnlineTime     int64
	LastLogin      any
	AvatarPath     any
	ServerStatus   string
	ServerStatuses map[string]string
}

// Service 封装玩家账户认证、会话签发与资料/在线状态聚合逻辑。
type Service struct {
	db                  *sql.DB
	readDB              *sql.DB
	webSessionTTL       time.Duration
	timezoneOffsetHours int
	defaultServerID     string
	sessions            *SessionStore

	nowMu sync.RWMutex
	nowFn func() time.Time
}

// NewService 创建玩家账户领域服务。
func NewService(db, readDB *sql.DB, opts Options) *Service {
	if readDB == nil {
		readDB = db
	}
	ttl := opts.WebSessionTTL
	if ttl <= 0 {
		ttl = time.Hour
	}
	serverID := strings.TrimSpace(opts.DefaultServerID)
	if serverID == "" {
		serverID = "default"
	}
	sessions := opts.Sessions
	if sessions == nil {
		sessions = NewSessionStore()
	}
	return &Service{
		db:                  db,
		readDB:              readDB,
		webSessionTTL:       ttl,
		timezoneOffsetHours: opts.TimezoneOffsetHours,
		defaultServerID:     serverID,
		sessions:            sessions,
	}
}

// Sessions 返回账户服务管理的玩家会话存储。
func (s *Service) Sessions() *SessionStore {
	if s == nil {
		return nil
	}
	return s.sessions
}

// SetNowFunc 注入自定义时钟（主要用于测试），并发安全。
func (s *Service) SetNowFunc(fn func() time.Time) {
	if s == nil {
		return
	}
	s.nowMu.Lock()
	s.nowFn = fn
	s.nowMu.Unlock()
}

func (s *Service) now() time.Time {
	if s != nil {
		s.nowMu.RLock()
		fn := s.nowFn
		s.nowMu.RUnlock()
		if fn != nil {
			return fn()
		}
	}
	return time.Now()
}

func (s *Service) reader() *sql.DB {
	if s.readDB != nil {
		return s.readDB
	}
	return s.db
}

// Login 校验玩家密码与账号状态，签发网页会话并更新 last_login。
func (s *Service) Login(ctx context.Context, username, password string, opts LoginOptions) (LoginResult, error) {
	if s == nil || s.db == nil {
		return LoginResult{}, ErrServiceNotInitialized
	}
	var userID int64
	var canonicalName, passwordHash, status string
	var email string
	err := s.reader().QueryRowContext(ctx, `
		SELECT id,name,password_hash,status,email
		FROM users WHERE name_key = ? LIMIT 1`,
		strings.ToLower(strings.TrimSpace(username))).
		Scan(&userID, &canonicalName, &passwordHash, &status, &email)
	if errors.Is(err, sql.ErrNoRows) {
		if opts.HideUserEnumeration {
			DummyBcryptCompare(password)
		}
		return LoginResult{}, ErrUserNotFound
	}
	if err != nil {
		return LoginResult{}, err
	}
	if bcrypt.CompareHashAndPassword([]byte(passwordHash), []byte(password)) != nil {
		return LoginResult{}, ErrInvalidPassword
	}
	if status == "banned" {
		return LoginResult{}, ErrUserBanned
	}
	if status == "inactive" {
		return LoginResult{}, ErrUserInactive
	}
	var random [32]byte
	if _, err := rand.Read(random[:]); err != nil {
		return LoginResult{}, err
	}
	sessionID := base64.RawURLEncoding.EncodeToString(random[:])
	loginAt := s.now()
	expireAt := loginAt.Add(s.webSessionTTL)
	s.sessions.PutWithLimit(sessionID, canonicalName, expireAt, opts.MaxSessionsPerUser)
	if _, err := s.db.ExecContext(ctx,
		"UPDATE users SET last_login = ?,updated_at = ? WHERE id = ?",
		checkin.LocalTimestamp(loginAt, s.timezoneOffsetHours), loginAt.UnixMilli(), userID); err != nil {
		s.sessions.Delete(sessionID)
		return LoginResult{}, err
	}
	return LoginResult{SessionID: sessionID, Username: canonicalName}, nil
}

// Logout 注销指定玩家会话。
func (s *Service) Logout(sessionID string) {
	if s == nil || s.sessions == nil || strings.TrimSpace(sessionID) == "" {
		return
	}
	s.sessions.Delete(strings.TrimSpace(sessionID))
}

// EnsureActiveUser 校验玩家处于 active 状态；若不存在或非活跃则清理其全部会话。
func (s *Service) EnsureActiveUser(ctx context.Context, username string) (int64, bool, error) {
	if s == nil || s.reader() == nil {
		return 0, false, ErrServiceNotInitialized
	}
	var userID int64
	var status string
	err := s.reader().QueryRowContext(ctx, "SELECT id, status FROM users WHERE name_key = ? LIMIT 1", strings.ToLower(strings.TrimSpace(username))).Scan(&userID, &status)
	if errors.Is(err, sql.ErrNoRows) {
		s.sessions.DeleteUser(username)
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	if status != "active" {
		s.sessions.DeleteUser(username)
		return 0, false, nil
	}
	return userID, true, nil
}

// Profile 聚合玩家基础资料、积分与多服务器在线/授权状态。
func (s *Service) Profile(ctx context.Context, username string) (ProfileResult, error) {
	if s == nil || s.reader() == nil {
		return ProfileResult{}, ErrServiceNotInitialized
	}
	var userID int64
	var joinDate, userStatus string
	var onlineTime, points int64
	var lastLogin sql.NullString
	var avatar sql.NullString
	var online, authorized int
	now := s.now().UnixMilli()
	err := s.reader().QueryRowContext(ctx, `
		SELECT u.id, u.status, u.join_date, u.online_time_ms, u.last_login, u.avatar_filename,
		       COALESCE(sa.points, 0),
		       COALESCE(CASE WHEN pos.lease_expires_at > ? THEN 1 ELSE 0 END, 0),
		       COALESCE(CASE WHEN pos.authorized_until > ? AND (pos.lease_expires_at IS NULL OR pos.lease_expires_at <= ?) THEN 1 ELSE 0 END, 0)
		FROM users u
		LEFT JOIN sign_accounts sa ON sa.user_id = u.id
		LEFT JOIN plugin_online_sessions pos ON pos.user_id = u.id AND pos.server_id = ?
		WHERE u.name_key = ?
		LIMIT 1`, now, now, now, s.defaultServerID, strings.ToLower(strings.TrimSpace(username))).
		Scan(&userID, &userStatus, &joinDate, &onlineTime, &lastLogin, &avatar, &points, &online, &authorized)
	if errors.Is(err, sql.ErrNoRows) {
		s.sessions.DeleteUser(username)
		return ProfileResult{}, ErrUserNotFound
	}
	if err != nil {
		return ProfileResult{}, err
	}
	if userStatus != "active" {
		s.sessions.DeleteUser(username)
		return ProfileResult{}, ErrUserInactive
	}
	serverStatus := "offline"
	if online > 0 {
		serverStatus = "online"
	} else if authorized > 0 {
		serverStatus = "authorized"
	}
	serverStatuses := make(map[string]string)
	if enabledServers, listErr := (store.ServerStore{DB: s.reader()}).List(ctx, true); listErr == nil {
		for _, srv := range enabledServers {
			serverStatuses[srv.ServerID] = "offline"
		}
	}
	if rows, qErr := s.reader().QueryContext(ctx, `
		SELECT server_id,
		       COALESCE(CASE WHEN lease_expires_at > ? THEN 1 ELSE 0 END, 0),
		       COALESCE(CASE WHEN authorized_until > ? AND (lease_expires_at IS NULL OR lease_expires_at <= ?) THEN 1 ELSE 0 END, 0)
		FROM plugin_online_sessions
		WHERE user_id = ?`, now, now, now, userID); qErr == nil {
		for rows.Next() {
			var sid string
			var isOnline, isAuth int
			if rows.Scan(&sid, &isOnline, &isAuth) == nil {
				st := "offline"
				if isOnline > 0 {
					st = "online"
					serverStatus = "online"
				} else if isAuth > 0 {
					st = "authorized"
					if serverStatus != "online" {
						serverStatus = "authorized"
					}
				}
				serverStatuses[sid] = st
			}
		}
		rows.Close()
	}
	var avatarPath any
	if avatar.Valid && avatar.String != "" {
		avatarPath = "/avatars/" + filepath.Base(avatar.String)
	}
	return ProfileResult{
		Username:       username,
		Points:         points,
		JoinDate:       joinDate,
		OnlineTime:     onlineTime,
		LastLogin:      checkin.DisplayLastLogin(lastLogin, s.timezoneOffsetHours),
		AvatarPath:     avatarPath,
		ServerStatus:   serverStatus,
		ServerStatuses: serverStatuses,
	}, nil
}
