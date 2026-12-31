package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"gbcserver/source/internal/logging"
	"gbcserver/source/internal/plugin"
	"golang.org/x/crypto/bcrypt"
)

// 管理员页面可以修改的配置键。密码哈希、控制通道和数据库连接信息永不开放给页面。
var adminEditableConfigKeys = map[string]struct{}{
	"httpPort": {}, "httpsPort": {}, "httpListenHost": {}, "httpRedirectHTTPS": {}, "httpsRedirectHost": {},
	"adminPath": {}, "adminUsername": {},
	"whitelistListen": {}, "couponListen": {}, "pluginAllowedCIDRs": {},
	"pluginPublicAccessEnabled": {}, "pluginPublicPath": {}, "pluginPublicRequireHTTPS": {},
	"pluginAuthMaxFailures": {}, "pluginAuthFailureWindowSec": {}, "pluginAuthLockSec": {},
	"adminApiKeyEnabled": {}, "adminApiKeyRequireHTTPS": {},
	"bodyLimitBytes": {}, "serverID": {}, "shopEnabled": {},
	"announcementEnabled": {}, "announcementTitle": {}, "announcementContent": {}, "announcementLevel": {}, "announcementStartAt": {}, "announcementEndAt": {},
	"portWebhookEnabled": {}, "webhookPath": {}, "portWebhookAuthEnabled": {}, "portWebhookSecret": {},
	"allowLegacyQuerySession": {}, "allowLegacyGetApi": {}, "webLoginThrottleEnabled": {}, "hideLoginUserEnumeration": {},
	"trustedProxies":      {},
	"webLoginMaxFailures": {}, "webLoginFailureWindowSec": {}, "webLoginLockSec": {}, "webAccountMaxFailures": {},
	"adminLoginMaxFailures": {}, "adminLoginFailureWindowSec": {}, "adminLoginLockSec": {}, "adminGlobalMaxFailures": {},
	"verifyMaxFailures": {}, "verifyCodeTTLSec": {}, "mailSendCooldownSec": {},
	"rateLimitAuthBurst": {}, "rateLimitMailBurst": {}, "rateLimitUploadBurst": {}, "rateLimitWindowSec": {},
	"minPasswordLength": {}, "maxSessionsPerUser": {},
	"hideVerificationEnumeration": {}, "allowPrivateAlertWebhook": {},
	"ipBlacklist": {}, "ipWhitelist": {},
	"updateCheckEnabled": {}, "updateCheckIntervalHours": {}, "updateCheckAPIBase": {},
	"dbBackupEnabled": {}, "dbBackupIntervalHours": {}, "dbBackupKeepCount": {}, "dbBackupDir": {},
	"logMaxSizeMB": {}, "logMaxBackups": {}, "logMaxAgeDays": {},
	"signTimezoneOffset": {}, "maxOnlineTime": {}, "onlineMode": {},
	"mailEnabled": {}, "mailHost": {}, "mailPort": {}, "mailUsername": {}, "mailPassword": {}, "mailFromName": {}, "mailFromAddress": {}, "mailSecure": {},
	"mailTemplates":        {},
	"statusMonitorEnabled": {}, "statusServers": {}, "statusAPIs": {}, "statusTimeout": {}, "statusCacheTTL": {}, "mojangEndpoint": {}, "mojangTimeout": {},
	"statusMonitorInterval": {}, "statusAlertAfter": {}, "statusAlertEmailEnabled": {}, "statusAlertEmail": {},
	"statusAlertWebhookEnabled": {}, "statusAlertWebhookURL": {}, "statusAlertWebhookMethod": {},
	"statusAlertWebhookHeaders": {}, "statusAlertWebhookOutageBody": {}, "statusAlertWebhookRecoveryBody": {},
	"statusAlertRecoveryEnabled": {},
}

// adminReadOnlyConfigKeys 仅在管理端配置快照中只读展示，禁止通过 Web API 修改（仅允许本地 CLI/配置文件修改）。
var adminReadOnlyConfigKeys = map[string]struct{}{
	"staticDir":   {},
	"avatarDir":   {},
	"tlsKeyFile":  {},
	"tlsCertFile": {},
}

var statusMonitorConfigDefaults = map[string]string{
	"httpListenHost":              "0.0.0.0",
	"httpRedirectHTTPS":           "false",
	"httpsRedirectHost":           "",
	"shopEnabled":                 "true",
	"announcementEnabled":         "false",
	"announcementTitle":           "",
	"announcementContent":         "",
	"announcementLevel":           "info",
	"announcementStartAt":         "",
	"announcementEndAt":           "",
	"mailEnabled":                 "false",
	"portWebhookEnabled":          "false",
	"portWebhookAuthEnabled":      "true",
	"webhookPath":                 "/webhook/update-port",
	"allowLegacyQuerySession":     "false",
	"allowLegacyGetApi":           "false",
	"webLoginThrottleEnabled":     "true",
	"webLoginMaxFailures":         "8",
	"webLoginFailureWindowSec":    "600",
	"webLoginLockSec":             "900",
	"webAccountMaxFailures":       "16",
	"adminLoginMaxFailures":       "5",
	"adminLoginFailureWindowSec":  "600",
	"adminLoginLockSec":           "1800",
	"adminGlobalMaxFailures":      "20",
	"verifyMaxFailures":           "5",
	"verifyCodeTTLSec":            "600",
	"mailSendCooldownSec":         "60",
	"rateLimitAuthBurst":          "30",
	"rateLimitMailBurst":          "10",
	"rateLimitUploadBurst":        "6",
	"rateLimitWindowSec":          "60",
	"minPasswordLength":           "6",
	"maxSessionsPerUser":          "5",
	"hideLoginUserEnumeration":    "true",
	"hideVerificationEnumeration": "true",
	"allowPrivateAlertWebhook":    "false",
	"trustedProxies":              "",
	"ipBlacklist":                 "",
	"ipWhitelist":                 "",
	"pluginAllowedCIDRs":          "",
	"pluginPublicAccessEnabled":   "false",
	"pluginPublicPath":            "/plugin-api",
	"pluginPublicRequireHTTPS":    "true",
	"pluginAuthMaxFailures":       "15",
	"pluginAuthFailureWindowSec":  "600",
	"pluginAuthLockSec":           "900",
	"adminApiKeyEnabled":          "false",
	"adminApiKeyRequireHTTPS":     "true",
	"updateCheckEnabled":          "true",
	"updateCheckIntervalHours":    "12",
	"updateCheckAPIBase":          "",
	"dbBackupEnabled":             "true",
	"dbBackupIntervalHours":       "24",
	"dbBackupKeepCount":           "7",
	"dbBackupDir":                 "",
	"logMaxSizeMB":                "10",
	"logMaxBackups":               "5",
	"logMaxAgeDays":               "14",
	"statusMonitorEnabled":        "true",
	"statusMonitorInterval":       "1m", "statusAlertAfter": "2m", "statusAlertEmailEnabled": "false",
	"statusAlertEmail": "", "statusAlertWebhookEnabled": "false", "statusAlertWebhookURL": "",
	"statusAlertWebhookMethod": "POST", "statusAlertWebhookHeaders": "",
	"statusAlertWebhookOutageBody": "", "statusAlertWebhookRecoveryBody": "",
	"statusAlertRecoveryEnabled": "true",
}

func (s *Server) fallbackAdminConfig() (adminPath, username, passwordHash, totpSecret string) {
	s.adminConfigMu.RLock()
	defer s.adminConfigMu.RUnlock()
	return s.Config.AdminPath, s.Config.AdminUsername, s.Config.AdminPasswordHash, s.Config.AdminTOTPSecret
}

func (s *Server) updateFallbackAdminConfig(fn func(cfg *Config)) {
	s.adminConfigMu.Lock()
	defer s.adminConfigMu.Unlock()
	fn(&s.Config)
}

func (s *Server) adminConfigured() bool {
	username, _, _ := s.configStore.Get(context.Background(), "adminUsername")
	hash, _, _ := s.configStore.Get(context.Background(), "adminPasswordHash")
	_, fallbackUsername, fallbackHash, _ := s.fallbackAdminConfig()
	if strings.TrimSpace(username) == "" {
		username = fallbackUsername
	}
	if strings.TrimSpace(hash) == "" {
		hash = fallbackHash
	}
	return strings.TrimSpace(username) != "" && strings.TrimSpace(hash) != ""
}

func (s *Server) adminTOTPSecret(ctx context.Context) (string, error) {
	secret, exists, err := s.configStore.Get(ctx, "adminTOTPSecret")
	if err != nil {
		return "", err
	}
	if exists {
		return strings.TrimSpace(secret), nil
	}
	_, _, _, fallbackSecret := s.fallbackAdminConfig()
	return strings.TrimSpace(fallbackSecret), nil
}

func (s *Server) handleAdminStatus(w http.ResponseWriter, r *http.Request) {
	if !s.allowPOSTOrLegacy(w, r, http.MethodGet) {
		return
	}
	payload := map[string]any{
		"success":     true,
		"initialized": s.adminConfigured(),
		"version":     s.currentAppVersion(),
	}
	if hasForbiddenAPIKeyQuery(r) {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"success": false,
			"error":   "query_auth_forbidden",
			"message": "禁止通过 URL 查询参数传递管理员 API 密钥，请改用 Authorization: Bearer 或 X-Admin-API-Key 请求头",
		})
		return
	}
	isAdminAuthed := false
	if _, ok := s.adminSessions.Get(strings.TrimSpace(r.Header.Get("X-Admin-Session"))); ok {
		isAdminAuthed = true
	} else if rawKey := extractAdminAPIKey(r); rawKey != "" {
		if res, _, _ := s.verifyAdminAPIKey(r, rawKey, adminScopeConfig); res.OK {
			isAdminAuthed = true
		}
	}
	if isAdminAuthed {
		totpSecret, err := s.adminTOTPSecret(r.Context())
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "读取管理员状态失败"})
			return
		}
		payload["totpEnabled"] = strings.TrimSpace(totpSecret) != ""
	}
	writeJSON(w, http.StatusOK, payload)
}

func (s *Server) handleAdminSetup(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if hasForbiddenAPIKeyQuery(r) {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"success": false,
			"error":   "query_auth_forbidden",
			"message": "禁止通过 URL 查询参数传递管理员 API 密钥",
		})
		return
	}
	if extractAdminAPIKey(r) != "" {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"success": false,
			"message": "该高危管理接口禁止使用第三方 API 密钥调用，请使用管理员网页会话",
		})
		return
	}
	s.adminSetupMu.Lock()
	defer s.adminSetupMu.Unlock()
	if s.adminConfigured() {
		writeJSON(w, http.StatusConflict, map[string]any{"success": false, "message": "管理员已初始化"})
		return
	}
	if !isLocalAdminSetupRequest(r, s.strictLocalAdminSetup(r.Context())) {
		writeJSON(w, http.StatusForbidden, map[string]any{"success": false, "message": "首次管理员初始化仅允许本机访问，请使用本机浏览器或 SSH 端口转发"})
		return
	}
	var input struct {
		Username   string `json:"username"`
		Password   string `json:"password"`
		TOTPSecret string `json:"totpSecret"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64*1024)).Decode(&input); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "请求格式无效"})
		return
	}
	input.Username = strings.TrimSpace(input.Username)
	input.TOTPSecret = strings.TrimSpace(input.TOTPSecret)
	if input.Username == "" || len([]byte(input.Password)) < 8 || len([]byte(input.Password)) > 72 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "账户和密码不能为空，密码必须为 8-72 字节"})
		return
	}
	if input.TOTPSecret != "" {
		if _, err := decodeTOTPSecret(input.TOTPSecret); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "TOTP 密钥格式无效"})
			return
		}
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(input.Password), bcrypt.DefaultCost)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "生成密码哈希失败"})
		return
	}
	if err := s.configStore.SetDefaults(r.Context(), map[string]string{"adminPath": "/admin", "httpPort": "80", "httpsPort": "443"}); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "保存初始配置失败"})
		return
	}
	initialValues := map[string]string{"adminUsername": input.Username, "adminPasswordHash": string(hash)}
	if input.TOTPSecret != "" {
		initialValues["adminTOTPSecret"] = strings.ToUpper(strings.ReplaceAll(input.TOTPSecret, " ", ""))
	}
	for key, value := range initialValues {
		if err := s.configStore.Set(r.Context(), key, value); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "保存管理员配置失败"})
			return
		}
	}
	s.updateFallbackAdminConfig(func(cfg *Config) {
		cfg.AdminUsername = input.Username
		cfg.AdminPasswordHash = string(hash)
		if input.TOTPSecret != "" {
			cfg.AdminTOTPSecret = initialValues["adminTOTPSecret"]
		}
	})
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "message": "管理员初始化完成"})
}

func isLocalAdminSetupRequest(r *http.Request, strict bool) bool {
	remote := strings.TrimSpace(r.RemoteAddr)
	if host, _, err := net.SplitHostPort(remote); err == nil {
		remote = host
	}
	ip := net.ParseIP(strings.Trim(remote, "[]"))
	if ip == nil || !ip.IsLoopback() {
		return false
	}
	forwarded := strings.TrimSpace(r.Header.Get("X-Forwarded-For"))
	if strict {
		if forwarded != "" || strings.TrimSpace(r.Header.Get("Forwarded")) != "" || strings.TrimSpace(r.Header.Get("X-Real-IP")) != "" {
			return false
		}
		return true
	}
	if forwarded == "" {
		return true
	}
	for _, value := range strings.Split(forwarded, ",") {
		forwardedIP := net.ParseIP(strings.TrimSpace(value))
		if forwardedIP == nil || !forwardedIP.IsLoopback() {
			return false
		}
	}
	return true
}

func (s *Server) adminConfigSnapshot(ctx context.Context) (map[string]any, error) {
	allCfg, err := s.configStore.GetAll(ctx)
	if err != nil {
		return nil, err
	}
	values := make(map[string]string, len(allCfg))
	for key, value := range allCfg {
		if key == "adminTOTPSecret" {
			continue
		}
		if _, ok := adminEditableConfigKeys[key]; ok {
			values[key] = value
		} else if _, ok := adminReadOnlyConfigKeys[key]; ok {
			values[key] = value
		}
	}
	if _, exists := values["mailEnabled"]; !exists {
		if strings.TrimSpace(values["mailHost"]) != "" {
			values["mailEnabled"] = "true"
		}
	}
	for key, fallback := range statusMonitorConfigDefaults {
		if _, exists := values[key]; !exists {
			values[key] = fallback
		}
	}
	result := make(map[string]any, len(values)+4)
	for key, value := range values {
		switch key {
		case "adminTOTPSecret", "mailPassword", "portWebhookSecret":
			result[key+"Configured"] = strings.TrimSpace(value) != ""
		case "statusAlertWebhookURL":
			result["statusAlertWebhookConfigured"] = strings.TrimSpace(value) != ""
		case "statusAlertWebhookHeaders":
			result["statusAlertWebhookHeadersConfigured"] = strings.TrimSpace(value) != ""
		default:
			result[key] = value
		}
	}
	if configured, ok := allCfg["adminPasswordHash"]; ok {
		result["adminPasswordConfigured"] = strings.TrimSpace(configured) != ""
	} else {
		_, _, fallbackHash, _ := s.fallbackAdminConfig()
		result["adminPasswordConfigured"] = strings.TrimSpace(fallbackHash) != ""
	}
	totpSecret, err := s.adminTOTPSecret(ctx)
	if err != nil {
		return nil, err
	}
	result["adminTOTPConfigured"] = strings.TrimSpace(totpSecret) != ""
	return result, nil
}

func validateAdminConfigValue(key, value string) (string, error) {
	if _, readOnly := adminReadOnlyConfigKeys[key]; readOnly {
		return "", fmt.Errorf("配置键 %q 仅允许通过本地 CLI 或配置文件修改，禁止通过 Web 接口修改", key)
	}
	if _, ok := adminEditableConfigKeys[key]; !ok {
		return "", fmt.Errorf("不允许修改配置键 %q", key)
	}
	if key == "mailTemplates" {
		return validateMailTemplatesJSON(value)
	}
	if key == "statusAlertWebhookHeaders" {
		return validateStatusAlertWebhookHeaders(value)
	}
	if key == "statusAlertWebhookOutageBody" || key == "statusAlertWebhookRecoveryBody" {
		return validateStatusAlertWebhookBody(value)
	}
	if key == "announcementContent" {
		if strings.ContainsRune(value, '\x00') {
			return "", errors.New("announcementContent 包含非法字符")
		}
		normalized := strings.TrimSpace(strings.ReplaceAll(value, "\r\n", "\n"))
		if len([]rune(normalized)) > 4000 {
			return "", errors.New("announcementContent 不能超过 4000 个字符")
		}
		return normalized, nil
	}
	if strings.ContainsAny(value, "\r\n") {
		return "", fmt.Errorf("配置键 %s 不能包含换行", key)
	}
	trimmed := strings.TrimSpace(value)
	switch key {
	case "httpPort":
		port, err := strconv.Atoi(trimmed)
		if err != nil || port < 0 || port > 65535 {
			return "", fmt.Errorf("%s 必须是 0-65535 之间的整数（0 表示仅启用 HTTPS 时关闭明文 HTTP）", key)
		}
		return strconv.Itoa(port), nil
	case "httpsPort", "mailPort":
		port, err := strconv.Atoi(trimmed)
		if err != nil || port < 1 || port > 65535 {
			return "", fmt.Errorf("%s 必须是 1-65535 之间的整数", key)
		}
		return strconv.Itoa(port), nil
	case "httpListenHost":
		if trimmed == "" {
			return "0.0.0.0", nil
		}
		ip := net.ParseIP(strings.Trim(trimmed, "[]"))
		if ip == nil {
			return "", errors.New("httpListenHost 必须是有效的 IP 字面值（例如 0.0.0.0 或 127.0.0.1）")
		}
		return ip.String(), nil
	case "httpsRedirectHost":
		if trimmed == "" {
			return "", nil
		}
		normalizedHost, err := validateCanonicalRedirectHost(trimmed)
		if err != nil {
			return "", err
		}
		return normalizedHost, nil
	case "trustedProxies", "pluginAllowedCIDRs", "ipBlacklist", "ipWhitelist":
		prefixes, err := ParseCIDRList(trimmed)
		if err != nil {
			return "", fmt.Errorf("%s 无效: %w", key, err)
		}
		return formatCIDRList(prefixes), nil
	case "adminPath":
		adminPath := path.Clean("/" + trimmed)
		if adminPath == "/" || strings.ContainsAny(trimmed, " ?#") {
			return "", errors.New("管理员入口必须是非根路径，且不能包含空格、? 或 #")
		}
		return adminPath, nil
	case "webhookPath":
		if trimmed == "" {
			return "", errors.New("webhookPath 不能为空")
		}
		webhookPath := path.Clean("/" + trimmed)
		if webhookPath == "/" || strings.ContainsAny(trimmed, " ?#") {
			return "", errors.New("线路端口更新 Webhook 路径必须是非根路径，且不能包含空格、? 或 #")
		}
		return webhookPath, nil
	case "pluginPublicPath":
		return normalizePluginPublicPath(trimmed)
	case "adminUsername", "serverID", "mojangEndpoint":
		if trimmed == "" {
			return "", fmt.Errorf("%s 不能为空", key)
		}
		return trimmed, nil
	case "mailHost", "mailUsername", "mailFromName", "mailFromAddress":
		return trimmed, nil
	case "statusAlertEmail":
		return validateStatusAlertEmail(trimmed)
	case "statusAlertWebhookURL":
		return validateStatusAlertWebhook(trimmed)
	case "statusAlertWebhookMethod":
		return validateStatusAlertWebhookMethod(trimmed)
	case "whitelistListen", "couponListen":
		if err := plugin.ValidateListenAddress(trimmed); err != nil {
			return "", fmt.Errorf("%s 无效: %w", key, err)
		}
		return trimmed, nil
	case "bodyLimitBytes":
		limit, err := strconv.ParseInt(trimmed, 10, 64)
		if err != nil || limit < 1024 || limit > 256*1024*1024 {
			return "", errors.New("bodyLimitBytes 必须在 1 KiB 至 256 MiB 之间")
		}
		return strconv.FormatInt(limit, 10), nil
	case "announcementTitle":
		if len([]rune(trimmed)) > 120 {
			return "", errors.New("announcementTitle 不能超过 120 个字符")
		}
		return trimmed, nil
	case "announcementLevel":
		level := strings.ToLower(trimmed)
		if level == "" {
			return "info", nil
		}
		switch level {
		case "info", "success", "warning", "danger":
			return level, nil
		default:
			return "", errors.New("announcementLevel 必须是 info、success、warning 或 danger")
		}
	case "announcementStartAt", "announcementEndAt":
		if trimmed == "" {
			return "", nil
		}
		parsed, err := parseAnnouncementTimestamp(trimmed)
		if err != nil {
			return "", fmt.Errorf("%s 格式无效，请使用有效的时间格式", key)
		}
		return parsed.UTC().Format(time.RFC3339), nil
	case "signTimezoneOffset":
		offset, err := strconv.Atoi(trimmed)
		if err != nil || offset < -12 || offset > 14 {
			return "", errors.New("signTimezoneOffset 必须在 -12 至 14 之间")
		}
		return strconv.Itoa(offset), nil
	case "maxOnlineTime", "statusTimeout", "statusCacheTTL", "mojangTimeout", "statusMonitorInterval", "statusAlertAfter":
		duration, err := time.ParseDuration(trimmed)
		if err != nil || duration <= 0 {
			return "", fmt.Errorf("%s 必须是大于 0 的 duration，例如 5s", key)
		}
		if key == "statusMonitorInterval" && (duration < 5*time.Second || duration > 24*time.Hour) {
			return "", errors.New("statusMonitorInterval 必须在 5s 至 24h 之间")
		}
		if key == "statusAlertAfter" && (duration < 5*time.Second || duration > 30*24*time.Hour) {
			return "", errors.New("statusAlertAfter 必须在 5s 至 30d 之间")
		}
		return duration.String(), nil
	case "onlineMode", "mailEnabled", "mailSecure", "shopEnabled", "announcementEnabled", "portWebhookEnabled", "portWebhookAuthEnabled",
		"httpRedirectHTTPS", "allowLegacyQuerySession", "allowLegacyGetApi", "webLoginThrottleEnabled", "hideLoginUserEnumeration", "hideVerificationEnumeration", "allowPrivateAlertWebhook",
		"pluginPublicAccessEnabled", "pluginPublicRequireHTTPS",
		"adminApiKeyEnabled", "adminApiKeyRequireHTTPS",
		"updateCheckEnabled", "dbBackupEnabled",
		"statusMonitorEnabled", "statusAlertEmailEnabled", "statusAlertWebhookEnabled", "statusAlertRecoveryEnabled":
		parsed, err := strconv.ParseBool(trimmed)
		if err != nil {
			return "", fmt.Errorf("%s 必须是 true 或 false", key)
		}
		return strconv.FormatBool(parsed), nil
	case "webLoginMaxFailures", "adminLoginMaxFailures":
		v, err := strconv.Atoi(trimmed)
		if err != nil || v < 1 || v > 100 {
			return "", fmt.Errorf("%s 必须是 1-100 之间的整数", key)
		}
		return strconv.Itoa(v), nil
	case "webAccountMaxFailures", "adminGlobalMaxFailures":
		v, err := strconv.Atoi(trimmed)
		if err != nil || v < 0 || v > 500 {
			return "", fmt.Errorf("%s 必须是 0-500 之间的整数（0 表示关闭）", key)
		}
		return strconv.Itoa(v), nil
	case "pluginAuthMaxFailures":
		v, err := strconv.Atoi(trimmed)
		if err != nil || v < 1 || v > 200 {
			return "", errors.New("pluginAuthMaxFailures 必须是 1-200 之间的整数")
		}
		return strconv.Itoa(v), nil
	case "webLoginFailureWindowSec", "webLoginLockSec", "adminLoginFailureWindowSec", "adminLoginLockSec", "pluginAuthFailureWindowSec", "pluginAuthLockSec":
		v, err := strconv.Atoi(trimmed)
		if err != nil || v < 30 || v > 86400 {
			return "", fmt.Errorf("%s 必须是 30-86400 之间的整数秒", key)
		}
		return strconv.Itoa(v), nil
	case "verifyMaxFailures":
		v, err := strconv.Atoi(trimmed)
		if err != nil || v < 1 || v > 50 {
			return "", errors.New("verifyMaxFailures 必须是 1-50 之间的整数")
		}
		return strconv.Itoa(v), nil
	case "verifyCodeTTLSec":
		v, err := strconv.Atoi(trimmed)
		if err != nil || v < 60 || v > 3600 {
			return "", errors.New("verifyCodeTTLSec 必须是 60-3600 之间的整数秒")
		}
		return strconv.Itoa(v), nil
	case "mailSendCooldownSec":
		v, err := strconv.Atoi(trimmed)
		if err != nil || v < 0 || v > 3600 {
			return "", errors.New("mailSendCooldownSec 必须是 0-3600 之间的整数秒（0 表示不限制）")
		}
		return strconv.Itoa(v), nil
	case "rateLimitAuthBurst", "rateLimitMailBurst", "rateLimitUploadBurst":
		v, err := strconv.Atoi(trimmed)
		if err != nil || v < 1 || v > 1000 {
			return "", fmt.Errorf("%s 必须是 1-1000 之间的整数", key)
		}
		return strconv.Itoa(v), nil
	case "rateLimitWindowSec":
		v, err := strconv.Atoi(trimmed)
		if err != nil || v < 10 || v > 3600 {
			return "", errors.New("rateLimitWindowSec 必须是 10-3600 之间的整数秒")
		}
		return strconv.Itoa(v), nil
	case "minPasswordLength":
		v, err := strconv.Atoi(trimmed)
		if err != nil || v < 4 || v > 72 {
			return "", errors.New("minPasswordLength 必须是 4-72 之间的整数")
		}
		return strconv.Itoa(v), nil
	case "maxSessionsPerUser":
		v, err := strconv.Atoi(trimmed)
		if err != nil || v < 1 || v > 100 {
			return "", errors.New("maxSessionsPerUser 必须是 1-100 之间的整数")
		}
		return strconv.Itoa(v), nil
	case "updateCheckIntervalHours":
		hours, err := strconv.Atoi(trimmed)
		if err != nil || hours < 1 || hours > 168 {
			return "", errors.New("updateCheckIntervalHours 必须是 1-168 之间的整数小时")
		}
		return strconv.Itoa(hours), nil
	case "dbBackupIntervalHours":
		hours, err := strconv.Atoi(trimmed)
		if err != nil || hours < 1 || hours > 720 {
			return "", errors.New("dbBackupIntervalHours 必须是 1-720 之间的整数小时")
		}
		return strconv.Itoa(hours), nil
	case "dbBackupKeepCount":
		count, err := strconv.Atoi(trimmed)
		if err != nil || count < 1 || count > 365 {
			return "", errors.New("dbBackupKeepCount 必须是 1-365 之间的整数份数")
		}
		return strconv.Itoa(count), nil
	case "dbBackupDir":
		if strings.ContainsAny(trimmed, "\r\n\x00") {
			return "", errors.New("dbBackupDir 包含非法字符")
		}
		return trimmed, nil
	case "logMaxSizeMB":
		mb, err := strconv.Atoi(trimmed)
		if err != nil || mb < logging.MinMaxSizeMB || mb > logging.MaxMaxSizeMB {
			return "", fmt.Errorf("logMaxSizeMB 必须是 %d-%d 之间的整数（MB）", logging.MinMaxSizeMB, logging.MaxMaxSizeMB)
		}
		return strconv.Itoa(mb), nil
	case "logMaxBackups":
		count, err := strconv.Atoi(trimmed)
		if err != nil || count < logging.MinMaxBackups || count > logging.MaxMaxBackups {
			return "", fmt.Errorf("logMaxBackups 必须是 %d-%d 之间的整数份数", logging.MinMaxBackups, logging.MaxMaxBackups)
		}
		return strconv.Itoa(count), nil
	case "logMaxAgeDays":
		days, err := strconv.Atoi(trimmed)
		if err != nil || days < logging.MinMaxAgeDays || days > logging.MaxMaxAgeDays {
			return "", fmt.Errorf("logMaxAgeDays 必须是 %d-%d 之间的整数天数", logging.MinMaxAgeDays, logging.MaxMaxAgeDays)
		}
		return strconv.Itoa(days), nil
	case "updateCheckAPIBase":
		if trimmed == "" {
			return "", nil
		}
		parsedURL, err := url.Parse(trimmed)
		if err != nil || (parsedURL.Scheme != "http" && parsedURL.Scheme != "https") || strings.TrimSpace(parsedURL.Host) == "" {
			return "", errors.New("updateCheckAPIBase 必须是有效的 http:// 或 https:// 地址")
		}
		return strings.TrimRight(trimmed, "/"), nil
	case "portWebhookSecret":
		return trimmed, nil
	case "mailPassword", "statusServers", "statusAPIs":
		if key == "statusServers" || key == "statusAPIs" {
			if err := validateStatusListJSON(key, trimmed); err != nil {
				return "", err
			}
		}
		return value, nil
	default:
		return trimmed, nil
	}
}

func validateStatusListJSON(key, value string) error {
	if value == "" || strings.EqualFold(value, "none") {
		return nil
	}
	if !strings.HasPrefix(strings.TrimSpace(value), "[") {
		// 命令行和旧数据库仍可使用 name=value 的兼容格式，启动时会继续解析。
		return nil
	}
	var entries []map[string]any
	if err := json.Unmarshal([]byte(value), &entries); err != nil {
		return fmt.Errorf("%s 必须是有效的 JSON 列表: %w", key, err)
	}
	seenNames := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		name, _ := entry["name"].(string)
		name = strings.TrimSpace(name)
		if name == "" || strings.ContainsAny(name, "\r\n") {
			return fmt.Errorf("%s 中的名称不能为空且不能包含换行", key)
		}
		if key == "statusServers" {
			nameKey := strings.ToLower(name)
			if _, dup := seenNames[nameKey]; dup {
				return fmt.Errorf("%s 中的线路名称不能重复: %s", key, name)
			}
			seenNames[nameKey] = struct{}{}
			host, _ := entry["host"].(string)
			host = strings.TrimSpace(host)
			if host == "" || strings.ContainsAny(host, " \t\r\n/?#@\\") {
				return fmt.Errorf("%s 中的主机不能为空，且不能包含空白或路径字符", key)
			}
			rawType, _ := entry["recordType"].(string)
			if strings.TrimSpace(rawType) == "" {
				rawType, _ = entry["type"].(string)
			}
			if strings.TrimSpace(rawType) == "" {
				if useSRV, ok := entry["useSRV"].(bool); ok && useSRV {
					rawType = StatusRecordTypeSRV
				}
			}
			recordType, err := NormalizeStatusRecordType(rawType)
			if err != nil {
				return fmt.Errorf("%s 中的%w", key, err)
			}
			if recordType == StatusRecordTypeSRV {
				if net.ParseIP(strings.Trim(host, "[]")) != nil {
					return fmt.Errorf("%s 中使用 SRV 记录时主机必须是域名，不能是 IP", key)
				}
				if hasStatusPortField(entry["port"]) {
					if port, ok := statusListPort(entry["port"]); !ok || port < 1 || port > 65535 {
						return fmt.Errorf("%s 中 SRV 记录的回退端口必须是 1-65535 或留空", key)
					}
				} else if hasStatusPortField(entry["defaultPort"]) {
					if fallback, ok := statusListPort(entry["defaultPort"]); !ok || fallback < 1 || fallback > 65535 {
						return fmt.Errorf("%s 中 SRV 记录的回退端口必须是 1-65535 或留空", key)
					}
				}
				continue
			}
			port, ok := statusListPort(entry["port"])
			if !ok || port < 1 || port > 65535 {
				if fallback, fallbackOK := statusListPort(entry["defaultPort"]); !fallbackOK || fallback < 1 || fallback > 65535 {
					return fmt.Errorf("%s 中的端口必须是 1-65535", key)
				}
			}
			continue
		}
		endpoint, _ := entry["url"].(string)
		if endpoint == "" {
			for _, field := range []string{"URL", "URLTemplate", "template"} {
				if fallback, ok := entry[field].(string); ok && fallback != "" {
					endpoint = fallback
					break
				}
			}
		}
		lower := strings.ToLower(strings.TrimSpace(endpoint))
		if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
			return fmt.Errorf("%s 中的 URL 必须使用 HTTP 或 HTTPS", key)
		}
		probe := strings.NewReplacer("{hostport}", "example.com:25565", "{host}", "example.com", "{port}", "25565").Replace(endpoint)
		parsed, err := url.Parse(probe)
		if err != nil || parsed.Host == "" {
			return fmt.Errorf("%s 中的 URL 主机无效", key)
		}
	}
	return nil
}

func hasStatusPortField(value any) bool {
	if value == nil {
		return false
	}
	switch typed := value.(type) {
	case string:
		return strings.TrimSpace(typed) != ""
	case float64:
		return typed != 0
	default:
		return true
	}
}

func statusListPort(value any) (int, bool) {
	switch typed := value.(type) {
	case float64:
		return int(typed), typed == float64(int(typed))
	case string:
		parsed, err := strconv.Atoi(strings.TrimSpace(typed))
		return parsed, err == nil
	default:
		return 0, false
	}
}

func (s *Server) validateStatusAlertChannels(ctx context.Context, updates map[string]string) error {
	getValue := func(key, fallback string) (string, error) {
		if value, exists := updates[key]; exists {
			return value, nil
		}
		value, exists, err := s.configStore.Get(ctx, key)
		if err != nil {
			return "", err
		}
		if !exists {
			return fallback, nil
		}
		return value, nil
	}
	smtpEnabledValue, err := getValue("mailEnabled", "")
	if err != nil {
		return err
	}
	smtpHost, err := getValue("mailHost", "")
	if err != nil {
		return err
	}
	fromAddress, err := getValue("mailFromAddress", "")
	if err != nil {
		return err
	}
	smtpEnabled := false
	if strings.TrimSpace(smtpEnabledValue) == "" {
		smtpEnabled = strings.TrimSpace(smtpHost) != ""
	} else {
		parsed, parseErr := strconv.ParseBool(strings.TrimSpace(smtpEnabledValue))
		if parseErr != nil {
			return errors.New("mailEnabled 必须是 true 或 false")
		}
		smtpEnabled = parsed
	}
	if smtpEnabled && (strings.TrimSpace(smtpHost) == "" || strings.TrimSpace(fromAddress) == "") {
		return errors.New("启用 SMTP 邮件服务时必须填写 SMTP 主机和发件地址")
	}
	portWebhookEnabledValue, err := getValue("portWebhookEnabled", "false")
	if err != nil {
		return err
	}
	portWebhookEnabled, err := strconv.ParseBool(strings.TrimSpace(portWebhookEnabledValue))
	if err != nil {
		return errors.New("portWebhookEnabled 必须是 true 或 false")
	}
	if portWebhookEnabled {
		webhookPath, err := getValue("webhookPath", "/webhook/update-port")
		if err != nil {
			return err
		}
		if strings.TrimSpace(webhookPath) == "" || path.Clean("/"+strings.TrimSpace(webhookPath)) == "/" {
			return errors.New("启用线路端口更新 Webhook 时必须填写有效的 Webhook 路径")
		}
		authEnabledValue, err := getValue("portWebhookAuthEnabled", "true")
		if err != nil {
			return err
		}
		authEnabled, err := strconv.ParseBool(strings.TrimSpace(authEnabledValue))
		if err != nil {
			return errors.New("portWebhookAuthEnabled 必须是 true 或 false")
		}
		if authEnabled {
			secret, err := getValue("portWebhookSecret", s.Config.PortWebhookSecret)
			if err != nil {
				return err
			}
			if strings.TrimSpace(secret) == "" {
				return errors.New("启用端口 Webhook 密钥认证时必须配置 portWebhookSecret")
			}
		}
	}
	mailEnabledValue, err := getValue("statusAlertEmailEnabled", "false")
	if err != nil {
		return err
	}
	mailEnabled, err := strconv.ParseBool(strings.TrimSpace(mailEnabledValue))
	if err != nil {
		return errors.New("statusAlertEmailEnabled 必须是 true 或 false")
	}
	mailTarget, err := getValue("statusAlertEmail", "")
	if err != nil {
		return err
	}
	if mailEnabled {
		if !smtpEnabled {
			return errors.New("启用邮件告警前请先启用并配置 SMTP 邮件服务")
		}
		if _, err := validateStatusAlertEmail(mailTarget); err != nil || strings.TrimSpace(mailTarget) == "" {
			return errors.New("启用邮件告警时必须填写有效的收件邮箱")
		}
		if strings.TrimSpace(smtpHost) == "" || strings.TrimSpace(fromAddress) == "" {
			return errors.New("启用邮件告警前请先配置 SMTP 主机和发件地址")
		}
	}
	webhookEnabledValue, err := getValue("statusAlertWebhookEnabled", "false")
	if err != nil {
		return err
	}
	webhookEnabled, err := strconv.ParseBool(strings.TrimSpace(webhookEnabledValue))
	if err != nil {
		return errors.New("statusAlertWebhookEnabled 必须是 true 或 false")
	}
	webhookTarget, err := getValue("statusAlertWebhookURL", "")
	if err != nil {
		return err
	}
	if webhookEnabled {
		if _, err := validateStatusAlertWebhook(webhookTarget); err != nil || strings.TrimSpace(webhookTarget) == "" {
			return errors.New("启用 Webhook 告警时必须填写有效的 HTTP 或 HTTPS 地址")
		}
	}
	return nil
}

func validateCanonicalRedirectHost(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 253 {
		return "", errors.New("httpsRedirectHost 必须是有效的域名或 IP 字面值")
	}
	for _, r := range trimmed {
		if r <= 0x20 || r == 0x7f {
			return "", errors.New("httpsRedirectHost 不能包含空白或控制字符")
		}
	}
	if strings.ContainsAny(trimmed, "@/\\?#,") {
		return "", errors.New("httpsRedirectHost 不能包含协议、路径或非法字符")
	}
	host := strings.Trim(trimmed, "[]")
	if ip := net.ParseIP(host); ip != nil {
		return ip.String(), nil
	}
	if strings.Contains(trimmed, ":") {
		return "", errors.New("httpsRedirectHost 请仅填写域名或 IP，不要包含端口号")
	}
	dnsName := strings.TrimSuffix(host, ".")
	if dnsName == "" || len(dnsName) > 253 {
		return "", errors.New("httpsRedirectHost 必须是有效的域名或 IP 字面值")
	}
	for _, label := range strings.Split(dnsName, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", errors.New("httpsRedirectHost 域名格式无效")
		}
		for i := 0; i < len(label); i++ {
			ch := label[i]
			isAlpha := (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z')
			isDigit := ch >= '0' && ch <= '9'
			if !isAlpha && !isDigit && ch != '-' {
				return "", errors.New("httpsRedirectHost 域名格式无效")
			}
		}
	}
	return strings.ToLower(dnsName), nil
}

func (s *Server) handleAdminConfig(w http.ResponseWriter, r *http.Request) {
	if !s.allowPOSTOrLegacy(w, r, http.MethodGet, http.MethodPut) {
		return
	}
	auth, ok := s.authenticateAdminRequest(w, r, adminScopeConfig)
	if !ok {
		return
	}
	sessionID := auth.SessionID
	reloadRequired := false
	var input map[string]string
	currentPassword := ""
	currentTOTPCode := ""
	isUpdate := false
	if r.Method == http.MethodPut {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 512*1024)).Decode(&input); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "请求格式无效"})
			return
		}
		isUpdate = true
	} else if r.Method == http.MethodPost {
		rawBody, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 512*1024))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "请求格式无效"})
			return
		}
		trimmed := strings.TrimSpace(string(rawBody))
		if trimmed != "" && trimmed != "{}" {
			var envelope struct {
				Action          string            `json:"action"`
				Values          map[string]string `json:"values"`
				CurrentPassword string            `json:"currentPassword"`
				CurrentTOTPCode string            `json:"currentTotpCode"`
			}
			if err := json.Unmarshal([]byte(trimmed), &envelope); err == nil && (strings.EqualFold(strings.TrimSpace(envelope.Action), "get") || strings.EqualFold(strings.TrimSpace(envelope.Action), "update")) {
				if strings.EqualFold(strings.TrimSpace(envelope.Action), "update") {
					input = envelope.Values
					if input == nil {
						input = map[string]string{}
					}
					currentPassword = envelope.CurrentPassword
					currentTOTPCode = envelope.CurrentTOTPCode
					isUpdate = true
				}
			} else {
				if err := json.Unmarshal([]byte(trimmed), &input); err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "请求格式无效"})
					return
				}
				if len(input) > 0 {
					isUpdate = true
				}
			}
		}
	}
	if isUpdate {
		if auth.IsAPIKey {
			for key := range input {
				if _, blocked := adminAPIKeyBlockedConfigKeys[key]; blocked {
					writeJSON(w, http.StatusForbidden, map[string]any{
						"success": false,
						"message": "第三方 API 密钥禁止修改高危配置项: " + key,
					})
					return
				}
			}
		}
		if v, ok := input["currentPassword"]; ok {
			if currentPassword == "" {
				currentPassword = v
			}
			delete(input, "currentPassword")
		}
		if v, ok := input["currentTotpCode"]; ok {
			if currentTOTPCode == "" {
				currentTOTPCode = v
			}
			delete(input, "currentTotpCode")
		}
		if _, hasTOTP := input["adminTOTPSecret"]; hasTOTP {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "请通过双重验证专用接口修改 TOTP 配置"})
			return
		}
		// 判断是否涉及管理员账户或密码变更（SEC-04 二次认证 + 会话吊销）
		changingPassword := false
		if rawPwd, ok := input["adminPassword"]; ok && rawPwd != "" {
			changingPassword = true
		}
		changingUsername := false
		if rawUser, ok := input["adminUsername"]; ok {
			trimmedUser := strings.TrimSpace(rawUser)
			curUser, _, _ := s.configStore.Get(r.Context(), "adminUsername")
			if strings.TrimSpace(curUser) == "" {
				_, curUser, _, _ = s.fallbackAdminConfig()
			}
			if trimmedUser != strings.TrimSpace(curUser) {
				changingUsername = true
			}
		}
		credentialChange := changingPassword || changingUsername
		if credentialChange {
			s.syncAdminLockoutReset(r.Context())
			pol := s.securityPolicy(r.Context())
			failKey := s.adminRequestFailureKey(r)
			if retryAfter := s.adminRetryAfterWithPolicy(failKey, time.Now(), pol); retryAfter > 0 {
				seconds := int(math.Ceil(retryAfter.Seconds()))
				w.Header().Set("Retry-After", strconv.Itoa(seconds))
				writeJSON(w, http.StatusTooManyRequests, map[string]any{"success": false, "message": fmt.Sprintf("尝试次数过多，请在 %d 秒后再试", seconds)})
				return
			}
			if currentPassword == "" {
				writeJSON(w, http.StatusUnauthorized, map[string]any{"success": false, "message": "修改管理员账户或密码需要验证当前管理员密码"})
				return
			}
			passwordHash, _, err := s.configStore.Get(r.Context(), "adminPasswordHash")
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "读取管理员账户失败"})
				return
			}
			if strings.TrimSpace(passwordHash) == "" {
				_, _, passwordHash, _ = s.fallbackAdminConfig()
			}
			if bcrypt.CompareHashAndPassword([]byte(passwordHash), []byte(currentPassword)) != nil {
				if blocked := s.recordAdminFailureWithPolicy(failKey, time.Now(), pol); blocked > 0 {
					seconds := int(math.Ceil(blocked.Seconds()))
					w.Header().Set("Retry-After", strconv.Itoa(seconds))
					writeJSON(w, http.StatusTooManyRequests, map[string]any{"success": false, "message": fmt.Sprintf("尝试次数过多，请在 %d 秒后再试", seconds)})
					return
				}
				writeJSON(w, http.StatusUnauthorized, map[string]any{"success": false, "message": "当前管理员密码错误"})
				return
			}
			totpSecret, err := s.adminTOTPSecret(r.Context())
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "读取双重验证状态失败"})
				return
			}
			if strings.TrimSpace(totpSecret) != "" {
				if strings.TrimSpace(currentTOTPCode) == "" || !s.consumeTOTPCode(r.Context(), totpSecret, currentTOTPCode, time.Now()) {
					if blocked := s.recordAdminFailureWithPolicy(failKey, time.Now(), pol); blocked > 0 {
						seconds := int(math.Ceil(blocked.Seconds()))
						w.Header().Set("Retry-After", strconv.Itoa(seconds))
						writeJSON(w, http.StatusTooManyRequests, map[string]any{"success": false, "message": fmt.Sprintf("尝试次数过多，请在 %d 秒后再试", seconds)})
						return
					}
					writeJSON(w, http.StatusUnauthorized, map[string]any{"success": false, "message": "已启用双重验证，当前 TOTP 验证码缺失或错误"})
					return
				}
			}
			s.clearAdminFailuresAll(failKey)
		}

		updates := make(map[string]string, len(input))
		for key, value := range input {
			if key == "adminPassword" {
				if value == "" {
					continue
				}
				if len([]byte(value)) < 8 || len([]byte(value)) > 72 {
					writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "管理员密码必须为 8-72 字节"})
					return
				}
				hash, err := bcrypt.GenerateFromPassword([]byte(value), bcrypt.DefaultCost)
				if err != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "密码无效"})
					return
				}
				updates["adminPasswordHash"] = string(hash)
				continue
			}
			if key == "adminPasswordHash" {
				writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "不能直接写入管理员密码哈希"})
				return
			}
			normalized, err := validateAdminConfigValue(key, value)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": err.Error()})
				return
			}
			if key == "dbBackupDir" && normalized != "" {
				baseDataDir := strings.TrimSpace(s.Config.DataDir)
				if baseDataDir == "" && strings.TrimSpace(s.staticDir) != "" {
					baseDataDir = filepath.Dir(s.staticDir)
				}
				if _, scopeErr := resolveScopedSubdir(baseDataDir, normalized, "backups"); scopeErr != nil {
					writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": scopeErr.Error()})
					return
				}
			}
			updates[key] = normalized
		}
		if err := s.validateStatusAlertChannels(r.Context(), updates); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": err.Error()})
			return
		}
		if err := s.validateAnnouncementConfig(r.Context(), updates); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": err.Error()})
			return
		}
		if err := s.configStore.SetMany(r.Context(), updates); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "保存配置失败"})
			return
		}
		statusConfigChanged := false
		for key := range updates {
			if strings.HasPrefix(key, "status") {
				s.invalidateServerStatusResponse()
				if key == "statusMonitorInterval" || key == "statusMonitorEnabled" {
					statusConfigChanged = true
				}
			}
		}
		if statusConfigChanged {
			s.notifyStatusMonitorConfigChanged()
		}
		reloadRequired = len(updates) > 0
		s.updateFallbackAdminConfig(func(cfg *Config) {
			if value, ok := updates["adminPath"]; ok {
				cfg.AdminPath = value
			}
			if value, ok := updates["adminUsername"]; ok {
				cfg.AdminUsername = value
			}
			if value, ok := updates["adminPasswordHash"]; ok {
				cfg.AdminPasswordHash = value
			}
		})
		if credentialChange {
			s.adminSessions.DeleteExcept(sessionID)
		}
		if s.Config.OnLogConfigChange != nil {
			_, hasSize := updates["logMaxSizeMB"]
			_, hasBackups := updates["logMaxBackups"]
			_, hasAge := updates["logMaxAgeDays"]
			if hasSize || hasBackups || hasAge {
				if allCfg, cfgErr := s.configStore.GetAll(r.Context()); cfgErr == nil {
					s.Config.OnLogConfigChange(logging.ParseConfig(
						allCfg["logMaxSizeMB"],
						allCfg["logMaxBackups"],
						allCfg["logMaxAgeDays"],
					))
				}
			}
		}
	}
	config, err := s.adminConfigSnapshot(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "读取配置失败"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success":         true,
		"config":          config,
		"reloadRequired":  reloadRequired,
		"updatedAt":       time.Now().UnixMilli(),
		"pluginListeners": s.pluginStatuses(),
		"serviceControl":  s.serviceControlStatus(),
	})
}
