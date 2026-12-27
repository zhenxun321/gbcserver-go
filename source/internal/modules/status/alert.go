package status

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/mail"
	"net/url"
	"strings"
	"time"

	"gbcserver/source/internal/store"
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
	WebhookOutageBody   string
	WebhookRecoveryBody string
	RecoveryEnabled     bool
}

// AlertDispatchOptions 描述告警派发时的外部渠道策略与邮件发送回调。
type AlertDispatchOptions struct {
	MailEnabled         bool
	AllowPrivateWebhook bool
	SendEmail           func(ctx context.Context, recovered bool, state string, outageStartedAt, now time.Time, targetLines []string) error
}

// EvaluateAlert 在单事务内更新全局状态告警状态机，返回应触发的告警事件（"outage" / "recovery" / ""）。
func (s *Service) EvaluateAlert(ctx context.Context, alertCfg AlertRuntimeConfig, mailEnabled bool, allOffline bool, observedAt time.Time) (string, time.Time, error) {
	if s == nil || s.db == nil {
		return "", time.Time{}, errors.New("status service 未初始化")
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
	err = tx.QueryRowContext(ctx, "SELECT outage_started_at,alert_sent_at FROM status_alert_state WHERE target_key=?", store.GlobalAlertTargetKey).Scan(&startValue, &sentValue)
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
		alert_sent_at=excluded.alert_sent_at,updated_at=excluded.updated_at`, store.GlobalAlertTargetKey, startDB, sentDB, nowMillis)
	if err != nil {
		return "", time.Time{}, err
	}
	if err := tx.Commit(); err != nil {
		return "", time.Time{}, err
	}
	return event, eventOutageStartedAt, nil
}

// DispatchAlert 按配置向邮件渠道与 Webhook 渠道派发状态离线或恢复告警。
func (s *Service) DispatchAlert(ctx context.Context, alertCfg AlertRuntimeConfig, event string, outageStartedAt time.Time, targets []Target, opts AlertDispatchOptions) {
	recovered := event == "recovery"
	state := "全部线路离线"
	if recovered {
		state = "线路状态已恢复"
	}
	now := s.now()
	targetLines := make([]string, 0, len(targets))
	for _, target := range targets {
		targetLines = append(targetLines, FormatTargetLabel(target))
	}
	if opts.MailEnabled && alertCfg.EmailEnabled && strings.TrimSpace(alertCfg.Email) != "" && opts.SendEmail != nil {
		if err := opts.SendEmail(ctx, recovered, state, outageStartedAt, now, targetLines); err != nil {
			log.Printf("状态邮件告警发送失败: %v", err)
		}
	}
	if alertCfg.WebhookEnabled && strings.TrimSpace(alertCfg.WebhookURL) != "" {
		templateBody := alertCfg.WebhookOutageBody
		if recovered {
			templateBody = alertCfg.WebhookRecoveryBody
		}
		body, defaultContentType, err := BuildAlertWebhookPayload(event, outageStartedAt, now, targets, templateBody)
		if err != nil {
			log.Printf("状态 Webhook 告警编码失败: %v", err)
			return
		}
		statusCode, err := SendAlertWebhookWithPolicy(ctx, alertCfg.WebhookURL, alertCfg.WebhookMethod, alertCfg.WebhookHeaders, body, defaultContentType, opts.AllowPrivateWebhook)
		if err != nil {
			log.Printf("状态 Webhook 告警发送失败: %v", err)
			return
		}
		if statusCode < 200 || statusCode >= 300 {
			log.Printf("状态 Webhook 告警返回 HTTP %d", statusCode)
		}
	}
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
	status := "offline"
	state := "全部线路离线"
	recoveredAt := ""
	if recovered {
		status = "recovered"
		state = "线路状态已恢复"
		recoveredAt = now.Format(time.RFC3339)
	}
	alertTargets := make([]map[string]any, 0, len(targets))
	targetLines := make([]string, 0, len(targets))
	for _, target := range targets {
		targetLines = append(targetLines, FormatTargetLabel(target))
		entry := map[string]any{
			"name": target.Name, "host": target.Host, "port": target.Port,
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

// SendAlertWebhookWithPolicy 按 SSRF 安全策略发送告警 Webhook 请求（禁止自动跟随重定向）。
func SendAlertWebhookWithPolicy(ctx context.Context, webhookURL, method, headersJSON, body, defaultContentType string, allowPrivate bool) (int, error) {
	normalizedMethod, err := ValidateAlertWebhookMethod(method)
	if err != nil {
		return 0, err
	}
	headers, err := ParseAlertWebhookHeadersMap(headersJSON)
	if err != nil {
		return 0, err
	}
	sendCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(sendCtx, normalizedMethod, webhookURL, strings.NewReader(body))
	if err != nil {
		return 0, errors.New("状态 Webhook 告警请求无效")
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
	transport := newSafeOutboundTransport(allowPrivate, "已拦截私网/本机 Webhook 目标（如需访问内网，请在后台安全防护中开启允许内网告警 Webhook）")
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Timeout:   10 * time.Second,
		Transport: transport,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	response, err := client.Do(request)
	if err != nil {
		return 0, err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	_ = response.Body.Close()
	return response.StatusCode, nil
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
