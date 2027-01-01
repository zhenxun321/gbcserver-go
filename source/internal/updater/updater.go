package updater

import (
	"archive/zip"
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"time"
)

const (
	ChecksumAssetName     = "SHA256SUMS.txt"
	maxChecksumFileBytes  = 1 * 1024 * 1024   // 1 MiB
	maxReleaseArchiveSize = 128 * 1024 * 1024 // 128 MiB
	maxBinarySize         = 128 * 1024 * 1024 // 128 MiB
)

// ReleaseAsset 描述 GitHub Release 中的单个附件。
type ReleaseAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Size               int64  `json:"size"`
}

// MatchResult 描述当前运行平台匹配到的 Release 资产信息及独立插件包信息。
type MatchResult struct {
	Target          string
	AssetName       string
	AssetURL        string
	AssetSize       int64
	ChecksumURL     string
	PluginVersion   string
	PluginAssetName string
	PluginAssetURL  string
	PluginAssetSize int64
}

// ApplyResult 描述一次手动更新落地的结果。
type ApplyResult struct {
	TargetExe     string
	BackupExe     string
	AssetName     string
	SHA256        string
	DownloadedLen int64
}

// UpdateProgress 描述在线更新的实时阶段与下载进度。
type UpdateProgress struct {
	Stage           string  `json:"stage"`
	DownloadedBytes int64   `json:"downloadedBytes"`
	TotalBytes      int64   `json:"totalBytes"`
	Percent         float64 `json:"percent"`
	BytesPerSecond  int64   `json:"bytesPerSecond"`
}

// ProgressCallback 接收更新过程中的实时进度回调。
type ProgressCallback func(UpdateProgress)

// CurrentPlatformTarget 返回与 package.ps1 发布矩阵完全一致的当前平台标识。
func CurrentPlatformTarget() string {
	return PlatformTarget(runtime.GOOS, runtime.GOARCH, detectBuildGOARM())
}

// PlatformTarget 根据 goos/goarch/goarm 映射为发布包 target 名称。
func PlatformTarget(goos, goarch, goarm string) string {
	if goos == "linux" && goarch == "arm64" {
		return "linux-arm64-aarch64"
	}
	if goos == "linux" && goarch == "arm" {
		switch strings.TrimSpace(goarm) {
		case "5":
			return "linux-armv5"
		case "6":
			return "linux-armv6"
		default:
			return "linux-armv7"
		}
	}
	return goos + "-" + goarch
}

func detectBuildGOARM() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	for _, setting := range info.Settings {
		if setting.Key == "GOARM" {
			return strings.TrimSpace(setting.Value)
		}
	}
	return ""
}

// ExpectedAssetName 返回指定平台对应的 Release ZIP 文件名。
func ExpectedAssetName(target string) string {
	return "gbcserver-" + target + ".zip"
}

// ExpectedBinaryName 返回指定系统 ZIP 内的主程序文件名。
func ExpectedBinaryName(goos string) string {
	if goos == "windows" {
		return "gbcserver.exe"
	}
	return "gbcserver"
}

// MatchReleaseAssets 从 GitHub Release 资产列表中匹配当前平台 ZIP、SHA256SUMS.txt 与独立 GBCPlugin 插件包。
func MatchReleaseAssets(assets []ReleaseAsset, target string) MatchResult {
	if strings.TrimSpace(target) == "" {
		target = CurrentPlatformTarget()
	}
	expectedZip := ExpectedAssetName(target)
	res := MatchResult{
		Target:    target,
		AssetName: expectedZip,
	}
	for _, asset := range assets {
		name := strings.TrimSpace(asset.Name)
		dlURL := strings.TrimSpace(asset.BrowserDownloadURL)
		if name == expectedZip && dlURL != "" {
			res.AssetURL = dlURL
			res.AssetSize = asset.Size
		} else if name == ChecksumAssetName && dlURL != "" {
			res.ChecksumURL = dlURL
		} else if ver := parsePluginArchiveVersion(name); ver != "" && dlURL != "" && (res.PluginAssetURL == "" || comparePluginSemver(ver, res.PluginVersion) > 0) {
			res.PluginVersion = ver
			res.PluginAssetName = name
			res.PluginAssetURL = dlURL
			res.PluginAssetSize = asset.Size
		}
	}
	return res
}

func comparePluginSemver(a, b string) int {
	pa := strings.Split(strings.TrimPrefix(strings.TrimSpace(a), "v"), ".")
	pb := strings.Split(strings.TrimPrefix(strings.TrimSpace(b), "v"), ".")
	n := len(pa)
	if len(pb) > n {
		n = len(pb)
	}
	for i := 0; i < n; i++ {
		var va, vb int
		if i < len(pa) {
			_, _ = fmt.Sscanf(pa[i], "%d", &va)
		}
		if i < len(pb) {
			_, _ = fmt.Sscanf(pb[i], "%d", &vb)
		}
		if va != vb {
			if va > vb {
				return 1
			}
			return -1
		}
	}
	return 0
}

func parsePluginArchiveVersion(assetName string) string {
	const (
		prefix = "GBCPlugin-v"
		suffix = ".zip"
	)
	if !strings.HasPrefix(assetName, prefix) || !strings.HasSuffix(assetName, suffix) {
		return ""
	}
	ver := strings.TrimSpace(assetName[len(prefix) : len(assetName)-len(suffix)])
	if ver == "" || strings.ContainsAny(ver, " /\\\t\r\n") {
		return ""
	}
	return ver
}

// RewriteMirrorDownloadURL 当用户配置了前缀型 GitHub 代理（如 https://mirror.example.com/https://api.github.com）
// 时，为 GitHub Release 资产、校验文件与 raw.githubusercontent.com 链接自动补齐相同的代理前缀；普通直连或仅反代 API 域名的配置保持原样。
func RewriteMirrorDownloadURL(rawURL, apiBase string) string {
	trimmedURL := strings.TrimSpace(rawURL)
	trimmedBase := strings.TrimSpace(apiBase)
	if trimmedURL == "" || trimmedBase == "" {
		return trimmedURL
	}
	lowerBase := strings.ToLower(trimmedBase)
	const apiMarker = "https://api.github.com"
	idx := strings.Index(lowerBase, apiMarker)
	if idx <= 0 {
		return trimmedURL
	}
	prefix := trimmedBase[:idx]
	lowerPrefix := strings.ToLower(prefix)
	if !strings.HasPrefix(lowerPrefix, "https://") && !strings.HasPrefix(lowerPrefix, "http://") {
		return trimmedURL
	}
	if !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	lowerURL := strings.ToLower(trimmedURL)
	if strings.HasPrefix(lowerURL, strings.ToLower(prefix)) {
		return trimmedURL
	}
	if strings.HasPrefix(lowerURL, "https://github.com/") ||
		strings.HasPrefix(lowerURL, "http://github.com/") ||
		strings.HasPrefix(lowerURL, "https://raw.githubusercontent.com/") ||
		strings.HasPrefix(lowerURL, "http://raw.githubusercontent.com/") {
		return prefix + trimmedURL
	}
	return trimmedURL
}

// ParseSHA256Sums 解析标准两空格/空白分隔的 SHA256SUMS.txt。
func ParseSHA256Sums(r io.Reader) (map[string]string, error) {
	sums := make(map[string]string)
	scanner := bufio.NewScanner(io.LimitReader(r, maxChecksumFileBytes))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		hash := strings.ToLower(strings.TrimSpace(fields[0]))
		name := strings.TrimPrefix(strings.TrimSpace(fields[1]), "*")
		if len(hash) != 64 {
			continue
		}
		if _, err := hex.DecodeString(hash); err != nil {
			continue
		}
		sums[filepath.Base(name)] = hash
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return sums, nil
}

// DownloadAndApplyUpdate 下载对应平台 Release ZIP，强制校验 SHA256SUMS.txt，
// 解压主程序二进制并安全替换 targetExe（若 targetExe 为空则自动解析当前可执行文件路径）。
func DownloadAndApplyUpdate(ctx context.Context, client *http.Client, match MatchResult, stagingDir, targetExe, userAgent string) (ApplyResult, error) {
	return DownloadAndApplyUpdateWithProgress(ctx, client, match, stagingDir, targetExe, userAgent, nil)
}

// DownloadAndApplyUpdateWithProgress 在 DownloadAndApplyUpdate 基础上支持分阶段与实时下载进度回调。
func DownloadAndApplyUpdateWithProgress(ctx context.Context, client *http.Client, match MatchResult, stagingDir, targetExe, userAgent string, onProgress ProgressCallback) (ApplyResult, error) {
	if client == nil {
		return ApplyResult{}, errors.New("HTTP 客户端未初始化")
	}
	if strings.TrimSpace(match.AssetURL) == "" || strings.TrimSpace(match.AssetName) == "" {
		return ApplyResult{}, fmt.Errorf("当前平台（%s）未找到对应的 Release 下载资产", match.Target)
	}
	if strings.TrimSpace(match.ChecksumURL) == "" {
		return ApplyResult{}, errors.New("Release 缺少 SHA256SUMS.txt 校验文件，已拒绝自动替换")
	}
	if strings.TrimSpace(targetExe) == "" {
		exe, err := ResolveExecutablePath()
		if err != nil {
			return ApplyResult{}, fmt.Errorf("获取当前程序路径失败: %w", err)
		}
		targetExe = exe
	}
	absExe, err := filepath.Abs(targetExe)
	if err != nil {
		return ApplyResult{}, fmt.Errorf("解析程序路径失败: %w", err)
	}

	customStaging := strings.TrimSpace(stagingDir) != ""
	if !customStaging {
		stagingDir = filepath.Dir(absExe)
	} else {
		CleanupStagingDir(stagingDir)
	}
	if err := os.MkdirAll(stagingDir, 0o750); err != nil {
		return ApplyResult{}, fmt.Errorf("创建更新暂存目录失败: %w", err)
	}
	workDir, err := os.MkdirTemp(stagingDir, ".gbcserver-update-*")
	if err != nil {
		return ApplyResult{}, fmt.Errorf("创建更新临时工作目录失败: %w", err)
	}
	defer func() {
		_ = os.RemoveAll(workDir)
		if customStaging {
			_ = os.Remove(stagingDir)
		}
	}()

	emit := func(p UpdateProgress) {
		if onProgress != nil {
			onProgress(p)
		}
	}

	// 1. 下载并解析 SHA256SUMS.txt
	emit(UpdateProgress{Stage: "checksum", TotalBytes: match.AssetSize})
	sums, err := fetchChecksums(ctx, client, match.ChecksumURL, userAgent)
	if err != nil {
		return ApplyResult{}, fmt.Errorf("下载 SHA256SUMS.txt 失败: %w", err)
	}
	expectedHash, ok := sums[match.AssetName]
	if !ok || expectedHash == "" {
		return ApplyResult{}, fmt.Errorf("SHA256SUMS.txt 中未包含 %s 的校验值", match.AssetName)
	}

	// 2. 下载 ZIP 并同步计算 SHA-256
	zipPath := filepath.Join(workDir, match.AssetName)
	actualHash, downloadedLen, err := downloadFileWithSHA256(ctx, client, match.AssetURL, zipPath, maxReleaseArchiveSize, userAgent, match.AssetSize, onProgress)
	if err != nil {
		return ApplyResult{}, fmt.Errorf("下载更新包失败: %w", err)
	}
	emit(UpdateProgress{
		Stage:           "verifying",
		DownloadedBytes: downloadedLen,
		TotalBytes:      downloadedLen,
		Percent:         100,
	})
	if !strings.EqualFold(actualHash, expectedHash) {
		return ApplyResult{}, fmt.Errorf("更新包 SHA-256 校验失败（期望 %s，实际 %s）", expectedHash, actualHash)
	}

	// 3. 从 ZIP 提取目标平台主二进制
	emit(UpdateProgress{
		Stage:           "extracting",
		DownloadedBytes: downloadedLen,
		TotalBytes:      downloadedLen,
		Percent:         100,
	})
	binaryName := ExpectedBinaryName(runtime.GOOS)
	extractedBin := filepath.Join(workDir, binaryName)
	if err := extractBinaryFromZip(zipPath, binaryName, extractedBin); err != nil {
		return ApplyResult{}, err
	}

	// 4. 安全替换目标可执行文件
	emit(UpdateProgress{
		Stage:           "replacing",
		DownloadedBytes: downloadedLen,
		TotalBytes:      downloadedLen,
		Percent:         100,
	})
	backupExe, err := ReplaceExecutable(absExe, extractedBin)
	if err != nil {
		return ApplyResult{}, err
	}
	return ApplyResult{
		TargetExe:     absExe,
		BackupExe:     backupExe,
		AssetName:     match.AssetName,
		SHA256:        actualHash,
		DownloadedLen: downloadedLen,
	}, nil
}

func validateDownloadURL(rawURL string) error {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || parsed.Host == "" {
		return errors.New("下载链接格式无效")
	}
	if !strings.EqualFold(parsed.Scheme, "https") && !strings.EqualFold(parsed.Scheme, "http") {
		return errors.New("仅支持 HTTP/HTTPS 下载链接")
	}
	return nil
}

func fetchChecksums(ctx context.Context, client *http.Client, rawURL, userAgent string) (map[string]string, error) {
	if err := validateDownloadURL(rawURL); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(userAgent) != "" {
		req.Header.Set("User-Agent", userAgent)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return ParseSHA256Sums(resp.Body)
}

type downloadProgressTracker struct {
	startedAt  time.Time
	lastEmitAt time.Time
	downloaded int64
	total      int64
	onProgress ProgressCallback
}

func (p *downloadProgressTracker) Write(b []byte) (int, error) {
	n := len(b)
	p.downloaded += int64(n)
	if p.onProgress != nil && time.Since(p.lastEmitAt) >= 150*time.Millisecond {
		p.emit(false)
	}
	return n, nil
}

func (p *downloadProgressTracker) emit(force bool) {
	if p.onProgress == nil {
		return
	}
	now := time.Now()
	if !force && now.Sub(p.lastEmitAt) < 150*time.Millisecond {
		return
	}
	p.lastEmitAt = now
	percent := -1.0
	if p.total > 0 {
		percent = float64(p.downloaded) * 100 / float64(p.total)
		if percent > 100 {
			percent = 100
		}
	}
	var speed int64
	if elapsed := now.Sub(p.startedAt); elapsed >= 50*time.Millisecond && p.downloaded > 0 {
		speed = int64(float64(p.downloaded) / elapsed.Seconds())
	}
	p.onProgress(UpdateProgress{
		Stage:           "downloading",
		DownloadedBytes: p.downloaded,
		TotalBytes:      p.total,
		Percent:         percent,
		BytesPerSecond:  speed,
	})
}

func downloadFileWithSHA256(ctx context.Context, client *http.Client, rawURL, dstPath string, maxBytes int64, userAgent string, expectedTotal int64, onProgress ProgressCallback) (string, int64, error) {
	if err := validateDownloadURL(rawURL); err != nil {
		return "", 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", 0, err
	}
	if strings.TrimSpace(userAgent) != "" {
		req.Header.Set("User-Agent", userAgent)
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", 0, fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	dst, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", 0, err
	}
	hasher := sha256.New()
	totalBytes := resp.ContentLength
	if totalBytes <= 0 && expectedTotal > 0 {
		totalBytes = expectedTotal
	}
	tracker := &downloadProgressTracker{
		startedAt:  time.Now(),
		total:      totalBytes,
		onProgress: onProgress,
	}
	tracker.emit(true)
	limited := io.LimitReader(resp.Body, maxBytes+1)
	n, err := io.Copy(io.MultiWriter(dst, hasher, tracker), limited)
	if err != nil {
		_ = dst.Close()
		_ = os.Remove(dstPath)
		return "", 0, err
	}
	if n > maxBytes {
		_ = dst.Close()
		_ = os.Remove(dstPath)
		return "", 0, fmt.Errorf("更新包超过大小上限（%d MB）", maxBytes/(1024*1024))
	}
	if tracker.total <= 0 {
		tracker.total = n
	}
	tracker.emit(true)
	if err := dst.Sync(); err != nil {
		_ = dst.Close()
		_ = os.Remove(dstPath)
		return "", 0, err
	}
	if err := dst.Close(); err != nil {
		_ = os.Remove(dstPath)
		return "", 0, err
	}
	return hex.EncodeToString(hasher.Sum(nil)), n, nil
}

func extractBinaryFromZip(zipPath, binaryName, dstPath string) error {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return fmt.Errorf("无法打开更新 ZIP 包: %w", err)
	}
	defer zr.Close()

	for _, f := range zr.File {
		if f.FileInfo().IsDir() || f.Mode()&os.ModeSymlink != 0 {
			continue
		}
		normalized := path.Clean(strings.ReplaceAll(f.Name, "\\", "/"))
		normalized = strings.TrimPrefix(normalized, "./")
		if normalized != binaryName {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return fmt.Errorf("读取更新包主程序失败: %w", err)
		}
		dst, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
		if err != nil {
			_ = rc.Close()
			return fmt.Errorf("创建临时主程序文件失败: %w", err)
		}
		n, copyErr := io.Copy(dst, io.LimitReader(rc, maxBinarySize+1))
		_ = rc.Close()
		if copyErr != nil {
			_ = dst.Close()
			_ = os.Remove(dstPath)
			return fmt.Errorf("解压主程序失败: %w", copyErr)
		}
		if n <= 0 || n > maxBinarySize {
			_ = dst.Close()
			_ = os.Remove(dstPath)
			return fmt.Errorf("更新包内主程序大小异常")
		}
		if err := dst.Sync(); err != nil {
			_ = dst.Close()
			_ = os.Remove(dstPath)
			return err
		}
		if err := dst.Close(); err != nil {
			_ = os.Remove(dstPath)
			return err
		}
		return nil
	}
	return fmt.Errorf("更新包中未找到主程序 %s", binaryName)
}

// ReplaceExecutable 安全替换 targetExe（支持 Windows 运行中重命名 .old 替换与 Unix 原子 rename）。
func ReplaceExecutable(targetExe, newBinaryPath string) (string, error) {
	dir := filepath.Dir(targetExe)
	stagedSameDir := filepath.Join(dir, "."+filepath.Base(targetExe)+".new")
	_ = os.Remove(stagedSameDir)
	if err := copyFile(newBinaryPath, stagedSameDir, 0o755); err != nil {
		return "", fmt.Errorf("准备新版本程序文件失败: %w", err)
	}

	backupPath := targetExe + ".old"
	_ = os.Remove(backupPath)

	if runtime.GOOS == "windows" {
		if _, err := os.Stat(targetExe); err == nil {
			if err := os.Rename(targetExe, backupPath); err != nil {
				_ = os.Remove(stagedSameDir)
				return "", fmt.Errorf("重命名旧版程序失败: %w", err)
			}
		}
		if err := os.Rename(stagedSameDir, targetExe); err != nil {
			// 回滚旧版程序
			_ = os.Rename(backupPath, targetExe)
			_ = os.Remove(stagedSameDir)
			return "", fmt.Errorf("替换新版程序失败: %w", err)
		}
		return backupPath, nil
	}

	// Unix/Linux/macOS/BSD：先备份旧文件副本，再原子替换 inode。
	if _, err := os.Stat(targetExe); err == nil {
		_ = copyFile(targetExe, backupPath, 0o755)
	}
	if err := os.Rename(stagedSameDir, targetExe); err != nil {
		_ = os.Remove(stagedSameDir)
		return "", fmt.Errorf("替换新版程序失败: %w", err)
	}
	return backupPath, nil
}

// ResolveExecutablePath 解析当前可执行文件的真实路径。
// 在 Linux 上，若原二进制已被原子 rename 替换，/proc/self/exe 会带 " (deleted)" 后缀；
// 此处统一剥离该后缀后再解析符号链接，避免自重启时找不到新文件。
func ResolveExecutablePath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return normalizeExecutablePath(exe), nil
}

func normalizeExecutablePath(exe string) string {
	cleaned := strings.TrimSpace(exe)
	if cleaned == "" {
		return ""
	}
	if strings.HasSuffix(cleaned, " (deleted)") {
		cleaned = strings.TrimSuffix(cleaned, " (deleted)")
	}
	if resolved, evalErr := filepath.EvalSymlinks(cleaned); evalErr == nil && strings.TrimSpace(resolved) != "" {
		return resolved
	}
	return cleaned
}

// CanReplaceExecutable 检测当前进程是否具备替换目标可执行文件所在目录的写权限
// （例如 systemd ProtectSystem=strict 或只读安装目录会返回 false）。
func CanReplaceExecutable(targetExe string) bool {
	if strings.TrimSpace(targetExe) == "" {
		exe, err := ResolveExecutablePath()
		if err != nil || strings.TrimSpace(exe) == "" {
			return false
		}
		targetExe = exe
	}
	absExe, err := filepath.Abs(targetExe)
	if err != nil {
		return false
	}
	dir := filepath.Dir(absExe)
	probe, err := os.CreateTemp(dir, ".gbcserver-write-probe-*")
	if err != nil {
		return false
	}
	probePath := probe.Name()
	_ = probe.Close()
	_ = os.Remove(probePath)
	return true
}

// CleanupOldBinary 在新进程启动时静默清理上一次更新残留的 .old / .new 临时程序文件。
// 在 Windows 上旧进程退出释放文件句柄可能滞后几十到数百毫秒，因此首次删除失败后会在后台退避重试。
func CleanupOldBinary() {
	exe, err := ResolveExecutablePath()
	if err != nil || strings.TrimSpace(exe) == "" {
		return
	}
	_ = os.Remove(filepath.Join(filepath.Dir(exe), "."+filepath.Base(exe)+".new"))
	oldPath := exe + ".old"
	if err := os.Remove(oldPath); err == nil || errors.Is(err, os.ErrNotExist) {
		return
	}
	if runtime.GOOS == "windows" {
		go cleanupFileWithRetry(oldPath, []time.Duration{
			200 * time.Millisecond,
			500 * time.Millisecond,
			1 * time.Second,
			2 * time.Second,
			3 * time.Second,
			5 * time.Second,
		})
	}
}

func cleanupFileWithRetry(path string, delays []time.Duration) bool {
	if err := os.Remove(path); err == nil || errors.Is(err, os.ErrNotExist) {
		return true
	}
	for _, d := range delays {
		time.Sleep(d)
		if err := os.Remove(path); err == nil || errors.Is(err, os.ErrNotExist) {
			return true
		}
	}
	return false
}

// CleanupStagingDir 清理暂存目录中遗留的 .gbcserver-update-* 临时子目录，并在目录为空时移除暂存目录本身。
func CleanupStagingDir(stagingDir string) {
	trimmed := strings.TrimSpace(stagingDir)
	if trimmed == "" {
		return
	}
	entries, err := os.ReadDir(trimmed)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".gbcserver-update-") {
			_ = os.RemoveAll(filepath.Join(trimmed, entry.Name()))
		}
	}
	_ = os.Remove(trimmed)
}

func copyFile(srcPath, dstPath string, perm os.FileMode) error {
	src, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	if _, err := io.Copy(dst, src); err != nil {
		_ = dst.Close()
		_ = os.Remove(dstPath)
		return err
	}
	if err := dst.Sync(); err != nil {
		_ = dst.Close()
		_ = os.Remove(dstPath)
		return err
	}
	if err := dst.Close(); err != nil {
		_ = os.Remove(dstPath)
		return err
	}
	_ = os.Chmod(dstPath, perm)
	return nil
}
