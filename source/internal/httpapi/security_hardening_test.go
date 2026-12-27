package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

type spyMailSender struct {
	mu       sync.Mutex
	messages []string
}

func (s *spyMailSender) Send(_ context.Context, to, subject, body string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.messages = append(s.messages, to+"|"+subject+"|"+body)
	return nil
}

type spyMojangLookup struct {
	calls atomic.Int32
}

func (s *spyMojangLookup) Lookup(_ context.Context, _ string) (string, error) {
	s.calls.Add(1)
	return "00000000-0000-0000-0000-000000000001", nil
}

func insertActiveUser(t *testing.T, s *Server, name, email, password string) int64 {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	res, err := s.DB.Exec(
		`INSERT INTO users(name,name_key,uuid,password_hash,email,email_key,status,join_date,online_time_ms,created_at,updated_at)
		 VALUES(?,?,?,?,?,?,'active','2026-01-01',0,?,?)`,
		name, strings.ToLower(name), offlineUUID(name), string(hash), email, strings.ToLower(email), now, now,
	)
	if err != nil {
		t.Fatal(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestResetCodeBoundToUserIDAndFiveFailuresBurn(t *testing.T) {
	s, db := testServer(t)
	spyMail := &spyMailSender{}
	spyMojang := &spyMojangLookup{}
	s.Config.MailSender = spyMail
	s.Config.MailEnabled = true
	s.Config.MailEnabledExplicit = true
	s.Config.MojangLookup = spyMojang

	// 1. 发信失败前置校验：关闭邮件后，regist 不应触发 MojangLookup
	if err := s.configStore.Set(context.Background(), "mailEnabled", "false"); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api", strings.NewReader(`{"method":"regist","name":"NewPlayer","passwd":"Password123","email":"new@example.com"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if spyMojang.calls.Load() != 0 {
		t.Fatalf("邮件未启用时不应调用 MojangLookup，实际调用 %d 次", spyMojang.calls.Load())
	}

	// 重新开启邮件
	if err := s.configStore.Set(context.Background(), "mailEnabled", "true"); err != nil {
		t.Fatal(err)
	}

	// 2. 重置码绑定 user_id：删除原用户并同邮箱/同名重建新用户后，旧重置码不得修改新用户密码
	oldID := insertActiveUser(t, s, "Alice", "alice@example.com", "OldPass123")
	newHash, _ := bcrypt.GenerateFromPassword([]byte("AttackerPass999"), bcrypt.MinCost)
	s.storeVerification("alice@example.com", verificationRecord{
		Code:         "123456",
		Name:         "Alice",
		UserID:       oldID,
		PasswordHash: string(newHash),
		ExpiresAt:    time.Now().Add(5 * time.Minute),
		Kind:         "reset",
	})
	if _, err := db.Exec("DELETE FROM users WHERE id=?", oldID); err != nil {
		t.Fatal(err)
	}
	newID := insertActiveUser(t, s, "Alice", "alice@example.com", "FreshUserPass123")
	if newID == oldID {
		// SQLite 若复用了 rowid，手动插入一条再删以确保新 ID 不同
		if _, err := db.Exec("DELETE FROM users WHERE id=?", newID); err != nil {
			t.Fatal(err)
		}
		_ = insertActiveUser(t, s, "TempUser", "temp@example.com", "TempPass123")
		newID = insertActiveUser(t, s, "Alice", "alice@example.com", "FreshUserPass123")
	}

	verifyReq := httptest.NewRequest(http.MethodPost, "/api", strings.NewReader(`{"method":"verifyCode","email":"alice@example.com","code":"123456"}`))
	verifyReq.Header.Set("Content-Type", "application/json")
	verifyRec := httptest.NewRecorder()
	s.ServeHTTP(verifyRec, verifyReq)
	var storedHash string
	if err := db.QueryRow("SELECT password_hash FROM users WHERE id=?", newID).Scan(&storedHash); err != nil {
		t.Fatal(err)
	}
	if bcrypt.CompareHashAndPassword([]byte(storedHash), []byte("FreshUserPass123")) != nil {
		t.Fatal("旧 user_id 的重置码不应修改同名重建后的新用户密码")
	}

	// 3. 验证码 5 次输错销毁熔断
	s.storeVerification("burn@example.com", verificationRecord{
		Code:         "654321",
		Name:         "BurnUser",
		UserID:       newID,
		PasswordHash: string(newHash),
		ExpiresAt:    time.Now().Add(5 * time.Minute),
		Kind:         "reset",
	})
	for i := 0; i < maxVerificationFailures; i++ {
		if _, ok := s.readVerification("burn@example.com", "000000", "reset"); ok {
			t.Fatalf("第 %d 次错误验证码不应通过", i+1)
		}
	}
	if _, ok := s.readVerification("burn@example.com", "654321", "reset"); ok {
		t.Fatal("连续 5 次错误后验证码应已销毁，第 6 次正确码也不应通过")
	}
}

func TestWebSessionRevokedOnLogoutAndBan(t *testing.T) {
	s, db := testServer(t)
	_ = insertActiveUser(t, s, "Bob", "bob@example.com", "BobPass123")

	// 登录获取 session
	loginReq := httptest.NewRequest(http.MethodPost, "/api/webLogin", strings.NewReader(`{"username":"Bob","password":"BobPass123"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	s.ServeHTTP(loginRec, loginReq)
	var loginResp struct {
		Success bool   `json:"success"`
		Session string `json:"session"`
	}
	if err := json.Unmarshal(loginRec.Body.Bytes(), &loginResp); err != nil || !loginResp.Success || loginResp.Session == "" {
		t.Fatalf("登录失败: code=%d body=%s", loginRec.Code, loginRec.Body.String())
	}

	// 登出后旧 session 立即失效
	logoutReq := httptest.NewRequest(http.MethodPost, "/api/webLogout", nil)
	logoutReq.Header.Set("X-Web-Session", loginResp.Session)
	logoutRec := httptest.NewRecorder()
	s.ServeHTTP(logoutRec, logoutReq)
	if logoutRec.Code != http.StatusOK {
		t.Fatalf("webLogout 应返回 200，实际 %d", logoutRec.Code)
	}
	if _, ok := s.sessions.Get(loginResp.Session); ok {
		t.Fatal("webLogout 后旧 session 应立即失效")
	}

	// 重新登录后封禁用户，旧 session 访问玩家接口应被拒绝
	session2 := "test-bob-session-2"
	s.sessions.Put(session2, "Bob", time.Now().Add(time.Hour))
	if _, err := db.Exec("UPDATE users SET status='banned' WHERE name_key='bob'"); err != nil {
		t.Fatal(err)
	}
	checkReq := httptest.NewRequest(http.MethodPost, "/api/userInfo?username=Bob", nil)
	checkReq.Header.Set("X-Web-Session", session2)
	checkRec := httptest.NewRecorder()
	s.ServeHTTP(checkRec, checkReq)
	if checkRec.Code != http.StatusUnauthorized {
		t.Fatalf("已封禁用户的旧 session 应返回 401，实际 %d body=%s", checkRec.Code, checkRec.Body.String())
	}
}

func TestAllowLegacyQuerySessionToggle(t *testing.T) {
	s, _ := testServer(t)
	_ = insertActiveUser(t, s, "Carol", "carol@example.com", "CarolPass123")
	session := "test-carol-session-1"
	s.sessions.Put(session, "Carol", time.Now().Add(time.Hour))

	// 默认 allowLegacyQuerySession=false 拒绝 query ?session=
	req0 := httptest.NewRequest(http.MethodPost, "/api/userInfo?username=Carol&session="+session, nil)
	rec0 := httptest.NewRecorder()
	s.ServeHTTP(rec0, req0)
	if rec0.Code != http.StatusUnauthorized {
		t.Fatalf("默认 allowLegacyQuerySession=false 时应拒绝 URL session，实际 %d", rec0.Code)
	}

	// 开启 allowLegacyQuerySession=true 允许 query ?session=
	if err := s.configStore.Set(context.Background(), "allowLegacyQuerySession", "true"); err != nil {
		t.Fatal(err)
	}
	req1 := httptest.NewRequest(http.MethodPost, "/api/userInfo?username=Carol&session="+session, nil)
	rec1 := httptest.NewRecorder()
	s.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("allowLegacyQuerySession=true 时应允许 URL session，实际 %d", rec1.Code)
	}

	// 关闭 allowLegacyQuerySession=false 拒绝 query ?session=
	if err := s.configStore.Set(context.Background(), "allowLegacyQuerySession", "false"); err != nil {
		t.Fatal(err)
	}
	req2 := httptest.NewRequest(http.MethodPost, "/api/userInfo?username=Carol&session="+session, nil)
	rec2 := httptest.NewRecorder()
	s.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusUnauthorized {
		t.Fatalf("allowLegacyQuerySession=false 时应拒绝 URL session，实际 %d", rec2.Code)
	}

	// 改用 X-Web-Session 请求头应放行
	req3 := httptest.NewRequest(http.MethodPost, "/api/userInfo?username=Carol", nil)
	req3.Header.Set("X-Web-Session", session)
	rec3 := httptest.NewRecorder()
	s.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusOK {
		t.Fatalf("X-Web-Session 请求头应始终可用，实际 %d", rec3.Code)
	}
}

func TestWebLoginThrottleAndUserEnumerationToggles(t *testing.T) {
	s, _ := testServer(t)
	_ = insertActiveUser(t, s, "Dave", "dave@example.com", "DavePass123")

	doLogin := func(username, password, remoteIP string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]string{"username": username, "password": password})
		req := httptest.NewRequest(http.MethodPost, "/api/webLogin", strings.NewReader(string(body)))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = remoteIP + ":12345"
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		return rec
	}

	// 1. hideLoginUserEnumeration=true（默认）：不存在用户与错密码返回相同提示
	recMissing := doLogin("NoSuchUser", "WrongPass", "198.51.100.1")
	recWrong := doLogin("Dave", "WrongPass", "198.51.100.2")
	var msgMissing, msgWrong map[string]any
	_ = json.Unmarshal(recMissing.Body.Bytes(), &msgMissing)
	_ = json.Unmarshal(recWrong.Body.Bytes(), &msgWrong)
	if msgMissing["message"] != msgWrong["message"] {
		t.Fatalf("hideLoginUserEnumeration=true 时错误提示应一致: missing=%v wrong=%v", msgMissing["message"], msgWrong["message"])
	}

	// 2. hideLoginUserEnumeration=false：返回区分提示
	if err := s.configStore.Set(context.Background(), "hideLoginUserEnumeration", "false"); err != nil {
		t.Fatal(err)
	}
	recMissing2 := doLogin("NoSuchUser", "WrongPass", "198.51.100.3")
	recWrong2 := doLogin("Dave", "WrongPass", "198.51.100.4")
	var msgMissing2, msgWrong2 map[string]any
	_ = json.Unmarshal(recMissing2.Body.Bytes(), &msgMissing2)
	_ = json.Unmarshal(recWrong2.Body.Bytes(), &msgWrong2)
	if msgMissing2["message"] == msgWrong2["message"] {
		t.Fatalf("hideLoginUserEnumeration=false 时应区分用户不存在与密码错误: %v", msgMissing2["message"])
	}

	// 3. webLoginThrottleEnabled=true（默认）：连续失败触发 429 锁定
	for i := 0; i < webLoginMaxFailures; i++ {
		_ = doLogin("Dave", "WrongPass", "198.51.100.10")
	}
	lockedRec := doLogin("Dave", "DavePass123", "198.51.100.10")
	if lockedRec.Code != http.StatusTooManyRequests {
		t.Fatalf("连续失败 %d 次后应返回 429 锁定，实际 %d body=%s", webLoginMaxFailures, lockedRec.Code, lockedRec.Body.String())
	}

	// 4. 关闭 webLoginThrottleEnabled=false 后不再拦截
	if err := s.configStore.Set(context.Background(), "webLoginThrottleEnabled", "false"); err != nil {
		t.Fatal(err)
	}
	unlockedRec := doLogin("Dave", "DavePass123", "198.51.100.10")
	if unlockedRec.Code != http.StatusOK {
		t.Fatalf("关闭 webLoginThrottleEnabled 后应允许登录，实际 %d", unlockedRec.Code)
	}
}

func TestUploadItemImageAuthBeforeBodyParse(t *testing.T) {
	s, _ := testServer(t)
	// 发送畸形 JSON 且不带 X-Admin-Session，必须先返回 401 而非 400
	req := httptest.NewRequest(http.MethodPost, "/api/uploadItemImage", strings.NewReader("{invalid-json"))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("未认证上传商品图片应先返回 401，实际 %d", rec.Code)
	}
}

func TestPortWebhookAuthAndMultiTargetIsolation(t *testing.T) {
	s, db := testServer(t)
	s.Config.PortWebhookEnabled = true
	s.Config.PortWebhookEnabledExplicit = true
	s.Config.StatusServers = []StatusServerConfig{
		{Name: "主服A", Host: "mc.example.com", DefaultPort: 25565, RecordType: StatusRecordTypeA},
		{Name: "主服B", Host: "mc.example.com", DefaultPort: 25566, RecordType: StatusRecordTypeA},
	}

	postWebhook := func(payload string, headers map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/webhook/update-port", strings.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		return rec
	}

	// 1. 默认 portWebhookAuthEnabled=true 且未设密钥应拒绝；显式关闭后允许无密钥更新
	if rec := postWebhook(`{"name":"主服A","host":"mc.example.com","port":25600}`, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("默认开启鉴权且未设密钥时应返回 401，实际 %d", rec.Code)
	}
	_ = s.configStore.Set(context.Background(), "portWebhookAuthEnabled", "false")
	if rec := postWebhook(`{"name":"主服A","host":"mc.example.com","port":25601}`, nil); rec.Code != http.StatusOK {
		t.Fatalf("关闭鉴权时应允许更新，实际 %d", rec.Code)
	}

	// 同主机多目标不得写入 host 键，避免污染主服B
	var hostCount int
	if err := db.QueryRow("SELECT COUNT(*) FROM ports WHERE key='mc.example.com'").Scan(&hostCount); err != nil {
		t.Fatal(err)
	}
	if hostCount != 0 {
		t.Fatalf("同主机多目标不应写入 host 键，实际记录数=%d", hostCount)
	}
	targets, err := s.statusTargets(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) != 2 || targets[0].Port != 25601 || targets[1].Port != 25566 {
		t.Fatalf("同主机多目标端口应相互隔离，实际=%+v", targets)
	}

	// 2. 开启 portWebhookAuthEnabled=true 且未设密钥应拒绝
	_ = s.configStore.Set(context.Background(), "portWebhookAuthEnabled", "true")
	if rec := postWebhook(`{"name":"主服A","host":"mc.example.com","port":25602}`, nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("开启鉴权但未设密钥时应返回 401，实际 %d", rec.Code)
	}

	// 3. 设置密钥后，错密钥/无密钥 401，X-Webhook-Secret 与 Bearer 均放行
	_ = s.configStore.Set(context.Background(), "portWebhookSecret", "top-secret-token")
	if rec := postWebhook(`{"name":"主服A","host":"mc.example.com","port":25602}`, map[string]string{"X-Webhook-Secret": "wrong"}); rec.Code != http.StatusUnauthorized {
		t.Fatalf("错误 X-Webhook-Secret 应返回 401，实际 %d", rec.Code)
	}
	if rec := postWebhook(`{"name":"主服A","host":"mc.example.com","port":25602}`, map[string]string{"X-Webhook-Secret": "top-secret-token"}); rec.Code != http.StatusOK {
		t.Fatalf("正确 X-Webhook-Secret 应返回 200，实际 %d", rec.Code)
	}
	if rec := postWebhook(`{"name":"主服B","host":"mc.example.com","port":25603}`, map[string]string{"Authorization": "Bearer top-secret-token"}); rec.Code != http.StatusOK {
		t.Fatalf("正确 Authorization Bearer 应返回 200，实际 %d", rec.Code)
	}

	// 4. statusServers 禁止重名校验
	if _, err := validateAdminConfigValue("statusServers", `[{"name":"主服","host":"a.example.com","port":25565},{"name":"主服","host":"b.example.com","port":25566}]`); err == nil {
		t.Fatal("statusServers 存在重复名称时应校验失败")
	}
}

func TestStrictLocalAdminSetupAndTrustedProxies(t *testing.T) {
	s, _ := testServer(t)

	// 1. strictLocalAdminSetup=true 拒绝带转发头的 loopback 请求
	req := httptest.NewRequest(http.MethodPost, "/api/admin/setup", nil)
	req.RemoteAddr = "127.0.0.1:54321"
	req.Header.Set("X-Forwarded-For", "127.0.0.1")
	if isLocalAdminSetupRequest(req, true) {
		t.Fatal("strictLocalAdminSetup=true 时应拒绝带 X-Forwarded-For 的请求")
	}
	if !isLocalAdminSetupRequest(req, false) {
		t.Fatal("strictLocalAdminSetup=false 时应允许 loopback + X-Forwarded-For: 127.0.0.1")
	}

	// 2. trustedProxies 未配置时忽略 X-Forwarded-For
	proxyReq := httptest.NewRequest(http.MethodGet, "/", nil)
	proxyReq.RemoteAddr = "10.0.0.2:43210"
	proxyReq.Header.Set("X-Forwarded-For", "203.0.113.9, 198.51.100.77, 10.0.0.5")
	if got := s.clientIP(proxyReq); got != "10.0.0.2" {
		t.Fatalf("未配置 trustedProxies 时应返回直连对端 10.0.0.2，实际 %q", got)
	}

	// 配置 trustedProxies=10.0.0.0/8 后，从右侧跳过可信代理，取真实客户端 IP 198.51.100.77（忽略左侧伪造 IP 203.0.113.9）
	if err := s.configStore.Set(context.Background(), "trustedProxies", "10.0.0.0/8"); err != nil {
		t.Fatal(err)
	}
	if got := s.clientIP(proxyReq); got != "198.51.100.77" {
		t.Fatalf("配置 trustedProxies 后应取右侧首个非可信代理 IP 198.51.100.77，实际 %q", got)
	}
}

func TestPublicStatusColdStartSingleflightDeduplication(t *testing.T) {
	var upstreamHits atomic.Int32
	mockAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		time.Sleep(80 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"online":true,"players":{"online":3,"max":20},"version":"1.21.4"}`))
	}))
	defer mockAPI.Close()

	s, _ := testServer(t)
	s.status.SetHTTPClient(mockAPI.Client())
	s.Config.StatusServers = []StatusServerConfig{
		{Name: "测试服", Host: "127.0.0.1", DefaultPort: 1, RecordType: StatusRecordTypeA},
	}
	s.Config.StatusAPIs = []StatusAPIConfig{
		{Name: "mock", URLTemplate: mockAPI.URL + "/{host}/{port}"},
	}
	s.Config.StatusTimeout = 2 * time.Second
	s.Config.StatusCacheTTL = 10 * time.Second

	const concurrency = 6
	var wg sync.WaitGroup
	wg.Add(concurrency)
	for i := 0; i < concurrency; i++ {
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodPost, "/api/serverStatus", nil)
			rec := httptest.NewRecorder()
			s.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Errorf("并发查询状态失败: code=%d", rec.Code)
			}
		}()
	}
	wg.Wait()

	if hits := upstreamHits.Load(); hits != 1 {
		t.Fatalf("冷启动并发请求应通过 singleflight 合并为 1 次上游探测，实际 %d 次", hits)
	}
}
