package plugin

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"gbcserver/source/internal/store"
)

func TestAuthFailureThrottleLocksAndResets(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	throttle := NewAuthFailureThrottle(func() AuthFailurePolicy {
		return AuthFailurePolicy{
			MaxFailures:  3,
			Window:       5 * time.Minute,
			LockDuration: 10 * time.Minute,
		}
	})
	throttle.Now = func() time.Time { return now }

	if locked, _ := throttle.CheckLocked("203.0.113.9"); locked {
		t.Fatalf("expected ip to start unlocked")
	}
	if locked, _ := throttle.RecordFailure("203.0.113.9"); locked {
		t.Fatalf("1st failure should not lock")
	}
	if locked, _ := throttle.RecordFailure("203.0.113.9"); locked {
		t.Fatalf("2nd failure should not lock")
	}
	locked, retryAfter := throttle.RecordFailure("203.0.113.9")
	if !locked || retryAfter != 10*time.Minute {
		t.Fatalf("3rd failure should lock for 10m, got locked=%v retryAfter=%v", locked, retryAfter)
	}
	if stillLocked, _ := throttle.CheckLocked("203.0.113.9"); !stillLocked {
		t.Fatalf("expected CheckLocked to report locked")
	}

	// 另一 IP 不受影响，且成功认证后重置计数。
	throttle.RecordFailure("198.51.100.2")
	throttle.Reset("198.51.100.2")
	if locked, _ := throttle.RecordFailure("198.51.100.2"); locked {
		t.Fatalf("expected reset ip not to lock on single failure")
	}

	// 锁定期满后自动解除。
	now = now.Add(11 * time.Minute)
	if stillLocked, _ := throttle.CheckLocked("203.0.113.9"); stillLocked {
		t.Fatalf("expected lock to expire after 10m")
	}
}

func TestNodeTrackerMultiServerAndMultiIPConflict(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	tracker := NewNodeTracker()

	tracker.Record(MCActivity{
		ServerID:                 "lobby",
		ServerVersion:            "Paper 1.21.4",
		PluginVersion:            "1.0.0",
		HeartbeatIntervalSeconds: 30,
		OnlinePlayers:            12,
		RemoteIP:                 "127.0.0.1",
		Transport:                "lan",
		Event:                    "handshake",
		OccurredAt:               now,
	})
	tracker.Record(MCActivity{
		ServerID:                 "survival",
		ServerVersion:            "Purpur 1.21.4",
		PluginVersion:            "1.0.0",
		HeartbeatIntervalSeconds: 60,
		OnlinePlayers:            25,
		RemoteIP:                 "203.0.113.10",
		Transport:                "public",
		Event:                    "heartbeat",
		OccurredAt:               now,
	})

	// 2 分钟后：lobby 心跳超时（max(90s, 3*30s)=90s），survival 仍在线（3*60s=180s）。
	snap := tracker.Snapshot(now.Add(2 * time.Minute))
	if len(snap) != 2 {
		t.Fatalf("expected 2 nodes, got %d", len(snap))
	}
	byID := map[string]NodeStatus{}
	for _, n := range snap {
		byID[n.ServerID] = n
	}
	if byID["lobby"].Ready {
		t.Fatalf("expected lobby to be offline after 120s (timeout 90s)")
	}
	if !byID["survival"].Ready || byID["survival"].Transport != "public" || byID["survival"].OnlinePlayers != 25 {
		t.Fatalf("expected survival to stay ready, got %+v", byID["survival"])
	}
	if byID["survival"].MultiIPConflict {
		t.Fatalf("expected no multi-IP conflict yet")
	}

	// 5 分钟内同一 survival server_id 从另一公网 IP 发来心跳，应触发 MultiIPConflict。
	tracker.Record(MCActivity{
		ServerID:                 "survival",
		HeartbeatIntervalSeconds: 60,
		RemoteIP:                 "198.51.100.77",
		Transport:                "public",
		Event:                    "heartbeat",
		OccurredAt:               now.Add(3 * time.Minute),
	})
	survivalNode, ok := tracker.Get("survival", now.Add(3*time.Minute))
	if !ok || !survivalNode.MultiIPConflict || len(survivalNode.RecentIPs) < 2 {
		t.Fatalf("expected multi-IP conflict on survival, got %+v", survivalNode)
	}
}

func TestHandlerPublicModeSecurityAndPerServerCIDR(t *testing.T) {
	ctx := context.Background()
	db, err := store.OpenSQLite(":memory:", store.OpenOptions{})
	if err != nil {
		t.Fatalf("OpenSQLite failed: %v", err)
	}
	defer db.Close()
	if err := store.Migrate(ctx, db); err != nil {
		t.Fatalf("Migrate failed: %v", err)
	}

	servers := store.NewServerStore(db, db)
	if _, err := servers.Create(ctx, store.ServerRecord{
		ServerID:     "survival",
		Name:         "生存服",
		Enabled:      true,
		AllowedCIDRs: "203.0.113.0/24",
	}); err != nil {
		t.Fatalf("create survival server failed: %v", err)
	}
	if _, err := servers.Create(ctx, store.ServerRecord{
		ServerID: "disabled-srv",
		Name:     "停用服",
		Enabled:  false,
	}); err != nil {
		t.Fatalf("create disabled-srv failed: %v", err)
	}

	tokens := NewTokenStore(db)
	survivalIssued, err := tokens.Issue(ctx, "survival", ScopeAll, nil)
	if err != nil {
		t.Fatalf("issue survival token failed: %v", err)
	}
	survivalToken := survivalIssued.Secret
	disabledIssued, err := tokens.Issue(ctx, "disabled-srv", ScopeAll, nil)
	if err != nil {
		t.Fatalf("issue disabled token failed: %v", err)
	}
	disabledToken := disabledIssued.Secret

	tracker := NewNodeTracker()
	throttle := NewAuthFailureThrottle(func() AuthFailurePolicy {
		return AuthFailurePolicy{MaxFailures: 2, Window: time.Minute, LockDuration: 5 * time.Minute}
	})
	svc := NewSQLiteService(db)
	handler := &Handler{
		Tokens:          tokens,
		Whitelist:       svc,
		Coupons:         svc,
		Items:           svc,
		ServerValidator: NewSQLiteServerValidator(db, db),
		PublicMode:      true,
		RequireHTTPS:    true,
		AuthThrottle:    throttle,
		OnMCActivity:    tracker.Record,
	}

	sendHandshake := func(remoteAddr string, useTLS bool, bearer string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]any{
			"plugin":                   "GBCPlugin",
			"pluginVersion":            "1.0.0",
			"serverVersion":            "Paper 1.21.4",
			"protocolVersion":          1,
			"heartbeatIntervalSeconds": 30,
		})
		req := httptest.NewRequest(http.MethodPost, "/handshake", bytes.NewReader(body))
		req.RemoteAddr = remoteAddr
		req.Header.Set("Content-Type", "application/json")
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		if useTLS {
			req.TLS = &tls.ConnectionState{}
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// 1. 公网模式明文 HTTP 必须被 403 https_required 拦截。
	if rec := sendHandshake("203.0.113.10:50000", false, survivalToken); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for plain HTTP in public mode, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 2. HTTPS + 命中按服 CIDR 白名单 -> 200，并写入 NodeTracker。
	if rec := sendHandshake("203.0.113.10:50001", true, survivalToken); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for allowed survival CIDR over HTTPS, got %d body=%s", rec.Code, rec.Body.String())
	}
	node, ok := tracker.Get("survival", time.Now())
	if !ok || !node.Ready || node.LastRemoteIP != "203.0.113.10" || node.Transport != "public" {
		t.Fatalf("unexpected tracked node: ok=%v node=%+v", ok, node)
	}

	// 3. HTTPS + 未命中 survival 的 allowed_cidrs -> 403 source_not_allowed。
	if rec := sendHandshake("198.51.100.8:50002", true, survivalToken); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for disallowed IP, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 4. 已停用子服 -> 403 server_disabled。
	if rec := sendHandshake("203.0.113.10:50003", true, disabledToken); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for disabled server, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 5. 连续错误 Token 401 -> 触发 429 锁定。
	if rec := sendHandshake("203.0.113.99:50004", true, "bad-token-1"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on 1st bad token, got %d", rec.Code)
	}
	if rec := sendHandshake("203.0.113.99:50005", true, "bad-token-2"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on 2nd bad token (MaxFailures=2), got %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := sendHandshake("203.0.113.99:50006", true, survivalToken); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected locked IP to stay 429 even with valid token, got %d", rec.Code)
	}
}
