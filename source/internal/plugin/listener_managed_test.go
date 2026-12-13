package plugin

import (
	"context"
	"net"
	"strconv"
	"sync"
	"testing"
	"time"
)

func TestServeManagedIndependentPortsRetryAlertAndRecovery(t *testing.T) {
	db := newTestDatabase(t)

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

	freeProbe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	freePort := freeProbe.Addr().(*net.TCPAddr).Port
	_ = freeProbe.Close()

	var mu sync.Mutex
	var latest []EndpointStatus
	alerts := make([]AlertEvent, 0, 2)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- ServeManaged(ctx, db, ListenerConfig{
			WhitelistAddress: "127.0.0.1:" + strconv.Itoa(occupiedPort),
			CouponAddress:    "127.0.0.1:" + strconv.Itoa(freePort),
			ExpectedServerID: "test-server",
		}, ManagedOptions{
			RetryInterval: 40 * time.Millisecond,
			AlertAfter:    90 * time.Millisecond,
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

	// 1. 兑换端口应独立就绪，不受白名单端口被占用影响
	waitFor("兑换端口独立就绪且白名单端口未就绪", 3*time.Second, func() bool {
		cp, ok1 := statusByKey("coupon")
		wl, ok2 := statusByKey("whitelist")
		return ok1 && ok2 && cp.Ready && !wl.Ready && wl.LastError != ""
	})

	// 2. 持续失败达到阈值后，应触发白名单端口的 outage 告警
	waitFor("白名单端口触发 outage 告警", 3*time.Second, func() bool {
		for _, ev := range alerts {
			if ev.Event == "outage" && ev.Endpoint.Key == "whitelist" {
				return true
			}
		}
		return false
	})

	// 3. 释放被占用的白名单端口，后台应自动重连并触发 recovery 通知
	_ = occupied.Close()
	occupiedClosed = true

	waitFor("白名单端口恢复就绪并触发 recovery 通知", 3*time.Second, func() bool {
		wl, ok := statusByKey("whitelist")
		if !ok || !wl.Ready {
			return false
		}
		for _, ev := range alerts {
			if ev.Event == "recovery" && ev.Endpoint.Key == "whitelist" {
				return true
			}
		}
		return false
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
