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

	statusmod "gbcserver/source/internal/modules/status"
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
	server.status.SetMonitorStateForTest(true, 0)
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

	startedAt := time.Now().UnixMilli()
	server.status.SetMonitorStateForTest(true, startedAt)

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
	if !line.Online || line.Source != "direct" || line.Version != "Reloaded 1.21" || line.CheckedAt < startedAt {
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
	server.status.SetMonitorStateForTest(true, 0)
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
	resetCh := server.status.SetMonitorStateForTest(true, 0)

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
	case <-resetCh:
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

	ttlRemaining := server.status.ResponseCacheExpiresAt().Sub(before)
	if ttlRemaining > 6*time.Second+500*time.Millisecond {
		t.Fatalf("响应缓存 TTL 应受限于当前采样间隔 6s，实际=%v", ttlRemaining)
	}
}

func TestStableTargetKeyPreservesHistoryAcrossPortChangeAndMultiServerNames(t *testing.T) {
	server, _ := testServer(t)
	ctx := context.Background()
	if err := server.configStore.Set(ctx, "portWebhookEnabled", "true"); err != nil {
		t.Fatal(err)
	}
	if err := server.configStore.Set(ctx, "portWebhookAuthEnabled", "false"); err != nil {
		t.Fatal(err)
	}
	server.Config.StatusServers = []StatusServerConfig{
		{Name: "电信线路", Host: "v4-survival.example.test", DefaultPort: 25565, RecordType: StatusRecordTypeA, ServerID: "survival"},
		{Name: "电信线路", Host: "v4-skyblock.example.test", DefaultPort: 25566, RecordType: StatusRecordTypeA, ServerID: "skyblock"},
	}
	server.Config.StatusAPIs = []StatusAPIConfig{}
	server.status.SetMonitorStateForTest(true, 0)

	beforeTargets, err := server.statusTargets(ctx)
	if err != nil || len(beforeTargets) != 2 {
		t.Fatalf("读取初始目标失败: len=%d err=%v", len(beforeTargets), err)
	}
	if beforeTargets[0].Key == beforeTargets[1].Key {
		t.Fatalf("不同子服同名线路采样 Key 不应冲突: %q", beforeTargets[0].Key)
	}

	now := time.Now().Truncate(time.Second)
	for i := 0; i < 2; i++ {
		if err := server.persistStatusSample(ctx, beforeTargets[0], map[string]any{"online": true, "latencyMs": int64(15)}, now.Add(-time.Duration(3-i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}

	// 通过端口 Webhook 更新 skyblock 的端口，不应影响 survival；再更新 survival 端口，Key 应保持稳定且历史保留。
	for _, body := range []string{
		`{"name":"电信线路","host":"v4-skyblock.example.test","serverId":"skyblock","port":39002}`,
		`{"name":"电信线路","host":"v4-survival.example.test","serverId":"survival","port":39001}`,
	} {
		req := httptest.NewRequest(http.MethodPost, server.Config.WebhookPath, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		server.ServeHTTP(res, req)
		if res.Code != http.StatusOK {
			t.Fatalf("端口 Webhook 更新失败: code=%d body=%s", res.Code, res.Body.String())
		}
	}

	afterTargets, err := server.statusTargets(ctx)
	if err != nil || len(afterTargets) != 2 {
		t.Fatalf("更新后读取目标失败: len=%d err=%v", len(afterTargets), err)
	}
	if afterTargets[0].Port != 39001 || afterTargets[1].Port != 39002 {
		t.Fatalf("多服同名线路端口覆盖异常: survival=%d skyblock=%d", afterTargets[0].Port, afterTargets[1].Port)
	}
	if afterTargets[0].Key != beforeTargets[0].Key {
		t.Fatalf("端口变更后稳定采样 Key 不应变化: before=%q after=%q", beforeTargets[0].Key, afterTargets[0].Key)
	}

	if err := server.persistStatusSample(ctx, afterTargets[0], map[string]any{"online": true, "latencyMs": int64(18)}, now); err != nil {
		t.Fatal(err)
	}
	history, err := server.statusHistoryForTarget(ctx, afterTargets[0], now)
	if err != nil {
		t.Fatal(err)
	}
	if history.SampleCount7d != 3 || len(history.Samples) != 3 {
		t.Fatalf("端口变更后应保留完整 3 条历史采样，实际=%+v", history)
	}
}

func TestMultiServerAlertScopeAndPayloadIncludesServerID(t *testing.T) {
	server, _ := testServer(t)
	ctx := context.Background()
	server.Config.StatusAlertAfter = 2 * time.Minute
	server.Config.StatusAlertWebhookEnabled = true
	server.Config.StatusAlertRecoveryEnabled = true
	if err := server.configStore.Set(ctx, "allowPrivateAlertWebhook", "true"); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	type alertPayload struct {
		Event    string `json:"event"`
		ServerID string `json:"serverId"`
		State    string `json:"state"`
		Targets  []struct {
			Name     string `json:"name"`
			ServerID string `json:"serverId"`
		} `json:"targets"`
	}
	var received []alertPayload
	webhook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p alertPayload
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		received = append(received, p)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer webhook.Close()
	server.Config.StatusAlertWebhookURL = webhook.URL

	// survival 全线离线，skyblock 在线：应仅对 survival 触发离线与恢复告警。
	targets := []statusTarget{
		{Name: "电信", Host: "s1.example.test", Port: 25565, ServerID: "survival", Online: false},
		{Name: "移动", Host: "s2.example.test", Port: 25565, ServerID: "survival", Online: false},
		{Name: "直连", Host: "k1.example.test", Port: 25566, ServerID: "skyblock", Online: true},
	}
	groups := statusmod.GroupTargetsByServer(targets)
	if len(groups) != 2 {
		t.Fatalf("应拆分为 2 个子服告警分组，实际=%d", len(groups))
	}

	start := time.Now().Truncate(time.Second)
	for _, offset := range []time.Duration{0, 2 * time.Minute} {
		for _, g := range groups {
			event, startedAt, err := server.evaluateStatusAlertForKey(ctx, g.TargetKey, g.AllOffline, start.Add(offset))
			if err != nil {
				t.Fatal(err)
			}
			if event != "" {
				server.dispatchStatusAlertForKey(ctx, g.TargetKey, event, startedAt, g.Targets)
			}
		}
	}
	// survival 恢复在线
	targets[0].Online = true
	for _, g := range statusmod.GroupTargetsByServer(targets) {
		event, startedAt, err := server.evaluateStatusAlertForKey(ctx, g.TargetKey, g.AllOffline, start.Add(3*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if event != "" {
			server.dispatchStatusAlertForKey(ctx, g.TargetKey, event, startedAt, g.Targets)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	if len(received) != 2 {
		t.Fatalf("应仅对 survival 收到 1 次离线和 1 次恢复告警，实际=%d %+v", len(received), received)
	}
	if received[0].Event != "outage" || received[0].ServerID != "survival" || len(received[0].Targets) != 2 || received[0].Targets[0].ServerID != "survival" {
		t.Fatalf("离线告警应携带子服 serverId 及对应线路: %+v", received[0])
	}
	if received[1].Event != "recovery" || received[1].ServerID != "survival" {
		t.Fatalf("恢复告警应携带子服 serverId: %+v", received[1])
	}

	// 验证模板变量 {{serverId}} 渲染
	rendered, _, err := buildStatusAlertWebhookPayload("outage", start, start.Add(2*time.Minute), targets[:2], `{"srv":"{{serverId}}","targets":"{{targets}}"}`)
	if err != nil || !strings.Contains(rendered, `"srv":"survival"`) || !strings.Contains(rendered, "[survival]") {
		t.Fatalf("模板 {{serverId}} 渲染异常: %q err=%v", rendered, err)
	}
}

func TestAlertWebhookRetryAndClearAlertSentOnTotalFailure(t *testing.T) {
	ctx := context.Background()

	// 1. 前两次 502/503，第 3 次 200：指数退避重试应成功。
	var attempts int
	flaky := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		attempts++
		if attempts < 3 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer flaky.Close()
	code, usedAttempts, err := statusmod.SendAlertWebhookWithRetry(ctx, flaky.URL, http.MethodPost, "", `{"ok":true}`, "application/json", true, statusmod.WebhookRetryConfig{
		MaxAttempts: 3,
		BaseBackoff: 5 * time.Millisecond,
	})
	if err != nil || code != http.StatusOK || usedAttempts != 3 {
		t.Fatalf("瞬时 502 应在重试后成功: code=%d attempts=%d err=%v", code, usedAttempts, err)
	}

	// 2. 400 客户端错误不应浪费重试。
	var badReqAttempts int
	badReq := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		badReqAttempts++
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer badReq.Close()
	code, usedAttempts, err = statusmod.SendAlertWebhookWithRetry(ctx, badReq.URL, http.MethodPost, "", `{}`, "application/json", true, statusmod.WebhookRetryConfig{
		MaxAttempts: 3,
		BaseBackoff: 5 * time.Millisecond,
	})
	if err != nil || code != http.StatusBadRequest || usedAttempts != 1 || badReqAttempts != 1 {
		t.Fatalf("HTTP 400 不应重试: code=%d attempts=%d hits=%d err=%v", code, usedAttempts, badReqAttempts, err)
	}

	// 3. 全部渠道失败时回滚 alert_sent_at，下轮可补发，且 LastAlertDelivery 记录可观测状态。
	server, _ := testServer(t)
	var failMode = true
	var modeMu sync.Mutex
	downstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		modeMu.Lock()
		shouldFail := failMode
		modeMu.Unlock()
		if shouldFail {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer downstream.Close()

	alertCfg := statusmod.AlertRuntimeConfig{
		AlertAfter:     time.Minute,
		WebhookEnabled: true,
		WebhookURL:     downstream.URL,
		WebhookMethod:  http.MethodPost,
	}
	targetKey := "server:survival"
	targets := []statusTarget{{Name: "主线", Host: "s1.example.test", Port: 25565, ServerID: "survival"}}
	t0 := time.Now().Truncate(time.Second)
	_, _, _ = server.status.EvaluateAlertForKey(ctx, targetKey, alertCfg, false, true, t0)
	event, startedAt, err := server.status.EvaluateAlertForKey(ctx, targetKey, alertCfg, false, true, t0.Add(time.Minute))
	if err != nil || event != "outage" {
		t.Fatalf("期望触发 outage，实际 event=%q err=%v", event, err)
	}
	res := server.status.DispatchAlert(ctx, alertCfg, event, startedAt, targets, statusmod.AlertDispatchOptions{
		AllowPrivateWebhook: true,
		TargetKey:           targetKey,
		WebhookRetry:        statusmod.WebhookRetryConfig{MaxAttempts: 2, BaseBackoff: 5 * time.Millisecond},
	})
	if res.Delivered() || res.WebhookAttempts != 2 || res.WebhookStatusCode != http.StatusServiceUnavailable {
		t.Fatalf("预期投递失败并尝试 2 次，实际=%+v", res)
	}
	if err := server.status.ClearAlertSent(ctx, targetKey); err != nil {
		t.Fatal(err)
	}
	last := server.status.LastAlertDelivery()
	if last == nil || last.Delivered || last.ServerID != "survival" || last.WebhookStatusCode != http.StatusServiceUnavailable {
		t.Fatalf("LastAlertDelivery 状态异常: %+v", last)
	}

	// 下游恢复后下一轮采样应重新触发 outage 并成功投递。
	modeMu.Lock()
	failMode = false
	modeMu.Unlock()
	event, startedAt, err = server.status.EvaluateAlertForKey(ctx, targetKey, alertCfg, false, true, t0.Add(2*time.Minute))
	if err != nil || event != "outage" {
		t.Fatalf("回滚 alert_sent_at 后下轮应重新触发 outage，实际 event=%q err=%v", event, err)
	}
	res = server.status.DispatchAlert(ctx, alertCfg, event, startedAt, targets, statusmod.AlertDispatchOptions{
		AllowPrivateWebhook: true,
		TargetKey:           targetKey,
		WebhookRetry:        statusmod.WebhookRetryConfig{MaxAttempts: 2, BaseBackoff: 5 * time.Millisecond},
	})
	if !res.Delivered() || !res.WebhookOK {
		t.Fatalf("下游恢复后补发应成功，实际=%+v", res)
	}
}

func TestProbeDirectSLPPingRTTAndSRVMultiRecordFailover(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	livePort := listener.Addr().(*net.TCPAddr).Port

	// 启动一个支持完整 SLP Status + 0x01 Ping/Pong（带 25ms 人工延迟）的模拟 MC 服务。
	go func() {
		for {
			conn, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				if _, err := readStatusPacket(c); err != nil {
					return
				}
				if _, err := readStatusPacket(c); err != nil {
					return
				}
				jsonBody := `{"version":{"name":"Paper 1.21.8"},"players":{"online":3,"max":20},"description":{"text":"PingPongTest"}}`
				statusPayload := append(encodeVarInt(0), encodeString(jsonBody)...)
				if err := writeStatusPacket(c, statusPayload); err != nil {
					return
				}
				pingFrame, err := readStatusPacket(c)
				if err != nil {
					return
				}
				time.Sleep(25 * time.Millisecond)
				_ = writeStatusPacket(c, pingFrame)
			}(conn)
		}
	}()

	// 准备一个保证不可达的本地端口作为 Priority 10 故障记录。
	deadListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	deadPort := deadListener.Addr().(*net.TCPAddr).Port
	_ = deadListener.Close()

	server, _ := testServer(t)
	server.Config.StatusTimeout = 2 * time.Second
	server.Config.StatusAPIs = []StatusAPIConfig{}
	server.Config.SRVLookup = func(_ context.Context, _, _, _ string) (string, []*net.SRV, error) {
		// 故意乱序返回，验证按 Priority 升序排列并在首条失败时自动回退到次选 SRV 记录。
		return "_minecraft._tcp.play.example.test.", []*net.SRV{
			{Target: "127.0.0.1.", Port: uint16(livePort), Priority: 20, Weight: 10},
			{Target: "127.0.0.1.", Port: uint16(deadPort), Priority: 10, Weight: 50},
		}, nil
	}

	data := server.probeStatusTarget(context.Background(), statusTarget{
		Name:       "多记录SRV",
		Host:       "play.example.test",
		RecordType: StatusRecordTypeSRV,
		Key:        "srv:play.example.test",
	})
	if online, _ := data["online"].(bool); !online {
		t.Fatalf("SRV 首条不可达时应回退至次选记录并在线，实际=%+v", data)
	}
	if gotPort, _ := statusIntValue(data["resolvedPort"]); gotPort != livePort {
		t.Fatalf("应命中次选 SRV 端口 %d，实际=%d", livePort, gotPort)
	}
	if data["latencyMethod"] != "slp_ping" {
		t.Fatalf("应通过 SLP 0x01 Ping/Pong 测量延迟，实际 latencyMethod=%v", data["latencyMethod"])
	}
	if latencyMs, ok := data["latencyMs"].(int64); !ok || latencyMs < 20 {
		t.Fatalf("SLP Ping/Pong 真实 RTT 应 >= 20ms，实际=%v", data["latencyMs"])
	}
}

func TestWebhookTestEndpointPluginEventsAndResponseSnippet(t *testing.T) {
	server, db := testServer(t)
	server.adminSessions.Put("admin-sess", "admin", time.Now().Add(time.Hour))
	cfg := store.ConfigStore{DB: db}
	_ = cfg.Set(context.Background(), "allowPrivateAlertWebhook", "true")

	var lastEvent string
	var statusCode = http.StatusOK
	var respText = `{"errcode":0,"errmsg":"ok-plugin"}`
	var mu sync.Mutex
	downstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		lastEvent, _ = body["event"].(string)
		code := statusCode
		text := respText
		mu.Unlock()
		w.WriteHeader(code)
		_, _ = w.Write([]byte(text))
	}))
	defer downstream.Close()
	_ = cfg.Set(context.Background(), "statusAlertWebhookURL", downstream.URL)

	// 1. 测试 plugin_outage 事件并返回响应摘要和耗时。
	req := httptest.NewRequest(http.MethodPost, "/api/admin/alert/webhook/test", strings.NewReader(`{"event":"plugin_outage"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Admin-Session", "admin-sess")
	res := httptest.NewRecorder()
	server.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("plugin_outage 测试应成功: code=%d body=%s", res.Code, res.Body.String())
	}
	var okBody map[string]any
	_ = json.Unmarshal(res.Body.Bytes(), &okBody)
	if okBody["responseBody"] != `{"errcode":0,"errmsg":"ok-plugin"}` {
		t.Fatalf("测试接口应返回目标响应摘要: %+v", okBody)
	}
	mu.Lock()
	gotEvent := lastEvent
	mu.Unlock()
	if gotEvent != "plugin_outage" {
		t.Fatalf("下游应收到 plugin_outage 事件，实际=%q", gotEvent)
	}

	// 2. 下游返回非 2xx 错误 JSON 时，测试接口应透传响应摘要便于排障。
	mu.Lock()
	statusCode = http.StatusBadGateway
	respText = `{"errcode":310000,"errmsg":"sign not match"}`
	mu.Unlock()
	failReq := httptest.NewRequest(http.MethodPost, "/api/admin/alert/webhook/test", strings.NewReader(`{"event":"outage"}`))
	failReq.Header.Set("Content-Type", "application/json")
	failReq.Header.Set("X-Admin-Session", "admin-sess")
	failRes := httptest.NewRecorder()
	server.ServeHTTP(failRes, failReq)
	if failRes.Code != http.StatusBadRequest || !strings.Contains(failRes.Body.String(), "sign not match") {
		t.Fatalf("非 2xx 时应返回目标响应摘要: code=%d body=%s", failRes.Code, failRes.Body.String())
	}
}

func TestAlertWebhookHMACSignatureAndServerStatusMetadata(t *testing.T) {
	server, db := testServer(t)
	ctx := context.Background()
	server.adminSessions.Put("admin-sess", "admin", time.Now().Add(time.Hour))
	cfg := store.ConfigStore{DB: db}
	_ = cfg.Set(ctx, "allowPrivateAlertWebhook", "true")
	_ = cfg.Set(ctx, "statusAlertWebhookEnabled", "true")
	_ = cfg.Set(ctx, "statusAlertWebhookSecret", "top-secret-hmac-key")

	var gotSig, gotTS, gotBody string
	var mu sync.Mutex
	downstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := json.Marshal(map[string]any{})
		_ = raw
		buf := make([]byte, 0, 1024)
		chunk := make([]byte, 512)
		for {
			n, err := r.Body.Read(chunk)
			if n > 0 {
				buf = append(buf, chunk[:n]...)
			}
			if err != nil {
				break
			}
		}
		mu.Lock()
		gotSig = r.Header.Get("X-GBC-Signature-256")
		gotTS = r.Header.Get("X-GBC-Timestamp")
		gotBody = string(buf)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer downstream.Close()
	_ = cfg.Set(ctx, "statusAlertWebhookURL", downstream.URL)

	// 1. 派发告警应自动携带可验证的 HMAC-SHA256 签名头。
	server.dispatchStatusAlertForKey(ctx, "server:survival", "outage", time.Now().Add(-time.Minute), []statusTarget{
		{Name: "主线", Host: "s1.example.test", Port: 25565, ServerID: "survival"},
	})
	mu.Lock()
	sig, tsStr, body := gotSig, gotTS, gotBody
	mu.Unlock()
	if sig == "" || tsStr == "" {
		t.Fatalf("应附带 X-GBC-Signature-256 与 X-GBC-Timestamp，实际 sig=%q ts=%q", sig, tsStr)
	}
	var ts int64
	if err := json.Unmarshal([]byte(tsStr), &ts); err != nil {
		t.Fatalf("X-GBC-Timestamp 应为整数时间戳: %q", tsStr)
	}
	expectedSig := statusmod.SignAlertWebhookPayload("top-secret-hmac-key", ts, body)
	if sig != expectedSig {
		t.Fatalf("HMAC 签名不匹配: got=%q want=%q", sig, expectedSig)
	}

	// 2. /api/admin/config 应脱敏 statusAlertWebhookSecret 并返回 lastAlertDelivery。
	cfgReq := httptest.NewRequest(http.MethodPost, "/api/admin/config", strings.NewReader(`{"action":"get"}`))
	cfgReq.Header.Set("Content-Type", "application/json")
	cfgReq.Header.Set("X-Admin-Session", "admin-sess")
	cfgRes := httptest.NewRecorder()
	server.ServeHTTP(cfgRes, cfgReq)
	if cfgRes.Code != http.StatusOK {
		t.Fatalf("读取配置失败: %d %s", cfgRes.Code, cfgRes.Body.String())
	}
	var cfgPayload struct {
		Config map[string]any `json:"config"`
	}
	if err := json.Unmarshal(cfgRes.Body.Bytes(), &cfgPayload); err != nil {
		t.Fatal(err)
	}
	if cfgPayload.Config["statusAlertWebhookSecretConfigured"] != true {
		t.Fatalf("应标记 statusAlertWebhookSecretConfigured=true: %+v", cfgPayload.Config)
	}
	if _, leaked := cfgPayload.Config["statusAlertWebhookSecret"]; leaked {
		t.Fatalf("不应向前端明文泄露 statusAlertWebhookSecret")
	}
	if cfgPayload.Config["lastAlertDelivery"] == nil {
		t.Fatalf("应返回 lastAlertDelivery 投递状态")
	}

	// 3. /api/serverStatus 应返回 appVersion 与子服 serverName。
	if _, err := db.Exec(`INSERT INTO servers(server_id, name, enabled, sort_order, created_at, updated_at) VALUES('survival', '生存主服', 1, 0, 1, 1)`); err != nil {
		t.Fatal(err)
	}
	server.Config.StatusServers = []StatusServerConfig{{Name: "主线", Host: "s1.example.test", DefaultPort: 25565, ServerID: "survival"}}
	server.status.SetMonitorStateForTest(true, 0)
	targetKey := statusmod.BuildStableTargetKey(StatusRecordTypeA, "survival", "s1.example.test", "主线", false)
	if err := server.persistStatusSample(ctx, statusTarget{Name: "主线", Host: "s1.example.test", Port: 25565, ServerID: "survival", Key: targetKey}, map[string]any{"online": true, "latencyMs": int64(10)}, time.Now()); err != nil {
		t.Fatal(err)
	}
	stRes := httptest.NewRecorder()
	server.ServeHTTP(stRes, httptest.NewRequest(http.MethodPost, "/api/serverStatus", nil))
	var stPayload struct {
		AppVersion string `json:"appVersion"`
		Servers    []struct {
			ServerName string `json:"serverName"`
		} `json:"servers"`
	}
	if err := json.Unmarshal(stRes.Body.Bytes(), &stPayload); err != nil {
		t.Fatal(err)
	}
	if stPayload.AppVersion == "" || len(stPayload.Servers) != 1 || stPayload.Servers[0].ServerName != "生存主服" {
		t.Fatalf("serverStatus 应返回 appVersion 与 serverName: %+v", stPayload)
	}
}
