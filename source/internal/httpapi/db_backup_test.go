package httpapi

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"gbcserver/source/internal/store"
)

func TestAdminDatabaseBackupsEndToEnd(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "gbcserver.db")
	db, err := store.OpenReadWrite(dbPath)
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	defer db.Close()
	if err := store.Migrate(context.Background(), db); err != nil {
		t.Fatalf("初始化测试数据库失败: %v", err)
	}

	server, err := New(db, "", "", Config{
		DataDir:           dir,
		AdminUsername:     "admin",
		AdminPasswordHash: "$2a$10$abcdefghijklmnopqrstuv",
		RateLimitDisabled: true,
	})
	if err != nil {
		t.Fatalf("创建 httpapi.Server 失败: %v", err)
	}

	// 未登录访问必须被拒绝。
	for _, endpoint := range []string{
		"/api/admin/backups/list",
		"/api/admin/backups/create",
		"/api/admin/backups/download",
		"/api/admin/backups/delete",
	} {
		req := httptest.NewRequest(http.MethodPost, endpoint, bytes.NewReader([]byte(`{}`)))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		server.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("未登录请求 %s 期望 401，实际 %d", endpoint, rec.Code)
		}
	}

	adminSession := "test-admin-backup-session"
	server.adminSessions.Put(adminSession, "admin", time.Now().Add(time.Hour))
	postAdmin := func(path string, body map[string]any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Admin-Session", adminSession)
		rec := httptest.NewRecorder()
		server.ServeHTTP(rec, req)
		return rec
	}

	// 验证配置校验与保存。
	badCfg := postAdmin("/api/admin/config", map[string]any{
		"action": "update",
		"values": map[string]string{"dbBackupKeepCount": "0"},
	})
	if badCfg.Code != http.StatusBadRequest {
		t.Fatalf("dbBackupKeepCount=0 期望 400，实际 %d", badCfg.Code)
	}

	customDir := filepath.Join(dir, "custom-backups")
	saveCfg := postAdmin("/api/admin/config", map[string]any{
		"action": "update",
		"values": map[string]string{
			"dbBackupEnabled":       "true",
			"dbBackupIntervalHours": "12",
			"dbBackupKeepCount":     "2",
			"dbBackupDir":           customDir,
		},
	})
	if saveCfg.Code != http.StatusOK {
		t.Fatalf("保存备份配置失败: %d %s", saveCfg.Code, saveCfg.Body.String())
	}

	// 连续创建 3 份备份，保留份数为 2，应自动清理到仅剩 2 份。
	var lastFilename string
	for i := 0; i < 3; i++ {
		rec := postAdmin("/api/admin/backups/create", map[string]any{})
		if rec.Code != http.StatusOK {
			t.Fatalf("第 %d 次创建备份失败: %d %s", i+1, rec.Code, rec.Body.String())
		}
		var payload struct {
			Success bool               `json:"success"`
			Item    store.BackupInfo   `json:"item"`
			Items   []store.BackupInfo `json:"items"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("解析创建响应失败: %v", err)
		}
		if !payload.Success || payload.Item.Filename == "" {
			t.Fatalf("创建备份响应异常: %+v", payload)
		}
		lastFilename = payload.Item.Filename
	}

	listRec := postAdmin("/api/admin/backups/list", map[string]any{})
	if listRec.Code != http.StatusOK {
		t.Fatalf("读取备份列表失败: %d %s", listRec.Code, listRec.Body.String())
	}
	var listPayload struct {
		Success       bool               `json:"success"`
		Enabled       bool               `json:"enabled"`
		IntervalHours int                `json:"intervalHours"`
		KeepCount     int                `json:"keepCount"`
		BackupDir     string             `json:"backupDir"`
		Items         []store.BackupInfo `json:"items"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listPayload); err != nil {
		t.Fatalf("解析备份列表失败: %v", err)
	}
	if !listPayload.Enabled || listPayload.IntervalHours != 12 || listPayload.KeepCount != 2 {
		t.Fatalf("备份配置回显异常: %+v", listPayload)
	}
	if len(listPayload.Items) != 2 {
		t.Fatalf("期望保留 2 份备份，实际 %d 份", len(listPayload.Items))
	}

	// 下载合法备份，验证为有效 ZIP 且内含 gbcserver.db。
	dlRec := postAdmin("/api/admin/backups/download", map[string]any{"filename": lastFilename})
	if dlRec.Code != http.StatusOK {
		t.Fatalf("下载备份失败: %d %s", dlRec.Code, dlRec.Body.String())
	}
	if ct := dlRec.Header().Get("Content-Type"); ct != "application/zip" {
		t.Fatalf("期望 Content-Type application/zip，实际 %q", ct)
	}
	zr, err := zip.NewReader(bytes.NewReader(dlRec.Body.Bytes()), int64(dlRec.Body.Len()))
	if err != nil {
		t.Fatalf("下载内容不是有效的备份 ZIP: err=%v", err)
	}
	hasDB := false
	hasManifest := false
	for _, f := range zr.File {
		switch f.Name {
		case store.BackupEntryName:
			hasDB = true
		case store.BackupManifestEntryName:
			hasManifest = true
		}
	}
	if !hasDB || !hasManifest {
		t.Fatalf("下载的完整备份 ZIP 缺少关键条目: hasDB=%v hasManifest=%v files=%d", hasDB, hasManifest, len(zr.File))
	}

	// 路径穿越必须被拒绝。
	badDL := postAdmin("/api/admin/backups/download", map[string]any{"filename": "../gbcserver.db"})
	if badDL.Code != http.StatusBadRequest {
		t.Fatalf("路径穿越下载期望 400，实际 %d", badDL.Code)
	}

	// 删除指定备份。
	delRec := postAdmin("/api/admin/backups/delete", map[string]any{"filename": lastFilename})
	if delRec.Code != http.StatusOK {
		t.Fatalf("删除备份失败: %d %s", delRec.Code, delRec.Body.String())
	}
	var delPayload struct {
		Success bool               `json:"success"`
		Items   []store.BackupInfo `json:"items"`
	}
	if err := json.Unmarshal(delRec.Body.Bytes(), &delPayload); err != nil || len(delPayload.Items) != 1 {
		t.Fatalf("删除后期望剩余 1 份备份，实际: err=%v items=%d", err, len(delPayload.Items))
	}
}
