package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"gbcserver/source/internal/plugin"
	"gbcserver/source/internal/store"
)

func (s *Server) handleAdminPluginTokens(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.allowPOSTOrLegacy(w, r, http.MethodGet) {
		return
	}
	if _, ok := s.adminSessions.Get(r.Header.Get("X-Admin-Session")); !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"success": false, "message": "管理员会话无效"})
		return
	}

	tokens := plugin.NewTokenStore(s.DB)
	writeTokenList := func() {
		items, err := tokens.List(r.Context())
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "读取插件令牌失败"})
			return
		}
		serverID, err := s.pluginServerID(r)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "读取插件服务 ID 失败"})
			return
		}
		whitelistListen, err := s.pluginConfigValue(r, "whitelistListen", "127.0.0.1:18094")
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "读取插件监听地址失败"})
			return
		}
		whitelistURL, err := pluginDefaultURL(whitelistListen, plugin.ScopeAll)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "插件监听地址无效"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"success": true, "serverID": serverID, "tokens": items,
			"whitelistURL": whitelistURL, "couponURL": whitelistURL,
			"publicPluginEnabled": s.pluginPublicAccessEnabled(r.Context()),
			"publicPluginURL":     s.buildPluginPublicURL(r, ""),
			"pluginListeners":     s.pluginStatuses(),
			"pluginNodes":         s.PluginNodes(),
		})
	}
	if r.Method == http.MethodGet {
		writeTokenList()
		return
	}

	rawBody, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16*1024))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "请求格式无效"})
		return
	}
	trimmedBody := strings.TrimSpace(string(rawBody))
	if trimmedBody == "" || trimmedBody == "{}" {
		writeTokenList()
		return
	}
	var input struct {
		Action    string `json:"action"`
		Scope     string `json:"scope"`
		ServerID  string `json:"serverId"`
		Transport string `json:"transport"`
		APIHost   string `json:"apiHost"`
		ExpiresAt string `json:"expiresAt"`
		TokenID   string `json:"tokenId"`
	}
	if err := json.Unmarshal([]byte(trimmedBody), &input); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "请求格式无效"})
		return
	}
	action := strings.ToLower(strings.TrimSpace(input.Action))
	if action == "list" || (action == "" && strings.TrimSpace(input.Scope) == "" && strings.TrimSpace(input.TokenID) == "") {
		writeTokenList()
		return
	}
	if action == "revoke" {
		tokenID := strings.TrimSpace(input.TokenID)
		if tokenID == "" || strings.Contains(tokenID, "/") {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "令牌 ID 无效"})
			return
		}
		if err := tokens.Revoke(r.Context(), tokenID); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "撤销插件令牌失败"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "token_id": tokenID})
		return
	}
	scope := plugin.Scope(strings.TrimSpace(input.Scope))
	if scope != plugin.ScopeWhitelist && scope != plugin.ScopeCouponRedeem && scope != plugin.ScopeAll {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "令牌权限无效"})
		return
	}
	serverID := strings.TrimSpace(input.ServerID)
	if serverID != "" {
		validatedID, vErr := store.ValidateServerID(serverID)
		if vErr != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": vErr.Error()})
			return
		}
		if _, exists, getErr := s.serverStore().Get(r.Context(), validatedID); getErr != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "校验服务器节点失败"})
			return
		} else if !exists {
			writeJSON(w, http.StatusNotFound, map[string]any{"success": false, "message": "目标服务器节点不存在"})
			return
		}
		serverID = validatedID
	} else {
		serverID, err = s.pluginServerID(r)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "读取插件服务 ID 失败"})
			return
		}
	}
	// 自 v1.0.9 起统一使用主插件端口（默认 18094）供 GBCPlugin 接入，不再指向 18095。
	listen, err := s.pluginConfigValue(r, "whitelistListen", "127.0.0.1:18094")
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "读取插件监听地址失败"})
		return
	}
	var apiURL string
	publicURL := s.buildPluginPublicURL(r, input.APIHost)
	if strings.EqualFold(strings.TrimSpace(input.Transport), "public") {
		apiURL = publicURL
	} else {
		apiURL, err = pluginURLForHost(listen, scope, input.APIHost)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": err.Error()})
			return
		}
	}
	var expiresAt *time.Time
	if strings.TrimSpace(input.ExpiresAt) != "" {
		parsed, err := time.Parse(time.RFC3339, strings.TrimSpace(input.ExpiresAt))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "过期时间格式无效"})
			return
		}
		expiresAt = &parsed
		if !expiresAt.After(time.Now()) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "过期时间必须晚于当前时间"})
			return
		}
	}
	issued, err := tokens.Issue(r.Context(), serverID, scope, expiresAt)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "签发插件令牌失败"})
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"success":   true,
		"apiURL":    apiURL,
		"publicURL": publicURL,
		"serverId":  serverID,
		"token":     issued,
	})
}

func (s *Server) handleAdminPluginToken(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.allowPOSTOrLegacy(w, r, http.MethodDelete) {
		return
	}
	if _, ok := s.adminSessions.Get(r.Header.Get("X-Admin-Session")); !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"success": false, "message": "管理员会话无效"})
		return
	}
	tokenID := strings.TrimPrefix(r.URL.Path, "/api/admin/plugin-tokens/")
	if tokenID == "" || strings.Contains(tokenID, "/") {
		http.NotFound(w, r)
		return
	}
	if err := plugin.NewTokenStore(s.DB).Revoke(r.Context(), tokenID); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "撤销插件令牌失败"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "token_id": tokenID})
}

func (s *Server) pluginServerID(r *http.Request) (string, error) {
	serverID, exists, err := s.configStore.Get(r.Context(), "serverID")
	if err != nil {
		return "", err
	}
	if !exists || strings.TrimSpace(serverID) == "" {
		serverID = strings.TrimSpace(s.Config.ServerID)
	}
	if serverID == "" {
		serverID = "default"
	}
	return serverID, nil
}

func (s *Server) pluginConfigValue(r *http.Request, key, fallback string) (string, error) {
	value, exists, err := s.configStore.Get(r.Context(), key)
	if err != nil {
		return "", err
	}
	if !exists || strings.TrimSpace(value) == "" {
		return fallback, nil
	}
	return strings.TrimSpace(value), nil
}

func pluginDefaultURL(listen string, scope plugin.Scope) (string, error) {
	host, _, err := net.SplitHostPort(strings.TrimSpace(listen))
	if err != nil {
		return "", err
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	return pluginURLForHost(listen, scope, host)
}

func pluginURLForHost(listen string, scope plugin.Scope, host string) (string, error) {
	_, port, err := net.SplitHostPort(strings.TrimSpace(listen))
	if err != nil {
		return "", err
	}
	ip := net.ParseIP(strings.Trim(strings.TrimSpace(host), "[]"))
	if ip == nil || (!ip.IsLoopback() && !ip.IsPrivate() && !ip.IsLinkLocalUnicast()) {
		return "", errors.New("API 主机必须是 loopback、RFC1918、IPv6 ULA 或 link-local 私网 IP")
	}
	return "http://" + net.JoinHostPort(ip.String(), port), nil
}
