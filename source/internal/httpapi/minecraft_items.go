package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"gbcserver/source/internal/store"
	"gbcserver/source/internal/updater"
)

const (
	configKeyMinecraftItemsCatalog = "minecraftItemsCatalog"
	configKeyMinecraftCustomItems  = "minecraftCustomItems"
	defaultPrismarineDataBaseURL   = "https://raw.githubusercontent.com/PrismarineJS/minecraft-data/master/data"
	maxMinecraftItemsCount         = 20000
	maxMinecraftItemsFetchBytes    = 10 << 20
)

var minecraftItemIDPattern = regexp.MustCompile(`^[a-z0-9_.-]+(?::[a-z0-9_.-]+)?$`)

type storedMinecraftItemCatalog struct {
	Items        []string `json:"items"`
	Source       string   `json:"source"`
	SourceDetail string   `json:"sourceDetail"`
	ServerID     string   `json:"serverId,omitempty"`
	UpdatedAt    string   `json:"updatedAt"`
}

type shopItemHint struct {
	ItemID string `json:"itemId"`
	Name   string `json:"name"`
}

type minecraftItemsMeta struct {
	Source       string `json:"source"`
	SourceDetail string `json:"sourceDetail"`
	ServerID     string `json:"serverId,omitempty"`
	Fallback     bool   `json:"fallback,omitempty"`
	UpdatedAt    string `json:"updatedAt"`
	Count        int    `json:"count"`
	CustomCount  int    `json:"customCount"`
}

func normalizeMinecraftItemID(value string) string {
	cleaned := strings.ToLower(strings.TrimSpace(value))
	if cleaned == "" {
		return ""
	}
	cleaned = strings.Join(strings.Fields(cleaned), "_")
	if strings.Count(cleaned, ":") > 1 || !minecraftItemIDPattern.MatchString(cleaned) {
		return ""
	}
	if !strings.Contains(cleaned, ":") {
		return "minecraft:" + cleaned
	}
	return cleaned
}

func normalizeMinecraftItemList(rawItems []string) []string {
	seen := make(map[string]struct{}, len(rawItems))
	result := make([]string, 0, len(rawItems))
	for _, raw := range rawItems {
		id := normalizeMinecraftItemID(raw)
		if id == "" {
			continue
		}
		if _, exists := seen[id]; exists {
			continue
		}
		seen[id] = struct{}{}
		result = append(result, id)
	}
	sort.Strings(result)
	return result
}

func (s *Server) loadBuiltinMinecraftItems() []string {
	var raw []byte
	var err error
	if s.staticDir != "" {
		raw, err = os.ReadFile(filepath.Join(s.staticDir, "minecraft-items.json"))
	}
	if (err != nil || len(raw) == 0) && s.staticFS != nil {
		raw, err = fs.ReadFile(s.staticFS, "minecraft-items.json")
	}
	if err != nil || len(raw) == 0 {
		return nil
	}
	var items []string
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil
	}
	return normalizeMinecraftItemList(items)
}

// InvalidateMinecraftItemsCache 供插件上报物品库后立即清空 HTTP 侧内存缓存。
func (s *Server) InvalidateMinecraftItemsCache() {
	s.invalidateMinecraftItemsCache()
}

func (s *Server) invalidateMinecraftItemsCache() {
	s.minecraftItemsMu.Lock()
	s.minecraftItemsJSON = nil
	s.minecraftItemsExpiresAt = time.Time{}
	s.minecraftItemsMu.Unlock()
}

func (s *Server) cachedMinecraftItemsJSON(ctx context.Context) ([]byte, error) {
	now := time.Now()
	s.minecraftItemsMu.RLock()
	if len(s.minecraftItemsJSON) > 0 && now.Before(s.minecraftItemsExpiresAt) {
		cached := s.minecraftItemsJSON
		s.minecraftItemsMu.RUnlock()
		return cached, nil
	}
	s.minecraftItemsMu.RUnlock()

	payload := s.buildMinecraftItemsPayload(ctx)
	encoded, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	s.minecraftItemsMu.Lock()
	s.minecraftItemsJSON = encoded
	s.minecraftItemsExpiresAt = time.Now().Add(15 * time.Second)
	s.minecraftItemsMu.Unlock()
	return encoded, nil
}

func (s *Server) loadStoredMinecraftCatalog(ctx context.Context) (storedMinecraftItemCatalog, bool) {
	raw, exists, err := s.configStore.Get(ctx, configKeyMinecraftItemsCatalog)
	if err != nil || !exists || strings.TrimSpace(raw) == "" {
		return storedMinecraftItemCatalog{}, false
	}
	var catalog storedMinecraftItemCatalog
	if err := json.Unmarshal([]byte(raw), &catalog); err != nil || len(catalog.Items) == 0 {
		return storedMinecraftItemCatalog{}, false
	}
	return catalog, true
}

func (s *Server) loadCustomMinecraftItems(ctx context.Context) []string {
	raw, exists, err := s.configStore.Get(ctx, configKeyMinecraftCustomItems)
	if err != nil || !exists || strings.TrimSpace(raw) == "" {
		return nil
	}
	var items []string
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		return nil
	}
	return normalizeMinecraftItemList(items)
}

func (s *Server) loadServerMinecraftCatalog(ctx context.Context, serverID string) (storedMinecraftItemCatalog, bool) {
	serverID = strings.TrimSpace(serverID)
	if serverID == "" || s.DB == nil {
		return storedMinecraftItemCatalog{}, false
	}
	rec, exists, err := s.serverStore().GetItemCatalog(ctx, serverID)
	if err != nil || !exists || len(rec.Items) == 0 {
		return storedMinecraftItemCatalog{}, false
	}
	updatedAt := ""
	if rec.UpdatedAt > 0 {
		updatedAt = time.UnixMilli(rec.UpdatedAt).UTC().Format(time.RFC3339)
	}
	return storedMinecraftItemCatalog{
		Items:        rec.Items,
		Source:       rec.Source,
		SourceDetail: rec.SourceDetail,
		ServerID:     rec.ServerID,
		UpdatedAt:    updatedAt,
	}, true
}

func (s *Server) buildMinecraftItemsPayload(ctx context.Context) map[string]any {
	return s.buildMinecraftItemsPayloadForServer(ctx, "")
}

func (s *Server) buildMinecraftItemsPayloadForServer(ctx context.Context, serverID string) map[string]any {
	serverID = strings.TrimSpace(serverID)
	var catalog storedMinecraftItemCatalog
	var hasSynced bool
	fallback := false
	if serverID != "" {
		if serverCat, ok := s.loadServerMinecraftCatalog(ctx, serverID); ok {
			catalog = serverCat
			hasSynced = true
		} else {
			fallback = true
			catalog, hasSynced = s.loadStoredMinecraftCatalog(ctx)
		}
	} else {
		catalog, hasSynced = s.loadStoredMinecraftCatalog(ctx)
	}
	var baseItems []string
	meta := minecraftItemsMeta{
		Source:       "builtin",
		SourceDetail: "内置静态列表",
		ServerID:     serverID,
		Fallback:     fallback,
	}
	if hasSynced {
		baseItems = catalog.Items
		meta.Source = catalog.Source
		if meta.Source == "" {
			meta.Source = "synced"
		}
		meta.SourceDetail = catalog.SourceDetail
		meta.UpdatedAt = catalog.UpdatedAt
	} else {
		baseItems = s.loadBuiltinMinecraftItems()
	}

	customItems := s.loadCustomMinecraftItems(ctx)

	seen := make(map[string]struct{}, len(baseItems)+len(customItems)+32)
	merged := make([]string, 0, len(baseItems)+len(customItems)+32)
	addNormalized := func(id string) {
		if id == "" {
			return
		}
		if _, ok := seen[id]; ok {
			return
		}
		seen[id] = struct{}{}
		merged = append(merged, id)
	}
	addItem := func(raw string) {
		addNormalized(normalizeMinecraftItemID(raw))
	}
	if hasSynced {
		for _, raw := range baseItems {
			addItem(raw)
		}
	} else {
		for _, id := range baseItems {
			addNormalized(id)
		}
	}
	for _, id := range customItems {
		addNormalized(id)
	}

	// 聚合商城与兑换码中已使用的物品 ID，并带回商城中文名作为搜索提示。
	shopHints := make([]shopItemHint, 0)
	hintSeen := make(map[string]struct{})
	if s.readDB() != nil {
		if rows, err := s.readDB().QueryContext(ctx, "SELECT item_id, name FROM shop_items ORDER BY created_at DESC"); err == nil {
			defer rows.Close()
			for rows.Next() {
				var rawID, name string
				if err := rows.Scan(&rawID, &name); err != nil {
					continue
				}
				id := normalizeMinecraftItemID(rawID)
				if id == "" {
					continue
				}
				addItem(id)
				name = strings.TrimSpace(name)
				hintKey := id + "|" + name
				if name != "" {
					if _, dup := hintSeen[hintKey]; !dup {
						hintSeen[hintKey] = struct{}{}
						shopHints = append(shopHints, shopItemHint{ItemID: id, Name: name})
					}
				}
			}
		}
		if rows, err := s.readDB().QueryContext(ctx, "SELECT DISTINCT item_id FROM coupon_items"); err == nil {
			defer rows.Close()
			for rows.Next() {
				var rawID string
				if err := rows.Scan(&rawID); err != nil {
					continue
				}
				addItem(rawID)
			}
		}
	}

	sort.Strings(merged)
	if customItems == nil {
		customItems = []string{}
	}
	meta.Count = len(merged)
	meta.CustomCount = len(customItems)
	return map[string]any{
		"success":     true,
		"items":       merged,
		"customItems": customItems,
		"shopItems":   shopHints,
		"meta":        meta,
	}
}

func (s *Server) handleAdminMinecraftItems(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"success": false, "message": "仅支持 GET 请求"})
		return
	}
	if _, ok := s.authenticateAdminRequest(w, r, adminScopeShop); !ok {
		return
	}
	serverID := strings.TrimSpace(r.URL.Query().Get("serverId"))
	if serverID != "" {
		validatedID, err := store.ValidateServerID(serverID)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, s.buildMinecraftItemsPayloadForServer(r.Context(), validatedID))
		return
	}
	payload, err := s.cachedMinecraftItemsJSON(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "生成物品库失败"})
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(payload)
}

func (s *Server) handleAdminMinecraftItemsSync(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"success": false, "message": "仅支持 POST 请求"})
		return
	}
	if _, ok := s.authenticateAdminRequest(w, r, adminScopeShop); !ok {
		return
	}
	var req struct {
		ServerID     string   `json:"serverId"`
		Items        []string `json:"items"`
		SourceDetail string   `json:"sourceDetail"`
	}
	if r.Body != nil {
		limited := http.MaxBytesReader(w, r.Body, 2<<20)
		if err := json.NewDecoder(limited).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "请求格式无效"})
			return
		}
	}

	var catalog storedMinecraftItemCatalog
	if len(req.Items) > 0 {
		if len(req.Items) > maxMinecraftItemsCount {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "物品数量超出上限"})
			return
		}
		normalized := normalizeMinecraftItemList(req.Items)
		if len(normalized) == 0 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "未找到有效的 MC 物品 ID"})
			return
		}
		detail := strings.TrimSpace(req.SourceDetail)
		if detail == "" {
			detail = "手动导入"
		}
		catalog = storedMinecraftItemCatalog{
			Items:        normalized,
			Source:       "manual",
			SourceDetail: detail,
			UpdatedAt:    time.Now().UTC().Format(time.RFC3339),
		}
	} else {
		syncCtx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
		defer cancel()
		items, versionLabel, err := s.fetchOnlineMinecraftItems(syncCtx)
		if err != nil {
			log.Printf("[ITEMS] online minecraft items sync failed: %v", err)
			writeJSON(w, http.StatusBadGateway, map[string]any{
				"success": false,
				"message": "在线同步物品库失败（若服务器无法访问 GitHub，可通过 GBCPlugin 自动同步或手动添加自定义物品 ID）",
			})
			return
		}
		catalog = storedMinecraftItemCatalog{
			Items:        items,
			Source:       "online",
			SourceDetail: "Minecraft " + versionLabel,
			UpdatedAt:    time.Now().UTC().Format(time.RFC3339),
		}
	}

	targetServerID := strings.TrimSpace(req.ServerID)
	if targetServerID != "" {
		validatedID, vErr := store.ValidateServerID(targetServerID)
		if vErr != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": vErr.Error()})
			return
		}
		targetServerID = validatedID
		catalog.ServerID = targetServerID
		if err := s.serverStore().UpsertItemCatalog(r.Context(), store.ServerItemCatalog{
			ServerID:     targetServerID,
			Items:        catalog.Items,
			Source:       catalog.Source,
			SourceDetail: catalog.SourceDetail,
			UpdatedAt:    time.Now().UnixMilli(),
		}); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "保存子服物品库失败"})
			return
		}
		defaultID, _ := s.serverStore().DefaultServerID(r.Context(), s.Config.ServerID)
		if defaultID == "" || targetServerID == defaultID {
			if encoded, mErr := json.Marshal(catalog); mErr == nil {
				_ = s.configStore.Set(r.Context(), configKeyMinecraftItemsCatalog, string(encoded))
			}
		}
		s.invalidateMinecraftItemsCache()
		payload := s.buildMinecraftItemsPayloadForServer(r.Context(), targetServerID)
		payload["message"] = fmt.Sprintf("子服 %s 物品库已同步，共 %d 项", targetServerID, len(catalog.Items))
		writeJSON(w, http.StatusOK, payload)
		return
	}

	encoded, err := json.Marshal(catalog)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "序列化物品库失败"})
		return
	}
	if err := s.configStore.Set(r.Context(), configKeyMinecraftItemsCatalog, string(encoded)); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "保存物品库失败"})
		return
	}
	s.invalidateMinecraftItemsCache()
	payload := s.buildMinecraftItemsPayload(r.Context())
	payload["message"] = fmt.Sprintf("物品库已同步，共 %d 项", len(catalog.Items))
	writeJSON(w, http.StatusOK, payload)
}

func (s *Server) handleAdminMinecraftItemsCustom(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"success": false, "message": "仅支持 POST 请求"})
		return
	}
	if _, ok := s.authenticateAdminRequest(w, r, adminScopeShop); !ok {
		return
	}
	var req struct {
		Action string `json:"action"`
		ItemID string `json:"itemId"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "请求格式无效"})
		return
	}
	action := strings.ToLower(strings.TrimSpace(req.Action))
	if action == "" {
		action = "add"
	}
	itemID := normalizeMinecraftItemID(req.ItemID)
	if itemID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "物品 ID 格式不合法"})
		return
	}
	existing := s.loadCustomMinecraftItems(r.Context())
	next := make([]string, 0, len(existing)+1)
	found := false
	for _, id := range existing {
		if id == itemID {
			found = true
			if action == "remove" {
				continue
			}
		}
		next = append(next, id)
	}
	if action == "add" && !found {
		if len(next) >= 2000 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "自定义物品数量已达上限"})
			return
		}
		next = append(next, itemID)
		sort.Strings(next)
	}
	encoded, err := json.Marshal(next)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "保存自定义物品失败"})
		return
	}
	if err := s.configStore.Set(r.Context(), configKeyMinecraftCustomItems, string(encoded)); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "保存自定义物品失败"})
		return
	}
	s.invalidateMinecraftItemsCache()
	payload := s.buildMinecraftItemsPayload(r.Context())
	payload["itemId"] = itemID
	writeJSON(w, http.StatusOK, payload)
}

func (s *Server) fetchOnlineMinecraftItems(ctx context.Context) ([]string, string, error) {
	baseURL := strings.TrimRight(strings.TrimSpace(s.minecraftItemsBaseURL), "/")
	useDefaultBase := false
	if baseURL == "" {
		baseURL = defaultPrismarineDataBaseURL
		useDefaultBase = true
	}
	mirrorBase := ""
	if useDefaultBase {
		mirrorBase = s.updateCheckAPIBase(ctx)
	}
	client := s.minecraftItemsHTTPClient
	if client == nil {
		client = newSafeOutboundHTTPClient(12*time.Second, false, "物品库上游禁止指向本机或私网地址")
	}

	pathsURL := updater.RewriteMirrorDownloadURL(baseURL+"/dataPaths.json", mirrorBase)
	pathsBody, err := fetchLimitedJSON(ctx, client, pathsURL, maxMinecraftItemsFetchBytes)
	if err != nil {
		return nil, "", err
	}
	var dataPaths struct {
		PC map[string]map[string]string `json:"pc"`
	}
	if err := json.Unmarshal(pathsBody, &dataPaths); err != nil {
		return nil, "", fmt.Errorf("解析版本索引失败: %w", err)
	}
	bestVersion, bestPath := pickLatestMinecraftItemsPath(dataPaths.PC)
	if bestPath == "" {
		return nil, "", errors.New("未找到可用的 Minecraft 物品版本路径")
	}

	itemsURL := updater.RewriteMirrorDownloadURL(baseURL+"/"+strings.TrimLeft(bestPath, "/")+"/items.json", mirrorBase)
	itemsBody, err := fetchLimitedJSON(ctx, client, itemsURL, maxMinecraftItemsFetchBytes)
	if err != nil {
		return nil, "", err
	}
	var rawEntries []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(itemsBody, &rawEntries); err != nil {
		return nil, "", fmt.Errorf("解析物品列表失败: %w", err)
	}
	rawIDs := make([]string, 0, len(rawEntries))
	for _, entry := range rawEntries {
		if strings.TrimSpace(entry.Name) != "" {
			rawIDs = append(rawIDs, entry.Name)
		}
	}
	normalized := normalizeMinecraftItemList(rawIDs)
	if len(normalized) == 0 {
		return nil, "", errors.New("远程物品列表为空")
	}
	return normalized, bestVersion, nil
}

func fetchLimitedJSON(ctx context.Context, client *http.Client, targetURL string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Gbcserver-Go/ItemCatalogSync")
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, errors.New("响应体超过大小限制")
	}
	return body, nil
}

func pickLatestMinecraftItemsPath(pcVersions map[string]map[string]string) (string, string) {
	type candidate struct {
		version string
		path    string
		parts   []int
		isRel   bool
	}
	candidates := make([]candidate, 0, len(pcVersions))
	for ver, mapping := range pcVersions {
		itemsPath := strings.TrimSpace(mapping["items"])
		if itemsPath == "" {
			continue
		}
		parts, isRel := parseMCVersionParts(ver)
		if len(parts) == 0 {
			continue
		}
		candidates = append(candidates, candidate{
			version: ver,
			path:    itemsPath,
			parts:   parts,
			isRel:   isRel,
		})
	}
	if len(candidates) == 0 {
		return "", ""
	}
	sort.Slice(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if a.isRel != b.isRel {
			return a.isRel
		}
		maxLen := len(a.parts)
		if len(b.parts) > maxLen {
			maxLen = len(b.parts)
		}
		for idx := 0; idx < maxLen; idx++ {
			var av, bv int
			if idx < len(a.parts) {
				av = a.parts[idx]
			}
			if idx < len(b.parts) {
				bv = b.parts[idx]
			}
			if av != bv {
				return av > bv
			}
		}
		return a.version > b.version
	})
	return candidates[0].version, candidates[0].path
}

func parseMCVersionParts(ver string) ([]int, bool) {
	ver = strings.TrimSpace(ver)
	if ver == "" {
		return nil, false
	}
	isRelease := !strings.ContainsAny(ver, "-_")
	core := ver
	if idx := strings.IndexAny(core, "-_"); idx >= 0 {
		core = core[:idx]
	}
	segments := strings.Split(core, ".")
	parts := make([]int, 0, len(segments))
	for _, seg := range segments {
		n, err := strconv.Atoi(seg)
		if err != nil {
			return nil, false
		}
		parts = append(parts, n)
	}
	return parts, isRelease
}
