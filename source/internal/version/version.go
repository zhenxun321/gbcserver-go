package version

const (
	// Current 是当前 gbcserver-go 版本号（不带 v 前缀）。
	Current = "1.2.7"
	// BundledPluginVersion 是与当前服务端配套发布的统一插件 GBCPlugin 版本号（不带 v 前缀）。
	BundledPluginVersion = "1.1.2"
	// GitHubRepo 是官方发布仓库（owner/repo），用于 GitHub 新版本检测。
	GitHubRepo = "zhenxun321/gbcserver-go"
)

// Tag 返回带 v 前缀的标准发布标签。
func Tag() string {
	return "v" + Current
}
