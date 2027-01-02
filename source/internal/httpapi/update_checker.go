package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"gbcserver/source/internal/app"
	"gbcserver/source/internal/updater"
	"gbcserver/source/internal/version"
)

const (
	defaultGitHubAPIBase    = "https://api.github.com"
	maxUpdateReleaseBodyLen = 2000
)

// ConnectedPluginInfo 描述当前已连接 MC 插件的版本与升级状态。
type ConnectedPluginInfo struct {
	ServerID      string `json:"serverId"`
	ServerName    string `json:"serverName,omitempty"`
	ServerVersion string `json:"serverVersion,omitempty"`
	PluginVersion string `json:"pluginVersion,omitempty"`
	Ready         bool   `json:"ready"`
	NeedsUpgrade  bool   `json:"needsUpgrade"`
}

// UpdateCheckStatus 描述 GitHub 最新版本检测结果及手动更新可用性。
type UpdateCheckStatus struct {
	CurrentVersion       string                `json:"currentVersion"`
	LatestVersion        string                `json:"latestVersion"`
	LatestTag            string                `json:"latestTag"`
	ReleaseName          string                `json:"releaseName"`
	ReleaseURL           string                `json:"releaseUrl"`
	PublishedAt          string                `json:"publishedAt"`
	ReleaseNotes         string                `json:"releaseNotes"`
	HasUpdate            bool                  `json:"hasUpdate"`
	Enabled              bool                  `json:"enabled"`
	CheckedAt            int64                 `json:"checkedAt"`
	Error                string                `json:"error,omitempty"`
	PlatformTarget       string                `json:"platformTarget,omitempty"`
	AssetName            string                `json:"assetName,omitempty"`
	AssetURL             string                `json:"assetUrl,omitempty"`
	AssetSize            int64                 `json:"assetSize,omitempty"`
	ChecksumURL          string                `json:"checksumUrl,omitempty"`
	CanSelfUpdate        bool                  `json:"canSelfUpdate"`
	Updating             bool                  `json:"updating,omitempty"`
	UpdateStage          string                `json:"updateStage,omitempty"`
	DownloadedBytes      int64                 `json:"downloadedBytes,omitempty"`
	TotalBytes           int64                 `json:"totalBytes,omitempty"`
	ProgressPercent      float64               `json:"progressPercent,omitempty"`
	BytesPerSecond       int64                 `json:"bytesPerSecond,omitempty"`
	UpdateMessage        string                `json:"updateMessage,omitempty"`
	BundledPluginVersion string                `json:"bundledPluginVersion,omitempty"`
	LatestPluginVersion  string                `json:"latestPluginVersion,omitempty"`
	PluginAssetName      string                `json:"pluginAssetName,omitempty"`
	PluginAssetURL       string                `json:"pluginAssetUrl,omitempty"`
	PluginAssetSize      int64                 `json:"pluginAssetSize,omitempty"`
	ConnectedPlugins     []ConnectedPluginInfo `json:"connectedPlugins,omitempty"`
	HasPluginUpdate      bool                  `json:"hasPluginUpdate"`
	checkedAPIBase       string
}

type githubLatestRelease struct {
	TagName     string                 `json:"tag_name"`
	Name        string                 `json:"name"`
	HTMLURL     string                 `json:"html_url"`
	PublishedAt string                 `json:"published_at"`
	Body        string                 `json:"body"`
	Draft       bool                   `json:"draft"`
	Prerelease  bool                   `json:"prerelease"`
	Assets      []updater.ReleaseAsset `json:"assets"`
}

// CompareSemver 对比两个语义化版本号（允许带 v 前缀）：
// 返回 1 表示 a > b，-1 表示 a < b，0 表示相等。
func CompareSemver(a, b string) int {
	pa := parseSemver(a)
	pb := parseSemver(b)
	for i := 0; i < 3; i++ {
		if pa.nums[i] > pb.nums[i] {
			return 1
		}
		if pa.nums[i] < pb.nums[i] {
			return -1
		}
	}
	if pa.prerelease == "" && pb.prerelease != "" {
		return 1
	}
	if pa.prerelease != "" && pb.prerelease == "" {
		return -1
	}
	if pa.prerelease > pb.prerelease {
		return 1
	}
	if pa.prerelease < pb.prerelease {
		return -1
	}
	return 0
}

type parsedSemver struct {
	nums       [3]int
	prerelease string
}

func parseSemver(raw string) parsedSemver {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "v")
	s = strings.TrimPrefix(s, "V")
	if idx := strings.IndexByte(s, '+'); idx >= 0 {
		s = s[:idx]
	}
	var pre string
	if idx := strings.IndexByte(s, '-'); idx >= 0 {
		pre = s[idx+1:]
		s = s[:idx]
	}
	parts := strings.Split(s, ".")
	var nums [3]int
	for i := 0; i < 3 && i < len(parts); i++ {
		n, err := strconv.Atoi(strings.TrimSpace(parts[i]))
		if err == nil && n >= 0 {
			nums[i] = n
		}
	}
	return parsedSemver{nums: nums, prerelease: pre}
}

func (s *Server) currentAppVersion() string {
	if v := strings.TrimSpace(s.Config.AppVersion); v != "" {
		return strings.TrimPrefix(strings.TrimPrefix(v, "v"), "V")
	}
	return version.Current
}

func (s *Server) resolveUpdateCheckURL(ctx context.Context) string {
	if custom := strings.TrimSpace(s.Config.UpdateCheckEndpoint); custom != "" {
		return custom
	}
	repo := strings.TrimSpace(s.Config.UpdateCheckRepo)
	if repo == "" {
		repo = version.GitHubRepo
	}
	base := strings.TrimRight(s.updateCheckAPIBase(ctx), "/")
	if base == "" {
		base = defaultGitHubAPIBase
	}
	if strings.Contains(base, "/releases/latest") {
		return base
	}
	return base + "/repos/" + repo + "/releases/latest"
}

// targetPluginVersion 返回当前已知的最高推荐 GBCPlugin 版本（取 GitHub 最新 Release 插件包版本与内置配套版本中的较高者）。
func (s *Server) targetPluginVersion(latestPluginVersion string) string {
	target := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(version.BundledPluginVersion), "v"), "V")
	remote := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(latestPluginVersion), "v"), "V")
	if remote != "" && (target == "" || CompareSemver(remote, target) > 0) {
		target = remote
	}
	return target
}

func (s *Server) enrichPluginUpdateStatus(status *UpdateCheckStatus) {
	if status == nil {
		return
	}
	status.BundledPluginVersion = strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(version.BundledPluginVersion), "v"), "V")
	targetVer := s.targetPluginVersion(status.LatestPluginVersion)
	if status.LatestPluginVersion == "" && targetVer != "" {
		status.LatestPluginVersion = targetVer
	}

	serverNames := make(map[string]string)
	if s.DB != nil {
		if records, err := s.serverStore().List(context.Background(), false); err == nil {
			for _, rec := range records {
				if name := strings.TrimSpace(rec.Name); name != "" {
					serverNames[rec.ServerID] = name
				}
			}
		}
	}

	nodes := s.PluginNodes()
	connected := make([]ConnectedPluginInfo, 0, len(nodes))
	seenServers := make(map[string]struct{}, len(nodes))
	hasPluginUpdate := false
	for _, n := range nodes {
		if !n.Ready {
			continue
		}
		needsUpgrade := n.PluginVersion != "" && targetVer != "" && CompareSemver(targetVer, n.PluginVersion) > 0
		if needsUpgrade {
			hasPluginUpdate = true
		}
		connected = append(connected, ConnectedPluginInfo{
			ServerID:      n.ServerID,
			ServerName:    serverNames[n.ServerID],
			ServerVersion: n.ServerVersion,
			PluginVersion: n.PluginVersion,
			Ready:         n.Ready,
			NeedsUpgrade:  needsUpgrade,
		})
		seenServers[n.ServerID] = struct{}{}
	}
	if len(connected) == 0 {
		for _, ep := range s.pluginStatuses() {
			if !ep.Ready {
				continue
			}
			sid := strings.TrimSpace(s.Config.ServerID)
			if sid == "" {
				sid = "default"
			}
			if _, exists := seenServers[sid]; exists {
				continue
			}
			needsUpgrade := ep.PluginVersion != "" && targetVer != "" && CompareSemver(targetVer, ep.PluginVersion) > 0
			if needsUpgrade {
				hasPluginUpdate = true
			}
			connected = append(connected, ConnectedPluginInfo{
				ServerID:      sid,
				ServerName:    serverNames[sid],
				ServerVersion: ep.ServerVersion,
				PluginVersion: ep.PluginVersion,
				Ready:         ep.Ready,
				NeedsUpgrade:  needsUpgrade,
			})
			seenServers[sid] = struct{}{}
		}
	}
	status.ConnectedPlugins = connected
	status.HasPluginUpdate = hasPluginUpdate
}

// GetUpdateStatus 返回当前缓存的更新检测状态（不主动发起外网请求）。
func (s *Server) GetUpdateStatus(ctx context.Context) UpdateCheckStatus {
	s.updateMu.Lock()
	status := s.updateStatus
	s.updateMu.Unlock()
	status.CurrentVersion = s.currentAppVersion()
	status.Enabled = s.updateCheckEnabled(ctx)
	s.enrichPluginUpdateStatus(&status)
	return status
}

// CheckForUpdate 主动请求 GitHub Releases API 检测是否存在新版本（只检测不自动升级）。
func (s *Server) CheckForUpdate(ctx context.Context) UpdateCheckStatus {
	current := s.currentAppVersion()
	enabled := s.updateCheckEnabled(ctx)
	endpoint := s.resolveUpdateCheckURL(ctx)

	client := s.Config.UpdateHTTPClient
	if client == nil {
		safeTransport := newSafeOutboundTransport(false, "已拦截私网或本机更新检测目标")
		defer safeTransport.CloseIdleConnections()
		client = &http.Client{
			Timeout:   10 * time.Second,
			Transport: safeTransport,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 5 {
					return fmt.Errorf("更新检测重定向次数过多")
				}
				if !strings.EqualFold(req.URL.Scheme, "https") {
					return fmt.Errorf("拒绝非 HTTPS 更新检测重定向")
				}
				return nil
			},
		}
	}

	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return s.storeUpdateStatus(UpdateCheckStatus{
			CurrentVersion: current,
			Enabled:        enabled,
			CheckedAt:      time.Now().UnixMilli(),
			Error:          "构造更新检测请求失败",
		})
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "gbcserver-go/"+current)

	resp, err := client.Do(req)
	if err != nil {
		log.Printf("[UPDATE] request %s failed: %v", endpoint, err)
		return s.storeUpdateStatus(UpdateCheckStatus{
			CurrentVersion: current,
			Enabled:        enabled,
			CheckedAt:      time.Now().UnixMilli(),
			Error:          "连接更新源检测失败",
		})
	}
	defer resp.Body.Close()

	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if err != nil {
		return s.storeUpdateStatus(UpdateCheckStatus{
			CurrentVersion: current,
			Enabled:        enabled,
			CheckedAt:      time.Now().UnixMilli(),
			Error:          "读取 GitHub 更新响应失败",
		})
	}
	if resp.StatusCode != http.StatusOK {
		return s.storeUpdateStatus(UpdateCheckStatus{
			CurrentVersion: current,
			Enabled:        enabled,
			CheckedAt:      time.Now().UnixMilli(),
			Error:          fmt.Sprintf("GitHub API 返回 HTTP %d", resp.StatusCode),
		})
	}

	var release githubLatestRelease
	if err := json.Unmarshal(bodyBytes, &release); err != nil {
		return s.storeUpdateStatus(UpdateCheckStatus{
			CurrentVersion: current,
			Enabled:        enabled,
			CheckedAt:      time.Now().UnixMilli(),
			Error:          "解析 GitHub Release JSON 失败",
		})
	}

	latestTag := strings.TrimSpace(release.TagName)
	latestVer := strings.TrimPrefix(strings.TrimPrefix(latestTag, "v"), "V")
	notes := strings.TrimSpace(release.Body)
	if len([]rune(notes)) > maxUpdateReleaseBodyLen {
		notes = string([]rune(notes)[:maxUpdateReleaseBodyLen]) + "..."
	}
	hasUpdate := false
	if latestVer != "" && !release.Draft && !release.Prerelease {
		hasUpdate = CompareSemver(latestVer, current) > 0
	}
	matched := updater.MatchReleaseAssets(release.Assets, "")
	apiBase := s.updateCheckAPIBase(ctx)
	matched.AssetURL = updater.RewriteMirrorDownloadURL(matched.AssetURL, apiBase)
	matched.ChecksumURL = updater.RewriteMirrorDownloadURL(matched.ChecksumURL, apiBase)
	matched.PluginAssetURL = updater.RewriteMirrorDownloadURL(matched.PluginAssetURL, apiBase)
	canSelfUpdate := hasUpdate && matched.AssetURL != "" && matched.ChecksumURL != "" && s.Config.AdminControl != nil && updater.CanReplaceExecutable("")

	result := s.storeUpdateStatus(UpdateCheckStatus{
		CurrentVersion:      current,
		LatestVersion:       latestVer,
		LatestTag:           latestTag,
		ReleaseName:         strings.TrimSpace(release.Name),
		ReleaseURL:          sanitizeReleaseURL(release.HTMLURL, s.Config.UpdateCheckRepo),
		PublishedAt:         strings.TrimSpace(release.PublishedAt),
		ReleaseNotes:        notes,
		HasUpdate:           hasUpdate,
		Enabled:             enabled,
		CheckedAt:           time.Now().UnixMilli(),
		PlatformTarget:      matched.Target,
		AssetName:           matched.AssetName,
		AssetURL:            sanitizeAssetURL(matched.AssetURL),
		AssetSize:           matched.AssetSize,
		ChecksumURL:         sanitizeAssetURL(matched.ChecksumURL),
		CanSelfUpdate:       canSelfUpdate,
		LatestPluginVersion: matched.PluginVersion,
		PluginAssetName:     matched.PluginAssetName,
		PluginAssetURL:      sanitizeAssetURL(matched.PluginAssetURL),
		PluginAssetSize:     matched.PluginAssetSize,
		checkedAPIBase:      apiBase,
	})
	s.enrichPluginUpdateStatus(&result)
	return result
}

func sanitizeAssetURL(rawURL string) string {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" || strings.ContainsAny(trimmed, "\r\n\t\x00") {
		return ""
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Host == "" || parsed.User != nil {
		return ""
	}
	if !strings.EqualFold(parsed.Scheme, "https") && !strings.EqualFold(parsed.Scheme, "http") {
		return ""
	}
	return parsed.String()
}

func sanitizeReleaseURL(rawURL, repo string) string {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed != "" && !strings.ContainsAny(trimmed, "\r\n\t\x00") {
		if parsed, err := url.Parse(trimmed); err == nil && strings.EqualFold(parsed.Scheme, "https") && strings.TrimSpace(parsed.Host) != "" && parsed.User == nil {
			return parsed.String()
		}
	}
	repo = strings.TrimSpace(repo)
	if repo == "" {
		repo = version.GitHubRepo
	}
	return "https://github.com/" + repo + "/releases"
}

func (s *Server) storeUpdateStatus(next UpdateCheckStatus) UpdateCheckStatus {
	s.updateMu.Lock()
	s.updateStatus = next
	s.updateMu.Unlock()
	s.enrichPluginUpdateStatus(&next)
	return next
}

// StartUpdateChecker 启动后台定时检测 GitHub 新版本的协程（只检测不自动升级）。
func (s *Server) StartUpdateChecker(ctx context.Context) {
	if s == nil {
		return
	}
	updater.CleanupStagingDir(filepath.Join(s.resolvedDataDir(), ".update-staging"))
	if s.updateWorker == nil {
		return
	}
	s.updateWorker.Start(ctx, app.UpdateCheckerOptions{
		InitialDelay: 2 * time.Second,
		MinInterval:  time.Hour,
		Interval:     s.updateCheckInterval,
		Run: func(workerCtx context.Context) {
			if !s.updateCheckEnabled(workerCtx) {
				return
			}
			status := s.CheckForUpdate(workerCtx)
			if status.HasUpdate {
				log.Printf("[UPDATE] 发现新版本 %s（当前 v%s），请前往 %s 查看（仅检测，不自动升级）", status.LatestTag, status.CurrentVersion, status.ReleaseURL)
			} else if status.Error != "" {
				log.Printf("[UPDATE] GitHub 更新检测未成功: %s", status.Error)
			}
		},
	})
}

// StopUpdateChecker 优雅停止后台更新检测 Worker 并等待其退出。
func (s *Server) StopUpdateChecker(ctx context.Context) error {
	if s == nil || s.updateWorker == nil {
		return nil
	}
	return s.updateWorker.Stop(ctx)
}

func (s *Server) handleAdminUpdate(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.allowPOSTOrLegacy(w, r, http.MethodGet) {
		return
	}
	auth, ok := s.authenticateAdminRequest(w, r, adminScopeConfig)
	if !ok {
		return
	}

	action := "status"
	if r.Method == http.MethodPost {
		rawBody, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8*1024))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "请求体无效"})
			return
		}
		trimmed := strings.TrimSpace(string(rawBody))
		if trimmed != "" {
			var input struct {
				Action string `json:"action"`
			}
			if err := json.Unmarshal([]byte(trimmed), &input); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "请求格式无效"})
				return
			}
			if strings.TrimSpace(input.Action) != "" {
				action = strings.ToLower(strings.TrimSpace(input.Action))
			}
		}
	}

	var status UpdateCheckStatus
	switch action {
	case "check":
		status = s.CheckForUpdate(r.Context())
	case "status":
		status = s.GetUpdateStatus(r.Context())
	case "apply":
		if auth.IsAPIKey {
			writeJSON(w, http.StatusForbidden, map[string]any{
				"success": false,
				"message": "该高危管理接口禁止使用第三方 API 密钥调用，请使用管理员网页会话",
			})
			return
		}
		s.handleAdminUpdateApply(w, r)
		return
	default:
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "不支持的更新操作"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"update":  status,
	})
}

func (s *Server) newUpdateDownloadClient() (*http.Client, func()) {
	if s.Config.UpdateHTTPClient != nil {
		return s.Config.UpdateHTTPClient, func() {}
	}
	safeTransport := newSafeOutboundTransport(false, "已拦截私网或本机更新下载目标")
	client := &http.Client{
		Timeout:   5 * time.Minute,
		Transport: safeTransport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return fmt.Errorf("更新下载重定向次数过多")
			}
			if !strings.EqualFold(req.URL.Scheme, "https") {
				return fmt.Errorf("拒绝非 HTTPS 更新下载重定向")
			}
			return nil
		},
	}
	return client, safeTransport.CloseIdleConnections
}

func (s *Server) handleAdminUpdateApply(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"success": false, "message": "请使用 POST 请求"})
		return
	}
	if s.Config.AdminControl == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"success": false, "message": "当前启动方式不支持在线一键更新，请使用 gbcserver update 命令"})
		return
	}
	if !updater.CanReplaceExecutable("") {
		writeJSON(w, http.StatusForbidden, map[string]any{"success": false, "message": "当前安装目录不可写（例如 systemd ProtectSystem=strict），请使用 sudo gbcserver update 或 install.sh 手动更新"})
		return
	}

	s.updateMu.Lock()
	if s.updateStatus.Updating {
		current := s.updateStatus
		s.updateMu.Unlock()
		writeJSON(w, http.StatusConflict, map[string]any{
			"success": false,
			"message": "更新任务正在进行中，请稍候",
			"update":  current,
		})
		return
	}
	status := s.updateStatus
	s.updateMu.Unlock()

	currentAPIBase := s.updateCheckAPIBase(r.Context())
	if !status.HasUpdate || status.AssetURL == "" || status.ChecksumURL == "" || status.checkedAPIBase != currentAPIBase {
		status = s.CheckForUpdate(r.Context())
	}
	if status.Error != "" {
		writeJSON(w, http.StatusBadGateway, map[string]any{"success": false, "message": "检测新版本失败：" + status.Error, "update": status})
		return
	}
	if !status.HasUpdate {
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "message": "当前已是最新版本，无需更新", "update": status})
		return
	}
	if status.AssetURL == "" || status.ChecksumURL == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"success": false,
			"message": fmt.Sprintf("Release 中未找到当前平台（%s）的安装包或 SHA256SUMS.txt，请前往发布页手动下载", status.PlatformTarget),
			"update":  status,
		})
		return
	}

	s.updateMu.Lock()
	s.updateStatus.Updating = true
	s.updateStatus.UpdateStage = "checksum"
	s.updateStatus.DownloadedBytes = 0
	s.updateStatus.TotalBytes = status.AssetSize
	s.updateStatus.ProgressPercent = 0
	s.updateStatus.BytesPerSecond = 0
	s.updateStatus.UpdateMessage = fmt.Sprintf("正在获取 %s 校验文件...", status.LatestTag)
	snap := s.updateStatus
	s.updateMu.Unlock()

	match := updater.MatchResult{
		Target:      status.PlatformTarget,
		AssetName:   status.AssetName,
		AssetURL:    status.AssetURL,
		AssetSize:   status.AssetSize,
		ChecksumURL: status.ChecksumURL,
	}
	stagingDir := filepath.Join(s.resolvedDataDir(), ".update-staging")
	userAgent := "gbcserver-go/" + s.currentAppVersion()

	writeJSON(w, http.StatusAccepted, map[string]any{
		"success": true,
		"message": fmt.Sprintf("已开始下载并校验 %s，完成后将自动重启服务", status.LatestTag),
		"update":  snap,
	})
	_ = http.NewResponseController(w).Flush()

	go func(latestTag string, targetMatch updater.MatchResult) {
		client, cleanup := s.newUpdateDownloadClient()
		defer cleanup()

		applyCtx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()

		res, err := updater.DownloadAndApplyUpdateWithProgress(applyCtx, client, targetMatch, stagingDir, "", userAgent, func(p updater.UpdateProgress) {
			s.updateMu.Lock()
			s.updateStatus.UpdateStage = p.Stage
			s.updateStatus.DownloadedBytes = p.DownloadedBytes
			if p.TotalBytes > 0 {
				s.updateStatus.TotalBytes = p.TotalBytes
			}
			s.updateStatus.ProgressPercent = p.Percent
			s.updateStatus.BytesPerSecond = p.BytesPerSecond
			s.updateStatus.UpdateMessage = formatUpdateProgressMessage(latestTag, p)
			s.updateMu.Unlock()
		})
		if err != nil {
			log.Printf("[UPDATE] 手动更新到 %s 失败: %v", latestTag, err)
			s.updateMu.Lock()
			s.updateStatus.Updating = false
			s.updateStatus.UpdateStage = "failed"
			s.updateStatus.BytesPerSecond = 0
			s.updateStatus.UpdateMessage = "更新失败：" + err.Error()
			s.updateMu.Unlock()
			return
		}
		log.Printf("[UPDATE] 已下载并校验 %s（SHA256=%s），正在重启至新版本...", res.AssetName, res.SHA256)
		s.updateMu.Lock()
		s.updateStatus.Updating = false
		s.updateStatus.UpdateStage = "restarting"
		s.updateStatus.DownloadedBytes = res.DownloadedLen
		s.updateStatus.TotalBytes = res.DownloadedLen
		s.updateStatus.ProgressPercent = 100
		s.updateStatus.BytesPerSecond = 0
		s.updateStatus.UpdateMessage = fmt.Sprintf("已替换至 %s，正在重启服务...", latestTag)
		s.updateMu.Unlock()
		if err := s.Config.AdminControl("restart"); err != nil {
			log.Printf("[UPDATE] 触发新版本重启失败: %v", err)
			s.updateMu.Lock()
			s.updateStatus.UpdateStage = "failed"
			s.updateStatus.UpdateMessage = "新版本文件已替换，但自动重启失败，请手动重启服务"
			s.updateMu.Unlock()
		}
	}(status.LatestTag, match)
}

func formatUpdateProgressMessage(latestTag string, p updater.UpdateProgress) string {
	switch p.Stage {
	case "checksum":
		return fmt.Sprintf("正在获取 %s 校验文件...", latestTag)
	case "downloading":
		if p.TotalBytes > 0 && p.Percent >= 0 {
			if p.BytesPerSecond > 0 {
				return fmt.Sprintf("正在下载 %s（%s / %s · %.0f%% · %s/s）...", latestTag, formatByteSize(p.DownloadedBytes), formatByteSize(p.TotalBytes), p.Percent, formatByteSize(p.BytesPerSecond))
			}
			return fmt.Sprintf("正在下载 %s（%s / %s · %.0f%%）...", latestTag, formatByteSize(p.DownloadedBytes), formatByteSize(p.TotalBytes), p.Percent)
		}
		if p.DownloadedBytes > 0 {
			if p.BytesPerSecond > 0 {
				return fmt.Sprintf("正在下载 %s（已下载 %s · %s/s）...", latestTag, formatByteSize(p.DownloadedBytes), formatByteSize(p.BytesPerSecond))
			}
			return fmt.Sprintf("正在下载 %s（已下载 %s）...", latestTag, formatByteSize(p.DownloadedBytes))
		}
		return fmt.Sprintf("正在连接并下载 %s...", latestTag)
	case "verifying":
		return fmt.Sprintf("正在校验 %s SHA-256...", latestTag)
	case "extracting":
		return fmt.Sprintf("正在解压 %s 主程序...", latestTag)
	case "replacing":
		return fmt.Sprintf("正在替换主程序至 %s...", latestTag)
	default:
		return fmt.Sprintf("正在更新到 %s...", latestTag)
	}
}

func formatByteSize(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	const unit = 1024.0
	val := float64(n)
	for _, suffix := range []string{"KB", "MB", "GB"} {
		val /= unit
		if val < unit || suffix == "GB" {
			return fmt.Sprintf("%.1f %s", val, suffix)
		}
	}
	return fmt.Sprintf("%d B", n)
}
