package httpapi

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gbcserver/source/internal/store"
)

func issueAdminAPIKeyForTest(t *testing.T, server *Server, adminSession, name string, scopes []string, allowedCIDRs, expiresAt string) (string, string) {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"action":       "issue",
		"name":         name,
		"scopes":       scopes,
		"allowedCidrs": allowedCIDRs,
		"expiresAt":    expiresAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/admin/api-keys", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Admin-Session", adminSession)
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 issuing api key, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Success bool   `json:"success"`
		APIKey  string `json:"apiKey"`
		Key     struct {
			KeyID     string `json:"keyId"`
			KeyPrefix string `json:"keyPrefix"`
		} `json:"key"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.Success || !strings.HasPrefix(resp.APIKey, store.AdminAPIKeyPrefix) || resp.Key.KeyID == "" || resp.Key.KeyPrefix != store.AdminAPIKeyPrefix+resp.Key.KeyID {
		t.Fatalf("unexpected issue response: %s", rec.Body.String())
	}
	return resp.Key.KeyID, resp.APIKey
}

func TestAdminAPIKeyMasterSwitchAndManagement(t *testing.T) {
	server, _ := testServer(t)
	adminSession := "test-admin-session"
	server.adminSessions.Put(adminSession, "admin", time.Now().Add(time.Hour))

	keyID, plaintext := issueAdminAPIKeyForTest(t, server, adminSession, "CI Bot", store.AllAdminAPIScopes(), "", "")

	// Default master switch is OFF -> 403
	req := httptest.NewRequest(http.MethodPost, "/api/admin/config", strings.NewReader(`{"action":"get"}`))
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+plaintext)
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when master switch disabled, got %d: %s", rec.Code, rec.Body.String())
	}

	// Enable master switch
	if err := server.configStore.Set(context.Background(), "adminApiKeyEnabled", "true"); err != nil {
		t.Fatal(err)
	}

	// Now loopback call with config scope succeeds
	req2 := httptest.NewRequest(http.MethodPost, "/api/admin/config", strings.NewReader(`{"action":"get"}`))
	req2.RemoteAddr = "127.0.0.1:12345"
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("X-Admin-API-Key", plaintext)
	rec2 := httptest.NewRecorder()
	server.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200 when master switch enabled, got %d: %s", rec2.Code, rec2.Body.String())
	}

	// List keys via Web session and verify lastUsedAt/lastUsedIp were recorded
	listReq := httptest.NewRequest(http.MethodPost, "/api/admin/api-keys", strings.NewReader(`{"action":"list"}`))
	listReq.Header.Set("Content-Type", "application/json")
	listReq.Header.Set("X-Admin-Session", adminSession)
	listRec := httptest.NewRecorder()
	server.ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK {
		t.Fatalf("expected 200 listing api keys, got %d: %s", listRec.Code, listRec.Body.String())
	}
	var listResp struct {
		Enabled bool                      `json:"enabled"`
		Keys    []store.AdminAPIKeyRecord `json:"keys"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if !listResp.Enabled || len(listResp.Keys) != 1 || listResp.Keys[0].KeyID != keyID || listResp.Keys[0].KeyPrefix != store.AdminAPIKeyPrefix+keyID {
		t.Fatalf("unexpected list response: %+v", listResp)
	}
	if listResp.Keys[0].LastUsedAt == nil || listResp.Keys[0].LastUsedIP != "127.0.0.1" {
		t.Fatalf("expected usage tracking to record loopback IP, got %+v", listResp.Keys[0])
	}

	// Revoke via Web session -> subsequent call returns 401
	revReq := httptest.NewRequest(http.MethodPost, "/api/admin/api-keys/"+keyID, nil)
	revReq.Header.Set("X-Admin-Session", adminSession)
	revRec := httptest.NewRecorder()
	server.ServeHTTP(revRec, revReq)
	if revRec.Code != http.StatusOK {
		t.Fatalf("expected 200 revoking api key, got %d: %s", revRec.Code, revRec.Body.String())
	}

	req3 := httptest.NewRequest(http.MethodPost, "/api/admin/config", strings.NewReader(`{"action":"get"}`))
	req3.RemoteAddr = "127.0.0.1:12345"
	req3.Header.Set("Content-Type", "application/json")
	req3.Header.Set("Authorization", "Bearer "+plaintext)
	rec3 := httptest.NewRecorder()
	server.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after revocation, got %d: %s", rec3.Code, rec3.Body.String())
	}
}

func TestAdminAPIKeyHTTPSAndCIDRAllowlist(t *testing.T) {
	server, _ := testServer(t)
	adminSession := "test-admin-session"
	server.adminSessions.Put(adminSession, "admin", time.Now().Add(time.Hour))
	if err := server.configStore.Set(context.Background(), "adminApiKeyEnabled", "true"); err != nil {
		t.Fatal(err)
	}
	_, plaintext := issueAdminAPIKeyForTest(t, server, adminSession, "NetOps", []string{store.AdminScopeConfig}, "10.20.0.0/24", "")

	// Non-loopback HTTP -> 403 (HTTPS required by default)
	reqHTTP := httptest.NewRequest(http.MethodPost, "/api/admin/config", strings.NewReader(`{"action":"get"}`))
	reqHTTP.RemoteAddr = "10.20.0.5:44321"
	reqHTTP.Header.Set("Content-Type", "application/json")
	reqHTTP.Header.Set("Authorization", "Bearer "+plaintext)
	recHTTP := httptest.NewRecorder()
	server.ServeHTTP(recHTTP, reqHTTP)
	if recHTTP.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-loopback HTTP, got %d: %s", recHTTP.Code, recHTTP.Body.String())
	}

	// Non-loopback HTTPS in allowed CIDR -> 200
	reqHTTPS := httptest.NewRequest(http.MethodPost, "/api/admin/config", strings.NewReader(`{"action":"get"}`))
	reqHTTPS.RemoteAddr = "10.20.0.5:44321"
	reqHTTPS.TLS = &tls.ConnectionState{}
	reqHTTPS.Header.Set("Content-Type", "application/json")
	reqHTTPS.Header.Set("Authorization", "Bearer "+plaintext)
	recHTTPS := httptest.NewRecorder()
	server.ServeHTTP(recHTTPS, reqHTTPS)
	if recHTTPS.Code != http.StatusOK {
		t.Fatalf("expected 200 for allowed CIDR over HTTPS, got %d: %s", recHTTPS.Code, recHTTPS.Body.String())
	}

	// Non-loopback HTTPS outside allowed CIDR -> 403
	reqBadIP := httptest.NewRequest(http.MethodPost, "/api/admin/config", strings.NewReader(`{"action":"get"}`))
	reqBadIP.RemoteAddr = "10.20.1.5:44321"
	reqBadIP.TLS = &tls.ConnectionState{}
	reqBadIP.Header.Set("Content-Type", "application/json")
	reqBadIP.Header.Set("Authorization", "Bearer "+plaintext)
	recBadIP := httptest.NewRecorder()
	server.ServeHTTP(recBadIP, reqBadIP)
	if recBadIP.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for disallowed CIDR, got %d: %s", recBadIP.Code, recBadIP.Body.String())
	}

	// Turning off adminApiKeyRequireHTTPS allows non-loopback HTTP for allowed CIDR
	if err := server.configStore.Set(context.Background(), "adminApiKeyRequireHTTPS", "false"); err != nil {
		t.Fatal(err)
	}
	reqHTTP2 := httptest.NewRequest(http.MethodPost, "/api/admin/config", strings.NewReader(`{"action":"get"}`))
	reqHTTP2.RemoteAddr = "10.20.0.5:44321"
	reqHTTP2.Header.Set("Content-Type", "application/json")
	reqHTTP2.Header.Set("Authorization", "Bearer "+plaintext)
	recHTTP2 := httptest.NewRecorder()
	server.ServeHTTP(recHTTP2, reqHTTP2)
	if recHTTP2.Code != http.StatusOK {
		t.Fatalf("expected 200 when HTTPS requirement disabled, got %d: %s", recHTTP2.Code, recHTTP2.Body.String())
	}
}

func TestAdminAPIKeyScopesHighRiskBlockAndQueryForbidden(t *testing.T) {
	server, _ := testServer(t)
	adminSession := "test-admin-session"
	server.adminSessions.Put(adminSession, "admin", time.Now().Add(time.Hour))
	if err := server.configStore.Set(context.Background(), "adminApiKeyEnabled", "true"); err != nil {
		t.Fatal(err)
	}

	_, usersKey := issueAdminAPIKeyForTest(t, server, adminSession, "UsersOnly", []string{store.AdminScopeUsers}, "", "")
	_, fullKey := issueAdminAPIKeyForTest(t, server, adminSession, "FullScopes", store.AllAdminAPIScopes(), "", "")

	// Query param auth is always rejected with 400
	qReq := httptest.NewRequest(http.MethodPost, "/api/admin/config?apiKey="+fullKey, strings.NewReader(`{"action":"get"}`))
	qReq.RemoteAddr = "127.0.0.1:12345"
	qRec := httptest.NewRecorder()
	server.ServeHTTP(qRec, qReq)
	if qRec.Code != http.StatusBadRequest || !strings.Contains(qRec.Body.String(), "query_auth_forbidden") {
		t.Fatalf("expected 400 query_auth_forbidden, got %d: %s", qRec.Code, qRec.Body.String())
	}

	// Users-only key can call legacy /api getAllUsers without session param
	legacyReq := httptest.NewRequest(http.MethodPost, "/api", strings.NewReader(`{"method":"getAllUsers"}`))
	legacyReq.RemoteAddr = "127.0.0.1:12345"
	legacyReq.Header.Set("Content-Type", "application/json")
	legacyReq.Header.Set("Authorization", "Bearer "+usersKey)
	legacyRec := httptest.NewRecorder()
	server.ServeHTTP(legacyRec, legacyReq)
	if legacyRec.Code != http.StatusOK || !strings.Contains(legacyRec.Body.String(), `"success":true`) {
		t.Fatalf("expected 200 for getAllUsers with users scope, got %d: %s", legacyRec.Code, legacyRec.Body.String())
	}

	// Users-only key cannot call getCoupons (coupons scope) -> 403
	couponReq := httptest.NewRequest(http.MethodPost, "/api", strings.NewReader(`{"method":"getCoupons"}`))
	couponReq.RemoteAddr = "127.0.0.1:12345"
	couponReq.Header.Set("Content-Type", "application/json")
	couponReq.Header.Set("Authorization", "Bearer "+usersKey)
	couponRec := httptest.NewRecorder()
	server.ServeHTTP(couponRec, couponReq)
	if couponRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for getCoupons with users-only scope, got %d: %s", couponRec.Code, couponRec.Body.String())
	}

	// Full-scope key is STILL hard-blocked (403) on ultra-high-risk endpoints
	highRiskCases := []struct {
		path string
		body string
	}{
		{"/api/admin/api-keys", `{"action":"list"}`},
		{"/api/admin/totp/begin", `{}`},
		{"/api/admin/control", `{"action":"reload"}`},
		{"/api/admin/setup", `{}`},
		{"/api/admin/update", `{"action":"apply"}`},
		{"/api/admin/backups/import", `{"filename":"dummy.zip"}`},
	}
	for _, tc := range highRiskCases {
		r := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
		r.RemoteAddr = "127.0.0.1:12345"
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+fullKey)
		w := httptest.NewRecorder()
		server.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for high-risk route %s with API key, got %d: %s", tc.path, w.Code, w.Body.String())
		}
	}

	// Full-scope key can still query read-only update status -> 200
	updStatusReq := httptest.NewRequest(http.MethodPost, "/api/admin/update", strings.NewReader(`{"action":"status"}`))
	updStatusReq.RemoteAddr = "127.0.0.1:12345"
	updStatusReq.Header.Set("Content-Type", "application/json")
	updStatusReq.Header.Set("Authorization", "Bearer "+fullKey)
	updStatusRec := httptest.NewRecorder()
	server.ServeHTTP(updStatusRec, updStatusReq)
	if updStatusRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for /api/admin/update status with config scope, got %d: %s", updStatusRec.Code, updStatusRec.Body.String())
	}

	// Full-scope key can update benign config (shopEnabled) -> 200
	okCfgReq := httptest.NewRequest(http.MethodPost, "/api/admin/config", strings.NewReader(`{"action":"update","values":{"shopEnabled":"false"}}`))
	okCfgReq.RemoteAddr = "127.0.0.1:12345"
	okCfgReq.Header.Set("Content-Type", "application/json")
	okCfgReq.Header.Set("Authorization", "Bearer "+fullKey)
	okCfgRec := httptest.NewRecorder()
	server.ServeHTTP(okCfgRec, okCfgReq)
	if okCfgRec.Code != http.StatusOK {
		t.Fatalf("expected 200 updating benign config key, got %d: %s", okCfgRec.Code, okCfgRec.Body.String())
	}

	// Full-scope key CANNOT update sensitive config keys -> 403
	for _, sensitiveKey := range []string{"adminUsername", "adminPassword", "adminPath", "adminApiKeyEnabled", "adminApiKeyRequireHTTPS", "updateCheckAPIBase"} {
		badCfgReq := httptest.NewRequest(http.MethodPost, "/api/admin/config", strings.NewReader(`{"action":"update","values":{"`+sensitiveKey+`":"x"}}`))
		badCfgReq.RemoteAddr = "127.0.0.1:12345"
		badCfgReq.Header.Set("Content-Type", "application/json")
		badCfgReq.Header.Set("Authorization", "Bearer "+fullKey)
		badCfgRec := httptest.NewRecorder()
		server.ServeHTTP(badCfgRec, badCfgReq)
		if badCfgRec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 updating sensitive config key %s via API key, got %d: %s", sensitiveKey, badCfgRec.Code, badCfgRec.Body.String())
		}
	}
}

func TestAdminAPIKeyExpiryAndBruteForceThrottle(t *testing.T) {
	server, _ := testServer(t)
	adminSession := "test-admin-session"
	server.adminSessions.Put(adminSession, "admin", time.Now().Add(time.Hour))
	if err := server.configStore.Set(context.Background(), "adminApiKeyEnabled", "true"); err != nil {
		t.Fatal(err)
	}

	// Issue already-expired key via store directly
	past := time.Now().Add(-time.Minute).UnixMilli()
	_, expiredPlaintext, err := server.adminAPIKeyStore().Issue(context.Background(), "Expired", []string{store.AdminScopeConfig}, "", &past)
	if err != nil {
		t.Fatal(err)
	}
	expReq := httptest.NewRequest(http.MethodPost, "/api/admin/config", strings.NewReader(`{"action":"get"}`))
	expReq.RemoteAddr = "127.0.0.1:12345"
	expReq.Header.Set("Content-Type", "application/json")
	expReq.Header.Set("Authorization", "Bearer "+expiredPlaintext)
	expRec := httptest.NewRecorder()
	server.ServeHTTP(expRec, expReq)
	if expRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for expired key, got %d: %s", expRec.Code, expRec.Body.String())
	}

	// Trigger brute-force lockout after 10 failures from a fresh IP
	_, validKey := issueAdminAPIKeyForTest(t, server, adminSession, "Valid", []string{store.AdminScopeConfig}, "", "")
	for i := 0; i < 10; i++ {
		r := httptest.NewRequest(http.MethodPost, "/api/admin/config", strings.NewReader(`{"action":"get"}`))
		r.RemoteAddr = "198.51.100.22:55555"
		r.TLS = &tls.ConnectionState{}
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer gbc_ak_invalid_secret")
		w := httptest.NewRecorder()
		server.ServeHTTP(w, r)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: expected 401, got %d", i+1, w.Code)
		}
	}
	// 11th request from same IP (even with valid key) is locked -> 429
	lockedReq := httptest.NewRequest(http.MethodPost, "/api/admin/config", strings.NewReader(`{"action":"get"}`))
	lockedReq.RemoteAddr = "198.51.100.22:55555"
	lockedReq.TLS = &tls.ConnectionState{}
	lockedReq.Header.Set("Content-Type", "application/json")
	lockedReq.Header.Set("Authorization", "Bearer "+validKey)
	lockedRec := httptest.NewRecorder()
	server.ServeHTTP(lockedRec, lockedReq)
	if lockedRec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 after 10 failures, got %d: %s", lockedRec.Code, lockedRec.Body.String())
	}
}
