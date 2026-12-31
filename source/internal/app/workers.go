package app

import (
	"context"
	"sync"
	"time"
)

// WorkerRunStats 描述独立后台 Worker 的可观测运行状态。
type WorkerRunStats struct {
	Running   bool
	StartedAt int64
	LastRunAt int64
	RunCount  int64
}

// CleanupOptions 描述后台状态清理与数据库维护 Worker 的调度参数与回调。
type CleanupOptions struct {
	Interval            time.Duration
	MaintenanceInterval time.Duration
	Prune               func(now time.Time) int
	Maintain            func(ctx context.Context) error
}

// CleanupWorker 封装过期内存态清理与 SQLite 维护的独立后台调度生命周期。
type CleanupWorker struct {
	mu        sync.Mutex
	running   bool
	startedAt int64
	lastRunAt int64
	runCount  int64
	cancel    context.CancelFunc
	done      chan struct{}
}

// NewCleanupWorker 创建一个独立的清理调度 Worker。
func NewCleanupWorker() *CleanupWorker {
	return &CleanupWorker{}
}

// Start 幂等启动后台清理 Worker。
func (w *CleanupWorker) Start(ctx context.Context, opts CleanupOptions) {
	if w == nil {
		return
	}
	w.mu.Lock()
	if w.running {
		w.mu.Unlock()
		return
	}
	workerCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	w.running = true
	w.startedAt = time.Now().UnixMilli()
	w.cancel = cancel
	w.done = done
	w.mu.Unlock()

	interval := opts.Interval
	if interval <= 0 {
		interval = 5 * time.Minute
	}
	maintInterval := opts.MaintenanceInterval
	if maintInterval <= 0 {
		maintInterval = 30 * time.Minute
	}

	go func() {
		defer func() {
			w.mu.Lock()
			if w.done == done {
				w.running = false
				w.cancel = nil
				w.done = nil
			}
			w.mu.Unlock()
			close(done)
		}()
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		lastMaintenance := time.Now()
		for {
			select {
			case <-workerCtx.Done():
				return
			case now := <-ticker.C:
				if opts.Prune != nil {
					opts.Prune(now)
				}
				if opts.Maintain != nil && now.Sub(lastMaintenance) >= maintInterval {
					_ = opts.Maintain(workerCtx)
					lastMaintenance = now
				}
				w.mu.Lock()
				w.lastRunAt = now.UnixMilli()
				w.runCount++
				w.mu.Unlock()
			}
		}
	}()
}

// Stop 优雅停止后台清理 Worker 并等待退出。
func (w *CleanupWorker) Stop(ctx context.Context) error {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	cancel := w.cancel
	done := w.done
	w.mu.Unlock()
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

// Running 返回当前是否处于运行状态。
func (w *CleanupWorker) Running() bool {
	if w == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.running
}

// Stats 返回清理 Worker 的运行统计快照。
func (w *CleanupWorker) Stats() WorkerRunStats {
	if w == nil {
		return WorkerRunStats{}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return WorkerRunStats{
		Running:   w.running,
		StartedAt: w.startedAt,
		LastRunAt: w.lastRunAt,
		RunCount:  w.runCount,
	}
}

// UpdateCheckerOptions 描述后台更新检测 Worker 的调度参数与回调。
type UpdateCheckerOptions struct {
	InitialDelay        time.Duration
	DisableInitialDelay bool
	MinInterval         time.Duration
	Interval            func(ctx context.Context) time.Duration
	Run                 func(ctx context.Context)
}

// UpdateCheckerWorker 封装后台定时版本检测的独立生命周期。
type UpdateCheckerWorker struct {
	mu        sync.Mutex
	running   bool
	startedAt int64
	lastRunAt int64
	runCount  int64
	cancel    context.CancelFunc
	done      chan struct{}
}

// NewUpdateCheckerWorker 创建一个独立的更新检测调度 Worker。
func NewUpdateCheckerWorker() *UpdateCheckerWorker {
	return &UpdateCheckerWorker{}
}

// Start 幂等启动后台更新检测 Worker。
func (w *UpdateCheckerWorker) Start(ctx context.Context, opts UpdateCheckerOptions) {
	if w == nil {
		return
	}
	w.mu.Lock()
	if w.running {
		w.mu.Unlock()
		return
	}
	workerCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	w.running = true
	w.startedAt = time.Now().UnixMilli()
	w.cancel = cancel
	w.done = done
	w.mu.Unlock()

	initialDelay := opts.InitialDelay
	if opts.DisableInitialDelay {
		initialDelay = 0
	} else if initialDelay <= 0 {
		initialDelay = 2 * time.Second
	}
	minInterval := opts.MinInterval
	if minInterval <= 0 {
		minInterval = time.Hour
	}

	go func() {
		defer func() {
			w.mu.Lock()
			if w.done == done {
				w.running = false
				w.cancel = nil
				w.done = nil
			}
			w.mu.Unlock()
			close(done)
		}()

		execOnce := func() {
			if opts.Run != nil {
				opts.Run(workerCtx)
			}
			w.mu.Lock()
			w.lastRunAt = time.Now().UnixMilli()
			w.runCount++
			w.mu.Unlock()
		}

		if initialDelay > 0 {
			timer := time.NewTimer(initialDelay)
			select {
			case <-workerCtx.Done():
				timer.Stop()
				return
			case <-timer.C:
				execOnce()
			}
		} else {
			select {
			case <-workerCtx.Done():
				return
			default:
				execOnce()
			}
		}

		for {
			interval := minInterval
			if opts.Interval != nil {
				interval = opts.Interval(workerCtx)
			}
			if interval < minInterval {
				interval = minInterval
			}
			timer := time.NewTimer(interval)
			select {
			case <-workerCtx.Done():
				timer.Stop()
				return
			case <-timer.C:
				execOnce()
			}
		}
	}()
}

// Stop 优雅停止后台更新检测 Worker 并等待退出。
func (w *UpdateCheckerWorker) Stop(ctx context.Context) error {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	cancel := w.cancel
	done := w.done
	w.mu.Unlock()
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

// Running 返回当前是否处于运行状态。
func (w *UpdateCheckerWorker) Running() bool {
	if w == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.running
}

// Stats 返回更新检测 Worker 的运行统计快照。
func (w *UpdateCheckerWorker) Stats() WorkerRunStats {
	if w == nil {
		return WorkerRunStats{}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return WorkerRunStats{
		Running:   w.running,
		StartedAt: w.startedAt,
		LastRunAt: w.lastRunAt,
		RunCount:  w.runCount,
	}
}

// BackupSchedulerOptions 描述定时数据库备份 Worker 的调度参数与回调。
type BackupSchedulerOptions struct {
	InitialDelay        time.Duration
	DisableInitialDelay bool
	MinPollInterval     time.Duration
	MaxPollInterval     time.Duration
	Interval            func(ctx context.Context) time.Duration
	Run                 func(ctx context.Context)
}

// BackupSchedulerWorker 封装定时数据库备份调度生命周期、备份/恢复操作互斥锁及最近执行结果。
type BackupSchedulerWorker struct {
	mu            sync.Mutex
	opMu          sync.Mutex
	running       bool
	startedAt     int64
	lastRunAt     int64
	runCount      int64
	cancel        context.CancelFunc
	done          chan struct{}
	lastOutcomeAt int64
	lastFile      string
	lastError     string
}

// NewBackupSchedulerWorker 创建一个独立的数据库备份调度 Worker。
func NewBackupSchedulerWorker() *BackupSchedulerWorker {
	return &BackupSchedulerWorker{}
}

// LockOp 获取备份/导出/导入串行化互斥锁。
func (w *BackupSchedulerWorker) LockOp() {
	if w != nil {
		w.opMu.Lock()
	}
}

// UnlockOp 释放备份/导出/导入串行化互斥锁。
func (w *BackupSchedulerWorker) UnlockOp() {
	if w != nil {
		w.opMu.Unlock()
	}
}

// RecordOutcome 记录最近一次备份执行结果。
func (w *BackupSchedulerWorker) RecordOutcome(filename string, err error) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.lastOutcomeAt = time.Now().UnixMilli()
	if err != nil {
		w.lastError = err.Error()
		return
	}
	w.lastFile = filename
	w.lastError = ""
}

// LastOutcome 返回最近一次备份执行时间、文件名与错误信息。
func (w *BackupSchedulerWorker) LastOutcome() (int64, string, string) {
	if w == nil {
		return 0, "", ""
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.lastOutcomeAt, w.lastFile, w.lastError
}

// Start 幂等启动后台定时备份 Worker。
func (w *BackupSchedulerWorker) Start(ctx context.Context, opts BackupSchedulerOptions) {
	if w == nil {
		return
	}
	w.mu.Lock()
	if w.running {
		w.mu.Unlock()
		return
	}
	workerCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	w.running = true
	w.startedAt = time.Now().UnixMilli()
	w.cancel = cancel
	w.done = done
	w.mu.Unlock()

	initialDelay := opts.InitialDelay
	if opts.DisableInitialDelay {
		initialDelay = 0
	} else if initialDelay <= 0 {
		initialDelay = 5 * time.Second
	}
	minPoll := opts.MinPollInterval
	if minPoll <= 0 {
		minPoll = time.Minute
	}
	maxPoll := opts.MaxPollInterval
	if maxPoll <= 0 {
		maxPoll = 10 * time.Minute
	}

	go func() {
		defer func() {
			w.mu.Lock()
			if w.done == done {
				w.running = false
				w.cancel = nil
				w.done = nil
			}
			w.mu.Unlock()
			close(done)
		}()

		execOnce := func() {
			if opts.Run != nil {
				opts.Run(workerCtx)
			}
			w.mu.Lock()
			w.lastRunAt = time.Now().UnixMilli()
			w.runCount++
			w.mu.Unlock()
		}

		if initialDelay > 0 {
			timer := time.NewTimer(initialDelay)
			select {
			case <-workerCtx.Done():
				timer.Stop()
				return
			case <-timer.C:
				execOnce()
			}
		} else {
			select {
			case <-workerCtx.Done():
				return
			default:
				execOnce()
			}
		}

		for {
			wait := maxPoll
			if opts.Interval != nil {
				wait = opts.Interval(workerCtx)
			}
			if wait > maxPoll {
				wait = maxPoll
			}
			if wait < minPoll {
				wait = minPoll
			}
			timer := time.NewTimer(wait)
			select {
			case <-workerCtx.Done():
				timer.Stop()
				return
			case <-timer.C:
				execOnce()
			}
		}
	}()
}

// Stop 优雅停止后台定时备份 Worker 并等待退出。
func (w *BackupSchedulerWorker) Stop(ctx context.Context) error {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	cancel := w.cancel
	done := w.done
	w.mu.Unlock()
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

// Running 返回当前是否处于运行状态。
func (w *BackupSchedulerWorker) Running() bool {
	if w == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.running
}

// Stats 返回定时备份 Worker 的运行统计快照。
func (w *BackupSchedulerWorker) Stats() WorkerRunStats {
	if w == nil {
		return WorkerRunStats{}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return WorkerRunStats{
		Running:   w.running,
		StartedAt: w.startedAt,
		LastRunAt: w.lastRunAt,
		RunCount:  w.runCount,
	}
}
