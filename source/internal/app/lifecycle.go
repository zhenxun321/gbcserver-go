package app

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"gbcserver/source/internal/logging"
	"gbcserver/source/internal/plugin"
)

// Worker 描述一个受应用生命周期统一管理的后台任务或监听器。
type Worker struct {
	Name  string
	Start func(ctx context.Context) error
	Stop  func(ctx context.Context) error
}

// Coordinator 统一编排多个后台 Worker 的顺序启动、幂等防重与逆序（LIFO）优雅退出。
type Coordinator struct {
	opMu    sync.Mutex
	mu      sync.Mutex
	workers []Worker
	started []Worker
	running bool
}

// NewCoordinator 创建应用生命周期协调器。
func NewCoordinator(workers ...Worker) *Coordinator {
	copied := make([]Worker, len(workers))
	copy(copied, workers)
	return &Coordinator{workers: copied}
}

// Register 追加一个待管理的 Worker（仅在 Start 之前生效）。
func (c *Coordinator) Register(worker Worker) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.workers = append(c.workers, worker)
	c.mu.Unlock()
}

// Start 按注册顺序启动全部 Worker；若某一步失败，则按逆序回滚已启动的 Worker。
func (c *Coordinator) Start(ctx context.Context) error {
	if c == nil {
		return nil
	}
	c.opMu.Lock()
	defer c.opMu.Unlock()

	c.mu.Lock()
	if c.running {
		c.mu.Unlock()
		return nil
	}
	workers := make([]Worker, len(c.workers))
	copy(workers, c.workers)
	c.mu.Unlock()

	started := make([]Worker, 0, len(workers))
	for _, worker := range workers {
		if worker.Start != nil {
			if err := worker.Start(ctx); err != nil {
				for i := len(started) - 1; i >= 0; i-- {
					if started[i].Stop != nil {
						_ = started[i].Stop(ctx)
					}
				}
				return fmt.Errorf("启动 worker %s 失败: %w", worker.Name, err)
			}
		}
		started = append(started, worker)
	}

	c.mu.Lock()
	c.started = started
	c.running = true
	c.mu.Unlock()
	return nil
}

// Stop 按启动的逆序（LIFO）优雅停止全部已启动 Worker，并汇总所有停止错误。
func (c *Coordinator) Stop(ctx context.Context) error {
	if c == nil {
		return nil
	}
	c.opMu.Lock()
	defer c.opMu.Unlock()

	c.mu.Lock()
	if !c.running {
		c.mu.Unlock()
		return nil
	}
	started := c.started
	c.started = nil
	c.running = false
	c.mu.Unlock()

	var errs []error
	for i := len(started) - 1; i >= 0; i-- {
		if started[i].Stop != nil {
			if err := started[i].Stop(ctx); err != nil {
				errs = append(errs, fmt.Errorf("停止 worker %s 失败: %w", started[i].Name, err))
			}
		}
	}
	return errors.Join(errs...)
}

// Running 返回协调器当前是否处于运行状态。
func (c *Coordinator) Running() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.running
}

// RuntimeBridge 负责在 Web 服务、插件监听服务与 CLI 控制面之间安全传递运行时状态与回调。
type RuntimeBridge struct {
	mu                  sync.RWMutex
	statuses            []plugin.EndpointStatus
	alertFn             func(context.Context, plugin.AlertEvent)
	onLogConfigChange   func(logging.Config)
	nodeTracker         *plugin.NodeTracker
	unlockAdminFn       func() int
	itemCatalogSyncedFn func(string, int)
}

// NewRuntimeBridge 创建一个带节点跟踪器与日志热更新回调的运行时桥接器。
func NewRuntimeBridge(tracker *plugin.NodeTracker, onLogConfigChange func(logging.Config)) *RuntimeBridge {
	return &RuntimeBridge{
		nodeTracker:       tracker,
		onLogConfigChange: onLogConfigChange,
	}
}

// NodeTracker 返回关联的插件节点跟踪器。
func (b *RuntimeBridge) NodeTracker() *plugin.NodeTracker {
	if b == nil {
		return nil
	}
	return b.nodeTracker
}

// OnLogConfigChange 返回日志配置热更新回调。
func (b *RuntimeBridge) OnLogConfigChange() func(logging.Config) {
	if b == nil {
		return nil
	}
	return b.onLogConfigChange
}

// SetStatuses 更新当前插件监听端点状态快照。
func (b *RuntimeBridge) SetStatuses(items []plugin.EndpointStatus) {
	if b == nil {
		return
	}
	copied := make([]plugin.EndpointStatus, len(items))
	copy(copied, items)
	b.mu.Lock()
	b.statuses = copied
	b.mu.Unlock()
}

// Statuses 返回当前插件监听端点状态副本。
func (b *RuntimeBridge) Statuses() []plugin.EndpointStatus {
	if b == nil {
		return nil
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	if len(b.statuses) == 0 {
		return nil
	}
	copied := make([]plugin.EndpointStatus, len(b.statuses))
	copy(copied, b.statuses)
	return copied
}

// SetAlertHandler 注册插件安全告警派发回调。
func (b *RuntimeBridge) SetAlertHandler(fn func(context.Context, plugin.AlertEvent)) {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.alertFn = fn
	b.mu.Unlock()
}

// DispatchAlert 派发插件告警事件。
func (b *RuntimeBridge) DispatchAlert(ctx context.Context, event plugin.AlertEvent) {
	if b == nil {
		return
	}
	b.mu.RLock()
	fn := b.alertFn
	b.mu.RUnlock()
	if fn != nil {
		fn(ctx, event)
	}
}

// SetUnlockAdminHandler 注册 CLI 触发管理员解锁的回调。
func (b *RuntimeBridge) SetUnlockAdminHandler(fn func() int) {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.unlockAdminFn = fn
	b.mu.Unlock()
}

// UnlockAdmin 执行已注册的管理员解锁回调并返回释放条数。
func (b *RuntimeBridge) UnlockAdmin() int {
	if b == nil {
		return 0
	}
	b.mu.RLock()
	fn := b.unlockAdminFn
	b.mu.RUnlock()
	if fn == nil {
		return 0
	}
	return fn()
}

// SetItemCatalogSyncedHandler 注册插件上报物品库成功后的缓存失效回调。
func (b *RuntimeBridge) SetItemCatalogSyncedHandler(fn func(string, int)) {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.itemCatalogSyncedFn = fn
	b.mu.Unlock()
}

// NotifyItemCatalogSynced 通知 Web 层立即刷新物品库缓存。
func (b *RuntimeBridge) NotifyItemCatalogSynced(serverID string, count int) {
	if b == nil {
		return
	}
	b.mu.RLock()
	fn := b.itemCatalogSyncedFn
	b.mu.RUnlock()
	if fn != nil {
		fn(serverID, count)
	}
}
