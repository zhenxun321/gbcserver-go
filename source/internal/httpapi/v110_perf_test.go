package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"gbcserver/source/internal/store"
)

func TestV110GzipSkipsSmallPayloads(t *testing.T) {
	db := newPerfTestDB(t)
	defer db.Close()

	srv, err := New(db, t.TempDir(), t.TempDir(), Config{AdminPath: "/admin"})
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d", rec.Code)
	}
	if enc := rec.Header().Get("Content-Encoding"); enc != "" {
		t.Fatalf("小响应 (<%dB) 不应启用 gzip，实际 Content-Encoding=%q body=%q", gzipMinLength, enc, rec.Body.String())
	}
}

func TestV110AdminCouponsPaginationScopedSubqueries(t *testing.T) {
	db := newPerfTestDB(t)
	defer db.Close()

	now := time.Now().UTC().Format(time.RFC3339)
	nowMs := time.Now().UnixMilli()
	expires := time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)
	for i := 0; i < 5; i++ {
		code := "CODE" + string(rune('A'+i))
		if _, err := db.Exec(`INSERT INTO coupons(code,type,designated_player,expires_at,one_time_use,used,created_at,updated_at) VALUES(?,?,?,?,1,0,?,?)`,
			code, "item", nil, expires, now, nowMs); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO coupon_items(coupon_code,position,item_id,amount) VALUES(?,0,?,?)`,
			code, "minecraft:diamond", i+1); err != nil {
			t.Fatal(err)
		}
		playerName := "player" + string(rune('0'+i))
		if _, err := db.Exec(`INSERT INTO coupon_usages(coupon_code,username,username_key,used_at) VALUES(?,?,?,?)`,
			code, playerName, playerName, time.Now().UnixMilli()); err != nil {
			t.Fatal(err)
		}
	}

	srv, err := New(db, t.TempDir(), t.TempDir(), Config{AdminPath: "/admin"})
	if err != nil {
		t.Fatal(err)
	}
	adminSession := "test-admin-session"
	srv.adminSessions.Put(adminSession, "admin", time.Now().Add(time.Hour))

	body := bytes.NewBufferString(`{"method":"getCoupons","limit":2,"offset":1}`)
	req := httptest.NewRequest(http.MethodPost, "/api", body)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Admin-Session", adminSession)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Success bool `json:"success"`
		Total   int  `json:"total"`
		Coupons []struct {
			Code  string `json:"code"`
			Items []struct {
				ItemID string `json:"itemId"`
				Amount int    `json:"amount"`
			} `json:"items"`
			UsedBy []string `json:"usedBy"`
		} `json:"coupons"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	if !resp.Success || resp.Total != 5 || len(resp.Coupons) != 2 {
		t.Fatalf("分页结果异常: %+v", resp)
	}
	if resp.Coupons[0].Code != "CODEB" || len(resp.Coupons[0].Items) != 1 || resp.Coupons[0].Items[0].Amount != 2 || len(resp.Coupons[0].UsedBy) != 1 {
		t.Fatalf("第一条分页兑换码明细异常: %+v", resp.Coupons[0])
	}
	if resp.Coupons[1].Code != "CODEC" || len(resp.Coupons[1].Items) != 1 || resp.Coupons[1].Items[0].Amount != 3 {
		t.Fatalf("第二条分页兑换码明细异常: %+v", resp.Coupons[1])
	}
}

func TestV110MinecraftItemsCacheAndInvalidation(t *testing.T) {
	db := newPerfTestDB(t)
	defer db.Close()

	srv, err := New(db, t.TempDir(), t.TempDir(), Config{AdminPath: "/admin"})
	if err != nil {
		t.Fatal(err)
	}
	adminSession := "test-admin-session"
	srv.adminSessions.Put(adminSession, "admin", time.Now().Add(time.Hour))

	getItems := func() []string {
		req := httptest.NewRequest(http.MethodGet, "/api/admin/minecraft-items", nil)
		req.Header.Set("X-Admin-Session", adminSession)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET minecraft-items status=%d", rec.Code)
		}
		var out struct {
			Success     bool     `json:"success"`
			CustomItems []string `json:"customItems"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || !out.Success {
			t.Fatalf("解析 minecraft-items 失败: err=%v body=%s", err, rec.Body.String())
		}
		return out.CustomItems
	}

	if got := getItems(); len(got) != 0 {
		t.Fatalf("初始自定义物品应为空，得到 %v", got)
	}
	// 添加自定义物品应立即失效缓存
	addReq := httptest.NewRequest(http.MethodPost, "/api/admin/minecraft-items/custom", bytes.NewBufferString(`{"action":"add","itemId":"custom:emerald_blade"}`))
	addReq.Header.Set("Content-Type", "application/json")
	addReq.Header.Set("X-Admin-Session", adminSession)
	addRec := httptest.NewRecorder()
	srv.ServeHTTP(addRec, addReq)
	if addRec.Code != http.StatusOK {
		t.Fatalf("添加自定义物品失败: status=%d body=%s", addRec.Code, addRec.Body.String())
	}
	got := getItems()
	if len(got) != 1 || got[0] != "custom:emerald_blade" {
		t.Fatalf("缓存失效后应立即可见新自定义物品，得到 %v", got)
	}
}

func TestV110SchemaCoveringIndexAndReadPoolBounds(t *testing.T) {
	db := newPerfTestDB(t)
	defer db.Close()

	var count int
	if err := db.QueryRowContext(context.Background(),
		"SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name='idx_status_samples_key_checked_online'").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("缺少 v1.1.0 覆盖索引 idx_status_samples_key_checked_online")
	}
	maxRead := store.DefaultReadMaxOpenConns()
	if maxRead < 4 || maxRead > 8 {
		t.Fatalf("DefaultReadMaxOpenConns 应在 [4,8] 区间内，得到 %d", maxRead)
	}
}
