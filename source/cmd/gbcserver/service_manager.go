package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"gbcserver/source/internal/store"
)

type serviceExit struct {
	name string
	code int
}

type managedRuntime struct {
	cancel  context.CancelFunc
	results chan serviceExit
	ready   chan string
	db      *sql.DB
}

func (r *managedRuntime) stop(remaining int) {
	if r == nil {
		return
	}
	r.cancel()
	waitForServiceExits(r.results, remaining)
	if r.db != nil {
		_ = r.db.Close()
		r.db = nil
	}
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
	if action == "stop" && strings.TrimSpace(*dataDir) == "" {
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
	commands := make(chan managedCommand, 1)
	var control *controlServer
	defer func() {
		if control != nil {
			control.Close()
		}
	}()

	processContext, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	var trayDone <-chan error
	trayUpdates := make(chan trayUpdate, 1)
	if tray {
		result := make(chan error, 1)
		go func() { result <- runWindowsTray(dataDir, "", webURLFromDataDir(dataDir), trayUpdates) }()
		trayDone = result
	}

	webArgs, pluginArgs := managedServiceArgs(dataDir)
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
		runtime, err := startManagedRuntime(processContext, dataDir, webArgs, pluginArgs, adminControl)
		if err != nil {
			cliFprintln(os.Stderr, "GBC Server 启动失败:", err)
			return 1
		}
		exited, err := waitManagedRuntimeReady(runtime, processContext)
		if err != nil {
			runtime.stop(2 - exited)
			if processContext.Err() != nil {
				return 0
			}
			cliFprintln(os.Stderr, "GBC Server 启动失败:", err)
			return 1
		}
		if control == nil {
			control, err = startControlServer(dataDir, commands)
			if err != nil {
				runtime.stop(2)
				cliFprintln(os.Stderr, "GBC Server 管理通道启动失败:", err)
				return 1
			}
		}

	commandLoop:
		for {
			select {
			case command := <-commands:
				if command.Action == "reload" {
					runtime.stop(2)
					candidateWebArgs, candidatePluginArgs := managedServiceArgs(dataDir)
					candidateRuntime, startErr := startManagedRuntime(processContext, dataDir, candidateWebArgs, candidatePluginArgs, adminControl)
					var candidateExited int
					startupErr := startErr
					if startupErr == nil {
						candidateExited, startupErr = waitManagedRuntimeReady(candidateRuntime, processContext)
					}
					if startupErr != nil {
						if candidateRuntime != nil {
							candidateRuntime.stop(2 - candidateExited)
						}
						if processContext.Err() != nil {
							return 0
						}
						cliFprintln(os.Stderr, "数据库配置启动失败，正在恢复当前服务:", startupErr)
						webArgs, pluginArgs = managedServiceArgs(dataDir)
						restoredRuntime, restoreStartErr := startManagedRuntime(processContext, dataDir, webArgs, pluginArgs, adminControl)
						var restoredExited int
						restoreErr := restoreStartErr
						if restoreErr == nil {
							restoredExited, restoreErr = waitManagedRuntimeReady(restoredRuntime, processContext)
						}
						if restoreErr != nil {
							if restoredRuntime != nil {
								restoredRuntime.stop(2 - restoredExited)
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
					select {
					case trayUpdates <- trayUpdate{webURL: webURLFromDataDir(dataDir)}:
					default:
					}
					runtime = candidateRuntime
					cliFprintln(os.Stdout, "GBC Server 配置已重新加载；Web 与插件 listener 已就绪。")
					continue commandLoop
				}
				runtime.stop(2)
				if command.Action == "stop" {
					cliFprintln(os.Stdout, "GBC Server 正在停止。")
					return 0
				}
			case result := <-runtime.results:
				runtime.stop(1)
				if processContext.Err() != nil {
					return 0
				}
				if result.code == 0 {
					cliFprintf(os.Stderr, "%s 服务意外退出。\n", result.name)
					return 1
				}
				return result.code
			case <-processContext.Done():
				runtime.stop(2)
				return 0
			case err := <-trayDone:
				if errors.Is(err, errWindowsTrayUnavailable) {
					cliFprintln(os.Stderr, "未检测到 Windows 桌面托盘环境，已自动切换为无托盘模式继续运行。")
					trayDone = nil
					continue commandLoop
				}
				runtime.stop(2)
				if err != nil {
					cliFprintln(os.Stderr, "Windows 托盘退出:", err)
					return 1
				}
				return 0
			}
		}
	}
}

func startManagedRuntime(processContext context.Context, dataDir string, webArgs, pluginArgs []string, adminControl func(string) error) (*managedRuntime, error) {
	sharedDB, err := openNormalizedDB(filepath.Join(dataDir, "gbcserver.db"))
	if err != nil {
		return nil, err
	}
	serviceContext, cancel := context.WithCancel(processContext)
	runtime := &managedRuntime{cancel: cancel, results: make(chan serviceExit, 2), ready: make(chan string, 2), db: sharedDB}
	go func() {
		runtime.results <- serviceExit{name: "Web", code: runWebServeWithDB(webArgs, serviceContext, runtime.ready, adminControl, sharedDB)}
	}()
	go func() {
		runtime.results <- serviceExit{name: "插件", code: runPluginServeWithDB(pluginArgs, serviceContext, runtime.ready, sharedDB)}
	}()
	return runtime, nil
}

func waitManagedRuntimeReady(runtime *managedRuntime, processContext context.Context) (int, error) {
	ready := make(map[string]bool, 2)
	for len(ready) < 2 {
		select {
		case name := <-runtime.ready:
			ready[name] = true
		case result := <-runtime.results:
			return 1, fmt.Errorf("%s 服务在 listener 就绪前退出（退出码 %d）", result.name, result.code)
		case <-processContext.Done():
			return 0, processContext.Err()
		}
	}
	return 0, nil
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

func managedServiceArgs(dataDir string) ([]string, []string) {
	webArgs := []string{"--data-dir", dataDir}
	return webArgs, append([]string(nil), webArgs...)
}

func waitForServiceExits(results <-chan serviceExit, count int) {
	for index := 0; index < count; index++ {
		<-results
	}
}
