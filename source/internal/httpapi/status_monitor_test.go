package httpapi

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"gbcserver/source/internal/store"
)

type recordedStatusMail struct {
	mu       sync.Mutex
	Subjects []string
	Bodies   []string
}

func (m *recordedStatusMail) Send(_ context.Context, _, subject, body string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Subjects = append(m.Subjects, subject)
	m.Bodies = append(m.Bodies, body)
	return nil
}

func TestStatusHistoryAvailabilityAndRecentLimit(t *testing.T) {
	server, db := testServer(t)
	now := time.Now().Truncate(time.Second)
	for index := 0; index < 61; index++ {
		online := index % 2
		if _, err := db.Exec(`
			INSERT INTO status_samples(server_key,server_name,host,port,online,status_json,checked_at)
			VALUES(?,?,?,?,?,'{}',?)`, "example.test:25565", "测试线路", "example.test", 25565,
			online, now.Add(-time.Duration(index)*time.Minute).UnixMilli()); err != nil {
			t.Fatal(err)
		}
	}

	history, err := server.statusHistory(context.Background(), "example.test:25565", now)
	if err != nil {
		t.Fatal(err)
	}
	if history.SampleCount7d != 61 || len(history.Samples) != statusHistoryLimit || history.AvailabilityPercent < 49 || history.AvailabilityPercent > 50 {
		t.Fatalf("历史统计错误: count=%d availability=%.2f samples=%d", history.SampleCount7d, history.AvailabilityPercent, len(history.Samples))
	}
	if history.Samples[0].CheckedAt != now.Add(-59*time.Minute).UnixMilli() {
		t.Fatalf("历史样本应按时间正序返回，首项时间=%d", history.Samples[0].CheckedAt)
	}
}

func TestServerStatusReturnsPersistedSamples(t *testing.T) {
	server, db := testServer(t)
	server.Config.StatusServers = []StatusServerConfig{{Name: "主线路", Host: "example.test", DefaultPort: 25565}}
	server.Config.StatusAPIs = []StatusAPIConfig{}
	server.statusMonitorStarted = true
	checkedAt := time.Now().Add(-time.Minute).UnixMilli()
	if _, err := db.Exec(`
		INSERT INTO status_samples(server_key,server_name,host,port,online,status_json,checked_at)
		VALUES('example.test:25565','主线路','example.test',25565,1,
		'{"online":true,"source":"test","latencyMs":12}',?)`, checkedAt); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/serverStatus", nil)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	var result struct {
		Success bool `json:"success"`
		Servers []struct {
			Online              bool                 `json:"online"`
			AvailabilityPercent float64              `json:"availabilityPercent"`
			SampleCount7d       int                  `json:"sampleCount7d"`
			CheckedAt           int64                `json:"checkedAt"`
			Samples             []statusHistoryPoint `json:"samples"`
		} `json:"servers"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusOK || !result.Success || len(result.Servers) != 1 {
		t.Fatalf("状态接口读取失败: %d %s", response.Code, response.Body.String())
	}
	line := result.Servers[0]
	if !line.Online || line.AvailabilityPercent != 100 || line.SampleCount7d != 1 || line.CheckedAt != checkedAt || len(line.Samples) != 1 || !line.Samples[0].Online {
		t.Fatalf("状态接口未返回采样历史: %+v", line)
	}
}

func TestStatusAlertThresholdRecoveryAndBothChannels(t *testing.T) {
	server, _ := testServer(t)
	mail := &recordedStatusMail{}
	server.Config.StatusAlertAfter = 2 * time.Minute
	server.Config.StatusAlertEmailEnabled = true
	server.Config.StatusAlertEmail = "ops@example.test"
	server.Config.StatusAlertWebhookEnabled = true
	server.Config.StatusAlertWebhookURL = ""
	server.Config.StatusAlertRecoveryEnabled = true
	server.Config.MailSender = mail

	var webhookMu sync.Mutex
	webhookEvents := make([]string, 0, 2)
	webhook := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		var payload struct {
			Event   string `json:"event"`
			Status  string `json:"status"`
			Targets []struct {
				Name string `json:"name"`
			} `json:"targets"`
		}
		if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
			t.Errorf("Webhook JSON 无效: %v", err)
			writer.WriteHeader(http.StatusBadRequest)
			return
		}
		if len(payload.Targets) != 1 || payload.Targets[0].Name != "主线路" {
			t.Errorf("Webhook 缺少线路信息: %+v", payload)
		}
		webhookMu.Lock()
		webhookEvents = append(webhookEvents, payload.Event+":"+payload.Status)
		webhookMu.Unlock()
		writer.WriteHeader(http.StatusNoContent)
	}))
	defer webhook.Close()
	if err := server.configStore.Set(context.Background(), "allowPrivateAlertWebhook", "true"); err != nil {
		t.Fatal(err)
	}
	server.Config.StatusAlertWebhookURL = webhook.URL
	targets := []statusTarget{{Name: "主线路", Host: "127.0.0.1", Port: 25565}}
	start := time.Now().Truncate(time.Second)

	for index, expected := range []string{"", "", "outage", "", "recovery"} {
		observedAt := start.Add(time.Duration(index) * time.Minute)
		allOffline := index < 4
		event, outageStartedAt, err := server.evaluateStatusAlert(context.Background(), allOffline, observedAt)
		if err != nil {
			t.Fatal(err)
		}
		if event != expected {
			t.Fatalf("第 %d 次检测事件=%q，期望 %q", index, event, expected)
		}
		if event != "" {
			if !outageStartedAt.Equal(start) {
				t.Fatalf("告警开始时间错误: %s", outageStartedAt)
			}
			server.dispatchStatusAlert(context.Background(), event, outageStartedAt, targets)
		}
	}
	if len(mail.Subjects) != 2 || mail.Subjects[0] == mail.Subjects[1] {
		t.Fatalf("邮件应各发送一次离线与恢复通知: %#v", mail.Subjects)
	}
	webhookMu.Lock()
	defer webhookMu.Unlock()
	if len(webhookEvents) != 2 || webhookEvents[0] != "outage:offline" || webhookEvents[1] != "recovery:recovered" {
		t.Fatalf("Webhook 告警与恢复事件错误: %#v", webhookEvents)
	}
}

func TestCustomAlertWebhookDeliveryAndTestEndpoint(t *testing.T) {
	server, db := testServer(t)
	server.adminSessions.Put("admin-session", "admin", time.Now().Add(time.Hour))

	var mu sync.Mutex
	type receivedReq struct {
		Method      string
		Auth        string
		Custom      string
		ContentType string
		Body        string
	}
	var received []receivedReq
	var returnCode = http.StatusOK
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var raw map[string]any
		bodyBytes := make([]byte, 0, 1024)
		buf := make([]byte, 512)
		for {
			n, err := r.Body.Read(buf)
			if n > 0 {
				bodyBytes = append(bodyBytes, buf[:n]...)
			}
			if err != nil {
				break
			}
		}
		_ = json.Unmarshal(bodyBytes, &raw)
		mu.Lock()
		received = append(received, receivedReq{
			Method:      r.Method,
			Auth:        r.Header.Get("Authorization"),
			Custom:      r.Header.Get("X-Alert-Source"),
			ContentType: r.Header.Get("Content-Type"),
			Body:        string(bodyBytes),
		})
		code := returnCode
		mu.Unlock()
		w.WriteHeader(code)
	}))
	defer target.Close()

	cfg := store.ConfigStore{DB: db}
	for k, v := range map[string]string{
		"allowPrivateAlertWebhook":       "true",
		"statusAlertWebhookEnabled":      "true",
		"statusAlertWebhookURL":          target.URL,
		"statusAlertWebhookMethod":       "PUT",
		"statusAlertWebhookHeaders":      `{"Authorization":"Bearer saved-token","X-Alert-Source":"gbc-saved"}`,
		"statusAlertWebhookOutageBody":   `{"event":"{{event}}","state":"{{state}}","targets":"{{targets}}"}`,
		"statusAlertWebhookRecoveryBody": `{"event":"{{event}}","status":"{{status}}","recoveredAt":"{{recoveredAt}}"}`,
	} {
		if err := cfg.Set(context.Background(), k, v); err != nil {
			t.Fatal(err)
		}
	}

	// 1. 实际 dispatch 使用已保存的 PUT、自定义头和模板。
	// English: Dispatch uses the saved PUT method, custom headers, and template.
	server.dispatchStatusAlert(context.Background(), "outage", time.Now().Add(-2*time.Minute), []statusTarget{
		{Name: "主线路", Host: "mc.example.test", Port: 25565},
	})
	mu.Lock()
	if len(received) != 1 {
		mu.Unlock()
		t.Fatalf("应收到 1 次告警推送，得到 %d", len(received))
	}
	first := received[0]
	mu.Unlock()
	if first.Method != http.MethodPut || first.Auth != "Bearer saved-token" || first.Custom != "gbc-saved" {
		t.Fatalf("自定义告警 Webhook 方法或请求头错误: %+v", first)
	}
	if !strings.Contains(first.Body, `"event":"outage"`) || !strings.Contains(first.Body, "主线路") {
		t.Fatalf("自定义告警消息模板未正确渲染: %s", first.Body)
	}

	// 2. 测试接口留空字段回退已保存配置（recovery 事件）。
	// English: Blank test fields fall back to saved configuration for a recovery event.
	testReq := httptest.NewRequest(http.MethodPost, "/api/admin/alert/webhook/test", strings.NewReader(`{"event":"recovery"}`))
	testReq.Header.Set("Content-Type", "application/json")
	testReq.Header.Set("X-Admin-Session", "admin-session")
	testRes := httptest.NewRecorder()
	server.ServeHTTP(testRes, testReq)
	if testRes.Code != http.StatusOK || !strings.Contains(testRes.Body.String(), `"success":true`) {
		t.Fatalf("测试 Webhook 应成功: %d %s", testRes.Code, testRes.Body.String())
	}
	mu.Lock()
	if len(received) != 2 {
		mu.Unlock()
		t.Fatalf("应累计收到 2 次推送，得到 %d", len(received))
	}
	second := received[1]
	mu.Unlock()
	if second.Method != http.MethodPut || second.Auth != "Bearer saved-token" || !strings.Contains(second.Body, `"status":"recovered"`) {
		t.Fatalf("测试 Webhook 未正确回退已保存配置或渲染 recovery 模板: %+v", second)
	}

	// 3. 目标返回非 2xx 时测试接口应返回 400。
	// English: The test endpoint returns 400 when the target responds with a non-2xx status.
	mu.Lock()
	returnCode = http.StatusBadGateway
	mu.Unlock()
	failReq := httptest.NewRequest(http.MethodPost, "/api/admin/alert/webhook/test", strings.NewReader(`{"event":"outage"}`))
	failReq.Header.Set("Content-Type", "application/json")
	failReq.Header.Set("X-Admin-Session", "admin-session")
	failRes := httptest.NewRecorder()
	server.ServeHTTP(failRes, failReq)
	if failRes.Code != http.StatusBadRequest || !strings.Contains(failRes.Body.String(), "502") {
		t.Fatalf("目标返回 502 时测试接口应报错: %d %s", failRes.Code, failRes.Body.String())
	}
}

func TestServerStatusIgnoresPreRestartPersistedSample(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	port := listener.Addr().(*net.TCPAddr).Port
	go func() {
		conn, acceptErr := listener.Accept()
		if acceptErr != nil {
			return
		}
		defer conn.Close()
		if _, err := readStatusPacket(conn); err != nil {
			return
		}
		if _, err := readStatusPacket(conn); err != nil {
			return
		}
		jsonBody := `{"version":{"name":"Reloaded 1.21"},"players":{"online":1,"max":10},"description":{"text":"重载后在线"}}`
		payload := append(encodeVarInt(0), encodeString(jsonBody)...)
		_ = writeStatusPacket(conn, payload)
	}()

	server, db := testServer(t)
	server.Config.StatusServers = []StatusServerConfig{{Name: "SRV线路", Host: "play.example.test", RecordType: StatusRecordTypeSRV}}
	server.Config.StatusAPIs = []StatusAPIConfig{}
	server.Config.StatusTimeout = 2 * time.Second
	server.Config.SRVLookup = func(_ context.Context, _, _, _ string) (string, []*net.SRV, error) {
		return "_minecraft._tcp.play.example.test.", []*net.SRV{{Target: "127.0.0.1.", Port: uint16(port)}}, nil
	}

	staleAt := time.Now().Add(-30 * time.Second).UnixMilli()
	if _, err := db.Exec(`
		INSERT INTO status_samples(server_key,server_name,host,port,online,status_json,checked_at)
		VALUES('srv:play.example.test','SRV线路','play.example.test',25565,0,
		'{"online":false,"source":"stale","error":"old error"}',?)`, staleAt); err != nil {
		t.Fatal(err)
	}

	server.statusMonitorStarted = true
	server.statusMonitorStartedAt = time.Now().UnixMilli()

	request := httptest.NewRequest(http.MethodPost, "/api/serverStatus", nil)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("状态接口失败: %d %s", response.Code, response.Body.String())
	}
	var result struct {
		Success bool `json:"success"`
		Servers []struct {
			Online    bool   `json:"online"`
			Source    string `json:"source"`
			Version   string `json:"version"`
			CheckedAt int64  `json:"checkedAt"`
		} `json:"servers"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if !result.Success || len(result.Servers) != 1 {
		t.Fatalf("返回结果异常: %+v", result)
	}
	line := result.Servers[0]
	if !line.Online || line.Source != "direct" || line.Version != "Reloaded 1.21" || line.CheckedAt < server.statusMonitorStartedAt {
		t.Fatalf("重载后测速页应忽略旧样本并实时刷新，实际=%+v", line)
	}
}

func TestPersistStatusSampleCompactsPreviousStatusJSON(t *testing.T) {
	server, _ := testServer(t)
	ctx := context.Background()
	target := statusTarget{
		Name:       "主线路",
		Host:       "play.example",
		Port:       25565,
		RecordType: StatusRecordTypeA,
		Key:        "play.example:25565",
	}
	base := time.Now().Add(-3 * time.Minute)
	samples := []map[string]any{
		{"online": true, "motd": "sample-1", "latencyMs": int64(11)},
		{"online": false, "error": "timeout", "latencyMs": int64(500)},
		{"online": true, "motd": "sample-3", "latencyMs": int64(19)},
	}
	for i, data := range samples {
		if err := server.persistStatusSample(ctx, target, data, base.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatalf("写入样本 %d 失败: %v", i, err)
		}
	}

	rows, err := server.DB.QueryContext(ctx, "SELECT id, status_json FROM status_samples WHERE server_key=? ORDER BY checked_at ASC, id ASC", target.Key)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var payloads []string
	for rows.Next() {
		var id int64
		var raw string
		if err := rows.Scan(&id, &raw); err != nil {
			t.Fatal(err)
		}
		payloads = append(payloads, raw)
	}
	if len(payloads) != 3 {
		t.Fatalf("期望 3 条样本，实际=%d", len(payloads))
	}
	if payloads[0] != "{}" || payloads[1] != "{}" {
		t.Fatalf("历史样本 status_json 应精简为 '{}'，实际=%v", payloads[:2])
	}
	if !strings.Contains(payloads[2], "sample-3") {
		t.Fatalf("最新样本应保留完整 status_json，实际=%q", payloads[2])
	}

	latest, _, err := server.latestStatusSample(ctx, target.Key)
	if err != nil || latest["motd"] != "sample-3" {
		t.Fatalf("latestStatusSample 应返回最新完整状态: latest=%+v err=%v", latest, err)
	}
	history, err := server.statusHistory(ctx, target.Key, time.Now())
	if err != nil || history.SampleCount7d != 3 || len(history.Samples) != 3 {
		t.Fatalf("statusHistory 应完整保留 3 个历史点: history=%+v err=%v", history, err)
	}
}

func TestStatusMonitorEnabledToggleAndCacheInvalidation(t *testing.T) {
	server, db := testServer(t)
	server.adminSessions.Put("admin-sess", "admin", time.Now().Add(time.Hour))
	server.Config.StatusServers = []StatusServerConfig{{Name: "主线路", Host: "example.test", DefaultPort: 25565}}
	server.Config.StatusAPIs = []StatusAPIConfig{}
	server.statusMonitorStarted = true
	checkedAt := time.Now().UnixMilli()
	if _, err := db.Exec(`
		INSERT INTO status_samples(server_key,server_name,host,port,online,status_json,checked_at)
		VALUES('example.test:25565','主线路','example.test',25565,1,
		'{"online":true,"source":"test","latencyMs":10}',?)`, checkedAt); err != nil {
		t.Fatal(err)
	}

	// 默认启用：publicConfig 与 serverStatus 均返回启用状态并填充缓存。
	pubResp := httptest.NewRecorder()
	server.ServeHTTP(pubResp, httptest.NewRequest(http.MethodPost, "/api/publicConfig", nil))
	var pubData struct {
		Success              bool `json:"success"`
		StatusMonitorEnabled bool `json:"statusMonitorEnabled"`
	}
	if err := json.Unmarshal(pubResp.Body.Bytes(), &pubData); err != nil || !pubData.Success || !pubData.StatusMonitorEnabled {
		t.Fatalf("默认应启用服务器在线检测: code=%d body=%s", pubResp.Code, pubResp.Body.String())
	}

	statusResp := httptest.NewRecorder()
	server.ServeHTTP(statusResp, httptest.NewRequest(http.MethodPost, "/api/serverStatus", nil))
	var enabledStatus struct {
		Success bool             `json:"success"`
		Enabled bool             `json:"enabled"`
		Servers []map[string]any `json:"servers"`
	}
	if err := json.Unmarshal(statusResp.Body.Bytes(), &enabledStatus); err != nil || !enabledStatus.Success || !enabledStatus.Enabled || len(enabledStatus.Servers) != 1 {
		t.Fatalf("启用时应返回线路状态: code=%d body=%s", statusResp.Code, statusResp.Body.String())
	}

	// 通过管理员接口关闭服务器在线检测，应立即清除缓存并生效。
	disableReq := httptest.NewRequest(http.MethodPost, "/api/admin/config", strings.NewReader(`{"action":"update","values":{"statusMonitorEnabled":"false"}}`))
	disableReq.Header.Set("X-Admin-Session", "admin-sess")
	disableReq.Header.Set("Content-Type", "application/json")
	disableResp := httptest.NewRecorder()
	server.ServeHTTP(disableResp, disableReq)
	if disableResp.Code != http.StatusOK {
		t.Fatalf("关闭服务器在线检测失败: %d %s", disableResp.Code, disableResp.Body.String())
	}

	pubResp = httptest.NewRecorder()
	server.ServeHTTP(pubResp, httptest.NewRequest(http.MethodPost, "/api/publicConfig", nil))
	if err := json.Unmarshal(pubResp.Body.Bytes(), &pubData); err != nil || !pubData.Success || pubData.StatusMonitorEnabled {
		t.Fatalf("关闭后 publicConfig 应返回 statusMonitorEnabled=false: body=%s", pubResp.Body.String())
	}

	statusResp = httptest.NewRecorder()
	server.ServeHTTP(statusResp, httptest.NewRequest(http.MethodPost, "/api/serverStatus", nil))
	var disabledStatus struct {
		Success  bool             `json:"success"`
		Enabled  bool             `json:"enabled"`
		Disabled bool             `json:"disabled"`
		Servers  []map[string]any `json:"servers"`
	}
	if err := json.Unmarshal(statusResp.Body.Bytes(), &disabledStatus); err != nil || !disabledStatus.Success || disabledStatus.Enabled || !disabledStatus.Disabled || len(disabledStatus.Servers) != 0 {
		t.Fatalf("关闭后 serverStatus 应立即返回未启用且空线路列表: body=%s", statusResp.Body.String())
	}

	// 关闭时后台采样应直接跳过，不新增 status_samples 记录。
	if err := server.sampleStatusTargets(context.Background()); err != nil {
		t.Fatalf("关闭时 sampleStatusTargets 不应报错: %v", err)
	}
	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM status_samples").Scan(&count); err != nil || count != 1 {
		t.Fatalf("关闭时不应写入新的采样记录，期望=1 实际=%d err=%v", count, err)
	}
}

func TestStatusProbeTimeoutBudget(t *testing.T) {
	server, _ := testServer(t)
	server.Config.StatusTimeout = 4 * time.Second
	server.Config.StatusAPIs = []StatusAPIConfig{{Name: "fallback", URLTemplate: "https://example.test/{hostport}"}}

	aTarget := statusTarget{Name: "A线路", Host: "example.test", Port: 25565, RecordType: StatusRecordTypeA}
	if got := server.statusProbeTimeout(aTarget); got != 9*time.Second {
		t.Fatalf("带备用 API 的 A 线路探测超时预算应为 9s，实际=%v", got)
	}
	srvTarget := statusTarget{Name: "SRV线路", Host: "play.example.test", RecordType: StatusRecordTypeSRV}
	if got := server.statusProbeTimeout(srvTarget); got != 5*time.Second {
		t.Fatalf("SRV 线路探测超时预算应为 5s，实际=%v", got)
	}
	server.Config.StatusAPIs = []StatusAPIConfig{}
	if got := server.statusProbeTimeout(aTarget); got != 5*time.Second {
		t.Fatalf("无备用 API 时探测超时预算应为 5s，实际=%v", got)
	}
}

func TestStatusMonitorIntervalDynamicAndCacheTTLCap(t *testing.T) {
	server, db := testServer(t)
	ctx := context.Background()
	server.adminSessions.Put("admin-sess", "admin", time.Now().Add(time.Hour))
	server.Config.StatusMonitorInterval = 45 * time.Second
	server.Config.StatusCacheTTL = 15 * time.Second
	server.Config.StatusServers = []StatusServerConfig{{Name: "主线路", Host: "example.test", DefaultPort: 25565}}
	server.Config.StatusAPIs = []StatusAPIConfig{}
	server.statusMonitorStarted = true
	server.statusMonitorResetCh = make(chan struct{}, 1)

	if got := server.statusMonitorInterval(ctx); got != 45*time.Second {
		t.Fatalf("未设置配置项时应回退到 Config.StatusMonitorInterval(45s)，实际=%v", got)
	}

	checkedAt := time.Now().UnixMilli()
	if _, err := db.Exec(`
		INSERT INTO status_samples(server_key,server_name,host,port,online,status_json,checked_at)
		VALUES('example.test:25565','主线路','example.test',25565,1,
		'{"online":true,"source":"test","latencyMs":12}',?)`, checkedAt); err != nil {
		t.Fatal(err)
	}

	// 通过后台接口把采样间隔改为 6s，应实时生效、清空响应缓存并发送重置信号。
	updateReq := httptest.NewRequest(http.MethodPost, "/api/admin/config", strings.NewReader(`{"action":"update","values":{"statusMonitorInterval":"6s"}}`))
	updateReq.Header.Set("X-Admin-Session", "admin-sess")
	updateReq.Header.Set("Content-Type", "application/json")
	updateResp := httptest.NewRecorder()
	server.ServeHTTP(updateResp, updateReq)
	if updateResp.Code != http.StatusOK {
		t.Fatalf("更新 statusMonitorInterval 失败: %d %s", updateResp.Code, updateResp.Body.String())
	}
	select {
	case <-server.statusMonitorResetCh:
	default:
		t.Fatalf("更新 statusMonitorInterval 后应通知后台监控循环重置调度")
	}
	if got := server.statusMonitorInterval(ctx); got != 6*time.Second {
		t.Fatalf("应实时读取 configStore 中的 6s，实际=%v", got)
	}

	before := time.Now()
	statusResp := httptest.NewRecorder()
	server.ServeHTTP(statusResp, httptest.NewRequest(http.MethodPost, "/api/serverStatus", nil))
	var payload struct {
		Success            bool  `json:"success"`
		SamplingIntervalMs int64 `json:"samplingIntervalMs"`
		NextSampleAt       int64 `json:"nextSampleAt"`
	}
	if err := json.Unmarshal(statusResp.Body.Bytes(), &payload); err != nil || !payload.Success {
		t.Fatalf("读取 /api/serverStatus 失败: %d %s", statusResp.Code, statusResp.Body.String())
	}
	if payload.SamplingIntervalMs != 6000 {
		t.Fatalf("samplingIntervalMs 应为 6000，实际=%d", payload.SamplingIntervalMs)
	}
	if payload.NextSampleAt != checkedAt+6000 {
		t.Fatalf("nextSampleAt 应为 checkedAt+6000 (%d)，实际=%d", checkedAt+6000, payload.NextSampleAt)
	}

	server.statusRespMu.RLock()
	ttlRemaining := server.statusRespExpiresAt.Sub(before)
	server.statusRespMu.RUnlock()
	if ttlRemaining > 6*time.Second+500*time.Millisecond {
		t.Fatalf("响应缓存 TTL 应受限于当前采样间隔 6s，实际=%v", ttlRemaining)
	}
}


