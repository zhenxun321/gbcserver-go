package status_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	statusmod "gbcserver/source/internal/modules/status"
	"gbcserver/source/internal/store"
)

func openTestStatusDB(t *testing.T) (*sql.DB, *sql.DB) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "status.db")
	db, err := store.OpenReadWrite(dbPath)
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := store.Migrate(context.Background(), db); err != nil {
		t.Fatalf("初始化 Schema 失败: %v", err)
	}
	readDB, err := store.OpenReadOnly(dbPath)
	if err != nil {
		t.Fatalf("打开只读连接失败: %v", err)
	}
	t.Cleanup(func() { _ = readDB.Close() })
	return db, readDB
}

func TestStatusWorkerLifecycleAndConfigReset(t *testing.T) {
	db, readDB := openTestStatusDB(t)
	svc := statusmod.NewService(db, readDB, 10*time.Second, nil)

	var sampleCalls atomic.Int32
	sampled := make(chan struct{}, 4)

	ctx := context.Background()
	err := svc.StartMonitor(ctx, statusmod.MonitorHooks{
		IsEnabled: func(context.Context) bool { return true },
		Interval:  func(context.Context) time.Duration { return time.Hour },
		Sample: func(context.Context) error {
			sampleCalls.Add(1)
			select {
			case sampled <- struct{}{}:
			default:
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("启动状态监控 Worker 失败: %v", err)
	}
	// 重复启动应幂等忽略，不会启动第二个循环。
	if err := svc.StartMonitor(ctx, statusmod.MonitorHooks{}); err != nil {
		t.Fatalf("重复启动不应报错: %v", err)
	}

	select {
	case <-sampled:
	case <-time.After(2 * time.Second):
		t.Fatal("启动后应立即执行首次采样")
	}

	stats := svc.Stats()
	if !stats.Running || stats.StartedAt == 0 || stats.ConsecutiveOK < 1 {
		t.Fatalf("Worker 可观测状态异常: %+v", stats)
	}

	// 发送配置变更通知不应阻塞。
	svc.NotifyConfigChanged()

	stopCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := svc.StopMonitor(stopCtx); err != nil {
		t.Fatalf("优雅停止 Worker 失败: %v", err)
	}
	if svc.MonitorRunning() {
		t.Fatal("停止后 MonitorRunning 应为 false")
	}
	if sampleCalls.Load() != 1 {
		t.Fatalf("长间隔下应仅执行 1 次初始采样，实际=%d", sampleCalls.Load())
	}
}

func TestStatusSingleflightAndCachePruning(t *testing.T) {
	db, readDB := openTestStatusDB(t)
	svc := statusmod.NewService(db, readDB, 10*time.Second, nil)

	var executions atomic.Int32
	gate := make(chan struct{})
	var wg sync.WaitGroup
	results := make([]map[string]any, 6)

	for i := range results {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx] = svc.DoSingleflight(context.Background(), "play.example:25565", 2*time.Second, func(context.Context) map[string]any {
				executions.Add(1)
				<-gate
				return map[string]any{"online": true, "latencyMs": int64(18)}
			})
		}(i)
	}

	time.Sleep(40 * time.Millisecond)
	close(gate)
	wg.Wait()

	if executions.Load() != 1 {
		t.Fatalf("6 个并发请求应合并为 1 次探测，实际=%d", executions.Load())
	}
	for i, res := range results {
		if online, _ := res["online"].(bool); !online {
			t.Fatalf("第 %d 个并发结果应为 online=true，实际=%+v", i, res)
		}
	}

	now := time.Now()
	svc.SetCachedTargetWithExpiry("expired-key", map[string]any{"online": false}, now.Add(-time.Second))
	svc.SetCachedTargetWithExpiry("active-key", map[string]any{"online": true}, now.Add(time.Minute))
	if removed := svc.PruneExpiredCache(now); removed != 1 {
		t.Fatalf("应清理 1 条过期缓存，实际=%d", removed)
	}
	if svc.CachedTargetCount() != 1 || svc.CachedTarget("active-key") == nil {
		t.Fatalf("存活缓存状态异常: count=%d", svc.CachedTargetCount())
	}
}

func TestStatusPersistSampleCompactionAndHistory(t *testing.T) {
	db, readDB := openTestStatusDB(t)
	svc := statusmod.NewService(db, readDB, 10*time.Second, nil)
	ctx := context.Background()

	target := statusmod.Target{
		Name: "主线路",
		Host: "mc.example.com",
		Port: 25565,
		Key:  "mc.example.com:25565",
	}
	t1 := time.Now().Add(-2 * time.Minute)
	t2 := time.Now().Add(-1 * time.Minute)
	if err := svc.PersistSample(ctx, target, map[string]any{"online": true, "version": "1.21.1", "latencyMs": int64(22)}, t1); err != nil {
		t.Fatal(err)
	}
	if err := svc.PersistSample(ctx, target, map[string]any{"online": false, "error": "timeout"}, t2); err != nil {
		t.Fatal(err)
	}

	latest, checkedAt, err := svc.LatestSample(ctx, target.Key)
	if err != nil {
		t.Fatal(err)
	}
	if checkedAt != t2.UnixMilli() || latest["online"] != false {
		t.Fatalf("最新样本异常: checkedAt=%d latest=%+v", checkedAt, latest)
	}

	// 验证历史样本的 status_json 已被压缩为 "{}"。
	var compactedCount int
	if err := db.QueryRow("SELECT COUNT(*) FROM status_samples WHERE server_key=? AND status_json='{}'", target.Key).Scan(&compactedCount); err != nil {
		t.Fatal(err)
	}
	if compactedCount != 1 {
		t.Fatalf("旧样本应被压缩为 {}，实际 compactedCount=%d", compactedCount)
	}

	history, err := svc.History(ctx, target.Key, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if history.SampleCount7d != 2 || history.AvailabilityPercent != 50 || len(history.Samples) != 2 {
		t.Fatalf("历史可用率统计异常: %+v", history)
	}
	if !history.Samples[0].Online || history.Samples[1].Online {
		t.Fatalf("历史样本应按时间升序排列: %+v", history.Samples)
	}
}

func startFakeMinecraftStatusServer(t *testing.T, motd string, onlinePlayers, maxPlayers int) (string, int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("启动模拟 MC 状态监听失败: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			conn, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(2 * time.Second))
				if _, err := statusmod.ReadStatusPacket(c); err != nil {
					return
				}
				if _, err := statusmod.ReadStatusPacket(c); err != nil {
					return
				}
				payloadBytes, _ := json.Marshal(map[string]any{
					"version":     map[string]any{"name": "Paper 1.21.4", "protocol": 769},
					"players":     map[string]any{"online": onlinePlayers, "max": maxPlayers},
					"description": map[string]any{"text": motd},
				})
				var body bytes.Buffer
				body.Write(statusmod.EncodeVarInt(0x00))
				body.Write(statusmod.EncodeString(string(payloadBytes)))
				_ = statusmod.WriteStatusPacket(c, body.Bytes())
			}(conn)
		}
	}()

	host, portText, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}
	return host, port
}

func TestStatusSampleTargetsAndProbeDirectAndSRV(t *testing.T) {
	db, readDB := openTestStatusDB(t)
	svc := statusmod.NewService(db, readDB, 30*time.Second, nil)
	ctx := context.Background()

	mcHost, mcPort := startFakeMinecraftStatusServer(t, "§aGBC Modular Status", 7, 100)

	targets := []statusmod.Target{
		{
			Name:       "直连线路",
			Host:       mcHost,
			Port:       mcPort,
			RecordType: statusmod.RecordTypeA,
			Key:        mcHost + ":" + strconv.Itoa(mcPort),
		},
		{
			Name:       "SRV 线路",
			Host:       "play.gbc.test",
			Port:       25565,
			RecordType: statusmod.RecordTypeSRV,
			Key:        "srv:play.gbc.test",
		},
	}

	opts := statusmod.ProbeOptions{
		Timeout: 2 * time.Second,
		SRVLookup: func(ctx context.Context, service, proto, name string) (string, []*net.SRV, error) {
			if service != "minecraft" || proto != "tcp" || name != "play.gbc.test" {
				return "", nil, net.UnknownNetworkError("unexpected srv lookup")
			}
			return "_minecraft._tcp.play.gbc.test.", []*net.SRV{
				{Target: mcHost + ".", Port: uint16(mcPort), Priority: 1, Weight: 10},
			}, nil
		},
	}

	updated, allOffline, sampledAt, err := svc.SampleTargets(ctx, targets, opts)
	if err != nil {
		t.Fatalf("SampleTargets 执行失败: %v", err)
	}
	if allOffline {
		t.Fatal("两条模拟线路均在线，allOffline 应为 false")
	}
	if sampledAt.IsZero() {
		t.Fatal("sampledAt 不应为零值")
	}
	if !updated[1].ResolvedViaSRV || updated[1].ResolvedHost != mcHost || updated[1].ResolvedPort != mcPort {
		t.Fatalf("SRV 解析元数据未正确回填: %+v", updated[1])
	}

	// 验证数据库已持久化两条样本且缓存命中。
	for _, target := range updated {
		latest, _, err := svc.LatestSample(ctx, target.Key)
		if err != nil {
			t.Fatalf("读取 %s 最新样本失败: %v", target.Key, err)
		}
		if online, _ := latest["online"].(bool); !online {
			t.Fatalf("线路 %s 样本应为 online=true，实际=%+v", target.Key, latest)
		}
		if motd, _ := latest["motd"].(string); motd != "GBC Modular Status" {
			t.Fatalf("线路 %s MOTD 清洗结果异常: %q", target.Key, motd)
		}
		if cached := svc.CachedTarget(target.Key); cached == nil {
			t.Fatalf("线路 %s 探测后应写入目标缓存", target.Key)
		}
	}
}

func TestStatusEvaluateAndDispatchAlertWithSSRFPolicy(t *testing.T) {
	db, readDB := openTestStatusDB(t)
	svc := statusmod.NewService(db, readDB, 10*time.Second, nil)
	ctx := context.Background()

	var webhookBodies []string
	var mu sync.Mutex
	webhookSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		webhookBodies = append(webhookBodies, string(raw))
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer webhookSrv.Close()

	cfg := statusmod.AlertRuntimeConfig{
		AlertAfter:      2 * time.Minute,
		EmailEnabled:    true,
		Email:           "ops@example.com",
		WebhookEnabled:  true,
		WebhookURL:      webhookSrv.URL,
		WebhookMethod:   "POST",
		RecoveryEnabled: true,
	}

	t0 := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	// 1. 首次离线：仅记录起始时间，不立即告警。
	ev, started, err := svc.EvaluateAlert(ctx, cfg, true, true, t0)
	if err != nil || ev != "" || !started.Equal(t0) {
		t.Fatalf("首次离线不应触发告警: ev=%q started=%v err=%v", ev, started, err)
	}
	// 2. 离线满 2 分钟：触发 outage。
	ev, started, err = svc.EvaluateAlert(ctx, cfg, true, true, t0.Add(2*time.Minute))
	if err != nil || ev != "outage" || !started.Equal(t0) {
		t.Fatalf("离线满阈值应触发 outage: ev=%q started=%v err=%v", ev, started, err)
	}
	// 3. 持续离线再次检测：去重，不重复触发。
	ev, _, err = svc.EvaluateAlert(ctx, cfg, true, true, t0.Add(4*time.Minute))
	if err != nil || ev != "" {
		t.Fatalf("持续离线不应重复触发告警: ev=%q err=%v", ev, err)
	}
	// 4. 恢复在线：触发 recovery。
	ev, started, err = svc.EvaluateAlert(ctx, cfg, true, false, t0.Add(5*time.Minute))
	if err != nil || ev != "recovery" || !started.Equal(t0) {
		t.Fatalf("恢复在线应触发 recovery: ev=%q started=%v err=%v", ev, started, err)
	}

	// 验证 DispatchAlert 同时触发邮件回调与允许内网时的 Webhook。
	emailCalled := false
	targets := []statusmod.Target{{Name: "主线路", Host: "play.example.com", Port: 25565, RecordType: statusmod.RecordTypeA}}
	svc.DispatchAlert(ctx, cfg, "outage", t0, targets, statusmod.AlertDispatchOptions{
		MailEnabled:         true,
		AllowPrivateWebhook: true,
		SendEmail: func(_ context.Context, recovered bool, state string, outageStartedAt, _ time.Time, targetLines []string) error {
			emailCalled = !recovered && state != "" && outageStartedAt.Equal(t0) && len(targetLines) == 1
			return nil
		},
	})
	if !emailCalled {
		t.Fatal("DispatchAlert 应调用 SendEmail 回调")
	}
	mu.Lock()
	receivedCount := len(webhookBodies)
	firstBody := ""
	if receivedCount > 0 {
		firstBody = webhookBodies[0]
	}
	mu.Unlock()
	if receivedCount != 1 || !strings.Contains(firstBody, `"event":"outage"`) {
		t.Fatalf("DispatchAlert Webhook 请求体异常: count=%d body=%s", receivedCount, firstBody)
	}

	// 验证 SSRF 防护：allowPrivate=false 时必须拦截回环地址 Webhook。
	if _, err := statusmod.SendAlertWebhookWithPolicy(ctx, webhookSrv.URL, "POST", "", `{"event":"outage"}`, "application/json", false); err == nil {
		t.Fatal("allowPrivate=false 时应拦截 127.0.0.1 内网 Webhook 请求")
	}
}

func TestStatusUpdatePortOverrideAndInvalidateResponseCache(t *testing.T) {
	db, readDB := openTestStatusDB(t)
	svc := statusmod.NewService(db, readDB, 30*time.Second, nil)
	ctx := context.Background()

	svc.StoreResponse([]byte(`{"cached":true}`), time.Minute)
	if _, ok := svc.CachedResponse(); !ok {
		t.Fatal("应命中刚写入的状态响应缓存")
	}
	if err := svc.UpdatePortOverride(ctx, "主线路", "play.example.com", 25577, true); err != nil {
		t.Fatalf("UpdatePortOverride 失败: %v", err)
	}
	if _, ok := svc.CachedResponse(); ok {
		t.Fatal("UpdatePortOverride 提交后应失效响应缓存")
	}
	var namePort, hostPort int
	if err := db.QueryRowContext(ctx, "SELECT port FROM ports WHERE key = ?", "主线路").Scan(&namePort); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, "SELECT port FROM ports WHERE key = ?", "play.example.com").Scan(&hostPort); err != nil {
		t.Fatal(err)
	}
	if namePort != 25577 || hostPort != 25577 {
		t.Fatalf("端口覆盖写入不匹配: namePort=%d hostPort=%d", namePort, hostPort)
	}
}
