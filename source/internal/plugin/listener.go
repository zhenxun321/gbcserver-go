package plugin

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"gbcserver/source/internal/store"
)

// EndpointStatus 描述单个内网插件监听端口的实时就绪与告警状态。
// 自 MC 握手就绪机制起，Listening 表示 TCP 端口已成功绑定，Ready 仅在与 MC 插件完成握手/心跳保活后为 true。
type EndpointStatus struct {
	Key             string `json:"key"`
	Name            string `json:"name"`
	Address         string `json:"address"`
	Listening       bool   `json:"listening,omitempty"`
	Ready           bool   `json:"ready"`
	LastError       string `json:"lastError,omitempty"`
	FailedSince     int64  `json:"failedSince,omitempty"`
	AlertSent       bool   `json:"alertSent,omitempty"`
	LastTriedAt     int64  `json:"lastTriedAt,omitempty"`
	LastHandshakeAt int64  `json:"lastHandshakeAt,omitempty"`
	ReadyAt         int64  `json:"readyAt,omitempty"`
	ServerVersion   string `json:"serverVersion,omitempty"`
	PluginVersion   string `json:"pluginVersion,omitempty"`
}

// AlertEvent 描述单个内网插件端口持续未就绪告警或恢复事件。
type AlertEvent struct {
	Event       string
	Endpoint    EndpointStatus
	FailedSince time.Time
	OccurredAt  time.Time
}

// ManagedOptions 配置非阻塞托管模式下插件端口的后台重试、MC 握手超时与告警回调。
type ManagedOptions struct {
	RetryInterval       time.Duration
	AlertAfter          time.Duration
	HandshakeTimeout    time.Duration
	OnStatusChange      func([]EndpointStatus)
	OnAlert             func(context.Context, AlertEvent)
	OnItemCatalogSynced func(serverID string, count int)
}

// ListenerConfig 配置仅供内网访问的白名单与兑换接口。
type ListenerConfig struct {
	WhitelistAddress        string
	CouponAddress           string
	ExpectedServerID        string
	MultiServer             bool
	ServerValidator         ServerValidator
	NodeTracker             *NodeTracker
	AllowedCIDRs            string
	SignTimezoneOffsetHours int
	SignTimezoneExplicit    bool
	ReadDB                  *sql.DB
}

// NewSQLiteServerValidator 创建基于 SQLite servers 表的动态多服校验器。
func NewSQLiteServerValidator(writeDB, readDB *sql.DB) ServerValidator {
	ss := store.NewServerStore(writeDB, readDB)
	return func(ctx context.Context, serverID string) (bool, string, error) {
		rec, ok, err := ss.Get(ctx, serverID)
		if err != nil {
			return false, "", err
		}
		if !ok || !rec.Enabled {
			return false, "", nil
		}
		return true, rec.AllowedCIDRs, nil
	}
}

// ParseAllowedCIDRs 解析插件源 IP 白名单（逗号分隔 IP 或 CIDR；留空表示允许全部私网）。
func ParseAllowedCIDRs(raw string) ([]netip.Prefix, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	parts := strings.Split(trimmed, ",")
	prefixes := make([]netip.Prefix, 0, len(parts))
	for _, part := range parts {
		token := strings.TrimSpace(part)
		if token == "" {
			continue
		}
		if strings.Contains(token, "/") {
			prefix, err := netip.ParsePrefix(token)
			if err != nil {
				return nil, fmt.Errorf("插件白名单 CIDR 无效 %q: %w", token, err)
			}
			prefixes = append(prefixes, prefix.Masked())
			continue
		}
		addr, err := netip.ParseAddr(strings.Trim(token, "[]"))
		if err != nil {
			return nil, fmt.Errorf("插件白名单 IP 无效 %q: %w", token, err)
		}
		addr = addr.Unmap()
		prefixes = append(prefixes, netip.PrefixFrom(addr, addr.BitLen()))
	}
	return prefixes, nil
}

// ValidateListenAddress 要求监听地址是服务端拥有的显式内网 IP。
func ValidateListenAddress(address string) error {
	host, portText, err := net.SplitHostPort(strings.TrimSpace(address))
	if err != nil {
		return fmt.Errorf("监听地址必须使用 IP:port 格式: %w", err)
	}
	ip := net.ParseIP(host)
	if ip == nil || ip.IsUnspecified() || !isPrivateAddress(ip) {
		return errors.New("监听地址必须是显式 loopback、私有或 link-local IP；跨机器访问时请填服务端内网 IP")
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return errors.New("监听端口必须在 1–65535 之间")
	}
	return nil
}

// Serve 启动两个隔离的明文 HTTP listener，供游戏服通过内网直接访问。
func Serve(ctx context.Context, db *sql.DB, config ListenerConfig) error {
	return ServeWithReady(ctx, db, config, nil)
}

// ServeWithReady 在两个插件 listener 均已绑定后通知调用方。
func ServeWithReady(ctx context.Context, db *sql.DB, config ListenerConfig, ready chan<- string) error {
	if db == nil {
		return errors.New("plugin 数据库未初始化")
	}
	if err := db.PingContext(ctx); err != nil {
		return fmt.Errorf("plugin 数据库连接失败: %w", err)
	}
	if err := ValidateListenAddress(config.WhitelistAddress); err != nil {
		return fmt.Errorf("白名单监听地址无效: %w", err)
	}
	if err := ValidateListenAddress(config.CouponAddress); err != nil {
		return fmt.Errorf("兑换监听地址无效: %w", err)
	}
	if strings.EqualFold(config.WhitelistAddress, config.CouponAddress) {
		return errors.New("白名单和兑换码必须使用不同监听地址")
	}
	allowedPrefixes, err := ParseAllowedCIDRs(config.AllowedCIDRs)
	if err != nil {
		return err
	}
	whitelistListener, err := net.Listen("tcp", config.WhitelistAddress)
	if err != nil {
		return fmt.Errorf("启动白名单 listener 失败: %w", err)
	}
	couponListener, err := net.Listen("tcp", config.CouponAddress)
	if err != nil {
		whitelistListener.Close()
		return fmt.Errorf("启动兑换码 listener 失败: %w", err)
	}

	service := NewSQLiteService(db)
	service.ReadDB = config.ReadDB
	if config.SignTimezoneExplicit {
		service.LoginTimezoneOffsetHours = config.SignTimezoneOffsetHours
	}
	if err := service.ExpireSessionLeases(ctx); err != nil {
		whitelistListener.Close()
		couponListener.Close()
		return fmt.Errorf("启动时清理过期在线租约失败: %w", err)
	}
	go func() {
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				cleanupCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
				if err := service.ExpireSessionLeases(cleanupCtx); err != nil {
					log.Printf("在线会话租约清理失败: %v", err)
				}
				cancel()
			}
		}
	}()
	tokens := NewTokenStore(db)
	tokens.ReadDB = config.ReadDB
	validator := config.ServerValidator
	if validator == nil && config.MultiServer {
		validator = NewSQLiteServerValidator(db, config.ReadDB)
	}
	var onActivity func(MCActivity)
	if config.NodeTracker != nil {
		onActivity = config.NodeTracker.Record
	}
	handler := &Handler{
		Tokens:           tokens,
		Whitelist:        service,
		Coupons:          service,
		Items:            service,
		ExpectedServerID: strings.TrimSpace(config.ExpectedServerID),
		ServerValidator:  validator,
		AllowedPrefixes:  allowedPrefixes,
		OnMCActivity:     onActivity,
	}
	servers := []*http.Server{
		{Addr: config.WhitelistAddress, Handler: NewWhitelistHTTPHandler(handler), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 * 1024},
		{Addr: config.CouponAddress, Handler: NewCouponHTTPHandler(handler), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 * 1024},
	}
	listeners := []net.Listener{whitelistListener, couponListener}
	log.Printf("白名单内网接口已启动：http://%s；兑换内网接口已启动：http://%s", whitelistListener.Addr(), couponListener.Addr())
	results := make(chan error, len(servers))
	for index := range servers {
		server := servers[index]
		listener := listeners[index]
		go func() {
			if serveErr := server.Serve(listener); !errors.Is(serveErr, http.ErrServerClosed) {
				results <- serveErr
				return
			}
			results <- nil
		}()
	}
	if ready != nil {
		ready <- "插件"
	}

	select {
	case <-ctx.Done():
	case err := <-results:
		if err != nil {
			for _, listener := range listeners {
				listener.Close()
			}
			return fmt.Errorf("plugin listener 异常退出: %w", err)
		}
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var shutdownErrors []error
	for _, server := range servers {
		if err := server.Shutdown(shutdownCtx); err != nil {
			shutdownErrors = append(shutdownErrors, err)
		}
	}
	return errors.Join(shutdownErrors...)
}

// activitySlot 采用 Latest-Wins 策略保存最新一次 MC 插件活跃事件，避免高并发下 FIFO 通道满载丢弃最新心跳。
type activitySlot struct {
	mu     sync.Mutex
	latest MCActivity
	has    bool
	notify chan struct{}
}

func newActivitySlot() *activitySlot {
	return &activitySlot{notify: make(chan struct{}, 1)}
}

func (s *activitySlot) Publish(act MCActivity) {
	s.mu.Lock()
	if act.ServerVersion == "" && s.has && s.latest.ServerVersion != "" {
		act.ServerVersion = s.latest.ServerVersion
	}
	if act.HeartbeatIntervalSeconds <= 0 && s.has && s.latest.HeartbeatIntervalSeconds > 0 {
		act.HeartbeatIntervalSeconds = s.latest.HeartbeatIntervalSeconds
	}
	s.latest = act
	s.has = true
	s.mu.Unlock()
	select {
	case s.notify <- struct{}{}:
	default:
	}
}

func (s *activitySlot) Drain() (MCActivity, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.has {
		return MCActivity{}, false
	}
	act := s.latest
	s.has = false
	return act, true
}

func effectiveHandshakeTimeout(base time.Duration, intervalSeconds int) time.Duration {
	if clamped := clampHeartbeatInterval(intervalSeconds); clamped > 0 {
		dynamic := time.Duration(clamped) * 3 * time.Second
		if dynamic > base {
			return dynamic
		}
	}
	return base
}

// ServeManaged 以非阻塞方式独立托管统一插件监听端口（兼容按需显式配置独立兑换端口）：
// 启动时若端口/网卡暂未就绪，不会中断或阻塞主服务启动，而是在后台按固定间隔各自独立重试；
// 端口绑定成功后仅进入“监听中 · 等待 MC 握手”状态，须与 MC 插件完成握手或心跳保活后才标记为就绪，
// 心跳超时则退回未就绪状态，持续未就绪达到阈值后触发告警回调，恢复就绪后触发恢复回调。
func ServeManaged(ctx context.Context, db *sql.DB, config ListenerConfig, opts ManagedOptions) error {
	if db == nil {
		return errors.New("plugin 数据库未初始化")
	}
	retryInterval := opts.RetryInterval
	if retryInterval <= 0 {
		retryInterval = 15 * time.Second
	}
	alertAfter := opts.AlertAfter
	if alertAfter <= 0 {
		alertAfter = 2 * time.Minute
	}
	baseHandshakeTimeout := opts.HandshakeTimeout
	if baseHandshakeTimeout <= 0 {
		baseHandshakeTimeout = 90 * time.Second
	}

	service := NewSQLiteService(db)
	service.ReadDB = config.ReadDB
	if config.SignTimezoneExplicit {
		service.LoginTimezoneOffsetHours = config.SignTimezoneOffsetHours
	}
	if err := service.ExpireSessionLeases(ctx); err != nil && ctx.Err() == nil {
		log.Printf("启动时清理过期在线租约失败（将在后台继续重试）: %v", err)
	}
	go func() {
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				cleanupCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
				if err := service.ExpireSessionLeases(cleanupCtx); err != nil && ctx.Err() == nil {
					log.Printf("在线会话租约清理失败: %v", err)
				}
				cancel()
			}
		}
	}()

	allowedPrefixes, cidrErr := ParseAllowedCIDRs(config.AllowedCIDRs)
	tokens := NewTokenStore(db)
	tokens.ReadDB = config.ReadDB

	whitelistAddr := strings.TrimSpace(config.WhitelistAddress)
	couponAddr := strings.TrimSpace(config.CouponAddress)
	duplicateAddr := whitelistAddr != "" && couponAddr != "" && strings.EqualFold(whitelistAddr, couponAddr)

	validator := config.ServerValidator
	if validator == nil && config.MultiServer {
		validator = NewSQLiteServerValidator(db, config.ReadDB)
	}
	newEndpointHandler := func(onActivity func(MCActivity)) *Handler {
		combined := onActivity
		if config.NodeTracker != nil {
			tracker := config.NodeTracker
			prev := onActivity
			combined = func(act MCActivity) {
				tracker.Record(act)
				if prev != nil {
					prev(act)
				}
			}
		}
		return &Handler{
			Tokens:              tokens,
			Whitelist:           service,
			Coupons:             service,
			Items:               service,
			ExpectedServerID:    strings.TrimSpace(config.ExpectedServerID),
			ServerValidator:     validator,
			AllowedPrefixes:     allowedPrefixes,
			OnMCActivity:        combined,
			OnItemCatalogSynced: opts.OnItemCatalogSynced,
		}
	}

	type managedSpec struct {
		index       int
		key         string
		name        string
		address     string
		httpHandler http.Handler
		activity    *activitySlot
		staticErr   error
	}

	wlSlot := newActivitySlot()
	wlHandler := newEndpointHandler(wlSlot.Publish)
	specs := []managedSpec{
		{
			index:       0,
			key:         "whitelist",
			name:        "GBCPlugin 插件接口",
			address:     whitelistAddr,
			httpHandler: NewWhitelistHTTPHandler(wlHandler),
			activity:    wlSlot,
			staticErr:   cidrErr,
		},
	}
	statuses := []EndpointStatus{
		{Key: "whitelist", Name: "GBCPlugin 插件接口", Address: whitelistAddr},
	}

	// 自 v1.0.9 起默认不再启用独立 18095 兑换监听；仅在显式配置 CouponAddress 时保留兼容监听。
	if couponAddr != "" {
		cpSlot := newActivitySlot()
		cpHandler := newEndpointHandler(cpSlot.Publish)
		cpStaticErr := cidrErr
		if cpStaticErr == nil && duplicateAddr {
			cpStaticErr = errors.New("白名单和兑换码必须使用不同监听地址")
		}
		specs = append(specs, managedSpec{
			index:       len(specs),
			key:         "coupon",
			name:        "兑换插件（兼容端口）",
			address:     couponAddr,
			httpHandler: NewCouponHTTPHandler(cpHandler),
			activity:    cpSlot,
			staticErr:   cpStaticErr,
		})
		statuses = append(statuses, EndpointStatus{
			Key: "coupon", Name: "兑换插件（兼容端口）", Address: couponAddr,
		})
	}

	var statusMu sync.Mutex
	emitStatus := func(index int, next EndpointStatus) EndpointStatus {
		statusMu.Lock()
		statuses[index] = next
		snapshot := make([]EndpointStatus, len(statuses))
		copy(snapshot, statuses)
		statusMu.Unlock()
		if opts.OnStatusChange != nil {
			opts.OnStatusChange(snapshot)
		}
		return next
	}
	// 发布初始状态，确保管理后台立即能看到插件端口配置。
	if opts.OnStatusChange != nil {
		snapshot := make([]EndpointStatus, len(statuses))
		copy(snapshot, statuses)
		opts.OnStatusChange(snapshot)
	}

	dispatchAlert := func(event AlertEvent) {
		if opts.OnAlert == nil {
			return
		}
		go func() {
			alertCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			opts.OnAlert(alertCtx, event)
		}()
	}

	var wg sync.WaitGroup
	for _, spec := range specs {
		ep := spec
		wg.Add(1)
		go func() {
			defer wg.Done()
			var failedSince time.Time
			var lastHandshakeAt time.Time
			var readyAt time.Time
			var serverVersion string
			var pluginVersion string
			alertSent := false
			isReady := false
			lastLoggedErr := ""

			recordFailure := func(err error, listening bool) {
				now := time.Now()
				if failedSince.IsZero() {
					failedSince = now
				}
				errMsg := err.Error()
				if errMsg != lastLoggedErr {
					if listening {
						log.Printf("[plugin] %s (%s) 暂未就绪: %v", ep.name, ep.address, err)
					} else {
						log.Printf("[plugin] %s (%s) 暂未就绪: %v；将在后台每 %s 自动重试", ep.name, ep.address, err, retryInterval)
					}
					lastLoggedErr = errMsg
				}
				shouldAlert := !alertSent && now.Sub(failedSince) >= alertAfter
				if shouldAlert {
					alertSent = true
				}
				isReady = false
				var lastHandshakeMs, readyMs int64
				if !lastHandshakeAt.IsZero() {
					lastHandshakeMs = lastHandshakeAt.UnixMilli()
				}
				if !readyAt.IsZero() {
					readyMs = readyAt.UnixMilli()
				}
				updated := emitStatus(ep.index, EndpointStatus{
					Key:             ep.key,
					Name:            ep.name,
					Address:         ep.address,
					Listening:       listening,
					Ready:           false,
					LastError:       errMsg,
					FailedSince:     failedSince.UnixMilli(),
					AlertSent:       alertSent,
					LastTriedAt:     now.UnixMilli(),
					LastHandshakeAt: lastHandshakeMs,
					ReadyAt:         readyMs,
					ServerVersion:   serverVersion,
					PluginVersion:   pluginVersion,
				})
				if shouldAlert {
					log.Printf("[plugin] %s (%s) 持续未就绪已达 %s，触发告警", ep.name, ep.address, alertAfter)
					dispatchAlert(AlertEvent{
						Event:       "outage",
						Endpoint:    updated,
						FailedSince: failedSince,
						OccurredAt:  now,
					})
				}
			}

			waitRetry := func() bool {
				timer := time.NewTimer(retryInterval)
				defer timer.Stop()
				select {
				case <-ctx.Done():
					return false
				case <-timer.C:
					return true
				}
			}

			for {
				if ctx.Err() != nil {
					return
				}
				if ep.staticErr != nil {
					recordFailure(ep.staticErr, false)
					if !waitRetry() {
						return
					}
					continue
				}
				if err := ValidateListenAddress(ep.address); err != nil {
					recordFailure(fmt.Errorf("监听地址无效: %w", err), false)
					if !waitRetry() {
						return
					}
					continue
				}
				if err := db.PingContext(ctx); err != nil {
					if ctx.Err() != nil {
						return
					}
					recordFailure(fmt.Errorf("数据库连接失败: %w", err), false)
					if !waitRetry() {
						return
					}
					continue
				}
				listener, err := net.Listen("tcp", ep.address)
				if err != nil {
					recordFailure(fmt.Errorf("绑定监听端口失败: %w", err), false)
					if !waitRetry() {
						return
					}
					continue
				}

				now := time.Now()
				// 若端口此前处于绑定失败阶段且尚未触发告警，则从成功监听时刻重新计时，
				// 避免绑定失败耗时挤压 MC 握手等待窗口。
				if failedSince.IsZero() || !alertSent {
					failedSince = now
				}
				lastLoggedErr = ""
				isReady = false
				currentHandshakeTimeout := baseHandshakeTimeout
				boundAddr := listener.Addr().String()
				var lastHandshakeMs int64
				if !lastHandshakeAt.IsZero() {
					lastHandshakeMs = lastHandshakeAt.UnixMilli()
				}
				emitStatus(ep.index, EndpointStatus{
					Key:             ep.key,
					Name:            ep.name,
					Address:         boundAddr,
					Listening:       true,
					Ready:           false,
					FailedSince:     failedSince.UnixMilli(),
					AlertSent:       alertSent,
					LastTriedAt:     now.UnixMilli(),
					LastHandshakeAt: lastHandshakeMs,
					ServerVersion:   serverVersion,
					PluginVersion:   pluginVersion,
				})
				log.Printf("%s已开始监听：http://%s（等待 MC 插件握手后就绪）", ep.name, boundAddr)

				httpServer := &http.Server{
					Addr:              boundAddr,
					Handler:           ep.httpHandler,
					ReadHeaderTimeout: 5 * time.Second,
					ReadTimeout:       10 * time.Second,
					WriteTimeout:      15 * time.Second,
					IdleTimeout:       30 * time.Second,
					MaxHeaderBytes:    16 * 1024,
				}
				serveErrCh := make(chan error, 1)
				go func() {
					err := httpServer.Serve(listener)
					if errors.Is(err, http.ErrServerClosed) {
						serveErrCh <- nil
						return
					}
					serveErrCh <- err
				}()

				var deadlineTimer *time.Timer
				var deadlineCh <-chan time.Time
				stopDeadlineTimer := func() {
					if deadlineTimer != nil {
						if !deadlineTimer.Stop() {
							select {
							case <-deadlineTimer.C:
							default:
							}
						}
						deadlineTimer = nil
					}
					deadlineCh = nil
				}
				scheduleDeadline := func(now time.Time) {
					stopDeadlineTimer()
					var target time.Time
					if isReady {
						target = lastHandshakeAt.Add(currentHandshakeTimeout)
					} else if !alertSent && !failedSince.IsZero() {
						target = failedSince.Add(alertAfter)
					}
					if target.IsZero() {
						return
					}
					wait := time.Until(target)
					if wait < 0 {
						wait = 0
					}
					deadlineTimer = time.NewTimer(wait)
					deadlineCh = deadlineTimer.C
				}
				scheduleDeadline(now)

			serveLoop:
				for {
					select {
					case <-ctx.Done():
						stopDeadlineTimer()
						shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
						_ = httpServer.Shutdown(shutdownCtx)
						cancel()
						<-serveErrCh
						return
					case serveErr := <-serveErrCh:
						stopDeadlineTimer()
						_ = listener.Close()
						if ctx.Err() != nil {
							return
						}
						if serveErr == nil {
							serveErr = errors.New("listener 意外停止")
						}
						recordFailure(fmt.Errorf("监听异常中断: %w", serveErr), false)
						if !waitRetry() {
							return
						}
						break serveLoop
					case <-ep.activity.notify:
						act, ok := ep.activity.Drain()
						if !ok {
							continue
						}
						actTime := act.OccurredAt
						if actTime.IsZero() {
							actTime = time.Now()
						}
						wasReady := isReady
						wasAlertSent := alertSent
						prevFailedSince := failedSince
						lastHandshakeAt = actTime
						if act.ServerVersion != "" {
							serverVersion = act.ServerVersion
						}
						if act.PluginVersion != "" {
							pluginVersion = act.PluginVersion
						}
						if act.HeartbeatIntervalSeconds > 0 {
							currentHandshakeTimeout = effectiveHandshakeTimeout(baseHandshakeTimeout, act.HeartbeatIntervalSeconds)
						}
						if !wasReady {
							readyAt = actTime
						}
						isReady = true
						alertSent = false
						failedSince = time.Time{}
						lastLoggedErr = ""
						updated := emitStatus(ep.index, EndpointStatus{
							Key:             ep.key,
							Name:            ep.name,
							Address:         boundAddr,
							Listening:       true,
							Ready:           true,
							LastTriedAt:     actTime.UnixMilli(),
							LastHandshakeAt: lastHandshakeAt.UnixMilli(),
							ReadyAt:         readyAt.UnixMilli(),
							ServerVersion:   serverVersion,
							PluginVersion:   pluginVersion,
						})
						if !wasReady {
							log.Printf("%s已与 MC 插件完成握手并就绪（http://%s）", ep.name, boundAddr)
						}
						if wasAlertSent {
							log.Printf("[plugin] %s (%s) 已恢复就绪，发送恢复通知", ep.name, boundAddr)
							dispatchAlert(AlertEvent{
								Event:       "recovery",
								Endpoint:    updated,
								FailedSince: prevFailedSince,
								OccurredAt:  actTime,
							})
						}
						scheduleDeadline(actTime)
					case <-deadlineCh:
						deadlineTimer = nil
						deadlineCh = nil
						now := time.Now()
						if isReady && now.Sub(lastHandshakeAt) >= currentHandshakeTimeout {
							isReady = false
							failedSince = now
							lastLoggedErr = "MC 插件心跳超时"
							log.Printf("[plugin] %s (%s) 超过 %s 未收到 MC 插件心跳，退回等待握手状态", ep.name, boundAddr, currentHandshakeTimeout)
							emitStatus(ep.index, EndpointStatus{
								Key:             ep.key,
								Name:            ep.name,
								Address:         boundAddr,
								Listening:       true,
								Ready:           false,
								LastError:       lastLoggedErr,
								FailedSince:     failedSince.UnixMilli(),
								AlertSent:       alertSent,
								LastTriedAt:     now.UnixMilli(),
								LastHandshakeAt: lastHandshakeAt.UnixMilli(),
								ReadyAt:         readyAt.UnixMilli(),
								ServerVersion:   serverVersion,
								PluginVersion:   pluginVersion,
							})
						}
						if !isReady && !alertSent && !failedSince.IsZero() && now.Sub(failedSince) >= alertAfter {
							alertSent = true
							errMsg := lastLoggedErr
							if errMsg == "" {
								errMsg = "等待 MC 插件握手超时"
							}
							var lastHandshakeMs, readyMs int64
							if !lastHandshakeAt.IsZero() {
								lastHandshakeMs = lastHandshakeAt.UnixMilli()
							}
							if !readyAt.IsZero() {
								readyMs = readyAt.UnixMilli()
							}
							updated := emitStatus(ep.index, EndpointStatus{
								Key:             ep.key,
								Name:            ep.name,
								Address:         boundAddr,
								Listening:       true,
								Ready:           false,
								LastError:       errMsg,
								FailedSince:     failedSince.UnixMilli(),
								AlertSent:       true,
								LastTriedAt:     now.UnixMilli(),
								LastHandshakeAt: lastHandshakeMs,
								ReadyAt:         readyMs,
								ServerVersion:   serverVersion,
							})
							log.Printf("[plugin] %s (%s) 持续未就绪已达 %s，触发告警", ep.name, boundAddr, alertAfter)
							dispatchAlert(AlertEvent{
								Event:       "outage",
								Endpoint:    updated,
								FailedSince: failedSince,
								OccurredAt:  now,
							})
						}
						scheduleDeadline(now)
					}
				}
			}
		}()
	}

	wg.Wait()
	return nil
}
