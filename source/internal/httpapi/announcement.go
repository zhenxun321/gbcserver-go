package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	maxAnnouncementItems      = 20
	announcementScopeLoggedIn = "logged_in"
	announcementScopeAll      = "all"
)

// AnnouncementItem 表示单条自定义玩家端公告配置。
type AnnouncementItem struct {
	ID           string `json:"id"`
	Enabled      bool   `json:"enabled"`
	Title        string `json:"title"`
	Content      string `json:"content"`
	Level        string `json:"level"`
	DisplayScope string `json:"displayScope"`
	Pinned       bool   `json:"pinned"`
	StartAt      string `json:"startAt,omitempty"`
	EndAt        string `json:"endAt,omitempty"`
}

var announcementTimeLayouts = []string{
	time.RFC3339Nano,
	time.RFC3339,
	"2006-01-02T15:04:05",
	"2006-01-02T15:04",
	"2006-01-02 15:04:05",
	"2006-01-02 15:04",
}

func parseAnnouncementTimestamp(raw string) (time.Time, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return time.Time{}, errors.New("empty timestamp")
	}
	for _, layout := range announcementTimeLayouts {
		var (
			parsed time.Time
			err    error
		)
		if layout == time.RFC3339Nano || layout == time.RFC3339 {
			parsed, err = time.Parse(layout, trimmed)
		} else {
			parsed, err = time.ParseInLocation(layout, trimmed, time.Local)
		}
		if err == nil {
			return parsed, nil
		}
	}
	return time.Time{}, errors.New("invalid timestamp")
}

func normalizeAnnouncementLevel(raw string) (string, error) {
	level := strings.ToLower(strings.TrimSpace(raw))
	if level == "" {
		return "info", nil
	}
	switch level {
	case "info", "success", "warning", "danger":
		return level, nil
	default:
		return "", errors.New("公告级别必须是 info、success、warning 或 danger")
	}
}

func normalizeAnnouncementScope(raw string) (string, error) {
	scope := strings.ToLower(strings.TrimSpace(raw))
	if scope == "" {
		return announcementScopeLoggedIn, nil
	}
	switch scope {
	case announcementScopeLoggedIn, announcementScopeAll:
		return scope, nil
	default:
		return "", errors.New("公告显示范围必须是 logged_in 或 all")
	}
}

func validateAnnouncementsJSON(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "[]", nil
	}
	type rawItem struct {
		ID           string `json:"id"`
		Enabled      *bool  `json:"enabled"`
		Title        string `json:"title"`
		Content      string `json:"content"`
		Level        string `json:"level"`
		DisplayScope string `json:"displayScope"`
		Pinned       bool   `json:"pinned"`
		StartAt      string `json:"startAt"`
		EndAt        string `json:"endAt"`
	}
	var parsed []rawItem
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return "", errors.New("announcements 必须是合法的 JSON 数组")
	}
	if len(parsed) > maxAnnouncementItems {
		return "", fmt.Errorf("公告数量不能超过 %d 条", maxAnnouncementItems)
	}
	normalized := make([]AnnouncementItem, 0, len(parsed))
	seenIDs := make(map[string]struct{}, len(parsed))
	for idx, entry := range parsed {
		rowNum := idx + 1
		if strings.ContainsRune(entry.Title, '\x00') || strings.ContainsAny(entry.Title, "\r\n") {
			return "", fmt.Errorf("第 %d 条公告标题包含非法字符或换行", rowNum)
		}
		title := strings.TrimSpace(entry.Title)
		if len([]rune(title)) > 120 {
			return "", fmt.Errorf("第 %d 条公告标题不能超过 120 个字符", rowNum)
		}
		if strings.ContainsRune(entry.Content, '\x00') {
			return "", fmt.Errorf("第 %d 条公告正文包含非法字符", rowNum)
		}
		content := strings.TrimSpace(strings.ReplaceAll(entry.Content, "\r\n", "\n"))
		if len([]rune(content)) > 4000 {
			return "", fmt.Errorf("第 %d 条公告正文不能超过 4000 个字符", rowNum)
		}
		level, err := normalizeAnnouncementLevel(entry.Level)
		if err != nil {
			return "", fmt.Errorf("第 %d 条%s", rowNum, err.Error())
		}
		scope, err := normalizeAnnouncementScope(entry.DisplayScope)
		if err != nil {
			return "", fmt.Errorf("第 %d 条%s", rowNum, err.Error())
		}
		var (
			startAtTime time.Time
			endAtTime   time.Time
			startAtStr  string
			endAtStr    string
		)
		if sRaw := strings.TrimSpace(entry.StartAt); sRaw != "" {
			parsedStart, err := parseAnnouncementTimestamp(sRaw)
			if err != nil {
				return "", fmt.Errorf("第 %d 条公告开始时间格式无效", rowNum)
			}
			startAtTime = parsedStart
			startAtStr = parsedStart.UTC().Format(time.RFC3339)
		}
		if eRaw := strings.TrimSpace(entry.EndAt); eRaw != "" {
			parsedEnd, err := parseAnnouncementTimestamp(eRaw)
			if err != nil {
				return "", fmt.Errorf("第 %d 条公告结束时间格式无效", rowNum)
			}
			endAtTime = parsedEnd
			endAtStr = parsedEnd.UTC().Format(time.RFC3339)
		}
		if !startAtTime.IsZero() && !endAtTime.IsZero() && !endAtTime.After(startAtTime) {
			return "", fmt.Errorf("第 %d 条公告结束时间必须晚于开始时间", rowNum)
		}
		id := strings.TrimSpace(entry.ID)
		if strings.ContainsAny(id, "\r\n\t \x00") || len(id) > 64 {
			return "", fmt.Errorf("第 %d 条公告 ID 无效", rowNum)
		}
		if id == "" {
			id = fmt.Sprintf("ann-%d", rowNum)
		}
		for {
			if _, dup := seenIDs[id]; !dup {
				break
			}
			id = fmt.Sprintf("%s-%d", id, rowNum)
		}
		seenIDs[id] = struct{}{}
		enabled := true
		if entry.Enabled != nil {
			enabled = *entry.Enabled
		}
		normalized = append(normalized, AnnouncementItem{
			ID:           id,
			Enabled:      enabled,
			Title:        title,
			Content:      content,
			Level:        level,
			DisplayScope: scope,
			Pinned:       entry.Pinned,
			StartAt:      startAtStr,
			EndAt:        endAtStr,
		})
	}
	encoded, err := json.Marshal(normalized)
	if err != nil {
		return "", errors.New("序列化公告配置失败")
	}
	return string(encoded), nil
}

// legacyAnnouncementFromMap 兼容从旧版单条公告键自动转换为多条公告结构。
func legacyAnnouncementFromMap(allCfg map[string]string) ([]AnnouncementItem, bool) {
	title := strings.TrimSpace(allCfg["announcementTitle"])
	content := strings.TrimSpace(strings.ReplaceAll(allCfg["announcementContent"], "\r\n", "\n"))
	if title == "" && content == "" {
		return nil, false
	}
	level, err := normalizeAnnouncementLevel(allCfg["announcementLevel"])
	if err != nil {
		level = "info"
	}
	var startAtStr, endAtStr string
	if raw := strings.TrimSpace(allCfg["announcementStartAt"]); raw != "" {
		if parsed, err := parseAnnouncementTimestamp(raw); err == nil {
			startAtStr = parsed.UTC().Format(time.RFC3339)
		}
	}
	if raw := strings.TrimSpace(allCfg["announcementEndAt"]); raw != "" {
		if parsed, err := parseAnnouncementTimestamp(raw); err == nil {
			endAtStr = parsed.UTC().Format(time.RFC3339)
		}
	}
	return []AnnouncementItem{
		{
			ID:           "legacy-1",
			Enabled:      true,
			Title:        title,
			Content:      content,
			Level:        level,
			DisplayScope: announcementScopeLoggedIn,
			Pinned:       false,
			StartAt:      startAtStr,
			EndAt:        endAtStr,
		},
	}, true
}

func (s *Server) loadAnnouncements(ctx context.Context) []AnnouncementItem {
	if s.DB == nil {
		return nil
	}
	if raw, exists, err := s.configStore.Get(ctx, "announcements"); err == nil && exists {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return nil
		}
		var items []AnnouncementItem
		if err := json.Unmarshal([]byte(trimmed), &items); err != nil {
			return nil
		}
		for i := range items {
			if lvl, err := normalizeAnnouncementLevel(items[i].Level); err == nil {
				items[i].Level = lvl
			} else {
				items[i].Level = "info"
			}
			if scope, err := normalizeAnnouncementScope(items[i].DisplayScope); err == nil {
				items[i].DisplayScope = scope
			} else {
				items[i].DisplayScope = announcementScopeLoggedIn
			}
		}
		return items
	}
	allCfg, err := s.configStore.GetAll(ctx)
	if err != nil {
		return nil
	}
	items, ok := legacyAnnouncementFromMap(allCfg)
	if !ok {
		return nil
	}
	return items
}

func announcementItemVersion(item AnnouncementItem, startAtStr, endAtStr string) string {
	pinnedFlag := "0"
	if item.Pinned {
		pinnedFlag = "1"
	}
	raw := strings.Join([]string{
		item.ID,
		item.Level,
		item.DisplayScope,
		pinnedFlag,
		item.Title,
		item.Content,
		startAtStr,
		endAtStr,
	}, "\x00")
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])[:12]
}

func (s *Server) publicAnnouncements(ctx context.Context, now time.Time, playerLoggedIn bool) map[string]any {
	inactive := map[string]any{
		"active":  false,
		"count":   0,
		"version": "",
		"items":   []map[string]any{},
	}
	if s.DB == nil {
		return inactive
	}
	enabledRaw, exists, err := s.configStore.Get(ctx, "announcementEnabled")
	if err != nil || !exists {
		return inactive
	}
	enabled, err := strconv.ParseBool(strings.TrimSpace(enabledRaw))
	if err != nil || !enabled {
		return inactive
	}
	items := s.loadAnnouncements(ctx)
	if len(items) == 0 {
		return inactive
	}
	type resolvedItem struct {
		pinned  bool
		version string
		payload map[string]any
	}
	resolved := make([]resolvedItem, 0, len(items))
	for _, item := range items {
		if !item.Enabled {
			continue
		}
		title := strings.TrimSpace(item.Title)
		content := strings.TrimSpace(item.Content)
		if title == "" && content == "" {
			continue
		}
		scope := item.DisplayScope
		if scope == "" {
			scope = announcementScopeLoggedIn
		}
		if scope == announcementScopeLoggedIn && !playerLoggedIn {
			continue
		}
		var startAtStr, endAtStr string
		if raw := strings.TrimSpace(item.StartAt); raw != "" {
			parsedStart, parseErr := parseAnnouncementTimestamp(raw)
			if parseErr != nil || now.Before(parsedStart) {
				continue
			}
			startAtStr = parsedStart.UTC().Format(time.RFC3339)
		}
		if raw := strings.TrimSpace(item.EndAt); raw != "" {
			parsedEnd, parseErr := parseAnnouncementTimestamp(raw)
			if parseErr != nil || now.After(parsedEnd) {
				continue
			}
			endAtStr = parsedEnd.UTC().Format(time.RFC3339)
		}
		level := item.Level
		if level == "" {
			level = "info"
		}
		ver := announcementItemVersion(item, startAtStr, endAtStr)
		entry := map[string]any{
			"id":           item.ID,
			"version":      ver,
			"level":        level,
			"displayScope": scope,
			"pinned":       item.Pinned,
			"title":        title,
			"content":      content,
		}
		if startAtStr != "" {
			entry["startAt"] = startAtStr
		}
		if endAtStr != "" {
			entry["endAt"] = endAtStr
		}
		resolved = append(resolved, resolvedItem{
			pinned:  item.Pinned,
			version: ver,
			payload: entry,
		})
	}
	if len(resolved) == 0 {
		return inactive
	}
	sort.SliceStable(resolved, func(i, j int) bool {
		return resolved[i].pinned && !resolved[j].pinned
	})
	outItems := make([]map[string]any, 0, len(resolved))
	versionParts := make([]string, 0, len(resolved))
	for _, entry := range resolved {
		outItems = append(outItems, entry.payload)
		versionParts = append(versionParts, entry.version)
	}
	aggSum := sha256.Sum256([]byte(strings.Join(versionParts, "|")))
	aggVersion := hex.EncodeToString(aggSum[:])[:12]
	return map[string]any{
		"active":  true,
		"count":   len(outItems),
		"version": aggVersion,
		"items":   outItems,
	}
}
