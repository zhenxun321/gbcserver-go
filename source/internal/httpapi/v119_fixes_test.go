package httpapi

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"gbcserver/source/internal/version"
	"golang.org/x/crypto/bcrypt"
)

func TestOrderSafeDialCandidatesPrefersIPv4AndDeduplicates(t *testing.T) {
	input := []netip.Addr{
		netip.MustParseAddr("2606:4700::1111"),
		netip.MustParseAddr("1.1.1.1"),
		netip.MustParseAddr("::ffff:1.1.1.1"),
		netip.MustParseAddr("2606:4700::1111"),
		netip.MustParseAddr("8.8.8.8"),
	}
	got := orderSafeDialCandidates(input)
	if len(got) != 3 {
		t.Fatalf("期望去重后 3 个候选地址，实际 %d: %v", len(got), got)
	}
	if got[0].String() != "1.1.1.1" || got[1].String() != "8.8.8.8" || got[2].String() != "2606:4700::1111" {
		t.Fatalf("候选地址应优先 IPv4 再 IPv6，实际 %v", got)
	}
}

func TestDialVerifiedCandidatesFallsBackToSecondIP(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		conn, acceptErr := listener.Accept()
		if acceptErr == nil {
			_ = conn.Close()
		}
	}()
	port := strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)

	// 第一个地址使用 RFC 5737 不可达测试地址（或未监听 IPv6），第二个地址为本机监听端口。
	candidates := []netip.Addr{
		netip.MustParseAddr("::1"),
		netip.MustParseAddr("127.0.0.1"),
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	conn, err := dialVerifiedCandidates(ctx, &net.Dialer{Timeout: time.Second}, "tcp", candidates, port)
	if err != nil {
		t.Fatalf("多候选 IP 回退连接失败: %v", err)
	}
	_ = conn.Close()
}

func TestStatusFallbackPrefersOnlineOverEarlyOfflineAndSetsUserAgent(t *testing.T) {
	var seenUA string
	fastOffline := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenUA = r.Header.Get("User-Agent")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"online":false,"error":"offline"}`))
	}))
	defer fastOffline.Close()

	slowOnline := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(120 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"online":true,"players":{"online":7,"max":50},"version":"Paper 1.21.4","motd":"Online!"}`))
	}))
	defer slowOnline.Close()

	server, _ := testServer(t)
	server.status.SetHTTPClient(fastOffline.Client())
	server.Config.StatusTimeout = 2 * time.Second
	server.Config.StatusAPIs = []StatusAPIConfig{
		{Name: "fast-offline", URLTemplate: fastOffline.URL + "/{hostport}"},
		{Name: "slow-online", URLTemplate: slowOnline.URL + "/{hostport}"},
	}

	data := server.probeStatusFallback(context.Background(), "mc.example.test", 25565, false)
	if data == nil {
		t.Fatal("fallback 结果不应为空")
	}
	if online, _ := data["online"].(bool); !online || data["source"] != "slow-online" {
		t.Fatalf("应优先返回 online=true 的第三方结果，实际=%#v", data)
	}
	expectedUA := "gbcserver-go/" + version.Current
	if seenUA != expectedUA {
		t.Fatalf("User-Agent 不匹配: got=%q want=%q", seenUA, expectedUA)
	}
}

func TestAdminLockoutResetByDBMarkerAndClearAll(t *testing.T) {
	server, _ := testServer(t)
	ctx := context.Background()
	hash, err := bcrypt.GenerateFromPassword([]byte("correct-password"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	_ = server.configStore.Set(ctx, "adminUsername", "admin")
	_ = server.configStore.Set(ctx, "adminPasswordHash", string(hash))
	_ = server.configStore.Set(ctx, "adminLoginMaxFailures", "2")
	_ = server.configStore.Set(ctx, "adminLoginLockSec", "600")
	_ = server.configStore.Set(ctx, "adminGlobalMaxFailures", "2")

	postLogin := func(passwd string) *httptest.ResponseRecorder {
		form := url.Values{"name": {"admin"}, "passwd": {passwd}}
		req := httptest.NewRequest(http.MethodPost, "/api/adminLogin", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.RemoteAddr = "203.0.113.10:12345"
		rec := httptest.NewRecorder()
		server.ServeHTTP(rec, req)
		return rec
	}

	// 连续 2 次错误触发锁定。
	_ = postLogin("wrong-1")
	_ = postLogin("wrong-2")
	lockedRec := postLogin("correct-password")
	if lockedRec.Code != http.StatusTooManyRequests {
		t.Fatalf("锁定期间应返回 429，实际=%d body=%s", lockedRec.Code, lockedRec.Body.String())
	}

	// 模拟 CLI 写入 adminLockoutResetAt 标记 -> 下次登录应立即自动解锁。
	_ = server.configStore.Set(ctx, AdminLockoutResetAtConfigKey, strconv.FormatInt(time.Now().UnixMilli(), 10))
	unlockedRec := postLogin("correct-password")
	if unlockedRec.Code != http.StatusOK {
		t.Fatalf("写入 DB 解锁标记后应立即允许登录，实际=%d body=%s", unlockedRec.Code, unlockedRec.Body.String())
	}
	var body struct {
		Success bool `json:"success"`
	}
	if err := json.Unmarshal(unlockedRec.Body.Bytes(), &body); err != nil || !body.Success {
		t.Fatalf("解锁后登录应成功: %s", unlockedRec.Body.String())
	}

	// 再次触发锁定，然后通过 ClearAllAdminFailures() 立即解锁。
	_ = postLogin("wrong-1")
	_ = postLogin("wrong-2")
	if rec := postLogin("correct-password"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("二次锁定应返回 429，实际=%d", rec.Code)
	}
	if cleared := server.ClearAllAdminFailures(); cleared < 1 {
		t.Fatalf("ClearAllAdminFailures 应清除至少 1 条记录，实际=%d", cleared)
	}
	if rec := postLogin("correct-password"); rec.Code != http.StatusOK {
		t.Fatalf("ClearAllAdminFailures 后应立即允许登录，实际=%d body=%s", rec.Code, rec.Body.String())
	}
}
