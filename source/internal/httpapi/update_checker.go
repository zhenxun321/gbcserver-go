package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"gbcserver/source/internal/version"
)

const (
	defaultGitHubAPIBase    = "https://api.github.com"
	maxUpdateReleaseBodyLen = 2000
)

// UpdateCheckStatus 描述 GitHub 最新版本检测结果（只检测不自动升级）。
type UpdateCheckStatus struct {
	CurrentVersion string `json:"currentVersion"`
	LatestVersion  string `json:"latestVersion"`
	LatestTag      string `json:"latestTag"`
	ReleaseName    string `json:"releaseName"`
	ReleaseURL     string `json:"releaseUrl"`
	PublishedAt    string `json:"publishedAt"`
	ReleaseNotes   string `json:"releaseNotes"`
	HasUpdate      bool   `json:"hasUpdate"`
	Enabled        bool   `json:"enabled"`
	CheckedAt      int64  `json:"checkedAt"`
	Error          string `json:"error,omitempty"`
}

type githubLatestRelease struct {
	TagName     string `json:"tag_name"`
	Name        string `json:"name"`
	HTMLURL     string `json:"html_url"`
	PublishedAt string `json:"published_at"`
	Body        string `json:"body"`
	Draft       bool   `json:"draft"`
	Prerelease  bool   `json:"prerelease"`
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

// GetUpdateStatus 返回当前缓存的更新检测状态（不主动发起外网请求）。
func (s *Server) GetUpdateStatus(ctx context.Context) UpdateCheckStatus {
	s.updateMu.Lock()
	status := s.updateStatus
	s.updateMu.Unlock()
	status.CurrentVersion = s.currentAppVersion()
	status.Enabled = s.updateCheckEnabled(ctx)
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
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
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

	return s.storeUpdateStatus(UpdateCheckStatus{
		CurrentVersion: current,
		LatestVersion:  latestVer,
		LatestTag:      latestTag,
		ReleaseName:    strings.TrimSpace(release.Name),
		ReleaseURL:     sanitizeReleaseURL(release.HTMLURL, s.Config.UpdateCheckRepo),
		PublishedAt:    strings.TrimSpace(release.PublishedAt),
		ReleaseNotes:   notes,
		HasUpdate:      hasUpdate,
		Enabled:        enabled,
		CheckedAt:      time.Now().UnixMilli(),
	})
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
	return next
}

// StartUpdateChecker 启动后台定时检测 GitHub 新版本的协程（只检测不自动升级）。
func (s *Server) StartUpdateChecker(ctx context.Context) {
	s.updateMu.Lock()
	if s.updateCheckerStarted {
		s.updateMu.Unlock()
		return
	}
	s.updateCheckerStarted = true
	s.updateMu.Unlock()

	go func() {
		runCheck := func() {
			if !s.updateCheckEnabled(ctx) {
				return
			}
			status := s.CheckForUpdate(ctx)
			if status.HasUpdate {
				log.Printf("[UPDATE] 发现新版本 %s（当前 v%s），请前往 %s 查看（仅检测，不自动升级）", status.LatestTag, status.CurrentVersion, status.ReleaseURL)
			} else if status.Error != "" {
				log.Printf("[UPDATE] GitHub 更新检测未成功: %s", status.Error)
			}
		}

		// 启动后异步检测一次，避免阻塞主进程启动。
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
			runCheck()
		}

		for {
			interval := s.updateCheckInterval(ctx)
			if interval < time.Hour {
				interval = time.Hour
			}
			timer := time.NewTimer(interval)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
				runCheck()
			}
		}
	}()
}

func (s *Server) handleAdminUpdate(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.allowPOSTOrLegacy(w, r, http.MethodGet) {
		return
	}
	if _, ok := s.adminSessions.Get(r.Header.Get("X-Admin-Session")); !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"success": false, "message": "管理员会话无效"})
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
	default:
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "不支持的更新操作"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success": true,
		"update":  status,
	})
}
