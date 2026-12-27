package httpapi

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	adminmod "gbcserver/source/internal/modules/admin"
	"gbcserver/source/internal/store"
)

func openMiddlewareTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := store.OpenSQLite(":memory:", store.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := store.Migrate(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestStatusMonitorStartupFailureIsReturned(t *testing.T) {
	server, _ := testServer(t)
	server.status = nil

	if err := server.StartStatusMonitor(context.Background()); err == nil {
		t.Fatal("expected status monitor startup error")
	}
}

func TestMiddlewareSecurityHeadersAndSanitizedAccessLog(t *testing.T) {
	db := openMiddlewareTestDB(t)

	var mu sync.Mutex
	var entries []AccessLogEntry
	server, err := New(db, "", "", Config{
		AccessLogFunc: func(entry AccessLogEntry) {
			mu.Lock()
			entries = append(entries, entry)
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/publicConfig?session=secret-token&passwd=plain", nil)
	req.RemoteAddr = "203.0.113.10:54321"
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	for header, want := range map[string]string{
		"X-Content-Type-Options": "nosniff",
		"X-Frame-Options":        "SAMEORIGIN",
		"Referrer-Policy":        "same-origin",
		"Permissions-Policy":     "camera=(), microphone=(), geolocation=()",
	} {
		if got := rec.Header().Get(header); got != want {
			t.Fatalf("header %s = %q, want %q", header, got, want)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	if len(entries) != 1 {
		t.Fatalf("expected 1 access log entry, got %d", len(entries))
	}
	entry := entries[0]
	if entry.Method != http.MethodPost || entry.Path != "/api/publicConfig" || entry.Status != http.StatusOK || entry.RemoteIP != "203.0.113.10" || entry.Bytes <= 0 {
		t.Fatalf("unexpected access log entry: %+v", entry)
	}
	if strings.Contains(entry.Path, "secret-token") || strings.Contains(entry.Path, "passwd") {
		t.Fatalf("access log leaked query string: %q", entry.Path)
	}
}

func TestMiddlewareRecoversPanic(t *testing.T) {
	db := openMiddlewareTestDB(t)

	var loggedStatus int
	server, err := New(db, "", "", Config{
		AccessLogFunc: func(entry AccessLogEntry) {
			loggedStatus = entry.Status
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	server.mux.HandleFunc("/test-panic", func(http.ResponseWriter, *http.Request) {
		panic("boom")
	})

	req := httptest.NewRequest(http.MethodGet, "/test-panic", nil)
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 after panic, got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), `"success":false`) {
		t.Fatalf("unexpected panic body: %s", rec.Body.String())
	}
	if loggedStatus != http.StatusInternalServerError {
		t.Fatalf("expected access log status 500, got %d", loggedStatus)
	}
}

func TestMiddlewareRateLimitsSensitiveEndpointsPerIP(t *testing.T) {
	db := openMiddlewareTestDB(t)

	server, err := New(db, "", "", Config{
		AccessLogFunc:      func(AccessLogEntry) {},
		AuthRateLimitBurst: 2,
		MailRateLimitBurst: 1,
		RateLimitWindow:    time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}

	postLogin := func(ip string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/webLogin", strings.NewReader(`{"username":"nobody","password":"bad"}`))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = ip + ":12345"
		rec := httptest.NewRecorder()
		server.ServeHTTP(rec, req)
		return rec
	}

	if rec := postLogin("198.51.100.1"); rec.Code == http.StatusTooManyRequests {
		t.Fatalf("1st auth request should pass, got 429")
	}
	if rec := postLogin("198.51.100.1"); rec.Code == http.StatusTooManyRequests {
		t.Fatalf("2nd auth request should pass, got 429")
	}
	blocked := postLogin("198.51.100.1")
	if blocked.Code != http.StatusTooManyRequests {
		t.Fatalf("3rd auth request from same IP should return 429, got %d", blocked.Code)
	}
	if blocked.Header().Get("Retry-After") == "" {
		t.Fatal("expected Retry-After header on 429 response")
	}
	// 不同 IP 应有独立配额。
	if rec := postLogin("198.51.100.2"); rec.Code == http.StatusTooManyRequests {
		t.Fatalf("request from different IP should not be rate-limited")
	}

	// 旧版 /api?method=regist 走 mail 限流档位（burst=1）。
	postRegist := func(ip string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api?method=regist&name=Steve&passwd=secret&email=steve@example.com", nil)
		req.RemoteAddr = ip + ":22222"
		rec := httptest.NewRecorder()
		server.ServeHTTP(rec, req)
		return rec
	}
	if rec := postRegist("198.51.100.9"); rec.Code == http.StatusTooManyRequests {
		t.Fatalf("1st legacy regist request should pass, got 429")
	}
	if rec := postRegist("198.51.100.9"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("2nd legacy regist request should return 429, got %d", rec.Code)
	}
}

func TestPruneExpiredStateAndBackgroundCleanup(t *testing.T) {
	db := openMiddlewareTestDB(t)

	server, err := New(db, "", "", Config{
		AccessLogFunc:   func(AccessLogEntry) {},
		CleanupInterval: 15 * time.Millisecond,
		RateLimitWindow: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	server.sessions.Put("expired-web", "alice", now.Add(-time.Minute))
	server.sessions.Put("active-web", "bob", now.Add(time.Hour))
	server.adminSessions.Put("expired-admin", "root", now.Add(-time.Second))
	server.adminSessions.Put("active-admin", "root", now.Add(time.Hour))

	server.storeVerification("old@example.com", verificationRecord{Code: "111111", ExpiresAt: now.Add(-time.Minute), Kind: "register"})
	server.storeVerification("new@example.com", verificationRecord{Code: "222222", ExpiresAt: now.Add(5 * time.Minute), Kind: "register"})

	server.failureMu.Lock()
	server.adminFailures["stale-ip"] = adminFailure{count: 3, windowAt: now.Add(-20 * time.Minute)}
	server.adminFailures["locked-ip"] = adminFailure{count: 8, windowAt: now.Add(-12 * time.Minute), lockUntil: now.Add(3 * time.Minute)}
	server.adminFailures["recent-ip"] = adminFailure{count: 2, windowAt: now.Add(-2 * time.Minute)}
	server.failureMu.Unlock()

	server.admin.PutTOTPEnrollment("old-sess", adminmod.TOTPEnrollment{Secret: "OLD", ExpiresAt: now.Add(-time.Minute)})
	server.admin.PutTOTPEnrollment("new-sess", adminmod.TOTPEnrollment{Secret: "NEW", ExpiresAt: now.Add(time.Minute)})

	server.status.SetCachedTargetWithExpiry("old-srv", map[string]any{"online": true}, now.Add(-time.Minute))
	server.status.SetCachedTargetWithExpiry("new-srv", map[string]any{"online": true}, now.Add(time.Minute))

	server.rateLimiter.Allow("auth", "198.51.100.50")
	server.rateLimiter.mu.Lock()
	server.rateLimiter.buckets["auth:198.51.100.50"].lastSeen = now.Add(-10 * time.Minute)
	server.rateLimiter.mu.Unlock()
	server.rateLimiter.Allow("auth", "198.51.100.51")

	removed := server.PruneExpiredState(now)
	if removed != 7 {
		t.Fatalf("expected 7 expired items pruned, got %d", removed)
	}
	if server.sessions.Len() != 1 || server.adminSessions.Len() != 1 {
		t.Fatalf("expected 1 active web and 1 active admin session, got web=%d admin=%d", server.sessions.Len(), server.adminSessions.Len())
	}
	if len(server.verifications) != 1 || len(server.adminFailures) != 2 || server.admin.TOTPEnrollmentCount() != 1 || server.status.CachedTargetCount() != 1 || server.rateLimiter.Len() != 1 {
		t.Fatalf("unexpected remaining state sizes: verifications=%d failures=%d totp=%d status=%d buckets=%d",
			len(server.verifications), len(server.adminFailures), server.admin.TOTPEnrollmentCount(), server.status.CachedTargetCount(), server.rateLimiter.Len())
	}

	// 验证后台清理 Worker 可幂等启停并清理过期会话。
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	server.sessions.Put("bg-expired", "charlie", time.Now().Add(-time.Second))
	server.StartBackgroundCleanup(ctx)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if server.sessions.Len() == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if server.sessions.Len() != 1 {
		t.Fatalf("background cleanup did not prune expired session in time, remaining=%d", server.sessions.Len())
	}
	stopCtx, stopCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer stopCancel()
	if err := server.StopBackgroundCleanup(stopCtx); err != nil {
		t.Fatalf("StopBackgroundCleanup failed: %v", err)
	}
	server.StartBackgroundCleanup(ctx)
	stopCtx2, stopCancel2 := context.WithTimeout(context.Background(), 2*time.Second)
	defer stopCancel2()
	if err := server.StopBackgroundCleanup(stopCtx2); err != nil {
		t.Fatalf("re-StopBackgroundCleanup failed: %v", err)
	}
}
