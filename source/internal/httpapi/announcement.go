package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"time"
)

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

func (s *Server) validateAnnouncementConfig(ctx context.Context, updates map[string]string) error {
	_, hasStart := updates["announcementStartAt"]
	_, hasEnd := updates["announcementEndAt"]
	if !hasStart && !hasEnd {
		return nil
	}
	getValue := func(key string) (string, error) {
		if value, exists := updates[key]; exists {
			return strings.TrimSpace(value), nil
		}
		if s.DB == nil {
			return "", nil
		}
		value, exists, err := s.configStore.Get(ctx, key)
		if err != nil {
			return "", err
		}
		if !exists {
			return "", nil
		}
		return strings.TrimSpace(value), nil
	}
	startRaw, err := getValue("announcementStartAt")
	if err != nil {
		return err
	}
	endRaw, err := getValue("announcementEndAt")
	if err != nil {
		return err
	}
	if startRaw == "" || endRaw == "" {
		return nil
	}
	startAt, err := parseAnnouncementTimestamp(startRaw)
	if err != nil {
		return errors.New("announcementStartAt 格式无效，请使用有效的时间格式")
	}
	endAt, err := parseAnnouncementTimestamp(endRaw)
	if err != nil {
		return errors.New("announcementEndAt 格式无效，请使用有效的时间格式")
	}
	if !endAt.After(startAt) {
		return errors.New("公告结束时间必须晚于开始时间")
	}
	return nil
}

func (s *Server) publicAnnouncement(ctx context.Context, now time.Time) map[string]any {
	inactive := map[string]any{"active": false}
	if s.DB == nil {
		return inactive
	}
	get := func(key string) string {
		val, exists, err := s.configStore.Get(ctx, key)
		if err != nil || !exists {
			return ""
		}
		return strings.TrimSpace(val)
	}
	enabledRaw := get("announcementEnabled")
	enabled, err := strconv.ParseBool(enabledRaw)
	if err != nil || !enabled {
		return inactive
	}
	title := get("announcementTitle")
	content := get("announcementContent")
	if title == "" && content == "" {
		return inactive
	}
	level := strings.ToLower(get("announcementLevel"))
	switch level {
	case "info", "success", "warning", "danger":
	default:
		level = "info"
	}
	startRaw := get("announcementStartAt")
	endRaw := get("announcementEndAt")
	var startAtStr, endAtStr string
	if startRaw != "" {
		parsedStart, parseErr := parseAnnouncementTimestamp(startRaw)
		if parseErr != nil {
			return inactive
		}
		if now.Before(parsedStart) {
			return inactive
		}
		startAtStr = parsedStart.UTC().Format(time.RFC3339)
	}
	if endRaw != "" {
		parsedEnd, parseErr := parseAnnouncementTimestamp(endRaw)
		if parseErr != nil {
			return inactive
		}
		if now.After(parsedEnd) {
			return inactive
		}
		endAtStr = parsedEnd.UTC().Format(time.RFC3339)
	}
	sum := sha256.Sum256([]byte(level + "\x00" + title + "\x00" + content + "\x00" + startAtStr + "\x00" + endAtStr))
	version := hex.EncodeToString(sum[:])[:12]
	payload := map[string]any{
		"active":  true,
		"version": version,
		"level":   level,
		"title":   title,
		"content": content,
	}
	if startAtStr != "" {
		payload["startAt"] = startAtStr
	}
	if endAtStr != "" {
		payload["endAt"] = endAtStr
	}
	return payload
}
