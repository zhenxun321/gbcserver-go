package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gbcserver/source/internal/plugin"
)

func TestMinecraftItemsCatalog_UnifiedSyncCustomAndPlugin(t *testing.T) {
	server, db := testServer(t)
	server.adminSessions.Put("admin-sess-items", "admin", time.Now().Add(time.Hour))

	// 插入一条商城商品与一条兑换码物品，验证动态聚合
	if _, err := db.Exec(`INSERT INTO shop_items(id,name,item_id,amount,points,stock,image,description,created_at)
		VALUES('shop-1','传奇钻石剑','minecraft:diamond_sword',1,50,10,'','','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO coupons(code,type,expires_at,one_time_use,used,created_at,updated_at)
		VALUES('TESTCODE01','item','2030-01-01',1,0,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO coupon_items(coupon_code,position,item_id,amount)
		VALUES('TESTCODE01',0,'custommod:star_shard',1)`); err != nil {
		t.Fatal(err)
	}

	// 1. 模拟在线源同步（应按语义版本选择 1.21.4 而非字典序 1.9.4）
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dataPaths.json":
			_, _ = w.Write([]byte(`{"pc":{"1.9.4":{"items":"pc/1.9"},"1.21.4":{"items":"pc/1.21.4"}}}`))
		case "/pc/1.21.4/items.json":
			_, _ = w.Write([]byte(`[{"name":"mace"},{"name":"pale_oak_log"},{"name":"diamond"}]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	server.minecraftItemsBaseURL = upstream.URL
	server.minecraftItemsHTTPClient = upstream.Client()

	syncReq := httptest.NewRequest(http.MethodPost, "/api/admin/minecraft-items/sync", strings.NewReader(`{}`))
	syncReq.Header.Set("Content-Type", "application/json")
	syncReq.Header.Set("X-Admin-Session", "admin-sess-items")
	syncRec := httptest.NewRecorder()
	server.ServeHTTP(syncRec, syncReq)
	if syncRec.Code != http.StatusOK {
		t.Fatalf("在线同步失败: status=%d body=%s", syncRec.Code, syncRec.Body.String())
	}

	var syncResp struct {
		Success   bool           `json:"success"`
		Items     []string       `json:"items"`
		ShopItems []shopItemHint `json:"shopItems"`
		Meta      struct {
			Source       string `json:"source"`
			SourceDetail string `json:"sourceDetail"`
		} `json:"meta"`
	}
	if err := json.Unmarshal(syncRec.Body.Bytes(), &syncResp); err != nil {
		t.Fatal(err)
	}
	if !syncResp.Success || syncResp.Meta.Source != "online" || syncResp.Meta.SourceDetail != "Minecraft 1.21.4" {
		t.Fatalf("在线同步元信息不符合预期: %+v", syncResp.Meta)
	}
	itemSet := make(map[string]bool, len(syncResp.Items))
	for _, id := range syncResp.Items {
		itemSet[id] = true
	}
	for _, want := range []string{"minecraft:mace", "minecraft:pale_oak_log", "minecraft:diamond_sword", "custommod:star_shard"} {
		if !itemSet[want] {
			t.Fatalf("同步后缺少预期物品 %q，实际: %v", want, syncResp.Items)
		}
	}
	if len(syncResp.ShopItems) != 1 || syncResp.ShopItems[0].Name != "传奇钻石剑" {
		t.Fatalf("未聚合商城商品中文提示: %+v", syncResp.ShopItems)
	}

	// 2. 添加自定义物品 ID
	customReq := httptest.NewRequest(http.MethodPost, "/api/admin/minecraft-items/custom", strings.NewReader(`{"action":"add","itemId":"myserver:vip_ticket"}`))
	customReq.Header.Set("Content-Type", "application/json")
	customReq.Header.Set("X-Admin-Session", "admin-sess-items")
	customRec := httptest.NewRecorder()
	server.ServeHTTP(customRec, customReq)
	if customRec.Code != http.StatusOK || !strings.Contains(customRec.Body.String(), "myserver:vip_ticket") {
		t.Fatalf("添加自定义物品失败: status=%d body=%s", customRec.Code, customRec.Body.String())
	}

	// 3. 插件实时同步写入 app_config 后，管理端 GET 应立即看到 source=plugin 与新物品，同时保留自定义物品
	pluginSvc := plugin.NewSQLiteService(db)
	count, err := pluginSvc.SyncItemCatalog(context.Background(), "srv-1", "Paper 1.21.5", []string{"minecraft:copper_bulb", "netherite_ingot"})
	if err != nil || count != 2 {
		t.Fatalf("插件同步失败: count=%d err=%v", count, err)
	}

	getReq := httptest.NewRequest(http.MethodGet, "/api/admin/minecraft-items", nil)
	getReq.Header.Set("X-Admin-Session", "admin-sess-items")
	getRec := httptest.NewRecorder()
	server.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("读取物品库失败: status=%d body=%s", getRec.Code, getRec.Body.String())
	}
	body := getRec.Body.String()
	for _, want := range []string{`"source":"plugin"`, `"sourceDetail":"Paper 1.21.5"`, `"minecraft:copper_bulb"`, `"minecraft:netherite_ingot"`, `"myserver:vip_ticket"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("插件同步后响应缺少 %s: %s", want, body)
		}
	}
}
