package version

const (
	// Current 是当前 gbcserver-go 版本号（不带 v 前缀）。
	Current = "1.0.6"
	// GitHubRepo 是官方发布仓库（owner/repo），用于 GitHub 新版本检测。
	GitHubRepo = "zhenxun321/gbcserver-go"
)

// Tag 返回带 v 前缀的标准发布标签。
func Tag() string {
	return "v" + Current
}
