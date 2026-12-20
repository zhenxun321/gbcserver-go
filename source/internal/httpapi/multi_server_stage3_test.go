package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gbcserver/source/internal/store"
	"golang.org/x/crypto/bcrypt"
)

func setupStage3TestServer(t *testing.T) (*Server, string, string) {
	t.Helper()
	ctx := context.Background()
	db, err := store.OpenSQLite(":memory:", store.OpenOptions{})
	if err != nil {
		t.Fatalf("OpenSQLite failed: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := store.Migrate(ctx, db); err != nil {
		t.Fatalf("Migrate failed: %v", err)
	}

	adminHash, err := bcrypt.GenerateFromPassword([]byte("AdminPass123!"), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("bcrypt admin failed: %v", err)
	}
	userHash, err := bcrypt.GenerateFromPassword([]byte("PlayerPass123!"), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("bcrypt user failed: %v", err)
	}
	now := time.Now().UnixMilli()
	res, err := db.ExecContext(ctx, `INSERT INTO users(name,name_key,uuid,password_hash,email,email_key,status,join_date,online_time_ms,created_at,updated_at)
		VALUES('Steve','steve','00000000-0000-0000-0000-000000000001',?,'steve@example.com','steve@example.com','active','2026-12-20',0,?,?)`,
		string(userHash), now, now)
	if err != nil {
		t.Fatalf("insert test user failed: %v", err)
	}
	uid, _ := res.LastInsertId()
	if _, err := db.ExecContext(ctx, `INSERT INTO sign_accounts(user_id,total_days,consecutive_days,last_sign,points,updated_at) VALUES(?,1,1,'2026-12-20',500,?)`, uid, now); err != nil {
		t.Fatalf("insert sign_accounts failed: %v", err)
	}

	srv, err := New(db, "", "", Config{
		RateLimitDisabled: true,
		AdminUsername:     "admin",
		AdminPasswordHash: string(adminHash),
	})
	if err != nil {
		t.Fatalf("httpapi.New failed: %v", err)
	}

	adminSession := "stage3-admin-session"
	webSession := "stage3-web-session"
	srv.adminSessions.Put(adminSession, "admin", time.Now().Add(time.Hour))
	srv.sessions.Put(webSession, "Steve", time.Now().Add(time.Hour))
	return srv, adminSession, webSession
}

func TestAdminServersCRUDAndConfigSnippet(t *testing.T) {
	srv, adminSession, _ := setupStage3TestServer(t)

	doAdmin := func(method, target, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		req.Host = "console.example.com"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Admin-Session", adminSession)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}

	// 1. 创建生存服节点（附带 CIDR 白名单）。
	rec := doAdmin(http.MethodPost, "/api/admin/servers", `{"action":"create","serverId":"survival","name":"生存服","description":"1.21 生存","allowedCidrs":"203.0.113.0/24"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 creating survival server, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 2. 列表应返回 default 与 survival 两个节点。
	rec = doAdmin(http.MethodPost, "/api/admin/servers", `{"action":"list"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 listing servers, got %d body=%s", rec.Code, rec.Body.String())
	}
	var listResp struct {
		Success         bool              `json:"success"`
		DefaultServerID string            `json:"defaultServerId"`
		Servers         []adminServerView `json:"servers"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil || !listResp.Success || len(listResp.Servers) != 2 {
		t.Fatalf("unexpected list response: err=%v body=%s", err, rec.Body.String())
	}

	// 3. 生成公网配置片段应包含 https://console.example.com/plugin-api。
	rec = doAdmin(http.MethodPost, "/api/admin/servers", `{"action":"configSnippet","serverId":"survival","transport":"public"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "https://console.example.com/plugin-api") {
		t.Fatalf("expected public snippet with /plugin-api, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 4. 更新节点名称并设为默认节点。
	rec = doAdmin(http.MethodPost, "/api/admin/servers/survival", `{"name":"主生存服","isDefault":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 updating survival, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 5. 删除 default 成功，再删除最后一个 survival 必须被拒绝。
	rec = doAdmin(http.MethodPost, "/api/admin/servers", `{"action":"delete","serverId":"default"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 deleting default server, got %d body=%s", rec.Code, rec.Body.String())
	}
	rec = doAdmin(http.MethodPost, "/api/admin/servers", `{"action":"delete","serverId":"survival"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 protecting last server, got %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestPerServerPluginTokenAndItemCatalog(t *testing.T) {
	srv, adminSession, _ := setupStage3TestServer(t)
	ctx := context.Background()
	if _, err := srv.serverStore().Create(ctx, store.ServerRecord{
		ServerID: "survival",
		Name:     "生存服",
		Enabled:  true,
	}); err != nil {
		t.Fatalf("create survival failed: %v", err)
	}

	// 1. 签发绑定 survival + public transport 的令牌。
	tokenReq := httptest.NewRequest(http.MethodPost, "/api/admin/plugin-tokens", strings.NewReader(`{"scope":"all","serverId":"survival","transport":"public"}`))
	tokenReq.Host = "console.example.com"
	tokenReq.Header.Set("Content-Type", "application/json")
	tokenReq.Header.Set("X-Admin-Session", adminSession)
	tokenRec := httptest.NewRecorder()
	srv.ServeHTTP(tokenRec, tokenReq)
	if tokenRec.Code != http.StatusCreated {
		t.Fatalf("expected 201 issuing survival token, got %d body=%s", tokenRec.Code, tokenRec.Body.String())
	}
	var tokenResp struct {
		Success  bool   `json:"success"`
		APIURL   string `json:"apiURL"`
		ServerID string `json:"serverId"`
		Token    struct {
			ServerID string `json:"server_id"`
			Secret   string `json:"secret"`
		} `json:"token"`
	}
	if err := json.Unmarshal(tokenRec.Body.Bytes(), &tokenResp); err != nil || !tokenResp.Success || tokenResp.Token.ServerID != "survival" || !strings.HasPrefix(tokenResp.APIURL, "https://") {
		t.Fatalf("unexpected token response: %+v raw=%s", tokenResp, tokenRec.Body.String())
	}

	// 2. 为 survival 同步专属物品目录。
	syncReq := httptest.NewRequest(http.MethodPost, "/api/admin/minecraft-items/sync", strings.NewReader(`{"serverId":"survival","items":["mod:magic_wand","minecraft:diamond"],"sourceDetail":"Purpur 1.21"}`))
	syncReq.Header.Set("Content-Type", "application/json")
	syncReq.Header.Set("X-Admin-Session", adminSession)
	syncRec := httptest.NewRecorder()
	srv.ServeHTTP(syncRec, syncReq)
	if syncRec.Code != http.StatusOK {
		t.Fatalf("expected 200 syncing survival catalog, got %d body=%s", syncRec.Code, syncRec.Body.String())
	}

	// 3. 查询 survival 目录应命中专属目录，查询 default 目录应回退默认且不含 mod:magic_wand。
	getSurvival := httptest.NewRequest(http.MethodGet, "/api/admin/minecraft-items?serverId=survival", nil)
	getSurvival.Header.Set("X-Admin-Session", adminSession)
	getSurvivalRec := httptest.NewRecorder()
	srv.ServeHTTP(getSurvivalRec, getSurvival)
	if getSurvivalRec.Code != http.StatusOK || !strings.Contains(getSurvivalRec.Body.String(), "mod:magic_wand") {
		t.Fatalf("expected survival catalog to include mod:magic_wand, got %d body=%s", getSurvivalRec.Code, getSurvivalRec.Body.String())
	}

	getDefault := httptest.NewRequest(http.MethodGet, "/api/admin/minecraft-items?serverId=default", nil)
	getDefault.Header.Set("X-Admin-Session", adminSession)
	getDefaultRec := httptest.NewRecorder()
	srv.ServeHTTP(getDefaultRec, getDefault)
	if getDefaultRec.Code != http.StatusOK || strings.Contains(getDefaultRec.Body.String(), "mod:magic_wand") {
		t.Fatalf("expected default catalog not to contain survival-only item, got %d body=%s", getDefaultRec.Code, getDefaultRec.Body.String())
	}
}

func TestShopAndCouponServerIsolation(t *testing.T) {
	srv, adminSession, webSession := setupStage3TestServer(t)
	ctx := context.Background()
	if _, err := srv.serverStore().Create(ctx, store.ServerRecord{
		ServerID: "survival",
		Name:     "生存服",
		Enabled:  true,
	}); err != nil {
		t.Fatalf("create survival failed: %v", err)
	}

	// 1. 管理员添加仅限 survival 服的商城商品。
	addBody := `{"name":"生存钻石","itemId":"minecraft:diamond","amount":4,"points":10,"serverId":"survival"}`
	addReq := httptest.NewRequest(http.MethodPost, "/api?method=addShopItem", strings.NewReader(addBody))
	addReq.Header.Set("Content-Type", "application/json")
	addReq.Header.Set("X-Admin-Session", adminSession)
	addRec := httptest.NewRecorder()
	srv.ServeHTTP(addRec, addReq)
	var addResp struct {
		Success bool `json:"success"`
		Item    struct {
			ID       string `json:"id"`
			ServerID string `json:"serverId"`
		} `json:"item"`
	}
	if err := json.Unmarshal(addRec.Body.Bytes(), &addResp); err != nil || !addResp.Success || addResp.Item.ServerID != "survival" {
		t.Fatalf("unexpected addShopItem response: %s", addRec.Body.String())
	}

	// 2. 玩家兑换商品，生成绑定 survival 的兑换码。
	buyPayload, _ := json.Marshal(map[string]any{
		"method":   "purchaseItem",
		"username": "Steve",
		"itemId":   addResp.Item.ID,
		"session":  webSession,
	})
	buyReq := httptest.NewRequest(http.MethodPost, "/api", bytes.NewReader(buyPayload))
	buyReq.Header.Set("Content-Type", "application/json")
	buyReq.Header.Set("X-Web-Session", webSession)
	buyRec := httptest.NewRecorder()
	srv.ServeHTTP(buyRec, buyReq)
	var buyResp struct {
		Success bool   `json:"success"`
		Coupon  string `json:"coupon"`
	}
	if err := json.Unmarshal(buyRec.Body.Bytes(), &buyResp); err != nil || !buyResp.Success || buyResp.Coupon == "" {
		t.Fatalf("unexpected purchaseItem response: %s", buyRec.Body.String())
	}

	// 3. 在 default 服尝试核销 survival 专属兑换码 -> 必须拒绝。
	denied, err := srv.plugins.UseCoupon(ctx, "default", "Steve", buyResp.Coupon, "req-default-1")
	if err != nil || denied.Accepted || !strings.Contains(denied.Message, "survival") {
		t.Fatalf("expected coupon denied on default server, got err=%v result=%+v", err, denied)
	}

	// 4. 在 survival 服核销同一兑换码 -> 成功。
	accepted, err := srv.plugins.UseCoupon(ctx, "survival", "Steve", buyResp.Coupon, "req-survival-1")
	if err != nil || !accepted.Accepted || len(accepted.Items) != 1 || accepted.Items[0].ItemID != "minecraft:diamond" {
		t.Fatalf("expected coupon accepted on survival server, got err=%v result=%+v", err, accepted)
	}
}

func TestPlayerMultiServerLoginLogoutAndUserInfo(t *testing.T) {
	srv, _, webSession := setupStage3TestServer(t)
	ctx := context.Background()
	if _, err := srv.serverStore().Create(ctx, store.ServerRecord{
		ServerID: "survival",
		Name:     "生存服",
		Enabled:  true,
	}); err != nil {
		t.Fatalf("create survival failed: %v", err)
	}
	if _, err := srv.serverStore().Create(ctx, store.ServerRecord{
		ServerID: "offline-srv",
		Name:     "维护服",
		Enabled:  false,
	}); err != nil {
		t.Fatalf("create offline-srv failed: %v", err)
	}

	// 1. 授权停用服应失败。
	badLoginPayload, _ := json.Marshal(map[string]any{
		"method":   "login",
		"name":     "Steve",
		"session":  webSession,
		"serverId": "offline-srv",
	})
	badReq := httptest.NewRequest(http.MethodPost, "/api", bytes.NewReader(badLoginPayload))
	badReq.Header.Set("Content-Type", "application/json")
	badRec := httptest.NewRecorder()
	srv.ServeHTTP(badRec, badReq)
	if !strings.Contains(badRec.Body.String(), "未启用") {
		t.Fatalf("expected disabled server login rejection, got %q", badRec.Body.String())
	}

	// 2. 一键全服授权（serverId=all）。
	allLoginPayload, _ := json.Marshal(map[string]any{
		"method":   "login",
		"name":     "Steve",
		"session":  webSession,
		"serverId": "all",
	})
	allReq := httptest.NewRequest(http.MethodPost, "/api", bytes.NewReader(allLoginPayload))
	allReq.Header.Set("Content-Type", "application/json")
	allRec := httptest.NewRecorder()
	srv.ServeHTTP(allRec, allReq)
	if !strings.Contains(allRec.Body.String(), "已授权 2 个服务器") {
		t.Fatalf("expected all-server authorization message, got %q", allRec.Body.String())
	}

	// 3. /api/userInfo 应返回 serverStatus=authorized 及分服状态映射。
	infoReq := httptest.NewRequest(http.MethodPost, "/api/userInfo", strings.NewReader(`{"username":"Steve"}`))
	infoReq.Header.Set("Content-Type", "application/json")
	infoReq.Header.Set("X-Web-Session", webSession)
	infoRec := httptest.NewRecorder()
	srv.ServeHTTP(infoRec, infoReq)
	var infoResp struct {
		Success        bool              `json:"success"`
		ServerStatus   string            `json:"serverStatus"`
		ServerStatuses map[string]string `json:"serverStatuses"`
	}
	if err := json.Unmarshal(infoRec.Body.Bytes(), &infoResp); err != nil || !infoResp.Success ||
		infoResp.ServerStatus != "authorized" ||
		infoResp.ServerStatuses["default"] != "authorized" ||
		infoResp.ServerStatuses["survival"] != "authorized" {
		t.Fatalf("unexpected userInfo response: %+v raw=%s", infoResp, infoRec.Body.String())
	}

	// 4. 仅登出 survival，default 保持 authorized。
	logoutOnePayload, _ := json.Marshal(map[string]any{
		"method":   "logout",
		"name":     "Steve",
		"session":  webSession,
		"serverId": "survival",
	})
	logoutOneReq := httptest.NewRequest(http.MethodPost, "/api", bytes.NewReader(logoutOnePayload))
	logoutOneReq.Header.Set("Content-Type", "application/json")
	logoutOneRec := httptest.NewRecorder()
	srv.ServeHTTP(logoutOneRec, logoutOneReq)
	if !strings.Contains(logoutOneRec.Body.String(), "已退出登录") {
		t.Fatalf("expected survival logout success, got %q", logoutOneRec.Body.String())
	}

	infoRec2 := httptest.NewRecorder()
	srv.ServeHTTP(infoRec2, httptest.NewRequest(http.MethodPost, "/api/userInfo", strings.NewReader(`{"username":"Steve"}`)))
	// 带 X-Web-Session 重新查一次
	infoReq2 := httptest.NewRequest(http.MethodPost, "/api/userInfo", strings.NewReader(`{"username":"Steve"}`))
	infoReq2.Header.Set("Content-Type", "application/json")
	infoReq2.Header.Set("X-Web-Session", webSession)
	infoRec2 = httptest.NewRecorder()
	srv.ServeHTTP(infoRec2, infoReq2)
	var infoResp2 struct {
		ServerStatuses map[string]string `json:"serverStatuses"`
	}
	if err := json.Unmarshal(infoRec2.Body.Bytes(), &infoResp2); err != nil ||
		infoResp2.ServerStatuses["default"] != "authorized" ||
		infoResp2.ServerStatuses["survival"] != "offline" {
		t.Fatalf("expected survival offline and default authorized, got %+v", infoResp2)
	}
}
