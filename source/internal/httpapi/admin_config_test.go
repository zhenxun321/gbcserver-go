package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gbcserver/source/internal/logging"
	"gbcserver/source/internal/store"
)

func TestValidateAdminConfigRejectsSiteBrandingFields(t *testing.T) {
	for _, key := range []string{"siteName", "loginPageTitle", "statusPageTitle", "statusPageFooter"} {
		if _, err := validateAdminConfigValue(key, "自定义文案"); err == nil {
			t.Errorf("%s 不应再作为管理员配置项", key)
		}
	}
}

func TestValidateAdminStatusListsSupportsChineseNames(t *testing.T) {
	values := []struct {
		key   string
		value string
	}{
		{"statusServers", `[{"name":"电信线路","host":"v4.242774835.xyz","port":1259},{"name":"移动IPv6","host":"mc.242774835.xyz","defaultPort":25565},{"name":"SRV主线","recordType":"srv","host":"play.example.test"},{"name":"SRV带回退","recordType":"srv","host":"play2.example.test","port":25566}]`},
		{"statusAPIs", `[{"name":"默认状态接口","url":"https://api.mcsrvstat.us/3/{hostport}"}]`},
	}
	for _, item := range values {
		if _, err := validateAdminConfigValue(item.key, item.value); err != nil {
			t.Fatalf("%s 不应拒绝中文名称或合法列表: %v", item.key, err)
		}
	}
	for _, item := range []struct{ key, value string }{
		{"statusServers", `[{"name":"","host":"127.0.0.1","port":25565}]`},
		{"statusServers", `[{"name":"无效主机","host":"127.0.0.1/path","port":25565}]`},
		{"statusServers", `[{"name":"坏端口","host":"127.0.0.1","port":70000}]`},
		{"statusServers", `[{"name":"SRV填IP","recordType":"srv","host":"127.0.0.1"}]`},
		{"statusServers", `[{"name":"未知类型","recordType":"cname","host":"play.example.test","port":25565}]`},
		{"statusAPIs", `[{"name":"错误 URL","url":"file:///etc/passwd"}]`},
	} {
		if _, err := validateAdminConfigValue(item.key, item.value); err == nil {
			t.Fatalf("%s 应拒绝无效状态列表: %s", item.key, item.value)
		}
	}
}

func TestValidateStatusAlertSettings(t *testing.T) {
	for key, value := range map[string]string{
		"shopEnabled":                    "false",
		"mailEnabled":                    "true",
		"portWebhookEnabled":             "true",
		"webhookPath":                    "/hooks/ports",
		"statusMonitorEnabled":           "false",
		"statusMonitorInterval":          "1m",
		"statusAlertAfter":               "2m",
		"statusAlertEmail":               "ops@example.test",
		"statusAlertWebhookURL":          "https://hooks.example.test/status?token=secret",
		"statusAlertWebhookMethod":       "PUT",
		"statusAlertWebhookHeaders":      "Authorization: Bearer abc\nX-Source: gbc",
		"statusAlertWebhookOutageBody":   `{"text":"{{state}}: {{targets}}"}`,
		"statusAlertWebhookRecoveryBody": `{"text":"{{state}} @ {{recoveredAt}}"}`,
		"statusAlertEmailEnabled":        "true",
		"statusAlertWebhookEnabled":      "false",
		"statusAlertRecoveryEnabled":     "true",
	} {
		if _, err := validateAdminConfigValue(key, value); err != nil {
			t.Errorf("%s 应接受有效配置: %v", key, err)
		}
	}
	if cleared, err := validateAdminConfigValue("statusAlertWebhookHeaders", "{}"); err != nil || cleared != "" {
		t.Fatalf("statusAlertWebhookHeaders 传入 {} 应清空: cleared=%q err=%v", cleared, err)
	}
	for _, item := range []struct{ key, value string }{
		{"shopEnabled", "yes"},
		{"mailEnabled", "on"},
		{"portWebhookEnabled", "maybe"},
		{"webhookPath", "/"},
		{"webhookPath", "/bad path"},
		{"statusMonitorEnabled", "yes"},
		{"statusMonitorInterval", "1s"},
		{"statusAlertAfter", "31d"},
		{"statusAlertEmail", "not-an-email"},
		{"statusAlertWebhookURL", "file:///invalid"},
		{"statusAlertWebhookMethod", "DELETE"},
		{"statusAlertWebhookHeaders", "MissingColon"},
		{"statusAlertWebhookHeaders", `{"Host":"evil.test"}`},
		{"statusAlertEmailEnabled", "on"},
	} {
		if _, err := validateAdminConfigValue(item.key, item.value); err == nil {
			t.Errorf("%s 应拒绝无效配置 %q", item.key, item.value)
		}
	}
}

func TestAdminConfigReadsAndPersistsFeatureSettings(t *testing.T) {
	server, db := testServer(t)
	server.adminSessions.Put("test-session", "admin", time.Now().Add(time.Hour))
	config := store.ConfigStore{DB: db}
	for key, value := range map[string]string{
		"httpPort": "80", "serverID": "survival", "siteName": "嘎嘣脆综合管理系统",
		"statusAlertWebhookURL":     "https://hooks.example.test/status?token=private",
		"statusAlertWebhookHeaders": `{"Authorization":"Bearer secret"}`,
	} {
		if err := config.Set(context.Background(), key, value); err != nil {
			t.Fatal(err)
		}
	}
	request := httptest.NewRequest(http.MethodPost, "/api/admin/config", strings.NewReader(`{"action":"get"}`))
	request.Header.Set("X-Admin-Session", "test-session")
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	var result struct {
		Success bool           `json:"success"`
		Config  map[string]any `json:"config"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusOK || !result.Success || strings.Contains(response.Body.String(), "githubRelease") {
		t.Fatalf("管理员配置读取失败或包含已移除字段: %d %s", response.Code, response.Body.String())
	}
	for _, key := range []string{"httpPort", "serverID", "shopEnabled", "mailEnabled", "portWebhookEnabled", "statusMonitorEnabled"} {
		if result.Config[key] == nil {
			t.Errorf("管理员配置应包含字段 %s", key)
		}
	}
	if result.Config["statusAlertWebhookConfigured"] != true || result.Config["statusAlertWebhookHeadersConfigured"] != true {
		t.Fatalf("应返回 Webhook 地址与自定义请求头配置状态: %#v", result.Config)
	}
	if _, leaked := result.Config["statusAlertWebhookHeaders"]; leaked {
		t.Fatalf("自定义请求头明文不应直接回传给前端: %#v", result.Config)
	}

	request = httptest.NewRequest(http.MethodPost, "/api/admin/config", strings.NewReader(`{"action":"update","values":{"serverID":"changed","shopEnabled":"false","portWebhookEnabled":"true","portWebhookSecret":"webhook-test-secret","webhookPath":"/hooks/port","statusAlertWebhookMethod":"PUT"}}`))
	request.Header.Set("X-Admin-Session", "test-session")
	request.Header.Set("Content-Type", "application/json")
	response = httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("应保存配置字段: %d %s", response.Code, response.Body.String())
	}
	for key, want := range map[string]string{
		"serverID":                 "changed",
		"shopEnabled":              "false",
		"portWebhookEnabled":       "true",
		"webhookPath":              "/hooks/port",
		"statusAlertWebhookMethod": "PUT",
	} {
		if value, exists, err := config.Get(context.Background(), key); err != nil || !exists || value != want {
			t.Fatalf("配置字段 %s 未正确保存: value=%q exists=%v err=%v", key, value, exists, err)
		}
	}
}

func TestStatusAlertChannelsRequireTargetsAndSMTP(t *testing.T) {
	server, _ := testServer(t)
	if err := server.validateStatusAlertChannels(context.Background(), map[string]string{
		"mailEnabled": "true", "mailHost": "", "mailFromAddress": "",
	}); err == nil {
		t.Fatal("启用 SMTP 开关时应要求填写主机和发件地址")
	}
	if err := server.validateStatusAlertChannels(context.Background(), map[string]string{
		"mailEnabled": "false", "mailHost": "smtp.example.test", "mailFromAddress": "system@example.test",
		"statusAlertEmailEnabled": "true", "statusAlertEmail": "ops@example.test",
	}); err == nil {
		t.Fatal("SMTP 关闭时应禁止启用邮件告警")
	}
	if err := server.validateStatusAlertChannels(context.Background(), map[string]string{
		"statusAlertEmailEnabled": "true", "statusAlertEmail": "ops@example.test",
	}); err == nil {
		t.Fatal("邮件告警启用时应要求 SMTP 配置")
	}
	if err := server.validateStatusAlertChannels(context.Background(), map[string]string{
		"statusAlertWebhookEnabled": "true", "statusAlertWebhookURL": "",
	}); err == nil {
		t.Fatal("Webhook 告警启用时应要求目标地址")
	}
	if err := server.validateStatusAlertChannels(context.Background(), map[string]string{
		"mailEnabled": "true", "statusAlertEmailEnabled": "true", "statusAlertEmail": "ops@example.test",
		"mailHost": "smtp.example.test", "mailFromAddress": "system@example.test",
		"statusAlertWebhookEnabled": "false", "statusAlertWebhookURL": "",
	}); err != nil {
		t.Fatalf("完整邮件告警配置不应被拒绝: %v", err)
	}
}

func TestAdminConfigLogRotationSettingsAndLiveCallback(t *testing.T) {
	server, _ := testServer(t)
	var applied logging.Config
	called := false
	server.Config.OnLogConfigChange = func(cfg logging.Config) {
		applied = cfg
		called = true
	}

	if _, err := validateAdminConfigValue("logMaxSizeMB", "0"); err == nil {
		t.Fatal("logMaxSizeMB=0 应被拒绝")
	}
	if _, err := validateAdminConfigValue("logMaxBackups", "-1"); err == nil {
		t.Fatal("logMaxBackups=-1 应被拒绝")
	}
	if _, err := validateAdminConfigValue("logMaxAgeDays", "999"); err == nil {
		t.Fatal("logMaxAgeDays=999 应被拒绝")
	}

	session := "admin-log-cfg-session"
	server.adminSessions.Put(session, "admin", time.Now().Add(time.Hour))

	req := httptest.NewRequest(http.MethodPost, "/api/admin/config", strings.NewReader(`{
		"action": "update",
		"values": {
			"logMaxSizeMB": "25",
			"logMaxBackups": "8",
			"logMaxAgeDays": "30"
		}
	}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Admin-Session", session)
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("保存日志配置失败: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !called || applied.MaxSizeMB != 25 || applied.MaxBackups != 8 || applied.MaxAgeDays != 30 {
		t.Fatalf("OnLogConfigChange 未按预期实时触发: called=%v cfg=%+v", called, applied)
	}
}

func TestAdminControlReturnsAutostartStatus(t *testing.T) {
	server, _ := testServer(t)
	session := "admin-autostart-session"
	server.adminSessions.Put(session, "admin", time.Now().Add(time.Hour))

	// 1. 未注入 AdminControl 时，serviceControl.available 必须为 false
	req := httptest.NewRequest(http.MethodPost, "/api/admin/config", strings.NewReader(`{"action":"get"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Admin-Session", session)
	rec := httptest.NewRecorder()
	server.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("get config status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		ServiceControl ServiceControlStatus `json:"serviceControl"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode config response: %v", err)
	}
	if resp.ServiceControl.Available {
		t.Fatalf("expected serviceControl.available=false when AdminControl is nil, got %+v", resp.ServiceControl)
	}

	// 2. 注入 AdminControl 与状态回调后，安装/移除开机自启应动态更新 autostartInstalled
	installed := false
	server.Config.AdminControl = func(action string) error {
		switch action {
		case "install-autostart":
			installed = true
		case "uninstall-autostart":
			installed = false
		}
		return nil
	}
	server.Config.ServiceControlStatusProvider = func() ServiceControlStatus {
		return ServiceControlStatus{
			Available:          true,
			AutostartSupported: true,
			AutostartInstalled: installed,
		}
	}

	installReq := httptest.NewRequest(http.MethodPost, "/api/admin/control", strings.NewReader(`{"action":"install-autostart"}`))
	installReq.Header.Set("Content-Type", "application/json")
	installReq.Header.Set("X-Admin-Session", session)
	installRec := httptest.NewRecorder()
	server.ServeHTTP(installRec, installReq)
	if installRec.Code != http.StatusOK {
		t.Fatalf("install-autostart status=%d body=%s", installRec.Code, installRec.Body.String())
	}
	if err := json.Unmarshal(installRec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode install-autostart response: %v", err)
	}
	if !resp.ServiceControl.Available || !resp.ServiceControl.AutostartSupported || !resp.ServiceControl.AutostartInstalled {
		t.Fatalf("expected autostartInstalled=true after install, got %+v", resp.ServiceControl)
	}

	uninstallReq := httptest.NewRequest(http.MethodPost, "/api/admin/control", strings.NewReader(`{"action":"uninstall-autostart"}`))
	uninstallReq.Header.Set("Content-Type", "application/json")
	uninstallReq.Header.Set("X-Admin-Session", session)
	uninstallRec := httptest.NewRecorder()
	server.ServeHTTP(uninstallRec, uninstallReq)
	if uninstallRec.Code != http.StatusOK {
		t.Fatalf("uninstall-autostart status=%d body=%s", uninstallRec.Code, uninstallRec.Body.String())
	}
	if err := json.Unmarshal(uninstallRec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode uninstall-autostart response: %v", err)
	}
	if !resp.ServiceControl.Available || !resp.ServiceControl.AutostartSupported || resp.ServiceControl.AutostartInstalled {
		t.Fatalf("expected autostartInstalled=false after uninstall, got %+v", resp.ServiceControl)
	}
}
