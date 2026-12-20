package httpapi

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"gbcserver/source/internal/plugin"
	"gbcserver/source/internal/store"
)

func TestPublicPluginEndpointLifecycleAndSecurity(t *testing.T) {
	ctx := context.Background()
	db, err := store.OpenSQLite(":memory:", store.OpenOptions{})
	if err != nil {
		t.Fatalf("OpenSQLite failed: %v", err)
	}
	defer db.Close()
	if err := store.Migrate(ctx, db); err != nil {
		t.Fatalf("Migrate failed: %v", err)
	}

	cfgStore := store.NewConfigStore(db, db)
	serverStore := store.NewServerStore(db, db)
	if _, err := serverStore.Create(ctx, store.ServerRecord{
		ServerID: "survival",
		Name:     "生存服",
		Enabled:  true,
	}); err != nil {
		t.Fatalf("create server failed: %v", err)
	}

	tokens := plugin.NewTokenStore(db)
	issued, err := tokens.Issue(ctx, "survival", plugin.ScopeAll, nil)
	if err != nil {
		t.Fatalf("issue plugin token failed: %v", err)
	}
	token := issued.Secret

	srv, err := New(db, "", "", Config{
		RateLimitDisabled: true,
	})
	if err != nil {
		t.Fatalf("httpapi.New failed: %v", err)
	}

	makeReq := func(path string, useTLS bool, remoteAddr string, headers map[string]string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]any{
			"plugin":                   "GBCPlugin",
			"pluginVersion":            "1.0.0",
			"serverVersion":            "Paper 1.21.4",
			"protocolVersion":          1,
			"heartbeatIntervalSeconds": 30,
		})
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
		req.RemoteAddr = remoteAddr
		req.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		if useTLS {
			req.TLS = &tls.ConnectionState{}
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}

	// 1. 默认关闭公网插件入口 -> 404。
	if rec := makeReq("/plugin-api/handshake", true, "203.0.113.10:40000", map[string]string{
		"Authorization": "Bearer " + token,
	}); rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 when pluginPublicAccessEnabled=false, got %d", rec.Code)
	}

	// 2. 开启公网插件入口后，明文 HTTP 拒绝（403），查询参数 token 拒绝（400）。
	if err := cfgStore.Set(ctx, "pluginPublicAccessEnabled", "true"); err != nil {
		t.Fatalf("enable pluginPublicAccessEnabled failed: %v", err)
	}
	if rec := makeReq("/plugin-api/handshake", false, "203.0.113.10:40001", map[string]string{
		"Authorization": "Bearer " + token,
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for plain HTTP on public plugin endpoint, got %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := makeReq("/plugin-api/handshake?token="+token, true, "203.0.113.10:40002", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when token passed in query string, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 3. 信任反代（10.0.0.2）透传 X-Forwarded-Proto: https + X-Forwarded-For -> 200，并追踪节点状态。
	if err := cfgStore.Set(ctx, "trustedProxies", "10.0.0.0/24"); err != nil {
		t.Fatalf("set trustedProxies failed: %v", err)
	}
	if rec := makeReq("/plugin-api/handshake", false, "10.0.0.2:40003", map[string]string{
		"Authorization":     "Bearer " + token,
		"X-Forwarded-Proto": "https",
		"X-Forwarded-For":   "203.0.113.25",
	}); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 via trusted HTTPS reverse proxy, got %d body=%s", rec.Code, rec.Body.String())
	}
	nodes := srv.PluginNodes()
	if len(nodes) != 1 || nodes[0].ServerID != "survival" || !nodes[0].Ready || nodes[0].LastRemoteIP != "203.0.113.25" || nodes[0].Transport != "public" {
		t.Fatalf("unexpected PluginNodes snapshot: %+v", nodes)
	}

	// 4. 热切换自定义路径 /mc-gateway 后，新路径生效、旧路径返回 404。
	if err := cfgStore.Set(ctx, "pluginPublicPath", "/mc-gateway"); err != nil {
		t.Fatalf("set pluginPublicPath failed: %v", err)
	}
	if rec := makeReq("/plugin-api/handshake", true, "203.0.113.25:40004", map[string]string{
		"Authorization": "Bearer " + token,
	}); rec.Code != http.StatusNotFound {
		t.Fatalf("expected old /plugin-api path to return 404 after path switch, got %d", rec.Code)
	}
	if rec := makeReq("/mc-gateway/handshake", true, "203.0.113.25:40005", map[string]string{
		"Authorization": "Bearer " + token,
	}); rec.Code != http.StatusOK {
		t.Fatalf("expected new /mc-gateway/handshake to return 200, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 5. 401 防爆破限流遵循可信反代解析后的真实客户端 IP。
	if err := cfgStore.Set(ctx, "pluginAuthMaxFailures", "2"); err != nil {
		t.Fatalf("set pluginAuthMaxFailures failed: %v", err)
	}
	if rec := makeReq("/mc-gateway/handshake", false, "10.0.0.2:40006", map[string]string{
		"Authorization":     "Bearer wrong-1",
		"X-Forwarded-Proto": "https",
		"X-Forwarded-For":   "198.51.100.66",
	}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on 1st invalid token, got %d", rec.Code)
	}
	if rec := makeReq("/mc-gateway/handshake", false, "10.0.0.2:40007", map[string]string{
		"Authorization":     "Bearer wrong-2",
		"X-Forwarded-Proto": "https",
		"X-Forwarded-For":   "198.51.100.66",
	}); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on 2nd invalid token from same forwarded IP, got %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestValidateAdminConfigPublicPluginKeys(t *testing.T) {
	if got, err := validateAdminConfigValue("pluginPublicPath", "mc-gateway/"); err != nil || got != "/mc-gateway" {
		t.Fatalf("expected /mc-gateway, got %q err=%v", got, err)
	}
	for _, bad := range []string{"", "/", "/api", "/api/v1", "/healthz", "/plugin/../api", "/bad path"} {
		if _, err := validateAdminConfigValue("pluginPublicPath", bad); err == nil {
			t.Fatalf("expected invalid pluginPublicPath %q to fail validation", bad)
		}
	}
	if got, err := validateAdminConfigValue("pluginPublicAccessEnabled", "true"); err != nil || got != "true" {
		t.Fatalf("expected true, got %q err=%v", got, err)
	}
	if got, err := validateAdminConfigValue("pluginPublicRequireHTTPS", "false"); err != nil || got != "false" {
		t.Fatalf("expected false, got %q err=%v", got, err)
	}
	if got, err := validateAdminConfigValue("pluginAuthMaxFailures", "20"); err != nil || got != "20" {
		t.Fatalf("expected 20, got %q err=%v", got, err)
	}
	if _, err := validateAdminConfigValue("pluginAuthMaxFailures", "0"); err == nil {
		t.Fatalf("expected 0 to fail pluginAuthMaxFailures validation")
	}
}
