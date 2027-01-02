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
	// ErrEmailAlreadyInUse 表示邮箱已被其他账户使用。
	ErrEmailAlreadyInUse = errors.New("邮箱已被其他用户使用")
	// ErrAccountAlreadyExists 表示账户名、邮箱或 UUID 已被使用。
	ErrAccountAlreadyExists = errors.New("用户名、邮箱或 UUID 已被使用")
	// ErrPointsAccountCreate 表示账户已写入但积分账户创建失败。
	ErrPointsAccountCreate = errors.New("创建用户积分账户失败")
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

// RecoveryTarget 描述找回密码流程确认的账户与注册邮箱。
// RecoveryTarget identifies the account and registered email for password recovery.
type RecoveryTarget struct {
	UserID   int64
	Username string
	Email    string
}

// DeletedUser 保存删除账户后清理会话和头像所需的信息。
// DeletedUser holds the information required to clean up sessions and avatars after deletion.
type DeletedUser struct {
	Username       string
	AvatarFilename string
}

// ProfileResult 描述玩家资料与跨服在线状态聚合结果。
type ProfileResult struct {
	Username          string
	Points            int64
	JoinDate          string
	OnlineTime        int64
	LastLogin         any
	AvatarPath        any
	ServerStatus      string
	ServerStatuses    map[string]string
	ServerOnlineTimes map[string]int64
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

// RegisterVerified 创建已完成邮箱验证的待激活账户。
// RegisterVerified creates a pending account after email verification.
func (s *Service) RegisterVerified(ctx context.Context, username, uuid, passwordHash, email, joinDate string) error {
	if s == nil || s.db == nil {
		return ErrServiceNotInitialized
	}
	now := s.now().UnixMilli()
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO users(name,name_key,uuid,password_hash,email,email_key,status,join_date,online_time_ms,created_at,updated_at)
		VALUES(?,?,?,?,?,?, 'inactive', ?,0,?,?)`,
		strings.TrimSpace(username), strings.ToLower(strings.TrimSpace(username)), strings.TrimSpace(uuid), passwordHash,
		strings.TrimSpace(email), strings.ToLower(strings.TrimSpace(email)), joinDate, now, now)
	return err
}

// CreateActiveUser 原子创建已激活账户及其积分账户。
// CreateActiveUser atomically creates an active account and its points account.
func (s *Service) CreateActiveUser(ctx context.Context, username, uuid, passwordHash, email, joinDate string) error {
	if s == nil || s.db == nil {
		return ErrServiceNotInitialized
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	now := s.now().UnixMilli()
	result, err := tx.ExecContext(ctx, `INSERT INTO users
		(name,name_key,uuid,password_hash,email,email_key,status,join_date,online_time_ms,created_at,updated_at)
		VALUES(?,?,?,?,?,?,'active',?,0,?,?)`,
		strings.TrimSpace(username), strings.ToLower(strings.TrimSpace(username)), strings.TrimSpace(uuid), passwordHash,
		strings.TrimSpace(email), strings.ToLower(strings.TrimSpace(email)), joinDate, now, now)
	if err != nil {
		return ErrAccountAlreadyExists
	}
	userID, err := result.LastInsertId()
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		"INSERT INTO sign_accounts(user_id,total_days,consecutive_days,last_sign,points,updated_at) VALUES(?,0,0,NULL,0,?)",
		userID, now); err != nil {
		return ErrPointsAccountCreate
	}
	return tx.Commit()
}

// ChangePassword 校验当前密码与账户状态后保存新密码，并返回规范账户名。
// ChangePassword checks the current password and account state before storing the new password.
func (s *Service) ChangePassword(ctx context.Context, username, currentPassword, newPassword string) (string, error) {
	if s == nil || s.db == nil {
		return "", ErrServiceNotInitialized
	}
	var userID int64
	var canonicalName, passwordHash, status string
	err := s.reader().QueryRowContext(ctx,
		"SELECT id,name,password_hash,status FROM users WHERE name_key=?",
		strings.ToLower(strings.TrimSpace(username))).Scan(&userID, &canonicalName, &passwordHash, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrUserNotFound
	}
	if err != nil {
		return "", err
	}
	if status != "active" {
		return canonicalName, ErrUserInactive
	}
	if bcrypt.CompareHashAndPassword([]byte(passwordHash), []byte(currentPassword)) != nil {
		return canonicalName, ErrInvalidPassword
	}
	newHash, err := bcrypt.GenerateFromPassword([]byte(newPassword), bcrypt.DefaultCost)
	if err != nil {
		return canonicalName, err
	}
	result, err := s.db.ExecContext(ctx,
		"UPDATE users SET password_hash=?,updated_at=? WHERE id=? AND password_hash=? AND status='active'",
		string(newHash), s.now().UnixMilli(), userID, passwordHash)
	if err != nil {
		return canonicalName, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return canonicalName, err
	}
	if affected == 0 {
		return canonicalName, ErrInvalidPassword
	}
	return canonicalName, nil
}

// RecordLogin 更新账户最近登录时间。
// RecordLogin records the account's most recent login time.
func (s *Service) RecordLogin(ctx context.Context, userID int64, at time.Time) error {
	if s == nil || s.db == nil {
		return ErrServiceNotInitialized
	}
	_, err := s.db.ExecContext(ctx,
		"UPDATE users SET last_login=?,updated_at=? WHERE id=?",
		checkin.LocalTimestamp(at, s.timezoneOffsetHours), at.UnixMilli(), userID)
	return err
}

// AvatarFilename 返回账户当前头像文件名。
// AvatarFilename returns the account's current avatar filename.
func (s *Service) AvatarFilename(ctx context.Context, username string) (string, bool, error) {
	if s == nil || s.reader() == nil {
		return "", false, ErrServiceNotInitialized
	}
	var filename sql.NullString
	err := s.reader().QueryRowContext(ctx,
		"SELECT avatar_filename FROM users WHERE name_key=?", strings.ToLower(strings.TrimSpace(username))).Scan(&filename)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if !filename.Valid {
		return "", true, nil
	}
	return filename.String, true, nil
}

// UpdateAvatar 更新账户头像文件名。
// UpdateAvatar updates the account avatar filename.
func (s *Service) UpdateAvatar(ctx context.Context, username, filename string) error {
	if s == nil || s.db == nil {
		return ErrServiceNotInitialized
	}
	result, err := s.db.ExecContext(ctx,
		"UPDATE users SET avatar_filename=?,updated_at=? WHERE name_key=?",
		filename, s.now().UnixMilli(), strings.ToLower(strings.TrimSpace(username)))
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return ErrUserNotFound
	}
	return nil
}

// FindRecoveryTarget 按玩家名读取找回密码所需的账户信息。
// FindRecoveryTarget loads the account details required for password recovery.
func (s *Service) FindRecoveryTarget(ctx context.Context, username string) (RecoveryTarget, error) {
	if s == nil || s.db == nil {
		return RecoveryTarget{}, ErrServiceNotInitialized
	}
	var target RecoveryTarget
	err := s.reader().QueryRowContext(ctx,
		"SELECT id,name,email FROM users WHERE name_key=?", strings.ToLower(strings.TrimSpace(username))).
		Scan(&target.UserID, &target.Username, &target.Email)
	if errors.Is(err, sql.ErrNoRows) {
		return RecoveryTarget{}, ErrUserNotFound
	}
	return target, err
}

// ResetPassword 更新与找回请求绑定的账户密码，并返回是否命中原账户。
// ResetPassword updates the account password bound to a recovery request.
func (s *Service) ResetPassword(ctx context.Context, userID int64, username, email, passwordHash string) (bool, error) {
	if s == nil || s.db == nil {
		return false, ErrServiceNotInitialized
	}
	var result sql.Result
	var err error
	if userID > 0 {
		result, err = s.db.ExecContext(ctx,
			"UPDATE users SET password_hash=?,updated_at=? WHERE id=? AND email_key=?",
			passwordHash, s.now().UnixMilli(), userID, strings.ToLower(strings.TrimSpace(email)))
	} else {
		result, err = s.db.ExecContext(ctx,
			"UPDATE users SET password_hash=?,updated_at=? WHERE name_key=? AND email_key=?",
			passwordHash, s.now().UnixMilli(), strings.ToLower(strings.TrimSpace(username)), strings.ToLower(strings.TrimSpace(email)))
	}
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()
	return affected > 0, err
}

// SetUserStatus 更新账户状态，并返回是否找到该账户。
// SetUserStatus updates an account status and reports whether the account exists.
func (s *Service) SetUserStatus(ctx context.Context, username, status string) (bool, error) {
	if s == nil || s.db == nil {
		return false, ErrServiceNotInitialized
	}
	result, err := s.db.ExecContext(ctx,
		"UPDATE users SET status=?,updated_at=? WHERE name_key=?",
		status, s.now().UnixMilli(), strings.ToLower(strings.TrimSpace(username)))
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()
	return affected > 0, err
}

// DeleteUser 删除账户并返回清理头像与会话所需的信息。
// DeleteUser removes an account and returns the data needed for avatar and session cleanup.
func (s *Service) DeleteUser(ctx context.Context, username string) (DeletedUser, bool, error) {
	if s == nil || s.db == nil {
		return DeletedUser{}, false, ErrServiceNotInitialized
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return DeletedUser{}, false, err
	}
	defer func() { _ = tx.Rollback() }()

	nameKey := strings.ToLower(strings.TrimSpace(username))
	var deleted DeletedUser
	err = tx.QueryRowContext(ctx,
		"SELECT name,avatar_filename FROM users WHERE name_key=?", nameKey).
		Scan(&deleted.Username, &deleted.AvatarFilename)
	if errors.Is(err, sql.ErrNoRows) {
		return DeletedUser{}, false, nil
	}
	if err != nil {
		return DeletedUser{}, false, err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM users WHERE name_key=?", nameKey); err != nil {
		return DeletedUser{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return DeletedUser{}, false, err
	}
	return deleted, true, nil
}

// UpdateEmail 更新账户邮箱，并检查邮箱是否已被其他账户使用。
// UpdateEmail changes an account email after checking that it is not used by another account.
func (s *Service) UpdateEmail(ctx context.Context, username, email string) error {
	if s == nil || s.db == nil {
		return ErrServiceNotInitialized
	}
	nameKey := strings.ToLower(strings.TrimSpace(username))
	cleanEmail := strings.TrimSpace(email)
	emailKey := strings.ToLower(cleanEmail)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var exists int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM users WHERE email_key=? AND name_key<>?", emailKey, nameKey).Scan(&exists); err != nil {
		return err
	}
	if exists > 0 {
		return ErrEmailAlreadyInUse
	}
	result, err := tx.ExecContext(ctx,
		"UPDATE users SET email=?,email_key=?,updated_at=? WHERE name_key=?",
		cleanEmail, emailKey, s.now().UnixMilli(), nameKey)
	if err != nil {
		return err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return ErrUserNotFound
	}
	return tx.Commit()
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
	serverOnlineTimes := make(map[string]int64)
	if rows, qErr := s.reader().QueryContext(ctx, `
		SELECT server_id, online_time_ms
		FROM user_server_stats
		WHERE user_id = ?`, userID); qErr == nil {
		for rows.Next() {
			var sid string
			var ms int64
			if rows.Scan(&sid, &ms) == nil && strings.TrimSpace(sid) != "" {
				serverOnlineTimes[sid] = ms
			}
		}
		rows.Close()
	}
	var avatarPath any
	if avatar.Valid && avatar.String != "" {
		avatarPath = "/avatars/" + filepath.Base(avatar.String)
	}
	return ProfileResult{
		Username:          username,
		Points:            points,
		JoinDate:          joinDate,
		OnlineTime:        onlineTime,
		LastLogin:         checkin.DisplayLastLogin(lastLogin, s.timezoneOffsetHours),
		AvatarPath:        avatarPath,
		ServerStatus:      serverStatus,
		ServerStatuses:    serverStatuses,
		ServerOnlineTimes: serverOnlineTimes,
	}, nil
}
