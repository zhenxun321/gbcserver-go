package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"gbcserver/source/internal/plugin"
	"gbcserver/source/internal/store"
)

func (s *Server) serverStore() store.ServerStore {
	return store.NewServerStore(s.DB, s.readDB())
}

type adminServerView struct {
	ServerID              string             `json:"serverId"`
	Name                  string             `json:"name"`
	Description           string             `json:"description"`
	Enabled               bool               `json:"enabled"`
	SortOrder             int                `json:"sortOrder"`
	IsDefault             bool               `json:"isDefault"`
	AllowedCIDRs          string             `json:"allowedCidrs"`
	CreatedAt             int64              `json:"createdAt"`
	UpdatedAt             int64              `json:"updatedAt"`
	TokenCount            int                `json:"tokenCount"`
	HasItemCatalog        bool               `json:"hasItemCatalog"`
	Node                  *plugin.NodeStatus `json:"node,omitempty"`
	PluginUpdateAvailable bool               `json:"pluginUpdateAvailable,omitempty"`
	TargetPluginVersion   string             `json:"targetPluginVersion,omitempty"`
}

func (s *Server) listAdminServerViews(ctx context.Context) ([]adminServerView, string, error) {
	st := s.serverStore()
	records, err := st.List(ctx, false)
	if err != nil {
		return nil, "", err
	}
	defaultID, err := st.DefaultServerID(ctx, s.Config.ServerID)
	if err != nil || defaultID == "" {
		defaultID = store.DefaultServerID
	}

	tokenCounts := make(map[string]int)
	if rows, qErr := s.readDB().QueryContext(ctx, `SELECT server_id, COUNT(*) FROM plugin_tokens WHERE revoked_at IS NULL GROUP BY server_id`); qErr == nil {
		for rows.Next() {
			var sid string
			var cnt int
			if rows.Scan(&sid, &cnt) == nil {
				tokenCounts[sid] = cnt
			}
		}
		rows.Close()
	}

	catalogSet := make(map[string]bool)
	if rows, qErr := s.readDB().QueryContext(ctx, `SELECT server_id FROM server_item_catalogs`); qErr == nil {
		for rows.Next() {
			var sid string
			if rows.Scan(&sid) == nil {
				catalogSet[sid] = true
			}
		}
		rows.Close()
	}

	nodeByID := make(map[string]plugin.NodeStatus)
	for _, n := range s.PluginNodes() {
		nodeByID[n.ServerID] = n
	}

	s.updateMu.Lock()
	cachedLatestPluginVer := s.updateStatus.LatestPluginVersion
	s.updateMu.Unlock()
	targetPluginVer := s.targetPluginVersion(cachedLatestPluginVer)

	views := make([]adminServerView, 0, len(records))
	for _, rec := range records {
		view := adminServerView{
			ServerID:            rec.ServerID,
			Name:                rec.Name,
			Description:         rec.Description,
			Enabled:             rec.Enabled,
			SortOrder:           rec.SortOrder,
			IsDefault:           rec.ServerID == defaultID,
			AllowedCIDRs:        rec.AllowedCIDRs,
			CreatedAt:           rec.CreatedAt,
			UpdatedAt:           rec.UpdatedAt,
			TokenCount:          tokenCounts[rec.ServerID],
			HasItemCatalog:      catalogSet[rec.ServerID],
			TargetPluginVersion: targetPluginVer,
		}
		if n, ok := nodeByID[rec.ServerID]; ok {
			copied := n
			view.Node = &copied
			if n.PluginVersion != "" && targetPluginVer != "" && CompareSemver(targetPluginVer, n.PluginVersion) > 0 {
				view.PluginUpdateAvailable = true
			}
		}
		views = append(views, view)
	}
	return views, defaultID, nil
}

func (s *Server) buildPluginPublicURL(r *http.Request, customHost string) string {
	publicPath := s.pluginPublicPath(r.Context())
	host := strings.TrimSpace(customHost)
	if host == "" {
		if configured, ok, err := s.configStore.Get(r.Context(), "httpsRedirectHost"); err == nil && ok && strings.TrimSpace(configured) != "" {
			host = strings.TrimSpace(configured)
		}
	}
	if host == "" && r != nil && strings.TrimSpace(r.Host) != "" {
		host = strings.TrimSpace(r.Host)
	}
	if host == "" {
		host = "your-domain.com"
	}
	if strings.HasPrefix(strings.ToLower(host), "https://") || strings.HasPrefix(strings.ToLower(host), "http://") {
		if parsed, err := url.Parse(host); err == nil && parsed.Host != "" {
			host = parsed.Host
		}
	}
	scheme := "https"
	if !s.pluginPublicRequireHTTPS(r.Context()) && r != nil && !s.isHTTPSRequest(r) {
		scheme = "http"
	}
	return fmt.Sprintf("%s://%s%s", scheme, host, publicPath)
}

func buildGBCPluginConfigSnippet(apiURL, token string) string {
	if strings.TrimSpace(token) == "" {
		token = "CHANGE_ME"
	}
	return fmt.Sprintf(`api-url: "%s"
plugin-token: "%s"
request-timeout-seconds: 3

modules:
  whitelist:
    enabled: true
    heartbeat-interval-seconds: 30
  coupon:
    enabled: true
    max-item-amount: 2304
`, strings.TrimSpace(apiURL), strings.TrimSpace(token))
}

func (s *Server) handleAdminServers(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.allowPOSTOrLegacy(w, r, http.MethodGet) {
		return
	}
	if _, ok := s.authenticateAdminRequest(w, r, adminScopeServers); !ok {
		return
	}

	writeList := func() {
		views, defaultID, err := s.listAdminServerViews(r.Context())
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "读取服务器节点列表失败"})
			return
		}
		lanListen, _ := s.pluginConfigValue(r, "whitelistListen", "127.0.0.1:18094")
		lanURL, _ := pluginDefaultURL(lanListen, plugin.ScopeAll)
		writeJSON(w, http.StatusOK, map[string]any{
			"success":         true,
			"servers":         views,
			"defaultServerId": defaultID,
			"publicPlugin": map[string]any{
				"enabled":      s.pluginPublicAccessEnabled(r.Context()),
				"path":         s.pluginPublicPath(r.Context()),
				"requireHttps": s.pluginPublicRequireHTTPS(r.Context()),
				"publicUrl":    s.buildPluginPublicURL(r, ""),
				"lanUrl":       lanURL,
			},
		})
	}

	if r.Method == http.MethodGet {
		writeList()
		return
	}

	rawBody, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 32*1024))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "请求格式无效"})
		return
	}
	trimmed := strings.TrimSpace(string(rawBody))
	if trimmed == "" || trimmed == "{}" {
		writeList()
		return
	}

	var input struct {
		Action       string  `json:"action"`
		ServerID     string  `json:"serverId"`
		Name         string  `json:"name"`
		Description  *string `json:"description"`
		Enabled      *bool   `json:"enabled"`
		SortOrder    *int    `json:"sortOrder"`
		IsDefault    *bool   `json:"isDefault"`
		SetDefault   *bool   `json:"setDefault"`
		AllowedCIDRs *string `json:"allowedCidrs"`
		Transport    string  `json:"transport"`
		APIHost      string  `json:"apiHost"`
		Token        string  `json:"token"`
	}
	if err := json.Unmarshal([]byte(trimmed), &input); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "请求格式无效"})
		return
	}

	effectiveDefault := input.IsDefault
	if effectiveDefault == nil {
		effectiveDefault = input.SetDefault
	}

	action := strings.ToLower(strings.TrimSpace(input.Action))
	if action == "list" || (action == "" && strings.TrimSpace(input.ServerID) == "") {
		writeList()
		return
	}

	st := s.serverStore()
	switch action {
	case "", "create":
		serverID, err := store.ValidateServerID(input.ServerID)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": err.Error()})
			return
		}
		normalizedCIDRs := ""
		if input.AllowedCIDRs != nil && strings.TrimSpace(*input.AllowedCIDRs) != "" {
			prefixes, cidrErr := ParseCIDRList(*input.AllowedCIDRs)
			if cidrErr != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "allowedCidrs 无效: " + cidrErr.Error()})
				return
			}
			normalizedCIDRs = formatCIDRList(prefixes)
		}
		description := ""
		if input.Description != nil {
			description = strings.TrimSpace(*input.Description)
		}
		enabled := true
		if input.Enabled != nil {
			enabled = *input.Enabled
		}
		sortOrder := 0
		if input.SortOrder != nil {
			sortOrder = *input.SortOrder
		}
		isDefault := false
		if effectiveDefault != nil {
			isDefault = *effectiveDefault
		}
		newServer := store.ServerRecord{
			ServerID:     serverID,
			Name:         strings.TrimSpace(input.Name),
			Description:  description,
			Enabled:      enabled,
			SortOrder:    sortOrder,
			AllowedCIDRs: normalizedCIDRs,
		}
		var created store.ServerRecord
		if isDefault {
			created, err = st.CreateAndSetDefault(r.Context(), newServer)
		} else {
			created, err = st.Create(r.Context(), newServer)
		}
		if err != nil {
			status := http.StatusBadRequest
			if !errors.Is(err, store.ErrServerAlreadyExists) && !errors.Is(err, store.ErrInvalidServerID) && !errors.Is(err, store.ErrInvalidServerName) {
				status = http.StatusInternalServerError
			}
			writeJSON(w, status, map[string]any{"success": false, "message": err.Error()})
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"success": true, "message": "服务器节点创建成功", "server": created})
		return

	case "update":
		s.handleAdminServerUpdate(w, r, input.ServerID, input.Name, input.Description, input.Enabled, input.SortOrder, effectiveDefault, input.AllowedCIDRs)
		return

	case "delete":
		s.handleAdminServerDelete(w, r, input.ServerID)
		return

	case "configsnippet", "config-snippet":
		serverID, err := store.ValidateServerID(input.ServerID)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": err.Error()})
			return
		}
		if _, exists, err := st.Get(r.Context(), serverID); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "读取服务器节点失败"})
			return
		} else if !exists {
			writeJSON(w, http.StatusNotFound, map[string]any{"success": false, "message": "服务器节点不存在"})
			return
		}
		transport := strings.ToLower(strings.TrimSpace(input.Transport))
		var apiURL string
		if transport == "public" || (transport == "" && s.pluginPublicAccessEnabled(r.Context())) {
			apiURL = s.buildPluginPublicURL(r, input.APIHost)
			transport = "public"
		} else {
			lanListen, _ := s.pluginConfigValue(r, "whitelistListen", "127.0.0.1:18094")
			if strings.TrimSpace(input.APIHost) != "" {
				apiURL, err = pluginURLForHost(lanListen, plugin.ScopeAll, input.APIHost)
			} else {
				apiURL, err = pluginDefaultURL(lanListen, plugin.ScopeAll)
			}
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": err.Error()})
				return
			}
			transport = "lan"
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"success":   true,
			"serverId":  serverID,
			"transport": transport,
			"apiUrl":    apiURL,
			"snippet":   buildGBCPluginConfigSnippet(apiURL, input.Token),
		})
		return

	default:
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "不支持的节点操作"})
	}
}

func (s *Server) handleAdminServerItem(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.allowPOSTOrLegacy(w, r, http.MethodGet, http.MethodPut, http.MethodDelete) {
		return
	}
	if _, ok := s.authenticateAdminRequest(w, r, adminScopeServers); !ok {
		return
	}
	serverID := strings.TrimPrefix(r.URL.Path, "/api/admin/servers/")
	if serverID == "" || strings.Contains(serverID, "/") {
		http.NotFound(w, r)
		return
	}
	if r.Method == http.MethodGet {
		rec, exists, err := s.serverStore().Get(r.Context(), serverID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "读取服务器节点失败"})
			return
		}
		if !exists {
			writeJSON(w, http.StatusNotFound, map[string]any{"success": false, "message": "服务器节点不存在"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "server": rec})
		return
	}
	if r.Method == http.MethodDelete {
		s.handleAdminServerDelete(w, r, serverID)
		return
	}
	rawBody, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 32*1024))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "请求格式无效"})
		return
	}
	var input struct {
		Action       string  `json:"action"`
		Name         string  `json:"name"`
		Description  *string `json:"description"`
		Enabled      *bool   `json:"enabled"`
		SortOrder    *int    `json:"sortOrder"`
		IsDefault    *bool   `json:"isDefault"`
		SetDefault   *bool   `json:"setDefault"`
		AllowedCIDRs *string `json:"allowedCidrs"`
	}
	if strings.TrimSpace(string(rawBody)) != "" {
		if err := json.Unmarshal(rawBody, &input); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "请求格式无效"})
			return
		}
	}
	if strings.EqualFold(strings.TrimSpace(input.Action), "delete") {
		s.handleAdminServerDelete(w, r, serverID)
		return
	}
	effectiveDefault := input.IsDefault
	if effectiveDefault == nil {
		effectiveDefault = input.SetDefault
	}
	s.handleAdminServerUpdate(w, r, serverID, input.Name, input.Description, input.Enabled, input.SortOrder, effectiveDefault, input.AllowedCIDRs)
}

func (s *Server) handleAdminServerUpdate(w http.ResponseWriter, r *http.Request, rawServerID, name string, description *string, enabled *bool, sortOrder *int, isDefault *bool, allowedCIDRs *string) {
	serverID, err := store.ValidateServerID(rawServerID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": err.Error()})
		return
	}
	st := s.serverStore()
	existing, exists, err := st.Get(r.Context(), serverID)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "读取服务器节点失败"})
		return
	}
	if !exists {
		writeJSON(w, http.StatusNotFound, map[string]any{"success": false, "message": "服务器节点不存在"})
		return
	}
	if strings.TrimSpace(name) != "" {
		existing.Name = strings.TrimSpace(name)
	}
	if description != nil {
		existing.Description = strings.TrimSpace(*description)
	}
	if enabled != nil {
		existing.Enabled = *enabled
	}
	if sortOrder != nil {
		existing.SortOrder = *sortOrder
	}
	if allowedCIDRs != nil {
		if strings.TrimSpace(*allowedCIDRs) == "" {
			existing.AllowedCIDRs = ""
		} else {
			prefixes, cidrErr := ParseCIDRList(*allowedCIDRs)
			if cidrErr != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "allowedCidrs 无效: " + cidrErr.Error()})
				return
			}
			existing.AllowedCIDRs = formatCIDRList(prefixes)
		}
	}
	var updated store.ServerRecord
	if isDefault != nil && *isDefault {
		updated, err = st.UpdateAndSetDefault(r.Context(), existing)
	} else {
		updated, err = st.Update(r.Context(), existing)
	}
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, store.ErrInvalidServerID) || errors.Is(err, store.ErrInvalidServerName) || errors.Is(err, store.ErrServerNotFound) {
			status = http.StatusBadRequest
		}
		writeJSON(w, status, map[string]any{"success": false, "message": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "message": "服务器节点已更新", "server": updated})
}

func (s *Server) handleAdminServerDelete(w http.ResponseWriter, r *http.Request, rawServerID string) {
	serverID, err := store.ValidateServerID(rawServerID)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": err.Error()})
		return
	}
	if err := s.serverStore().Delete(r.Context(), serverID); err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, store.ErrServerNotFound) {
			status = http.StatusNotFound
		} else if !errors.Is(err, store.ErrCannotDeleteLastServer) {
			status = http.StatusInternalServerError
		}
		writeJSON(w, status, map[string]any{"success": false, "message": err.Error()})
		return
	}
	if s.pluginNodes != nil {
		s.pluginNodes.Remove(serverID)
	}
	if s.status != nil {
		s.status.InvalidateTargetCache()
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "message": "服务器节点已删除", "serverId": serverID})
}
