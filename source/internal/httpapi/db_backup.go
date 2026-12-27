package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"gbcserver/source/internal/store"
)

const (
	defaultDBBackupIntervalHours = 24
	defaultDBBackupKeepCount     = 7
	maxDBBackupCheckPollInterval = 10 * time.Minute
)

func (s *Server) dbBackupEnabled(ctx context.Context) bool {
	if snapshot, ok := s.runtimeConfigSnapshot(ctx); ok && snapshot.Backup.EnabledConfigured {
		return snapshot.Backup.Enabled
	}
	return s.isBoolConfigEnabled(ctx, "dbBackupEnabled", s.Config.DBBackupEnabled, s.Config.DBBackupEnabledExplicit, true)
}

func (s *Server) dbBackupIntervalHours(ctx context.Context) int {
	if snapshot, ok := s.runtimeConfigSnapshot(ctx); ok && snapshot.Backup.IntervalHoursConfigured {
		return snapshot.Backup.IntervalHours
	}
	if raw, ok, err := s.configStore.Get(ctx, "dbBackupIntervalHours"); err == nil && ok && strings.TrimSpace(raw) != "" {
		if hours, parseErr := strconv.Atoi(strings.TrimSpace(raw)); parseErr == nil && hours >= 1 && hours <= 720 {
			return hours
		}
	}
	if s.Config.DBBackupInterval >= time.Hour {
		hours := int(s.Config.DBBackupInterval / time.Hour)
		if hours >= 1 && hours <= 720 {
			return hours
		}
	}
	return defaultDBBackupIntervalHours
}

func (s *Server) dbBackupKeepCount(ctx context.Context) int {
	if snapshot, ok := s.runtimeConfigSnapshot(ctx); ok && snapshot.Backup.KeepCountConfigured {
		return snapshot.Backup.KeepCount
	}
	if raw, ok, err := s.configStore.Get(ctx, "dbBackupKeepCount"); err == nil && ok && strings.TrimSpace(raw) != "" {
		if count, parseErr := strconv.Atoi(strings.TrimSpace(raw)); parseErr == nil && count >= 1 && count <= 365 {
			return count
		}
	}
	if s.Config.DBBackupKeepCount >= 1 && s.Config.DBBackupKeepCount <= 365 {
		return s.Config.DBBackupKeepCount
	}
	return defaultDBBackupKeepCount
}

func resolveScopedSubdir(baseDir, rawSubdir, defaultRel string) (string, error) {
	if strings.ContainsAny(rawSubdir, "\r\n\x00") {
		return "", errors.New("目录路径包含非法字符")
	}
	baseDataDir := strings.TrimSpace(baseDir)
	if baseDataDir == "" {
		baseDataDir = "."
	}
	absBase, err := filepath.Abs(baseDataDir)
	if err != nil {
		return "", fmt.Errorf("解析数据目录失败: %w", err)
	}
	configured := strings.TrimSpace(rawSubdir)
	var candidate string
	if configured == "" {
		candidate = filepath.Join(absBase, defaultRel)
	} else if filepath.IsAbs(configured) {
		candidate = filepath.Clean(configured)
	} else {
		candidate = filepath.Join(absBase, configured)
	}
	absTarget, err := filepath.Abs(candidate)
	if err != nil {
		return "", fmt.Errorf("解析目录路径失败: %w", err)
	}
	if !isPathWithinBase(absBase, absTarget) {
		return "", errors.New("备份目录必须位于数据目录内")
	}
	realBase := absBase
	if resolved, evalErr := filepath.EvalSymlinks(absBase); evalErr == nil {
		realBase = resolved
	}
	ancestor := absTarget
	for {
		if _, statErr := os.Lstat(ancestor); statErr == nil {
			if realAncestor, evalErr := filepath.EvalSymlinks(ancestor); evalErr == nil {
				if !isPathWithinBase(realBase, realAncestor) {
					return "", errors.New("备份目录不得通过符号链接指向数据目录外部")
				}
			}
			break
		}
		parent := filepath.Dir(ancestor)
		if parent == ancestor {
			break
		}
		ancestor = parent
	}
	return absTarget, nil
}

func isPathWithinBase(base, target string) bool {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return false
	}
	return !filepath.IsAbs(rel)
}

func (s *Server) resolveBackupDir(ctx context.Context) (string, error) {
	configured := ""
	if raw, ok, err := s.configStore.Get(ctx, "dbBackupDir"); err == nil && ok {
		configured = strings.TrimSpace(raw)
	}
	if configured == "" {
		configured = strings.TrimSpace(s.Config.DBBackupDir)
	}
	baseDataDir := strings.TrimSpace(s.Config.DataDir)
	if baseDataDir == "" && strings.TrimSpace(s.staticDir) != "" {
		baseDataDir = filepath.Dir(s.staticDir)
	}
	return resolveScopedSubdir(baseDataDir, configured, "backups")
}

func (s *Server) shopItemImagesDir() string {
	if strings.TrimSpace(s.staticDir) == "" {
		return ""
	}
	return filepath.Join(s.staticDir, "items")
}

func (s *Server) resolvedDataDir() string {
	base := strings.TrimSpace(s.Config.DataDir)
	if base != "" {
		return base
	}
	if strings.TrimSpace(s.Config.DBPath) != "" && strings.TrimSpace(s.Config.DBPath) != ":memory:" {
		return filepath.Dir(s.Config.DBPath)
	}
	if strings.TrimSpace(s.staticDir) != "" {
		return filepath.Dir(s.staticDir)
	}
	return "."
}

// RunDatabaseBackup 立即执行一次在线热备（VACUUM INTO + 媒体文件 ZIP）并按保留份数清理旧备份。
func (s *Server) RunDatabaseBackup(ctx context.Context) (store.BackupInfo, int, error) {
	s.backupOpMu.Lock()
	defer s.backupOpMu.Unlock()

	backupDir, err := s.resolveBackupDir(ctx)
	if err != nil {
		s.recordBackupOutcome("", err)
		return store.BackupInfo{}, 0, err
	}
	info, _, err := store.CreateFullBackupZip(ctx, backupDir, store.ExportOptions{
		DBPath:      s.Config.DBPath,
		FallbackDB:  s.DB,
		AvatarDir:   s.avatarDir,
		ShopItemDir: s.shopItemImagesDir(),
		AppVersion:  s.currentAppVersion(),
		Now:         time.Now(),
	})
	if err != nil {
		s.recordBackupOutcome("", err)
		return store.BackupInfo{}, 0, err
	}
	keepCount := s.dbBackupKeepCount(ctx)
	pruned, pruneErr := store.PruneBackups(backupDir, keepCount)
	if pruneErr != nil {
		log.Printf("[BACKUP] 清理旧数据库备份时出错: %v", pruneErr)
	}
	s.recordBackupOutcome(info.Filename, nil)
	return info, pruned, nil
}

func (s *Server) recordBackupOutcome(filename string, err error) {
	s.backupMu.Lock()
	defer s.backupMu.Unlock()
	s.backupLastRunAt = time.Now().UnixMilli()
	if err != nil {
		s.backupLastError = err.Error()
		return
	}
	s.backupLastFile = filename
	s.backupLastError = ""
}

func (s *Server) latestBackupTime(ctx context.Context) time.Time {
	backupDir, err := s.resolveBackupDir(ctx)
	if err == nil {
		if items, listErr := store.ListBackups(backupDir); listErr == nil && len(items) > 0 {
			return time.UnixMilli(items[0].CreatedAt)
		}
	}
	s.backupMu.Lock()
	last := s.backupLastRunAt
	s.backupMu.Unlock()
	if last > 0 {
		return time.UnixMilli(last)
	}
	return time.Time{}
}

// StartDatabaseBackupScheduler 启动后台定时数据库自动备份协程。
func (s *Server) StartDatabaseBackupScheduler(ctx context.Context) {
	s.backupMu.Lock()
	if s.backupStarted {
		s.backupMu.Unlock()
		return
	}
	workerCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	s.backupStarted = true
	s.backupCancel = cancel
	s.backupDone = done
	s.backupMu.Unlock()

	go func() {
		defer func() {
			close(done)
			s.backupMu.Lock()
			if s.backupDone == done {
				s.backupStarted = false
				s.backupCancel = nil
				s.backupDone = nil
			}
			s.backupMu.Unlock()
		}()
		maybeRun := func() {
			if !s.dbBackupEnabled(workerCtx) {
				return
			}
			interval := time.Duration(s.dbBackupIntervalHours(workerCtx)) * time.Hour
			last := s.latestBackupTime(workerCtx)
			if !last.IsZero() && time.Since(last) < interval {
				return
			}
			backupCtx, backupCancel := context.WithTimeout(workerCtx, 2*time.Minute)
			info, pruned, err := s.RunDatabaseBackup(backupCtx)
			backupCancel()
			if err != nil {
				log.Printf("[BACKUP] 自动备份数据库失败: %v", err)
				return
			}
			log.Printf("[BACKUP] 自动备份数据库完成: %s (%d bytes, 清理旧备份 %d 份)", info.Filename, info.SizeBytes, pruned)
		}

		// 启动后延迟 5 秒检查一次，避免阻塞主进程启动。
		select {
		case <-workerCtx.Done():
			return
		case <-time.After(5 * time.Second):
			maybeRun()
		}

		for {
			interval := time.Duration(s.dbBackupIntervalHours(workerCtx)) * time.Hour
			wait := interval
			if wait > maxDBBackupCheckPollInterval {
				wait = maxDBBackupCheckPollInterval
			}
			if wait < time.Minute {
				wait = time.Minute
			}
			timer := time.NewTimer(wait)
			select {
			case <-workerCtx.Done():
				timer.Stop()
				return
			case <-timer.C:
				maybeRun()
			}
		}
	}()
}

// StopDatabaseBackupScheduler 优雅停止后台定时数据库备份 Worker 并等待其退出。
func (s *Server) StopDatabaseBackupScheduler(ctx context.Context) error {
	if s == nil {
		return nil
	}
	s.backupMu.Lock()
	cancel := s.backupCancel
	done := s.backupDone
	s.backupMu.Unlock()
	if cancel == nil || done == nil {
		return nil
	}
	cancel()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Server) buildBackupListPayload(ctx context.Context) (map[string]any, error) {
	backupDir, err := s.resolveBackupDir(ctx)
	if err != nil {
		return nil, err
	}
	items, err := store.ListBackups(backupDir)
	if err != nil {
		return nil, err
	}
	s.backupMu.Lock()
	lastRunAt := s.backupLastRunAt
	lastFile := s.backupLastFile
	lastError := s.backupLastError
	s.backupMu.Unlock()
	if lastRunAt == 0 && len(items) > 0 {
		lastRunAt = items[0].CreatedAt
		lastFile = items[0].Filename
	}
	return map[string]any{
		"success":       true,
		"enabled":       s.dbBackupEnabled(ctx),
		"intervalHours": s.dbBackupIntervalHours(ctx),
		"keepCount":     s.dbBackupKeepCount(ctx),
		"backupDir":     backupDir,
		"lastRunAt":     lastRunAt,
		"lastFile":      lastFile,
		"lastError":     lastError,
		"items":         items,
	}, nil
}

func (s *Server) requireAdminAuth(w http.ResponseWriter, r *http.Request) bool {
	_, ok := s.authenticateAdminRequest(w, r, adminScopeBackups)
	return ok
}

func decodeBackupFilename(w http.ResponseWriter, r *http.Request) (string, bool) {
	rawBody, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8*1024))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "请求体无效"})
		return "", false
	}
	var payload struct {
		Filename string `json:"filename"`
	}
	if err := json.Unmarshal(rawBody, &payload); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "请求格式错误"})
		return "", false
	}
	return payload.Filename, true
}

func (s *Server) handleAdminBackupsList(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.allowPOSTOrLegacy(w, r, http.MethodGet) {
		return
	}
	if !s.requireAdminAuth(w, r) {
		return
	}
	payload, err := s.buildBackupListPayload(r.Context())
	if err != nil {
		log.Printf("[BACKUP] list backups failed: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "读取备份列表失败"})
		return
	}
	writeJSON(w, http.StatusOK, payload)
}

func (s *Server) handleAdminBackupsCreate(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"success": false, "message": "请使用 POST 请求"})
		return
	}
	if !s.requireAdminAuth(w, r) {
		return
	}
	info, pruned, err := s.RunDatabaseBackup(r.Context())
	if err != nil {
		log.Printf("[BACKUP] create backup failed: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "创建数据库备份失败"})
		return
	}
	payload, listErr := s.buildBackupListPayload(r.Context())
	if listErr != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"success": true,
			"message": "数据库备份已创建",
			"item":    info,
			"pruned":  pruned,
		})
		return
	}
	payload["message"] = "数据库备份已创建"
	payload["item"] = info
	payload["pruned"] = pruned
	writeJSON(w, http.StatusOK, payload)
}

func (s *Server) handleAdminBackupsDownload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"success": false, "message": "请使用 POST 请求"})
		return
	}
	if !s.requireAdminAuth(w, r) {
		return
	}
	filename, ok := decodeBackupFilename(w, r)
	if !ok {
		return
	}
	backupDir, err := s.resolveBackupDir(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "解析备份目录失败"})
		return
	}
	fullPath, err := store.ResolveBackupFilePath(backupDir, filename)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, os.ErrNotExist) {
			status = http.StatusNotFound
		}
		writeJSON(w, status, map[string]any{"success": false, "message": "备份文件不存在或文件名无效"})
		return
	}
	file, err := os.Open(fullPath)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "打开备份文件失败"})
		return
	}
	defer file.Close()
	stat, err := file.Stat()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "读取备份文件信息失败"})
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filepath.Base(fullPath)))
	w.Header().Set("Content-Length", strconv.FormatInt(stat.Size(), 10))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, file)
}

func (s *Server) handleAdminBackupsDelete(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"success": false, "message": "请使用 POST 请求"})
		return
	}
	if !s.requireAdminAuth(w, r) {
		return
	}
	filename, ok := decodeBackupFilename(w, r)
	if !ok {
		return
	}
	backupDir, err := s.resolveBackupDir(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "解析备份目录失败"})
		return
	}
	if err := store.DeleteBackup(backupDir, filename); err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, os.ErrNotExist) {
			status = http.StatusNotFound
		}
		log.Printf("[BACKUP] delete backup %q failed: %v", filename, err)
		writeJSON(w, status, map[string]any{"success": false, "message": "删除备份失败"})
		return
	}
	resp, listErr := s.buildBackupListPayload(r.Context())
	if listErr != nil {
		writeJSON(w, http.StatusOK, map[string]any{"success": true, "message": "备份已删除"})
		return
	}
	resp["message"] = "备份已删除"
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleAdminBackupsExport(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"success": false, "message": "请使用 POST 请求"})
		return
	}
	if !s.requireAdminAuth(w, r) {
		return
	}

	dbOnly := false
	if r.Body != nil {
		rawBody, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8*1024))
		if err == nil && strings.TrimSpace(string(rawBody)) != "" {
			var payload struct {
				DBOnly bool `json:"dbOnly"`
			}
			if json.Unmarshal(rawBody, &payload) == nil {
				dbOnly = payload.DBOnly
			}
		}
	}

	s.backupOpMu.Lock()
	backupDir, err := s.resolveBackupDir(r.Context())
	if err != nil {
		s.backupOpMu.Unlock()
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "解析备份目录失败"})
		return
	}
	if err := os.MkdirAll(backupDir, 0o750); err != nil {
		s.backupOpMu.Unlock()
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "创建备份目录失败"})
		return
	}
	now := time.Now()
	tmpFile, err := os.CreateTemp(backupDir, ".gbcserver-export-*.zip")
	if err != nil {
		s.backupOpMu.Unlock()
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "创建临时导出文件失败"})
		return
	}
	tmpPath := tmpFile.Name()
	_ = tmpFile.Close()
	_ = os.Remove(tmpPath)
	defer func() { _ = os.Remove(tmpPath) }()

	_, _, err = store.ExportBackupToFile(r.Context(), tmpPath, store.ExportOptions{
		DBPath:      s.Config.DBPath,
		FallbackDB:  s.DB,
		AvatarDir:   s.avatarDir,
		ShopItemDir: s.shopItemImagesDir(),
		AppVersion:  s.currentAppVersion(),
		DBOnly:      dbOnly,
		Now:         now,
	})
	s.backupOpMu.Unlock()
	if err != nil {
		log.Printf("[BACKUP] export backup failed: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "导出备份失败"})
		return
	}

	file, err := os.Open(tmpPath)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "打开导出文件失败"})
		return
	}
	defer file.Close()
	stat, err := file.Stat()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "读取导出文件信息失败"})
		return
	}
	suffix := "full"
	if dbOnly {
		suffix = "db"
	}
	downloadName := fmt.Sprintf("gbcserver-export-%s-%s.zip", suffix, now.Format("20060102-150405"))
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, downloadName))
	w.Header().Set("Content-Length", strconv.FormatInt(stat.Size(), 10))
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, file)
}

func (s *Server) handleAdminBackupsImport(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"success": false, "message": "请使用 POST 请求"})
		return
	}
	if _, ok := s.requireWebAdminSessionOnly(w, r); !ok {
		return
	}
	if s.Config.AdminControl == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"success": false, "message": "当前启动方式不支持在线导入恢复，请使用 gbcserver backup import 命令"})
		return
	}

	s.backupOpMu.Lock()
	defer s.backupOpMu.Unlock()

	backupDir, err := s.resolveBackupDir(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "解析备份目录失败"})
		return
	}
	if err := os.MkdirAll(backupDir, 0o750); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "创建备份目录失败"})
		return
	}

	var srcArchivePath string
	var cleanupUpload string
	defer func() {
		if cleanupUpload != "" {
			_ = os.Remove(cleanupUpload)
		}
	}()

	contentType := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if strings.HasPrefix(contentType, "multipart/form-data") {
		r.Body = http.MaxBytesReader(w, r.Body, 256*1024*1024)
		if err := r.ParseMultipartForm(32 << 20); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "解析上传备份文件失败（文件可能超过 256MB 上限）"})
			return
		}
		if r.MultipartForm != nil {
			defer func() { _ = r.MultipartForm.RemoveAll() }()
		}
		uploaded, _, err := r.FormFile("file")
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "请选择要导入的 .zip 或 .db 备份文件"})
			return
		}
		defer uploaded.Close()

		tmpUpload, err := os.CreateTemp(backupDir, ".gbcserver-upload-*")
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "创建临时上传文件失败"})
			return
		}
		cleanupUpload = tmpUpload.Name()
		if _, err := io.Copy(tmpUpload, uploaded); err != nil {
			_ = tmpUpload.Close()
			writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "保存上传备份文件失败"})
			return
		}
		if err := tmpUpload.Sync(); err != nil {
			_ = tmpUpload.Close()
			writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "写入上传备份文件失败"})
			return
		}
		_ = tmpUpload.Close()
		srcArchivePath = cleanupUpload
	} else {
		filename, ok := decodeBackupFilename(w, r)
		if !ok {
			return
		}
		resolved, err := store.ResolveBackupFilePath(backupDir, filename)
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, os.ErrNotExist) {
				status = http.StatusNotFound
			}
			writeJSON(w, status, map[string]any{"success": false, "message": "备份文件不存在或文件名无效"})
			return
		}
		srcArchivePath = resolved
	}

	stageCtx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	staged, err := store.StageBackupImport(stageCtx, srcArchivePath, backupDir)
	if err != nil {
		log.Printf("[BACKUP] stage import failed: %v", err)
		writeJSON(w, http.StatusBadRequest, map[string]any{"success": false, "message": "备份校验失败：" + err.Error()})
		return
	}

	// 导入前自动生成一份当前完整数据的安全备份。
	preBackup, _, preErr := store.CreateFullBackupZip(stageCtx, backupDir, store.ExportOptions{
		DBPath:      s.Config.DBPath,
		FallbackDB:  s.DB,
		AvatarDir:   s.avatarDir,
		ShopItemDir: s.shopItemImagesDir(),
		AppVersion:  s.currentAppVersion(),
		Now:         time.Now(),
	})
	if preErr != nil {
		_ = os.RemoveAll(staged.StageDir)
		log.Printf("[BACKUP] pre-import backup failed: %v", preErr)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "导入前自动备份当前数据失败，已中止导入"})
		return
	}
	staged.PreImportBackupZip = preBackup.Filename

	dataDir := s.resolvedDataDir()
	if err := store.WritePendingImport(dataDir, staged); err != nil {
		_ = os.RemoveAll(staged.StageDir)
		log.Printf("[BACKUP] write pending import failed: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "message": "保存导入任务失败"})
		return
	}

	writeJSON(w, http.StatusAccepted, map[string]any{
		"success":         true,
		"message":         "备份校验通过，已自动备份当前数据并正在应用恢复与重载服务，请稍候刷新页面",
		"preImportBackup": preBackup.Filename,
		"sourceSchema":    staged.SourceSchema,
		"migratedSchema":  staged.MigratedToSchema,
		"hasAvatars":      staged.HasAvatars,
		"avatarCount":     staged.AvatarCount,
		"hasShopItems":    staged.HasShopItems,
		"shopItemCount":   staged.ShopItemCount,
	})
	_ = http.NewResponseController(w).Flush()
	go func() {
		if err := s.Config.AdminControl("reload"); err != nil {
			log.Printf("[BACKUP] trigger reload after import failed: %v", err)
		}
	}()
}
