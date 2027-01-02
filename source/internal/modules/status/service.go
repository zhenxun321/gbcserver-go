package status

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultHistoryWindow 是 7 天可用率统计窗口。
	DefaultHistoryWindow = 7 * 24 * time.Hour
	// DefaultHistoryLimit 是单线路返回的历史采样点上限。
	DefaultHistoryLimit = 60
	// MinMonitorInterval 是状态监控允许的最小轮询间隔。
	MinMonitorInterval = 5 * time.Second
	// MaxMonitorInterval 是状态监控允许的最大轮询间隔。
	MaxMonitorInterval = 24 * time.Hour
)

// Target 描述一个状态探测目标的完整元信息与持久化标识。
type Target struct {
	Name           string
	Host           string
	Port           int
	RecordType     string
	ServerID       string
	Key            string
	LegacyKey      string
	Online         bool
	ResolvedHost   string
	ResolvedPort   int
	ResolvedViaSRV bool
}

// BuildStableTargetKey 生成不随动态端口变更的稳定采样主键，并在多服/同名场景下保持唯一。
func BuildStableTargetKey(recordType, serverID, host, name string, duplicateSRVHost bool) string {
	srvID := strings.ToLower(strings.TrimSpace(serverID))
	cleanHost := strings.ToLower(strings.TrimSpace(host))
	cleanName := strings.TrimSpace(name)
	if recordType == RecordTypeSRV {
		if srvID == "" && !duplicateSRVHost {
			return "srv:" + cleanHost
		}
		return "srv:" + srvID + ":" + cleanHost + ":" + cleanName
	}
	if srvID == "" {
		return "line:" + cleanHost + ":" + cleanName
	}
	return "line:" + srvID + ":" + cleanHost + ":" + cleanName
}

// PortOverrideKey 生成 ports 表的线路覆盖键，支持多服下区分同名线路。
func PortOverrideKey(serverID, name string) string {
	srvID := strings.ToLower(strings.TrimSpace(serverID))
	cleanName := strings.TrimSpace(name)
	if srvID == "" {
		return cleanName
	}
	return "srv:" + srvID + ":" + cleanName
}

// HistoryPoint 表示单次历史采样点。
type HistoryPoint struct {
	Online    bool  `json:"online"`
	CheckedAt int64 `json:"checkedAt"`
}

// HistorySummary 表示单线路 7 天可用率与近期采样序列。
type HistorySummary struct {
	AvailabilityPercent float64        `json:"availabilityPercent"`
	SampleCount7d       int            `json:"sampleCount7d"`
	Samples             []HistoryPoint `json:"samples"`
}

// WorkerStats 描述状态监控后台任务的可观测运行状态。
type WorkerStats struct {
	Running       bool
	StartedAt     int64
	LastSampleAt  int64
	LastError     string
	ConsecutiveOK int
}

// MonitorHooks 提供状态监控 Worker 运行时所需的配置读取与单轮采样回调。
type MonitorHooks struct {
	IsEnabled func(ctx context.Context) bool
	Interval  func(ctx context.Context) time.Duration
	Sample    func(ctx context.Context) error
}

type cacheEntry struct {
	data      map[string]any
	expiresAt time.Time
}

type flightCall struct {
	done chan struct{}
	data map[string]any
}

// Service 拥有状态探测缓存、响应缓存、并发 singleflight、样本存储及监控 Worker 生命周期。
type Service struct {
	db       *sql.DB
	readDB   *sql.DB
	cacheTTL time.Duration
	nowFn    func() time.Time

	httpMu     sync.RWMutex
	httpClient *http.Client

	cacheMu sync.Mutex
	cache   map[string]cacheEntry

	respMu        sync.RWMutex
	respJSON      []byte
	respExpiresAt time.Time

	flightMu sync.Mutex
	flights  map[string]*flightCall

	workerMu       sync.Mutex
	workerRunning  bool
	workerStarted  int64
	workerLastAt   int64
	workerLastErr  string
	workerOKStreak int
	workerResetCh  chan struct{}
	workerCancel   context.CancelFunc
	workerDone     chan struct{}

	alertDeliveryMu   sync.RWMutex
	lastAlertDelivery *AlertDeliveryStatus
}

// NewService 创建独立的状态模块服务。
func NewService(db, readDB *sql.DB, cacheTTL time.Duration, httpClient *http.Client) *Service {
	if cacheTTL <= 0 {
		cacheTTL = 15 * time.Second
	}
	return &Service{
		db:         db,
		readDB:     readDB,
		cacheTTL:   cacheTTL,
		nowFn:      time.Now,
		httpClient: httpClient,
		cache:      make(map[string]cacheEntry),
		flights:    make(map[string]*flightCall),
	}
}

// Name 返回后台 Worker 名称。
func (s *Service) Name() string {
	return "status_monitor"
}

func (s *Service) now() time.Time {
	if s != nil && s.nowFn != nil {
		return s.nowFn()
	}
	return time.Now()
}

func (s *Service) reader() *sql.DB {
	if s.readDB != nil {
		return s.readDB
	}
	return s.db
}

// HTTPClient 返回状态模块专属的外部探测 HTTP 客户端。
func (s *Service) HTTPClient() *http.Client {
	if s == nil {
		return http.DefaultClient
	}
	s.httpMu.RLock()
	client := s.httpClient
	s.httpMu.RUnlock()
	if client != nil {
		return client
	}
	return http.DefaultClient
}

// SetHTTPClient 替换状态探测 HTTP 客户端（常用于测试注入桩服务）。
func (s *Service) SetHTTPClient(client *http.Client) {
	if s == nil {
		return
	}
	s.httpMu.Lock()
	s.httpClient = client
	s.httpMu.Unlock()
}

// CachedTarget 读取未过期的单线路探测缓存。
func (s *Service) CachedTarget(key string) map[string]any {
	if s == nil {
		return nil
	}
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	entry, ok := s.cache[key]
	if ok && s.now().Before(entry.expiresAt) {
		return CloneMap(entry.data)
	}
	return nil
}

// SetCachedTarget 写入单线路探测缓存（带默认 TTL）。
func (s *Service) SetCachedTarget(key string, data map[string]any) {
	s.SetCachedTargetWithExpiry(key, data, s.now().Add(s.cacheTTL))
}

// SetCachedTargetWithExpiry 写入指定过期时间的单线路探测缓存。
func (s *Service) SetCachedTargetWithExpiry(key string, data map[string]any, expiresAt time.Time) {
	if s == nil {
		return
	}
	s.cacheMu.Lock()
	s.cache[key] = cacheEntry{data: CloneMap(data), expiresAt: expiresAt}
	s.cacheMu.Unlock()
}

// CachedTargetCount 返回当前内存中的探测缓存条目数。
func (s *Service) CachedTargetCount() int {
	if s == nil {
		return 0
	}
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	return len(s.cache)
}

// PruneExpiredCache 清理已过期的单线路探测缓存并返回清理数量。
func (s *Service) PruneExpiredCache(now time.Time) int {
	if s == nil {
		return 0
	}
	removed := 0
	s.cacheMu.Lock()
	for key, entry := range s.cache {
		if !entry.expiresAt.After(now) {
			delete(s.cache, key)
			removed++
		}
	}
	s.cacheMu.Unlock()
	return removed
}

// InvalidateTargetCache 清空全部单线路探测内存缓存（如端口更新后立即生效）。
func (s *Service) InvalidateTargetCache() {
	if s == nil {
		return
	}
	s.cacheMu.Lock()
	clear(s.cache)
	s.cacheMu.Unlock()
}

// InvalidateResponseCache 失效整页状态响应 JSON 缓存。
func (s *Service) InvalidateResponseCache() {
	if s == nil {
		return
	}
	s.respMu.Lock()
	s.respJSON = nil
	s.respExpiresAt = time.Time{}
	s.respMu.Unlock()
}

// CachedResponse 读取未过期的整页状态响应 JSON。
func (s *Service) CachedResponse() ([]byte, bool) {
	if s == nil {
		return nil, false
	}
	s.respMu.RLock()
	defer s.respMu.RUnlock()
	if len(s.respJSON) > 0 && s.now().Before(s.respExpiresAt) {
		return s.respJSON, true
	}
	return nil, false
}

// StoreResponse 写入整页状态响应 JSON，并按配置 TTL 与采样间隔取较小值。
func (s *Service) StoreResponse(payload []byte, samplingInterval time.Duration) {
	if s == nil {
		return
	}
	ttl := s.cacheTTL
	if ttl <= 0 || ttl > 15*time.Second {
		ttl = 15 * time.Second
	}
	if samplingInterval > 0 && ttl > samplingInterval {
		ttl = samplingInterval
	}
	s.respMu.Lock()
	s.respJSON = payload
	s.respExpiresAt = s.now().Add(ttl)
	s.respMu.Unlock()
}

// ResponseCacheExpiresAt 返回当前整页状态响应缓存的过期时间。
func (s *Service) ResponseCacheExpiresAt() time.Time {
	if s == nil {
		return time.Time{}
	}
	s.respMu.RLock()
	defer s.respMu.RUnlock()
	return s.respExpiresAt
}

// DoSingleflight 合并对同一线路键的并发冷启动探测，避免缓存未命中时产生放大。
func (s *Service) DoSingleflight(ctx context.Context, key string, timeout time.Duration, fn func(probeCtx context.Context) map[string]any) map[string]any {
	if s == nil || key == "" {
		return fn(ctx)
	}
	s.flightMu.Lock()
	if s.flights == nil {
		s.flights = make(map[string]*flightCall)
	}
	if existing, ok := s.flights[key]; ok {
		s.flightMu.Unlock()
		select {
		case <-existing.done:
			return CloneMap(existing.data)
		case <-ctx.Done():
			return map[string]any{"online": false, "error": "状态探测取消"}
		}
	}
	call := &flightCall{done: make(chan struct{})}
	s.flights[key] = call
	s.flightMu.Unlock()

	probeCtx, cancel := context.WithTimeout(context.Background(), timeout)
	data := fn(probeCtx)
	cancel()

	call.data = data
	s.flightMu.Lock()
	delete(s.flights, key)
	close(call.done)
	s.flightMu.Unlock()

	return CloneMap(data)
}

// StartMonitor 启动后台状态监控 Worker；重复启动安全忽略。
func (s *Service) StartMonitor(ctx context.Context, hooks MonitorHooks) error {
	if s == nil {
		return errors.New("status service 未初始化")
	}
	s.workerMu.Lock()
	if s.workerRunning {
		s.workerMu.Unlock()
		return nil
	}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	if s.workerResetCh == nil {
		s.workerResetCh = make(chan struct{}, 1)
	}
	resetCh := s.workerResetCh
	s.workerRunning = true
	s.workerStarted = s.now().UnixMilli()
	s.workerCancel = cancel
	s.workerDone = done
	s.workerMu.Unlock()

	go s.runMonitorLoop(runCtx, resetCh, done, hooks)
	return nil
}

// StopMonitor 优雅停止后台状态监控 Worker 并等待退出或超时。
func (s *Service) StopMonitor(ctx context.Context) error {
	if s == nil {
		return nil
	}
	s.workerMu.Lock()
	cancel := s.workerCancel
	done := s.workerDone
	s.workerMu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done == nil {
		return nil
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// MonitorRunning 返回状态监控 Worker 是否处于运行状态。
func (s *Service) MonitorRunning() bool {
	if s == nil {
		return false
	}
	s.workerMu.Lock()
	defer s.workerMu.Unlock()
	return s.workerRunning
}

// MonitorStartedAt 返回状态监控 Worker 启动时间戳（毫秒）。
func (s *Service) MonitorStartedAt() int64 {
	if s == nil {
		return 0
	}
	s.workerMu.Lock()
	defer s.workerMu.Unlock()
	return s.workerStarted
}

// SetMonitorStateForTest 供白盒测试模拟监控运行态与配置重置通道。
func (s *Service) SetMonitorStateForTest(running bool, startedAt int64) <-chan struct{} {
	s.workerMu.Lock()
	defer s.workerMu.Unlock()
	s.workerRunning = running
	if startedAt > 0 {
		s.workerStarted = startedAt
	}
	if s.workerResetCh == nil {
		s.workerResetCh = make(chan struct{}, 1)
	}
	return s.workerResetCh
}

// NotifyConfigChanged 通知后台监控循环重新计算轮询间隔。
func (s *Service) NotifyConfigChanged() {
	if s == nil {
		return
	}
	s.workerMu.Lock()
	ch := s.workerResetCh
	s.workerMu.Unlock()
	if ch == nil {
		return
	}
	select {
	case ch <- struct{}{}:
	default:
	}
}

// Stats 返回状态监控 Worker 的可观测快照。
func (s *Service) Stats() WorkerStats {
	if s == nil {
		return WorkerStats{}
	}
	s.workerMu.Lock()
	defer s.workerMu.Unlock()
	return WorkerStats{
		Running:       s.workerRunning,
		StartedAt:     s.workerStarted,
		LastSampleAt:  s.workerLastAt,
		LastError:     s.workerLastErr,
		ConsecutiveOK: s.workerOKStreak,
	}
}

func (s *Service) runMonitorLoop(ctx context.Context, resetCh <-chan struct{}, done chan struct{}, hooks MonitorHooks) {
	defer func() {
		s.workerMu.Lock()
		s.workerRunning = false
		s.workerCancel = nil
		s.workerDone = nil
		s.workerMu.Unlock()
		close(done)
	}()

	timer := time.NewTimer(time.Hour)
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	defer timer.Stop()

	var lastSampleAt time.Time
	for {
		enabled := hooks.IsEnabled == nil || hooks.IsEnabled(ctx)
		if enabled && hooks.Sample != nil {
			err := hooks.Sample(ctx)
			now := s.now()
			s.workerMu.Lock()
			s.workerLastAt = now.UnixMilli()
			if err != nil && !errors.Is(err, context.Canceled) {
				s.workerLastErr = err.Error()
				s.workerOKStreak = 0
			} else if err == nil {
				s.workerLastErr = ""
				s.workerOKStreak++
			}
			s.workerMu.Unlock()
			if err != nil && !errors.Is(err, context.Canceled) {
				log.Printf("状态监控采样失败: %v", err)
			}
			lastSampleAt = now
		}

		for {
			interval := time.Minute
			if hooks.Interval != nil {
				if candidate := hooks.Interval(ctx); candidate >= MinMonitorInterval && candidate <= MaxMonitorInterval {
					interval = candidate
				}
			}
			wait := interval
			if !lastSampleAt.IsZero() {
				elapsed := time.Since(lastSampleAt)
				if elapsed >= interval {
					wait = 0
				} else {
					wait = interval - elapsed
				}
			}
			if wait <= 0 {
				break
			}
			timer.Reset(wait)
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				goto nextSample
			case <-resetCh:
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				if lastSampleAt.IsZero() && (hooks.IsEnabled == nil || hooks.IsEnabled(ctx)) {
					goto nextSample
				}
				continue
			}
		}
	nextSample:
	}
}

// PersistSample 持久化单次探测样本，并压缩上一条历史样本的 status_json 体积。
func (s *Service) PersistSample(ctx context.Context, target Target, data map[string]any, checkedAt time.Time) error {
	if s == nil || s.db == nil {
		return errors.New("status service 数据库未初始化")
	}
	online, _ := data["online"].(bool)
	latency, hasLatency := latencyValue(data["latencyMs"])
	stored := make(map[string]any, 11)
	for _, key := range []string{"online", "players", "version", "motd", "source", "error", "recordType", "resolvedHost", "resolvedPort", "resolvedViaSRV"} {
		if value, exists := data[key]; exists {
			stored[key] = value
		}
	}
	if hasLatency {
		stored["latencyMs"] = latency
	}
	payload, err := json.Marshal(stored)
	if err != nil {
		return err
	}
	var latencyVal any
	if hasLatency {
		latencyVal = latency
	}
	samplePort := target.Port
	if resolvedPort, ok := IntValue(data["resolvedPort"]); ok && resolvedPort > 0 {
		samplePort = resolvedPort
	}
	if samplePort <= 0 {
		samplePort = 25565
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `
		INSERT INTO status_samples(server_key,server_name,host,port,online,latency_ms,status_json,checked_at)
		VALUES(?,?,?,?,?,?,?,?)`,
		target.Key, target.Name, target.Host, samplePort, online, latencyVal, string(payload), checkedAt.UnixMilli())
	if err != nil {
		return err
	}
	if insertedID, idErr := res.LastInsertId(); idErr == nil && insertedID > 0 {
		_, _ = tx.ExecContext(ctx, `
			UPDATE status_samples
			SET status_json = '{}'
			WHERE id = (
				SELECT id FROM status_samples
				WHERE server_key = ? AND id != ? AND checked_at <= ?
				ORDER BY checked_at DESC, id DESC
				LIMIT 1
			) AND status_json != '{}'`,
			target.Key, insertedID, checkedAt.UnixMilli())
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.InvalidateResponseCache()
	return nil
}

// LatestSample 读取指定线路最近一次持久化的完整采样结果。
func (s *Service) LatestSample(ctx context.Context, key string) (map[string]any, int64, error) {
	return s.LatestSampleForTarget(ctx, key, "")
}

// LatestSampleForTarget 读取指定线路最近一次持久化采样结果，并兼容平滑过渡旧版 server_key。
func (s *Service) LatestSampleForTarget(ctx context.Context, key, legacyKey string) (map[string]any, int64, error) {
	if s == nil || s.db == nil {
		return nil, 0, errors.New("status service 数据库未初始化")
	}
	var payload string
	var checkedAt int64
	var err error
	if legacyKey != "" && legacyKey != key {
		err = s.reader().QueryRowContext(ctx, `
			SELECT status_json,checked_at FROM status_samples
			WHERE server_key IN (?,?) ORDER BY checked_at DESC,id DESC LIMIT 1`, key, legacyKey).Scan(&payload, &checkedAt)
	} else {
		err = s.reader().QueryRowContext(ctx, `
			SELECT status_json,checked_at FROM status_samples
			WHERE server_key=? ORDER BY checked_at DESC,id DESC LIMIT 1`, key).Scan(&payload, &checkedAt)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	data := make(map[string]any)
	if err := json.Unmarshal([]byte(payload), &data); err != nil {
		return nil, 0, err
	}
	return data, checkedAt, nil
}

// History 查询指定线路近 7 天可用率与最近 60 个采样点（按时间升序返回）。
func (s *Service) History(ctx context.Context, key string, now time.Time) (HistorySummary, error) {
	return s.HistoryForTarget(ctx, key, "", now)
}

// HistoryForTarget 查询指定线路近 7 天可用率与最近 60 个采样点，并兼容合并旧版 server_key 历史。
func (s *Service) HistoryForTarget(ctx context.Context, key, legacyKey string, now time.Time) (HistorySummary, error) {
	if s == nil || s.db == nil {
		return HistorySummary{}, errors.New("status service 数据库未初始化")
	}
	var total, online int
	windowStart := now.Add(-DefaultHistoryWindow).UnixMilli()
	var err error
	if legacyKey != "" && legacyKey != key {
		err = s.reader().QueryRowContext(ctx, `
			SELECT COUNT(*),COALESCE(SUM(online),0) FROM status_samples
			WHERE server_key IN (?,?) AND checked_at>=?`, key, legacyKey, windowStart).Scan(&total, &online)
	} else {
		err = s.reader().QueryRowContext(ctx, `
			SELECT COUNT(*),COALESCE(SUM(online),0) FROM status_samples
			WHERE server_key=? AND checked_at>=?`, key, windowStart).Scan(&total, &online)
	}
	if err != nil {
		return HistorySummary{}, err
	}
	summary := HistorySummary{
		SampleCount7d: total,
		Samples:       make([]HistoryPoint, 0, DefaultHistoryLimit),
	}
	if total > 0 {
		summary.AvailabilityPercent = float64(online) * 100 / float64(total)
	}
	var rows *sql.Rows
	if legacyKey != "" && legacyKey != key {
		rows, err = s.reader().QueryContext(ctx, `
			SELECT online,checked_at FROM status_samples
			WHERE server_key IN (?,?) ORDER BY checked_at DESC,id DESC LIMIT ?`, key, legacyKey, DefaultHistoryLimit)
	} else {
		rows, err = s.reader().QueryContext(ctx, `
			SELECT online,checked_at FROM status_samples
			WHERE server_key=? ORDER BY checked_at DESC,id DESC LIMIT ?`, key, DefaultHistoryLimit)
	}
	if err != nil {
		return HistorySummary{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var point HistoryPoint
		var onlineValue int
		if err := rows.Scan(&onlineValue, &point.CheckedAt); err != nil {
			return HistorySummary{}, err
		}
		point.Online = onlineValue != 0
		summary.Samples = append(summary.Samples, point)
	}
	if err := rows.Err(); err != nil {
		return HistorySummary{}, err
	}
	for left, right := 0, len(summary.Samples)-1; left < right; left, right = left+1, right-1 {
		summary.Samples[left], summary.Samples[right] = summary.Samples[right], summary.Samples[left]
	}
	return summary, nil
}

// UpdatePortOverride 在单事务内写入端口 Webhook 覆盖记录，并在提交后失效单线路与聚合响应缓存。
func (s *Service) UpdatePortOverride(ctx context.Context, name, host string, port int, updateHostKey bool) error {
	if s == nil || s.db == nil {
		return errors.New("status service 未初始化")
	}
	now := s.now().UnixMilli()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx,
		"INSERT INTO ports(key,port,updated_at) VALUES(?,?,?) ON CONFLICT(key) DO UPDATE SET port=excluded.port,updated_at=excluded.updated_at",
		name, port, now); err != nil {
		return err
	}
	if updateHostKey {
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO ports(key,port,updated_at) VALUES(?,?,?) ON CONFLICT(key) DO UPDATE SET port=excluded.port,updated_at=excluded.updated_at",
			host, port, now); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.InvalidateTargetCache()
	s.InvalidateResponseCache()
	return nil
}

// CloneMap 浅拷贝状态结果 map，避免调用方修改缓存内容。
func CloneMap(src map[string]any) map[string]any {
	if src == nil {
		return nil
	}
	dst := make(map[string]any, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

// IntValue 从 JSON 解码后的常见数值类型中提取整数。
func IntValue(value any) (int, bool) {
	switch typed := value.(type) {
	case int:
		return typed, true
	case int64:
		return int(typed), true
	case float64:
		return int(typed), true
	default:
		return 0, false
	}
}

func latencyValue(value any) (int64, bool) {
	switch typed := value.(type) {
	case int:
		return int64(typed), true
	case int64:
		return typed, true
	case float64:
		return int64(typed), true
	default:
		return 0, false
	}
}
