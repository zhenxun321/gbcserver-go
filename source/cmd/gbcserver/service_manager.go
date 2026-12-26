package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"gbcserver/source/internal/logging"
	"gbcserver/source/internal/plugin"
	"gbcserver/source/internal/store"
)

type serviceExit struct {
	name string
	code int
}

type pluginRuntimeBridge struct {
	mu                sync.RWMutex
	statuses          []plugin.EndpointStatus
	alertFn           func(context.Context, plugin.AlertEvent)
	onLogConfigChange func(logging.Config)
	nodeTracker       *plugin.NodeTracker
	unlockAdminFn     func() int
}

func (b *pluginRuntimeBridge) SetStatuses(items []plugin.EndpointStatus) {
	if b == nil {
		return
	}
	copied := make([]plugin.EndpointStatus, len(items))
	copy(copied, items)
	b.mu.Lock()
	b.statuses = copied
	b.mu.Unlock()
}

func (b *pluginRuntimeBridge) Statuses() []plugin.EndpointStatus {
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

func (b *pluginRuntimeBridge) SetAlertHandler(fn func(context.Context, plugin.AlertEvent)) {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.alertFn = fn
	b.mu.Unlock()
}

func (b *pluginRuntimeBridge) DispatchAlert(ctx context.Context, event plugin.AlertEvent) {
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

func (b *pluginRuntimeBridge) SetUnlockAdminHandler(fn func() int) {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.unlockAdminFn = fn
	b.mu.Unlock()
}

func (b *pluginRuntimeBridge) UnlockAdmin() int {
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

type managedRuntime struct {
	cancel     context.CancelFunc
	webResults chan serviceExit
	pluginDone chan struct{}
	ready      chan string
	db         *sql.DB
	readDB     *sql.DB
	bridge     *pluginRuntimeBridge
}

func (r *managedRuntime) stop(webAlreadyExited bool) {
	if r == nil {
		return
	}
	r.cancel()
	if !webAlreadyExited {
		<-r.webResults
	}
	<-r.pluginDone
	store.CloseReadWritePool(r.db, r.readDB)
	r.db = nil
	r.readDB = nil
}

type trayUpdate struct {
	webURL string
}

func runControlCommand(action string, args []string) int {
	commandName := action
	synopsis := "[--data-dir <data目录>]"
	flags := newCommandFlags(commandName, synopsis)
	dataDir := flags.String("data-dir", defaultDataDir(), "运行实例使用的 data 文件夹本身")
	if code, stop := parseCommandFlags(flags, args); stop {
		return code
	}
	if (action == "stop" || action == "reload") && strings.TrimSpace(*dataDir) == "" {
		cliFprintln(os.Stderr, "--data-dir 不能为空")
		return 2
	}
	resolvedDataDir, err := filepath.Abs(strings.TrimSpace(*dataDir))
	if err != nil {
		cliFprintln(os.Stderr, "解析 --data-dir 失败:", err)
		return 2
	}
	if err := sendControlCommand(resolvedDataDir, action); err != nil {
		cliFprintln(os.Stderr, err)
		return 1
	}
	if action == "stop" {
		cliFprintln(os.Stdout, "停止请求已发送。")
	} else {
		cliFprintln(os.Stdout, "重载请求已发送。")
	}
	return 0
}

var errWindowsTrayUnavailable = errors.New("windows tray unavailable")

func runManagedStart(dataDir, _ string, tray bool) int {
	return runManagedStartWithOptions(dataDir, tray, true)
}

func runManagedStartWithOptions(dataDir string, tray, strictLocalAdminSetup bool) int {
	commands := make(chan managedCommand, 1)
	var control *controlServer
	defer func() {
		if control != nil {
			control.Close()
		}
	}()

	processContext, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()

	logRotator, logErr := logging.NewRotatingFileWriter(filepath.Join(dataDir, "gbcserver.log"), loadLogConfigFromDataDir(dataDir))
	if logErr == nil {
		prevLogOutput := log.Writer()
		defer func() {
			log.SetOutput(prevLogOutput)
			_ = logRotator.Close()
		}()
		if tray || os.Getenv("GBCSERVER_DAEMON") == "1" {
			log.SetOutput(logRotator)
		} else {
			log.SetOutput(io.MultiWriter(prevLogOutput, logRotator))
		}
		logRotator.StartAutoCleanup(processContext, time.Hour)
	}
	onLogConfigChange := func(cfg logging.Config) {
		if logRotator != nil {
			_, _ = logRotator.UpdateConfig(cfg)
		}
	}

	var trayDone <-chan error
	trayUpdates := make(chan trayUpdate, 1)
	if tray {
		result := make(chan error, 1)
		go func() { result <- runWindowsTray(dataDir, "", webURLFromDataDir(dataDir), trayUpdates) }()
		trayDone = result
	}

	webArgs, pluginArgs := managedServiceArgs(dataDir, strictLocalAdminSetup)
	adminControl := func(action string) error {
		if action == "install-autostart" {
			return configureAutostartPlatform(dataDir, true)
		}
		if action == "uninstall-autostart" {
			return configureAutostartPlatform(dataDir, false)
		}
		select {
		case commands <- managedCommand{Action: action}:
			return nil
		case <-processContext.Done():
			return processContext.Err()
		}
	}
	for {
		runtime, err := startManagedRuntime(processContext, dataDir, webArgs, pluginArgs, adminControl, onLogConfigChange)
		if err != nil {
			cliFprintln(os.Stderr, "GBC Server 启动失败:", err)
			return 1
		}
		webExited, err := waitManagedRuntimeReady(runtime, processContext)
		if err != nil {
			runtime.stop(webExited)
			if processContext.Err() != nil {
				return 0
			}
			cliFprintln(os.Stderr, "GBC Server 启动失败:", err)
			return 1
		}
		// 必须在发布控制通道之前捕获基线配置快照，避免外部收到就绪信号后立即改库导致快照被脏配置污染。
		lastGoodConfig, _ := snapshotManagedConfig(processContext, runtime.db)
		if control == nil {
			control, err = startControlServer(dataDir, commands)
			if err != nil {
				runtime.stop(false)
				cliFprintln(os.Stderr, "GBC Server 管理通道启动失败:", err)
				return 1
			}
		}

	commandLoop:
		for {
			select {
			case command := <-commands:
				if command.Action == "unlock-admin" {
					cleared := runtime.bridge.UnlockAdmin()
					log.Printf("[SECURITY] 收到 CLI 管理员配置变更通知，已立即解除管理员登录锁定（清除 %d 条记录）", cleared)
					continue commandLoop
				}
				if command.Action == "reload" {
					runtime.stop(false)
					pendingImport, pendingErr := store.ConsumePendingImport(dataDir)
					if pendingErr != nil {
						log.Printf("[BACKUP] 读取待应用导入任务失败: %v", pendingErr)
					} else if pendingImport != nil {
						applyErr := store.ApplyStagedImport(
							*pendingImport,
							filepath.Join(dataDir, "gbcserver.db"),
							filepath.Join(dataDir, "avatars"),
							filepath.Join(dataDir, "web", "items"),
						)
						_ = os.RemoveAll(pendingImport.StageDir)
						if applyErr != nil {
							log.Printf("[BACKUP] 应用备份导入失败: %v", applyErr)
						} else {
							log.Printf("[BACKUP] 已成功应用备份导入（schema=%s, avatars=%d, shopItems=%d, preBackup=%s）",
								pendingImport.MigratedToSchema, pendingImport.AvatarCount, pendingImport.ShopItemCount, pendingImport.PreImportBackupZip)
							// 导入了全新数据库后，不沿用旧库快照做配置回滚。
							lastGoodConfig = nil
						}
					}
					candidateWebArgs, candidatePluginArgs := managedServiceArgs(dataDir, strictLocalAdminSetup)
					candidateRuntime, startErr := startManagedRuntime(processContext, dataDir, candidateWebArgs, candidatePluginArgs, adminControl, onLogConfigChange)
					var candidateWebExited bool
					startupErr := startErr
					if startupErr == nil {
						candidateWebExited, startupErr = waitManagedRuntimeReady(candidateRuntime, processContext)
					}
					if startupErr != nil {
						if candidateRuntime != nil {
							candidateRuntime.stop(candidateWebExited)
						}
						if processContext.Err() != nil {
							return 0
						}
						cliFprintln(os.Stderr, "数据库配置启动失败，正在恢复当前服务:", startupErr)
						if len(lastGoodConfig) > 0 {
							if rollbackErr := restoreManagedConfig(processContext, dataDir, lastGoodConfig); rollbackErr != nil {
								cliFprintln(os.Stderr, "恢复原配置也失败:", rollbackErr)
								return 1
							}
						}
						restoredRuntime, restoreStartErr := startManagedRuntime(processContext, dataDir, webArgs, pluginArgs, adminControl, onLogConfigChange)
						var restoredWebExited bool
						restoreErr := restoreStartErr
						if restoreErr == nil {
							restoredWebExited, restoreErr = waitManagedRuntimeReady(restoredRuntime, processContext)
						}
						if restoreErr != nil {
							if restoredRuntime != nil {
								restoredRuntime.stop(restoredWebExited)
							}
							if processContext.Err() != nil {
								return 0
							}
							cliFprintln(os.Stderr, "恢复原配置也失败:", restoreErr)
							return 1
						}
						cliFprintln(os.Stderr, "当前数据库配置已恢复，服务继续运行。")
						runtime = restoredRuntime
						continue commandLoop
					}
					webArgs, pluginArgs = candidateWebArgs, candidatePluginArgs
					if snap, snapErr := snapshotManagedConfig(processContext, candidateRuntime.db); snapErr == nil {
						lastGoodConfig = snap
						onLogConfigChange(logging.ParseConfig(snap["logMaxSizeMB"], snap["logMaxBackups"], snap["logMaxAgeDays"]))
					}
					select {
					case trayUpdates <- trayUpdate{webURL: webURLFromDataDir(dataDir)}:
					default:
					}
					runtime = candidateRuntime
					cliFprintln(os.Stdout, "GBC Server 配置已重新加载；Web listener 已就绪，插件 listener 将在后台自动同步。")
					continue commandLoop
				}
				runtime.stop(false)
				if command.Action == "restart" {
					cliFprintln(os.Stdout, "GBC Server 正在重启至新版本。")
					return exitCodeRestartRequested
				}
				if command.Action == "stop" {
					cliFprintln(os.Stdout, "GBC Server 正在停止。")
					return 0
				}
			case result := <-runtime.webResults:
				runtime.stop(true)
				if processContext.Err() != nil {
					return 0
				}
				if result.code == 0 {
					cliFprintf(os.Stderr, "%s 服务意外退出。\n", result.name)
					return 1
				}
				return result.code
			case <-processContext.Done():
				runtime.stop(false)
				return 0
			case err := <-trayDone:
				if errors.Is(err, errWindowsTrayUnavailable) {
					cliFprintln(os.Stderr, "未检测到 Windows 桌面托盘环境，已自动切换为无托盘模式继续运行。")
					trayDone = nil
					continue commandLoop
				}
				runtime.stop(false)
				if err != nil {
					cliFprintln(os.Stderr, "Windows 托盘退出:", err)
					return 1
				}
				return 0
			}
		}
	}
}

func startManagedRuntime(processContext context.Context, dataDir string, webArgs, pluginArgs []string, adminControl func(string) error, onLogConfigChange func(logging.Config)) (*managedRuntime, error) {
	dbFilePath := filepath.Join(dataDir, "gbcserver.db")
	sharedDB, err := openNormalizedDB(dbFilePath)
	if err != nil {
		return nil, err
	}
	sharedReadDB, readErr := store.OpenReadPool(dbFilePath, 0)
	if readErr != nil {
		sharedReadDB = sharedDB
	}
	serviceContext, cancel := context.WithCancel(processContext)
	bridge := &pluginRuntimeBridge{
		onLogConfigChange: onLogConfigChange,
		nodeTracker:       plugin.NewNodeTracker(),
	}
	runtime := &managedRuntime{
		cancel:     cancel,
		webResults: make(chan serviceExit, 1),
		pluginDone: make(chan struct{}),
		ready:      make(chan string, 1),
		db:         sharedDB,
		readDB:     sharedReadDB,
		bridge:     bridge,
	}
	go func() {
		runtime.webResults <- serviceExit{name: "Web", code: runWebServeWithOptions(webArgs, serviceContext, runtime.ready, adminControl, sharedDB, sharedReadDB, bridge)}
	}()
	go func() {
		defer close(runtime.pluginDone)
		runPluginServeManaged(pluginArgs, serviceContext, sharedDB, sharedReadDB, bridge.nodeTracker, plugin.ManagedOptions{
			OnStatusChange: bridge.SetStatuses,
			OnAlert:        bridge.DispatchAlert,
		})
	}()
	return runtime, nil
}

func waitManagedRuntimeReady(runtime *managedRuntime, processContext context.Context) (bool, error) {
	for {
		select {
		case name := <-runtime.ready:
			if name == "Web" {
				return false, nil
			}
		case result := <-runtime.webResults:
			return true, fmt.Errorf("%s 服务在 listener 就绪前退出（退出码 %d）", result.name, result.code)
		case <-processContext.Done():
			return false, processContext.Err()
		}
	}
}

func loadLogConfigFromDataDir(dataDir string) logging.Config {
	cfg := logging.DefaultConfig()
	dbPath := filepath.Join(dataDir, "gbcserver.db")
	if _, err := os.Stat(dbPath); err != nil {
		return cfg
	}
	db, err := openNormalizedDB(dbPath)
	if err != nil {
		return cfg
	}
	defer db.Close()
	configStore := store.ConfigStore{DB: db}
	allCfg, err := configStore.GetAll(context.Background())
	if err != nil {
		return cfg
	}
	return logging.ParseConfig(allCfg["logMaxSizeMB"], allCfg["logMaxBackups"], allCfg["logMaxAgeDays"])
}

func webURLFromDataDir(dataDir string) string {
	httpPort := "80"
	httpsPort := "443"
	db, err := openNormalizedDB(filepath.Join(dataDir, "gbcserver.db"))
	if err == nil {
		configStore := store.ConfigStore{DB: db}
		if value, ok, readErr := configStore.Get(context.Background(), "httpPort"); readErr == nil && ok && strings.TrimSpace(value) != "" {
			httpPort = strings.TrimSpace(value)
		}
		if value, ok, readErr := configStore.Get(context.Background(), "httpsPort"); readErr == nil && ok && strings.TrimSpace(value) != "" {
			httpsPort = strings.TrimSpace(value)
		}
		_ = db.Close()
	}
	parsedHTTP, err := strconv.Atoi(httpPort)
	if err != nil || parsedHTTP < 0 || parsedHTTP > 65535 {
		parsedHTTP = 80
	}
	if parsedHTTP == 0 {
		parsedHTTPS, httpsErr := strconv.Atoi(httpsPort)
		if httpsErr != nil || parsedHTTPS < 1 || parsedHTTPS > 65535 {
			parsedHTTPS = 443
		}
		return "https://127.0.0.1:" + strconv.Itoa(parsedHTTPS) + "/"
	}
	return "http://127.0.0.1:" + strconv.Itoa(parsedHTTP) + "/"
}

func managedServiceArgs(dataDir string, strictLocalAdminSetup ...bool) ([]string, []string) {
	pluginArgs := []string{"--data-dir", dataDir}
	webArgs := append([]string(nil), pluginArgs...)
	if len(strictLocalAdminSetup) > 0 && !strictLocalAdminSetup[0] {
		webArgs = append(webArgs, "--strict-local-admin-setup=false")
	}
	return webArgs, pluginArgs
}

func isRollbackProtectedConfigKey(key string) bool {
	return key == "adminPasswordHash" || key == "adminTOTPSecret" || strings.HasPrefix(key, "adminTOTPUsed:")
}

func snapshotManagedConfig(ctx context.Context, db *sql.DB) (map[string]string, error) {
	if db == nil {
		return nil, errors.New("database is nil")
	}
	rows, err := db.QueryContext(ctx, "SELECT key, value FROM app_config")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	snapshot := make(map[string]string)
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return nil, err
		}
		if isRollbackProtectedConfigKey(key) {
			continue
		}
		snapshot[key] = value
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return snapshot, nil
}

func restoreManagedConfig(ctx context.Context, dataDir string, snapshot map[string]string) error {
	db, err := openNormalizedDB(filepath.Join(dataDir, "gbcserver.db"))
	if err != nil {
		return err
	}
	defer db.Close()

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, "SELECT key FROM app_config")
	if err != nil {
		return err
	}
	var toDelete []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			rows.Close()
			return err
		}
		if isRollbackProtectedConfigKey(key) {
			continue
		}
		if _, ok := snapshot[key]; !ok {
			toDelete = append(toDelete, key)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}

	for _, key := range toDelete {
		if _, err := tx.ExecContext(ctx, "DELETE FROM app_config WHERE key = ?", key); err != nil {
			return err
		}
	}
	now := time.Now().UnixMilli()
	for key, value := range snapshot {
		if isRollbackProtectedConfigKey(key) {
			continue
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO app_config(key,value,updated_at) VALUES(?,?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value,updated_at=excluded.updated_at`,
			key, value, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}
