package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"gbcserver/source/internal/imageutil"
	"gbcserver/source/internal/version"
)

func playerAvatarPrefix(username string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(username))))
	return "u_" + hex.EncodeToString(sum[:6]) + "_"
}

// cleanupPlayerAvatars 删除指定玩家的旧头像及同前缀残留文件，确保单玩家仅存在一个有效头像文件。
func cleanupPlayerAvatars(avatarDir, username, keepFilename string, extraOld ...string) {
	if strings.TrimSpace(avatarDir) == "" {
		return
	}
	keepBase := filepath.Base(strings.TrimSpace(keepFilename))
	for _, old := range extraOld {
		oldBase := filepath.Base(strings.TrimSpace(old))
		if oldBase != "" && oldBase != "." && oldBase != string(filepath.Separator) && oldBase != keepBase {
			_ = os.Remove(filepath.Join(avatarDir, oldBase))
		}
	}
	prefix := playerAvatarPrefix(username)
	entries, err := os.ReadDir(avatarDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasPrefix(name, prefix) && name != keepBase {
			_ = os.Remove(filepath.Join(avatarDir, name))
		}
	}
}

// cleanupOrphanShopImage 当商品更换图片或被删除后，若旧本地商品图不再被其他商品引用则删除，避免孤儿文件堆积。
func (s *Server) cleanupOrphanShopImage(ctx context.Context, imageURL string) {
	if strings.TrimSpace(s.staticDir) == "" {
		return
	}
	normalized, ok := normalizeShopImageForWrite(imageURL)
	if !ok || !strings.HasPrefix(normalized, "/items/") {
		return
	}
	var refs int
	if err := s.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM shop_items WHERE image=?", normalized).Scan(&refs); err != nil || refs > 0 {
		return
	}
	base := filepath.Base(strings.TrimPrefix(normalized, "/items/"))
	if !safeShopImageFilename(base) {
		return
	}
	_ = os.Remove(filepath.Join(s.staticDir, "items", base))
}

func (s *Server) handleUploadAvatar(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	headerSession := strings.TrimSpace(r.Header.Get("X-Web-Session"))
	var username string
	var ok bool
	if headerSession != "" {
		username, ok = s.sessions.Get(headerSession)
		if !ok {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"success": false, "message": "会话无效或已过期，请重新登录"})
			return
		}
	} else if !s.allowLegacyQuerySession(r.Context()) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"success": false, "message": "会话无效或已过期，请重新登录"})
		return
	}

	contentType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	var requestedUser string
	var payloadSession string
	var data []byte
	var err error

	if contentType == "multipart/form-data" {
		r.Body = http.MaxBytesReader(w, r.Body, s.Config.BodyLimitBytes)
		maxMem := s.Config.BodyLimitBytes
		if maxMem > 4<<20 {
			maxMem = 4 << 20
		}
		if err := r.ParseMultipartForm(maxMem); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "头像数据不合法或过大"})
			return
		}
		if r.MultipartForm != nil {
			defer r.MultipartForm.RemoveAll()
		}
		requestedUser = strings.TrimSpace(r.FormValue("username"))
		payloadSession = strings.TrimSpace(r.FormValue("session"))
		if !ok {
			username, ok = s.sessions.Get(payloadSession)
		}
		if !ok || (requestedUser != "" && !strings.EqualFold(username, requestedUser)) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"success": false, "message": "会话无效或已过期，请重新登录"})
			return
		}
		file, _, fileErr := r.FormFile("file")
		if fileErr != nil {
			file, _, fileErr = r.FormFile("avatar")
		}
		if fileErr != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "请选择头像图片文件"})
			return
		}
		defer file.Close()
		data, err = readUploadedImage(file, s.Config.MaxAvatarBytes)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": strings.ReplaceAll(err.Error(), "商品图片", "头像图片")})
			return
		}
	} else {
		var payload struct {
			Username string `json:"username"`
			Avatar   string `json:"avatar"`
			Session  string `json:"session"`
		}
		if err := decodeBody(r, s.Config.BodyLimitBytes, &payload); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "参数错误"})
			return
		}
		requestedUser = strings.TrimSpace(payload.Username)
		payloadSession = strings.TrimSpace(payload.Session)
		if requestedUser == "" || strings.TrimSpace(payload.Avatar) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "参数错误"})
			return
		}
		if !ok {
			username, ok = s.sessions.Get(payloadSession)
		}
		if !ok || !strings.EqualFold(username, requestedUser) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"success": false, "message": "会话无效或已过期，请重新登录"})
			return
		}
		prefix, encoded, found := strings.Cut(strings.ToLower(strings.TrimSpace(payload.Avatar)), ";base64,")
		if !found || encoded == "" || (prefix != "data:image/png" && prefix != "data:image/jpg" && prefix != "data:image/jpeg") {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "仅支持 PNG/JPG/JPEG 格式头像"})
			return
		}
		data, err = decodeDataURL(strings.TrimSpace(payload.Avatar), "", s.Config.MaxAvatarBytes)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": err.Error()})
			return
		}
	}

	if _, active, err := s.ensureActiveWebUser(r.Context(), username); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "上传失败"})
		return
	} else if !active {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"success": false, "message": "会话无效或已过期，请重新登录"})
		return
	}

	ext := uploadedImageExtension(data)
	if ext == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "头像不是有效的 PNG/JPEG 图片文件"})
		return
	}
	compressed, _, err := imageutil.Compress(data, ext, imageutil.Options{MaxDimension: 256, JPEGQuality: 80, ForceReencode: true})
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "头像图片无法解码"})
		return
	}
	data = compressed
	if s.avatarDir == "" {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "头像目录未配置"})
		return
	}
	if err := os.MkdirAll(s.avatarDir, 0o750); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "上传失败"})
		return
	}

	// 串行化头像替换：读旧头像 -> 写新头像 -> 更新 DB -> 清理该玩家全部旧头像，彻底避免并发产生多头像。
	s.avatarUploadMu.Lock()
	defer s.avatarUploadMu.Unlock()

	var oldAvatar sql.NullString
	_ = s.DB.QueryRowContext(r.Context(), "SELECT avatar_filename FROM users WHERE name_key=?", strings.ToLower(username)).Scan(&oldAvatar)
	randPart, err := randomFilename(ext)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "上传失败"})
		return
	}
	name := playerAvatarPrefix(username) + randPart
	path := filepath.Join(s.avatarDir, name)
	if err := os.WriteFile(path, data, 0600); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "上传失败"})
		return
	}
	if _, err := s.DB.ExecContext(r.Context(), "UPDATE users SET avatar_filename=?,updated_at=? WHERE name_key=?", name, time.Now().UnixMilli(), strings.ToLower(username)); err != nil {
		_ = os.Remove(path)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "上传失败"})
		return
	}
	cleanupPlayerAvatars(s.avatarDir, username, name, oldAvatar.String)
	s.invalidateLeaderboardCache()
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "avatarUrl": "/avatars/" + name})
}

func (s *Server) handleUploadItemImage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// 先校验管理员会话或第三方 API 密钥，避免未认证请求消耗 multipart / base64 解析内存与 CPU。
	if _, ok := s.authenticateAdminRequest(w, r, adminScopeShop); !ok {
		return
	}
	contentType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	var data []byte
	if contentType == "multipart/form-data" {
		// multipart 是新的首选上传方式；限制整包大小与内存缓冲，避免先把超大请求读入内存。
		r.Body = http.MaxBytesReader(w, r.Body, s.Config.BodyLimitBytes)
		maxMem := s.Config.BodyLimitBytes
		if maxMem > 4<<20 {
			maxMem = 4 << 20
		}
		if err := r.ParseMultipartForm(maxMem); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "商品图片数据不合法或过大"})
			return
		}
		if r.MultipartForm != nil {
			defer r.MultipartForm.RemoveAll()
		}
		file, _, err := r.FormFile("file")
		if err != nil {
			file, _, err = r.FormFile("image")
		}
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "请选择商品图片文件"})
			return
		}
		defer file.Close()
		data, err = readUploadedImage(file, s.Config.MaxItemImageBytes)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": err.Error()})
			return
		}
	} else {
		// 保留旧版 JSON data URL 兼容性，管理页自身使用 multipart 文件上传。
		params, err := ParseLegacyParams(r, s.Config.BodyLimitBytes)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "商品图片数据不合法"})
			return
		}
		var payload struct {
			Image string `json:"image"`
			Name  string `json:"name"`
		}
		body, _ := json.Marshal(params)
		_ = json.Unmarshal(body, &payload)
		prefix, encoded, found := strings.Cut(strings.ToLower(payload.Image), ";base64,")
		if !found || encoded == "" || (prefix != "data:image/png" && prefix != "data:image/jpg" && prefix != "data:image/jpeg") {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "仅支持 PNG/JPG/JPEG 图片"})
			return
		}
		data, err = decodeDataURL(payload.Image, "", s.Config.MaxItemImageBytes)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": err.Error()})
			return
		}
	}
	ext := uploadedImageExtension(data)
	if ext == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "仅支持 PNG/JPG/JPEG 图片"})
		return
	}
	compressed, _, err := imageutil.Compress(data, ext, imageutil.Options{MaxDimension: 512, JPEGQuality: 82, ForceReencode: true})
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "商品图片无法解码"})
		return
	}
	data = compressed
	if s.staticDir == "" {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "静态目录未配置"})
		return
	}
	dir := filepath.Join(s.staticDir, "items")
	if err := os.MkdirAll(dir, 0700); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "商品图片上传失败"})
		return
	}
	name, err := randomFilename(ext)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "商品图片上传失败"})
		return
	}
	if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "商品图片上传失败"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "imageUrl": "/items/" + name})
}

func readUploadedImage(reader io.Reader, limit int64) ([]byte, error) {
	if limit <= 0 {
		limit = 5 * 1024 * 1024
	}
	data, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return nil, errors.New("读取商品图片失败")
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("商品图片不能超过%d字节", limit)
	}
	if len(data) == 0 {
		return nil, errors.New("商品图片为空")
	}
	return data, nil
}

// 与旧上传接口一致，按文件签名识别格式，保存原始内容和正确扩展名。
func uploadedImageExtension(data []byte) string {
	switch {
	case len(data) >= 8 && bytes.Equal(data[:8], []byte("\x89PNG\r\n\x1a\n")):
		return ".png"
	case len(data) >= 4 && data[0] == 0xff && data[1] == 0xd8 && data[2] == 0xff:
		return ".jpg"
	default:
		return ""
	}
}

func (s *Server) handleWebhookHealth(w http.ResponseWriter, r *http.Request) {
	if !s.allowPOSTOrLegacy(w, r, http.MethodGet) {
		return
	}
	if !s.isPortWebhookEnabled(r.Context()) {
		writeJSON(w, http.StatusNotFound, map[string]any{"success": false, "message": "线路端口更新 Webhook 未启用"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"success": true, "status": "ok", "time": time.Now().UTC().Format(time.RFC3339)})
}
func extractWebhookSecret(r *http.Request) string {
	if secret := strings.TrimSpace(r.Header.Get("X-Webhook-Secret")); secret != "" {
		return secret
	}
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(auth) > 7 && strings.EqualFold(auth[:7], "Bearer ") {
		return strings.TrimSpace(auth[7:])
	}
	return ""
}

func (s *Server) handleWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", 405)
		return
	}
	if !s.isPortWebhookEnabled(r.Context()) {
		writePlain(w, http.StatusNotFound, "Port update webhook is disabled")
		return
	}
	if s.portWebhookAuthEnabled(r.Context()) {
		expected := s.portWebhookSecret(r.Context())
		provided := extractWebhookSecret(r)
		if expected == "" || subtle.ConstantTimeCompare([]byte(provided), []byte(expected)) != 1 {
			writePlain(w, http.StatusUnauthorized, "Unauthorized")
			return
		}
	}
	params, err := ParseLegacyParams(r, s.Config.BodyLimitBytes)
	if err != nil {
		writePlain(w, 400, "Invalid JSON")
		return
	}
	name, host := paramString(params["name"]), paramString(params["host"])
	port, err := strconv.Atoi(paramString(params["port"]))
	if name == "" || host == "" || err != nil || port < 1 || port > 65535 {
		writePlain(w, 400, "Invalid parameters")
		return
	}
	matched := false
	sameHostTargets := 0
	for _, server := range s.Config.StatusServers {
		recordType, typeErr := NormalizeStatusRecordType(server.RecordType)
		if typeErr == nil && recordType != StatusRecordTypeSRV && server.Host == host {
			sameHostTargets++
		}
		if server.Name == name {
			matched = true
			if server.Host != host {
				writePlain(w, 403, "Host mismatch")
				return
			}
			if typeErr == nil && recordType == StatusRecordTypeSRV {
				writePlain(w, 400, "SRV server uses DNS SRV resolution and does not accept port webhook updates")
				return
			}
		}
	}
	if !matched {
		writePlain(w, 403, "Unknown server name")
		return
	}
	now := time.Now().UnixMilli()
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err == nil {
		_, err = tx.ExecContext(r.Context(), "INSERT INTO ports(key,port,updated_at) VALUES(?,?,?) ON CONFLICT(key) DO UPDATE SET port=excluded.port,updated_at=excluded.updated_at", name, port, now)
	}
	if err == nil && sameHostTargets == 1 {
		_, err = tx.ExecContext(r.Context(), "INSERT INTO ports(key,port,updated_at) VALUES(?,?,?) ON CONFLICT(key) DO UPDATE SET port=excluded.port,updated_at=excluded.updated_at", host, port, now)
	}
	if err == nil {
		err = tx.Commit()
	} else if tx != nil {
		_ = tx.Rollback()
	}
	if err != nil {
		writePlain(w, 500, "Internal Server Error")
		return
	}
	s.invalidateServerStatusResponse()
	w.WriteHeader(http.StatusOK)
}

func (s *Server) invalidateServerStatusResponse() {
	s.statusRespMu.Lock()
	s.statusRespJSON = nil
	s.statusRespExpiresAt = time.Time{}
	s.statusRespMu.Unlock()
}

func (s *Server) cachedServerStatusResponse() ([]byte, bool) {
	s.statusRespMu.RLock()
	defer s.statusRespMu.RUnlock()
	if len(s.statusRespJSON) > 0 && time.Now().Before(s.statusRespExpiresAt) {
		return s.statusRespJSON, true
	}
	return nil, false
}

func (s *Server) storeServerStatusResponse(payload []byte, samplingInterval time.Duration) {
	ttl := s.Config.StatusCacheTTL
	if ttl <= 0 || ttl > 15*time.Second {
		ttl = 15 * time.Second
	}
	if samplingInterval > 0 && ttl > samplingInterval {
		ttl = samplingInterval
	}
	s.statusRespMu.Lock()
	s.statusRespJSON = payload
	s.statusRespExpiresAt = time.Now().Add(ttl)
	s.statusRespMu.Unlock()
}

func (s *Server) handleServerStatus(w http.ResponseWriter, r *http.Request) {
	if !s.allowPOSTOrLegacy(w, r, http.MethodGet) {
		return
	}
	if !s.isStatusMonitorEnabled(r.Context()) {
		writeJSON(w, http.StatusOK, map[string]any{
			"success":  true,
			"enabled":  false,
			"disabled": true,
			"servers":  []map[string]any{},
			"message":  "管理员未启用服务器在线检测",
		})
		return
	}
	if cached, ok := s.cachedServerStatusResponse(); ok {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(cached)
		return
	}
	targets, err := s.statusTargets(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "读取状态目标失败"})
		return
	}
	result := make([]map[string]any, 0, len(targets))
	now := time.Now()
	latestCheckedAt := now.UnixMilli()
	for _, target := range targets {
		var data map[string]any
		checkedAt := int64(0)
		if s.statusMonitorRunning() {
			data, checkedAt, err = s.latestStatusSample(r.Context(), target.Key)
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "读取状态历史失败"})
				return
			}
			if startedAt := s.statusMonitorStartTime(); startedAt > 0 && checkedAt < startedAt {
				data = nil
				checkedAt = 0
			}
		}
		if data == nil {
			data = s.cachedStatus(target.Key)
		}
		if data == nil {
			probeStarted := time.Now()
			data = s.probeStatusTargetSingleflight(r.Context(), target)
			if _, ok := data["latencyMs"]; !ok {
				data["latencyMs"] = time.Since(probeStarted).Milliseconds()
			}
			s.cacheStatus(target.Key, data)
			checkedAt = time.Now().UnixMilli()
		}
		history, err := s.statusHistory(r.Context(), target.Key, now)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "读取状态历史失败"})
			return
		}
		if checkedAt == 0 {
			checkedAt = now.UnixMilli()
		}
		if checkedAt > latestCheckedAt || len(result) == 0 {
			latestCheckedAt = checkedAt
		}
		effectivePort := target.Port
		if resolvedPort, ok := statusIntValue(data["resolvedPort"]); ok && resolvedPort > 0 {
			effectivePort = resolvedPort
		}
		if target.RecordType == StatusRecordTypeSRV && effectivePort <= 0 {
			effectivePort = 25565
		}
		displayAddress := target.Host
		if target.RecordType != StatusRecordTypeSRV {
			displayAddress = net.JoinHostPort(target.Host, strconv.Itoa(effectivePort))
		}
		item := map[string]any{
			"name": target.Name, "host": target.Host, "port": effectivePort,
			"recordType": target.RecordType, "serverId": target.ServerID, "address": displayAddress,
			"checkedAt": checkedAt, "availabilityPercent": history.AvailabilityPercent,
			"sampleCount7d": history.SampleCount7d, "samples": history.Samples,
		}
		for k, v := range data {
			item[k] = v
		}
		item["recordType"] = target.RecordType
		item["address"] = displayAddress
		result = append(result, item)
	}
	samplingInterval := s.statusMonitorInterval(r.Context())
	encoded, err := json.Marshal(map[string]any{
		"success": true, "enabled": true, "servers": result,
		"samplingIntervalMs": samplingInterval.Milliseconds(),
		"nextSampleAt":       latestCheckedAt + samplingInterval.Milliseconds(),
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "编码状态响应失败"})
		return
	}
	s.storeServerStatusResponse(encoded, samplingInterval)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(encoded)
}
func (s *Server) cachedStatus(key string) map[string]any {
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	entry, ok := s.statusCache[key]
	if ok && time.Now().Before(entry.ExpiresAt) {
		return entry.Data
	}
	return nil
}
func (s *Server) cacheStatus(key string, data map[string]any) {
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	s.statusCache[key] = statusCacheEntry{Data: cloneStatusMap(data), ExpiresAt: time.Now().Add(s.Config.StatusCacheTTL)}
}

func cloneStatusMap(src map[string]any) map[string]any {
	if src == nil {
		return nil
	}
	dst := make(map[string]any, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

// probeStatusTargetSingleflight 合并对同一目标的并发冷启动探测，避免缓存未命中时产生放大。
func (s *Server) probeStatusTargetSingleflight(ctx context.Context, target statusTarget) map[string]any {
	key := target.Key
	if key == "" {
		return s.probeStatusTarget(ctx, target)
	}
	s.statusFlightMu.Lock()
	if s.statusFlights == nil {
		s.statusFlights = make(map[string]*statusFlightCall)
	}
	if existing, ok := s.statusFlights[key]; ok {
		s.statusFlightMu.Unlock()
		select {
		case <-existing.done:
			return cloneStatusMap(existing.data)
		case <-ctx.Done():
			return map[string]any{"online": false, "error": "状态探测取消"}
		}
	}
	call := &statusFlightCall{done: make(chan struct{})}
	s.statusFlights[key] = call
	s.statusFlightMu.Unlock()

	timeout := s.statusProbeTimeout(target)
	probeCtx, cancel := context.WithTimeout(context.Background(), timeout)
	data := s.probeStatusTarget(probeCtx, target)
	cancel()

	call.data = data
	s.statusFlightMu.Lock()
	delete(s.statusFlights, key)
	close(call.done)
	s.statusFlightMu.Unlock()

	return cloneStatusMap(data)
}

// probeStatus 先尝试 Minecraft TCP，再按配置顺序尝试第三方状态 API。
// 直连成功时保持旧的低延迟路径；直连失败时第三方结果可恢复状态页可用性。
func (s *Server) probeStatus(ctx context.Context, host string, port int) map[string]any {
	return s.probeStatusTarget(ctx, statusTarget{Host: host, Port: port, RecordType: StatusRecordTypeA})
}

func (s *Server) probeStatusTarget(ctx context.Context, target statusTarget) map[string]any {
	started := time.Now()
	dialHost, dialPort, resolvedViaSRV, srvErr := s.resolveStatusTarget(ctx, target)
	var data map[string]any
	if target.RecordType == StatusRecordTypeSRV {
		// SRV 线路仅走 DNS SRV 解析 + Minecraft TCP 直连探测，不调用第三方状态 API（部分 API 无法解析 SRV）。
		handshakeHost := strings.TrimSuffix(strings.TrimSpace(target.Host), ".")
		if strings.HasPrefix(strings.ToLower(handshakeHost), "_minecraft._tcp.") {
			handshakeHost = handshakeHost[len("_minecraft._tcp."):]
		}
		data = s.probeDirectStatus(ctx, dialHost, dialPort, handshakeHost)
	} else {
		data = s.probeStatusResult(ctx, dialHost, dialPort, target.Host, false)
	}
	if data != nil {
		if _, exists := data["latencyMs"]; !exists {
			data["latencyMs"] = time.Since(started).Milliseconds()
		}
		data["recordType"] = target.RecordType
		if target.RecordType == StatusRecordTypeSRV {
			data["resolvedHost"] = dialHost
			data["resolvedPort"] = dialPort
			data["resolvedViaSRV"] = resolvedViaSRV
			if srvErr != nil {
				if online, _ := data["online"].(bool); !online {
					if existingErr, _ := data["error"].(string); existingErr != "" {
						data["error"] = fmt.Sprintf("SRV 解析失败(%v); 回退检测失败(%s)", srvErr, existingErr)
					} else {
						data["error"] = fmt.Sprintf("SRV 解析失败: %v", srvErr)
					}
				}
			}
		}
	}
	return data
}

func (s *Server) probeStatusResult(ctx context.Context, dialHost string, dialPort int, handshakeHost string, omitPortForSRV bool) map[string]any {
	// 直连优先：Minecraft TCP 直连成功时直接返回，不再无意义并发请求全部第三方状态 API；
	// 仅在直连失败或超时时才触发第三方 API 降级探测。
	direct := s.probeDirectStatus(ctx, dialHost, dialPort, handshakeHost)
	if direct != nil {
		if online, ok := direct["online"].(bool); ok && online {
			return direct
		}
	}
	if ctx.Err() == nil {
		if fallback := s.probeStatusFallback(ctx, dialHost, dialPort, omitPortForSRV); fallback != nil {
			return fallback
		}
	}
	if direct != nil {
		direct["source"] = "none"
		return direct
	}
	return statusProbeFailure(errors.New("状态检测失败"))
}

func (s *Server) probeDirectStatus(ctx context.Context, dialHost string, dialPort int, handshakeHost string) map[string]any {
	if strings.TrimSpace(handshakeHost) == "" {
		handshakeHost = dialHost
	}
	address := net.JoinHostPort(dialHost, strconv.Itoa(dialPort))
	dialer := net.Dialer{Timeout: s.Config.StatusTimeout}
	conn, err := dialer.DialContext(ctx, "tcp", address)
	if err != nil {
		log.Printf("[STATUS] direct dial %s failed: %v", address, err)
		return map[string]any{"online": false, "players": map[string]int{"online": 0, "max": 0}, "version": "未知", "motd": "", "source": "direct", "error": "服务器连接失败"}
	}
	defer conn.Close()
	deadline := time.Now().Add(s.Config.StatusTimeout)
	if contextDeadline, ok := ctx.Deadline(); ok && contextDeadline.Before(deadline) {
		deadline = contextDeadline
	}
	_ = conn.SetDeadline(deadline)
	if err := writeStatusPacket(conn, buildStatusHandshake(handshakeHost, dialPort)); err != nil {
		return statusProbeFailure(err)
	}
	if err := writeStatusPacket(conn, []byte{0}); err != nil {
		return statusProbeFailure(err)
	}
	frame, err := readStatusPacket(conn)
	if err != nil {
		return statusProbeFailure(err)
	}
	reader := bytes.NewReader(frame)
	packetID, err := readVarInt(reader)
	if err != nil || packetID != 0 {
		return statusProbeFailure(errors.New("Minecraft status 响应类型无效"))
	}
	jsonLength, err := readVarInt(reader)
	if err != nil || jsonLength < 0 || jsonLength > 4*1024*1024 || int64(reader.Len()) < int64(jsonLength) {
		return statusProbeFailure(errors.New("Minecraft status JSON 长度无效"))
	}
	jsonData := make([]byte, jsonLength)
	if _, err := io.ReadFull(reader, jsonData); err != nil {
		return statusProbeFailure(err)
	}
	var payload struct {
		Version struct {
			Name string `json:"name"`
		} `json:"version"`
		Players struct {
			Online int `json:"online"`
			Max    int `json:"max"`
		} `json:"players"`
		Description json.RawMessage `json:"description"`
	}
	if err := json.Unmarshal(jsonData, &payload); err != nil {
		return statusProbeFailure(err)
	}
	return map[string]any{
		"online":  true,
		"players": map[string]int{"online": payload.Players.Online, "max": payload.Players.Max},
		"version": payload.Version.Name,
		"motd":    cleanStatusText(minecraftDescription(payload.Description)),
		"source":  "direct",
	}
}

func (s *Server) probeStatusFallback(ctx context.Context, host string, port int, omitPortForSRV bool) map[string]any {
	apis := s.Config.StatusAPIs
	if len(apis) == 0 {
		return nil
	}
	timeout := s.Config.StatusTimeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	fallbackCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	results := make(chan map[string]any, len(apis))
	for _, api := range apis {
		api := api
		go func() {
			data, err := s.fetchStatusAPI(fallbackCtx, api, host, port, omitPortForSRV)
			if err != nil {
				log.Printf("[STATUS] fallback API %s (%s:%d) failed: %v", strings.TrimSpace(api.Name), host, port, err)
				data = nil
			}
			select {
			case results <- data:
			case <-fallbackCtx.Done():
			}
		}()
	}
	var offlineFallback map[string]any
	for range apis {
		select {
		case result := <-results:
			if result != nil {
				if online, _ := result["online"].(bool); online {
					return result
				}
				if offlineFallback == nil {
					offlineFallback = result
				}
			}
		case <-fallbackCtx.Done():
			return offlineFallback
		}
	}
	return offlineFallback
}

func (s *Server) fetchStatusAPI(ctx context.Context, api StatusAPIConfig, host string, port int, omitPortForSRV bool) (map[string]any, error) {
	name := strings.TrimSpace(api.Name)
	if name == "" {
		name = "status-api"
	}
	target, err := expandStatusURLWithOptions(api.URLTemplate, host, port, omitPortForSRV)
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("User-Agent", "gbcserver-go/"+version.Current)
	request.Header.Set("Accept", "application/json")
	started := time.Now()
	client := s.statusHTTPClient
	if client == nil {
		safeTransport := newSafeOutboundTransport(false, "已拦截私网或本机状态 API 目标")
		defer safeTransport.CloseIdleConnections()
		client = &http.Client{Transport: safeTransport}
	}
	clientCopy := *client
	clientCopy.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	}
	response, err := clientCopy.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("%s 返回 HTTP %d", name, response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 2*1024*1024+1))
	if err != nil {
		return nil, err
	}
	if len(body) > 2*1024*1024 {
		return nil, errors.New("状态 API 响应过大")
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, err
	}
	data, err := parseStatusAPIResponse(name, payload)
	if err != nil {
		return nil, err
	}
	data["source"] = name
	data["latencyMs"] = time.Since(started).Milliseconds()
	return data, nil
}

func expandStatusURLWithOptions(template, host string, port int, omitPortForSRV bool) (string, error) {
	template = strings.TrimSpace(template)
	if template == "" {
		return "", errors.New("状态 API URL 为空")
	}
	if !strings.HasPrefix(strings.ToLower(template), "https://") && !strings.HasPrefix(strings.ToLower(template), "http://") {
		return "", errors.New("状态 API URL 必须使用 HTTP 或 HTTPS")
	}
	hostValue := strings.TrimSpace(host)
	if hostValue == "" || port < 1 || port > 65535 {
		return "", errors.New("状态目标地址无效")
	}
	hostPath := url.PathEscape(hostValue)
	hostQuery := url.QueryEscape(hostValue)
	hostPort := hostPath + ":" + strconv.Itoa(port)
	if omitPortForSRV {
		hostPort = hostPath
	} else if strings.Contains(hostValue, ":") {
		hostPort = url.PathEscape(net.JoinHostPort(hostValue, strconv.Itoa(port)))
	}
	return strings.NewReplacer(
		"{hostport}", hostPort,
		"{host}", hostQuery,
		"{port}", strconv.Itoa(port),
	).Replace(template), nil
}

func parseStatusAPIResponse(name string, payload map[string]any) (map[string]any, error) {
	if payload == nil {
		return nil, errors.New("状态 API 返回空对象")
	}
	if statusAPITruthy(payload["error"]) && strings.Contains(strings.ToLower(name), "minetools") {
		errorText := statusAPIErrorText(payload)
		if errorText == "" {
			errorText = "状态 API 返回错误"
		}
		return nil, errors.New(errorText)
	}
	online, hasOnline := payload["online"].(bool)
	if !hasOnline {
		// api.minetools.eu 没有 online 字段；旧 Node 版本以没有 error 视为在线。
		online = strings.Contains(strings.ToLower(name), "minetools") && payload["error"] == nil
	}
	players := map[string]int{"online": 0, "max": 0}
	if value, ok := payload["players"].(map[string]any); ok {
		players["online"] = statusNumber(value["online"])
		if players["online"] == 0 {
			players["online"] = statusNumber(value["now"])
		}
		players["max"] = statusNumber(value["max"])
	} else {
		players["online"] = statusNumber(payload["players"])
	}
	version := statusVersionText(payload["version"])
	if value, ok := payload["server"].(map[string]any); ok && version == "" {
		version = statusText(value["name"])
	}
	motd := statusText(payload["motd"])
	if motd == "" {
		motd = statusText(payload["description"])
	}
	data := map[string]any{
		"online":  online,
		"players": players,
		"version": cleanStatusText(version),
		"motd":    cleanStatusText(motd),
	}
	if !online {
		errorText := statusAPIErrorText(payload)
		if errorText != "" {
			data["error"] = errorText
		}
	}
	if data["version"] == "" {
		data["version"] = "未知"
	}
	return data, nil
}

func statusAPITruthy(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case bool:
		return typed
	case string:
		return typed != ""
	case float64:
		return typed != 0
	case int:
		return typed != 0
	case int64:
		return typed != 0
	default:
		return true
	}
}

func statusVersionText(value any) string {
	if object, ok := value.(map[string]any); ok {
		if text := statusText(object); text != "" {
			return text
		}
		encoded, err := json.Marshal(object)
		if err == nil {
			return string(encoded)
		}
	}
	return statusText(value)
}

func statusAPIErrorText(payload map[string]any) string {
	if payload == nil {
		return ""
	}
	if text := cleanStatusText(statusText(payload["error"])); text != "" {
		return text
	}
	if statusAPITruthy(payload["error"]) {
		encoded, err := json.Marshal(payload["error"])
		if err == nil {
			return cleanStatusText(string(encoded))
		}
	}
	debug, ok := payload["debug"].(map[string]any)
	if !ok {
		return ""
	}
	if text := cleanStatusText(statusText(debug["error"])); text != "" {
		return text
	}
	if values, ok := debug["error"].(map[string]any); ok {
		keys := make([]string, 0, len(values))
		for key := range values {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, key := range keys {
			if text := cleanStatusText(statusText(values[key])); text != "" {
				parts = append(parts, text)
			}
		}
		return strings.Join(parts, "; ")
	}
	return ""
}

func statusNumber(value any) int {
	switch typed := value.(type) {
	case json.Number:
		parsed, _ := strconv.Atoi(typed.String())
		return maxStatusNumber(parsed)
	case float64:
		return maxStatusNumber(int(typed))
	case int:
		return maxStatusNumber(typed)
	case int64:
		return maxStatusNumber(int(typed))
	default:
		parsed, _ := strconv.Atoi(strings.TrimSpace(statusText(value)))
		return maxStatusNumber(parsed)
	}
}

func maxStatusNumber(value int) int {
	if value < 0 {
		return 0
	}
	return value
}

func statusText(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return typed
	case json.Number:
		return typed.String()
	case []any:
		parts := make([]string, 0, len(typed))
		for _, item := range typed {
			if text := statusText(item); text != "" {
				parts = append(parts, text)
			}
		}
		return strings.Join(parts, "\n")
	case map[string]any:
		if text := statusText(typed["clean"]); text != "" {
			return text
		}
		if text := statusText(typed["name"]); text != "" {
			return text
		}
		if text := statusText(typed["text"]); text != "" {
			return text
		}
		if text := statusText(typed["extra"]); text != "" {
			return text
		}
		return ""
	default:
		return fmt.Sprint(typed)
	}
}

func cleanStatusText(value string) string {
	runes := []rune(value)
	cleaned := make([]rune, 0, len(runes))
	for index := 0; index < len(runes); index++ {
		if runes[index] == '§' && index+1 < len(runes) {
			index++
			continue
		}
		if runes[index] < 32 && runes[index] != '\n' && runes[index] != '\t' {
			continue
		}
		cleaned = append(cleaned, runes[index])
	}
	lines := strings.Split(string(cleaned), "\n")
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		line = strings.Join(strings.Fields(line), " ")
		if line != "" {
			kept = append(kept, line)
		}
	}
	result := strings.Join(kept, "\n")
	if len([]rune(result)) > 300 {
		result = string([]rune(result)[:300])
	}
	return result
}

func statusProbeFailure(err error) map[string]any {
	if err != nil {
		log.Printf("[STATUS] direct status probe failed: %v", err)
	}
	return map[string]any{"online": false, "players": map[string]int{"online": 0, "max": 0}, "version": "未知", "motd": "", "source": "direct", "error": "状态检测失败"}
}

func buildStatusHandshake(host string, port int) []byte {
	payload := make([]byte, 0, 64)
	payload = append(payload, encodeVarInt(0)...)
	payload = append(payload, encodeVarInt(760)...)
	payload = append(payload, encodeString(host)...)
	var portBytes [2]byte
	binary.BigEndian.PutUint16(portBytes[:], uint16(port))
	payload = append(payload, portBytes[:]...)
	payload = append(payload, encodeVarInt(1)...)
	return payload
}

func writeStatusPacket(writer io.Writer, payload []byte) error {
	frame := append(encodeVarInt(len(payload)), payload...)
	_, err := writer.Write(frame)
	return err
}

func readStatusPacket(reader io.Reader) ([]byte, error) {
	length, err := readVarInt(reader)
	if err != nil {
		return nil, err
	}
	if length < 0 || length > 4*1024*1024 {
		return nil, errors.New("Minecraft status 数据包过大")
	}
	frame := make([]byte, length)
	_, err = io.ReadFull(reader, frame)
	return frame, err
}

func encodeVarInt(value int) []byte {
	if value < 0 {
		value = int(uint32(value))
	}
	encoded := make([]byte, 0, 5)
	for {
		current := byte(value & 0x7f)
		value >>= 7
		if value != 0 {
			current |= 0x80
		}
		encoded = append(encoded, current)
		if value == 0 {
			return encoded
		}
	}
}

func readVarInt(reader io.Reader) (int, error) {
	value := 0
	for shift := 0; shift < 35; shift += 7 {
		var single [1]byte
		if _, err := io.ReadFull(reader, single[:]); err != nil {
			return 0, err
		}
		current := single[0]
		value |= int(current&0x7f) << shift
		if current&0x80 == 0 {
			return value, nil
		}
	}
	return 0, errors.New("Minecraft VarInt 过长")
}

func encodeString(value string) []byte {
	data := []byte(value)
	return append(encodeVarInt(len(data)), data...)
}

const (
	maxMinecraftMOTDDepth = 32
	maxMinecraftMOTDNodes = 256
	maxMinecraftMOTDRunes = 4096
)

func minecraftDescription(raw json.RawMessage) string {
	var b strings.Builder
	nodes := 0
	runes := 0
	appendMinecraftDescription(&b, raw, 0, &nodes, &runes)
	return b.String()
}

func appendMinecraftDescription(b *strings.Builder, raw json.RawMessage, depth int, nodes, runes *int) {
	if depth > maxMinecraftMOTDDepth || *nodes >= maxMinecraftMOTDNodes || *runes >= maxMinecraftMOTDRunes {
		return
	}
	if len(raw) == 0 || string(raw) == "null" {
		return
	}
	*nodes++
	writeBounded := func(text string) {
		if text == "" || *runes >= maxMinecraftMOTDRunes {
			return
		}
		for _, r := range text {
			if *runes >= maxMinecraftMOTDRunes {
				break
			}
			b.WriteRune(r)
			*runes++
		}
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		writeBounded(text)
		return
	}
	var component struct {
		Text  string            `json:"text"`
		Extra []json.RawMessage `json:"extra"`
	}
	if json.Unmarshal(raw, &component) != nil {
		return
	}
	writeBounded(component.Text)
	for _, extra := range component.Extra {
		if *nodes >= maxMinecraftMOTDNodes || *runes >= maxMinecraftMOTDRunes {
			break
		}
		appendMinecraftDescription(b, extra, depth+1, nodes, runes)
	}
}

func decodeDataURL(value, requiredMime string, max int64) ([]byte, error) {
	parts := strings.SplitN(value, ",", 2)
	if len(parts) != 2 || !strings.HasPrefix(strings.ToLower(parts[0]), "data:") {
		return nil, errors.New("图片数据不合法")
	}
	meta := strings.TrimPrefix(strings.ToLower(parts[0]), "data:")
	semi := strings.Index(meta, ";")
	if semi < 0 || !strings.Contains(meta[semi:], "base64") {
		return nil, errors.New("图片数据不合法")
	}
	mimeType := meta[:semi]
	if requiredMime != "" && mimeType != requiredMime {
		return nil, errors.New("仅支持PNG格式头像（data:image/png;base64,...)")
	}
	decoded, err := base64.StdEncoding.DecodeString(parts[1])
	if err != nil || len(decoded) == 0 || int64(len(decoded)) > max {
		return nil, errors.New("图片数据不合法或过大")
	}
	return decoded, nil
}
func randomFilename(ext string) (string, error) {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]) + ext, nil
}
