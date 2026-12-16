package httpapi

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

type secFakeMailSender struct {
	Subjects []string
}

func (f *secFakeMailSender) Send(_ context.Context, _, subject, _ string) error {
	f.Subjects = append(f.Subjects, subject)
	return nil
}

func insertSecTestUser(t *testing.T, db *sql.DB, name, password, email, status string) {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	_, err = db.Exec(`INSERT INTO users(name,name_key,uuid,password_hash,email,email_key,status,join_date,online_time_ms,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,'2026-12-16',0,?,?)`,
		name, strings.ToLower(name), offlineUUID(name), string(hash), email, strings.ToLower(email), status, now, now)
	if err != nil {
		t.Fatal(err)
	}
}

func TestConfigurableWebAndAdminLockoutsAndUnlockAPI(t *testing.T) {
	server, _ := testServer(t)
	server.adminSessions.Put("adm-sec", "admin", time.Now().Add(time.Hour))
	insertSecTestUser(t, server.DB, "SecPlayer", "SecPass123!", "sec@example.com", "active")

	// 通过后台配置接口下调玩家与管理员失败阈值
	updateBody, _ := json.Marshal(map[string]any{
		"action": "update",
		"values": map[string]string{
			"webLoginMaxFailures":     "2",
			"webAccountMaxFailures":   "3",
			"webLoginLockSec":         "120",
			"adminLoginMaxFailures":   "2",
			"adminGlobalMaxFailures":  "3",
			"adminLoginLockSec":       "120",
		},
	})
	cfgReq := httptest.NewRequest(http.MethodPost, "/api/admin/config", bytes.NewReader(updateBody))
	cfgReq.Header.Set("Content-Type", "application/json")
	cfgReq.Header.Set("X-Admin-Session", "adm-sec")
	cfgRec := httptest.NewRecorder()
	server.ServeHTTP(cfgRec, cfgReq)
	if cfgRec.Code != http.StatusOK {
		t.Fatalf("保存安全配置失败: %d %s", cfgRec.Code, cfgRec.Body.String())
	}

	// 1. 同一 IP 连续错误 2 次即触发锁定
	doWebLogin := func(ip, user, pass string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]string{"username": user, "password": pass})
		req := httptest.NewRequest(http.MethodPost, "/api/webLogin", bytes.NewReader(body))
		req.RemoteAddr = ip + ":12345"
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		server.ServeHTTP(rec, req)
		return rec
	}

	if rec := doWebLogin("198.51.100.1", "SecPlayer", "wrong1"); rec.Code != http.StatusOK {
		t.Fatalf("第 1 次错误不应锁定，得到 %d", rec.Code)
	}
	if rec := doWebLogin("198.51.100.1", "SecPlayer", "wrong2"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("第 2 次错误应触发单 IP+账号锁定，得到 %d %s", rec.Code, rec.Body.String())
	}

	// 2. 换另一个 IP 再错 1 次（总计 3 次）触发跨 IP 单账号锁定
	if rec := doWebLogin("198.51.100.2", "SecPlayer", "wrong3"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("第 3 次跨 IP 错误应触发单账号锁定，得到 %d %s", rec.Code, rec.Body.String())
	}

	// 3. 后台查询锁定列表并一键全部解锁
	listReq := httptest.NewRequest(http.MethodPost, "/api/admin/security/lockouts", strings.NewReader(`{"action":"list"}`))
	listReq.Header.Set("Content-Type", "application/json")
	listReq.Header.Set("X-Admin-Session", "adm-sec")
	listRec := httptest.NewRecorder()
	server.ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK {
		t.Fatalf("查询锁定列表失败: %d %s", listRec.Code, listRec.Body.String())
	}
	var listResp struct {
		Success  bool               `json:"success"`
		Lockouts []lockoutEntryView `json:"lockouts"`
	}
	if err := json.Unmarshal(listRec.Body.Bytes(), &listResp); err != nil || len(listResp.Lockouts) < 2 {
		t.Fatalf("期望至少 2 条锁定记录，得到 %s", listRec.Body.String())
	}

	unlockReq := httptest.NewRequest(http.MethodPost, "/api/admin/security/lockouts", strings.NewReader(`{"action":"unlock","scope":"all"}`))
	unlockReq.Header.Set("Content-Type", "application/json")
	unlockReq.Header.Set("X-Admin-Session", "adm-sec")
	unlockRec := httptest.NewRecorder()
	server.ServeHTTP(unlockRec, unlockReq)
	if unlockRec.Code != http.StatusOK {
		t.Fatalf("一键解锁失败: %d %s", unlockRec.Code, unlockRec.Body.String())
	}

	// 解锁后合法密码应立即恢复登录
	if rec := doWebLogin("198.51.100.1", "SecPlayer", "SecPass123!"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"success":true`) {
		t.Fatalf("解锁后应可正常登录，得到 %d %s", rec.Code, rec.Body.String())
	}
}

func TestIPBlacklistAndWhitelistAccessControl(t *testing.T) {
	server, _ := testServer(t)
	if err := server.configStore.Set(context.Background(), "ipBlacklist", "203.0.113.0/24"); err != nil {
		t.Fatal(err)
	}
	if err := server.configStore.Set(context.Background(), "ipWhitelist", "203.0.113.10"); err != nil {
		t.Fatal(err)
	}

	// 命中黑名单被拒（403）
	reqBlocked := httptest.NewRequest(http.MethodPost, "/api/publicConfig", nil)
	reqBlocked.RemoteAddr = "203.0.113.99:4444"
	recBlocked := httptest.NewRecorder()
	server.ServeHTTP(recBlocked, reqBlocked)
	if recBlocked.Code != http.StatusForbidden {
		t.Fatalf("黑名单 IP 应返回 403，得到 %d", recBlocked.Code)
	}

	// 白名单优先于黑名单放行
	reqAllowed := httptest.NewRequest(http.MethodPost, "/api/publicConfig", nil)
	reqAllowed.RemoteAddr = "203.0.113.10:4444"
	recAllowed := httptest.NewRecorder()
	server.ServeHTTP(recAllowed, reqAllowed)
	if recAllowed.Code != http.StatusOK {
		t.Fatalf("白名单 IP 应放行，得到 %d", recAllowed.Code)
	}
}

func TestVerificationCooldownPasswordPolicyAndAntiEnumeration(t *testing.T) {
	server, _ := testServer(t)
	mail := &secFakeMailSender{}
	server.Config.MailSender = mail
	insertSecTestUser(t, server.DB, "ExistUser", "ValidPass123!", "exist@example.com", "active")

	_ = server.configStore.Set(context.Background(), "minPasswordLength", "8")
	_ = server.configStore.Set(context.Background(), "mailSendCooldownSec", "60")
	_ = server.configStore.Set(context.Background(), "hideVerificationEnumeration", "true")

	callLegacy := func(payload map[string]string) string {
		raw, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, "/api", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		server.ServeHTTP(rec, req)
		return rec.Body.String()
	}

	// 1. 短于 minPasswordLength 被拦截
	if resp := callLegacy(map[string]string{"method": "regist", "name": "NewUser1", "passwd": "12345", "email": "new1@example.com"}); !strings.Contains(resp, "8-72") {
		t.Fatalf("短密码应被拦截，得到: %s", resp)
	}

	// 2. 隐藏枚举：重复注册与不存在用户重置不暴露账号存在性，且不发信
	if resp := callLegacy(map[string]string{"method": "regist", "name": "ExistUser", "passwd": "ValidPass123!", "email": "exist@example.com"}); strings.Contains(resp, "重复注册") {
		t.Fatalf("开启防枚举后不应返回重复注册提示，得到: %s", resp)
	}
	if resp := callLegacy(map[string]string{"method": "repasswd", "name": "GhostUser99", "newpasswd": "ValidPass123!"}); strings.Contains(resp, "不存在") {
		t.Fatalf("开启防枚举后不应返回用户不存在提示，得到: %s", resp)
	}
	if len(mail.Subjects) != 0 {
		t.Fatalf("防枚举分支不应实际发送邮件，实际发送=%d", len(mail.Subjects))
	}

	// 3. 合法注册发送一次后，立即重发触发单邮箱冷却
	if resp := callLegacy(map[string]string{"method": "regist", "name": "FreshUser", "passwd": "ValidPass123!", "email": "fresh@example.com"}); !strings.Contains(resp, "验证码已发送") {
		t.Fatalf("首次注册应发送验证码，得到: %s", resp)
	}
	if resp := callLegacy(map[string]string{"method": "regist", "name": "FreshUser", "passwd": "ValidPass123!", "email": "fresh@example.com"}); !strings.Contains(resp, "过于频繁") {
		t.Fatalf("冷却期内重发应被拦截，得到: %s", resp)
	}
	if len(mail.Subjects) != 1 {
		t.Fatalf("冷却期内应仅发信 1 次，实际=%d", len(mail.Subjects))
	}
}

func TestAlertWebhookSSRFBlockedByDefault(t *testing.T) {
	called := false
	localTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	}))
	defer localTarget.Close()

	// 默认 allowPrivate=false 必须拦截 127.0.0.1
	if _, err := sendStatusAlertWebhookWithPolicy(context.Background(), localTarget.URL, http.MethodPost, "", `{"ok":true}`, "application/json", false); err == nil {
		t.Fatalf("默认策略应拦截私网/本机 Webhook 目标")
	}
	if called {
		t.Fatalf("被拦截后不应实际请求本机目标")
	}

	// 显式开启 allowPrivate=true 后允许访问，且不跟随 302 重定向
	redirectTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, localTarget.URL, http.StatusFound)
	}))
	defer redirectTarget.Close()
	code, err := sendStatusAlertWebhookWithPolicy(context.Background(), redirectTarget.URL, http.MethodPost, "", `{"ok":true}`, "application/json", true)
	if err != nil || code != http.StatusFound {
		t.Fatalf("应返回 302 且不跟随重定向，实际 code=%d err=%v", code, err)
	}
	if called {
		t.Fatalf("不应跟随 302 重定向到下游地址")
	}
}

func TestSessionStorePerUserLimit(t *testing.T) {
	store := newSessionStore()
	now := time.Now()
	store.PutWithLimit("s1", "Alice", now.Add(10*time.Minute), 2)
	store.PutWithLimit("s2", "Alice", now.Add(20*time.Minute), 2)
	store.PutWithLimit("s3", "Alice", now.Add(30*time.Minute), 2)

	if _, ok := store.Get("s1"); ok {
		t.Fatalf("超出单用户会话上限后最早会话 s1 应被淘汰")
	}
	if _, ok := store.Get("s2"); !ok {
		t.Fatalf("s2 应保留")
	}
	if _, ok := store.Get("s3"); !ok {
		t.Fatalf("s3 应保留")
	}
}
