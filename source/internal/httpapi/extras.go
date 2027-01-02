package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"gbcserver/source/internal/imageutil"
	statusmod "gbcserver/source/internal/modules/status"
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

	oldAvatar, _, _ := s.account.AvatarFilename(r.Context(), username)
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
	if err := s.account.UpdateAvatar(r.Context(), username, name); err != nil {
		_ = os.Remove(path)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "上传失败"})
		return
	}
	cleanupPlayerAvatars(s.avatarDir, username, name, oldAvatar)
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
	serverID := strings.TrimSpace(paramString(params["serverId"]))
	port, err := strconv.Atoi(paramString(params["port"]))
	if name == "" || host == "" || err != nil || port < 1 || port > 65535 {
		writePlain(w, 400, "Invalid parameters")
		return
	}
	matched := false
	matchedServerID := ""
	hostMismatch := false
	sameHostTargets := 0
	for _, server := range s.Config.StatusServers {
		recordType, typeErr := NormalizeStatusRecordType(server.RecordType)
		if typeErr == nil && recordType != StatusRecordTypeSRV && server.Host == host {
			sameHostTargets++
		}
		if server.Name != name {
			continue
		}
		if serverID != "" && !strings.EqualFold(strings.TrimSpace(server.ServerID), serverID) {
			continue
		}
		if server.Host != host {
			hostMismatch = true
			continue
		}
		if typeErr == nil && recordType == StatusRecordTypeSRV {
			writePlain(w, 400, "SRV server uses DNS SRV resolution and does not accept port webhook updates")
			return
		}
		matched = true
		matchedServerID = strings.TrimSpace(server.ServerID)
	}
	if !matched {
		if hostMismatch {
			writePlain(w, 403, "Host mismatch")
			return
		}
		writePlain(w, 403, "Unknown server name")
		return
	}
	portKey := statusPortOverrideKey(matchedServerID, name)
	if err := s.status.UpdatePortOverride(r.Context(), portKey, host, port, sameHostTargets == 1); err != nil {
		writePlain(w, 500, "Internal Server Error")
		return
	}
	log.Printf("[PORT-WEBHOOK] updated name=%q serverId=%q host=%q port=%d remote=%s", name, matchedServerID, host, port, s.clientIP(r))
	if s.statusMonitorRunning() && s.isStatusMonitorEnabled(r.Context()) {
		targetKey := statusmod.BuildStableTargetKey(StatusRecordTypeA, matchedServerID, host, name, false)
		updatedTarget := statusTarget{
			Name:       name,
			Host:       host,
			Port:       port,
			RecordType: StatusRecordTypeA,
			ServerID:   matchedServerID,
			Key:        targetKey,
		}
		go func(target statusTarget) {
			probeCtx, cancel := context.WithTimeout(context.Background(), s.statusProbeTimeout(target))
			defer cancel()
			started := time.Now()
			data := s.probeStatusTargetSingleflight(probeCtx, target)
			if data == nil {
				return
			}
			if _, ok := data["latencyMs"]; !ok {
				data["latencyMs"] = time.Since(started).Milliseconds()
			}
			s.cacheStatus(target.Key, data)
			if err := s.persistStatusSample(probeCtx, target, data, time.Now()); err != nil {
				log.Printf("[PORT-WEBHOOK] async reprobe persist failed (%s): %v", target.Key, err)
			}
		}(updatedTarget)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"success":  true,
		"name":     name,
		"host":     host,
		"serverId": matchedServerID,
		"port":     port,
	})
}

func (s *Server) invalidateServerStatusResponse() {
	if s == nil || s.status == nil {
		return
	}
	s.status.InvalidateResponseCache()
}

func (s *Server) cachedServerStatusResponse() ([]byte, bool) {
	if s == nil || s.status == nil {
		return nil, false
	}
	return s.status.CachedResponse()
}

func (s *Server) storeServerStatusResponse(payload []byte, samplingInterval time.Duration) {
	if s == nil || s.status == nil {
		return
	}
	s.status.StoreResponse(payload, samplingInterval)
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
	targetData := make([]map[string]any, len(targets))
	targetCheckedAt := make([]int64, len(targets))
	missingIndices := make([]int, 0)
	for i, target := range targets {
		var data map[string]any
		checkedAt := int64(0)
		if s.statusMonitorRunning() {
			data, checkedAt, err = s.latestStatusSampleForTarget(r.Context(), target)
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
			missingIndices = append(missingIndices, i)
		} else {
			targetData[i] = data
			targetCheckedAt[i] = checkedAt
		}
	}
	if len(missingIndices) > 0 {
		workers := statusProbeWorkers
		if len(missingIndices) < workers {
			workers = len(missingIndices)
		}
		sem := make(chan struct{}, workers)
		var wg sync.WaitGroup
		for _, idx := range missingIndices {
			idx := idx
			target := targets[idx]
			wg.Add(1)
			sem <- struct{}{}
			go func() {
				defer wg.Done()
				defer func() { <-sem }()
				probeStarted := time.Now()
				data := s.probeStatusTargetSingleflight(r.Context(), target)
				if _, ok := data["latencyMs"]; !ok {
					data["latencyMs"] = time.Since(probeStarted).Milliseconds()
				}
				s.cacheStatus(target.Key, data)
				targetData[idx] = data
				targetCheckedAt[idx] = time.Now().UnixMilli()
			}()
		}
		wg.Wait()
	}
	serverNames := make(map[string]string)
	if s.DB != nil {
		if records, listErr := s.serverStore().List(r.Context(), false); listErr == nil {
			for _, rec := range records {
				if name := strings.TrimSpace(rec.Name); name != "" {
					serverNames[rec.ServerID] = name
				}
			}
		}
	}
	for i, target := range targets {
		data := targetData[i]
		checkedAt := targetCheckedAt[i]
		history, err := s.statusHistoryForTarget(r.Context(), target, now)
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
		if displayName := serverNames[target.ServerID]; displayName != "" {
			item["serverName"] = displayName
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
		"appVersion":         version.Current,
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
	if s == nil || s.status == nil {
		return nil
	}
	return s.status.CachedTarget(key)
}
func (s *Server) cacheStatus(key string, data map[string]any) {
	if s == nil || s.status == nil {
		return
	}
	s.status.SetCachedTarget(key, data)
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
	return s.status.ProbeTargetSingleflight(ctx, target, s.statusProbeOptions())
}

// probeStatus 先尝试 Minecraft TCP，再按配置顺序尝试第三方状态 API。
func (s *Server) probeStatus(ctx context.Context, host string, port int) map[string]any {
	return s.probeStatusTarget(ctx, statusTarget{Host: host, Port: port, RecordType: StatusRecordTypeA})
}

func (s *Server) probeStatusTarget(ctx context.Context, target statusTarget) map[string]any {
	return s.status.ProbeTarget(ctx, target, s.statusProbeOptions())
}

func (s *Server) probeStatusResult(ctx context.Context, dialHost string, dialPort int, handshakeHost string, omitPortForSRV bool) map[string]any {
	return s.status.ProbeResult(ctx, dialHost, dialPort, handshakeHost, omitPortForSRV, s.statusProbeOptions())
}

func (s *Server) probeDirectStatus(ctx context.Context, dialHost string, dialPort int, handshakeHost string) map[string]any {
	return s.status.ProbeDirect(ctx, dialHost, dialPort, handshakeHost, s.Config.StatusTimeout)
}

func (s *Server) probeStatusFallback(ctx context.Context, host string, port int, omitPortForSRV bool) map[string]any {
	return s.status.ProbeFallback(ctx, host, port, omitPortForSRV, s.statusProbeOptions())
}

const maxMinecraftMOTDDepth = statusmod.MaxMinecraftMOTDDepth

var (
	expandStatusURLWithOptions = statusmod.ExpandStatusURLWithOptions
	parseStatusAPIResponse     = statusmod.ParseStatusAPIResponse
	cleanStatusText            = statusmod.CleanStatusText
	minecraftDescription       = statusmod.MinecraftDescription
	readStatusPacket           = statusmod.ReadStatusPacket
	writeStatusPacket          = statusmod.WriteStatusPacket
	readVarInt                 = statusmod.ReadVarInt
	encodeVarInt               = statusmod.EncodeVarInt
	encodeString               = statusmod.EncodeString
)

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
