package httpapi

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gbcserver/source/internal/store"
)

func newPerfTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := store.OpenReadWrite(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(context.Background(), db); err != nil {
		_ = db.Close()
		t.Fatal(err)
	}
	return db
}

func startLocalMockMinecraftStatus(t *testing.T, statusJSON string) (string, int, func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			conn, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(2 * time.Second))
				_, _ = readStatusPacket(c) // handshake
				_, _ = readStatusPacket(c) // status request
				var buf bytes.Buffer
				writeTestVarInt := func(v int) {
					u := uint32(v)
					for {
						b := byte(u & 0x7f)
						u >>= 7
						if u != 0 {
							b |= 0x80
						}
						buf.WriteByte(b)
						if u == 0 {
							break
						}
					}
				}
				writeTestVarInt(0)
				writeTestVarInt(len(statusJSON))
				buf.WriteString(statusJSON)
				_ = writeStatusPacket(c, buf.Bytes())
			}(conn)
		}
	}()
	host, portText, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		_ = ln.Close()
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		_ = ln.Close()
		t.Fatal(err)
	}
	return host, port, func() { _ = ln.Close() }
}

func TestProbeStatusDirectSuccessSkipsFallbackAPIs(t *testing.T) {
	db := newPerfTestDB(t)
	defer db.Close()

	host, port, stopMC := startLocalMockMinecraftStatus(t, `{"version":{"name":"1.21.4"},"players":{"online":5,"max":50},"description":"Direct OK"}`)
	defer stopMC()

	var fallbackHits atomic.Int32
	fallbackAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fallbackHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"online":true,"players":{"online":5,"max":50},"version":"1.21.4"}`))
	}))
	defer fallbackAPI.Close()

	srv, err := New(db, "", "", Config{
		StatusServers: []StatusServerConfig{{Name: "主线", Host: host, DefaultPort: port, RecordType: StatusRecordTypeA}},
		StatusAPIs:    []StatusAPIConfig{{Name: "mock-api", URLTemplate: fallbackAPI.URL + "/{host}/{port}"}},
		StatusTimeout: 2 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}

	res := srv.probeStatusResult(context.Background(), host, port, host, false)
	if online, _ := res["online"].(bool); !online {
		t.Fatalf("直连应成功: %#v", res)
	}
	if src, _ := res["source"].(string); src != "direct" {
		t.Fatalf("应来自 direct，得到 %q", src)
	}
	if hits := fallbackHits.Load(); hits != 0 {
		t.Fatalf("直连成功时不应调用第三方降级 API，实际调用 %d 次", hits)
	}
}

func TestGzipCompressionAndStaticCacheControl(t *testing.T) {
	db := newPerfTestDB(t)
	defer db.Close()

	staticDir := t.TempDir()
	avatarDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(staticDir, "app.js"), []byte(strings.Repeat("console.log('gbcserver');\n", 40)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staticDir, "login.html"), []byte("<!doctype html><title>Login</title>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staticDir, "admin.html"), []byte("<!doctype html><title>Admin</title>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(avatarDir, "abc123.png"), []byte("\x89PNG\r\n\x1a\nfake-png-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}

	srv, err := New(db, staticDir, avatarDir, Config{AdminPath: "/admin"})
	if err != nil {
		t.Fatal(err)
	}

	// 1. JSON API 支持 Gzip 压缩
	req := httptest.NewRequest(http.MethodPost, "/api/publicConfig", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d", rec.Code)
	}
	if rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("JSON 响应应启用 gzip，得到 Content-Encoding=%q", rec.Header().Get("Content-Encoding"))
	}
	gr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatalf("解压 gzip 失败: %v", err)
	}
	plain, err := io.ReadAll(gr)
	_ = gr.Close()
	if err != nil || !strings.Contains(string(plain), `"success":true`) {
		t.Fatalf("gzip 解压内容异常: %q err=%v", string(plain), err)
	}

	// 2. 静态 JS 启用 1 小时缓存与 gzip
	jsReq := httptest.NewRequest(http.MethodGet, "/app.js", nil)
	jsReq.Header.Set("Accept-Encoding", "gzip")
	jsRec := httptest.NewRecorder()
	srv.ServeHTTP(jsRec, jsReq)
	if jsRec.Header().Get("Cache-Control") != "public, max-age=3600" {
		t.Fatalf("JS Cache-Control=%q", jsRec.Header().Get("Cache-Control"))
	}
	if jsRec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("JS 应启用 gzip，得到 %q", jsRec.Header().Get("Content-Encoding"))
	}

	// 3. 头像 PNG 启用 immutable 长期缓存且不重复 gzip 压缩
	avReq := httptest.NewRequest(http.MethodGet, "/avatars/abc123.png", nil)
	avReq.Header.Set("Accept-Encoding", "gzip")
	avRec := httptest.NewRecorder()
	srv.ServeHTTP(avRec, avReq)
	if avRec.Header().Get("Cache-Control") != "public, max-age=31536000, immutable" {
		t.Fatalf("Avatar Cache-Control=%q", avRec.Header().Get("Cache-Control"))
	}
	if avRec.Header().Get("Content-Encoding") != "" {
		t.Fatalf("PNG 不应重复 gzip，得到 %q", avRec.Header().Get("Content-Encoding"))
	}

	// 4. 管理页面保持 no-store
	adReq := httptest.NewRequest(http.MethodGet, "/admin/", nil)
	adRec := httptest.NewRecorder()
	srv.ServeHTTP(adRec, adReq)
	if adRec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Admin Cache-Control=%q, want no-store", adRec.Header().Get("Cache-Control"))
	}
}

func TestAdminGetCouponsBulkAndPagination(t *testing.T) {
	db := newPerfTestDB(t)
	defer db.Close()

	srv, err := New(db, "", "", Config{})
	if err != nil {
		t.Fatal(err)
	}
	srv.adminSessions.Put("adm", "root", time.Now().Add(time.Hour))

	now := time.Now().UnixMilli()
	for _, code := range []string{"CODE-A", "CODE-B", "CODE-C"} {
		if _, err := db.Exec(`INSERT INTO coupons(code,type,designated_player,expires_at,one_time_use,used,created_at,updated_at) VALUES(?,?,NULL,?,0,0,?,?)`,
			code, "bundle", "2099-01-01T00:00:00Z", "2026-01-01T00:00:00Z", now); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO coupon_items(coupon_code,position,item_id,amount) VALUES(?,0,'minecraft:diamond',2),(?,1,'minecraft:apple',5)`, code, code); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO coupon_usages(coupon_code,username_key,username,used_at) VALUES('CODE-B','steve','Steve',?)`, now); err != nil {
		t.Fatal(err)
	}

	// 全量查询
	req := httptest.NewRequest(http.MethodPost, "/api?method=getCoupons", nil)
	req.Header.Set("X-Admin-Session", "adm")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	var allResp struct {
		Success bool `json:"success"`
		Coupons []struct {
			Code   string           `json:"code"`
			Items  []map[string]any `json:"items"`
			UsedBy []string         `json:"usedBy"`
		} `json:"coupons"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &allResp); err != nil || !allResp.Success || len(allResp.Coupons) != 3 {
		t.Fatalf("全量 getCoupons 异常: err=%v body=%s", err, rec.Body.String())
	}
	if len(allResp.Coupons[1].Items) != 2 || len(allResp.Coupons[1].UsedBy) != 1 || allResp.Coupons[1].UsedBy[0] != "Steve" {
		t.Fatalf("批量装配的明细/核销记录不匹配: %+v", allResp.Coupons[1])
	}

	// 可选分页查询
	pageReq := httptest.NewRequest(http.MethodPost, "/api?method=getCoupons&limit=2&offset=1", nil)
	pageReq.Header.Set("X-Admin-Session", "adm")
	pageRec := httptest.NewRecorder()
	srv.ServeHTTP(pageRec, pageReq)
	var pageResp struct {
		Success bool             `json:"success"`
		Total   int64            `json:"total"`
		Coupons []map[string]any `json:"coupons"`
	}
	if err := json.Unmarshal(pageRec.Body.Bytes(), &pageResp); err != nil || !pageResp.Success || pageResp.Total != 3 || len(pageResp.Coupons) != 2 {
		t.Fatalf("分页 getCoupons 异常: err=%v body=%s", err, pageRec.Body.String())
	}
}

func TestShopItemsCacheInvalidationAndPrune(t *testing.T) {
	db := newPerfTestDB(t)
	defer db.Close()

	srv, err := New(db, "", "", Config{ShopEnabled: true, ShopEnabledExplicit: true})
	if err != nil {
		t.Fatal(err)
	}
	srv.adminSessions.Put("adm", "root", time.Now().Add(time.Hour))

	// 初始拉取触发缓存填充
	req1 := httptest.NewRequest(http.MethodPost, "/api?method=getShopItems", nil)
	rec1 := httptest.NewRecorder()
	srv.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK || !strings.Contains(rec1.Body.String(), `"items":[]`) {
		t.Fatalf("初始商城列表异常: code=%d body=%s", rec1.Code, rec1.Body.String())
	}

	// 管理员新增商品后应立刻失效缓存
	addBody := strings.NewReader(`{"name":"钻石剑","itemId":"minecraft:diamond_sword","amount":1,"points":50,"stock":5}`)
	addReq := httptest.NewRequest(http.MethodPost, "/api?method=addShopItem", addBody)
	addReq.Header.Set("X-Admin-Session", "adm")
	addReq.Header.Set("Content-Type", "application/json")
	addRec := httptest.NewRecorder()
	srv.ServeHTTP(addRec, addReq)
	if !strings.Contains(addRec.Body.String(), `"success":true`) {
		t.Fatalf("新增商品失败: %s", addRec.Body.String())
	}

	req2 := httptest.NewRequest(http.MethodPost, "/api?method=getShopItems", nil)
	rec2 := httptest.NewRecorder()
	srv.ServeHTTP(rec2, req2)
	if !strings.Contains(rec2.Body.String(), "钻石剑") {
		t.Fatalf("新增商品后商城缓存未失效: %s", rec2.Body.String())
	}

	// 过期清理应清理商城缓存
	removed := srv.PruneExpiredState(time.Now().Add(time.Hour))
	if removed == 0 {
		t.Fatalf("PruneExpiredState 应清理过期的商城缓存")
	}
}

func TestRunDBMaintenanceAndQuietStaticLog(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "maint.db")
	db, err := store.OpenReadWrite(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := store.Migrate(context.Background(), db); err != nil {
		t.Fatal(err)
	}

	srv, err := New(db, "", "", Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.RunDBMaintenance(context.Background()); err != nil {
		t.Fatalf("RunDBMaintenance 失败: %v", err)
	}

	for _, quiet := range []string{"/app.js", "/style.css", "/avatars/player.png", "/favicon.ico", "/fonts/a.woff2"} {
		if !isQuietStaticAccessLogPath(quiet) {
			t.Fatalf("路径 %q 应判定为静态降噪路径", quiet)
		}
	}
	for _, loud := range []string{"/api/serverStatus", "/api/leaderboard", "/login.html", "/admin/", "/"} {
		if isQuietStaticAccessLogPath(loud) {
			t.Fatalf("路径 %q 不应被静态日志降噪过滤", loud)
		}
	}
}

func TestAdminConfigSnapshotUsesConfigCache(t *testing.T) {
	db := newPerfTestDB(t)
	defer db.Close()

	srv, err := New(db, "", "", Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.configStore.Set(context.Background(), "shopEnabled", "true"); err != nil {
		t.Fatal(err)
	}
	snap, err := srv.adminConfigSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if snap["shopEnabled"] != "true" {
		t.Fatalf("adminConfigSnapshot 未返回最新配置: %+v", snap["shopEnabled"])
	}
}

