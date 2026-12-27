package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestInvariant_CheckinPointsAndLeaderboardConsistency 验证：
// 1. 同一玩家同一业务日期重复签到不得重复获得积分；
// 2. 签到积分与排行榜积分一致；
// 3. 商城购买扣减积分后，排行榜与积分余额保持同步一致。
func TestInvariant_CheckinPointsAndLeaderboardConsistency(t *testing.T) {
	server, db := testServer(t)
	hash, err := bcryptHash("pass-123456")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	if _, err := db.Exec(`INSERT INTO users(name,name_key,uuid,password_hash,email,email_key,status,join_date,created_at,updated_at)
		VALUES('SignHero','signhero','00000000-0000-0000-0000-000000000010',?,'hero@example.com','hero@example.com','active','2026-01-01',?,?)`,
		hash, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO shop_items(id,name,item_id,amount,points,stock,image,description,server_id,created_at)
		VALUES('item-5','钻石','minecraft:diamond',1,5,2,'','测试商品','srv-main','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	server.sessions.Put("sess-hero", "SignHero", time.Now().Add(time.Hour))

	// 1. 首次签到
	sign1 := httptest.NewRecorder()
	req1 := httptest.NewRequest(http.MethodPost, "/api/sign", strings.NewReader(`{"username":"SignHero"}`))
	req1.Header.Set("Content-Type", "application/json")
	req1.Header.Set("X-Web-Session", "sess-hero")
	server.ServeHTTP(sign1, req1)
	var signResp1 map[string]any
	if err := json.Unmarshal(sign1.Body.Bytes(), &signResp1); err != nil || signResp1["success"] != true {
		t.Fatalf("首次签到失败: code=%d body=%s", sign1.Code, sign1.Body.String())
	}
	initialPoints, ok := signResp1["points"].(float64)
	if !ok || initialPoints <= 0 {
		t.Fatalf("首次签到应获得正积分，实际=%#v", signResp1)
	}

	// 2. 同日重复签到必须被拒绝，积分不得增加
	sign2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodPost, "/api/sign", strings.NewReader(`{"username":"SignHero"}`))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("X-Web-Session", "sess-hero")
	server.ServeHTTP(sign2, req2)
	var signResp2 map[string]any
	if err := json.Unmarshal(sign2.Body.Bytes(), &signResp2); err != nil || signResp2["success"] == true {
		t.Fatalf("同日重复签到不应成功: code=%d body=%s", sign2.Code, sign2.Body.String())
	}

	// 3. 查询排行榜确认积分一致
	lb1 := httptest.NewRecorder()
	lbReq1 := httptest.NewRequest(http.MethodPost, "/api/leaderboard", strings.NewReader(`{"type":"points"}`))
	lbReq1.Header.Set("Content-Type", "application/json")
	lbReq1.Header.Set("X-Web-Session", "sess-hero")
	server.ServeHTTP(lb1, lbReq1)
	var lbResp1 struct {
		Success bool `json:"success"`
		Players []struct {
			Name   string `json:"name"`
			Points int64  `json:"points"`
		} `json:"players"`
	}
	if err := json.Unmarshal(lb1.Body.Bytes(), &lbResp1); err != nil || !lbResp1.Success || len(lbResp1.Players) != 1 {
		t.Fatalf("排行榜读取异常: %s", lb1.Body.String())
	}
	if lbResp1.Players[0].Name != "SignHero" || lbResp1.Players[0].Points != int64(initialPoints) {
		t.Fatalf("签到后排行榜积分不一致: got=%+v want=%d", lbResp1.Players[0], int64(initialPoints))
	}

	// 4. 商城购买消耗 5 积分（确保积分充足）
	if _, err := db.Exec(`UPDATE sign_accounts SET points = 50 WHERE user_id = (SELECT id FROM users WHERE name_key='signhero')`); err != nil {
		t.Fatal(err)
	}
	server.invalidateLeaderboardCache()

	buy := httptest.NewRecorder()
	buyReq := httptest.NewRequest(http.MethodPost, "/api", strings.NewReader(`{"method":"purchaseItem","username":"SignHero","itemId":"item-5"}`))
	buyReq.Header.Set("Content-Type", "application/json")
	buyReq.Header.Set("X-Web-Session", "sess-hero")
	server.ServeHTTP(buy, buyReq)
	var buyResp map[string]any
	if err := json.Unmarshal(buy.Body.Bytes(), &buyResp); err != nil || buyResp["success"] != true {
		t.Fatalf("商城购买失败: %s", buy.Body.String())
	}

	// 5. 购买后排行榜缓存应失效并反映 45 积分
	lb2 := httptest.NewRecorder()
	lbReq2 := httptest.NewRequest(http.MethodPost, "/api/leaderboard", strings.NewReader(`{"type":"points"}`))
	lbReq2.Header.Set("Content-Type", "application/json")
	lbReq2.Header.Set("X-Web-Session", "sess-hero")
	server.ServeHTTP(lb2, lbReq2)
	var lbResp2 struct {
		Success bool `json:"success"`
		Players []struct {
			Name   string `json:"name"`
			Points int64  `json:"points"`
		} `json:"players"`
	}
	if err := json.Unmarshal(lb2.Body.Bytes(), &lbResp2); err != nil || !lbResp2.Success || len(lbResp2.Players) != 1 {
		t.Fatalf("购买后排行榜读取异常: %s", lb2.Body.String())
	}
	if lbResp2.Players[0].Points != 45 {
		t.Fatalf("购买扣减后排行榜应实时反映 45 积分，实际=%d", lbResp2.Players[0].Points)
	}
}

// TestInvariant_AdminAndPlayerSessionIsolationAndCrossServerCoupon 验证：
// 1. 管理员 Session 与玩家 Session 严格隔离；
// 2. 商城购买生成的兑换码绑定商品 serverId，在插件核销入口遵守跨服隔离与 requestId 幂等。
func TestInvariant_AdminAndPlayerSessionIsolationAndCrossServerCoupon(t *testing.T) {
	server, db := testServer(t)
	hash, err := bcryptHash("pass-123456")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	if _, err := db.Exec(`INSERT INTO users(name,name_key,uuid,password_hash,email,email_key,status,join_date,created_at,updated_at)
		VALUES('IsoPlayer','isoplayer','00000000-0000-0000-0000-000000000011',?,'iso@example.com','iso@example.com','active','2026-01-01',?,?)`,
		hash, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO shop_items(id,name,item_id,amount,points,stock,image,description,server_id,created_at)
		VALUES('srv-only','专服礼包','minecraft:gold_ingot',2,0,3,'','仅限 srv-1','srv-1','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}

	server.sessions.Put("player-only-sess", "IsoPlayer", time.Now().Add(time.Hour))
	server.adminSessions.Put("admin-only-sess", "admin", time.Now().Add(time.Hour))

	// 玩家 Session 不能访问管理接口
	adminRec := httptest.NewRecorder()
	adminReq := httptest.NewRequest(http.MethodPost, "/api/admin/config", strings.NewReader(`{"action":"get"}`))
	adminReq.Header.Set("Content-Type", "application/json")
	adminReq.Header.Set("X-Admin-Session", "player-only-sess")
	server.ServeHTTP(adminRec, adminReq)
	if adminRec.Code != http.StatusUnauthorized {
		t.Fatalf("玩家 Session 访问管理接口应返回 401，实际=%d %s", adminRec.Code, adminRec.Body.String())
	}

	// 管理员 Session 不能充当玩家 Session 购买商品
	playerRec := httptest.NewRecorder()
	playerReq := httptest.NewRequest(http.MethodPost, "/api", strings.NewReader(`{"method":"purchaseItem","username":"IsoPlayer","itemId":"srv-only"}`))
	playerReq.Header.Set("Content-Type", "application/json")
	playerReq.Header.Set("X-Web-Session", "admin-only-sess")
	server.ServeHTTP(playerRec, playerReq)
	var playerResp map[string]any
	if err := json.Unmarshal(playerRec.Body.Bytes(), &playerResp); err != nil || playerResp["success"] == true {
		t.Fatalf("管理员 Session 不应通过玩家会话校验: code=%d body=%s", playerRec.Code, playerRec.Body.String())
	}

	// 合法玩家购买绑定 srv-1 的商品
	buyRec := httptest.NewRecorder()
	buyReq := httptest.NewRequest(http.MethodPost, "/api", strings.NewReader(`{"method":"purchaseItem","username":"IsoPlayer","itemId":"srv-only"}`))
	buyReq.Header.Set("Content-Type", "application/json")
	buyReq.Header.Set("X-Web-Session", "player-only-sess")
	server.ServeHTTP(buyRec, buyReq)
	var buyResp map[string]any
	if err := json.Unmarshal(buyRec.Body.Bytes(), &buyResp); err != nil || buyResp["success"] != true {
		t.Fatalf("合法购买失败: %s", buyRec.Body.String())
	}
	code := paramString(buyResp["coupon"])
	if code == "" {
		t.Fatalf("购买应返回兑换码: %#v", buyResp)
	}

	// 通过插件服务入口（与商城共享同一个 shop.Service）验证跨服隔离与幂等
	ctx := context.Background()
	wrongSrv, err := server.plugins.UseCoupon(ctx, "srv-2", "IsoPlayer", code, "req-iso-1")
	if err != nil || wrongSrv.Accepted {
		t.Fatalf("srv-2 不应允许核销 srv-1 专属商品兑换码: err=%v res=%+v", err, wrongSrv)
	}
	rightSrv, err := server.plugins.UseCoupon(ctx, "srv-1", "IsoPlayer", code, "req-iso-2")
	if err != nil || !rightSrv.Accepted || len(rightSrv.Items) != 1 || rightSrv.Items[0].ItemID != "minecraft:gold_ingot" {
		t.Fatalf("srv-1 应成功核销兑换码: err=%v res=%+v", err, rightSrv)
	}
	replay, err := server.plugins.UseCoupon(ctx, "srv-1", "IsoPlayer", code, "req-iso-2")
	if err != nil || !replay.Accepted || len(replay.Items) != 1 {
		t.Fatalf("同 requestId 幂等重放应返回原成功结果: err=%v res=%+v", err, replay)
	}
}
