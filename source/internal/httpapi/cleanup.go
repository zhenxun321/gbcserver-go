package httpapi

import (
	"context"
	"time"

	"gbcserver/source/internal/store"
)

const (
	defaultCleanupInterval       = 5 * time.Minute
	defaultDBMaintenanceInterval = 30 * time.Minute
	adminFailureWindow           = 10 * time.Minute
)

// StartBackgroundCleanup 按配置间隔后台清理过期会话、验证码、登录失败计数、TOTP 绑定态、状态缓存、排行榜/商城缓存与限流桶，
// 并定期执行 SQLite PASSIVE WAL checkpoint 与 PRAGMA optimize。
func (s *Server) StartBackgroundCleanup(ctx context.Context) {
	s.cleanupMu.Lock()
	if s.cleanupStarted {
		s.cleanupMu.Unlock()
		return
	}
	s.cleanupStarted = true
	s.cleanupMu.Unlock()

	interval := s.Config.CleanupInterval
	if interval <= 0 {
		interval = defaultCleanupInterval
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		lastMaintenance := time.Now()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				s.PruneExpiredState(now)
				if now.Sub(lastMaintenance) >= defaultDBMaintenanceInterval {
					_ = s.RunDBMaintenance(ctx)
					lastMaintenance = now
				}
			}
		}
	}()
}

// RunDBMaintenance 对主库执行非阻塞 PASSIVE WAL checkpoint 与 PRAGMA optimize，
// 防止高写入下 WAL 文件无界增长并保持查询规划器统计信息新鲜。
func (s *Server) RunDBMaintenance(ctx context.Context) error {
	if s == nil || s.DB == nil {
		return nil
	}
	maintCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := store.CheckpointWAL(maintCtx, s.DB, "PASSIVE"); err != nil {
		return err
	}
	_, err := s.DB.ExecContext(maintCtx, "PRAGMA optimize")
	return err
}

// PruneExpiredState 立即扫描并移除所有已过期的内存态条目，返回本次清理的条目总数。
func (s *Server) PruneExpiredState(now time.Time) int {
	removed := 0
	if s.sessions != nil {
		removed += s.sessions.Prune(now)
	}
	if s.adminSessions != nil {
		removed += s.adminSessions.Prune(now)
	}

	s.verificationMu.Lock()
	for key, record := range s.verifications {
		if !record.ExpiresAt.After(now) {
			delete(s.verifications, key)
			removed++
		}
	}
	s.verificationMu.Unlock()

	s.failureMu.Lock()
	for key, failure := range s.adminFailures {
		locked := failure.lockUntil.After(now)
		inWindow := now.Sub(failure.windowAt) <= adminFailureWindow
		if !locked && !inWindow {
			delete(s.adminFailures, key)
			removed++
		}
	}
	s.failureMu.Unlock()

	s.webFailureMu.Lock()
	for key, failure := range s.webLoginFailures {
		locked := failure.lockUntil.After(now)
		inWindow := now.Sub(failure.windowAt) <= webLoginFailureWindow
		if !locked && !inWindow {
			delete(s.webLoginFailures, key)
			removed++
		}
	}
	s.webFailureMu.Unlock()

	s.adminTOTPEnrollMu.Lock()
	for key, enrollment := range s.adminTOTPEnrollments {
		if !enrollment.ExpiresAt.After(now) {
			delete(s.adminTOTPEnrollments, key)
			removed++
		}
	}
	s.adminTOTPEnrollMu.Unlock()

	s.statusMu.Lock()
	for key, entry := range s.statusCache {
		if !entry.ExpiresAt.After(now) {
			delete(s.statusCache, key)
			removed++
		}
	}
	s.statusMu.Unlock()

	s.leaderboardMu.Lock()
	for key, entry := range s.leaderboardCache {
		if !entry.ExpiresAt.After(now) {
			delete(s.leaderboardCache, key)
			removed++
		}
	}
	s.leaderboardMu.Unlock()

	s.shopCacheMu.Lock()
	if len(s.shopCacheItemsJSON) > 0 && !s.shopCacheExpiresAt.After(now) {
		s.shopCacheItemsJSON = nil
		s.shopCacheExpiresAt = time.Time{}
		removed++
	}
	s.shopCacheMu.Unlock()

	if s.rateLimiter != nil {
		removed += s.rateLimiter.Prune(now)
	}
	return removed
}
