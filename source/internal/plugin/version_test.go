package plugin

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestScopeAllAndSinglePortRouting(t *testing.T) {
	db := newTestDatabase(t)
	tokens := NewTokenStore(db)
	ctx := context.Background()

	allToken, err := tokens.Issue(ctx, "main", ScopeAll, nil)
	if err != nil {
		t.Fatalf("签发 all scope 令牌失败: %v", err)
	}
	wlOnlyToken, err := tokens.Issue(ctx, "main", ScopeWhitelist, nil)
	if err != nil {
		t.Fatalf("签发 whitelist scope 令牌失败: %v", err)
	}

	stubWL := &stubWhitelistService{
		check: CheckResult{Allowed: true, Reason: "authorized", LoginAttemptID: "att_1", ExpiresAt: 9999999999999},
	}
	stubCP := &stubCouponService{
		result: CouponResult{Accepted: true, Message: "ok", Items: []CouponReward{{ItemID: "minecraft:diamond", Amount: 1}}},
	}
	h := &Handler{
		Tokens:           tokens,
		Whitelist:        stubWL,
		Coupons:          stubCP,
		ExpectedServerID: "main",
	}
	mux := NewWhitelistHTTPHandler(h)

	// 1. 统一令牌访问白名单 /check/{user}（携带匹配协议头）
	req := httptest.NewRequest(http.MethodPost, "/check/Alice", nil)
	req.RemoteAddr = "127.0.0.1:45678"
	req.Header.Set("Authorization", "Bearer "+allToken.Secret)
	req.Header.Set(HeaderPluginName, "GBCPlugin")
	req.Header.Set(HeaderPluginVersion, "1.0.0")
	req.Header.Set(HeaderPluginProtocol, "2")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("all token /check 期望 200，实际 %d: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get(HeaderPluginUpgradeRequired); got != "" {
		t.Fatalf("匹配协议版本不应返回升级提示头，实际 %q", got)
	}
	if got := rec.Header().Get(HeaderServerPluginProtocol); got != "2" {
		t.Fatalf("服务端协议头期望 2，实际 %q", got)
	}

	// 2. 同一令牌在主端口访问 /api 兑换接口
	body := bytes.NewBufferString(`{"method":"useCoupon","username":"Alice","code":"TEST","requestId":"req-1"}`)
	req2 := httptest.NewRequest(http.MethodPost, "/api", body)
	req2.RemoteAddr = "127.0.0.1:45678"
	req2.Header.Set("Authorization", "Bearer "+allToken.Secret)
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set(HeaderPluginName, "GBCPlugin")
	req2.Header.Set(HeaderPluginVersion, "1.0.0")
	req2.Header.Set(HeaderPluginProtocol, "2")
	rec2 := httptest.NewRecorder()
	mux.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("all token /api 期望 200，实际 %d: %s", rec2.Code, rec2.Body.String())
	}

	// 3. 旧白名单单权限令牌不能越权调用 /api
	body3 := bytes.NewBufferString(`{"method":"useCoupon","username":"Alice","code":"TEST","requestId":"req-2"}`)
	req3 := httptest.NewRequest(http.MethodPost, "/api", body3)
	req3.RemoteAddr = "127.0.0.1:45678"
	req3.Header.Set("Authorization", "Bearer "+wlOnlyToken.Secret)
	req3.Header.Set("Content-Type", "application/json")
	rec3 := httptest.NewRecorder()
	mux.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusUnauthorized && rec3.Code != http.StatusForbidden {
		t.Fatalf("whitelist 单权限令牌调用 /api 应被拒绝，实际 %d", rec3.Code)
	}
}

func TestPluginVersionHeadersNonBlocking(t *testing.T) {
	db := newTestDatabase(t)
	tokens := NewTokenStore(db)
	allToken, err := tokens.Issue(context.Background(), "main", ScopeAll, nil)
	if err != nil {
		t.Fatalf("签发令牌失败: %v", err)
	}

	h := &Handler{
		Tokens:                tokens,
		Whitelist:             &stubWhitelistService{check: CheckResult{Allowed: true, Reason: "authorized", LoginAttemptID: "att_2", ExpiresAt: 9999999999999}},
		ExpectedServerID:      "main",
		CurrentProtocol:       2,
		MinCompatibleProtocol: 2,
	}
	mux := NewWhitelistHTTPHandler(h)

	// Case A: 旧双插件（无版本头） -> 兼容放行 + recommended
	reqLegacy := httptest.NewRequest(http.MethodPost, "/check/Bob", nil)
	reqLegacy.RemoteAddr = "127.0.0.1:45678"
	reqLegacy.Header.Set("Authorization", "Bearer "+allToken.Secret)
	recLegacy := httptest.NewRecorder()
	mux.ServeHTTP(recLegacy, reqLegacy)
	if recLegacy.Code != http.StatusOK {
		t.Fatalf("旧双插件请求应放行，实际 %d", recLegacy.Code)
	}
	if got := recLegacy.Header().Get(HeaderPluginUpgradeRequired); got != "recommended" {
		t.Fatalf("旧双插件应返回 recommended，实际 %q", got)
	}

	// Case B: 低协议版本（protocol=1 < min=2） -> 仅告警不阻断 + true
	reqLow := httptest.NewRequest(http.MethodPost, "/check/Bob", nil)
	reqLow.RemoteAddr = "127.0.0.1:45678"
	reqLow.Header.Set("Authorization", "Bearer "+allToken.Secret)
	reqLow.Header.Set(HeaderPluginName, "GBCPlugin")
	reqLow.Header.Set(HeaderPluginVersion, "0.9.0")
	reqLow.Header.Set(HeaderPluginProtocol, "1")
	recLow := httptest.NewRecorder()
	mux.ServeHTTP(recLow, reqLow)
	if recLow.Code != http.StatusOK {
		t.Fatalf("低版本协议应仅告警不阻断，实际 %d", recLow.Code)
	}
	if got := recLow.Header().Get(HeaderPluginUpgradeRequired); got != "true" {
		t.Fatalf("低版本协议应返回 true，实际 %q", got)
	}
	if recLow.Header().Get(HeaderPluginUpgradeMessage) == "" {
		t.Fatalf("低版本协议应返回升级提示消息")
	}

	// Case C: 高协议版本（protocol=99 > current=2） -> 仅告警不阻断 + true
	reqHigh := httptest.NewRequest(http.MethodPost, "/check/Bob", nil)
	reqHigh.RemoteAddr = "127.0.0.1:45678"
	reqHigh.Header.Set("Authorization", "Bearer "+allToken.Secret)
	reqHigh.Header.Set(HeaderPluginName, "GBCPlugin")
	reqHigh.Header.Set(HeaderPluginVersion, "9.0.0")
	reqHigh.Header.Set(HeaderPluginProtocol, "99")
	recHigh := httptest.NewRecorder()
	mux.ServeHTTP(recHigh, reqHigh)
	if recHigh.Code != http.StatusOK {
		t.Fatalf("高版本协议应仅告警不阻断，实际 %d", recHigh.Code)
	}
	if got := recHigh.Header().Get(HeaderPluginUpgradeRequired); got != "true" {
		t.Fatalf("高版本协议应返回 true，实际 %q", got)
	}
}

