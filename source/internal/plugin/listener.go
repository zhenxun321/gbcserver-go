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
)

// EndpointStatus 描述单个内网插件监听端口的实时就绪与告警状态。
type EndpointStatus struct {
	Key         string `json:"key"`
	Name        string `json:"name"`
	Address     string `json:"address"`
	Ready       bool   `json:"ready"`
	LastError   string `json:"lastError,omitempty"`
	FailedSince int64  `json:"failedSince,omitempty"`
	AlertSent   bool   `json:"alertSent,omitempty"`
	LastTriedAt int64  `json:"lastTriedAt,omitempty"`
	ReadyAt     int64  `json:"readyAt,omitempty"`
}

// AlertEvent 描述单个内网插件端口持续未就绪告警或恢复事件。
type AlertEvent struct {
	Event       string
	Endpoint    EndpointStatus
	FailedSince time.Time
	OccurredAt  time.Time
}

// ManagedOptions 配置非阻塞托管模式下插件端口的后台重试与告警回调。
type ManagedOptions struct {
	RetryInterval  time.Duration
	AlertAfter     time.Duration
	OnStatusChange func([]EndpointStatus)
	OnAlert        func(context.Context, AlertEvent)
}

// ListenerConfig 配置仅供内网访问的白名单与兑换接口。
type ListenerConfig struct {
	WhitelistAddress        string
	CouponAddress           string
	ExpectedServerID        string
	AllowedCIDRs            string
	SignTimezoneOffsetHours int
	SignTimezoneExplicit    bool
	ReadDB                  *sql.DB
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
	handler := &Handler{
		Tokens:           tokens,
		Whitelist:        service,
		Coupons:          service,
		Items:            service,
		ExpectedServerID: strings.TrimSpace(config.ExpectedServerID),
		AllowedPrefixes:  allowedPrefixes,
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

// ServeManaged 以非阻塞方式独立托管白名单与兑换两个内网监听端口：
// 启动时若端口/网卡暂未就绪，不会中断或阻塞主服务启动，而是在后台按固定间隔各自独立重试，
// 持续不可用达到阈值后触发告警回调，恢复就绪后触发恢复回调。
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
	handler := &Handler{
		Tokens:           tokens,
		Whitelist:        service,
		Coupons:          service,
		Items:            service,
		ExpectedServerID: strings.TrimSpace(config.ExpectedServerID),
		AllowedPrefixes:  allowedPrefixes,
	}

	whitelistAddr := strings.TrimSpace(config.WhitelistAddress)
	couponAddr := strings.TrimSpace(config.CouponAddress)
	duplicateAddr := whitelistAddr != "" && strings.EqualFold(whitelistAddr, couponAddr)

	var statusMu sync.Mutex
	statuses := []EndpointStatus{
		{Key: "whitelist", Name: "白名单插件", Address: whitelistAddr},
		{Key: "coupon", Name: "兑换插件", Address: couponAddr},
	}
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
	// 发布初始状态，确保管理后台立即能看到两个插件端口配置。
	if opts.OnStatusChange != nil {
		snapshot := make([]EndpointStatus, len(statuses))
		copy(snapshot, statuses)
		opts.OnStatusChange(snapshot)
	}

	type managedSpec struct {
		index       int
		key         string
		name        string
		address     string
		httpHandler http.Handler
		staticErr   error
	}
	specs := []managedSpec{
		{
			index:       0,
			key:         "whitelist",
			name:        "白名单插件",
			address:     whitelistAddr,
			httpHandler: NewWhitelistHTTPHandler(handler),
			staticErr:   cidrErr,
		},
		{
			index:       1,
			key:         "coupon",
			name:        "兑换插件",
			address:     couponAddr,
			httpHandler: NewCouponHTTPHandler(handler),
			staticErr:   cidrErr,
		},
	}
	if specs[1].staticErr == nil && duplicateAddr {
		specs[1].staticErr = errors.New("白名单和兑换码必须使用不同监听地址")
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
			alertSent := false
			lastLoggedErr := ""

			recordFailure := func(err error) {
				now := time.Now()
				if failedSince.IsZero() {
					failedSince = now
				}
				errMsg := err.Error()
				if errMsg != lastLoggedErr {
					log.Printf("[plugin] %s (%s) 暂未就绪: %v；将在后台每 %s 自动重试", ep.name, ep.address, err, retryInterval)
					lastLoggedErr = errMsg
				}
				shouldAlert := !alertSent && now.Sub(failedSince) >= alertAfter
				if shouldAlert {
					alertSent = true
				}
				updated := emitStatus(ep.index, EndpointStatus{
					Key:         ep.key,
					Name:        ep.name,
					Address:     ep.address,
					Ready:       false,
					LastError:   errMsg,
					FailedSince: failedSince.UnixMilli(),
					AlertSent:   alertSent,
					LastTriedAt: now.UnixMilli(),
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
					recordFailure(ep.staticErr)
					if !waitRetry() {
						return
					}
					continue
				}
				if err := ValidateListenAddress(ep.address); err != nil {
					recordFailure(fmt.Errorf("监听地址无效: %w", err))
					if !waitRetry() {
						return
					}
					continue
				}
				if err := db.PingContext(ctx); err != nil {
					if ctx.Err() != nil {
						return
					}
					recordFailure(fmt.Errorf("数据库连接失败: %w", err))
					if !waitRetry() {
						return
					}
					continue
				}
				listener, err := net.Listen("tcp", ep.address)
				if err != nil {
					recordFailure(fmt.Errorf("绑定监听端口失败: %w", err))
					if !waitRetry() {
						return
					}
					continue
				}

				now := time.Now()
				wasAlertSent := alertSent
				prevFailedSince := failedSince
				alertSent = false
				failedSince = time.Time{}
				lastLoggedErr = ""

				boundAddr := listener.Addr().String()
				updated := emitStatus(ep.index, EndpointStatus{
					Key:         ep.key,
					Name:        ep.name,
					Address:     boundAddr,
					Ready:       true,
					LastTriedAt: now.UnixMilli(),
					ReadyAt:     now.UnixMilli(),
				})
				log.Printf("%s内网接口已启动：http://%s", ep.name, boundAddr)
				if wasAlertSent {
					log.Printf("[plugin] %s (%s) 已恢复就绪，发送恢复通知", ep.name, boundAddr)
					dispatchAlert(AlertEvent{
						Event:       "recovery",
						Endpoint:    updated,
						FailedSince: prevFailedSince,
						OccurredAt:  now,
					})
				}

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

				select {
				case <-ctx.Done():
					shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					_ = httpServer.Shutdown(shutdownCtx)
					cancel()
					<-serveErrCh
					return
				case serveErr := <-serveErrCh:
					_ = listener.Close()
					if ctx.Err() != nil {
						return
					}
					if serveErr == nil {
						serveErr = errors.New("listener 意外停止")
					}
					recordFailure(fmt.Errorf("监听异常中断: %w", serveErr))
					if !waitRetry() {
						return
					}
				}
			}
		}()
	}

	wg.Wait()
	return nil
}
