package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	webLoginFailureWindow       = 10 * time.Minute
	webLoginLockDuration        = 15 * time.Minute
	webLoginMaxFailures         = 8
	webAccountMaxFailures       = 16
	adminLoginFailureWindow     = 10 * time.Minute
	adminLoginLockDuration      = 30 * time.Minute
	adminLoginMaxFailures       = 5
	adminGlobalMaxFailures      = 20
	maxVerificationFailures     = 5
	defaultVerifyCodeTTL        = 10 * time.Minute
	defaultMailSendCooldown     = 60 * time.Second
	defaultMinPasswordLength    = 6
	defaultMaxSessionsPerUser   = 5
	defaultUploadRateLimit      = 6
	maxFailureTrackEntries      = 10000
	maxVerificationTrackEntries = 10000
	adminGlobalFailureKey       = "global:admin"
)

type securityPolicy struct {
	WebLoginThrottleEnabled     bool
	WebLoginMaxFailures         int
	WebLoginFailureWindow       time.Duration
	WebLoginLockDuration        time.Duration
	WebAccountMaxFailures       int
	AdminLoginMaxFailures       int
	AdminLoginFailureWindow     time.Duration
	AdminLoginLockDuration      time.Duration
	AdminGlobalMaxFailures      int
	VerifyMaxFailures           int
	VerifyCodeTTL               time.Duration
	MailSendCooldown            time.Duration
	RateLimitAuthBurst          int
	RateLimitMailBurst          int
	RateLimitUploadBurst        int
	RateLimitWindow             time.Duration
	MinPasswordLength           int
	MaxSessionsPerUser          int
	HideLoginUserEnumeration    bool
	HideVerificationEnumeration bool
	AllowPrivateAlertWebhook    bool
	IPBlacklist                 []netip.Prefix
	IPWhitelist                 []netip.Prefix
}

func isPrivateOrLocalIP(addr netip.Addr) bool {
	if !addr.IsValid() {
		return true
	}
	addr = addr.Unmap()
	if addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() {
		return true
	}
	// CGNAT 100.64.0.0/10
	if addr.Is4() {
		b := addr.As4()
		if b[0] == 100 && b[1] >= 64 && b[1] <= 127 {
			return true
		}
	}
	return false
}

func (s *Server) securityPolicy(ctx context.Context) securityPolicy {
	authBurst := s.Config.AuthRateLimitBurst
	if authBurst <= 0 {
		authBurst = defaultAuthRateLimitBurst
	}
	mailBurst := s.Config.MailRateLimitBurst
	if mailBurst <= 0 {
		mailBurst = defaultMailRateLimitBurst
	}
	rlWindow := s.Config.RateLimitWindow
	if rlWindow <= 0 {
		rlWindow = defaultRateLimitWindow
	}
	pol := securityPolicy{
		WebLoginThrottleEnabled:     true,
		WebLoginMaxFailures:         webLoginMaxFailures,
		WebLoginFailureWindow:       webLoginFailureWindow,
		WebLoginLockDuration:        webLoginLockDuration,
		WebAccountMaxFailures:       webAccountMaxFailures,
		AdminLoginMaxFailures:       adminLoginMaxFailures,
		AdminLoginFailureWindow:     adminLoginFailureWindow,
		AdminLoginLockDuration:      adminLoginLockDuration,
		AdminGlobalMaxFailures:      adminGlobalMaxFailures,
		VerifyMaxFailures:           maxVerificationFailures,
		VerifyCodeTTL:               defaultVerifyCodeTTL,
		MailSendCooldown:            defaultMailSendCooldown,
		RateLimitAuthBurst:          authBurst,
		RateLimitMailBurst:          mailBurst,
		RateLimitUploadBurst:        defaultUploadRateLimit,
		RateLimitWindow:             rlWindow,
		MinPasswordLength:           defaultMinPasswordLength,
		MaxSessionsPerUser:          defaultMaxSessionsPerUser,
		HideLoginUserEnumeration:    true,
		HideVerificationEnumeration: true,
		AllowPrivateAlertWebhook:    false,
	}
	if s.Config.WebLoginThrottleEnabledExplicit {
		pol.WebLoginThrottleEnabled = s.Config.WebLoginThrottleEnabled
	}
	if s.Config.HideLoginUserEnumerationExplicit {
		pol.HideLoginUserEnumeration = s.Config.HideLoginUserEnumeration
	}

	if snapshot, ok := s.runtimeConfigSnapshot(ctx); ok {
		sec := snapshot.Security
		if sec.WebLoginThrottleEnabledConfigured {
			pol.WebLoginThrottleEnabled = sec.WebLoginThrottleEnabled
		}
		if sec.WebLoginMaxFailuresConfigured {
			pol.WebLoginMaxFailures = sec.WebLoginMaxFailures
		}
		if sec.WebLoginFailureWindowSecConfigured {
			pol.WebLoginFailureWindow = time.Duration(sec.WebLoginFailureWindowSec) * time.Second
		}
		if sec.WebLoginLockSecConfigured {
			pol.WebLoginLockDuration = time.Duration(sec.WebLoginLockSec) * time.Second
		}
		if sec.WebAccountMaxFailuresConfigured {
			pol.WebAccountMaxFailures = sec.WebAccountMaxFailures
		}
		if sec.AdminLoginMaxFailuresConfigured {
			pol.AdminLoginMaxFailures = sec.AdminLoginMaxFailures
		}
		if sec.AdminLoginFailureWindowSecConfigured {
			pol.AdminLoginFailureWindow = time.Duration(sec.AdminLoginFailureWindowSec) * time.Second
		}
		if sec.AdminLoginLockSecConfigured {
			pol.AdminLoginLockDuration = time.Duration(sec.AdminLoginLockSec) * time.Second
		}
		if sec.AdminGlobalMaxFailuresConfigured {
			pol.AdminGlobalMaxFailures = sec.AdminGlobalMaxFailures
		}
		if sec.VerifyMaxFailuresConfigured {
			pol.VerifyMaxFailures = sec.VerifyMaxFailures
		}
		if sec.VerifyCodeTTLSecConfigured {
			pol.VerifyCodeTTL = time.Duration(sec.VerifyCodeTTLSec) * time.Second
		}
		if sec.MailSendCooldownSecConfigured {
			pol.MailSendCooldown = time.Duration(sec.MailSendCooldownSec) * time.Second
		}
		if sec.RateLimitAuthBurstConfigured {
			pol.RateLimitAuthBurst = sec.RateLimitAuthBurst
		}
		if sec.RateLimitMailBurstConfigured {
			pol.RateLimitMailBurst = sec.RateLimitMailBurst
		}
		if sec.RateLimitUploadBurstConfigured {
			pol.RateLimitUploadBurst = sec.RateLimitUploadBurst
		}
		if sec.RateLimitWindowSecConfigured {
			pol.RateLimitWindow = time.Duration(sec.RateLimitWindowSec) * time.Second
		}
		if sec.MinPasswordLengthConfigured {
			pol.MinPasswordLength = sec.MinPasswordLength
		}
		if sec.MaxSessionsPerUserConfigured {
			pol.MaxSessionsPerUser = sec.MaxSessionsPerUser
		}
		if sec.HideLoginUserEnumerationConfigured {
			pol.HideLoginUserEnumeration = sec.HideLoginUserEnumeration
		}
		if sec.HideVerificationEnumerationConfigured {
			pol.HideVerificationEnumeration = sec.HideVerificationEnumeration
		}
		if sec.AllowPrivateAlertWebhookConfigured {
			pol.AllowPrivateAlertWebhook = sec.AllowPrivateAlertWebhook
		}
		if len(sec.IPBlacklist) > 0 {
			pol.IPBlacklist = sec.IPBlacklist
		}
		if len(sec.IPWhitelist) > 0 {
			pol.IPWhitelist = sec.IPWhitelist
		}
	}
	return pol
}

func (s *Server) ipAccessStatus(ctx context.Context, ipText string) (whitelisted, blacklisted bool) {
	pol := s.securityPolicy(ctx)
	if len(pol.IPWhitelist) == 0 && len(pol.IPBlacklist) == 0 {
		return false, false
	}
	addr, err := netip.ParseAddr(strings.Trim(strings.TrimSpace(ipText), "[]"))
	if err != nil {
		return false, false
	}
	addr = addr.Unmap()
	if ipMatchesPrefixes(addr, pol.IPWhitelist) {
		return true, false
	}
	if ipMatchesPrefixes(addr, pol.IPBlacklist) {
		return false, true
	}
	return false, false
}

func (s *Server) isBoolConfigEnabled(ctx context.Context, key string, configVal, configExplicit, defaultVal bool) bool {
	if s.DB != nil {
		if raw, exists, err := s.configStore.Get(ctx, key); err == nil && exists && strings.TrimSpace(raw) != "" {
			if parsed, parseErr := strconv.ParseBool(strings.TrimSpace(raw)); parseErr == nil {
				return parsed
			}
		}
	}
	if configExplicit {
		return configVal
	}
	return defaultVal
}

func (s *Server) allowLegacyQuerySession(ctx context.Context) bool {
	if snapshot, ok := s.runtimeConfigSnapshot(ctx); ok && snapshot.Security.AllowLegacyQuerySessionConfigured {
		return snapshot.Security.AllowLegacyQuerySession
	}
	return s.isBoolConfigEnabled(ctx, "allowLegacyQuerySession", s.Config.AllowLegacyQuerySession, s.Config.AllowLegacyQuerySessionExplicit, false)
}

func (s *Server) allowLegacyGetAPI(ctx context.Context) bool {
	if snapshot, ok := s.runtimeConfigSnapshot(ctx); ok && snapshot.Security.AllowLegacyGetAPIConfigured {
		return snapshot.Security.AllowLegacyGetAPI
	}
	return s.isBoolConfigEnabled(ctx, "allowLegacyGetApi", s.Config.AllowLegacyGetAPI, s.Config.AllowLegacyGetAPIExplicit, false)
}

// allowPOSTOrLegacy 统一校验 API 请求方法：v1.0.5 默认仅允许 POST；当 allowLegacyGetApi=true 时兼容旧方法。
func (s *Server) allowPOSTOrLegacy(w http.ResponseWriter, r *http.Request, legacyMethods ...string) bool {
	if r.Method == http.MethodPost {
		return true
	}
	if s.allowLegacyGetAPI(r.Context()) {
		for _, method := range legacyMethods {
			if r.Method == method {
				return true
			}
		}
		allowed := append([]string{http.MethodPost}, legacyMethods...)
		w.Header().Set("Allow", strings.Join(allowed, ", "))
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return false
	}
	w.Header().Set("Allow", http.MethodPost)
	http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	return false
}

func (s *Server) updateCheckEnabled(ctx context.Context) bool {
	if snapshot, ok := s.runtimeConfigSnapshot(ctx); ok && snapshot.Update.EnabledConfigured {
		return snapshot.Update.Enabled
	}
	return s.isBoolConfigEnabled(ctx, "updateCheckEnabled", s.Config.UpdateCheckEnabled, s.Config.UpdateCheckEnabledExplicit, true)
}

func (s *Server) updateCheckInterval(ctx context.Context) time.Duration {
	if snapshot, ok := s.runtimeConfigSnapshot(ctx); ok && snapshot.Update.IntervalHoursConfigured {
		return time.Duration(snapshot.Update.IntervalHours) * time.Hour
	}
	if s.DB != nil {
		if raw, exists, err := s.configStore.Get(ctx, "updateCheckIntervalHours"); err == nil && exists && strings.TrimSpace(raw) != "" {
			if hours, parseErr := strconv.Atoi(strings.TrimSpace(raw)); parseErr == nil && hours >= 1 && hours <= 168 {
				return time.Duration(hours) * time.Hour
			}
		}
	}
	if s.Config.UpdateCheckInterval > 0 {
		return s.Config.UpdateCheckInterval
	}
	return 12 * time.Hour
}

func (s *Server) updateCheckAPIBase(ctx context.Context) string {
	if s.DB != nil {
		if raw, exists, err := s.configStore.Get(ctx, "updateCheckAPIBase"); err == nil && exists {
			return strings.TrimSpace(raw)
		}
	}
	return strings.TrimSpace(s.Config.UpdateCheckAPIBase)
}

func (s *Server) webLoginThrottleEnabled(ctx context.Context) bool {
	return s.isBoolConfigEnabled(ctx, "webLoginThrottleEnabled", s.Config.WebLoginThrottleEnabled, s.Config.WebLoginThrottleEnabledExplicit, true)
}

func (s *Server) hideLoginUserEnumeration(ctx context.Context) bool {
	return s.isBoolConfigEnabled(ctx, "hideLoginUserEnumeration", s.Config.HideLoginUserEnumeration, s.Config.HideLoginUserEnumerationExplicit, true)
}

func (s *Server) strictLocalAdminSetup(_ context.Context) bool {
	if s.Config.StrictLocalAdminSetupExplicit {
		return s.Config.StrictLocalAdminSetup
	}
	return true
}

func (s *Server) portWebhookAuthEnabled(ctx context.Context) bool {
	return s.isBoolConfigEnabled(ctx, "portWebhookAuthEnabled", s.Config.PortWebhookAuthEnabled, s.Config.PortWebhookAuthEnabledExplicit, true)
}

func (s *Server) isHTTPSRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	if r.TLS != nil {
		return true
	}
	trusted := s.trustedProxyPrefixes(r.Context())
	if len(trusted) == 0 {
		return false
	}
	peerText := clientIPFromRequest(r)
	remoteIP, err := netip.ParseAddr(strings.Trim(strings.TrimSpace(peerText), "[]"))
	if err != nil {
		return false
	}
	if !ipMatchesPrefixes(remoteIP.Unmap(), trusted) {
		return false
	}
	proto := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto"))
	if idx := strings.IndexByte(proto, ','); idx >= 0 {
		proto = strings.TrimSpace(proto[:idx])
	}
	return strings.EqualFold(proto, "https")
}

func (s *Server) portWebhookSecret(ctx context.Context) string {
	if s.DB != nil {
		if raw, exists, err := s.configStore.Get(ctx, "portWebhookSecret"); err == nil && exists {
			return strings.TrimSpace(raw)
		}
	}
	return strings.TrimSpace(s.Config.PortWebhookSecret)
}

// ParseCIDRList 解析逗号分隔的 IP 或 CIDR 列表（允许空值表示不限制）。
func ParseCIDRList(raw string) ([]netip.Prefix, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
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
				return nil, fmt.Errorf("无效的 CIDR %q: %w", token, err)
			}
			prefixes = append(prefixes, prefix.Masked())
			continue
		}
		addr, err := netip.ParseAddr(strings.Trim(token, "[]"))
		if err != nil {
			return nil, fmt.Errorf("无效的 IP 地址 %q: %w", token, err)
		}
		addr = addr.Unmap()
		prefixes = append(prefixes, netip.PrefixFrom(addr, addr.BitLen()))
	}
	return prefixes, nil
}

func formatCIDRList(prefixes []netip.Prefix) string {
	if len(prefixes) == 0 {
		return ""
	}
	out := make([]string, 0, len(prefixes))
	for _, p := range prefixes {
		out = append(out, p.String())
	}
	return strings.Join(out, ",")
}

func ipMatchesPrefixes(addr netip.Addr, prefixes []netip.Prefix) bool {
	if !addr.IsValid() || len(prefixes) == 0 {
		return false
	}
	addr = addr.Unmap()
	for _, prefix := range prefixes {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

func (s *Server) trustedProxyPrefixes(ctx context.Context) []netip.Prefix {
	ver := s.configStore.Version()
	s.trustedProxyMu.RLock()
	if s.trustedProxyInit && s.trustedProxyVer == ver {
		cached := s.trustedProxyCache
		s.trustedProxyMu.RUnlock()
		return cached
	}
	s.trustedProxyMu.RUnlock()

	raw := s.Config.TrustedProxies
	if s.DB != nil {
		if configured, exists, err := s.configStore.Get(ctx, "trustedProxies"); err == nil && exists {
			raw = configured
		}
	}
	prefixes, err := ParseCIDRList(raw)
	if err != nil {
		prefixes = nil
	}

	s.trustedProxyMu.Lock()
	s.trustedProxyVer = ver
	s.trustedProxyCache = prefixes
	s.trustedProxyInit = true
	s.trustedProxyMu.Unlock()
	return prefixes
}

// clientIP 解析请求来源 IP：仅当直连 TCP 对端命中 trustedProxies 时，才从 X-Forwarded-For 右侧取首个非可信代理 IP。
func (s *Server) clientIP(r *http.Request) string {
	peerText := clientIPFromRequest(r)
	peerAddr, err := netip.ParseAddr(strings.Trim(peerText, "[]"))
	if err != nil {
		return peerText
	}
	peerAddr = peerAddr.Unmap()
	trusted := s.trustedProxyPrefixes(r.Context())
	if len(trusted) == 0 || !ipMatchesPrefixes(peerAddr, trusted) {
		return peerAddr.String()
	}
	xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For"))
	if xff == "" {
		return peerAddr.String()
	}
	parts := strings.Split(xff, ",")
	for i := len(parts) - 1; i >= 0; i-- {
		candidateText := strings.TrimSpace(parts[i])
		if host, _, splitErr := net.SplitHostPort(candidateText); splitErr == nil {
			candidateText = host
		}
		candidateText = strings.Trim(candidateText, "[]")
		candidate, parseErr := netip.ParseAddr(candidateText)
		if parseErr != nil {
			return peerAddr.String()
		}
		candidate = candidate.Unmap()
		if !ipMatchesPrefixes(candidate, trusted) {
			return candidate.String()
		}
	}
	return peerAddr.String()
}

func (s *Server) ensureActiveWebUser(ctx context.Context, username string) (int64, bool, error) {
	if s == nil || s.account == nil {
		return 0, false, nil
	}
	return s.account.EnsureActiveUser(ctx, username)
}

func pruneFailureMapLocked(entries map[string]adminFailure, now time.Time, window time.Duration, maxEntries int) {
	if len(entries) < maxEntries {
		return
	}
	for k, v := range entries {
		if !v.lockUntil.After(now) && now.Sub(v.windowAt) > window {
			delete(entries, k)
		}
	}
	if len(entries) < maxEntries {
		return
	}
	// 仍超过上限时驱逐未锁定条目，防止分布式爆破导致内存无限增长。
	for k, v := range entries {
		if !v.lockUntil.After(now) {
			delete(entries, k)
			if len(entries) < maxEntries {
				return
			}
		}
	}
	for k := range entries {
		delete(entries, k)
		if len(entries) < maxEntries {
			return
		}
	}
}

func (s *Server) recordWebLoginFailureWithLimits(key string, now time.Time, maxFailures int, window, lockDuration time.Duration) time.Duration {
	if maxFailures <= 0 {
		return 0
	}
	s.webFailureMu.Lock()
	defer s.webFailureMu.Unlock()
	if _, exists := s.webLoginFailures[key]; !exists {
		pruneFailureMapLocked(s.webLoginFailures, now, window, maxFailureTrackEntries)
	}
	failure := s.webLoginFailures[key]
	if now.Sub(failure.windowAt) > window {
		failure = adminFailure{windowAt: now}
	}
	failure.count++
	if failure.count >= maxFailures {
		failure.lockUntil = now.Add(lockDuration)
		s.webLoginFailures[key] = failure
		return lockDuration
	}
	s.webLoginFailures[key] = failure
	return 0
}

func (s *Server) webLoginRetryAfterForRequest(ip, username string, now time.Time) time.Duration {
	userKey := strings.ToLower(strings.TrimSpace(username))
	ipKey := ip + ":" + userKey
	acctKey := "acct:" + userKey
	s.webFailureMu.Lock()
	defer s.webFailureMu.Unlock()
	var maxRetry time.Duration
	for _, k := range []string{ipKey, acctKey} {
		if failure, ok := s.webLoginFailures[k]; ok && failure.lockUntil.After(now) {
			if rem := failure.lockUntil.Sub(now); rem > maxRetry {
				maxRetry = rem
			}
		}
	}
	return maxRetry
}

func (s *Server) recordWebLoginFailureForRequest(ip, username string, now time.Time, pol securityPolicy) time.Duration {
	userKey := strings.ToLower(strings.TrimSpace(username))
	ipKey := ip + ":" + userKey
	blocked := s.recordWebLoginFailureWithLimits(ipKey, now, pol.WebLoginMaxFailures, pol.WebLoginFailureWindow, pol.WebLoginLockDuration)
	if pol.WebAccountMaxFailures > 0 && userKey != "" {
		acctBlocked := s.recordWebLoginFailureWithLimits("acct:"+userKey, now, pol.WebAccountMaxFailures, pol.WebLoginFailureWindow, pol.WebLoginLockDuration)
		if acctBlocked > blocked {
			blocked = acctBlocked
		}
	}
	return blocked
}

func (s *Server) clearWebLoginFailuresForRequest(ip, username string) {
	userKey := strings.ToLower(strings.TrimSpace(username))
	s.webFailureMu.Lock()
	defer s.webFailureMu.Unlock()
	delete(s.webLoginFailures, ip+":"+userKey)
	delete(s.webLoginFailures, "acct:"+userKey)
}

func isWhitelistedAdminIP(ip string, pol securityPolicy) bool {
	if len(pol.IPWhitelist) == 0 {
		return false
	}
	addr, err := netip.ParseAddr(strings.TrimSpace(ip))
	if err != nil {
		return false
	}
	return ipMatchesPrefixes(addr.Unmap(), pol.IPWhitelist)
}

func (s *Server) adminRetryAfterWithPolicy(ip string, now time.Time, pol securityPolicy) time.Duration {
	s.failureMu.Lock()
	defer s.failureMu.Unlock()
	var maxRetry time.Duration
	keys := []string{ip}
	if pol.AdminGlobalMaxFailures > 0 && !isWhitelistedAdminIP(ip, pol) {
		keys = append(keys, adminGlobalFailureKey)
	}
	for _, k := range keys {
		if failure, ok := s.adminFailures[k]; ok && failure.lockUntil.After(now) {
			if rem := failure.lockUntil.Sub(now); rem > maxRetry {
				maxRetry = rem
			}
		}
	}
	return maxRetry
}

func (s *Server) recordAdminFailureWithPolicy(ip string, now time.Time, pol securityPolicy) time.Duration {
	s.failureMu.Lock()
	defer s.failureMu.Unlock()
	recordOne := func(key string, maxFail int) time.Duration {
		if maxFail <= 0 {
			return 0
		}
		if _, exists := s.adminFailures[key]; !exists {
			pruneFailureMapLocked(s.adminFailures, now, pol.AdminLoginFailureWindow, maxFailureTrackEntries)
		}
		failure := s.adminFailures[key]
		if now.Sub(failure.windowAt) > pol.AdminLoginFailureWindow {
			failure = adminFailure{windowAt: now}
		}
		failure.count++
		if failure.count >= maxFail {
			failure.lockUntil = now.Add(pol.AdminLoginLockDuration)
			s.adminFailures[key] = failure
			return pol.AdminLoginLockDuration
		}
		s.adminFailures[key] = failure
		return 0
	}
	blocked := recordOne(ip, pol.AdminLoginMaxFailures)
	if pol.AdminGlobalMaxFailures > 0 && !isWhitelistedAdminIP(ip, pol) {
		globalBlocked := recordOne(adminGlobalFailureKey, pol.AdminGlobalMaxFailures)
		if globalBlocked > blocked {
			blocked = globalBlocked
		}
	}
	return blocked
}

// AdminLockoutResetAtConfigKey 记录 CLI 变更管理员安全入口/账号/密码时写入的解锁时间戳（毫秒）。
const AdminLockoutResetAtConfigKey = "adminLockoutResetAt"

func (s *Server) readAdminLockoutResetAt(ctx context.Context) int64 {
	if s.DB == nil {
		return 0
	}
	raw, ok, err := s.configStore.Get(ctx, AdminLockoutResetAtConfigKey)
	if err != nil || !ok {
		return 0
	}
	parsed, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || parsed <= 0 {
		return 0
	}
	return parsed
}

func (s *Server) syncAdminLockoutReset(ctx context.Context) {
	resetAt := s.readAdminLockoutResetAt(ctx)
	if resetAt <= 0 {
		return
	}
	s.failureMu.Lock()
	if resetAt > s.lastAdminLockoutResetAt {
		s.adminFailures = make(map[string]adminFailure)
		s.lastAdminLockoutResetAt = resetAt
	}
	s.failureMu.Unlock()
}

// ClearAllAdminFailures 立即清除全部管理员登录爆破计数与锁定记录（含按 IP 与全局锁定），返回清除条数。
func (s *Server) ClearAllAdminFailures() int {
	resetAt := s.readAdminLockoutResetAt(context.Background())
	s.failureMu.Lock()
	cleared := len(s.adminFailures)
	s.adminFailures = make(map[string]adminFailure)
	if resetAt > s.lastAdminLockoutResetAt {
		s.lastAdminLockoutResetAt = resetAt
	}
	s.failureMu.Unlock()
	return cleared
}

func (s *Server) clearAdminFailuresAll(ip string) {
	s.failureMu.Lock()
	defer s.failureMu.Unlock()
	delete(s.adminFailures, ip)
	delete(s.adminFailures, adminGlobalFailureKey)
}

type lockoutEntryView struct {
	Scope            string `json:"scope"`
	Key              string `json:"key"`
	Count            int    `json:"count"`
	RemainingSeconds int    `json:"remainingSeconds"`
	LockUntil        string `json:"lockUntil"`
}

func (s *Server) handleAdminSecurityLockouts(w http.ResponseWriter, r *http.Request) {
	if !s.allowPOSTOrLegacy(w, r, http.MethodGet) {
		return
	}
	if _, ok := s.authenticateAdminRequest(w, r, adminScopeConfig); !ok {
		return
	}
	s.syncAdminLockoutReset(r.Context())
	var payload struct {
		Action string `json:"action"`
		Scope  string `json:"scope"`
		Key    string `json:"key"`
	}
	if r.Method == http.MethodPost && r.Body != nil {
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 16*1024)).Decode(&payload)
	}
	action := strings.ToLower(strings.TrimSpace(payload.Action))
	if action == "unlock" {
		scope := strings.ToLower(strings.TrimSpace(payload.Scope))
		key := strings.TrimSpace(payload.Key)
		unlocked := 0
		switch scope {
		case "web":
			s.webFailureMu.Lock()
			if key != "" {
				if _, ok := s.webLoginFailures[key]; ok {
					delete(s.webLoginFailures, key)
					unlocked = 1
				}
			} else {
				unlocked = len(s.webLoginFailures)
				s.webLoginFailures = make(map[string]adminFailure)
			}
			s.webFailureMu.Unlock()
		case "admin":
			s.failureMu.Lock()
			if key != "" {
				if _, ok := s.adminFailures[key]; ok {
					delete(s.adminFailures, key)
					unlocked = 1
				}
			} else {
				unlocked = len(s.adminFailures)
				s.adminFailures = make(map[string]adminFailure)
			}
			s.failureMu.Unlock()
		default:
			s.webFailureMu.Lock()
			unlocked += len(s.webLoginFailures)
			s.webLoginFailures = make(map[string]adminFailure)
			s.webFailureMu.Unlock()
			s.failureMu.Lock()
			unlocked += len(s.adminFailures)
			s.adminFailures = make(map[string]adminFailure)
			s.failureMu.Unlock()
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"success":  true,
			"unlocked": unlocked,
			"lockouts": s.listActiveLockouts(time.Now()),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success":  true,
		"lockouts": s.listActiveLockouts(time.Now()),
	})
}

func (s *Server) listActiveLockouts(now time.Time) []lockoutEntryView {
	items := make([]lockoutEntryView, 0)
	s.webFailureMu.Lock()
	for k, v := range s.webLoginFailures {
		if v.lockUntil.After(now) {
			items = append(items, lockoutEntryView{
				Scope:            "web",
				Key:              k,
				Count:            v.count,
				RemainingSeconds: int(math.Ceil(v.lockUntil.Sub(now).Seconds())),
				LockUntil:        v.lockUntil.UTC().Format(time.RFC3339),
			})
		}
	}
	s.webFailureMu.Unlock()

	s.failureMu.Lock()
	for k, v := range s.adminFailures {
		if v.lockUntil.After(now) {
			items = append(items, lockoutEntryView{
				Scope:            "admin",
				Key:              k,
				Count:            v.count,
				RemainingSeconds: int(math.Ceil(v.lockUntil.Sub(now).Seconds())),
				LockUntil:        v.lockUntil.UTC().Format(time.RFC3339),
			})
		}
	}
	s.failureMu.Unlock()

	sort.Slice(items, func(i, j int) bool {
		if items[i].RemainingSeconds != items[j].RemainingSeconds {
			return items[i].RemainingSeconds > items[j].RemainingSeconds
		}
		return items[i].Key < items[j].Key
	})
	return items
}
