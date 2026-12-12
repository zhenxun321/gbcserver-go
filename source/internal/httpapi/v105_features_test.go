package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gbcserver/source/internal/version"
)

func TestAllowLegacyGetAPIToggle(t *testing.T) {
	s, db := testServer(t)
	s.adminSessions.Put("admin-v105", "admin", time.Now().Add(time.Hour))
	if _, err := db.Exec("INSERT INTO ports(key,port,updated_at) VALUES('play.example',25565,1)"); err != nil {
		t.Fatal(err)
	}

	// 默认 allowLegacyGetApi=false：所有业务 API 仅接受 POST，拒绝 GET/PUT/DELETE
	rejected := []struct {
		method string
		path   string
		body   string
		admin  bool
	}{
		{http.MethodGet, "/api/publicConfig", "", false},
		{http.MethodGet, "/api/admin/status", "", false},
		{http.MethodGet, "/api/admin/config", "", true},
		{http.MethodPut, "/api/admin/config", `{"serverID":"legacy"}`, true},
		{http.MethodGet, "/api/admin/plugin-tokens", "", true},
		{http.MethodDelete, "/api/admin/plugin-tokens/nonexistent", "", true},
		{http.MethodGet, "/api?method=getShopItems", "", false},
		{http.MethodGet, "/ports", "", false},
		{http.MethodGet, "/api/serverStatus", "", false},
	}
	for _, tc := range rejected {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		if tc.body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if tc.admin {
			req.Header.Set("X-Admin-Session", "admin-v105")
		}
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("默认关闭兼容时 %s %s 应返回 405，得到 %d %s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// /healthz 始终允许 GET 与 POST 且返回当前版本号
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, httptest.NewRequest(method, "/healthz", nil))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"version":"`+version.Current+`"`) {
			t.Fatalf("%s /healthz 响应异常: %d %s", method, rec.Code, rec.Body.String())
		}
	}

	// 开启 allowLegacyGetApi=true 后，旧 GET/PUT/DELETE 重新放行
	if err := s.configStore.Set(context.Background(), "allowLegacyGetApi", "true"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method string
		path   string
		body   string
		admin  bool
	}{
		{http.MethodGet, "/api/publicConfig", "", false},
		{http.MethodGet, "/api/admin/status", "", false},
		{http.MethodGet, "/api/admin/config", "", true},
		{http.MethodPut, "/api/admin/config", `{"serverID":"legacy-ok"}`, true},
		{http.MethodGet, "/api/admin/plugin-tokens", "", true},
		{http.MethodGet, "/ports", "", false},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		if tc.body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if tc.admin {
			req.Header.Set("X-Admin-Session", "admin-v105")
		}
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("开启 allowLegacyGetApi 后 %s %s 应返回 200，得到 %d %s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}
}

func TestPostOnlyAdminConfigAndPluginTokensLifecycle(t *testing.T) {
	s, _ := testServer(t)
	s.adminSessions.Put("admin-post", "admin", time.Now().Add(time.Hour))

	// 1. POST /api/admin/config {action:"update"} 与 {action:"get"}
	updReq := httptest.NewRequest(http.MethodPost, "/api/admin/config", strings.NewReader(`{"action":"update","values":{"serverID":"post-srv","updateCheckIntervalHours":"24"}}`))
	updReq.Header.Set("Content-Type", "application/json")
	updReq.Header.Set("X-Admin-Session", "admin-post")
	updRec := httptest.NewRecorder()
	s.ServeHTTP(updRec, updReq)
	if updRec.Code != http.StatusOK || !strings.Contains(updRec.Body.String(), `"serverID":"post-srv"`) {
		t.Fatalf("POST 更新配置失败: %d %s", updRec.Code, updRec.Body.String())
	}

	getReq := httptest.NewRequest(http.MethodPost, "/api/admin/config", strings.NewReader(`{"action":"get"}`))
	getReq.Header.Set("Content-Type", "application/json")
	getReq.Header.Set("X-Admin-Session", "admin-post")
	getRec := httptest.NewRecorder()
	s.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK || !strings.Contains(getRec.Body.String(), `"updateCheckIntervalHours":"24"`) {
		t.Fatalf("POST 读取配置失败: %d %s", getRec.Code, getRec.Body.String())
	}

	// 2. POST /api/admin/plugin-tokens 签发 -> 列表 -> POST /api/admin/plugin-tokens/{id} 撤销
	issueReq := httptest.NewRequest(http.MethodPost, "/api/admin/plugin-tokens", strings.NewReader(`{"scope":"whitelist","apiHost":"127.0.0.1"}`))
	issueReq.Header.Set("Content-Type", "application/json")
	issueReq.Header.Set("X-Admin-Session", "admin-post")
	issueRec := httptest.NewRecorder()
	s.ServeHTTP(issueRec, issueReq)
	if issueRec.Code != http.StatusCreated {
		t.Fatalf("POST 签发插件令牌失败: %d %s", issueRec.Code, issueRec.Body.String())
	}
	var issued struct {
		Success bool `json:"success"`
		Token   struct {
			TokenID string `json:"token_id"`
		} `json:"token"`
	}
	if err := json.Unmarshal(issueRec.Body.Bytes(), &issued); err != nil || !issued.Success || issued.Token.TokenID == "" {
		t.Fatalf("解析签发令牌响应失败: %v %s", err, issueRec.Body.String())
	}

	listReq := httptest.NewRequest(http.MethodPost, "/api/admin/plugin-tokens", strings.NewReader(`{"action":"list"}`))
	listReq.Header.Set("Content-Type", "application/json")
	listReq.Header.Set("X-Admin-Session", "admin-post")
	listRec := httptest.NewRecorder()
	s.ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK || !strings.Contains(listRec.Body.String(), issued.Token.TokenID) {
		t.Fatalf("POST 读取令牌列表失败: %d %s", listRec.Code, listRec.Body.String())
	}

	revokeReq := httptest.NewRequest(http.MethodPost, "/api/admin/plugin-tokens/"+issued.Token.TokenID, nil)
	revokeReq.Header.Set("X-Admin-Session", "admin-post")
	revokeRec := httptest.NewRecorder()
	s.ServeHTTP(revokeRec, revokeReq)
	if revokeRec.Code != http.StatusOK || !strings.Contains(revokeRec.Body.String(), `"success":true`) {
		t.Fatalf("POST 撤销令牌失败: %d %s", revokeRec.Code, revokeRec.Body.String())
	}
}

func TestCompareSemver(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"1.0.5", "v1.0.5", 0},
		{"v1.0.6", "1.0.5", 1},
		{"1.0.5", "1.0.6", -1},
		{"1.10.0", "1.2.0", 1},
		{"2.0.0", "1.9.9", 1},
		{"1.0.5-rc1", "1.0.5", -1},
		{"1.0.5", "1.0.5-rc1", 1},
	}
	for _, tc := range cases {
		if got := CompareSemver(tc.a, tc.b); got != tc.want {
			t.Errorf("CompareSemver(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestGitHubUpdateCheckerAndAdminEndpoint(t *testing.T) {
	var mode atomic.Int32 // 0=newer, 1=prerelease, 2=same, 3=error
	mockGitHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/zhenxun321/gbcserver-go/releases/latest" {
			http.Error(w, "unexpected path: "+r.URL.Path, http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch mode.Load() {
		case 0:
			_, _ = w.Write([]byte(`{"tag_name":"v9.9.9","name":"v9.9.9 Release","html_url":"https://github.com/zhenxun321/gbcserver-go/releases/tag/v9.9.9","published_at":"2026-12-20T00:00:00Z","body":"Bug fixes","draft":false,"prerelease":false}`))
		case 1:
			_, _ = w.Write([]byte(`{"tag_name":"v1.1.0-beta.1","name":"Beta","html_url":"https://github.com/zhenxun321/gbcserver-go/releases/tag/v1.1.0-beta.1","draft":false,"prerelease":true}`))
		case 2:
			_, _ = w.Write([]byte(`{"tag_name":"v1.0.5","name":"v1.0.5","html_url":"https://github.com/zhenxun321/gbcserver-go/releases/tag/v1.0.5","draft":false,"prerelease":false}`))
		default:
			http.Error(w, "rate limited", http.StatusForbidden)
		}
	}))
	defer mockGitHub.Close()

	s, _ := testServer(t)
	s.adminSessions.Put("admin-upd", "admin", time.Now().Add(time.Hour))
	s.Config.UpdateHTTPClient = mockGitHub.Client()
	// 通过 app_config 的自定义代理/镜像地址覆盖 GitHub API 基础 URL
	if err := s.configStore.Set(context.Background(), "updateCheckAPIBase", mockGitHub.URL); err != nil {
		t.Fatal(err)
	}

	// 1. 管理员 POST /api/admin/update {action:"check"} 检测到新版本 v1.0.6
	checkReq := httptest.NewRequest(http.MethodPost, "/api/admin/update", strings.NewReader(`{"action":"check"}`))
	checkReq.Header.Set("Content-Type", "application/json")
	checkReq.Header.Set("X-Admin-Session", "admin-upd")
	checkRec := httptest.NewRecorder()
	s.ServeHTTP(checkRec, checkReq)
	if checkRec.Code != http.StatusOK {
		t.Fatalf("POST /api/admin/update 失败: %d %s", checkRec.Code, checkRec.Body.String())
	}
	var resp struct {
		Success bool              `json:"success"`
		Update  UpdateCheckStatus `json:"update"`
	}
	if err := json.Unmarshal(checkRec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.Success || !resp.Update.HasUpdate || resp.Update.LatestTag != "v9.9.9" || resp.Update.CurrentVersion != version.Current {
		t.Fatalf("新版本检测结果不符合预期: %+v", resp.Update)
	}

	// 2. status 返回缓存结果
	statusReq := httptest.NewRequest(http.MethodPost, "/api/admin/update", strings.NewReader(`{"action":"status"}`))
	statusReq.Header.Set("Content-Type", "application/json")
	statusReq.Header.Set("X-Admin-Session", "admin-upd")
	statusRec := httptest.NewRecorder()
	s.ServeHTTP(statusRec, statusReq)
	if statusRec.Code != http.StatusOK || !strings.Contains(statusRec.Body.String(), `"latestTag":"v9.9.9"`) {
		t.Fatalf("status 未返回缓存更新结果: %d %s", statusRec.Code, statusRec.Body.String())
	}

	// 3. prerelease 不触发更新提示
	mode.Store(1)
	st := s.CheckForUpdate(context.Background())
	if st.HasUpdate || st.Error != "" {
		t.Fatalf("预发布版本不应触发更新提示: %+v", st)
	}

	// 4. 同版本不触发更新提示
	mode.Store(2)
	st = s.CheckForUpdate(context.Background())
	if st.HasUpdate || st.Error != "" {
		t.Fatalf("同版本不应触发更新提示: %+v", st)
	}

	// 5. 非 200 错误记录 Error 且不 panic
	mode.Store(3)
	st = s.CheckForUpdate(context.Background())
	if st.HasUpdate || st.Error == "" {
		t.Fatalf("HTTP 403 应记录错误且 HasUpdate=false: %+v", st)
	}
}
