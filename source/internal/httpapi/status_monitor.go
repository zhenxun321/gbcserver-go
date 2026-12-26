package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/mail"
	"net/url"
	"strconv"
	"strings"
	"time"

	"gbcserver/source/internal/store"
)

const (
	statusHistoryWindow      = 7 * 24 * time.Hour
	statusHistoryLimit       = 60
	statusProbeWorkers       = 4
	minStatusMonitorInterval = 5 * time.Second
	maxStatusMonitorInterval = 24 * time.Hour
)

type statusTarget struct {
	Name           string
	Host           string
	Port           int
	RecordType     string
	ServerID       string
	Key            string
	ResolvedHost   string
	ResolvedPort   int
	ResolvedViaSRV bool
}

type statusHistoryPoint struct {
	Online    bool  `json:"online"`
	CheckedAt int64 `json:"checkedAt"`
}

type statusHistorySummary struct {
	AvailabilityPercent float64              `json:"availabilityPercent"`
	SampleCount7d       int                  `json:"sampleCount7d"`
	Samples             []statusHistoryPoint `json:"samples"`
}

// StartStatusMonitor 在服务启动时立即采样，之后按配置间隔轮询状态目标。
func (s *Server) StartStatusMonitor(ctx context.Context) {
	s.statusMu.Lock()
	if s.statusMonitorStarted {
		s.statusMu.Unlock()
		return
	}
	s.statusMonitorStarted = true
	s.statusMonitorStartedAt = time.Now().UnixMilli()
	if s.statusMonitorResetCh == nil {
		s.statusMonitorResetCh = make(chan struct{}, 1)
	}
	resetCh := s.statusMonitorResetCh
	s.statusMu.Unlock()
	go s.runStatusMonitor(ctx, resetCh)
}

func (s *Server) statusMonitorRunning() bool {
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	return s.statusMonitorStarted
}

func (s *Server) statusMonitorStartTime() int64 {
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	return s.statusMonitorStartedAt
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
	s.statusMu.Lock()
	ch := s.statusMonitorResetCh
	s.statusMu.Unlock()
	if ch == nil {
		return
	}
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (s *Server) runStatusMonitor(ctx context.Context, resetCh <-chan struct{}) {
	timer := time.NewTimer(time.Hour)
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	defer timer.Stop()

	var lastSampleAt time.Time
	for {
		if s.isStatusMonitorEnabled(ctx) {
			if err := s.sampleStatusTargets(ctx); err != nil && !errors.Is(err, context.Canceled) {
				log.Printf("状态监控采样失败: %v", err)
			}
			lastSampleAt = time.Now()
		}

		for {
			interval := s.statusMonitorInterval(ctx)
			wait := interval
			if !lastSampleAt.IsZero() {
				elapsed := time.Since(lastSampleAt)
				if elapsed >= interval {
					wait = 0
				} else {
					wait = interval - elapsed
				}
			}
			if wait <= 0 {
				break
			}
			timer.Reset(wait)
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				goto nextSample
			case <-resetCh:
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				if lastSampleAt.IsZero() && s.isStatusMonitorEnabled(ctx) {
					goto nextSample
				}
			}
		}
	nextSample:
	}
}

func (s *Server) statusProbeTimeout(target statusTarget) time.Duration {
	base := s.Config.StatusTimeout
	if base <= 0 {
		base = 5 * time.Second
	}
	if target.RecordType != StatusRecordTypeSRV && len(s.Config.StatusAPIs) > 0 {
		return base*2 + time.Second
	}
	return base + time.Second
}

func (s *Server) sampleStatusTargets(ctx context.Context) error {
	if !s.isStatusMonitorEnabled(ctx) {
		return nil
	}
	targets, err := s.statusTargets(ctx)
	if err != nil || len(targets) == 0 {
		return err
	}
	results := make([]map[string]any, len(targets))
	workers := statusProbeWorkers
	if len(targets) < workers {
		workers = len(targets)
	}
	for start := 0; start < len(targets); start += workers {
		end := start + workers
		if end > len(targets) {
			end = len(targets)
		}
		batch := make(chan struct {
			index int
			data  map[string]any
		}, end-start)
		for index := start; index < end; index++ {
			index := index
			go func() {
				probeStarted := time.Now()
				probeCtx, cancel := context.WithTimeout(ctx, s.statusProbeTimeout(targets[index]))
				data := s.probeStatusTargetSingleflight(probeCtx, targets[index])
				cancel()
				if _, ok := data["latencyMs"]; !ok {
					data["latencyMs"] = time.Since(probeStarted).Milliseconds()
				}
				batch <- struct {
					index int
					data  map[string]any
				}{index: index, data: data}
			}()
		}
		for range end - start {
			result := <-batch
			results[result.index] = result.data
		}
	}

	checkedAt := time.Now()
	allOffline := true
	for index, target := range targets {
		data := results[index]
		online, _ := data["online"].(bool)
		if online {
			allOffline = false
		}
		if resolvedHost, ok := data["resolvedHost"].(string); ok && resolvedHost != "" {
			targets[index].ResolvedHost = resolvedHost
		}
		if resolvedPort, ok := statusIntValue(data["resolvedPort"]); ok && resolvedPort > 0 {
			targets[index].ResolvedPort = resolvedPort
		}
		if viaSRV, ok := data["resolvedViaSRV"].(bool); ok {
			targets[index].ResolvedViaSRV = viaSRV
		}
		if err := s.persistStatusSample(ctx, targets[index], data, checkedAt); err != nil {
			return err
		}
		s.cacheStatus(target.Key, data)
	}
	if _, err := s.DB.ExecContext(ctx, "DELETE FROM status_samples WHERE checked_at < ?", checkedAt.Add(-statusHistoryWindow).UnixMilli()); err != nil {
		return err
	}
	s.invalidateServerStatusResponse()
	if err := store.CheckpointWAL(ctx, s.DB, "PASSIVE"); err != nil && !errors.Is(err, context.Canceled) {
		log.Printf("SQLite WAL passive checkpoint 失败: %v", err)
	}
	event, outageStartedAt, err := s.evaluateStatusAlert(ctx, allOffline, checkedAt)
	if err != nil {
		return err
	}
	if event != "" {
		s.dispatchStatusAlert(ctx, event, outageStartedAt, targets)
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
	if target.RecordType != StatusRecordTypeSRV {
		return target.Host, target.Port, false, nil
	}
	fallbackPort := target.Port
	if fallbackPort < 1 || fallbackPort > 65535 {
		fallbackPort = 25565
	}
	lookup := s.Config.SRVLookup
	if lookup == nil {
		lookup = net.DefaultResolver.LookupSRV
	}
	lookupCtx := ctx
	if s.Config.StatusTimeout > 0 {
		var cancel context.CancelFunc
		lookupCtx, cancel = context.WithTimeout(ctx, s.Config.StatusTimeout)
		defer cancel()
	}
	queryHost := strings.TrimSuffix(strings.TrimSpace(target.Host), ".")
	if strings.HasPrefix(strings.ToLower(queryHost), "_minecraft._tcp.") {
		queryHost = queryHost[len("_minecraft._tcp."):]
	}
	_, records, err := lookup(lookupCtx, "minecraft", "tcp", queryHost)
	if err == nil {
		for _, record := range records {
			if record == nil {
				continue
			}
			resolvedHost := strings.TrimSuffix(strings.TrimSpace(record.Target), ".")
			resolvedPort := int(record.Port)
			if resolvedHost != "" && resolvedPort >= 1 && resolvedPort <= 65535 {
				return resolvedHost, resolvedPort, true, nil
			}
		}
		err = errors.New("SRV 记录未返回有效目标主机与端口")
	}
	return target.Host, fallbackPort, false, err
}

func statusIntValue(value any) (int, bool) {
	switch typed := value.(type) {
	case int:
		return typed, true
	case int64:
		return int(typed), true
	case float64:
		return int(typed), true
	default:
		return 0, false
	}
}

func formatStatusTargetLabel(target statusTarget) string {
	if target.RecordType == StatusRecordTypeSRV {
		if target.ResolvedViaSRV && target.ResolvedHost != "" && target.ResolvedPort > 0 {
			return fmt.Sprintf("%s (%s [SRV -> %s])", target.Name, target.Host, net.JoinHostPort(target.ResolvedHost, strconv.Itoa(target.ResolvedPort)))
		}
		return fmt.Sprintf("%s (%s [SRV])", target.Name, target.Host)
	}
	return fmt.Sprintf("%s (%s)", target.Name, net.JoinHostPort(target.Host, strconv.Itoa(target.Port)))
}

func (s *Server) persistStatusSample(ctx context.Context, target statusTarget, data map[string]any, checkedAt time.Time) error {
	online, _ := data["online"].(bool)
	latency, hasLatency := statusLatency(data["latencyMs"])
	stored := make(map[string]any, 11)
	for _, key := range []string{"online", "players", "version", "motd", "source", "error", "recordType", "resolvedHost", "resolvedPort", "resolvedViaSRV"} {
		if value, exists := data[key]; exists {
			stored[key] = value
		}
	}
	if hasLatency {
		stored["latencyMs"] = latency
	}
	payload, err := json.Marshal(stored)
	if err != nil {
		return err
	}
	var latencyValue any
	if hasLatency {
		latencyValue = latency
	}
	samplePort := target.Port
	if resolvedPort, ok := statusIntValue(data["resolvedPort"]); ok && resolvedPort > 0 {
		samplePort = resolvedPort
	}
	if samplePort <= 0 {
		samplePort = 25565
	}
	res, err := s.DB.ExecContext(ctx, `
		INSERT INTO status_samples(server_key,server_name,host,port,online,latency_ms,status_json,checked_at)
		VALUES(?,?,?,?,?,?,?,?)`,
		target.Key, target.Name, target.Host, samplePort, online, latencyValue, string(payload), checkedAt.UnixMilli())
	if err == nil {
		// 仅保留每条线路最新样本的完整 status_json，历史样本仅需 online/checked_at，显著减小数据库与备份体积。
		if insertedID, idErr := res.LastInsertId(); idErr == nil && insertedID > 0 {
			_, _ = s.DB.ExecContext(ctx, `
				UPDATE status_samples
				SET status_json = '{}'
				WHERE id = (
					SELECT id FROM status_samples
					WHERE server_key = ? AND id != ? AND checked_at <= ?
					ORDER BY checked_at DESC, id DESC
					LIMIT 1
				) AND status_json != '{}'`,
				target.Key, insertedID, checkedAt.UnixMilli())
		}
		s.invalidateServerStatusResponse()
	}
	return err
}

func statusLatency(value any) (int64, bool) {
	switch typed := value.(type) {
	case int:
		return int64(typed), true
	case int64:
		return typed, true
	case float64:
		return int64(typed), true
	default:
		return 0, false
	}
}

func (s *Server) latestStatusSample(ctx context.Context, key string) (map[string]any, int64, error) {
	var payload string
	var checkedAt int64
	err := s.readDB().QueryRowContext(ctx, `
		SELECT status_json,checked_at FROM status_samples
		WHERE server_key=? ORDER BY checked_at DESC,id DESC LIMIT 1`, key).Scan(&payload, &checkedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	data := make(map[string]any)
	if err := json.Unmarshal([]byte(payload), &data); err != nil {
		return nil, 0, err
	}
	return data, checkedAt, nil
}

func (s *Server) statusHistory(ctx context.Context, key string, now time.Time) (statusHistorySummary, error) {
	var total, online int
	if err := s.readDB().QueryRowContext(ctx, `
		SELECT COUNT(*),COALESCE(SUM(online),0) FROM status_samples
		WHERE server_key=? AND checked_at>=?`, key, now.Add(-statusHistoryWindow).UnixMilli()).Scan(&total, &online); err != nil {
		return statusHistorySummary{}, err
	}
	summary := statusHistorySummary{SampleCount7d: total, Samples: make([]statusHistoryPoint, 0, statusHistoryLimit)}
	if total > 0 {
		summary.AvailabilityPercent = float64(online) * 100 / float64(total)
	}
	rows, err := s.readDB().QueryContext(ctx, `
		SELECT online,checked_at FROM status_samples
		WHERE server_key=? ORDER BY checked_at DESC,id DESC LIMIT ?`, key, statusHistoryLimit)
	if err != nil {
		return statusHistorySummary{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var point statusHistoryPoint
		var onlineValue int
		if err := rows.Scan(&onlineValue, &point.CheckedAt); err != nil {
			return statusHistorySummary{}, err
		}
		point.Online = onlineValue != 0
		summary.Samples = append(summary.Samples, point)
	}
	if err := rows.Err(); err != nil {
		return statusHistorySummary{}, err
	}
	for left, right := 0, len(summary.Samples)-1; left < right; left, right = left+1, right-1 {
		summary.Samples[left], summary.Samples[right] = summary.Samples[right], summary.Samples[left]
	}
	return summary, nil
}

type statusAlertRuntimeConfig struct {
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
	alertCfg := s.loadStatusAlertRuntimeConfig(ctx)
	mailEnabled := s.isMailEnabled(ctx)
	tx, err := s.DB.BeginTx(ctx, nil)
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

func (s *Server) dispatchStatusAlert(ctx context.Context, event string, outageStartedAt time.Time, targets []statusTarget) {
	alertCfg := s.loadStatusAlertRuntimeConfig(ctx)
	recovered := event == "recovery"
	state := "全部线路离线"
	if recovered {
		state = "线路状态已恢复"
	}
	now := time.Now()
	targetLines := make([]string, 0, len(targets))
	for _, target := range targets {
		targetLines = append(targetLines, formatStatusTargetLabel(target))
	}
	if s.isMailEnabled(ctx) && alertCfg.EmailEnabled && strings.TrimSpace(alertCfg.Email) != "" {
		sender, senderErr := s.resolveLiveMailSender(ctx)
		if senderErr != nil {
			log.Printf("状态邮件告警发送失败：%v", senderErr)
		} else {
			scene := mailSceneStatusOutage
			if recovered {
				scene = mailSceneStatusRecovery
			}
			rendered := s.renderMailForScene(ctx, scene, map[string]string{
				"state":           state,
				"outageStartedAt": outageStartedAt.Format(time.RFC3339),
				"recoveredAt":     now.Format(time.RFC3339),
				"targetsText":     formatAlertTargetsText(targetLines),
				"targetsHtml":     formatAlertTargetsHTML(targetLines),
			})
			rendered.To = alertCfg.Email
			sendCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
			var sendErr error
			if rich, ok := sender.(RichMailSender); ok {
				sendErr = rich.SendMessage(sendCtx, rendered)
			} else {
				sendErr = sender.Send(sendCtx, rendered.To, rendered.Subject, rendered.TextBody)
			}
			if sendErr != nil {
				log.Printf("状态邮件告警发送失败: %v", sendErr)
			}
			cancel()
		}
	}
	if alertCfg.WebhookEnabled && strings.TrimSpace(alertCfg.WebhookURL) != "" {
		templateBody := alertCfg.WebhookOutageBody
		if recovered {
			templateBody = alertCfg.WebhookRecoveryBody
		}
		body, defaultContentType, err := buildStatusAlertWebhookPayload(event, outageStartedAt, now, targets, templateBody)
		if err != nil {
			log.Printf("状态 Webhook 告警编码失败: %v", err)
			return
		}
		allowPrivate := s.securityPolicy(ctx).AllowPrivateAlertWebhook
		statusCode, err := sendStatusAlertWebhookWithPolicy(ctx, alertCfg.WebhookURL, alertCfg.WebhookMethod, alertCfg.WebhookHeaders, body, defaultContentType, allowPrivate)
		if err != nil {
			log.Printf("状态 Webhook 告警发送失败: %v", err)
			return
		}
		if statusCode < 200 || statusCode >= 300 {
			log.Printf("状态 Webhook 告警返回 HTTP %d", statusCode)
		}
	}
}

func jsonStringEscapeInner(value string) string {
	encoded, err := json.Marshal(value)
	if err != nil || len(encoded) < 2 {
		return value
	}
	return string(encoded[1 : len(encoded)-1])
}

func buildStatusAlertWebhookPayload(event string, outageStartedAt, now time.Time, targets []statusTarget, customTemplate string) (string, string, error) {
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
		targetLines = append(targetLines, formatStatusTargetLabel(target))
		entry := map[string]any{
			"name": target.Name, "host": target.Host, "port": target.Port,
		}
		if target.RecordType == StatusRecordTypeSRV {
			entry["recordType"] = StatusRecordTypeSRV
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
			return jsonStringEscapeInner(v)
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

func sendStatusAlertWebhookWithPolicy(ctx context.Context, webhookURL, method, headersJSON, body, defaultContentType string, allowPrivate bool) (int, error) {
	normalizedMethod, err := validateStatusAlertWebhookMethod(method)
	if err != nil {
		return 0, err
	}
	headers, err := parseStatusAlertWebhookHeadersMap(headersJSON)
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
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: func(dialCtx context.Context, network, address string) (net.Conn, error) {
			if allowPrivate {
				return dialer.DialContext(dialCtx, network, address)
			}
			host, port, splitErr := net.SplitHostPort(address)
			if splitErr != nil {
				return nil, errors.New("Webhook 目标地址无效")
			}
			ips, lookupErr := net.DefaultResolver.LookupNetIP(dialCtx, "ip", host)
			if lookupErr != nil || len(ips) == 0 {
				return nil, errors.New("Webhook 目标主机解析失败")
			}
			for _, ip := range ips {
				if isPrivateOrLocalIP(ip) {
					return nil, errors.New("已拦截私网/本机 Webhook 目标（如需访问内网，请在后台安全防护中开启允许内网告警 Webhook）")
				}
			}
			return dialer.DialContext(dialCtx, network, net.JoinHostPort(ips[0].String(), port))
		},
	}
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

func validateStatusAlertEmail(value string) (string, error) {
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

func validateStatusAlertWebhook(value string) (string, error) {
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

func validateStatusAlertWebhookMethod(value string) (string, error) {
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

func parseStatusAlertWebhookHeadersMap(raw string) (map[string]string, error) {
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

func validateStatusAlertWebhookHeaders(value string) (string, error) {
	headers, err := parseStatusAlertWebhookHeadersMap(value)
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

func validateStatusAlertWebhookBody(value string) (string, error) {
	if len(value) > 32*1024 {
		return "", errors.New("状态告警 Webhook 消息模板不能超过 32 KiB")
	}
	return value, nil
}
