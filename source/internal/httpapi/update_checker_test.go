package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gbcserver/source/internal/plugin"
	"gbcserver/source/internal/store"
	"gbcserver/source/internal/updater"
)

func TestIsConfiguredEnvProxyAddress(t *testing.T) {
	t.Setenv("http_proxy", "")
	t.Setenv("https_proxy", "")
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:7890")

	if !isConfiguredEnvProxyAddress("127.0.0.1:7890") {
		t.Fatalf("expected configured HTTPS_PROXY address to be allowed")
	}
	if isConfiguredEnvProxyAddress("127.0.0.1:8080") {
		t.Fatalf("expected non-proxy local port to remain blocked")
	}
	if isConfiguredEnvProxyAddress("169.254.169.254:80") {
		t.Fatalf("expected metadata IP to remain blocked")
	}
}

func TestAdminUpdateCheckMirrorRewriteAndUpToDateApply(t *testing.T) {
	target := updater.CurrentPlatformTarget()
	assetName := updater.ExpectedAssetName(target)
	assetURL := "https://github.com/zhenxun321/gbcserver-go/releases/download/v9.9.9/" + assetName
	checksumURL := "https://github.com/zhenxun321/gbcserver-go/releases/download/v9.9.9/SHA256SUMS.txt"

	releasePayload := fmt.Sprintf(`{
		"tag_name": "v9.9.9",
		"name": "v9.9.9",
		"html_url": "https://github.com/zhenxun321/gbcserver-go/releases/tag/v9.9.9",
		"draft": false,
		"prerelease": false,
		"assets": [
			{"name": %q, "browser_download_url": %q, "size": 1024},
			{"name": "SHA256SUMS.txt", "browser_download_url": %q, "size": 128}
		]
	}`, assetName, assetURL, checksumURL)

	mockProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/repos/zhenxun321/gbcserver-go/releases/latest") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(releasePayload))
	}))
	defer mockProxy.Close()

	s, _ := testServer(t)
	s.adminSessions.Put("admin-upd-mirror", "admin", time.Now().Add(time.Hour))
	s.Config.UpdateHTTPClient = mockProxy.Client()
	s.Config.AdminControl = func(string) error { return nil }

	prefixBase := mockProxy.URL + "/https://api.github.com"
	if err := s.configStore.Set(context.Background(), "updateCheckAPIBase", prefixBase); err != nil {
		t.Fatal(err)
	}

	status := s.CheckForUpdate(context.Background())
	if !status.HasUpdate || !status.CanSelfUpdate {
		t.Fatalf("expected HasUpdate && CanSelfUpdate, got %+v", status)
	}
	wantAsset := mockProxy.URL + "/" + assetURL
	wantChecksum := mockProxy.URL + "/" + checksumURL
	if status.AssetURL != wantAsset {
		t.Fatalf("expected rewritten asset URL %q, got %q", wantAsset, status.AssetURL)
	}
	if status.ChecksumURL != wantChecksum {
		t.Fatalf("expected rewritten checksum URL %q, got %q", wantChecksum, status.ChecksumURL)
	}

	// 验证已经是最新版本时 action=apply 直接返回 200 且不启动下载
	s.Config.AppVersion = "9.9.9"
	s.storeUpdateStatus(UpdateCheckStatus{CurrentVersion: "9.9.9", LatestVersion: "9.9.9", HasUpdate: false})
	applyReq := httptest.NewRequest(http.MethodPost, "/api/admin/update", strings.NewReader(`{"action":"apply"}`))
	applyReq.Header.Set("Content-Type", "application/json")
	applyReq.Header.Set("X-Admin-Session", "admin-upd-mirror")
	applyRec := httptest.NewRecorder()
	s.ServeHTTP(applyRec, applyReq)
	if applyRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for already up-to-date apply, got %d: %s", applyRec.Code, applyRec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(applyRec.Body.Bytes(), &resp); err != nil || resp["success"] != true {
		t.Fatalf("unexpected apply response: %s", applyRec.Body.String())
	}

	// 验证修改 updateCheckAPIBase 后，checkedAPIBase 变更会触发重新检测而不是复用旧缓存
	s.Config.AppVersion = "1.0.0"
	s.storeUpdateStatus(UpdateCheckStatus{
		CurrentVersion: "1.0.0",
		LatestVersion:  "9.9.9",
		HasUpdate:      true,
		AssetURL:       "https://old-mirror.example/old.zip",
		ChecksumURL:    "https://old-mirror.example/SHA256SUMS.txt",
		checkedAPIBase: "https://old-mirror.example/https://api.github.com",
	})
	if err := s.configStore.Set(context.Background(), "updateCheckAPIBase", prefixBase); err != nil {
		t.Fatal(err)
	}
	if s.GetUpdateStatus(context.Background()).checkedAPIBase == prefixBase {
		t.Fatalf("expected cached checkedAPIBase to differ from updated prefixBase")
	}
	refreshed := s.CheckForUpdate(context.Background())
	if refreshed.checkedAPIBase != prefixBase || refreshed.AssetURL != wantAsset {
		t.Fatalf("expected refreshed status with new apiBase %q and asset %q, got %+v", prefixBase, wantAsset, refreshed)
	}
}

func TestUpdateStatusEnrichesConnectedPluginVersionAndUpgradeHint(t *testing.T) {
	s, _ := testServer(t)

	s.Config.PluginStatusProvider = func() []plugin.EndpointStatus {
		return []plugin.EndpointStatus{
			{
				Key:           "unified",
				Name:          "GBCPlugin",
				Ready:         true,
				PluginVersion: "1.1.1",
				ServerVersion: "Paper 1.21.4",
			},
		}
	}
	st := s.GetUpdateStatus(context.Background())
	if !st.HasPluginUpdate {
		t.Fatalf("expected HasPluginUpdate=true when connected plugin 1.1.1 < bundled %s, got %+v", st.BundledPluginVersion, st)
	}
	if len(st.ConnectedPlugins) != 1 || st.ConnectedPlugins[0].PluginVersion != "1.1.1" || !st.ConnectedPlugins[0].NeedsUpgrade {
		t.Fatalf("unexpected ConnectedPlugins: %+v", st.ConnectedPlugins)
	}

	s.Config.PluginStatusProvider = func() []plugin.EndpointStatus {
		return []plugin.EndpointStatus{
			{
				Key:           "unified",
				Name:          "GBCPlugin",
				Ready:         true,
				PluginVersion: st.BundledPluginVersion,
				ServerVersion: "Paper 1.21.4",
			},
		}
	}
	stUpToDate := s.GetUpdateStatus(context.Background())
	if stUpToDate.HasPluginUpdate {
		t.Fatalf("expected HasPluginUpdate=false when connected plugin matches bundled %s, got %+v", stUpToDate.BundledPluginVersion, stUpToDate)
	}
}

func TestUpdateStatusFiltersOfflineNodesAndPopulatesServerName(t *testing.T) {
	s, _ := testServer(t)

	if _, err := s.serverStore().Create(context.Background(), store.ServerRecord{
		ServerID: "survival",
		Name:     "生存主服",
		Enabled:  true,
	}); err != nil {
		t.Fatalf("create survival server failed: %v", err)
	}
	if _, err := s.serverStore().Create(context.Background(), store.ServerRecord{
		ServerID: "skyblock",
		Name:     "空岛服",
		Enabled:  true,
	}); err != nil {
		t.Fatalf("create skyblock server failed: %v", err)
	}

	now := time.Now()
	s.pluginNodes.Record(plugin.MCActivity{
		ServerID:                 "survival",
		PluginVersion:            "1.1.1",
		ServerVersion:            "Paper 1.21.4",
		HeartbeatIntervalSeconds: 30,
		OccurredAt:               now,
	})
	s.pluginNodes.Record(plugin.MCActivity{
		ServerID:                 "skyblock",
		PluginVersion:            "1.0.9",
		ServerVersion:            "Paper 1.21.4",
		HeartbeatIntervalSeconds: 30,
		OccurredAt:               now.Add(-10 * time.Minute),
	})

	st := s.GetUpdateStatus(context.Background())
	if !st.HasPluginUpdate {
		t.Fatalf("expected HasPluginUpdate=true for online outdated node, got %+v", st)
	}
	if len(st.ConnectedPlugins) != 1 {
		t.Fatalf("expected only 1 online connected plugin (offline node filtered), got %+v", st.ConnectedPlugins)
	}
	got := st.ConnectedPlugins[0]
	if got.ServerID != "survival" || got.ServerName != "生存主服" || got.PluginVersion != "1.1.1" || !got.Ready || !got.NeedsUpgrade {
		t.Fatalf("unexpected connected plugin info: %+v", got)
	}
}
