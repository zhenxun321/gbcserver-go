package status

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/mail"
	"net/url"
	"strconv"
	"strings"
	"time"

	"gbcserver/source/internal/store"
)

const (
	// DefaultAlertWebhookMaxAttempts 是出站告警 Webhook 的默认最大尝试次数（首次 + 2 次退避重试）。
	DefaultAlertWebhookMaxAttempts = 3
	// DefaultAlertWebhookBaseBackoff 是出站告警 Webhook 指数退避的初始等待时长。
	DefaultAlertWebhookBaseBackoff = 500 * time.Millisecond
)

// AlertRuntimeConfig 描述状态监控告警评估与发送所需的配置快照。
type AlertRuntimeConfig struct {
	AlertAfter          time.Duration
	EmailEnabled        bool
	Email               string
	WebhookEnabled      bool
	WebhookURL          string
	WebhookMethod       string
	WebhookHeaders      string
	WebhookSecret       string
	WebhookOutageBody   string
	WebhookRecoveryBody string
	RecoveryEnabled     bool
}

// WebhookRetryConfig 控制出站告警 Webhook 的重试次数与初始退避时间。
type WebhookRetryConfig struct {
	MaxAttempts int
	BaseBackoff time.Duration
}

// AlertDispatchOptions 描述告警派发时的外部渠道策略与邮件发送回调。
type AlertDispatchOptions struct {
	MailEnabled         bool
	AllowPrivateWebhook bool
	TargetKey           string
	WebhookRetry        WebhookRetryConfig
	SendEmail           func(ctx context.Context, recovered bool, state string, outageStartedAt, now time.Time, targetLines []string) error
}

// AlertGroup 描述按子服维度聚合后的告警评估分组。
type AlertGroup struct {
	TargetKey  string
	ServerID   string
	Targets    []Target
	AllOffline bool
}

// AlertDeliveryResult 描述单次告警派发在各渠道上的投递结果。
type AlertDeliveryResult struct {
	EmailAttempted    bool
	EmailOK           bool
	WebhookAttempted  bool
	WebhookOK         bool
	WebhookStatusCode int
	WebhookAttempts   int
	LastError         string
}

// Delivered 返回本次告警是否至少在一个已启用渠道上投递成功。
func (r AlertDeliveryResult) Delivered() bool {
	return r.EmailOK || r.WebhookOK
}

// AlertDeliveryStatus 记录最近一次出站告警投递的可观测状态。
type AlertDeliveryStatus struct {
	Event             string `json:"event"`
	TargetKey         string `json:"targetKey"`
	ServerID          string `json:"serverId,omitempty"`
	Delivered         bool   `json:"delivered"`
	EmailAttempted    bool   `json:"emailAttempted"`
	EmailOK           bool   `json:"emailOk"`
	WebhookAttempted  bool   `json:"webhookAttempted"`
	WebhookOK         bool   `json:"webhookOk"`
	WebhookStatusCode int    `json:"webhookStatusCode,omitempty"`
	WebhookAttempts   int    `json:"webhookAttempts,omitempty"`
	LastError         string `json:"lastError,omitempty"`
	At                int64  `json:"at"`
}

// LastAlertDelivery 返回最近一次状态告警的投递状态快照（无记录时返回 nil）。
func (s *Service) LastAlertDelivery() *AlertDeliveryStatus {
	if s == nil {
		return nil
	}
	s.alertDeliveryMu.RLock()
	defer s.alertDeliveryMu.RUnlock()
	if s.lastAlertDelivery == nil {
		return nil
	}
	copied := *s.lastAlertDelivery
	return &copied
}

func (s *Service) recordAlertDelivery(status AlertDeliveryStatus) {
	if s == nil {
		return
	}
	s.alertDeliveryMu.Lock()
	copied := status
	s.lastAlertDelivery = &copied
	s.alertDeliveryMu.Unlock()
}

// GroupTargetsByServer 将探测目标按子服维度分组：若全部线路未配置 serverId 则沿用全局单组；
// 若存在子服标识则按子服独立评估，确保单子服全线离线时可独立触发告警。
func GroupTargetsByServer(targets []Target) []AlertGroup {
	if len(targets) == 0 {
		return nil
	}
	hasServerID := false
	for _, target := range targets {
		if strings.TrimSpace(target.ServerID) != "" {
			hasServerID = true
			break
		}
	}
	if !hasServerID {
		allOffline := true
		for _, target := range targets {
			if target.Online {
				allOffline = false
				break
			}
		}
		copied := make([]Target, len(targets))
		copy(copied, targets)
		return []AlertGroup{{
			TargetKey:  store.GlobalAlertTargetKey,
			Targets:    copied,
			AllOffline: allOffline,
		}}
	}

	order := make([]string, 0, len(targets))
	groups := make(map[string]*AlertGroup)
	for _, target := range targets {
		serverID := strings.TrimSpace(target.ServerID)
		targetKey := store.GlobalAlertTargetKey
		if serverID != "" {
			targetKey = "server:" + strings.ToLower(serverID)
		}
		group, exists := groups[targetKey]
		if !exists {
			group = &AlertGroup{
				TargetKey:  targetKey,
				ServerID:   serverID,
				AllOffline: true,
			}
			groups[targetKey] = group
			order = append(order, targetKey)
		}
		group.Targets = append(group.Targets, target)
		if target.Online {
			group.AllOffline = false
		}
	}
	result := make([]AlertGroup, 0, len(order))
	for _, key := range order {
		result = append(result, *groups[key])
	}
	return result
}

// EvaluateAlert 在单事务内更新全局状态告警状态机，返回应触发的告警事件（"outage" / "recovery" / ""）。
func (s *Service) EvaluateAlert(ctx context.Context, alertCfg AlertRuntimeConfig, mailEnabled bool, allOffline bool, observedAt time.Time) (string, time.Time, error) {
	return s.EvaluateAlertForKey(ctx, store.GlobalAlertTargetKey, alertCfg, mailEnabled, allOffline, observedAt)
}

// EvaluateAlertForKey 在单事务内更新指定 target_key（全局或单子服）的告警状态机。
func (s *Service) EvaluateAlertForKey(ctx context.Context, targetKey string, alertCfg AlertRuntimeConfig, mailEnabled bool, allOffline bool, observedAt time.Time) (string, time.Time, error) {
	if s == nil || s.db == nil {
		return "", time.Time{}, errors.New("status service 未初始化")
	}
	targetKey = strings.TrimSpace(targetKey)
	if targetKey == "" {
		targetKey = store.GlobalAlertTargetKey
	}
	if alertCfg.AlertAfter <= 0 {
		alertCfg.AlertAfter = 2 * time.Minute
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", time.Time{}, err
	}
	defer tx.Rollback()
	var startValue, sentValue sql.NullInt64
	err = tx.QueryRowContext(ctx, "SELECT outage_started_at,alert_sent_at FROM status_alert_state WHERE target_key=?", targetKey).Scan(&startValue, &sentValue)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", time.Time{}, err
	}
	var outageStartedAt time.Time
	if startValue.Valid {
		outageStartedAt = time.UnixMilli(startValue.Int64)
	}
	var alertSentAt sql.NullInt64
	if sentValue.Valid {
		alertSentAt = sentValue
	}
	var event string
	eventOutageStartedAt := outageStartedAt
	nowMillis := observedAt.UnixMilli()
	if allOffline {
		if outageStartedAt.IsZero() {
			outageStartedAt = observedAt
		}
		eventOutageStartedAt = outageStartedAt
		channelsEnabled := (mailEnabled && alertCfg.EmailEnabled && strings.TrimSpace(alertCfg.Email) != "") ||
			(alertCfg.WebhookEnabled && strings.TrimSpace(alertCfg.WebhookURL) != "")
		if !alertSentAt.Valid && channelsEnabled && observedAt.Sub(outageStartedAt) >= alertCfg.AlertAfter {
			alertSentAt = sql.NullInt64{Int64: nowMillis, Valid: true}
			event = "outage"
		}
	} else if !outageStartedAt.IsZero() {
		eventOutageStartedAt = outageStartedAt
		if alertSentAt.Valid && alertCfg.RecoveryEnabled {
			event = "recovery"
		}
		outageStartedAt = time.Time{}
		alertSentAt = sql.NullInt64{}
	}
	var startDB, sentDB any
	if !outageStartedAt.IsZero() {
		startDB = outageStartedAt.UnixMilli()
	}
	if alertSentAt.Valid {
		sentDB = alertSentAt.Int64
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO status_alert_state(target_key,outage_started_at,alert_sent_at,updated_at) VALUES(?,?,?,?)
		ON CONFLICT(target_key) DO UPDATE SET outage_started_at=excluded.outage_started_at,
		alert_sent_at=excluded.alert_sent_at,updated_at=excluded.updated_at`, targetKey, startDB, sentDB, nowMillis)
	if err != nil {
		return "", time.Time{}, err
	}
	if err := tx.Commit(); err != nil {
		return "", time.Time{}, err
	}
	return event, eventOutageStartedAt, nil
}

// ClearAlertSent 在离线告警所有已启用渠道均投递失败时回滚 alert_sent_at，确保下轮采样可自动补发。
func (s *Service) ClearAlertSent(ctx context.Context, targetKey string) error {
	if s == nil || s.db == nil {
		return errors.New("status service 未初始化")
	}
	targetKey = strings.TrimSpace(targetKey)
	if targetKey == "" {
		targetKey = store.GlobalAlertTargetKey
	}
	_, err := s.db.ExecContext(ctx,
		"UPDATE status_alert_state SET alert_sent_at = NULL, updated_at = ? WHERE target_key = ? AND outage_started_at IS NOT NULL",
		s.now().UnixMilli(), targetKey)
	return err
}

func resolveGroupServerID(targets []Target) string {
	serverID := ""
	for _, target := range targets {
		current := strings.TrimSpace(target.ServerID)
		if current == "" {
			return ""
		}
		if serverID == "" {
			serverID = current
		} else if !strings.EqualFold(serverID, current) {
			return ""
		}
	}
	return serverID
}

func formatAlertStateText(recovered bool, serverID string) string {
	if serverID != "" {
		if recovered {
			return fmt.Sprintf("子服 %s 线路状态已恢复", serverID)
		}
		return fmt.Sprintf("子服 %s 全部线路离线", serverID)
	}
	if recovered {
		return "线路状态已恢复"
	}
	return "全部线路离线"
}

// DispatchAlert 按配置向邮件渠道与 Webhook 渠道派发状态离线或恢复告警，并返回投递结果。
func (s *Service) DispatchAlert(ctx context.Context, alertCfg AlertRuntimeConfig, event string, outageStartedAt time.Time, targets []Target, opts AlertDispatchOptions) AlertDeliveryResult {
	recovered := event == "recovery"
	serverID := resolveGroupServerID(targets)
	state := formatAlertStateText(recovered, serverID)
	now := s.now()
	targetLines := make([]string, 0, len(targets))
	for _, target := range targets {
		targetLines = append(targetLines, FormatTargetLabel(target))
	}
	result := AlertDeliveryResult{}
	if opts.MailEnabled && alertCfg.EmailEnabled && strings.TrimSpace(alertCfg.Email) != "" && opts.SendEmail != nil {
		result.EmailAttempted = true
		if err := opts.SendEmail(ctx, recovered, state, outageStartedAt, now, targetLines); err != nil {
			result.LastError = err.Error()
			log.Printf("状态邮件告警发送失败: %v", err)
		} else {
			result.EmailOK = true
		}
	}
	if alertCfg.WebhookEnabled && strings.TrimSpace(alertCfg.WebhookURL) != "" {
		result.WebhookAttempted = true
		templateBody := alertCfg.WebhookOutageBody
		if recovered {
			templateBody = alertCfg.WebhookRecoveryBody
		}
		body, defaultContentType, err := BuildAlertWebhookPayload(event, outageStartedAt, now, targets, templateBody)
		if err != nil {
			result.LastError = err.Error()
			log.Printf("状态 Webhook 告警编码失败: %v", err)
		} else {
			statusCode, attempts, sendErr := SendAlertWebhookSignedWithRetry(ctx, alertCfg.WebhookURL, alertCfg.WebhookMethod, alertCfg.WebhookHeaders, body, defaultContentType, alertCfg.WebhookSecret, opts.AllowPrivateWebhook, opts.WebhookRetry)
			result.WebhookStatusCode = statusCode
			result.WebhookAttempts = attempts
			if sendErr != nil {
				result.LastError = sendErr.Error()
				log.Printf("状态 Webhook 告警发送失败（共尝试 %d 次）: %v", attempts, sendErr)
			} else if statusCode < 200 || statusCode >= 300 {
				result.LastError = fmt.Sprintf("HTTP %d", statusCode)
				log.Printf("状态 Webhook 告警返回 HTTP %d（共尝试 %d 次）", statusCode, attempts)
			} else {
				result.WebhookOK = true
			}
		}
	}
	targetKey := strings.TrimSpace(opts.TargetKey)
	if targetKey == "" {
		if serverID != "" {
			targetKey = "server:" + strings.ToLower(serverID)
		} else {
			targetKey = store.GlobalAlertTargetKey
		}
	}
	s.recordAlertDelivery(AlertDeliveryStatus{
		Event:             event,
		TargetKey:         targetKey,
		ServerID:          serverID,
		Delivered:         result.Delivered(),
		EmailAttempted:    result.EmailAttempted,
		EmailOK:           result.EmailOK,
		WebhookAttempted:  result.WebhookAttempted,
		WebhookOK:         result.WebhookOK,
		WebhookStatusCode: result.WebhookStatusCode,
		WebhookAttempts:   result.WebhookAttempts,
		LastError:         result.LastError,
		At:                now.UnixMilli(),
	})
	return result
}

// JSONStringEscapeInner 将字符串转义为可直接嵌入 JSON 字符串字面量内部的片段。
func JSONStringEscapeInner(value string) string {
	encoded, err := json.Marshal(value)
	if err != nil || len(encoded) < 2 {
		return value
	}
	return string(encoded[1 : len(encoded)-1])
}

// BuildAlertWebhookPayload 生成状态离线/恢复告警的 Webhook 请求体与默认 Content-Type。
func BuildAlertWebhookPayload(event string, outageStartedAt, now time.Time, targets []Target, customTemplate string) (string, string, error) {
	recovered := event == "recovery"
	serverID := resolveGroupServerID(targets)
	status := "offline"
	state := formatAlertStateText(recovered, serverID)
	recoveredAt := ""
	if recovered {
		status = "recovered"
		recoveredAt = now.Format(time.RFC3339)
	}
	alertTargets := make([]map[string]any, 0, len(targets))
	targetLines := make([]string, 0, len(targets))
	for _, target := range targets {
		targetLines = append(targetLines, FormatTargetLabel(target))
		entry := map[string]any{
			"name": target.Name, "host": target.Host, "port": target.Port,
		}
		if tid := strings.TrimSpace(target.ServerID); tid != "" {
			entry["serverId"] = tid
		}
		if target.RecordType == RecordTypeSRV {
			entry["recordType"] = RecordTypeSRV
			if target.ResolvedPort > 0 {
				entry["port"] = target.ResolvedPort
			}
			if target.ResolvedHost != "" {
				entry["resolvedHost"] = target.ResolvedHost
			}
			if target.ResolvedPort > 0 {
				entry["resolvedPort"] = target.ResolvedPort
			}
			entry["resolvedViaSRV"] = target.ResolvedViaSRV
		}
		alertTargets = append(alertTargets, entry)
	}
	trimmedTemplate := strings.TrimSpace(customTemplate)
	if trimmedTemplate == "" {
		payload := map[string]any{
			"event":           event,
			"status":          status,
			"state":           state,
			"time":            now.Format(time.RFC3339),
			"outageStartedAt": outageStartedAt.UnixMilli(),
			"targets":         alertTargets,
		}
		if serverID != "" {
			payload["serverId"] = serverID
		}
		if recovered {
			payload["recoveredAt"] = now.UnixMilli()
		}
		encoded, err := json.Marshal(payload)
		if err != nil {
			return "", "", err
		}
		return string(encoded), "application/json", nil
	}
	targetsJSONBytes, err := json.Marshal(alertTargets)
	if err != nil {
		return "", "", err
	}
	isJSONLike := strings.HasPrefix(trimmedTemplate, "{") || strings.HasPrefix(trimmedTemplate, "[")
	formatVar := func(v string) string {
		if isJSONLike {
			return JSONStringEscapeInner(v)
		}
		return v
	}
	replacer := strings.NewReplacer(
		"{{event}}", formatVar(event),
		"{{status}}", formatVar(status),
		"{{state}}", formatVar(state),
		"{{serverId}}", formatVar(serverID),
		"{{time}}", formatVar(now.Format(time.RFC3339)),
		"{{outageStartedAt}}", formatVar(outageStartedAt.Format(time.RFC3339)),
		"{{recoveredAt}}", formatVar(recoveredAt),
		"{{targets}}", formatVar(strings.Join(targetLines, "; ")),
		"{{targetsJson}}", string(targetsJSONBytes),
	)
	rendered := replacer.Replace(customTemplate)
	contentType := "text/plain; charset=utf-8"
	if isJSONLike {
		contentType = "application/json"
	}
	return rendered, contentType, nil
}

func isRetryableWebhookStatus(statusCode int) bool {
	return statusCode == http.StatusRequestTimeout || statusCode == http.StatusTooManyRequests || statusCode >= 500
}

func isNonRetryableWebhookError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "已拦截私网") ||
		strings.Contains(msg, "请求方法仅支持") ||
		strings.Contains(msg, "请求头") ||
		strings.Contains(msg, "告警请求无效")
}

// SignAlertWebhookPayload 计算出站告警 Webhook 的 HMAC-SHA256 签名（格式：sha256=<hex>）。
func SignAlertWebhookPayload(secret string, timestampUnix int64, body string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(strconv.FormatInt(timestampUnix, 10)))
	mac.Write([]byte("."))
	mac.Write([]byte(body))
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// SendAlertWebhookWithRetry 按 SSRF 安全策略发送告警 Webhook，并在遇到网络异常或 408/429/5xx 时执行有限次指数退避重试。
func SendAlertWebhookWithRetry(ctx context.Context, webhookURL, method, headersJSON, body, defaultContentType string, allowPrivate bool, retryCfg WebhookRetryConfig) (int, int, error) {
	return SendAlertWebhookSignedWithRetry(ctx, webhookURL, method, headersJSON, body, defaultContentType, "", allowPrivate, retryCfg)
}

// SendAlertWebhookSignedWithRetry 支持可选 HMAC-SHA256 签名并执行指数退避重试。
func SendAlertWebhookSignedWithRetry(ctx context.Context, webhookURL, method, headersJSON, body, defaultContentType, secret string, allowPrivate bool, retryCfg WebhookRetryConfig) (int, int, error) {
	maxAttempts := retryCfg.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = DefaultAlertWebhookMaxAttempts
	}
	baseBackoff := retryCfg.BaseBackoff
	if baseBackoff <= 0 {
		baseBackoff = DefaultAlertWebhookBaseBackoff
	}
	var lastStatus int
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		res, sendErr := SendAlertWebhookSignedDetailed(ctx, webhookURL, method, headersJSON, body, defaultContentType, secret, allowPrivate)
		lastStatus = res.StatusCode
		lastErr = sendErr
		if lastErr == nil && lastStatus >= 200 && lastStatus < 300 {
			return lastStatus, attempt, nil
		}
		if attempt == maxAttempts {
			return lastStatus, attempt, lastErr
		}
		if ctx.Err() != nil {
			return lastStatus, attempt, lastErr
		}
		if lastErr != nil {
			if isNonRetryableWebhookError(lastErr) {
				return lastStatus, attempt, lastErr
			}
		} else if !isRetryableWebhookStatus(lastStatus) {
			return lastStatus, attempt, nil
		}
		backoff := baseBackoff << (attempt - 1)
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return lastStatus, attempt, ctx.Err()
		case <-timer.C:
		}
	}
	return lastStatus, maxAttempts, lastErr
}

// WebhookSendResult 描述单次告警 Webhook HTTP 请求的状态码、耗时与响应摘要。
type WebhookSendResult struct {
	StatusCode  int
	BodySnippet string
	DurationMs  int64
}

func sanitizeWebhookBodySnippet(raw []byte) string {
	text := strings.TrimSpace(string(raw))
	if text == "" {
		return ""
	}
	text = strings.Join(strings.Fields(text), " ")
	runes := []rune(text)
	if len(runes) > 240 {
		return string(runes[:240]) + "..."
	}
	return text
}

// SendAlertWebhookDetailed 按 SSRF 安全策略发送告警 Webhook 请求并返回状态码、耗时及截断后的响应体摘要。
func SendAlertWebhookDetailed(ctx context.Context, webhookURL, method, headersJSON, body, defaultContentType string, allowPrivate bool) (WebhookSendResult, error) {
	return SendAlertWebhookSignedDetailed(ctx, webhookURL, method, headersJSON, body, defaultContentType, "", allowPrivate)
}

// SendAlertWebhookSignedDetailed 发送告警 Webhook，若配置了签名密钥则自动附带 X-GBC-Timestamp 与 X-GBC-Signature-256。
func SendAlertWebhookSignedDetailed(ctx context.Context, webhookURL, method, headersJSON, body, defaultContentType, secret string, allowPrivate bool) (WebhookSendResult, error) {
	normalizedMethod, err := ValidateAlertWebhookMethod(method)
	if err != nil {
		return WebhookSendResult{}, err
	}
	headers, err := ParseAlertWebhookHeadersMap(headersJSON)
	if err != nil {
		return WebhookSendResult{}, err
	}
	sendCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(sendCtx, normalizedMethod, webhookURL, strings.NewReader(body))
	if err != nil {
		return WebhookSendResult{}, errors.New("状态 Webhook 告警请求无效")
	}
	hasContentType := false
	for k, v := range headers {
		if strings.EqualFold(k, "Content-Type") {
			hasContentType = true
		}
		request.Header.Set(k, v)
	}
	if !hasContentType && defaultContentType != "" {
		request.Header.Set("Content-Type", defaultContentType)
	}
	if trimmedSecret := strings.TrimSpace(secret); trimmedSecret != "" {
		ts := time.Now().Unix()
		request.Header.Set("X-GBC-Timestamp", strconv.FormatInt(ts, 10))
		request.Header.Set("X-GBC-Signature-256", SignAlertWebhookPayload(trimmedSecret, ts, body))
	}
	transport := newSafeOutboundTransport(allowPrivate, "已拦截私网/本机 Webhook 目标（如需访问内网，请在后台安全防护中开启允许内网告警 Webhook）")
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Timeout:   10 * time.Second,
		Transport: transport,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	started := time.Now()
	response, err := client.Do(request)
	durationMs := time.Since(started).Milliseconds()
	if err != nil {
		return WebhookSendResult{DurationMs: durationMs}, err
	}
	snippetBytes, _ := io.ReadAll(io.LimitReader(response.Body, 512))
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	_ = response.Body.Close()
	return WebhookSendResult{
		StatusCode:  response.StatusCode,
		BodySnippet: sanitizeWebhookBodySnippet(snippetBytes),
		DurationMs:  durationMs,
	}, nil
}

// SendAlertWebhookWithPolicy 按 SSRF 安全策略发送告警 Webhook 请求（禁止自动跟随重定向）。
func SendAlertWebhookWithPolicy(ctx context.Context, webhookURL, method, headersJSON, body, defaultContentType string, allowPrivate bool) (int, error) {
	res, err := SendAlertWebhookDetailed(ctx, webhookURL, method, headersJSON, body, defaultContentType, allowPrivate)
	return res.StatusCode, err
}

// ValidateAlertEmail 校验状态告警邮箱格式。
func ValidateAlertEmail(value string) (string, error) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return "", nil
	}
	address, err := mail.ParseAddress(trimmed)
	if err != nil || address.Address != trimmed {
		return "", errors.New("状态告警邮箱地址无效")
	}
	return trimmed, nil
}

// ValidateAlertWebhook 校验状态告警 Webhook URL 格式。
func ValidateAlertWebhook(value string) (string, error) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return "", nil
	}
	parsed, err := url.ParseRequestURI(trimmed)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return "", errors.New("状态告警 Webhook 必须是 HTTP 或 HTTPS 地址")
	}
	return trimmed, nil
}

// ValidateAlertWebhookMethod 校验状态告警 Webhook 请求方法（仅允许 POST/PUT）。
func ValidateAlertWebhookMethod(value string) (string, error) {
	method := strings.ToUpper(strings.TrimSpace(value))
	if method == "" {
		return http.MethodPost, nil
	}
	switch method {
	case http.MethodPost, http.MethodPut:
		return method, nil
	default:
		return "", errors.New("状态告警 Webhook 请求方法仅支持 POST 或 PUT")
	}
}

// ParseAlertWebhookHeadersMap 解析并校验状态告警 Webhook 自定义请求头。
func ParseAlertWebhookHeadersMap(raw string) (map[string]string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "{}" {
		return map[string]string{}, nil
	}
	if len(trimmed) > 16*1024 {
		return nil, errors.New("状态告警 Webhook 请求头不能超过 16 KiB")
	}
	headers := make(map[string]string)
	if strings.HasPrefix(trimmed, "{") {
		if err := json.Unmarshal([]byte(trimmed), &headers); err != nil {
			return nil, errors.New("状态告警 Webhook 请求头 JSON 格式无效，请填写 JSON 对象或每行 Key: Value")
		}
	} else {
		for _, line := range strings.Split(strings.ReplaceAll(trimmed, "\r\n", "\n"), "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			colon := strings.Index(line, ":")
			if colon <= 0 {
				return nil, fmt.Errorf("状态告警 Webhook 请求头格式无效: %q（应为 Key: Value）", line)
			}
			k := strings.TrimSpace(line[:colon])
			v := strings.TrimSpace(line[colon+1:])
			headers[k] = v
		}
	}
	if len(headers) > 20 {
		return nil, errors.New("状态告警 Webhook 自定义请求头不能超过 20 项")
	}
	normalized := make(map[string]string, len(headers))
	for k, v := range headers {
		key := strings.TrimSpace(k)
		val := strings.TrimSpace(v)
		if key == "" || strings.ContainsAny(key, " \t\r\n:") || strings.ContainsAny(val, "\r\n") {
			return nil, fmt.Errorf("状态告警 Webhook 请求头 %q 包含非法字符", key)
		}
		if strings.EqualFold(key, "Host") || strings.EqualFold(key, "Content-Length") {
			return nil, fmt.Errorf("状态告警 Webhook 请求头不允许覆写 %s", key)
		}
		normalized[key] = val
	}
	return normalized, nil
}

// ValidateAlertWebhookHeaders 校验并规范化状态告警 Webhook 自定义请求头 JSON。
func ValidateAlertWebhookHeaders(value string) (string, error) {
	headers, err := ParseAlertWebhookHeadersMap(value)
	if err != nil {
		return "", err
	}
	if len(headers) == 0 {
		return "", nil
	}
	encoded, err := json.Marshal(headers)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

// ValidateAlertWebhookBody 校验状态告警 Webhook 自定义消息模板大小。
func ValidateAlertWebhookBody(value string) (string, error) {
	if len(value) > 32*1024 {
		return "", errors.New("状态告警 Webhook 消息模板不能超过 32 KiB")
	}
	return value, nil
}
