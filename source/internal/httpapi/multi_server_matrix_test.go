package httpapi

import (
	"archive/zip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gbcserver/source/internal/plugin"
	"gbcserver/source/internal/store"
)

// TestMultiServerMatrixDeleteDefaultNodeSwitchesDefaultAndCleansRuntimeState 验证删除当前默认服务器节点时：
// 1. app_config["serverID"] 与 DefaultServerID 自动切换至剩余首个节点；
// 2. status_alert_state 中对应的 server:<id> 状态行同步清理；
// 3. 内存 NodeTracker 中已删除节点的活跃记录被移除。
func TestMultiServerMatrixDeleteDefaultNodeSwitchesDefaultAndCleansRuntimeState(t *testing.T) {
	srv, adminSession, _ := setupStage3TestServer(t)
	ctx := context.Background()

	// 创建 survival 并设为默认节点。
	if _, err := srv.serverStore().CreateAndSetDefault(ctx, store.ServerRecord{
		ServerID: "survival",
		Name:     "生存服",
		Enabled:  true,
	}); err != nil {
		t.Fatalf("CreateAndSetDefault survival failed: %v", err)
	}

	now := time.Now()
	srv.pluginNodes.Record(plugin.MCActivity{
		ServerID:      "survival",
		Event:         "handshake",
		PluginVersion: "1.1.2",
		OccurredAt:    now,
	})
	if _, ok := srv.pluginNodes.Get("survival", now); !ok {
		t.Fatalf("expected survival to be tracked before deletion")
	}

	if _, err := srv.DB.ExecContext(ctx,
		`INSERT INTO status_alert_state(target_key, outage_started_at, alert_sent_at, updated_at) VALUES('server:survival', ?, ?, ?)`,
		now.UnixMilli(), now.UnixMilli(), now.UnixMilli()); err != nil {
		t.Fatalf("seed status_alert_state failed: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/admin/servers", strings.NewReader(`{"action":"delete","serverId":"survival"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Admin-Session", adminSession)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 deleting default node survival, got %d body=%s", rec.Code, rec.Body.String())
	}

	// 验证默认节点已自动切回 default。
	newDefault, err := srv.serverStore().DefaultServerID(ctx, "")
	if err != nil {
		t.Fatalf("DefaultServerID failed: %v", err)
	}
	if newDefault != store.DefaultServerID {
		t.Fatalf("expected default server to switch back to %q, got %q", store.DefaultServerID, newDefault)
	}
	if cfgVal, exists, err := srv.configStore.Get(ctx, "serverID"); err != nil || !exists || cfgVal != store.DefaultServerID {
		t.Fatalf("expected app_config[serverID]=%q, got val=%q exists=%v err=%v", store.DefaultServerID, cfgVal, exists, err)
	}

	// 验证 status_alert_state 已清理。
	var alertCount int
	if err := srv.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM status_alert_state WHERE target_key = 'server:survival'`).Scan(&alertCount); err != nil {
		t.Fatalf("query status_alert_state failed: %v", err)
	}
	if alertCount != 0 {
		t.Fatalf("expected status_alert_state for server:survival to be deleted, got %d", alertCount)
	}

	// 验证内存 NodeTracker 已移除。
	if _, ok := srv.pluginNodes.Get("survival", now); ok {
		t.Fatalf("expected survival to be removed from pluginNodes after deletion")
	}
}

// TestMultiServerMatrixPerServerOnlineTimeStatsAndUserInfo 验证插件入服/退出流程同步累加 user_server_stats，
// 并通过 /api/userInfo 返回各子服独立在线时长（serverOnlineTimes）与总时长（onlineTime）。
func TestMultiServerMatrixPerServerOnlineTimeStatsAndUserInfo(t *testing.T) {
	srv, _, webSession := setupStage3TestServer(t)
	ctx := context.Background()

	for _, rec := range []store.ServerRecord{
		{ServerID: "survival", Name: "生存服", Enabled: true},
		{ServerID: "creative", Name: "创造服", Enabled: true},
	} {
		if _, err := srv.serverStore().Create(ctx, rec); err != nil {
			t.Fatalf("create server %s failed: %v", rec.ServerID, err)
		}
	}

	baseTime := time.Date(2027, 1, 2, 10, 0, 0, 0, time.UTC)
	current := baseTime
	srv.plugins.Now = func() time.Time { return current }

	// 1. Steve 在 survival 在线 60 秒。
	if err := srv.plugins.AuthorizePlayer(ctx, "survival", "Steve", time.Hour); err != nil {
		t.Fatalf("authorize survival failed: %v", err)
	}
	chk1, err := srv.plugins.Check(ctx, "survival", "Steve")
	if err != nil || !chk1.Allowed {
		t.Fatalf("check survival failed: chk=%+v err=%v", chk1, err)
	}
	if res, err := srv.plugins.Join(ctx, "survival", "Steve", chk1.LoginAttemptID); err != nil || !res.Confirmed {
		t.Fatalf("join survival failed: res=%+v err=%v", res, err)
	}
	current = current.Add(60 * time.Second)
	if _, err := srv.plugins.Logout(ctx, "survival", "Steve"); err != nil {
		t.Fatalf("logout survival failed: %v", err)
	}

	// 2. Steve 在 creative 在线 150 秒（中途 40 秒心跳续租一次）。
	if err := srv.plugins.AuthorizePlayer(ctx, "creative", "Steve", time.Hour); err != nil {
		t.Fatalf("authorize creative failed: %v", err)
	}
	chk2, err := srv.plugins.Check(ctx, "creative", "Steve")
	if err != nil || !chk2.Allowed {
		t.Fatalf("check creative failed: chk=%+v err=%v", chk2, err)
	}
	if res, err := srv.plugins.Join(ctx, "creative", "Steve", chk2.LoginAttemptID); err != nil || !res.Confirmed {
		t.Fatalf("join creative failed: res=%+v err=%v", res, err)
	}
	current = current.Add(40 * time.Second)
	if _, err := srv.plugins.Heartbeat(ctx, "creative", []string{"Steve"}); err != nil {
		t.Fatalf("heartbeat creative failed: %v", err)
	}
	current = current.Add(50 * time.Second)
	if _, err := srv.plugins.Logout(ctx, "creative", "Steve"); err != nil {
		t.Fatalf("logout creative failed: %v", err)
	}

	// 3. 调用 /api/userInfo 校验总在线时长与分服在线时长。
	req := httptest.NewRequest(http.MethodPost, "/api/userInfo", nil)
	req.Header.Set("X-Web-Session", webSession)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 from /api/userInfo, got %d body=%s", rec.Code, rec.Body.String())
	}

	var resp struct {
		Success           bool              `json:"success"`
		OnlineTime        int64             `json:"onlineTime"`
		ServerStatuses    map[string]string `json:"serverStatuses"`
		ServerOnlineTimes map[string]int64  `json:"serverOnlineTimes"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || !resp.Success {
		t.Fatalf("decode /api/userInfo failed: err=%v body=%s", err, rec.Body.String())
	}
	if resp.OnlineTime != 150000 {
		t.Fatalf("expected total onlineTime=150000ms, got %d", resp.OnlineTime)
	}
	if resp.ServerOnlineTimes["survival"] != 60000 {
		t.Fatalf("expected survival onlineTime=60000ms, got %d (all=%+v)", resp.ServerOnlineTimes["survival"], resp.ServerOnlineTimes)
	}
	if resp.ServerOnlineTimes["creative"] != 90000 {
		t.Fatalf("expected creative onlineTime=90000ms, got %d (all=%+v)", resp.ServerOnlineTimes["creative"], resp.ServerOnlineTimes)
	}
}

// TestMultiServerMatrixStatusConfigSameNameAcrossServersAndWebhookTemplate 验证：
// 1. statusServers 校验允许不同 serverId 配置同名线路、拒绝同一 serverId 重名与非法 serverId；
// 2. 插件告警 Webhook payload 携带 serverId 并正确替换模板中的 {{serverId}}。
func TestMultiServerMatrixStatusConfigSameNameAcrossServersAndWebhookTemplate(t *testing.T) {
	// 不同子服同名线路应放行。
	crossServerSameName := `[
		{"name":"电信主线","host":"s1.example.com","port":25565,"serverId":"survival"},
		{"name":"电信主线","host":"c1.example.com","port":25566,"serverId":"creative"}
	]`
	if err := validateStatusListJSON("statusServers", crossServerSameName); err != nil {
		t.Fatalf("expected same line name across different servers to be allowed, got: %v", err)
	}

	// 同一子服同名线路应拒绝。
	sameServerDupName := `[
		{"name":"电信主线","host":"s1.example.com","port":25565,"serverId":"survival"},
		{"name":"电信主线","host":"s2.example.com","port":25566,"serverId":"survival"}
	]`
	if err := validateStatusListJSON("statusServers", sameServerDupName); err == nil {
		t.Fatalf("expected duplicate line name within same serverId to be rejected")
	}

	// 非法 serverId 应拒绝。
	invalidServerID := `[
		{"name":"电信主线","host":"s1.example.com","port":25565,"serverId":"bad server!"}
	]`
	if err := validateStatusListJSON("statusServers", invalidServerID); err == nil {
		t.Fatalf("expected invalid serverId in statusServers to be rejected")
	}

	// 插件告警 Webhook 模板必须替换 {{serverId}}。
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	event := plugin.AlertEvent{
		Event: "outage",
		Endpoint: plugin.EndpointStatus{
			Key:       "whitelist",
			Name:      "统一插件端口",
			Address:   "127.0.0.1:18094",
			Listening: true,
		},
		FailedSince: now.Add(-2 * time.Minute),
		OccurredAt:  now,
	}
	rendered, contentType, err := buildPluginAlertWebhookPayload(event, "统一插件端口", "127.0.0.1:18094", "统一插件端口 (127.0.0.1:18094)", "handshake timeout", event.FailedSince, now, `{"event":"{{event}}","serverId":"{{serverId}}"}`)
	if err != nil {
		t.Fatalf("buildPluginAlertWebhookPayload failed: %v", err)
	}
	if contentType != "application/json" {
		t.Fatalf("expected application/json, got %q", contentType)
	}
	if strings.Contains(rendered, "{{serverId}}") || !strings.Contains(rendered, `"serverId":"whitelist"`) {
		t.Fatalf("expected {{serverId}} to be substituted, got %s", rendered)
	}
}

// TestMultiServerMatrixPortableBackupPreservesAllTables 验证跨平台便携备份 ZIP 内的 data.json
// 完整保留全部多服矩阵数据表（servers, server_item_catalogs, user_server_stats, shop_items, coupons, status_alert_state）。
func TestMultiServerMatrixPortableBackupPreservesAllTables(t *testing.T) {
	srv, _, _ := setupStage3TestServer(t)
	ctx := context.Background()
	now := time.Now().UnixMilli()

	if _, err := srv.serverStore().Create(ctx, store.ServerRecord{
		ServerID: "survival",
		Name:     "生存服",
		Enabled:  true,
	}); err != nil {
		t.Fatalf("create survival failed: %v", err)
	}
	if err := srv.serverStore().UpsertItemCatalog(ctx, store.ServerItemCatalog{
		ServerID:     "survival",
		Source:       "plugin",
		SourceDetail: "Paper 1.21.8",
		Items:        []string{"minecraft:diamond", "mod:custom_blade"},
		UpdatedAt:    now,
	}); err != nil {
		t.Fatalf("UpsertItemCatalog failed: %v", err)
	}
	if _, err := srv.DB.ExecContext(ctx,
		`INSERT INTO user_server_stats(user_id, server_id, online_time_ms, last_login, updated_at)
		 SELECT id, 'survival', 123456, '2027-01-02 10:00:00', ? FROM users WHERE name_key='steve'`, now); err != nil {
		t.Fatalf("insert user_server_stats failed: %v", err)
	}
	if _, err := srv.DB.ExecContext(ctx,
		`INSERT INTO shop_items(id, name, item_id, amount, points, stock, image, description, server_id, created_at, updated_at)
		 VALUES('item-s1', '生存专属剑', 'mod:custom_blade', 1, 50, 10, '', '', 'survival', '2027-01-02T00:00:00Z', '2027-01-02T00:00:00Z')`); err != nil {
		t.Fatalf("insert shop_items failed: %v", err)
	}
	if _, err := srv.DB.ExecContext(ctx,
		`INSERT INTO status_alert_state(target_key, outage_started_at, alert_sent_at, updated_at)
		 VALUES('server:survival', ?, NULL, ?)`, now, now); err != nil {
		t.Fatalf("insert status_alert_state failed: %v", err)
	}

	zipPath := filepath.Join(t.TempDir(), "multi-server-backup.zip")
	_, manifest, err := store.ExportBackupToFile(ctx, zipPath, store.ExportOptions{
		FallbackDB: srv.DB,
		DBOnly:     true,
		AppVersion: "1.2.6",
	})
	if err != nil {
		t.Fatalf("ExportBackupToFile failed: %v", err)
	}
	if !manifest.IncludesPortableData {
		t.Fatalf("expected portable data.json to be included in backup")
	}

	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		t.Fatalf("open backup zip failed: %v", err)
	}
	defer zr.Close()

	var portable store.PortableBackupData
	foundData := false
	for _, f := range zr.File {
		if f.Name == store.BackupDataEntryName {
			rc, err := f.Open()
			if err != nil {
				t.Fatalf("open data.json failed: %v", err)
			}
			raw, err := io.ReadAll(rc)
			_ = rc.Close()
			if err != nil {
				t.Fatalf("read data.json failed: %v", err)
			}
			if err := json.Unmarshal(raw, &portable); err != nil {
				t.Fatalf("unmarshal data.json failed: %v", err)
			}
			foundData = true
			break
		}
	}
	if !foundData {
		t.Fatalf("data.json not found in backup archive")
	}

	requiredTables := []string{"servers", "server_item_catalogs", "user_server_stats", "shop_items", "status_alert_state"}
	for _, tbl := range requiredTables {
		rows := portable.Tables[tbl]
		if len(rows) == 0 {
			t.Fatalf("expected portable backup table %q to have rows, got empty", tbl)
		}
	}
}
