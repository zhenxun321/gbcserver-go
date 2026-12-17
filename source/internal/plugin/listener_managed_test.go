package plugin

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestServeManagedIndependentPortsRetryAlertAndRecovery(t *testing.T) {
	db := newTestDatabase(t)
	tokenStore := NewTokenStore(db)
	issued, err := tokenStore.Issue(context.Background(), "test-server", ScopeAll, nil)
	if err != nil {
		t.Fatalf("签发测试令牌失败: %v", err)
	}

	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	occupiedClosed := false
	defer func() {
		if !occupiedClosed {
			_ = occupied.Close()
		}
	}()
	occupiedPort := occupied.Addr().(*net.TCPAddr).Port

	var mu sync.Mutex
	var latest []EndpointStatus
	alerts := make([]AlertEvent, 0, 2)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	wlAddr := "127.0.0.1:" + strconv.Itoa(occupiedPort)
	done := make(chan error, 1)
	go func() {
		done <- ServeManaged(ctx, db, ListenerConfig{
			WhitelistAddress: wlAddr,
			ExpectedServerID: "test-server",
		}, ManagedOptions{
			RetryInterval:    40 * time.Millisecond,
			AlertAfter:       90 * time.Millisecond,
			HandshakeTimeout: 120 * time.Millisecond,
			OnStatusChange: func(items []EndpointStatus) {
				mu.Lock()
				latest = append([]EndpointStatus(nil), items...)
				mu.Unlock()
			},
			OnAlert: func(_ context.Context, event AlertEvent) {
				mu.Lock()
				alerts = append(alerts, event)
				mu.Unlock()
			},
		})
	}()

	waitFor := func(desc string, timeout time.Duration, check func() bool) {
		t.Helper()
		deadline := time.Now().Add(timeout)
		for time.Now().Before(deadline) {
			mu.Lock()
			ok := check()
			mu.Unlock()
			if ok {
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("等待 %s 超时", desc)
	}

	statusByKey := func(key string) (EndpointStatus, bool) {
		for _, item := range latest {
			if item.Key == key {
				return item, true
			}
		}
		return EndpointStatus{}, false
	}

	postJSON := func(url, body string) {
		t.Helper()
		req, reqErr := http.NewRequest(http.MethodPost, url, bytes.NewBufferString(body))
		if reqErr != nil {
			t.Fatal(reqErr)
		}
		req.Header.Set("Authorization", "Bearer "+issued.Secret)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(HeaderPluginName, "GBCPlugin")
		req.Header.Set(HeaderPluginVersion, "1.0.0")
		req.Header.Set(HeaderPluginProtocol, strconv.Itoa(CurrentPluginProtocol))
		resp, doErr := http.DefaultClient.Do(req)
		if doErr != nil {
			t.Fatalf("请求 %s 失败: %v", url, doErr)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("请求 %s 返回状态 %d", url, resp.StatusCode)
		}
	}

	// 1. 默认仅托管单一 GBCPlugin 接口（不默认启用 18095）
	waitFor("仅存在 whitelist 单个受管端口且初始未就绪", 3*time.Second, func() bool {
		wl, ok := statusByKey("whitelist")
		return len(latest) == 1 && ok && !wl.Listening && !wl.Ready && wl.LastError != ""
	})

	// 2. 持续绑定失败达到阈值后，应触发 outage 告警
	waitFor("端口触发 outage 告警", 3*time.Second, func() bool {
		for _, ev := range alerts {
			if ev.Event == "outage" && ev.Endpoint.Key == "whitelist" {
				return true
			}
		}
		return false
	})

	// 3. 释放端口后，应进入“监听中 · 等待 MC 握手”（Listening=true, Ready=false）
	_ = occupied.Close()
	occupiedClosed = true
	waitFor("端口绑定成功但等待 MC 握手", 3*time.Second, func() bool {
		wl, ok := statusByKey("whitelist")
		return ok && wl.Listening && !wl.Ready && wl.LastError == ""
	})

	// 4. 收到合法 /handshake 后，才真正变为 Ready=true 并触发 recovery 通知
	postJSON("http://"+wlAddr+"/handshake", `{"serverVersion":"Paper 1.21.4","pluginVersion":"1.0.0"}`)
	waitFor("MC 握手后就绪并触发 recovery 通知", 3*time.Second, func() bool {
		wl, ok := statusByKey("whitelist")
		if !ok || !wl.Ready || !wl.Listening || wl.LastHandshakeAt == 0 || wl.ServerVersion != "Paper 1.21.4" {
			return false
		}
		for _, ev := range alerts {
			if ev.Event == "recovery" && ev.Endpoint.Key == "whitelist" {
				return true
			}
		}
		return false
	})

	// 5. 超过 HandshakeTimeout 未收到心跳后，退回等待握手状态（Listening=true, Ready=false）
	waitFor("心跳超时后退回未就绪", 3*time.Second, func() bool {
		wl, ok := statusByKey("whitelist")
		return ok && wl.Listening && !wl.Ready && wl.LastError != ""
	})

	// 6. 收到 /heartbeat 后再次恢复就绪
	postJSON("http://"+wlAddr+"/heartbeat", `{"players":[]}`)
	waitFor("MC 心跳后恢复就绪", 3*time.Second, func() bool {
		wl, ok := statusByKey("whitelist")
		return ok && wl.Listening && wl.Ready && wl.LastError == ""
	})

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ServeManaged 取消退出返回错误: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("ServeManaged 未在取消后及时退出")
	}
}

func TestActivitySlotLatestWinsAndEffectiveHandshakeTimeout(t *testing.T) {
	slot := newActivitySlot()
	slot.Publish(MCActivity{ServerVersion: "v1", Event: "handshake"})
	slot.Publish(MCActivity{ServerVersion: "v2", Event: "heartbeat"})
	slot.Publish(MCActivity{ServerVersion: "v3", Event: "heartbeat"})

	select {
	case <-slot.notify:
	default:
		t.Fatal("期望收到唤醒通知")
	}
	got, ok := slot.Drain()
	if !ok || got.ServerVersion != "v3" {
		t.Fatalf("Latest-Wins 应保留最新事件 v3，实际=%+v ok=%v", got, ok)
	}
	if _, ok := slot.Drain(); ok {
		t.Fatal("取出后槽位应为空")
	}

	base := 90 * time.Second
	if got := effectiveHandshakeTimeout(base, 0); got != base {
		t.Fatalf("interval=0 应保持 base=%v，实际=%v", base, got)
	}
	if got := effectiveHandshakeTimeout(base, 30); got != base {
		t.Fatalf("interval=30s (3x=90s) 应为 90s，实际=%v", got)
	}
	if got := effectiveHandshakeTimeout(base, 120); got != 360*time.Second {
		t.Fatalf("interval=120s 应动态扩展到 360s，实际=%v", got)
	}
	if got := effectiveHandshakeTimeout(base, 999); got != 900*time.Second {
		t.Fatalf("interval=999s 应被钳制到 300s*3=900s，实际=%v", got)
	}
}

func TestHandshakeValidationAndMetadataSanitization(t *testing.T) {
	db := newTestDatabase(t)
	tokenStore := NewTokenStore(db)
	issued, err := tokenStore.Issue(context.Background(), "test-server", ScopeAll, nil)
	if err != nil {
		t.Fatalf("签发测试令牌失败: %v", err)
	}

	var received MCActivity
	handler := &Handler{
		Tokens:           tokenStore,
		ExpectedServerID: "test-server",
		OnMCActivity: func(ev MCActivity) {
			received = ev
		},
	}

	newReq := func(contentType, body string) *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/handshake", bytes.NewBufferString(body))
		req.RemoteAddr = "127.0.0.1:23456"
		req.Header.Set("Authorization", "Bearer "+issued.Secret)
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		return req
	}

	// 1. 非法 Content-Type 应返回 415
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, newReq("text/plain", `{}`))
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("非法 Content-Type 期望 415，实际=%d", rec.Code)
	}

	// 2. 尾随垃圾 JSON 应返回 400
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, newReq("application/json", `{"serverVersion":"Paper"} {"extra":1}`))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("尾随 JSON 期望 400，实际=%d", rec.Code)
	}

	// 3. 控制字符剥离、长度截断与心跳周期上报
	longVer := "Paper\r\n\t1.21.4-" + strings.Repeat("x", 200)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, newReq("application/json", `{"serverVersion":"Paper\r\n1.21.4-`+strings.Repeat("x", 200)+`","pluginVersion":"1.0.9\n\t","heartbeatIntervalSeconds":120}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("合法握手期望 200，实际=%d body=%s", rec.Code, rec.Body.String())
	}
	if strings.ContainsAny(received.ServerVersion, "\r\n\t") || len([]rune(received.ServerVersion)) != 128 {
		t.Fatalf("serverVersion 清理/截断不符合预期: len=%d val=%q (raw=%d)", len([]rune(received.ServerVersion)), received.ServerVersion, len(longVer))
	}
	if received.PluginVersion != "1.0.9" {
		t.Fatalf("pluginVersion 清理不符合预期: %q", received.PluginVersion)
	}
	if received.HeartbeatIntervalSeconds != 120 {
		t.Fatalf("heartbeatIntervalSeconds 期望 120，实际=%d", received.HeartbeatIntervalSeconds)
	}
}
