package checkin

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultLeaderboardCacheTTL 是排行榜响应默认缓存时长。
	DefaultLeaderboardCacheTTL = 20 * time.Second
)

var (
	// ErrServiceNotInitialized 表示签到服务未正确绑定数据库连接。
	ErrServiceNotInitialized = errors.New("checkin service 未初始化")
	// ErrUserNotFound 表示目标玩家不存在。
	ErrUserNotFound = errors.New("用户不存在")
	// ErrUserInactive 表示目标玩家未激活或已被封禁。
	ErrUserInactive = errors.New("账号不可用")
)

type leaderboardCacheEntry struct {
	Payload   []byte
	ExpiresAt time.Time
}

type leaderboardFlightCall struct {
	done    chan struct{}
	payload []byte
	err     error
}

// SignInResult 描述一次玩家签到事务的结果。
type SignInResult struct {
	AlreadySigned bool
	PointsAwarded int64
	TotalPoints   int64
	State         map[string]any
}

// Service 封装签到、连续签到积分计算与排行榜缓存/Singleflight 逻辑。
// 它是 sign_accounts 与 sign_history 写入的唯一业务归属模块。
type Service struct {
	db                  *sql.DB
	readDB              *sql.DB
	timezoneOffsetHours int
	leaderboardTTL      time.Duration

	nowMu sync.RWMutex
	nowFn func() time.Time

	leaderboardMu      sync.Mutex
	leaderboardGen     uint64
	leaderboardCache   map[string]leaderboardCacheEntry
	leaderboardFlights map[string]*leaderboardFlightCall
}

// NewService 创建签到与排行榜领域服务。
func NewService(db, readDB *sql.DB, timezoneOffsetHours int) *Service {
	if readDB == nil {
		readDB = db
	}
	return &Service{
		db:                  db,
		readDB:              readDB,
		timezoneOffsetHours: timezoneOffsetHours,
		leaderboardTTL:      DefaultLeaderboardCacheTTL,
		leaderboardCache:    make(map[string]leaderboardCacheEntry),
		leaderboardFlights:  make(map[string]*leaderboardFlightCall),
	}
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

// TimezoneOffsetHours 返回签到业务日使用的时区偏移（小时）。
func (s *Service) TimezoneOffsetHours() int {
	if s == nil {
		return 8
	}
	return s.timezoneOffsetHours
}

// LocalDate 按指定时区偏移格式化业务日期（YYYY-MM-DD）。
func LocalDate(value time.Time, offsetHours int) string {
	return value.UTC().Add(time.Duration(offsetHours) * time.Hour).Format("2006-01-02")
}

// LocalTimestamp 按指定时区偏移格式化展示时间（YYYY-MM-DD HH:MM:SS）。
func LocalTimestamp(value time.Time, offsetHours int) string {
	return value.UTC().Add(time.Duration(offsetHours) * time.Hour).Format("2006-01-02 15:04:05")
}

// DisplayLastLogin 将数据库中的 last_login 字段转换为展示格式。
func DisplayLastLogin(value sql.NullString, offsetHours int) any {
	if !value.Valid || strings.TrimSpace(value.String) == "" {
		return nil
	}
	if parsed, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(value.String)); err == nil {
		return LocalTimestamp(parsed, offsetHours)
	}
	return value.String
}

// CalculateReward 根据连续签到天数计算本次奖励积分：基础 10 分 + min(streak, 7) * 5 分。
func CalculateReward(streak int64) int64 {
	if streak < 1 {
		streak = 1
	}
	bonusDays := streak
	if bonusDays > 7 {
		bonusDays = 7
	}
	return 10 + bonusDays*5
}

// SignIn 在单事务内原子完成玩家每日签到、连续天数计算、积分累加与防重复校验。
func (s *Service) SignIn(ctx context.Context, username string) (SignInResult, error) {
	if s == nil || s.db == nil {
		return SignInResult{}, ErrServiceNotInitialized
	}
	now := s.now()
	date := LocalDate(now, s.timezoneOffsetHours)
	yesterday := LocalDate(now.Add(-24*time.Hour), s.timezoneOffsetHours)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return SignInResult{}, err
	}
	defer tx.Rollback()

	var userID int64
	var userStatus string
	err = tx.QueryRowContext(ctx, "SELECT id, status FROM users WHERE name_key = ?", strings.ToLower(strings.TrimSpace(username))).Scan(&userID, &userStatus)
	if errors.Is(err, sql.ErrNoRows) {
		return SignInResult{}, ErrUserNotFound
	}
	if err != nil {
		return SignInResult{}, err
	}
	if userStatus != "active" {
		return SignInResult{}, ErrUserInactive
	}

	var totalDays, consecutiveDays, points int64
	var lastSign sql.NullString
	err = tx.QueryRowContext(ctx, `
		SELECT total_days,consecutive_days,last_sign,points
		FROM sign_accounts WHERE user_id = ?`, userID).Scan(&totalDays, &consecutiveDays, &lastSign, &points)
	if errors.Is(err, sql.ErrNoRows) {
		totalDays, consecutiveDays, points = 0, 0, 0
	} else if err != nil {
		return SignInResult{}, err
	}

	var existing int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM sign_history WHERE user_id = ? AND sign_date = ?", userID, date).Scan(&existing); err != nil {
		return SignInResult{}, err
	}
	if existing > 0 {
		if err := tx.Commit(); err != nil {
			return SignInResult{}, err
		}
		state, err := s.State(ctx, userID, date)
		if err != nil {
			return SignInResult{}, err
		}
		return SignInResult{
			AlreadySigned: true,
			TotalPoints:   points,
			State:         state,
		}, nil
	}

	streak := int64(1)
	if lastSign.Valid && lastSign.String == yesterday {
		streak = consecutiveDays + 1
	}
	awarded := CalculateReward(streak)
	totalDays++
	points += awarded

	_, err = tx.ExecContext(ctx, `
		INSERT INTO sign_accounts(user_id,total_days,consecutive_days,last_sign,points,updated_at)
		VALUES(?,?,?,?,?,?)
		ON CONFLICT(user_id) DO UPDATE SET total_days=excluded.total_days,
		consecutive_days=excluded.consecutive_days,last_sign=excluded.last_sign,
		points=excluded.points,updated_at=excluded.updated_at`,
		userID, totalDays, streak, date, points, now.UnixMilli())
	if err == nil {
		_, err = tx.ExecContext(ctx, "INSERT INTO sign_history(user_id,sign_date,signed_at) VALUES(?,?,?)", userID, date, now.UnixMilli())
	}
	if err != nil {
		return SignInResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return SignInResult{}, err
	}

	s.InvalidateLeaderboardCache()
	state, err := s.State(ctx, userID, date)
	if err != nil {
		return SignInResult{}, err
	}
	return SignInResult{
		AlreadySigned: false,
		PointsAwarded: awarded,
		TotalPoints:   points,
		State:         state,
	}, nil
}

// State 查询指定用户的签到状态与完整历史日期集合。
func (s *Service) State(ctx context.Context, userID int64, today string) (map[string]any, error) {
	if s == nil || s.reader() == nil {
		return nil, ErrServiceNotInitialized
	}
	if strings.TrimSpace(today) == "" {
		today = LocalDate(s.now(), s.timezoneOffsetHours)
	}
	var totalDays, consecutiveDays, points int64
	var lastSign sql.NullString
	err := s.reader().QueryRowContext(ctx, "SELECT total_days,consecutive_days,last_sign,points FROM sign_accounts WHERE user_id = ?", userID).Scan(&totalDays, &consecutiveDays, &lastSign, &points)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	history := make(map[string]bool)
	rows, err := s.reader().QueryContext(ctx, "SELECT sign_date FROM sign_history WHERE user_id = ? ORDER BY sign_date", userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var date string
		if err := rows.Scan(&date); err != nil {
			return nil, err
		}
		history[date] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	last := ""
	if lastSign.Valid {
		last = lastSign.String
	}
	return map[string]any{
		"today":               today,
		"timezoneOffsetHours": s.timezoneOffsetHours,
		"signHistory":         history,
		"consecutiveDays":     consecutiveDays,
		"totalDays":           totalDays,
		"points":              points,
		"lastSign":            last,
	}, nil
}

// InvalidateLeaderboardCache 递增代际号并清空排行榜响应缓存。
func (s *Service) InvalidateLeaderboardCache() {
	if s == nil {
		return
	}
	s.leaderboardMu.Lock()
	s.leaderboardGen++
	if s.leaderboardCache != nil {
		clear(s.leaderboardCache)
	}
	s.leaderboardMu.Unlock()
}

// PruneExpiredCache 清理已过期的排行榜缓存条目，供后台清理循环调用。
func (s *Service) PruneExpiredCache(now time.Time) int {
	if s == nil {
		return 0
	}
	s.leaderboardMu.Lock()
	defer s.leaderboardMu.Unlock()
	removed := 0
	for key, entry := range s.leaderboardCache {
		if !now.Before(entry.ExpiresAt) {
			delete(s.leaderboardCache, key)
			removed++
		}
	}
	return removed
}

// LeaderboardCacheLen 返回当前内存中的排行榜缓存条目数（用于可观测性与测试）。
func (s *Service) LeaderboardCacheLen() int {
	if s == nil {
		return 0
	}
	s.leaderboardMu.Lock()
	defer s.leaderboardMu.Unlock()
	return len(s.leaderboardCache)
}

// LeaderboardJSON 返回带 TTL 缓存与并发 Singleflight 合并的排行榜 JSON 字节。
func (s *Service) LeaderboardJSON(ctx context.Context) ([]byte, error) {
	if s == nil || s.reader() == nil {
		return nil, ErrServiceNotInitialized
	}
	const cacheKey = "default"
	now := s.now()

	s.leaderboardMu.Lock()
	if entry, ok := s.leaderboardCache[cacheKey]; ok && now.Before(entry.ExpiresAt) {
		payload := entry.Payload
		s.leaderboardMu.Unlock()
		return payload, nil
	}
	if flight, ok := s.leaderboardFlights[cacheKey]; ok {
		s.leaderboardMu.Unlock()
		select {
		case <-flight.done:
			return flight.payload, flight.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	gen := s.leaderboardGen
	flight := &leaderboardFlightCall{done: make(chan struct{})}
	if s.leaderboardFlights == nil {
		s.leaderboardFlights = make(map[string]*leaderboardFlightCall)
	}
	s.leaderboardFlights[cacheKey] = flight
	s.leaderboardMu.Unlock()

	queryCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	payload, err := s.queryLeaderboardPayload(queryCtx)
	flight.payload = payload
	flight.err = err

	ttl := s.leaderboardTTL
	if ttl <= 0 {
		ttl = DefaultLeaderboardCacheTTL
	}
	s.leaderboardMu.Lock()
	if err == nil && s.leaderboardGen == gen {
		if s.leaderboardCache == nil {
			s.leaderboardCache = make(map[string]leaderboardCacheEntry)
		}
		s.leaderboardCache[cacheKey] = leaderboardCacheEntry{
			Payload:   payload,
			ExpiresAt: s.now().Add(ttl),
		}
	}
	delete(s.leaderboardFlights, cacheKey)
	close(flight.done)
	s.leaderboardMu.Unlock()

	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return payload, err
}

func (s *Service) queryLeaderboardPayload(ctx context.Context) ([]byte, error) {
	rows, err := s.reader().QueryContext(ctx, `
		SELECT u.name,u.avatar_filename,u.online_time_ms,u.last_login,
		COALESCE(a.consecutive_days,0),COALESCE(a.points,0)
		FROM users u LEFT JOIN sign_accounts a ON a.user_id=u.id
		WHERE u.status='active'
		ORDER BY COALESCE(a.points,0) DESC,u.online_time_ms DESC,u.name COLLATE NOCASE ASC
		LIMIT 100`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type leaderboardPlayer struct {
		Name            string `json:"name"`
		Avatar          any    `json:"avatar"`
		OnlineTime      int64  `json:"onlineTime"`
		LastLogin       any    `json:"lastLogin"`
		ConsecutiveDays int64  `json:"consecutiveDays"`
		Points          int64  `json:"points"`
	}
	type leaderboardResponse struct {
		Success bool                `json:"success"`
		Players []leaderboardPlayer `json:"players"`
	}

	players := make([]leaderboardPlayer, 0, 32)
	for rows.Next() {
		var name string
		var avatar, lastLogin sql.NullString
		var onlineTime, consecutiveDays, points int64
		if err := rows.Scan(&name, &avatar, &onlineTime, &lastLogin, &consecutiveDays, &points); err != nil {
			return nil, err
		}
		var avatarURL any
		if avatar.Valid {
			avatarURL = "/avatars/" + filepath.Base(avatar.String)
		}
		players = append(players, leaderboardPlayer{
			Name:            name,
			Avatar:          avatarURL,
			OnlineTime:      onlineTime,
			LastLogin:       DisplayLastLogin(lastLogin, s.timezoneOffsetHours),
			ConsecutiveDays: consecutiveDays,
			Points:          points,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return json.Marshal(leaderboardResponse{Success: true, Players: players})
}
