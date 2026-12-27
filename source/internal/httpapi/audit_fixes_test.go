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
)

func TestAuditFix_PurchaseZeroPointItemWithoutSignAccount(t *testing.T) {
	server, db := testServer(t)
	hash, err := bcryptHash("player-pass-123")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	if _, err := db.Exec(`INSERT INTO users(name,name_key,uuid,password_hash,email,email_key,status,join_date,created_at,updated_at)
		VALUES('FreshPlayer','freshplayer','00000000-0000-0000-0000-000000000001',?,'fresh@example.com','fresh@example.com','active','2026-01-01',?,?)`, hash, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO shop_items(id,name,item_id,amount,points,stock,image,description,created_at)
		VALUES('free-1','免费礼包','minecraft:apple',1,0,5,'','免费物品','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	server.sessions.Put("sess-free", "FreshPlayer", time.Now().Add(time.Hour))

	req := httptest.NewRequest(http.MethodPost, "/api", strings.NewReader(`{"method":"purchaseItem","username":"FreshPlayer","itemId":"free-1"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Web-Session", "sess-free")
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解析响应失败: %v (%s)", err, rec.Body.String())
	}
	if resp["success"] != true {
		t.Fatalf("0 积分商品应允许未签到新玩家兑换，实际返回: %#v", resp)
	}
	if strings.TrimSpace(paramString(resp["coupon"])) == "" {
		t.Fatalf("应返回生成的兑换码: %#v", resp)
	}
}

func TestAuditFix_ProbeStatusFallbackReturnsImmediatelyWhenAllFail(t *testing.T) {
	failingAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "upstream down", http.StatusBadGateway)
	}))
	defer failingAPI.Close()

	server, _ := testServer(t)
	server.Config.StatusTimeout = 4 * time.Second
	server.Config.StatusAPIs = []StatusAPIConfig{
		{Name: "bad-1", URLTemplate: failingAPI.URL + "/1/{host}/{port}"},
		{Name: "bad-2", URLTemplate: failingAPI.URL + "/2/{host}/{port}"},
	}

	started := time.Now()
	result := server.probeStatusFallback(context.Background(), "example.invalid", 25565, false)
	elapsed := time.Since(started)
	if result != nil {
		t.Fatalf("全部备用 API 失败时应返回 nil，实际: %#v", result)
	}
	if elapsed > time.Second {
		t.Fatalf("全部备用 API 立即失败时不应阻塞至超时，实际耗时: %v", elapsed)
	}
}

func TestAuditFix_WebLoginDoesNotEnumerateBannedAccountOnWrongPassword(t *testing.T) {
	server, db := testServer(t)
	server.Config.HideLoginUserEnumeration = true
	server.Config.HideLoginUserEnumerationExplicit = true

	hash, err := bcryptHash("correct-pass-123")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	if _, err := db.Exec(`INSERT INTO users(name,name_key,uuid,password_hash,email,email_key,status,join_date,created_at,updated_at)
		VALUES('BannedUser','banneduser','00000000-0000-0000-0000-000000000002',?,'banned@example.com','banned@example.com','banned','2026-01-01',?,?)`, hash, now, now); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/webLogin", strings.NewReader(`{"username":"BannedUser","password":"wrong-password"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)

	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["message"] != "用户名或密码错误" {
		t.Fatalf("错误密码不应泄露封禁状态，实际返回: %#v", resp)
	}

	reqOK := httptest.NewRequest(http.MethodPost, "/api/webLogin", strings.NewReader(`{"username":"BannedUser","password":"correct-pass-123"}`))
	reqOK.Header.Set("Content-Type", "application/json")
	recOK := httptest.NewRecorder()
	server.ServeHTTP(recOK, reqOK)

	var respOK map[string]any
	if err := json.Unmarshal(recOK.Body.Bytes(), &respOK); err != nil {
		t.Fatal(err)
	}
	if respOK["message"] != "账号已被封禁" {
		t.Fatalf("密码正确时应提示账号已被封禁，实际返回: %#v", respOK)
	}
}

func TestAuditFix_ClientIPParsesBracketedIPv6WithPort(t *testing.T) {
	server, _ := testServer(t)
	server.Config.TrustedProxies = "127.0.0.1/32"

	req := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	req.RemoteAddr = "127.0.0.1:45678"
	req.Header.Set("X-Forwarded-For", "[2001:db8::42]:54321")

	if got := server.clientIP(req); got != "2001:db8::42" {
		t.Fatalf("期望解析出 2001:db8::42，实际得到 %q", got)
	}
}

func TestAuditFix_AdminUpdateEmailValidationAndChangePasswordLength(t *testing.T) {
	server, db := testServer(t)
	hash, err := bcryptHash("old-pass-123")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	if _, err := db.Exec(`INSERT INTO users(name,name_key,uuid,password_hash,email,email_key,status,join_date,created_at,updated_at)
		VALUES('Alice','alice','00000000-0000-0000-0000-000000000003',?,'alice@example.com','alice@example.com','active','2026-01-01',?,?)`, hash, now, now); err != nil {
		t.Fatal(err)
	}

	// 非法邮箱应被拒绝
	recInvalid := httptest.NewRecorder()
	server.adminUpdateEmail(recInvalid, context.Background(), "Alice", "not-an-email")
	if !strings.Contains(recInvalid.Body.String(), "邮箱格式不正确") {
		t.Fatalf("非法邮箱应被拒绝，实际: %s", recInvalid.Body.String())
	}

	// 带空白的合法邮箱应裁剪后入库
	recValid := httptest.NewRecorder()
	server.adminUpdateEmail(recValid, context.Background(), "Alice", "  new@example.com  ")
	if !strings.Contains(recValid.Body.String(), `"success":true`) {
		t.Fatalf("合法邮箱更新失败: %s", recValid.Body.String())
	}
	var storedEmail string
	if err := db.QueryRow("SELECT email FROM users WHERE name_key='alice'").Scan(&storedEmail); err != nil {
		t.Fatal(err)
	}
	if storedEmail != "new@example.com" {
		t.Fatalf("邮箱入库前未裁剪空白: %q", storedEmail)
	}

	// 超过 72 字节的新密码应返回明确校验提示而非 500/服务器内部错误
	recLong := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api", nil)
	server.changePassword(recLong, req, "Alice", "Alice", "old-pass-123", strings.Repeat("a", 80))
	if !strings.Contains(recLong.Body.String(), "6-72") {
		t.Fatalf("超长密码应返回明确长度错误，实际: %s", recLong.Body.String())
	}
}

func TestAuditFix_AdminGenerateCouponTrimsFieldsAndNextShopItemIDIsMonotonic(t *testing.T) {
	server, db := testServer(t)

	id1 := server.shop.NextItemID()
	id2 := server.shop.NextItemID()
	if id1 == id2 {
		t.Fatalf("连续生成的商品 ID 不应碰撞: %q == %q", id1, id2)
	}

	body := `{"type":"item","items":[{"itemId":"  minecraft:diamond  ","amount":2}],"expiresAt":"2030-01-01","designatedPlayer":"  Steve  ","oneTimeUse":true}`
	req := httptest.NewRequest(http.MethodPost, "/api/admin/coupons/generate", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	server.adminGenerateCoupon(rec, req)

	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["success"] != true {
		t.Fatalf("生成兑换码失败: %#v", resp)
	}
	code := paramString(resp["couponCode"])
	var designated, itemID string
	if err := db.QueryRow("SELECT designated_player FROM coupons WHERE code=?", code).Scan(&designated); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT item_id FROM coupon_items WHERE coupon_code=?", code).Scan(&itemID); err != nil {
		t.Fatal(err)
	}
	if designated != "Steve" || itemID != "minecraft:diamond" {
		t.Fatalf("字段未裁剪空白: designated=%q itemID=%q", designated, itemID)
	}
}

func TestAuditFix_GzipSkipsPartialContent(t *testing.T) {
	handler := (&Server{}).gzipMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Content-Range", "bytes 0-3/10")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write([]byte("abcd"))
	}))

	req := httptest.NewRequest(http.MethodGet, "/test.txt", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusPartialContent {
		t.Fatalf("期望状态码 206，实际 %d", rec.Code)
	}
	if enc := rec.Header().Get("Content-Encoding"); enc != "" {
		t.Fatalf("206 Partial Content 不应启用 gzip 压缩，实际 Content-Encoding=%q", enc)
	}
	if rec.Body.String() != "abcd" {
		t.Fatalf("206 响应体被意外修改: %q", rec.Body.String())
	}
}
