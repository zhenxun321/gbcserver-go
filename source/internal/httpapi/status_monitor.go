package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	statusmod "gbcserver/source/internal/modules/status"
)

const (
	statusHistoryWindow      = statusmod.DefaultHistoryWindow
	statusHistoryLimit       = statusmod.DefaultHistoryLimit
	statusProbeWorkers       = statusmod.DefaultProbeWorkers
	minStatusMonitorInterval = statusmod.MinMonitorInterval
	maxStatusMonitorInterval = statusmod.MaxMonitorInterval
)

type statusTarget = statusmod.Target
type statusHistoryPoint = statusmod.HistoryPoint
type statusHistorySummary = statusmod.HistorySummary
type statusAlertRuntimeConfig = statusmod.AlertRuntimeConfig

var (
	statusIntValue                    = statusmod.IntValue
	formatStatusTargetLabel           = statusmod.FormatTargetLabel
	jsonStringEscapeInner             = statusmod.JSONStringEscapeInner
	buildStatusAlertWebhookPayload    = statusmod.BuildAlertWebhookPayload
	sendStatusAlertWebhookWithPolicy  = statusmod.SendAlertWebhookWithPolicy
	validateStatusAlertEmail          = statusmod.ValidateAlertEmail
	validateStatusAlertWebhook        = statusmod.ValidateAlertWebhook
	validateStatusAlertWebhookMethod  = statusmod.ValidateAlertWebhookMethod
	parseStatusAlertWebhookHeadersMap = statusmod.ParseAlertWebhookHeadersMap
	validateStatusAlertWebhookHeaders = statusmod.ValidateAlertWebhookHeaders
	validateStatusAlertWebhookBody    = statusmod.ValidateAlertWebhookBody
)

// StartStatusMonitor 在服务启动时立即采样，之后按配置间隔轮询状态目标。
func (s *Server) StartStatusMonitor(ctx context.Context) error {
	if s == nil || s.status == nil {
		return errors.New("status service 未初始化")
	}
	return s.status.StartMonitor(ctx, statusmod.MonitorHooks{
		IsEnabled: s.isStatusMonitorEnabled,
		Interval:  s.statusMonitorInterval,
		Sample:    s.sampleStatusTargets,
	})
}

// StopStatusMonitor 停止状态监控 Worker 并等待其退出。
// StopStatusMonitor stops the status monitor worker and waits for completion.
func (s *Server) StopStatusMonitor(ctx context.Context) error {
	if s == nil || s.status == nil {
		return nil
	}
	return s.status.StopMonitor(ctx)
}

func (s *Server) statusMonitorRunning() bool {
	if s == nil || s.status == nil {
		return false
	}
	return s.status.MonitorRunning()
}

func (s *Server) statusMonitorStartTime() int64 {
	if s == nil || s.status == nil {
		return 0
	}
	return s.status.MonitorStartedAt()
}

func (s *Server) statusMonitorInterval(ctx context.Context) time.Duration {
	if s.DB != nil {
		if raw, ok, err := s.configStore.Get(ctx, "statusMonitorInterval"); err == nil && ok {
			if d, parseErr := time.ParseDuration(strings.TrimSpace(raw)); parseErr == nil && d >= minStatusMonitorInterval && d <= maxStatusMonitorInterval {
				return d
			}
		}
	}
	if s.Config.StatusMonitorInterval > 0 {
		return s.Config.StatusMonitorInterval
	}
	return time.Minute
}

func (s *Server) notifyStatusMonitorConfigChanged() {
	if s == nil || s.status == nil {
		return
	}
	s.status.NotifyConfigChanged()
}

func (s *Server) statusProbeOptions() statusmod.ProbeOptions {
	apis := make([]statusmod.APIConfig, 0, len(s.Config.StatusAPIs))
	for _, api := range s.Config.StatusAPIs {
		apis = append(apis, statusmod.APIConfig{
			Name:        api.Name,
			URLTemplate: api.URLTemplate,
		})
	}
	return statusmod.ProbeOptions{
		Timeout:   s.Config.StatusTimeout,
		APIs:      apis,
		SRVLookup: s.Config.SRVLookup,
		FallbackTransportFactory: func() *http.Transport {
			return newSafeOutboundTransport(false, "已拦截私网或本机状态 API 目标")
		},
	}
}

func (s *Server) statusProbeTimeout(target statusTarget) time.Duration {
	if s == nil || s.status == nil {
		return (&statusmod.Service{}).ProbeTimeout(target, s.statusProbeOptions())
	}
	return s.status.ProbeTimeout(target, s.statusProbeOptions())
}

func (s *Server) sampleStatusTargets(ctx context.Context) error {
	if !s.isStatusMonitorEnabled(ctx) {
		return nil
	}
	targets, err := s.statusTargets(ctx)
	if err != nil || len(targets) == 0 {
		return err
	}
	updatedTargets, allOffline, checkedAt, err := s.status.SampleTargets(ctx, targets, s.statusProbeOptions())
	if err != nil {
		return err
	}
	event, outageStartedAt, err := s.evaluateStatusAlert(ctx, allOffline, checkedAt)
	if err != nil {
		return err
	}
	if event != "" {
		s.dispatchStatusAlert(ctx, event, outageStartedAt, updatedTargets)
	}
	return nil
}

func (s *Server) statusTargets(ctx context.Context) ([]statusTarget, error) {
	hostCounts := make(map[string]int, len(s.Config.StatusServers))
	for _, configured := range s.Config.StatusServers {
		recordType, err := NormalizeStatusRecordType(configured.RecordType)
		if err != nil {
			recordType = StatusRecordTypeA
		}
		if recordType != StatusRecordTypeSRV {
			hostCounts[configured.Host]++
		}
	}
	// 一次性通过只读连接加载全部端口映射，避免每个监控目标在写连接池上循环查询。
	portMap := make(map[string]int, len(s.Config.StatusServers))
	if rows, err := s.readDB().QueryContext(ctx, "SELECT key, port FROM ports"); err == nil {
		for rows.Next() {
			var k string
			var p int
			if scanErr := rows.Scan(&k, &p); scanErr == nil {
				portMap[k] = p
			}
		}
		rows.Close()
	}

	targets := make([]statusTarget, 0, len(s.Config.StatusServers))
	for _, configured := range s.Config.StatusServers {
		recordType, err := NormalizeStatusRecordType(configured.RecordType)
		if err != nil {
			recordType = StatusRecordTypeA
		}
		if recordType == StatusRecordTypeSRV {
			fallbackPort := configured.DefaultPort
			if fallbackPort < 0 || fallbackPort > 65535 {
				fallbackPort = 0
			}
			key := "srv:" + strings.ToLower(strings.TrimSpace(configured.Host))
			targets = append(targets, statusTarget{
				Name:       configured.Name,
				Host:       configured.Host,
				Port:       fallbackPort,
				RecordType: StatusRecordTypeSRV,
				ServerID:   strings.TrimSpace(configured.ServerID),
				Key:        key,
			})
			continue
		}
		port := configured.DefaultPort
		if p, ok := portMap[configured.Name]; ok {
			port = p
		} else if hostCounts[configured.Host] == 1 {
			if p, ok := portMap[configured.Host]; ok {
				port = p
			}
		}
		key := net.JoinHostPort(configured.Host, strconv.Itoa(port))
		targets = append(targets, statusTarget{
			Name:       configured.Name,
			Host:       configured.Host,
			Port:       port,
			RecordType: StatusRecordTypeA,
			ServerID:   strings.TrimSpace(configured.ServerID),
			Key:        key,
		})
	}
	return targets, nil
}

func (s *Server) resolveStatusTarget(ctx context.Context, target statusTarget) (string, int, bool, error) {
	return s.status.ResolveTarget(ctx, target, s.statusProbeOptions())
}

func (s *Server) persistStatusSample(ctx context.Context, target statusTarget, data map[string]any, checkedAt time.Time) error {
	if s == nil || s.status == nil {
		return errors.New("status service 未初始化")
	}
	return s.status.PersistSample(ctx, target, data, checkedAt)
}

func (s *Server) latestStatusSample(ctx context.Context, key string) (map[string]any, int64, error) {
	if s == nil || s.status == nil {
		return nil, 0, errors.New("status service 未初始化")
	}
	return s.status.LatestSample(ctx, key)
}

func (s *Server) statusHistory(ctx context.Context, key string, now time.Time) (statusHistorySummary, error) {
	if s == nil || s.status == nil {
		return statusHistorySummary{}, errors.New("status service 未初始化")
	}
	return s.status.History(ctx, key, now)
}

func (s *Server) loadStatusAlertRuntimeConfig(ctx context.Context) statusAlertRuntimeConfig {
	cfg := statusAlertRuntimeConfig{
		AlertAfter:          s.Config.StatusAlertAfter,
		EmailEnabled:        s.Config.StatusAlertEmailEnabled,
		Email:               s.Config.StatusAlertEmail,
		WebhookEnabled:      s.Config.StatusAlertWebhookEnabled,
		WebhookURL:          s.Config.StatusAlertWebhookURL,
		WebhookMethod:       s.Config.StatusAlertWebhookMethod,
		WebhookHeaders:      s.Config.StatusAlertWebhookHeaders,
		WebhookOutageBody:   s.Config.StatusAlertWebhookOutageBody,
		WebhookRecoveryBody: s.Config.StatusAlertWebhookRecoveryBody,
		RecoveryEnabled:     s.Config.StatusAlertRecoveryEnabled,
	}
	if cfg.AlertAfter <= 0 {
		cfg.AlertAfter = 2 * time.Minute
	}
	if strings.TrimSpace(cfg.WebhookMethod) == "" {
		cfg.WebhookMethod = http.MethodPost
	}
	if s.DB == nil {
		return cfg
	}
	if raw, ok, err := s.configStore.Get(ctx, "statusAlertAfter"); err == nil && ok {
		if d, parseErr := time.ParseDuration(strings.TrimSpace(raw)); parseErr == nil && d >= 5*time.Second && d <= 30*24*time.Hour {
			cfg.AlertAfter = d
		}
	}
	if raw, ok, err := s.configStore.Get(ctx, "statusAlertEmailEnabled"); err == nil && ok {
		if b, parseErr := strconv.ParseBool(strings.TrimSpace(raw)); parseErr == nil {
			cfg.EmailEnabled = b
		}
	}
	if raw, ok, err := s.configStore.Get(ctx, "statusAlertEmail"); err == nil && ok {
		cfg.Email = strings.TrimSpace(raw)
	}
	if raw, ok, err := s.configStore.Get(ctx, "statusAlertWebhookEnabled"); err == nil && ok {
		if b, parseErr := strconv.ParseBool(strings.TrimSpace(raw)); parseErr == nil {
			cfg.WebhookEnabled = b
		}
	}
	if raw, ok, err := s.configStore.Get(ctx, "statusAlertWebhookURL"); err == nil && ok {
		cfg.WebhookURL = strings.TrimSpace(raw)
	}
	if raw, ok, err := s.configStore.Get(ctx, "statusAlertWebhookMethod"); err == nil && ok && strings.TrimSpace(raw) != "" {
		if method, methodErr := validateStatusAlertWebhookMethod(raw); methodErr == nil {
			cfg.WebhookMethod = method
		}
	}
	if raw, ok, err := s.configStore.Get(ctx, "statusAlertWebhookHeaders"); err == nil && ok {
		cfg.WebhookHeaders = strings.TrimSpace(raw)
	}
	if raw, ok, err := s.configStore.Get(ctx, "statusAlertWebhookOutageBody"); err == nil && ok {
		cfg.WebhookOutageBody = raw
	}
	if raw, ok, err := s.configStore.Get(ctx, "statusAlertWebhookRecoveryBody"); err == nil && ok {
		cfg.WebhookRecoveryBody = raw
	}
	if raw, ok, err := s.configStore.Get(ctx, "statusAlertRecoveryEnabled"); err == nil && ok {
		if b, parseErr := strconv.ParseBool(strings.TrimSpace(raw)); parseErr == nil {
			cfg.RecoveryEnabled = b
		}
	}
	return cfg
}

func (s *Server) evaluateStatusAlert(ctx context.Context, allOffline bool, observedAt time.Time) (string, time.Time, error) {
	if s == nil || s.status == nil {
		return "", time.Time{}, errors.New("status service 未初始化")
	}
	alertCfg := s.loadStatusAlertRuntimeConfig(ctx)
	return s.status.EvaluateAlert(ctx, alertCfg, s.isMailEnabled(ctx), allOffline, observedAt)
}

func (s *Server) dispatchStatusAlert(ctx context.Context, event string, outageStartedAt time.Time, targets []statusTarget) {
	if s == nil || s.status == nil {
		return
	}
	alertCfg := s.loadStatusAlertRuntimeConfig(ctx)
	s.status.DispatchAlert(ctx, alertCfg, event, outageStartedAt, targets, statusmod.AlertDispatchOptions{
		MailEnabled:         s.isMailEnabled(ctx),
		AllowPrivateWebhook: s.securityPolicy(ctx).AllowPrivateAlertWebhook,
		SendEmail: func(sendCtx context.Context, recovered bool, state string, startedAt, now time.Time, targetLines []string) error {
			sender, senderErr := s.resolveLiveMailSender(sendCtx)
			if senderErr != nil {
				return senderErr
			}
			scene := mailSceneStatusOutage
			if recovered {
				scene = mailSceneStatusRecovery
			}
			rendered := s.renderMailForScene(sendCtx, scene, map[string]string{
				"state":           state,
				"outageStartedAt": startedAt.Format(time.RFC3339),
				"recoveredAt":     now.Format(time.RFC3339),
				"targetsText":     formatAlertTargetsText(targetLines),
				"targetsHtml":     formatAlertTargetsHTML(targetLines),
			})
			rendered.To = alertCfg.Email
			mailCtx, cancel := context.WithTimeout(sendCtx, 12*time.Second)
			defer cancel()
			if rich, ok := sender.(RichMailSender); ok {
				return rich.SendMessage(mailCtx, rendered)
			}
			return sender.Send(mailCtx, rendered.To, rendered.Subject, rendered.TextBody)
		},
	})
}

func (s *Server) handleAdminAlertWebhookTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if _, ok := s.authenticateAdminRequest(w, r, adminScopeConfig); !ok {
		return
	}
	var input struct {
		Event        string `json:"event"`
		URL          string `json:"url"`
		Method       string `json:"method"`
		Headers      string `json:"headers"`
		OutageBody   string `json:"outageBody"`
		RecoveryBody string `json:"recoveryBody"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 128*1024)).Decode(&input); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "请求格式无效"})
		return
	}
	event := strings.TrimSpace(input.Event)
	if event == "" {
		event = "outage"
	}
	if event != "outage" && event != "recovery" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "测试事件必须是 outage 或 recovery"})
		return
	}
	saved := s.loadStatusAlertRuntimeConfig(r.Context())
	targetURL := strings.TrimSpace(input.URL)
	if targetURL == "" {
		targetURL = strings.TrimSpace(saved.WebhookURL)
	}
	if targetURL == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "请先填写并保存有效的 Webhook 地址"})
		return
	}
	if _, err := validateStatusAlertWebhook(targetURL); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": err.Error()})
		return
	}
	method := strings.TrimSpace(input.Method)
	if method == "" {
		method = saved.WebhookMethod
	}
	normalizedMethod, err := validateStatusAlertWebhookMethod(method)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": err.Error()})
		return
	}
	rawHeaders := strings.TrimSpace(input.Headers)
	if rawHeaders == "" {
		rawHeaders = saved.WebhookHeaders
	}
	normalizedHeaders, err := validateStatusAlertWebhookHeaders(rawHeaders)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": err.Error()})
		return
	}
	templateBody := input.OutageBody
	if event == "recovery" {
		templateBody = input.RecoveryBody
	}
	if strings.TrimSpace(templateBody) == "" {
		if event == "recovery" {
			templateBody = saved.WebhookRecoveryBody
		} else {
			templateBody = saved.WebhookOutageBody
		}
	}
	if _, err := validateStatusAlertWebhookBody(templateBody); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": err.Error()})
		return
	}
	now := time.Now()
	sampleTargets := []statusTarget{
		{Name: "电信线路", Host: "mc.example.com", Port: 25565, RecordType: StatusRecordTypeSRV, ResolvedHost: "node1.example.com", ResolvedPort: 25575, ResolvedViaSRV: true},
		{Name: "直连线路", Host: "v4.example.com", Port: 25565, RecordType: StatusRecordTypeA},
	}
	body, defaultContentType, err := buildStatusAlertWebhookPayload(event, now.Add(-3*time.Minute), now, sampleTargets, templateBody)
	if err != nil {
		log.Printf("status alert webhook test payload build failed: %v", err)
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "测试消息编码失败，请检查模板配置与服务端日志"})
		return
	}
	allowPrivate := s.securityPolicy(r.Context()).AllowPrivateAlertWebhook
	statusCode, err := sendStatusAlertWebhookWithPolicy(r.Context(), targetURL, normalizedMethod, normalizedHeaders, body, defaultContentType, allowPrivate)
	if err != nil {
		log.Printf("status alert webhook test send failed: %v", err)
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "测试 Webhook 发送失败，请检查目标地址、网络策略与服务端日志"})
		return
	}
	if statusCode < 200 || statusCode >= 300 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "statusCode": statusCode, "message": fmt.Sprintf("测试 Webhook 返回非 2xx 状态码：HTTP %d", statusCode)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "statusCode": statusCode, "message": fmt.Sprintf("测试 Webhook 发送成功（HTTP %d）", statusCode)})
}
