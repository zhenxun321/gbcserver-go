package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"gbcserver/source/internal/httpapi"
	"gbcserver/source/internal/store"
	"gbcserver/source/internal/updater"
	"gbcserver/source/internal/version"
)

const exitCodeRestartRequested = 75

func isManagedBySystemd() bool {
	return runtime.GOOS == "linux" && strings.TrimSpace(os.Getenv("INVOCATION_ID")) != ""
}

func relaunchCurrentExecutable(preferredExe, dataDir string, tray, background, strictLocalAdminSetup bool) error {
	exe := strings.TrimSpace(preferredExe)
	if exe == "" {
		resolved, err := updater.ResolveExecutablePath()
		if err != nil {
			return fmt.Errorf("获取可执行文件路径失败: %w", err)
		}
		exe = resolved
	}
	relaunchArgs := []string{"start", "--data-dir", dataDir}
	if tray {
		relaunchArgs = append(relaunchArgs, "--tray")
	}
	if background {
		relaunchArgs = append(relaunchArgs, "--background")
	}
	if !strictLocalAdminSetup {
		relaunchArgs = append(relaunchArgs, "--strict-local-admin-setup=false")
	}

	cmd := exec.Command(exe, relaunchArgs...)
	env := make([]string, 0, len(os.Environ()))
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "GBCSERVER_DAEMON=") {
			continue
		}
		env = append(env, kv)
	}
	cmd.Env = env
	if !tray && !background {
		cmd.Stdin = os.Stdin
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
	}
	return cmd.Start()
}

func runUpdateCommand(args []string) int {
	flags := newCommandFlags("update", "[--check] [--data-dir <data目录>] [--yes]")
	checkOnly := flags.Bool("check", false, "仅检测 GitHub 是否有新版本，不下载或替换程序")
	dataDir := flags.String("data-dir", defaultDataDir(), "运行数据文件夹本身（用于读取 API 镜像配置和重启运行中实例）")
	assumeYes := flags.Bool("yes", false, "跳过交互确认，检测到新版本后直接下载校验并替换")
	if code, stop := parseCommandFlags(flags, args); stop {
		return code
	}

	apiBase := "https://api.github.com"
	absDataDir := ""
	if strings.TrimSpace(*dataDir) != "" {
		if resolved, err := filepath.Abs(strings.TrimSpace(*dataDir)); err == nil {
			absDataDir = resolved
			dbPath := filepath.Join(resolved, "gbcserver.db")
			if stat, statErr := os.Stat(dbPath); statErr == nil && !stat.IsDir() {
				if db, openErr := store.OpenReadOnly(dbPath); openErr == nil {
					cfgStore := store.ConfigStore{DB: db}
					if raw, ok, getErr := cfgStore.Get(context.Background(), "updateCheckAPIBase"); getErr == nil && ok && strings.TrimSpace(raw) != "" {
						apiBase = strings.TrimRight(strings.TrimSpace(raw), "/")
					}
					_ = db.Close()
				}
			}
		}
	}

	endpoint := apiBase
	if !strings.Contains(endpoint, "/releases/latest") {
		endpoint = strings.TrimRight(endpoint, "/") + "/repos/" + version.GitHubRepo + "/releases/latest"
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	client := &http.Client{
		Timeout: 5 * time.Minute,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return fmt.Errorf("重定向次数过多")
			}
			if !strings.EqualFold(req.URL.Scheme, "https") {
				return fmt.Errorf("拒绝非 HTTPS 下载重定向")
			}
			return nil
		},
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		cliFprintln(os.Stderr, "构造更新检测请求失败:", err)
		return 1
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "gbcserver-go/"+version.Current)

	resp, err := client.Do(req)
	if err != nil {
		cliFprintln(os.Stderr, "连接 GitHub 更新源失败:", err)
		return 1
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	_ = resp.Body.Close()
	if readErr != nil || resp.StatusCode != http.StatusOK {
		cliFprintf(os.Stderr, "获取 GitHub Release 失败（HTTP %d）\n", resp.StatusCode)
		return 1
	}

	var release struct {
		TagName     string                 `json:"tag_name"`
		Name        string                 `json:"name"`
		HTMLURL     string                 `json:"html_url"`
		PublishedAt string                 `json:"published_at"`
		Draft       bool                   `json:"draft"`
		Prerelease  bool                   `json:"prerelease"`
		Assets      []updater.ReleaseAsset `json:"assets"`
	}
	if err := json.Unmarshal(body, &release); err != nil {
		cliFprintln(os.Stderr, "解析 Release JSON 失败:", err)
		return 1
	}

	latestTag := strings.TrimSpace(release.TagName)
	latestVer := strings.TrimPrefix(strings.TrimPrefix(latestTag, "v"), "V")
	hasUpdate := latestVer != "" && !release.Draft && !release.Prerelease && httpapi.CompareSemver(latestVer, version.Current) > 0
	match := updater.MatchReleaseAssets(release.Assets, "")
	match.AssetURL = updater.RewriteMirrorDownloadURL(match.AssetURL, apiBase)
	match.ChecksumURL = updater.RewriteMirrorDownloadURL(match.ChecksumURL, apiBase)

	cliFprintf(os.Stdout, "当前版本：v%s | 最新版本：%s | 平台：%s\n", version.Current, latestTag, match.Target)
	if release.HTMLURL != "" {
		cliFprintf(os.Stdout, "发布地址：%s\n", release.HTMLURL)
	}
	if !hasUpdate {
		cliFprintln(os.Stdout, "当前已是最新版本。")
		return 0
	}
	if *checkOnly {
		cliFprintf(os.Stdout, "发现新版本 %s，可执行 gbcserver update 进行手动更新。\n", latestTag)
		return 0
	}
	if match.AssetURL == "" || match.ChecksumURL == "" {
		cliFprintf(os.Stderr, "Release 缺少当前平台（%s）的安装包或 SHA256SUMS.txt，请前往发布页手动下载。\n", match.Target)
		return 1
	}

	if !*assumeYes {
		cliFprintf(os.Stdout, "确认下载 %s（%d bytes）并校验 SHA-256 后替换当前程序？[y/N]: ", match.AssetName, match.AssetSize)
		reader := bufio.NewReader(os.Stdin)
		answer, _ := reader.ReadString('\n')
		answer = strings.ToLower(strings.TrimSpace(answer))
		if answer != "y" && answer != "yes" {
			cliFprintln(os.Stdout, "已取消更新。")
			return 0
		}
	}

	stagingDir := ""
	if absDataDir != "" {
		stagingDir = filepath.Join(absDataDir, ".update-staging")
	}
	cliFprintf(os.Stdout, "正在下载并校验 %s ...\n", match.AssetName)
	printedDownloadLine := false
	result, err := updater.DownloadAndApplyUpdateWithProgress(ctx, client, match, stagingDir, "", "gbcserver-go/"+version.Current, func(p updater.UpdateProgress) {
		if p.Stage == "downloading" {
			printedDownloadLine = true
			if p.TotalBytes > 0 && p.Percent >= 0 {
				fmt.Fprintf(os.Stdout, "\r下载进度：%5.1f%%（%d / %d bytes，%d KB/s）   ", p.Percent, p.DownloadedBytes, p.TotalBytes, p.BytesPerSecond/1024)
			} else if p.DownloadedBytes > 0 {
				fmt.Fprintf(os.Stdout, "\r下载进度：已下载 %d bytes（%d KB/s）   ", p.DownloadedBytes, p.BytesPerSecond/1024)
			}
			return
		}
		if printedDownloadLine {
			fmt.Fprintln(os.Stdout)
			printedDownloadLine = false
		}
	})
	if printedDownloadLine {
		fmt.Fprintln(os.Stdout)
	}
	if err != nil {
		cliFprintln(os.Stderr, "更新失败:", err)
		return 1
	}
	cliFprintf(os.Stdout, "校验通过（SHA256=%s），新版本程序已写入：%s\n", result.SHA256, result.TargetExe)

	if absDataDir != "" {
		controlFile := filepath.Join(absDataDir, controlFileName)
		if _, statErr := os.Stat(controlFile); statErr == nil {
			if err := sendControlCommand(absDataDir, "restart"); err == nil {
				cliFprintln(os.Stdout, "已通知运行中的 GBC Server 自动重启至新版本。")
				return 0
			}
		}
	}
	cliFprintln(os.Stdout, "更新完成；请重新启动 gbcserver 以使用新版本。")
	return 0
}
