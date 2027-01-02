package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"log"
	"strings"
	"time"

	"gbcserver/source/internal/modules/status"
	"gbcserver/source/internal/plugin"
)

func (s *Server) pluginStatuses() []plugin.EndpointStatus {
	if s == nil || s.Config.PluginStatusProvider == nil {
		return []plugin.EndpointStatus{}
	}
	items := s.Config.PluginStatusProvider()
	if len(items) == 0 {
		return []plugin.EndpointStatus{}
	}
	copied := make([]plugin.EndpointStatus, len(items))
	copy(copied, items)
	return copied
}

// DispatchPluginAlert 复用现有状态告警的邮件与 Webhook 渠道，发送内网插件监听持续未就绪或恢复通知。
func (s *Server) DispatchPluginAlert(ctx context.Context, event plugin.AlertEvent) {
	if s == nil {
		return
	}
	alertCfg := s.loadStatusAlertRuntimeConfig(ctx)
	recovered := event.Event == "recovery"
	if recovered && !alertCfg.RecoveryEnabled {
		return
	}
	now := event.OccurredAt
	if now.IsZero() {
		now = time.Now()
	}
	failedSince := event.FailedSince
	if failedSince.IsZero() && event.Endpoint.FailedSince > 0 {
		failedSince = time.UnixMilli(event.Endpoint.FailedSince)
	}
	name := strings.TrimSpace(event.Endpoint.Name)
	if name == "" {
		name = strings.TrimSpace(event.Endpoint.Key)
	}
	if name == "" {
		name = "内网插件服务"
	}
	address := strings.TrimSpace(event.Endpoint.Address)
	targetLabel := name
	if address != "" {
		targetLabel = fmt.Sprintf("%s (%s)", name, address)
	}
	lastError := strings.TrimSpace(event.Endpoint.LastError)

	if s.isMailEnabled(ctx) && alertCfg.EmailEnabled && strings.TrimSpace(alertCfg.Email) != "" {
		sender, senderErr := s.resolveLiveMailSender(ctx)
		if senderErr != nil {
			log.Printf("插件监听邮件告警发送失败：%v", senderErr)
		} else {
			message := buildPluginAlertMailMessage(alertCfg.Email, recovered, event.Endpoint.Listening, name, targetLabel, lastError, failedSince, now)
			sendCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
			var sendErr error
			if rich, ok := sender.(RichMailSender); ok {
				sendErr = rich.SendMessage(sendCtx, message)
			} else {
				sendErr = sender.Send(sendCtx, message.To, message.Subject, message.TextBody)
			}
			if sendErr != nil {
				log.Printf("插件监听邮件告警发送失败: %v", sendErr)
			}
			cancel()
		}
	}

	if alertCfg.WebhookEnabled && strings.TrimSpace(alertCfg.WebhookURL) != "" {
		templateBody := alertCfg.WebhookOutageBody
		if recovered {
			templateBody = alertCfg.WebhookRecoveryBody
		}
		body, defaultContentType, err := buildPluginAlertWebhookPayload(event, name, address, targetLabel, lastError, failedSince, now, templateBody)
		if err != nil {
			log.Printf("插件监听 Webhook 告警编码失败: %v", err)
			return
		}
		allowPrivate := s.securityPolicy(ctx).AllowPrivateAlertWebhook
		statusCode, attempts, err := sendStatusAlertWebhookSignedWithRetry(ctx, alertCfg.WebhookURL, alertCfg.WebhookMethod, alertCfg.WebhookHeaders, body, defaultContentType, alertCfg.WebhookSecret, allowPrivate, status.WebhookRetryConfig{})
		if err != nil {
			log.Printf("插件监听 Webhook 告警发送失败（共尝试 %d 次）: %v", attempts, err)
			return
		}
		if statusCode < 200 || statusCode >= 300 {
			log.Printf("插件监听 Webhook 告警返回 HTTP %d（共尝试 %d 次）", statusCode, attempts)
		}
	}
}

func buildPluginAlertMailMessage(to string, recovered, listening bool, name, targetLabel, lastError string, failedSince, now time.Time) MailMessage {
	failedText := ""
	if !failedSince.IsZero() {
		failedText = failedSince.Format(time.RFC3339)
	}
	nowText := now.Format(time.RFC3339)
	if recovered {
		subject := fmt.Sprintf("[GBC Server] 插件监听恢复：%s 已就绪", name)
		leadText := "GBC Server 内网插件监听已恢复就绪。"
		if listening {
			subject = fmt.Sprintf("[GBC Server] MC 插件握手恢复：%s 已就绪", name)
			leadText = "GBC Server 内网插件已与 MC 服务端完成握手并恢复就绪。"
		}
		var textLines []string
		textLines = append(textLines, leadText)
		textLines = append(textLines, "插件端口："+targetLabel)
		if failedText != "" {
			textLines = append(textLines, "异常开始时间："+failedText)
		}
		textLines = append(textLines, "恢复时间："+nowText)
		htmlBody := fmt.Sprintf(
			"<p>%s</p><p><strong>插件端口：</strong>%s</p>",
			html.EscapeString(leadText),
			html.EscapeString(targetLabel),
		)
		if failedText != "" {
			htmlBody += fmt.Sprintf("<p><strong>异常开始时间：</strong>%s</p>", html.EscapeString(failedText))
		}
		htmlBody += fmt.Sprintf("<p><strong>恢复时间：</strong>%s</p>", html.EscapeString(nowText))
		return MailMessage{
			To:       to,
			Subject:  subject,
			TextBody: strings.Join(textLines, "\n"),
			HTMLBody: htmlBody,
		}
	}

	subject := fmt.Sprintf("[GBC Server] 插件监听告警：%s 持续未就绪", name)
	leadText := "GBC Server 内网插件监听持续未就绪，Web 服务正常运行，后台仍在每 15 秒自动重试。"
	if listening {
		subject = fmt.Sprintf("[GBC Server] MC 插件握手告警：%s 未完成握手", name)
		leadText = "GBC Server 内网插件端口已正常监听，但持续未收到 MC 插件握手/心跳，请检查 MC 服务端或 GBCPlugin 配置。"
	}
	var textLines []string
	textLines = append(textLines, leadText)
	textLines = append(textLines, "插件端口："+targetLabel)
	if failedText != "" {
		textLines = append(textLines, "异常开始时间："+failedText)
	}
	textLines = append(textLines, "告警时间："+nowText)
	if lastError != "" {
		textLines = append(textLines, "最近错误："+lastError)
	}
	htmlBody := fmt.Sprintf(
		"<p>%s</p><p><strong>插件端口：</strong>%s</p>",
		html.EscapeString(leadText),
		html.EscapeString(targetLabel),
	)
	if failedText != "" {
		htmlBody += fmt.Sprintf("<p><strong>异常开始时间：</strong>%s</p>", html.EscapeString(failedText))
	}
	htmlBody += fmt.Sprintf("<p><strong>告警时间：</strong>%s</p>", html.EscapeString(nowText))
	if lastError != "" {
		htmlBody += fmt.Sprintf("<p><strong>最近错误：</strong>%s</p>", html.EscapeString(lastError))
	}
	return MailMessage{
		To:       to,
		Subject:  subject,
		TextBody: strings.Join(textLines, "\n"),
		HTMLBody: htmlBody,
	}
}

func buildPluginAlertWebhookPayload(event plugin.AlertEvent, name, address, targetLabel, lastError string, failedSince, now time.Time, customTemplate string) (string, string, error) {
	recovered := event.Event == "recovery"
	eventName := "plugin_outage"
	status := "offline"
	state := "插件监听持续未就绪"
	if event.Endpoint.Listening {
		state = "MC 插件握手持续未就绪"
	}
	recoveredAt := ""
	if recovered {
		eventName = "plugin_recovery"
		status = "recovered"
		state = "插件监听已恢复就绪"
		if event.Endpoint.Listening {
			state = "MC 插件已恢复握手就绪"
		}
		recoveredAt = now.Format(time.RFC3339)
	}
	targetEntry := map[string]any{
		"key":       event.Endpoint.Key,
		"name":      name,
		"address":   address,
		"listening": event.Endpoint.Listening,
		"ready":     recovered,
	}
	if event.Endpoint.LastHandshakeAt > 0 {
		targetEntry["lastHandshakeAt"] = event.Endpoint.LastHandshakeAt
	}
	if lastError != "" && !recovered {
		targetEntry["error"] = lastError
	}
	alertTargets := []map[string]any{targetEntry}
	targetSummary := targetLabel
	if lastError != "" && !recovered {
		targetSummary = fmt.Sprintf("%s: %s", targetLabel, lastError)
	}

	serverID := strings.TrimSpace(event.Endpoint.Key)
	if serverID == "" {
		serverID = "plugin"
	}
	trimmedTemplate := strings.TrimSpace(customTemplate)
	if trimmedTemplate == "" {
		payload := map[string]any{
			"event":           eventName,
			"category":        "plugin",
			"serverId":        serverID,
			"status":          status,
			"state":           state,
			"time":            now.Format(time.RFC3339),
			"outageStartedAt": failedSince.UnixMilli(),
			"endpoint":        targetEntry,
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
			return jsonStringEscapeInner(v)
		}
		return v
	}
	outageStartedText := ""
	if !failedSince.IsZero() {
		outageStartedText = failedSince.Format(time.RFC3339)
	}
	replacer := strings.NewReplacer(
		"{{event}}", formatVar(eventName),
		"{{status}}", formatVar(status),
		"{{state}}", formatVar(state),
		"{{serverId}}", formatVar(serverID),
		"{{time}}", formatVar(now.Format(time.RFC3339)),
		"{{outageStartedAt}}", formatVar(outageStartedText),
		"{{recoveredAt}}", formatVar(recoveredAt),
		"{{targets}}", formatVar(targetSummary),
		"{{targetsJson}}", string(targetsJSONBytes),
	)
	rendered := replacer.Replace(customTemplate)
	contentType := "text/plain; charset=utf-8"
	if isJSONLike {
		contentType = "application/json"
	}
	return rendered, contentType, nil
}
