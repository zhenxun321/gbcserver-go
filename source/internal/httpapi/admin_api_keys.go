package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"gbcserver/source/internal/plugin"
	"gbcserver/source/internal/store"
)

// adminAuthResult 描述管理员接口认证结果（区分网页管理员会话与第三方 API 密钥）。
type adminAuthResult struct {
	OK        bool
	IsAPIKey  bool
	SessionID string
	Key       *store.AdminAPIKeyRecord
}

const (
	adminScopeUsers   = store.AdminScopeUsers
	adminScopeShop    = store.AdminScopeShop
	adminScopeCoupons = store.AdminScopeCoupons
	adminScopeServers = store.AdminScopeServers
	adminScopeConfig  = store.AdminScopeConfig
	adminScopeBackups = store.AdminScopeBackups
)

// adminAPIKeyBlockedConfigKeys 定义禁止通过第三方 API 密钥修改的超高危配置项。
var adminAPIKeyBlockedConfigKeys = map[string]struct{}{
	"adminUsername":           {},
	"adminPassword":           {},
	"adminPasswordHash":       {},
	"totpSecret":              {},
	"adminTOTPSecret":         {},
	"adminPath":               {},
	"adminApiKeyEnabled":      {},
	"adminApiKeyRequireHTTPS": {},
	"updateCheckAPIBase":      {},
}

func (s *Server) adminAPIKeyStore() store.AdminAPIKeyStore {
	return store.NewAdminAPIKeyStore(s.DB, s.readDB())
}

func (s *Server) initAdminAPIKeyThrottle() {
	s.adminAPIKeyThrottle = plugin.NewAuthFailureThrottle(func() plugin.AuthFailurePolicy {
		return plugin.AuthFailurePolicy{
			MaxFailures:  10,
			Window:       10 * time.Minute,
			LockDuration: 15 * time.Minute,
		}
	})
}

func (s *Server) adminAPIKeyEnabled(ctx context.Context) bool {
	if s.configStore.DB == nil {
		return false
	}
	raw, exists, err := s.configStore.Get(ctx, "adminApiKeyEnabled")
	if err != nil || !exists {
		return false
	}
	parsed, err := strconv.ParseBool(strings.TrimSpace(raw))
	return err == nil && parsed
}

func (s *Server) adminAPIKeyRequireHTTPS(ctx context.Context) bool {
	if s.configStore.DB == nil {
		return true
	}
	raw, exists, err := s.configStore.Get(ctx, "adminApiKeyRequireHTTPS")
	if err != nil || !exists || strings.TrimSpace(raw) == "" {
		return true
	}
	parsed, err := strconv.ParseBool(strings.TrimSpace(raw))
	if err != nil {
		return true
	}
	return parsed
}

func extractAdminAPIKey(r *http.Request) string {
	if r == nil {
		return ""
	}
	if key := strings.TrimSpace(r.Header.Get("X-Admin-API-Key")); key != "" {
		return key
	}
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(auth) > 7 && strings.EqualFold(auth[:7], "Bearer ") {
		return strings.TrimSpace(auth[7:])
	}
	return ""
}

func hasForbiddenAPIKeyQuery(r *http.Request) bool {
	if r == nil || r.URL == nil {
		return false
	}
	q := r.URL.Query()
	return q.Has("apiKey") || q.Has("api_key") || q.Has("adminApiKey")
}

func isLoopbackClientIP(rawIP string) bool {
	trimmed := strings.TrimSpace(rawIP)
	if trimmed == "" {
		return false
	}
	addr, err := netip.ParseAddr(trimmed)
	if err != nil {
		return false
	}
	return addr.Unmap().IsLoopback()
}

func ipMatchesAllowedCIDRs(rawIP, rawCIDRs string) bool {
	if strings.TrimSpace(rawCIDRs) == "" {
		return true
	}
	prefixes, err := ParseCIDRList(rawCIDRs)
	if err != nil || len(prefixes) == 0 {
		return false
	}
	addr, err := netip.ParseAddr(strings.TrimSpace(rawIP))
	if err != nil {
		return false
	}
	unmapped := addr.Unmap()
	for _, p := range prefixes {
		if p.Contains(unmapped) {
			return true
		}
	}
	return false
}

// authenticateAdminRequest 校验管理员权限：优先验证 X-Admin-Session，其次验证第三方管理员 API 密钥（含开关、HTTPS、防爆破、CIDR 与 Scope 校验）。
// 当 requiredScope 为空字符串时，表示该接口为超高危接口，强制禁止使用第三方 API 密钥调用。
func (s *Server) authenticateAdminRequest(w http.ResponseWriter, r *http.Request, requiredScope string) (adminAuthResult, bool) {
	if hasForbiddenAPIKeyQuery(r) {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"success": false,
			"error":   "query_auth_forbidden",
			"message": "禁止通过 URL 查询参数传递管理员 API 密钥，请改用 Authorization: Bearer 或 X-Admin-API-Key 请求头",
		})
		return adminAuthResult{}, false
	}
	sessionID := strings.TrimSpace(r.Header.Get("X-Admin-Session"))
	if sessionID != "" {
		if _, ok := s.adminSessions.Get(sessionID); ok {
			return adminAuthResult{OK: true, IsAPIKey: false, SessionID: sessionID}, true
		}
	}
	rawKey := extractAdminAPIKey(r)
	if rawKey == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"success": false, "message": "管理员会话无效"})
		return adminAuthResult{}, false
	}
	res, status, msg := s.verifyAdminAPIKey(r, rawKey, requiredScope)
	if !res.OK {
		writeJSON(w, status, map[string]any{"success": false, "message": msg})
		return adminAuthResult{}, false
	}
	return res, true
}

// verifyAdminAPIKey 仅验证第三方管理员 API 密钥本身，返回结果与失败时的 HTTP 状态码和提示语。
func (s *Server) verifyAdminAPIKey(r *http.Request, rawKey, requiredScope string) (adminAuthResult, int, string) {
	if strings.TrimSpace(requiredScope) == "" {
		return adminAuthResult{}, http.StatusForbidden, "该高危管理接口禁止使用第三方 API 密钥调用，请使用管理员网页会话"
	}
	if !s.adminAPIKeyEnabled(r.Context()) {
		return adminAuthResult{}, http.StatusForbidden, "第三方管理员 API 密钥调用未启用"
	}
	clientIP := s.clientIP(r)
	if s.adminAPIKeyRequireHTTPS(r.Context()) && !isLoopbackClientIP(clientIP) && !s.isHTTPSRequest(r) {
		return adminAuthResult{}, http.StatusForbidden, "非本机调用第三方管理员 API 必须使用 HTTPS"
	}
	now := time.Now()
	if s.adminAPIKeyThrottle != nil {
		if locked, _ := s.adminAPIKeyThrottle.CheckLocked(clientIP); locked {
			return adminAuthResult{}, http.StatusTooManyRequests, "管理员 API 密钥认证失败次数过多，请稍后再试"
		}
	}
	rec, err := s.adminAPIKeyStore().Authenticate(r.Context(), rawKey, now)
	if err != nil {
		if s.adminAPIKeyThrottle != nil {
			s.adminAPIKeyThrottle.RecordFailure(clientIP)
		}
		switch {
		case errors.Is(err, store.ErrAdminAPIKeyRevoked):
			return adminAuthResult{}, http.StatusUnauthorized, "管理员 API 密钥已撤销"
		case errors.Is(err, store.ErrAdminAPIKeyExpired):
			return adminAuthResult{}, http.StatusUnauthorized, "管理员 API 密钥已过期"
		default:
			return adminAuthResult{}, http.StatusUnauthorized, "管理员 API 密钥无效"
		}
	}
	if s.adminAPIKeyThrottle != nil {
		s.adminAPIKeyThrottle.Reset(clientIP)
	}
	if !ipMatchesAllowedCIDRs(clientIP, rec.AllowedCIDRs) {
		return adminAuthResult{}, http.StatusForbidden, "当前来源 IP 不在该 API 密钥允许的白名单网段内"
	}
	if !rec.HasScope(requiredScope) {
		return adminAuthResult{}, http.StatusForbidden, "该 API 密钥缺少所需权限: " + requiredScope
	}
	s.adminAPIKeyStore().TouchUsage(r.Context(), rec.KeyID, clientIP, now)
	return adminAuthResult{OK: true, IsAPIKey: true, Key: rec}, http.StatusOK, ""
}

// requireWebAdminSessionOnly 强制仅允许网页管理员会话调用超高危接口，若传入第三方 API 密钥则明确返回 403。
func (s *Server) requireWebAdminSessionOnly(w http.ResponseWriter, r *http.Request) (string, bool) {
	if hasForbiddenAPIKeyQuery(r) {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"success": false,
			"error":   "query_auth_forbidden",
			"message": "禁止通过 URL 查询参数传递管理员 API 密钥",
		})
		return "", false
	}
	sessionID := strings.TrimSpace(r.Header.Get("X-Admin-Session"))
	if sessionID != "" {
		if _, ok := s.adminSessions.Get(sessionID); ok {
			return sessionID, true
		}
	}
	if extractAdminAPIKey(r) != "" {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"success": false,
			"message": "该高危管理接口禁止使用第三方 API 密钥调用，请使用管理员网页会话",
		})
		return "", false
	}
	writeJSON(w, http.StatusUnauthorized, map[string]any{"success": false, "message": "管理员会话无效"})
	return "", false
}

func parseOptionalExpiryMillis(raw string) (*int64, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	if ms, err := strconv.ParseInt(trimmed, 10, 64); err == nil {
		if ms <= 0 {
			return nil, nil
		}
		if ms <= time.Now().UnixMilli() {
			return nil, errors.New("过期时间必须晚于当前时间")
		}
		return &ms, nil
	}
	if parsed, err := time.Parse(time.RFC3339, trimmed); err == nil {
		if !parsed.After(time.Now()) {
			return nil, errors.New("过期时间必须晚于当前时间")
		}
		ms := parsed.UnixMilli()
		return &ms, nil
	}
	if parsed, err := time.ParseInLocation("2006-01-02T15:04", trimmed, time.Local); err == nil {
		if !parsed.After(time.Now()) {
			return nil, errors.New("过期时间必须晚于当前时间")
		}
		ms := parsed.UnixMilli()
		return &ms, nil
	}
	return nil, errors.New("expiresAt 须为有效的 RFC3339 时间或毫秒时间戳")
}

// handleAdminAPIKeys 管理第三方管理员 API 密钥（仅限网页管理员会话调用）。
func (s *Server) handleAdminAPIKeys(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.allowPOSTOrLegacy(w, r, http.MethodGet) {
		return
	}
	if _, ok := s.requireWebAdminSessionOnly(w, r); !ok {
		return
	}

	keyStore := s.adminAPIKeyStore()
	writeList := func() {
		items, err := keyStore.List(r.Context())
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "读取管理员 API 密钥列表失败"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"success":         true,
			"enabled":         s.adminAPIKeyEnabled(r.Context()),
			"requireHttps":    s.adminAPIKeyRequireHTTPS(r.Context()),
			"availableScopes": store.AllAdminAPIScopes(),
			"keys":            items,
		})
	}
	if r.Method == http.MethodGet {
		writeList()
		return
	}

	rawBody, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16*1024))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "请求格式无效"})
		return
	}
	trimmed := strings.TrimSpace(string(rawBody))
	if trimmed == "" || trimmed == "{}" {
		writeList()
		return
	}
	var input struct {
		Action       string   `json:"action"`
		Name         string   `json:"name"`
		Scopes       []string `json:"scopes"`
		AllowedCIDRs string   `json:"allowedCidrs"`
		ExpiresAt    string   `json:"expiresAt"`
		KeyID        string   `json:"keyId"`
	}
	if err := json.Unmarshal([]byte(trimmed), &input); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "请求格式无效"})
		return
	}
	action := strings.ToLower(strings.TrimSpace(input.Action))
	if action == "list" || (action == "" && strings.TrimSpace(input.Name) == "" && strings.TrimSpace(input.KeyID) == "") {
		writeList()
		return
	}
	switch action {
	case "revoke":
		keyID := strings.TrimSpace(input.KeyID)
		if keyID == "" || strings.Contains(keyID, "/") {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "密钥 ID 无效"})
			return
		}
		revoked, err := keyStore.Revoke(r.Context(), keyID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "撤销管理员 API 密钥失败"})
			return
		}
		if !revoked {
			writeJSON(w, http.StatusNotFound, map[string]any{"success": false, "message": "管理员 API 密钥不存在"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "keyId": keyID, "message": "管理员 API 密钥已撤销"})
		return

	case "", "issue", "create":
		normalizedCIDRs := ""
		if strings.TrimSpace(input.AllowedCIDRs) != "" {
			prefixes, cidrErr := ParseCIDRList(input.AllowedCIDRs)
			if cidrErr != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "allowedCidrs 无效: " + cidrErr.Error()})
				return
			}
			normalizedCIDRs = formatCIDRList(prefixes)
		}
		expiresAt, expErr := parseOptionalExpiryMillis(input.ExpiresAt)
		if expErr != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": expErr.Error()})
			return
		}
		rec, plaintext, err := keyStore.Issue(r.Context(), input.Name, input.Scopes, normalizedCIDRs, expiresAt)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": err.Error()})
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{
			"success": true,
			"key":     rec,
			"apiKey":  plaintext,
			"message": "管理员 API 密钥已签发，请立即复制保存（明文仅展示一次）",
		})
		return

	default:
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "不支持的密钥操作"})
	}
}

// handleAdminAPIKeyItem 按路径撤销指定第三方管理员 API 密钥（仅限网页管理员会话调用）。
func (s *Server) handleAdminAPIKeyItem(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.allowPOSTOrLegacy(w, r, http.MethodDelete) {
		return
	}
	if _, ok := s.requireWebAdminSessionOnly(w, r); !ok {
		return
	}
	keyID := strings.TrimSpace(strings.TrimPrefix(r.URL.Path, "/api/admin/api-keys/"))
	if keyID == "" || strings.Contains(keyID, "/") {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "密钥 ID 无效"})
		return
	}
	revoked, err := s.adminAPIKeyStore().Revoke(r.Context(), keyID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "撤销管理员 API 密钥失败"})
		return
	}
	if !revoked {
		writeJSON(w, http.StatusNotFound, map[string]any{"success": false, "message": "管理员 API 密钥不存在"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "keyId": keyID, "message": "管理员 API 密钥已撤销"})
}
