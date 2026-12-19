package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

func TestSEC02ReadOnlyPathsAndBackupDirBoundary(t *testing.T) {
	s, _ := testServer(t)
	s.Config.DataDir = t.TempDir()
	s.adminSessions.Put("admin-sec02", "admin", time.Now().Add(time.Hour))

	// 只读路径键不可通过 Web API 修改
	for _, key := range []string{"staticDir", "avatarDir", "tlsCertFile", "tlsKeyFile"} {
		body := `{"action":"update","values":{"` + key + `":"/etc"}}`
		req := httptest.NewRequest(http.MethodPost, "/api/admin/config", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Admin-Session", "admin-sec02")
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("只读路径键 %s 应被拒绝(400)，实际 %d %s", key, rec.Code, rec.Body.String())
		}
	}

	// dbBackupDir 越界路径应被拒绝
	badBackup := httptest.NewRequest(http.MethodPost, "/api/admin/config", strings.NewReader(`{"action":"update","values":{"dbBackupDir":"../outside"}}`))
	badBackup.Header.Set("Content-Type", "application/json")
	badBackup.Header.Set("X-Admin-Session", "admin-sec02")
	badRec := httptest.NewRecorder()
	s.ServeHTTP(badRec, badBackup)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("越界 dbBackupDir 应返回 400，实际 %d %s", badRec.Code, badRec.Body.String())
	}

	// dataDir 内合法子目录应允许
	okBackup := httptest.NewRequest(http.MethodPost, "/api/admin/config", strings.NewReader(`{"action":"update","values":{"dbBackupDir":"backups/daily"}}`))
	okBackup.Header.Set("Content-Type", "application/json")
	okBackup.Header.Set("X-Admin-Session", "admin-sec02")
	okRec := httptest.NewRecorder()
	s.ServeHTTP(okRec, okBackup)
	if okRec.Code != http.StatusOK {
		t.Fatalf("dataDir 内 dbBackupDir 应允许保存，实际 %d %s", okRec.Code, okRec.Body.String())
	}
}

func TestSEC03SanitizeReleaseURL(t *testing.T) {
	if got := sanitizeReleaseURL("javascript:alert(1)", "owner/repo"); got != "https://github.com/owner/repo/releases" {
		t.Fatalf("javascript: 协议应回退到官方 Releases，实际 %q", got)
	}
	if got := sanitizeReleaseURL("http://mirror.example.com/release", "owner/repo"); got != "https://github.com/owner/repo/releases" {
		t.Fatalf("明文 http: 协议应回退到官方 Releases，实际 %q", got)
	}
	valid := "https://github.com/owner/repo/releases/tag/v1.2.0"
	if got := sanitizeReleaseURL(valid, "owner/repo"); got != valid {
		t.Fatalf("合法 https Release URL 应保留，实际 %q", got)
	}
}

func TestSEC04AdminCredentialChangeRequiresReauthAndRevokesOtherSessions(t *testing.T) {
	s, _ := testServer(t)
	ctx := context.Background()
	hash, err := bcrypt.GenerateFromPassword([]byte("OldPass12345"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.configStore.Set(ctx, "adminUsername", "admin")
	_ = s.configStore.Set(ctx, "adminPasswordHash", string(hash))
	s.adminSessions.Put("sess-current", "admin", time.Now().Add(time.Hour))
	s.adminSessions.Put("sess-other", "admin", time.Now().Add(time.Hour))

	// 1. 禁止通过 /api/admin/config 直接覆盖 adminTOTPSecret
	totpReq := httptest.NewRequest(http.MethodPost, "/api/admin/config", strings.NewReader(`{"action":"update","values":{"adminTOTPSecret":"JBSWY3DPEHPK3PXP"}}`))
	totpReq.Header.Set("Content-Type", "application/json")
	totpReq.Header.Set("X-Admin-Session", "sess-current")
	totpRec := httptest.NewRecorder()
	s.ServeHTTP(totpRec, totpReq)
	if totpRec.Code != http.StatusBadRequest {
		t.Fatalf("直接覆盖 adminTOTPSecret 应返回 400，实际 %d %s", totpRec.Code, totpRec.Body.String())
	}

	// 2. 改密未提供 currentPassword 应返回 401
	noReauth := httptest.NewRequest(http.MethodPost, "/api/admin/config", strings.NewReader(`{"action":"update","values":{"adminPassword":"NewPass12345"}}`))
	noReauth.Header.Set("Content-Type", "application/json")
	noReauth.Header.Set("X-Admin-Session", "sess-current")
	noReauthRec := httptest.NewRecorder()
	s.ServeHTTP(noReauthRec, noReauth)
	if noReauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("缺少当前密码应返回 401，实际 %d %s", noReauthRec.Code, noReauthRec.Body.String())
	}

	// 3. 提供正确 currentPassword 后改密成功，保留当前会话并吊销其他会话
	okReq := httptest.NewRequest(http.MethodPost, "/api/admin/config", strings.NewReader(`{"action":"update","currentPassword":"OldPass12345","values":{"adminPassword":"NewPass12345"}}`))
	okReq.Header.Set("Content-Type", "application/json")
	okReq.Header.Set("X-Admin-Session", "sess-current")
	okRec := httptest.NewRecorder()
	s.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("二次验证通过后改密应成功，实际 %d %s", okRec.Code, okRec.Body.String())
	}
	if _, ok := s.adminSessions.Get("sess-current"); !ok {
		t.Fatal("当前管理员会话在改密后应保持有效")
	}
	if _, ok := s.adminSessions.Get("sess-other"); ok {
		t.Fatal("改密后其他活跃管理员会话应被吊销")
	}
}

func TestSEC05WritePlainUsesTextPlainContentType(t *testing.T) {
	rec := httptest.NewRecorder()
	writePlain(rec, http.StatusOK, "<script>alert(1)</script>")
	ct := rec.Header().Get("Content-Type")
	if !strings.HasPrefix(ct, "text/plain") {
		t.Fatalf("writePlain 必须返回 text/plain，实际 %q", ct)
	}
}

func TestSEC09MinecraftDescriptionDepthLimit(t *testing.T) {
	var b strings.Builder
	const depth = 200
	for i := 0; i < depth; i++ {
		b.WriteString(`{"text":"a","extra":[`)
	}
	b.WriteString(`{"text":"z"}`)
	for i := 0; i < depth; i++ {
		b.WriteString(`]}`)
	}
	got := minecraftDescription(json.RawMessage(b.String()))
	if len(got) == 0 || len(got) > maxMinecraftMOTDDepth+1 {
		t.Fatalf("深层嵌套 MOTD 应受递归深度上限约束 (<=%d)，实际长度=%d", maxMinecraftMOTDDepth+1, len(got))
	}
}

func TestSEC11CSPAndTrustedProxyHSTS(t *testing.T) {
	s, _ := testServer(t)
	_ = s.configStore.Set(context.Background(), "trustedProxies", "10.0.0.1")

	// 1. 响应包含 CSP；非可信代理伪造 X-Forwarded-Proto 不下发 HSTS
	untrusted := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	untrusted.RemoteAddr = "203.0.113.5:54321"
	untrusted.Header.Set("X-Forwarded-Proto", "https")
	recUntrusted := httptest.NewRecorder()
	s.ServeHTTP(recUntrusted, untrusted)
	if csp := recUntrusted.Header().Get("Content-Security-Policy"); csp == "" || !strings.Contains(csp, "object-src 'none'") {
		t.Fatalf("缺少预期的 Content-Security-Policy 响应头: %q", csp)
	}
	if hsts := recUntrusted.Header().Get("Strict-Transport-Security"); hsts != "" {
		t.Fatalf("非可信代理伪造 HTTPS 头不应下发 HSTS，实际 %q", hsts)
	}

	// 2. 可信代理携带 X-Forwarded-Proto: https 时下发 HSTS
	trusted := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	trusted.RemoteAddr = "10.0.0.1:54321"
	trusted.Header.Set("X-Forwarded-Proto", "https")
	recTrusted := httptest.NewRecorder()
	s.ServeHTTP(recTrusted, trusted)
	if hsts := recTrusted.Header().Get("Strict-Transport-Security"); hsts == "" {
		t.Fatal("可信代理 HTTPS 请求应下发 Strict-Transport-Security 响应头")
	}
}

func TestSEC13WhitelistedAdminIPExemptFromGlobalLockout(t *testing.T) {
	s, _ := testServer(t)
	ctx := context.Background()
	_ = s.configStore.Set(ctx, "adminGlobalMaxFailures", "2")
	_ = s.configStore.Set(ctx, "adminLoginMaxFailures", "5")
	_ = s.configStore.Set(ctx, "ipWhitelist", "198.51.100.7")

	pol := s.securityPolicy(ctx)
	now := time.Now()
	s.recordAdminFailureWithPolicy("203.0.113.1", now, pol)
	s.recordAdminFailureWithPolicy("203.0.113.2", now, pol)

	if retry := s.adminRetryAfterWithPolicy("203.0.113.3", now, pol); retry <= 0 {
		t.Fatal("触发全局锁定后，非白名单 IP 应被阻断")
	}
	if retry := s.adminRetryAfterWithPolicy("198.51.100.7", now, pol); retry != 0 {
		t.Fatalf("白名单 IP 应豁免全局管理员登录锁定，实际 retry=%v", retry)
	}
}
