package httpapi

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"
)

const (
	webLoginFailureWindow   = 10 * time.Minute
	webLoginLockDuration    = 15 * time.Minute
	webLoginMaxFailures     = 8
	maxVerificationFailures = 5
	maxFailureTrackEntries  = 10000
)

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
	return s.isBoolConfigEnabled(ctx, "allowLegacyQuerySession", s.Config.AllowLegacyQuerySession, s.Config.AllowLegacyQuerySessionExplicit, true)
}

func (s *Server) allowLegacyGetAPI(ctx context.Context) bool {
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
	return s.isBoolConfigEnabled(ctx, "updateCheckEnabled", s.Config.UpdateCheckEnabled, s.Config.UpdateCheckEnabledExplicit, true)
}

func (s *Server) updateCheckInterval(ctx context.Context) time.Duration {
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

func (s *Server) strictLocalAdminSetup(ctx context.Context) bool {
	return s.isBoolConfigEnabled(ctx, "strictLocalAdminSetup", s.Config.StrictLocalAdminSetup, s.Config.StrictLocalAdminSetupExplicit, true)
}

func (s *Server) portWebhookAuthEnabled(ctx context.Context) bool {
	return s.isBoolConfigEnabled(ctx, "portWebhookAuthEnabled", s.Config.PortWebhookAuthEnabled, s.Config.PortWebhookAuthEnabledExplicit, false)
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
	var userID int64
	var status string
	err := s.readDB().QueryRowContext(ctx, "SELECT id, status FROM users WHERE name_key = ? LIMIT 1", strings.ToLower(strings.TrimSpace(username))).Scan(&userID, &status)
	if errors.Is(err, sql.ErrNoRows) {
		s.sessions.DeleteUser(username)
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	if status != "active" {
		s.sessions.DeleteUser(username)
		return userID, false, nil
	}
	return userID, true, nil
}

func (s *Server) webLoginRetryAfter(key string, now time.Time) time.Duration {
	s.webFailureMu.Lock()
	defer s.webFailureMu.Unlock()
	failure := s.webLoginFailures[key]
	if failure.lockUntil.After(now) {
		return failure.lockUntil.Sub(now)
	}
	return 0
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

func (s *Server) recordWebLoginFailure(key string, now time.Time) time.Duration {
	s.webFailureMu.Lock()
	defer s.webFailureMu.Unlock()
	if _, exists := s.webLoginFailures[key]; !exists {
		pruneFailureMapLocked(s.webLoginFailures, now, webLoginFailureWindow, maxFailureTrackEntries)
	}
	failure := s.webLoginFailures[key]
	if now.Sub(failure.windowAt) > webLoginFailureWindow {
		failure = adminFailure{windowAt: now}
	}
	failure.count++
	if failure.count >= webLoginMaxFailures {
		failure.lockUntil = now.Add(webLoginLockDuration)
		s.webLoginFailures[key] = failure
		return webLoginLockDuration
	}
	s.webLoginFailures[key] = failure
	return 0
}

func (s *Server) clearWebLoginFailures(key string) {
	s.webFailureMu.Lock()
	defer s.webFailureMu.Unlock()
	delete(s.webLoginFailures, key)
}
