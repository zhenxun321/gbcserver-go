package httpapi

import (
	"context"
	"errors"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"gbcserver/source/internal/plugin"
)

const defaultPluginPublicPath = "/plugin-api"

var reservedPluginPublicPrefixes = []string{
	"/api",
	"/avatars",
	"/healthz",
	"/ports",
	"/login.html",
	"/ping.html",
	"/index.html",
	"/assets",
}

// normalizePluginPublicPath 规范化并校验公网插件统一入口路径。
func normalizePluginPublicPath(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("pluginPublicPath 不能为空")
	}
	if strings.ContainsAny(trimmed, " ?#\\") || strings.Contains(trimmed, "..") {
		return "", errors.New("公网插件入口路径不能包含空格、?、#、\\ 或 ..")
	}
	cleaned := path.Clean("/" + trimmed)
	if cleaned == "/" {
		return "", errors.New("公网插件入口必须是非根路径")
	}
	for _, reserved := range reservedPluginPublicPrefixes {
		if cleaned == reserved || strings.HasPrefix(cleaned, reserved+"/") {
			return "", errors.New("公网插件入口路径不能与系统保留路径冲突")
		}
	}
	return cleaned, nil
}

func (s *Server) initPublicPluginHandler() {
	if s.pluginNodes == nil {
		if s.Config.PluginNodeTracker != nil {
			s.pluginNodes = s.Config.PluginNodeTracker
		} else {
			s.pluginNodes = plugin.NewNodeTracker()
		}
	}
	throttle := plugin.NewAuthFailureThrottle(func() plugin.AuthFailurePolicy {
		return s.pluginAuthFailurePolicy(context.Background())
	})
	tokens := plugin.NewTokenStore(s.DB)
	tokens.ReadDB = s.readDB()
	s.publicPluginHandler = &plugin.Handler{
		Tokens:           tokens,
		Whitelist:        s.plugins,
		Coupons:          s.plugins,
		Items:            s.plugins,
		ServerValidator:  plugin.NewSQLiteServerValidator(s.DB, s.readDB()),
		PublicMode:       true,
		RequireHTTPS:     true,
		RequireHTTPSFunc: s.pluginPublicRequireHTTPS,
		ClientIPFunc:     s.clientIP,
		IsHTTPSFunc:      s.isHTTPSRequest,
		AuthThrottle:     throttle,
		OnMCActivity: func(activity plugin.MCActivity) {
			activity.Transport = "public"
			if s.pluginNodes != nil {
				s.pluginNodes.Record(activity)
			}
		},
		OnItemCatalogSynced: func(string, int) {
			s.InvalidateMinecraftItemsCache()
		},
	}
}

// PluginNodes 返回当前内存追踪的多服插件节点连接状态快照（包含内网与公网入口）。
func (s *Server) PluginNodes() []plugin.NodeStatus {
	if s.pluginNodes == nil {
		return nil
	}
	return s.pluginNodes.Snapshot(time.Now())
}

func (s *Server) pluginPublicAccessEnabled(ctx context.Context) bool {
	if s.configStore.DB == nil {
		return false
	}
	raw, exists, err := s.configStore.Get(ctx, "pluginPublicAccessEnabled")
	if err != nil || !exists {
		return false
	}
	parsed, err := strconv.ParseBool(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	return parsed
}

func (s *Server) pluginPublicPath(ctx context.Context) string {
	if s.configStore.DB == nil {
		return defaultPluginPublicPath
	}
	raw, exists, err := s.configStore.Get(ctx, "pluginPublicPath")
	if err != nil || !exists || strings.TrimSpace(raw) == "" {
		return defaultPluginPublicPath
	}
	normalized, err := normalizePluginPublicPath(raw)
	if err != nil {
		return defaultPluginPublicPath
	}
	return normalized
}

func (s *Server) pluginPublicRequireHTTPS(ctx context.Context) bool {
	if s.configStore.DB == nil {
		return true
	}
	raw, exists, err := s.configStore.Get(ctx, "pluginPublicRequireHTTPS")
	if err != nil || !exists || strings.TrimSpace(raw) == "" {
		return true
	}
	parsed, err := strconv.ParseBool(strings.TrimSpace(raw))
	if err != nil {
		return true
	}
	return parsed
}

func (s *Server) pluginAuthFailurePolicy(ctx context.Context) plugin.AuthFailurePolicy {
	policy := plugin.AuthFailurePolicy{
		MaxFailures:  15,
		Window:       10 * time.Minute,
		LockDuration: 15 * time.Minute,
	}
	if s.configStore.DB == nil {
		return policy
	}
	if raw, ok, err := s.configStore.Get(ctx, "pluginAuthMaxFailures"); err == nil && ok {
		if v, convErr := strconv.Atoi(strings.TrimSpace(raw)); convErr == nil && v >= 1 && v <= 200 {
			policy.MaxFailures = v
		}
	}
	if raw, ok, err := s.configStore.Get(ctx, "pluginAuthFailureWindowSec"); err == nil && ok {
		if v, convErr := strconv.Atoi(strings.TrimSpace(raw)); convErr == nil && v >= 30 && v <= 86400 {
			policy.Window = time.Duration(v) * time.Second
		}
	}
	if raw, ok, err := s.configStore.Get(ctx, "pluginAuthLockSec"); err == nil && ok {
		if v, convErr := strconv.Atoi(strings.TrimSpace(raw)); convErr == nil && v >= 30 && v <= 86400 {
			policy.LockDuration = time.Duration(v) * time.Second
		}
	}
	return policy
}

// publicPluginMiddleware 拦截配置启用后的公网插件统一入口，并转发至 plugin.Handler。
// 该中间件位于 ipAccessControlMiddleware 之后、Web rateLimitMiddleware 之前，
// 既复用全局 IP 黑白名单、安全头与访问日志，又使用插件专属防爆破限流而不受 Web 登录速率桶干扰。
func (s *Server) publicPluginMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.publicPluginHandler == nil || !s.pluginPublicAccessEnabled(r.Context()) {
			next.ServeHTTP(w, r)
			return
		}
		prefix := s.pluginPublicPath(r.Context())
		if r.URL.Path != prefix && !strings.HasPrefix(r.URL.Path, prefix+"/") {
			next.ServeHTTP(w, r)
			return
		}
		query := r.URL.Query()
		if query.Has("token") || query.Has("session") {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"success": false,
				"error":   "query_auth_forbidden",
				"message": "公网插件入口禁止通过 URL 查询参数传递认证令牌",
			})
			return
		}
		trimmedPath := strings.TrimPrefix(r.URL.Path, prefix)
		if trimmedPath == "" {
			trimmedPath = "/"
		}
		cloned := r.Clone(r.Context())
		urlCopy := *r.URL
		urlCopy.Path = trimmedPath
		urlCopy.RawPath = ""
		cloned.URL = &urlCopy
		s.publicPluginHandler.ServeHTTP(w, cloned)
	})
}
