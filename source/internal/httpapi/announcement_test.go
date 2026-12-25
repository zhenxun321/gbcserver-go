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

func TestPublicAnnouncementLifecycleAndSchedule(t *testing.T) {
	server, _ := testServer(t)
	ctx := context.Background()
	baseNow := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)

	// 1. 默认未启用
	if ann := server.publicAnnouncement(ctx, baseNow); ann["active"] != false {
		t.Fatalf("默认公告应为未激活: %#v", ann)
	}

	// 2. 开启但标题正文均为空时保持未激活
	_ = server.configStore.Set(ctx, "announcementEnabled", "true")
	if ann := server.publicAnnouncement(ctx, baseNow); ann["active"] != false {
		t.Fatalf("空标题空正文公告不应激活: %#v", ann)
	}

	// 3. 写入有效公告后激活，且版本哈希随内容变更而变化
	_ = server.configStore.Set(ctx, "announcementTitle", "维护通知")
	_ = server.configStore.Set(ctx, "announcementContent", "今晚 23:00 例行维护")
	_ = server.configStore.Set(ctx, "announcementLevel", "warning")

	ann1 := server.publicAnnouncement(ctx, baseNow)
	if ann1["active"] != true || ann1["level"] != "warning" || ann1["title"] != "维护通知" {
		t.Fatalf("有效公告输出异常: %#v", ann1)
	}
	v1, _ := ann1["version"].(string)
	if len(v1) != 12 {
		t.Fatalf("公告版本号长度应为 12: %q", v1)
	}

	_ = server.configStore.Set(ctx, "announcementContent", "今晚 23:30 例行维护")
	ann2 := server.publicAnnouncement(ctx, baseNow)
	v2, _ := ann2["version"].(string)
	if v2 == "" || v2 == v1 {
		t.Fatalf("公告内容更新后版本号应变化: v1=%q v2=%q", v1, v2)
	}

	// 4. 生效时间窗口校验
	_ = server.configStore.Set(ctx, "announcementStartAt", "2026-06-15T10:00:00Z")
	_ = server.configStore.Set(ctx, "announcementEndAt", "2026-06-15T14:00:00Z")

	if ann := server.publicAnnouncement(ctx, time.Date(2026, 6, 15, 9, 59, 0, 0, time.UTC)); ann["active"] != false {
		t.Fatalf("开始时间前不应激活: %#v", ann)
	}
	annWithin := server.publicAnnouncement(ctx, baseNow)
	if annWithin["active"] != true || annWithin["startAt"] != "2026-06-15T10:00:00Z" || annWithin["endAt"] != "2026-06-15T14:00:00Z" {
		t.Fatalf("时间窗口内应激活并携带 startAt/endAt: %#v", annWithin)
	}
	if ann := server.publicAnnouncement(ctx, time.Date(2026, 6, 15, 14, 1, 0, 0, time.UTC)); ann["active"] != false {
		t.Fatalf("结束时间后不应激活: %#v", ann)
	}
}

func TestAdminConfigAnnouncementValidationAndPublicConfigEndpoint(t *testing.T) {
	server, _ := testServer(t)
	sessionID := "test-admin-announcement-session"
	server.adminSessions.Put(sessionID, "admin", time.Now().Add(time.Hour))

	callConfigUpdate := func(values map[string]string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]any{
			"action": "update",
			"values": values,
		})
		req := httptest.NewRequest(http.MethodPost, "/api/admin/config", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Admin-Session", sessionID)
		rec := httptest.NewRecorder()
		server.ServeHTTP(rec, req)
		return rec
	}

	// 非法公告级别应被拒绝
	if rec := callConfigUpdate(map[string]string{"announcementLevel": "critical"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("非法公告级别应返回 400, got %d: %s", rec.Code, rec.Body.String())
	}

	// 非法时间格式应被拒绝
	if rec := callConfigUpdate(map[string]string{"announcementStartAt": "not-a-date"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("非法开始时间应返回 400, got %d: %s", rec.Code, rec.Body.String())
	}

	// 结束时间早于开始时间应被拒绝
	if rec := callConfigUpdate(map[string]string{
		"announcementStartAt": "2026-07-01T12:00:00Z",
		"announcementEndAt":   "2026-07-01T11:00:00Z",
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("结束时间早于开始时间应返回 400, got %d: %s", rec.Code, rec.Body.String())
	}

	// 合法更新应成功并立即体现在 /api/publicConfig 中
	rec := callConfigUpdate(map[string]string{
		"announcementEnabled": "true",
		"announcementTitle":   "新版本上线",
		"announcementContent": "欢迎体验 v1.1.6\n详情见 https://example.com",
		"announcementLevel":   "success",
		"announcementStartAt": "",
		"announcementEndAt":   "",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("合法公告更新失败: %d %s", rec.Code, rec.Body.String())
	}

	pubReq := httptest.NewRequest(http.MethodPost, "/api/publicConfig", nil)
	pubRec := httptest.NewRecorder()
	server.ServeHTTP(pubRec, pubReq)
	if pubRec.Code != http.StatusOK {
		t.Fatalf("/api/publicConfig 失败: %d %s", pubRec.Code, pubRec.Body.String())
	}
	var payload struct {
		Success      bool           `json:"success"`
		Announcement map[string]any `json:"announcement"`
	}
	if err := json.Unmarshal(pubRec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("解析 /api/publicConfig 失败: %v", err)
	}
	if !payload.Success || payload.Announcement["active"] != true || payload.Announcement["title"] != "新版本上线" || payload.Announcement["level"] != "success" {
		t.Fatalf("/api/publicConfig 返回公告不符合预期: %#v", payload.Announcement)
	}
}
