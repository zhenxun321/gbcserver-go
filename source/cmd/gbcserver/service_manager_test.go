package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"gbcserver/source/internal/store"
	"golang.org/x/crypto/bcrypt"
)

func reserveTCPPorts(t *testing.T, count int) []int {
	t.Helper()
	listeners := make([]net.Listener, 0, count)
	ports := make([]int, 0, count)
	defer func() {
		for _, listener := range listeners {
			_ = listener.Close()
		}
	}()
	for range count {
		listener, err := net.Listen("tcp", "0.0.0.0:0")
		if err != nil {
			t.Fatal(err)
		}
		listeners = append(listeners, listener)
		ports = append(ports, listener.Addr().(*net.TCPAddr).Port)
	}
	return ports
}

func prepareManagedTestData(t *testing.T, httpPort, whitelistPort, couponPort int) string {
	t.Helper()
	dataDir := filepath.Join(t.TempDir(), "gbcserver")
	if _, _, err := bootstrapDeployment(dataDir, ""); err != nil {
		t.Fatal(err)
	}
	db, err := openNormalizedDB(filepath.Join(dataDir, "gbcserver.db"))
	if err != nil {
		t.Fatal(err)
	}
	for key, value := range map[string]string{
		"httpPort":        strconv.Itoa(httpPort),
		"whitelistListen": "127.0.0.1:" + strconv.Itoa(whitelistPort),
		"couponListen":    "127.0.0.1:" + strconv.Itoa(couponPort),
	} {
		if err := (store.ConfigStore{DB: db}).Set(context.Background(), key, value); err != nil {
			db.Close()
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return dataDir
}

func TestManagedStartPublishesControlAfterListenersAreReady(t *testing.T) {
	ports := reserveTCPPorts(t, 3)
	dataDir := prepareManagedTestData(t, ports[0], ports[1], ports[2])
	result := make(chan int, 1)
	go func() { result <- runManagedStart(dataDir, "", false) }()

	controlPath := filepath.Join(dataDir, controlFileName)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(controlPath); err == nil {
			break
		}
		select {
		case code := <-result:
			t.Fatalf("managed service exited before publishing its control state: %d", code)
		default:
		}
		time.Sleep(25 * time.Millisecond)
	}
	data, err := os.ReadFile(controlPath)
	if err != nil {
		t.Fatalf("listeners became ready without a control state: %v", err)
	}
	var state controlState
	if err := json.Unmarshal(data, &state); err != nil || state.Address == "" || state.Token == "" {
		t.Fatalf("published control state is invalid: state=%+v err=%v", state, err)
	}
	if err := sendControlCommand(dataDir, "stop"); err != nil {
		t.Fatalf("immediate stop after readiness failed: %v", err)
	}
	select {
	case code := <-result:
		if code != 0 {
			t.Fatalf("managed service stop returned %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("managed service did not stop after receiving control request")
	}
	if _, err := os.Stat(controlPath); !os.IsNotExist(err) {
		t.Fatalf("control state remained after shutdown: %v", err)
	}
}

func TestManagedStartDoesNotPublishControlWhenWebListenerFails(t *testing.T) {
	occupied, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	port := occupied.Addr().(*net.TCPAddr).Port
	pluginPorts := reserveTCPPorts(t, 2)
	dataDir := prepareManagedTestData(t, port, pluginPorts[0], pluginPorts[1])
	code := runManagedStart(dataDir, "", false)
	if code == 0 {
		t.Fatal("managed start should fail when the configured Web port is occupied")
	}
	if _, err := os.Stat(filepath.Join(dataDir, controlFileName)); !os.IsNotExist(err) {
		t.Fatalf("failed startup published a control state: %v", err)
	}
}

func TestManagedStartPublishesControlWhenPluginPortIsOccupied(t *testing.T) {
	occupiedPlugin, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupiedPlugin.Close()
	occupiedPort := occupiedPlugin.Addr().(*net.TCPAddr).Port

	ports := reserveTCPPorts(t, 2)
	dataDir := prepareManagedTestData(t, ports[0], occupiedPort, ports[1])
	result := make(chan int, 1)
	go func() { result <- runManagedStart(dataDir, "", false) }()

	controlPath := filepath.Join(dataDir, controlFileName)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(controlPath); err == nil {
			break
		}
		select {
		case code := <-result:
			t.Fatalf("插件端口被占用不应导致 managed service 退出: %d", code)
		default:
		}
		time.Sleep(25 * time.Millisecond)
	}
	if _, err := os.Stat(controlPath); err != nil {
		t.Fatalf("插件端口未就绪时 Web 应仍正常发布控制文件: %v", err)
	}
	if err := sendControlCommand(dataDir, "stop"); err != nil {
		t.Fatalf("stop 控制命令发送失败: %v", err)
	}
	select {
	case code := <-result:
		if code != 0 {
			t.Fatalf("managed service stop returned %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("managed service did not stop after receiving control request")
	}
}

func TestManagedAdminControlReloadRefreshesServerStatus(t *testing.T) {
	ports := reserveTCPPorts(t, 3)
	dataDir := prepareManagedTestData(t, ports[0], ports[1], ports[2])
	db, err := openNormalizedDB(filepath.Join(dataDir, "gbcserver.db"))
	if err != nil {
		t.Fatal(err)
	}
	passwordHash, err := bcrypt.GenerateFromPassword([]byte("reload-test-pass"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	cfg := store.ConfigStore{DB: db}
	for k, v := range map[string]string{
		"adminUsername":     "admin",
		"adminPasswordHash": string(passwordHash),
		"statusAPIs":        "none",
		"statusTimeout":     "1s",
		"statusServers":     `[{"name":"旧线路","recordType":"a","host":"127.0.0.1","port":1}]`,
	} {
		if err := cfg.Set(context.Background(), k, v); err != nil {
			db.Close()
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	result := make(chan int, 1)
	go func() { result <- runManagedStart(dataDir, "", false) }()
	defer func() {
		_ = sendControlCommand(dataDir, "stop")
		select {
		case <-result:
		case <-time.After(5 * time.Second):
		}
	}()

	controlPath := filepath.Join(dataDir, controlFileName)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(controlPath); err == nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	baseURL := "http://127.0.0.1:" + strconv.Itoa(ports[0])
	client := &http.Client{Timeout: 5 * time.Second}

	// 1. 管理员登录
	loginResp, err := client.Post(baseURL+"/api/adminLogin", "application/json", strings.NewReader(`{"name":"admin","passwd":"reload-test-pass"}`))
	if err != nil {
		t.Fatalf("管理员登录失败: %v", err)
	}
	var loginBody struct {
		Success bool   `json:"success"`
		Session string `json:"session"`
	}
	if err := json.NewDecoder(loginResp.Body).Decode(&loginBody); err != nil || !loginBody.Success || loginBody.Session == "" {
		loginResp.Body.Close()
		t.Fatalf("管理员登录返回异常: %+v err=%v", loginBody, err)
	}
	loginResp.Body.Close()

	// 2. 通过管理员配置接口更新状态目标
	updateReq, _ := http.NewRequest(http.MethodPost, baseURL+"/api/admin/config", strings.NewReader(`{"action":"update","values":{"statusServers":"[{\"name\":\"新SRV线路\",\"recordType\":\"srv\",\"host\":\"play.reload.invalid\"}]"}}`))
	updateReq.Header.Set("Content-Type", "application/json")
	updateReq.Header.Set("X-Admin-Session", loginBody.Session)
	updateResp, err := client.Do(updateReq)
	if err != nil || updateResp.StatusCode != http.StatusOK {
		t.Fatalf("更新状态目标失败: resp=%v err=%v", updateResp, err)
	}
	updateResp.Body.Close()

	// 3. 通过管理员控制接口触发重新加载服务（应等效于 reload）
	reloadReq, _ := http.NewRequest(http.MethodPost, baseURL+"/api/admin/control", strings.NewReader(`{"action":"reload"}`))
	reloadReq.Header.Set("Content-Type", "application/json")
	reloadReq.Header.Set("X-Admin-Session", loginBody.Session)
	reloadResp, err := client.Do(reloadReq)
	if err != nil || reloadResp.StatusCode != http.StatusAccepted {
		t.Fatalf("管理员触发重新加载失败: resp=%v err=%v", reloadResp, err)
	}
	reloadResp.Body.Close()

	// 4. 轮询 /api/serverStatus 确认测速页数据已刷新为新线路
	reloadDeadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(reloadDeadline) {
		statusResp, err := client.Post(baseURL+"/api/serverStatus", "application/json", nil)
		if err == nil {
			var statusBody struct {
				Success bool `json:"success"`
				Servers []struct {
					Name       string `json:"name"`
					RecordType string `json:"recordType"`
				} `json:"servers"`
			}
			if decodeErr := json.NewDecoder(statusResp.Body).Decode(&statusBody); decodeErr == nil && statusBody.Success && len(statusBody.Servers) == 1 && statusBody.Servers[0].Name == "新SRV线路" && statusBody.Servers[0].RecordType == "srv" {
				statusResp.Body.Close()
				return
			}
			statusResp.Body.Close()
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("管理员重新加载服务后，/api/serverStatus 未刷新为新配置的线路")
}

func TestManagedReloadRollsBackDatabaseConfigAndPreservesAuthOnFailure(t *testing.T) {
	ports := reserveTCPPorts(t, 3)
	dataDir := prepareManagedTestData(t, ports[0], ports[1], ports[2])
	initialHash, err := bcrypt.GenerateFromPassword([]byte("initial-pass"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	updatedHash, err := bcrypt.GenerateFromPassword([]byte("updated-pass"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}

	db, err := openNormalizedDB(filepath.Join(dataDir, "gbcserver.db"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := store.ConfigStore{DB: db}
	for k, v := range map[string]string{
		"adminUsername":     "admin",
		"adminPasswordHash": string(initialHash),
		"statusAPIs":        "none",
		"statusServers":     `[{"name":"稳定线路","recordType":"a","host":"127.0.0.1","port":1}]`,
	} {
		if err := cfg.Set(context.Background(), k, v); err != nil {
			db.Close()
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	result := make(chan int, 1)
	go func() { result <- runManagedStart(dataDir, "", false) }()
	defer func() {
		_ = sendControlCommand(dataDir, "stop")
		select {
		case <-result:
		case <-time.After(5 * time.Second):
		}
	}()

	controlPath := filepath.Join(dataDir, controlFileName)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(controlPath); err == nil {
			break
		}
		select {
		case code := <-result:
			t.Fatalf("managed service exited before publishing control state: %d", code)
		default:
		}
		time.Sleep(25 * time.Millisecond)
	}

	// 启动成功后，模拟管理员修改了密码哈希（应保留），同时写入了会导致重载失败的坏配置（应回滚）。
	db, err = openNormalizedDB(filepath.Join(dataDir, "gbcserver.db"))
	if err != nil {
		t.Fatal(err)
	}
	cfg = store.ConfigStore{DB: db}
	for k, v := range map[string]string{
		"adminPasswordHash": string(updatedHash),
		"httpsPort":         "0",
		"statusServers":     `[{"name":"坏配置线路","recordType":"a","host":"127.0.0.1","port":1}]`,
	} {
		if err := cfg.Set(context.Background(), k, v); err != nil {
			db.Close()
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	if err := sendControlCommand(dataDir, "reload"); err != nil {
		t.Fatalf("发送 reload 命令失败: %v", err)
	}

	baseURL := "http://127.0.0.1:" + strconv.Itoa(ports[0])
	client := &http.Client{Timeout: 3 * time.Second}
	rollbackDeadline := time.Now().Add(10 * time.Second)
	restored := false
	for time.Now().Before(rollbackDeadline) {
		select {
		case code := <-result:
			t.Fatalf("热重载失败后应回滚继续运行，但进程退出了: %d", code)
		default:
		}
		resp, err := client.Get(baseURL + "/healthz")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				checkDB, openErr := openNormalizedDB(filepath.Join(dataDir, "gbcserver.db"))
				if openErr == nil {
					checkCfg := store.ConfigStore{DB: checkDB}
					httpsPort, _, err1 := checkCfg.Get(context.Background(), "httpsPort")
					statusServers, _, err2 := checkCfg.Get(context.Background(), "statusServers")
					passwordHash, _, err3 := checkCfg.Get(context.Background(), "adminPasswordHash")
					checkDB.Close()
					if err1 == nil && err2 == nil && err3 == nil && httpsPort != "0" && strings.Contains(statusServers, "稳定线路") {
						if passwordHash != string(updatedHash) {
							t.Fatalf("回滚不应覆盖管理员密码哈希: got=%q want=%q", passwordHash, string(updatedHash))
						}
						restored = true
						break
					}
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !restored {
		t.Fatal("热重载失败后未成功回滚数据库配置并恢复原监听服务")
	}
}
