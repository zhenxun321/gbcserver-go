package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestPublicAnnouncementsLifecycleScopeOrderAndSchedule(t *testing.T) {
	server, _ := testServer(t)
	ctx := context.Background()
	baseNow := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)

	// 1. 默认未启用
	if ann := server.publicAnnouncements(ctx, baseNow, true); ann["active"] != false {
		t.Fatalf("默认公告应为未激活: %#v", ann)
	}

	// 2. 开启但列表为空时保持未激活
	_ = server.configStore.Set(ctx, "announcementEnabled", "true")
	_ = server.configStore.Set(ctx, "announcements", "[]")
	if ann := server.publicAnnouncements(ctx, baseNow, true); ann["active"] != false {
		t.Fatalf("空公告列表不应激活: %#v", ann)
	}

	// 3. 配置多条公告：含默认 logged_in、自定义 all、置顶、停用与时间窗口
	rawList, _ := json.Marshal([]AnnouncementItem{
		{
			ID:           "normal-login",
			Enabled:      true,
			Title:        "日常活动",
			Content:      "仅登录后可见的活动说明",
			Level:        "info",
			DisplayScope: "logged_in",
			Pinned:       false,
		},
		{
			ID:           "urgent-all",
			Enabled:      true,
			Title:        "紧急维护",
			Content:      "全部页面可见的紧急维护通知",
			Level:        "danger",
			DisplayScope: "all",
			Pinned:       true,
		},
		{
			ID:           "disabled-one",
			Enabled:      false,
			Title:        "已停用公告",
			Content:      "不应返回",
			Level:        "warning",
			DisplayScope: "all",
		},
		{
			ID:           "scheduled-login",
			Enabled:      true,
			Title:        "限时公告",
			Content:      "仅窗口期内可见",
			Level:        "success",
			DisplayScope: "logged_in",
			StartAt:      "2026-06-15T10:00:00Z",
			EndAt:        "2026-06-15T14:00:00Z",
		},
	})
	_ = server.configStore.Set(ctx, "announcements", string(rawList))

	// 未登录玩家：仅返回 displayScope=all 的公告
	guestAnn := server.publicAnnouncements(ctx, baseNow, false)
	if guestAnn["active"] != true || guestAnn["count"] != 1 {
		t.Fatalf("未登录玩家应仅看到 1 条 all 范围公告: %#v", guestAnn)
	}
	guestItems, _ := guestAnn["items"].([]map[string]any)
	if len(guestItems) != 1 || guestItems[0]["id"] != "urgent-all" || guestItems[0]["displayScope"] != "all" {
		t.Fatalf("未登录玩家公告列表异常: %#v", guestItems)
	}

	// 已登录玩家（窗口期内）：返回 3 条，且置顶项排第一，其余保持顺序
	playerAnn := server.publicAnnouncements(ctx, baseNow, true)
	if playerAnn["active"] != true || playerAnn["count"] != 3 {
		t.Fatalf("已登录玩家在窗口期内应看到 3 条公告: %#v", playerAnn)
	}
	playerItems, _ := playerAnn["items"].([]map[string]any)
	if len(playerItems) != 3 || playerItems[0]["id"] != "urgent-all" || playerItems[1]["id"] != "normal-login" || playerItems[2]["id"] != "scheduled-login" {
		t.Fatalf("置顶与列表顺序不符合预期: %#v", playerItems)
	}
	v1, _ := playerAnn["version"].(string)
	if len(v1) != 12 {
		t.Fatalf("公告聚合版本号长度应为 12: %q", v1)
	}

	// 窗口期外：定时公告自动隐藏
	afterWindow := server.publicAnnouncements(ctx, time.Date(2026, 6, 15, 14, 1, 0, 0, time.UTC), true)
	if afterWindow["count"] != 2 {
		t.Fatalf("窗口期外应仅剩 2 条公告: %#v", afterWindow)
	}
	v2, _ := afterWindow["version"].(string)
	if v2 == "" || v2 == v1 {
		t.Fatalf("生效公告集合变化后聚合版本号应变化: v1=%q v2=%q", v1, v2)
	}
}

func TestLegacySingleAnnouncementAutoCompatibility(t *testing.T) {
	server, _ := testServer(t)
	ctx := context.Background()
	baseNow := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)

	_ = server.configStore.Set(ctx, "announcementEnabled", "true")
	_ = server.configStore.Set(ctx, "announcementTitle", "旧版单条公告")
	_ = server.configStore.Set(ctx, "announcementContent", "升级后自动兼容")
	_ = server.configStore.Set(ctx, "announcementLevel", "warning")

	// 旧版自动兼容默认仅登录后可见
	if guest := server.publicAnnouncements(ctx, baseNow, false); guest["active"] != false {
		t.Fatalf("旧版兼容公告默认不应在未登录页显示: %#v", guest)
	}
	loggedIn := server.publicAnnouncements(ctx, baseNow, true)
	if loggedIn["active"] != true || loggedIn["count"] != 1 {
		t.Fatalf("旧版兼容公告应在登录后生效: %#v", loggedIn)
	}
	items, _ := loggedIn["items"].([]map[string]any)
	if len(items) != 1 || items[0]["title"] != "旧版单条公告" || items[0]["displayScope"] != "logged_in" {
		t.Fatalf("旧版兼容公告内容异常: %#v", items)
	}

	// adminConfigSnapshot 应自动返回转换后的 announcements JSON
	snap, err := server.adminConfigSnapshot(ctx)
	if err != nil {
		t.Fatalf("读取 adminConfigSnapshot 失败: %v", err)
	}
	raw, _ := snap["announcements"].(string)
	var migrated []AnnouncementItem
	if err := json.Unmarshal([]byte(raw), &migrated); err != nil || len(migrated) != 1 || migrated[0].Title != "旧版单条公告" {
		t.Fatalf("adminConfigSnapshot 未正确兼容旧版公告: %q err=%v", raw, err)
	}
}

func TestAdminConfigAnnouncementsValidationAndPublicConfigEndpoint(t *testing.T) {
	server, _ := testServer(t)
	adminSession := "test-admin-announcement-session"
	server.adminSessions.Put(adminSession, "admin", time.Now().Add(time.Hour))
	playerSession := "test-player-announcement-session"
	server.sessions.Put(playerSession, "Steve", time.Now().Add(time.Hour))

	callConfigUpdate := func(values map[string]string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]any{
			"action": "update",
			"values": values,
		})
		req := httptest.NewRequest(http.MethodPost, "/api/admin/config", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Admin-Session", adminSession)
		rec := httptest.NewRecorder()
		server.ServeHTTP(rec, req)
		return rec
	}

	// 非法 JSON 应被拒绝
	if rec := callConfigUpdate(map[string]string{"announcements": "{bad"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("非法 JSON 应返回 400, got %d: %s", rec.Code, rec.Body.String())
	}

	// 非法级别应被拒绝
	if rec := callConfigUpdate(map[string]string{"announcements": `[{"title":"T","level":"critical"}]`}); rec.Code != http.StatusBadRequest {
		t.Fatalf("非法公告级别应返回 400, got %d: %s", rec.Code, rec.Body.String())
	}

	// 非法显示范围应被拒绝
	if rec := callConfigUpdate(map[string]string{"announcements": `[{"title":"T","displayScope":"guest_only"}]`}); rec.Code != http.StatusBadRequest {
		t.Fatalf("非法显示范围应返回 400, got %d: %s", rec.Code, rec.Body.String())
	}

	// 结束时间早于开始时间应被拒绝
	if rec := callConfigUpdate(map[string]string{"announcements": `[{"title":"T","startAt":"2026-07-01T12:00:00Z","endAt":"2026-07-01T11:00:00Z"}]`}); rec.Code != http.StatusBadRequest {
		t.Fatalf("结束时间早于开始时间应返回 400, got %d: %s", rec.Code, rec.Body.String())
	}

	// 合法多条更新：第 1 条省略 displayScope（默认 logged_in），第 2 条为 all + pinned
	rec := callConfigUpdate(map[string]string{
		"announcementEnabled": "true",
		"announcements": `[
			{"id":"login-1","title":"玩家中心通知","content":"欢迎回来","level":"success"},
			{"id":"all-1","title":"紧急停服维护","content":"请提前下线\nhttps://example.com","level":"danger","displayScope":"all","pinned":true}
		]`,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("合法多条公告更新失败: %d %s", rec.Code, rec.Body.String())
	}

	// 1) 未携带玩家会话访问 /api/publicConfig：仅返回 displayScope=all
	guestReq := httptest.NewRequest(http.MethodPost, "/api/publicConfig", nil)
	guestRec := httptest.NewRecorder()
	server.ServeHTTP(guestRec, guestReq)
	if guestRec.Code != http.StatusOK {
		t.Fatalf("/api/publicConfig 失败: %d %s", guestRec.Code, guestRec.Body.String())
	}
	var guestPayload struct {
		Success      bool `json:"success"`
		Announcement struct {
			Active bool             `json:"active"`
			Count  int              `json:"count"`
			Items  []map[string]any `json:"items"`
		} `json:"announcement"`
	}
	if err := json.Unmarshal(guestRec.Body.Bytes(), &guestPayload); err != nil {
		t.Fatalf("解析未登录 /api/publicConfig 失败: %v", err)
	}
	if !guestPayload.Success || !guestPayload.Announcement.Active || guestPayload.Announcement.Count != 1 || len(guestPayload.Announcement.Items) != 1 || guestPayload.Announcement.Items[0]["id"] != "all-1" {
		t.Fatalf("未登录 /api/publicConfig 返回不符合预期: %#v", guestPayload.Announcement)
	}

	// 2) 携带玩家会话访问 /api/publicConfig：返回全部 2 条（置顶优先）
	playerReq := httptest.NewRequest(http.MethodPost, "/api/publicConfig", nil)
	playerReq.Header.Set("X-Web-Session", playerSession)
	playerRec := httptest.NewRecorder()
	server.ServeHTTP(playerRec, playerReq)
	if playerRec.Code != http.StatusOK {
		t.Fatalf("已登录 /api/publicConfig 失败: %d %s", playerRec.Code, playerRec.Body.String())
	}
	var playerPayload struct {
		Success      bool `json:"success"`
		Announcement struct {
			Active bool             `json:"active"`
			Count  int              `json:"count"`
			Items  []map[string]any `json:"items"`
		} `json:"announcement"`
	}
	if err := json.Unmarshal(playerRec.Body.Bytes(), &playerPayload); err != nil {
		t.Fatalf("解析已登录 /api/publicConfig 失败: %v", err)
	}
	if !playerPayload.Success || !playerPayload.Announcement.Active || playerPayload.Announcement.Count != 2 || len(playerPayload.Announcement.Items) != 2 {
		t.Fatalf("已登录 /api/publicConfig 返回不符合预期: %#v", playerPayload.Announcement)
	}
	if playerPayload.Announcement.Items[0]["id"] != "all-1" || playerPayload.Announcement.Items[1]["id"] != "login-1" || playerPayload.Announcement.Items[1]["displayScope"] != "logged_in" {
		t.Fatalf("已登录 /api/publicConfig 顺序或默认范围异常: %#v", playerPayload.Announcement.Items)
	}
}
