package admin

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"

	"gbcserver/source/internal/modules/account"
	"gbcserver/source/internal/store"
)

const (
	// DefaultTOTPEnrollmentTTL 是管理员 TOTP 绑定会话默认有效期。
	DefaultTOTPEnrollmentTTL = 5 * time.Minute
)

var (
	// ErrServiceNotInitialized 表示管理员模块未绑定数据库。
	ErrServiceNotInitialized = errors.New("admin service 未初始化")
)

// TOTPEnrollment 保存管理员双重验证绑定过程中的临时密钥状态。
type TOTPEnrollment struct {
	Secret        string
	CurrentSecret string
	ExpiresAt     time.Time
}

// ConfigSnapshot 是按业务域分组的模块级强类型只读配置快照，
// 避免各业务模块直接解析零散的 app_config 字符串键。
type ConfigSnapshot struct {
	Version   uint64
	LoadedAt  time.Time
	AdminPath string
	Shop      ShopConfigSnapshot
	Mail      MailConfigSnapshot
	Status    StatusConfigSnapshot
	Backup    BackupConfigSnapshot
	Update    UpdateConfigSnapshot
	Security  SecurityConfigSnapshot
}

// ShopConfigSnapshot 描述商城模块运行时开关快照。
type ShopConfigSnapshot struct {
	Enabled           bool
	EnabledConfigured bool
}

// MailConfigSnapshot 描述邮件服务模块运行时开关快照。
type MailConfigSnapshot struct {
	Enabled bool
	Host    string
	Port    int
}

// StatusConfigSnapshot 描述状态监控模块运行时开关快照。
type StatusConfigSnapshot struct {
	MonitorEnabled           bool
	MonitorEnabledConfigured bool
	PortWebhookEnabled       bool
}

// BackupConfigSnapshot 描述自动备份模块运行时快照。
type BackupConfigSnapshot struct {
	Enabled                 bool
	EnabledConfigured       bool
	IntervalHours           int
	IntervalHoursConfigured bool
	KeepCount               int
	KeepCountConfigured     bool
}

// UpdateConfigSnapshot 描述自动更新检测模块运行时快照。
type UpdateConfigSnapshot struct {
	Enabled                 bool
	EnabledConfigured       bool
	IntervalHours           int
	IntervalHoursConfigured bool
}

// SecurityConfigSnapshot 描述安全开关运行时快照。
type SecurityConfigSnapshot struct {
	WebLoginThrottleEnabled  bool
	HideLoginUserEnumeration bool
	AllowLegacyQuerySession  bool
	AllowLegacyGetAPI        bool
	PortWebhookAuthEnabled   bool
}

// Service 封装管理员会话存储、TOTP 临时绑定态与模块级强类型配置快照。
type Service struct {
	db          *sql.DB
	readDB      *sql.DB
	configStore store.ConfigStore
	sessions    *account.SessionStore

	totpMu          sync.Mutex
	totpEnrollments map[string]TOTPEnrollment

	snapshotMu    sync.RWMutex
	snapshotVer   uint64
	snapshotInit  bool
	snapshotCache ConfigSnapshot
}

// NewService 创建管理员领域服务。
func NewService(db, readDB *sql.DB, sessions *account.SessionStore) *Service {
	if readDB == nil {
		readDB = db
	}
	if sessions == nil {
		sessions = account.NewSessionStore()
	}
	return &Service{
		db:              db,
		readDB:          readDB,
		configStore:     store.NewConfigStore(db, readDB),
		sessions:        sessions,
		totpEnrollments: make(map[string]TOTPEnrollment),
	}
}

// Sessions 返回与玩家会话严格隔离的管理员会话存储。
func (s *Service) Sessions() *account.SessionStore {
	if s == nil {
		return nil
	}
	return s.sessions
}

// TOTPEnrollmentTx 提供在持锁临界区内操作 TOTP 绑定草稿的无重入方法，
// 防止并发 begin/confirm/disable/登录校验之间产生状态竞态。
type TOTPEnrollmentTx struct {
	s *Service
}

// Put 写入或刷新绑定草稿，并顺手清理已过期条目。
func (tx *TOTPEnrollmentTx) Put(sessionID string, enrollment TOTPEnrollment, now time.Time) {
	if tx == nil || tx.s == nil || strings.TrimSpace(sessionID) == "" {
		return
	}
	if tx.s.totpEnrollments == nil {
		tx.s.totpEnrollments = make(map[string]TOTPEnrollment)
	}
	for id, item := range tx.s.totpEnrollments {
		if !item.ExpiresAt.After(now) {
			delete(tx.s.totpEnrollments, id)
		}
	}
	tx.s.totpEnrollments[sessionID] = enrollment
}

// Get 读取未过期的绑定草稿；若已过期则顺手删除。
func (tx *TOTPEnrollmentTx) Get(sessionID string, now time.Time) (TOTPEnrollment, bool) {
	if tx == nil || tx.s == nil || strings.TrimSpace(sessionID) == "" {
		return TOTPEnrollment{}, false
	}
	enrollment, ok := tx.s.totpEnrollments[sessionID]
	if !ok {
		return TOTPEnrollment{}, false
	}
	if !enrollment.ExpiresAt.After(now) {
		delete(tx.s.totpEnrollments, sessionID)
		return TOTPEnrollment{}, false
	}
	return enrollment, true
}

// Delete 删除指定管理员会话的绑定草稿。
func (tx *TOTPEnrollmentTx) Delete(sessionID string) {
	if tx == nil || tx.s == nil {
		return
	}
	delete(tx.s.totpEnrollments, sessionID)
}

// Clear 清空全部待确认的 TOTP 绑定草稿。
func (tx *TOTPEnrollmentTx) Clear() {
	if tx == nil || tx.s == nil {
		return
	}
	clear(tx.s.totpEnrollments)
}

// WithTOTPLock 在 TOTP 互斥锁保护下执行临界区，确保绑定/确认/停用与登录校验串行化。
func (s *Service) WithTOTPLock(fn func(tx *TOTPEnrollmentTx)) {
	if fn == nil {
		return
	}
	if s == nil {
		fn(nil)
		return
	}
	s.totpMu.Lock()
	defer s.totpMu.Unlock()
	fn(&TOTPEnrollmentTx{s: s})
}

// ClearTOTPEnrollments 清空全部待确认的 TOTP 绑定草稿。
func (s *Service) ClearTOTPEnrollments() {
	if s == nil {
		return
	}
	s.totpMu.Lock()
	clear(s.totpEnrollments)
	s.totpMu.Unlock()
}

// TOTPEnrollmentCount 返回当前内存中的 TOTP 绑定草稿数。
func (s *Service) TOTPEnrollmentCount() int {
	if s == nil {
		return 0
	}
	s.totpMu.Lock()
	defer s.totpMu.Unlock()
	return len(s.totpEnrollments)
}

// PutTOTPEnrollment 写入或刷新某个管理员会话的 TOTP 绑定草稿。
func (s *Service) PutTOTPEnrollment(sessionID string, enrollment TOTPEnrollment) {
	if s == nil || strings.TrimSpace(sessionID) == "" {
		return
	}
	s.totpMu.Lock()
	if s.totpEnrollments == nil {
		s.totpEnrollments = make(map[string]TOTPEnrollment)
	}
	s.totpEnrollments[sessionID] = enrollment
	s.totpMu.Unlock()
}

// GetTOTPEnrollment 读取未过期的 TOTP 绑定草稿。
func (s *Service) GetTOTPEnrollment(sessionID string, now time.Time) (TOTPEnrollment, bool) {
	if s == nil || strings.TrimSpace(sessionID) == "" {
		return TOTPEnrollment{}, false
	}
	s.totpMu.Lock()
	defer s.totpMu.Unlock()
	enrollment, ok := s.totpEnrollments[sessionID]
	if !ok {
		return TOTPEnrollment{}, false
	}
	if !enrollment.ExpiresAt.After(now) {
		delete(s.totpEnrollments, sessionID)
		return TOTPEnrollment{}, false
	}
	return enrollment, true
}

// DeleteTOTPEnrollment 移除指定管理员会话的 TOTP 绑定草稿。
func (s *Service) DeleteTOTPEnrollment(sessionID string) {
	if s == nil {
		return
	}
	s.totpMu.Lock()
	delete(s.totpEnrollments, sessionID)
	s.totpMu.Unlock()
}

// PruneExpiredEnrollments 清理已过期的 TOTP 临时绑定草稿。
func (s *Service) PruneExpiredEnrollments(now time.Time) int {
	if s == nil {
		return 0
	}
	s.totpMu.Lock()
	defer s.totpMu.Unlock()
	removed := 0
	for key, enrollment := range s.totpEnrollments {
		if !enrollment.ExpiresAt.After(now) {
			delete(s.totpEnrollments, key)
			removed++
		}
	}
	return removed
}

// InvalidateConfigSnapshot 显式失效强类型配置快照缓存。
func (s *Service) InvalidateConfigSnapshot() {
	if s == nil {
		return
	}
	s.snapshotMu.Lock()
	s.snapshotInit = false
	s.snapshotMu.Unlock()
}

// LoadConfigSnapshot 按 ConfigStore.Version() 增量加载强类型模块配置快照。
func (s *Service) LoadConfigSnapshot(ctx context.Context) (ConfigSnapshot, error) {
	if s == nil || s.db == nil {
		return ConfigSnapshot{}, ErrServiceNotInitialized
	}
	ver := s.configStore.Version()
	s.snapshotMu.RLock()
	if s.snapshotInit && s.snapshotVer == ver {
		cached := s.snapshotCache
		s.snapshotMu.RUnlock()
		return cached, nil
	}
	s.snapshotMu.RUnlock()

	values, err := s.configStore.GetAll(ctx)
	if err != nil {
		return ConfigSnapshot{}, err
	}
	shopEnabled, shopEnabledSet := parseBoolConfigured(values["shopEnabled"], true)
	statusEnabled, statusEnabledSet := parseBoolConfigured(values["statusMonitorEnabled"], true)
	backupEnabled, backupEnabledSet := parseBoolConfigured(values["dbBackupEnabled"], true)
	backupInterval, backupIntervalSet := parseIntConfigured(values["dbBackupIntervalHours"], 24, 1, 720)
	backupKeepCount, backupKeepCountSet := parseIntConfigured(values["dbBackupKeepCount"], 7, 1, 365)
	updateEnabled, updateEnabledSet := parseBoolConfigured(values["updateCheckEnabled"], true)
	updateInterval, updateIntervalSet := parseIntConfigured(values["updateCheckIntervalHours"], 12, 1, 168)
	snap := ConfigSnapshot{
		Version:   ver,
		LoadedAt:  time.Now(),
		AdminPath: strings.TrimSpace(values["adminPath"]),
		Shop: ShopConfigSnapshot{
			Enabled:           shopEnabled,
			EnabledConfigured: shopEnabledSet,
		},
		Mail: MailConfigSnapshot{
			Enabled: parseBoolDefault(values["mailEnabled"], false),
			Host:    strings.TrimSpace(values["mailHost"]),
			Port:    parseIntDefault(values["mailPort"], 465),
		},
		Status: StatusConfigSnapshot{
			MonitorEnabled:           statusEnabled,
			MonitorEnabledConfigured: statusEnabledSet,
			PortWebhookEnabled:       parseBoolDefault(values["portWebhookEnabled"], false),
		},
		Backup: BackupConfigSnapshot{
			Enabled:                 backupEnabled,
			EnabledConfigured:       backupEnabledSet,
			IntervalHours:           backupInterval,
			IntervalHoursConfigured: backupIntervalSet,
			KeepCount:               backupKeepCount,
			KeepCountConfigured:     backupKeepCountSet,
		},
		Update: UpdateConfigSnapshot{
			Enabled:                 updateEnabled,
			EnabledConfigured:       updateEnabledSet,
			IntervalHours:           updateInterval,
			IntervalHoursConfigured: updateIntervalSet,
		},
		Security: SecurityConfigSnapshot{
			WebLoginThrottleEnabled:  parseBoolDefault(values["webLoginThrottleEnabled"], true),
			HideLoginUserEnumeration: parseBoolDefault(values["hideLoginUserEnumeration"], true),
			AllowLegacyQuerySession:  parseBoolDefault(values["allowLegacyQuerySession"], false),
			AllowLegacyGetAPI:        parseBoolDefault(values["allowLegacyGetApi"], false),
			PortWebhookAuthEnabled:   parseBoolDefault(values["portWebhookAuthEnabled"], true),
		},
	}

	s.snapshotMu.Lock()
	if !s.snapshotInit || ver >= s.snapshotVer {
		s.snapshotVer = ver
		s.snapshotInit = true
		s.snapshotCache = snap
	}
	s.snapshotMu.Unlock()
	return snap, nil
}

func parseBoolDefault(raw string, fallback bool) bool {
	value, configured := parseBoolConfigured(raw, fallback)
	if configured {
		return value
	}
	return fallback
}

func parseBoolConfigured(raw string, fallback bool) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true, true
	case "0", "false", "no", "off":
		return false, true
	default:
		return fallback, false
	}
}

func parseIntDefault(raw string, fallback int) int {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return fallback
	}
	return n
}

func parseIntConfigured(raw string, fallback, min, max int) (int, bool) {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n < min || n > max {
		return fallback, false
	}
	return n, true
}
