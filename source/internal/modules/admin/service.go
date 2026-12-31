package admin

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/netip"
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

// SecurityConfigSnapshot 描述安全开关与完整防爆破/限流/IP 访问控制运行时快照。
type SecurityConfigSnapshot struct {
	WebLoginThrottleEnabled               bool
	WebLoginThrottleEnabledConfigured     bool
	WebLoginMaxFailures                   int
	WebLoginMaxFailuresConfigured         bool
	WebLoginFailureWindowSec              int
	WebLoginFailureWindowSecConfigured    bool
	WebLoginLockSec                       int
	WebLoginLockSecConfigured             bool
	WebAccountMaxFailures                 int
	WebAccountMaxFailuresConfigured       bool
	AdminLoginMaxFailures                 int
	AdminLoginMaxFailuresConfigured       bool
	AdminLoginFailureWindowSec            int
	AdminLoginFailureWindowSecConfigured  bool
	AdminLoginLockSec                     int
	AdminLoginLockSecConfigured           bool
	AdminGlobalMaxFailures                int
	AdminGlobalMaxFailuresConfigured      bool
	VerifyMaxFailures                     int
	VerifyMaxFailuresConfigured           bool
	VerifyCodeTTLSec                      int
	VerifyCodeTTLSecConfigured            bool
	MailSendCooldownSec                   int
	MailSendCooldownSecConfigured         bool
	RateLimitAuthBurst                    int
	RateLimitAuthBurstConfigured          bool
	RateLimitMailBurst                    int
	RateLimitMailBurstConfigured          bool
	RateLimitUploadBurst                  int
	RateLimitUploadBurstConfigured        bool
	RateLimitWindowSec                    int
	RateLimitWindowSecConfigured          bool
	MinPasswordLength                     int
	MinPasswordLengthConfigured           bool
	MaxSessionsPerUser                    int
	MaxSessionsPerUserConfigured          bool
	HideLoginUserEnumeration              bool
	HideLoginUserEnumerationConfigured    bool
	HideVerificationEnumeration           bool
	HideVerificationEnumerationConfigured bool
	AllowPrivateAlertWebhook              bool
	AllowPrivateAlertWebhookConfigured    bool
	AllowLegacyQuerySession               bool
	AllowLegacyQuerySessionConfigured     bool
	AllowLegacyGetAPI                     bool
	AllowLegacyGetAPIConfigured           bool
	PortWebhookAuthEnabled                bool
	PortWebhookAuthEnabledConfigured      bool
	IPBlacklist                           []netip.Prefix
	IPWhitelist                           []netip.Prefix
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

// ConsumeTOTPCounter 通过 SQLite 唯一键原子消费 TOTP 时间步以防重放，并清理早于上一个时间窗口的历史键。
func (s *Service) ConsumeTOTPCounter(ctx context.Context, secretHashHex string, counter uint64, now time.Time) bool {
	if s == nil || s.db == nil || strings.TrimSpace(secretHashHex) == "" {
		return false
	}
	prefix := fmt.Sprintf("adminTOTPUsed:%s:", secretHashHex)
	key := fmt.Sprintf("%s%d", prefix, counter)
	result, err := s.db.ExecContext(ctx,
		`INSERT INTO app_config(key,value,updated_at) VALUES(?,?,?) ON CONFLICT(key) DO NOTHING`,
		key, "1", now.UnixMilli())
	if err != nil {
		return false
	}
	rows, err := result.RowsAffected()
	if err != nil || rows != 1 {
		return false
	}
	_, _ = s.db.ExecContext(ctx,
		`DELETE FROM app_config WHERE key LIKE ? AND CAST(SUBSTR(key, ?) AS INTEGER) < ?`,
		prefix+"%", len(prefix)+1, now.Unix()/30-1)
	return true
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
	webLoginThrottle, webLoginThrottleSet := parseBoolConfigured(values["webLoginThrottleEnabled"], true)
	webLoginMaxFail, webLoginMaxFailSet := parseIntConfigured(values["webLoginMaxFailures"], 8, 1, 100)
	webLoginWinSec, webLoginWinSecSet := parseIntConfigured(values["webLoginFailureWindowSec"], 600, 30, 86400)
	webLoginLockSec, webLoginLockSecSet := parseIntConfigured(values["webLoginLockSec"], 900, 30, 86400)
	webAccountMaxFail, webAccountMaxFailSet := parseIntConfigured(values["webAccountMaxFailures"], 16, 0, 500)
	adminLoginMaxFail, adminLoginMaxFailSet := parseIntConfigured(values["adminLoginMaxFailures"], 5, 1, 100)
	adminLoginWinSec, adminLoginWinSecSet := parseIntConfigured(values["adminLoginFailureWindowSec"], 600, 30, 86400)
	adminLoginLockSec, adminLoginLockSecSet := parseIntConfigured(values["adminLoginLockSec"], 1800, 30, 86400)
	adminGlobalMaxFail, adminGlobalMaxFailSet := parseIntConfigured(values["adminGlobalMaxFailures"], 20, 0, 500)
	verifyMaxFail, verifyMaxFailSet := parseIntConfigured(values["verifyMaxFailures"], 5, 1, 50)
	verifyTTLSec, verifyTTLSecSet := parseIntConfigured(values["verifyCodeTTLSec"], 600, 60, 3600)
	mailCooldownSec, mailCooldownSecSet := parseIntConfigured(values["mailSendCooldownSec"], 60, 0, 3600)
	rlAuthBurst, rlAuthBurstSet := parseIntConfigured(values["rateLimitAuthBurst"], 20, 1, 1000)
	rlMailBurst, rlMailBurstSet := parseIntConfigured(values["rateLimitMailBurst"], 10, 1, 1000)
	rlUploadBurst, rlUploadBurstSet := parseIntConfigured(values["rateLimitUploadBurst"], 6, 1, 1000)
	rlWindowSec, rlWindowSecSet := parseIntConfigured(values["rateLimitWindowSec"], 60, 10, 3600)
	minPwdLen, minPwdLenSet := parseIntConfigured(values["minPasswordLength"], 6, 4, 72)
	maxSessPerUser, maxSessPerUserSet := parseIntConfigured(values["maxSessionsPerUser"], 5, 1, 100)
	hideLoginEnum, hideLoginEnumSet := parseBoolConfigured(values["hideLoginUserEnumeration"], true)
	hideVerifyEnum, hideVerifyEnumSet := parseBoolConfigured(values["hideVerificationEnumeration"], true)
	allowPrivateWebhook, allowPrivateWebhookSet := parseBoolConfigured(values["allowPrivateAlertWebhook"], false)
	allowLegacyQuery, allowLegacyQuerySet := parseBoolConfigured(values["allowLegacyQuerySession"], false)
	allowLegacyGet, allowLegacyGetSet := parseBoolConfigured(values["allowLegacyGetApi"], false)
	portWebhookAuth, portWebhookAuthSet := parseBoolConfigured(values["portWebhookAuthEnabled"], true)
	ipBlacklist := parseCIDRListBestEffort(values["ipBlacklist"])
	ipWhitelist := parseCIDRListBestEffort(values["ipWhitelist"])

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
			WebLoginThrottleEnabled:               webLoginThrottle,
			WebLoginThrottleEnabledConfigured:     webLoginThrottleSet,
			WebLoginMaxFailures:                   webLoginMaxFail,
			WebLoginMaxFailuresConfigured:         webLoginMaxFailSet,
			WebLoginFailureWindowSec:              webLoginWinSec,
			WebLoginFailureWindowSecConfigured:    webLoginWinSecSet,
			WebLoginLockSec:                       webLoginLockSec,
			WebLoginLockSecConfigured:             webLoginLockSecSet,
			WebAccountMaxFailures:                 webAccountMaxFail,
			WebAccountMaxFailuresConfigured:       webAccountMaxFailSet,
			AdminLoginMaxFailures:                 adminLoginMaxFail,
			AdminLoginMaxFailuresConfigured:       adminLoginMaxFailSet,
			AdminLoginFailureWindowSec:            adminLoginWinSec,
			AdminLoginFailureWindowSecConfigured:  adminLoginWinSecSet,
			AdminLoginLockSec:                     adminLoginLockSec,
			AdminLoginLockSecConfigured:           adminLoginLockSecSet,
			AdminGlobalMaxFailures:                adminGlobalMaxFail,
			AdminGlobalMaxFailuresConfigured:      adminGlobalMaxFailSet,
			VerifyMaxFailures:                     verifyMaxFail,
			VerifyMaxFailuresConfigured:           verifyMaxFailSet,
			VerifyCodeTTLSec:                      verifyTTLSec,
			VerifyCodeTTLSecConfigured:            verifyTTLSecSet,
			MailSendCooldownSec:                   mailCooldownSec,
			MailSendCooldownSecConfigured:         mailCooldownSecSet,
			RateLimitAuthBurst:                    rlAuthBurst,
			RateLimitAuthBurstConfigured:          rlAuthBurstSet,
			RateLimitMailBurst:                    rlMailBurst,
			RateLimitMailBurstConfigured:          rlMailBurstSet,
			RateLimitUploadBurst:                  rlUploadBurst,
			RateLimitUploadBurstConfigured:        rlUploadBurstSet,
			RateLimitWindowSec:                    rlWindowSec,
			RateLimitWindowSecConfigured:          rlWindowSecSet,
			MinPasswordLength:                     minPwdLen,
			MinPasswordLengthConfigured:           minPwdLenSet,
			MaxSessionsPerUser:                    maxSessPerUser,
			MaxSessionsPerUserConfigured:          maxSessPerUserSet,
			HideLoginUserEnumeration:              hideLoginEnum,
			HideLoginUserEnumerationConfigured:    hideLoginEnumSet,
			HideVerificationEnumeration:           hideVerifyEnum,
			HideVerificationEnumerationConfigured: hideVerifyEnumSet,
			AllowPrivateAlertWebhook:              allowPrivateWebhook,
			AllowPrivateAlertWebhookConfigured:    allowPrivateWebhookSet,
			AllowLegacyQuerySession:               allowLegacyQuery,
			AllowLegacyQuerySessionConfigured:     allowLegacyQuerySet,
			AllowLegacyGetAPI:                     allowLegacyGet,
			AllowLegacyGetAPIConfigured:           allowLegacyGetSet,
			PortWebhookAuthEnabled:                portWebhookAuth,
			PortWebhookAuthEnabledConfigured:      portWebhookAuthSet,
			IPBlacklist:                           ipBlacklist,
			IPWhitelist:                           ipWhitelist,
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

func parseCIDRListBestEffort(raw string) []netip.Prefix {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	parts := strings.Split(trimmed, ",")
	prefixes := make([]netip.Prefix, 0, len(parts))
	for _, part := range parts {
		token := strings.TrimSpace(part)
		if token == "" {
			continue
		}
		if strings.Contains(token, "/") {
			prefix, err := netip.ParsePrefix(token)
			if err != nil {
				return nil
			}
			prefixes = append(prefixes, prefix.Masked())
			continue
		}
		addr, err := netip.ParseAddr(strings.Trim(token, "[]"))
		if err != nil {
			return nil
		}
		addr = addr.Unmap()
		prefixes = append(prefixes, netip.PrefixFrom(addr, addr.BitLen()))
	}
	return prefixes
}
