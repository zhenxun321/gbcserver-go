package httpapi

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"gbcserver/source/internal/store"
	"golang.org/x/crypto/bcrypt"
	_ "modernc.org/sqlite"
)

func testServer(t *testing.T) (*Server, *sql.DB) {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	if err := store.Migrate(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	server, err := New(db, "", "", Config{})
	if err != nil {
		t.Fatal(err)
	}
	return server, db
}

func TestParseLegacyParamsBodyOverridesQueryAndHeaderFillsSession(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "/api?method=login&name=Query", strings.NewReader(`{"name":"Body","passwd":"secret"}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Web-Session", "web-session")
	params, err := ParseLegacyParams(request, 1024)
	if err != nil {
		t.Fatal(err)
	}
	if params["name"] != "Body" || params["method"] != "login" || params["session"] != "web-session" {
		t.Fatalf("解析结果不符合旧合并顺序: %#v", params)
	}
}

func TestParseLegacyParamsPrefersAdminHeaderAndBodySession(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "/api", strings.NewReader(url.Values{"session": {"body-session"}}.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("X-Admin-Session", "admin-session")
	request.Header.Set("X-Web-Session", "web-session")
	params, err := ParseLegacyParams(request, 1024)
	if err != nil {
		t.Fatal(err)
	}
	if params["session"] != "body-session" {
		t.Fatalf("body session 应优先于 header: %#v", params)
	}

	request = httptest.NewRequest(http.MethodGet, "/api", nil)
	request.Header.Set("X-Admin-Session", "admin-session")
	request.Header.Set("X-Web-Session", "web-session")
	params, err = ParseLegacyParams(request, 1024)
	if err != nil {
		t.Fatal(err)
	}
	if params["session"] != "admin-session" {
		t.Fatalf("缺省时应优先取管理员 header: %#v", params)
	}
}

func TestParseLegacyParamsBodyLimit(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "/api", strings.NewReader(`{"method":"login","name":"a long enough body"}`))
	request.Header.Set("Content-Type", "application/json")
	if _, err := ParseLegacyParams(request, 8); err == nil {
		t.Fatal("超出请求体限制时应返回错误")
	}
}

func TestLegacyAPIGuardsAndMigrationMarker(t *testing.T) {
	server, _ := testServer(t)
	server.Config.BodyLimitBytes = 8
	tests := []struct {
		name         string
		target       string
		body         string
		content      string
		adminSession string
		statusCode   int
		contains     string
	}{
		{"空格保护", "/api?method=login&name=two%20words", "", "", "", http.StatusBadRequest, "禁止在关键参数"},
		{"拒绝外部 UUID", "/api?method=login&uuid=123", "", "", "", http.StatusBadRequest, "禁止传入UUID"},
		{"未知方法旧语义", "/api?method=missing", "", "", "", http.StatusOK, "传入参数错误"},
		{"已登记方法缺少管理员 session", "/api?method=activateUser&name=Player", "", "", "admin", http.StatusOK, "管理员会话无效"},
		{"请求体超限", "/api", `{"method":"login","name":"a long enough body"}`, "application/json", "", http.StatusBadRequest, "请求参数不合法"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, test.target, strings.NewReader(test.body))
			request.Header.Set("Content-Type", test.content)
			if test.adminSession != "" {
				request.Header.Set("X-Admin-Session", test.adminSession)
			}
			response := httptest.NewRecorder()
			server.ServeHTTP(response, request)
			if response.Code != test.statusCode || !strings.Contains(response.Body.String(), test.contains) {
				t.Fatalf("得到 %d %q，预期 %d 且包含 %q", response.Code, response.Body.String(), test.statusCode, test.contains)
			}
		})
	}
}

func TestAdminCanCreateActiveUser(t *testing.T) {
	server, db := testServer(t)
	server.adminSessions.Put("admin-create-user", "admin", time.Now().Add(time.Hour))
	request := httptest.NewRequest(http.MethodPost, "/api", strings.NewReader(`{"method":"createUser","name":"NewPlayer","passwd":"user-secret","email":"new-player@example.test"}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Admin-Session", "admin-create-user")
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	var result struct {
		Success bool `json:"success"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusOK || !result.Success || strings.Contains(response.Body.String(), "user-secret") {
		t.Fatalf("管理员创建用户失败或响应泄露密码: %d %s", response.Code, response.Body.String())
	}
	var userID int64
	var status, passwordHash string
	if err := db.QueryRow("SELECT id,status,password_hash FROM users WHERE name_key='newplayer'").Scan(&userID, &status, &passwordHash); err != nil {
		t.Fatal(err)
	}
	if status != "active" || bcrypt.CompareHashAndPassword([]byte(passwordHash), []byte("user-secret")) != nil {
		t.Fatalf("新用户状态或密码哈希错误: status=%q", status)
	}
	loginRequest := httptest.NewRequest(http.MethodPost, "/api/webLogin", strings.NewReader(`{"username":"NewPlayer","password":"user-secret"}`))
	loginRequest.Header.Set("Content-Type", "application/json")
	loginResponse := httptest.NewRecorder()
	server.ServeHTTP(loginResponse, loginRequest)
	var loginResult struct {
		Success  bool   `json:"success"`
		Session  string `json:"session"`
		Username string `json:"username"`
	}
	if err := json.Unmarshal(loginResponse.Body.Bytes(), &loginResult); err != nil {
		t.Fatal(err)
	}
	if loginResponse.Code != http.StatusOK || !loginResult.Success || loginResult.Session == "" || loginResult.Username != "NewPlayer" {
		t.Fatalf("管理员创建的用户不能立即登录: %d %+v", loginResponse.Code, loginResult)
	}
	var points int
	if err := db.QueryRow("SELECT points FROM sign_accounts WHERE user_id=?", userID).Scan(&points); err != nil || points != 0 {
		t.Fatalf("新用户积分账户未初始化: points=%d err=%v", points, err)
	}

	duplicate := httptest.NewRequest(http.MethodPost, "/api", strings.NewReader(`{"method":"createUser","name":"NewPlayer","passwd":"another-secret","email":"another@example.test"}`))
	duplicate.Header.Set("Content-Type", "application/json")
	duplicate.Header.Set("X-Admin-Session", "admin-create-user")
	duplicateResponse := httptest.NewRecorder()
	server.ServeHTTP(duplicateResponse, duplicate)
	if !strings.Contains(duplicateResponse.Body.String(), "已被使用") {
		t.Fatalf("重复用户名应返回冲突提示: %s", duplicateResponse.Body.String())
	}

	invalid := httptest.NewRequest(http.MethodPost, "/api", strings.NewReader(`{"method":"createUser","name":"ab","passwd":"secret","email":"invalid@example.test"}`))
	invalid.Header.Set("Content-Type", "application/json")
	invalid.Header.Set("X-Admin-Session", "admin-create-user")
	invalidResponse := httptest.NewRecorder()
	server.ServeHTTP(invalidResponse, invalid)
	if !strings.Contains(invalidResponse.Body.String(), "用户名格式不合法") {
		t.Fatalf("无效用户名应被拒绝: %s", invalidResponse.Body.String())
	}

	unauthorized := httptest.NewRequest(http.MethodPost, "/api", strings.NewReader(`{"method":"createUser","name":"AnotherUser","passwd":"secret","email":"another@example.test"}`))
	unauthorized.Header.Set("Content-Type", "application/json")
	unauthorized.Header.Set("X-Admin-Session", "invalid-admin-session")
	unauthorizedResponse := httptest.NewRecorder()
	server.ServeHTTP(unauthorizedResponse, unauthorized)
	if !strings.Contains(unauthorizedResponse.Body.String(), "管理员会话无效") {
		t.Fatalf("创建用户必须验证管理员会话: %s", unauthorizedResponse.Body.String())
	}
}

func TestAdminGenerateCouponAcceptsConfiguredDateAndRFC3339(t *testing.T) {
	server, db := testServer(t)
	server.Config.SignTimezoneOffset = 8
	server.adminSessions.Put("admin-generate-coupon", "admin", time.Now().Add(time.Hour))

	generate := func(expiresAt string) *httptest.ResponseRecorder {
		t.Helper()
		body, err := json.Marshal(map[string]any{
			"type": "item", "items": []map[string]any{{"itemId": "minecraft:diamond", "amount": 1}},
			"expiresAt": expiresAt, "oneTimeUse": true,
		})
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodPost, "/api", bytes.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Admin-Session", "admin-generate-coupon")
		request.URL.RawQuery = "method=generateCoupon"
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		return response
	}

	dateOnly := generate("2027-01-02")
	if !strings.Contains(dateOnly.Body.String(), `"success":true`) {
		t.Fatalf("日期选择器格式应可生成兑换码: %d %s", dateOnly.Code, dateOnly.Body.String())
	}
	var storedExpiry string
	if err := db.QueryRow("SELECT expires_at FROM coupons ORDER BY rowid DESC LIMIT 1").Scan(&storedExpiry); err != nil {
		t.Fatal(err)
	}
	parsedExpiry, err := time.Parse(time.RFC3339Nano, storedExpiry)
	if err != nil {
		t.Fatalf("兑换码过期时间未按 RFC3339Nano 保存: %q %v", storedExpiry, err)
	}
	configuredExpiry := parsedExpiry.In(time.FixedZone("configured", 8*60*60))
	if configuredExpiry.Format("2006-01-02 15:04:05.999999999") != "2027-01-02 23:59:59.999999999" {
		t.Fatalf("日期应在配置时区的当日结束: %s", configuredExpiry.Format(time.RFC3339Nano))
	}

	rfc3339Expiry := "2027-02-03T10:11:12+08:00"
	rfc3339 := generate(rfc3339Expiry)
	if !strings.Contains(rfc3339.Body.String(), `"success":true`) {
		t.Fatalf("已有 RFC3339 API 调用应继续可用: %d %s", rfc3339.Code, rfc3339.Body.String())
	}
	var storedRFC3339Expiry string
	if err := db.QueryRow("SELECT expires_at FROM coupons ORDER BY rowid DESC LIMIT 1").Scan(&storedRFC3339Expiry); err != nil {
		t.Fatal(err)
	}
	parsedRFC3339Expiry, err := time.Parse(time.RFC3339Nano, storedRFC3339Expiry)
	wantRFC3339Expiry, wantErr := time.Parse(time.RFC3339Nano, rfc3339Expiry)
	if err != nil || wantErr != nil || !parsedRFC3339Expiry.Equal(wantRFC3339Expiry) {
		t.Fatalf("RFC3339 时间应保留原始时刻: %q %v", storedRFC3339Expiry, err)
	}

	invalid := generate("2027-02-30")
	if strings.Contains(invalid.Body.String(), `"success":true`) || !strings.Contains(invalid.Body.String(), "expiresAt 不合法") {
		t.Fatalf("无效日期应被拒绝: %d %s", invalid.Code, invalid.Body.String())
	}
}

func TestLegacyMethodDispatcherRespondsForEveryMethod(t *testing.T) {
	server, _ := testServer(t)
	if len(legacyMethods) != 23 {
		t.Fatalf("兼容 method 数量变化：当前 %d 个，需同步核对 Node 契约和迁移矩阵", len(legacyMethods))
	}
	for method := range legacyMethods {
		t.Run(method, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/api?method="+url.QueryEscape(method), nil)
			response := httptest.NewRecorder()
			server.ServeHTTP(response, request)
			if response.Code == http.StatusNotImplemented {
				t.Fatalf("%s 仍返回迁移占位状态: %s", method, response.Body.String())
			}
			if response.Body.Len() == 0 {
				t.Fatalf("%s 未产生兼容响应", method)
			}
		})
	}
}

func TestCouponMethodIsRejectedOnWebListener(t *testing.T) {
	server, _ := testServer(t)
	request := httptest.NewRequest(http.MethodPost, "/api", strings.NewReader(`{"method":"useCoupon","username":"Player","code":"ABC"}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized || !strings.Contains(response.Body.String(), "兑换接口需要独立令牌") {
		t.Fatalf("Web listener 应拒绝未认证兑换: %d %s", response.Code, response.Body.String())
	}
}

func TestWebLoginSignAndAuthorizePlayer(t *testing.T) {
	server, db := testServer(t)
	hash, err := bcrypt.GenerateFromPassword([]byte("correct horse"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO users(id,name,name_key,uuid,password_hash,email,email_key,status,join_date,online_time_ms,created_at,updated_at)
		VALUES(1,'Legacy_Name','legacy_name','legacy-uuid',?,'legacy@example.test','legacy@example.test','active','2024-01-01',0,1,1)`, string(hash)); err != nil {
		t.Fatal(err)
	}
	loginStarted := time.Now()
	login := httptest.NewRequest(http.MethodPost, "/api/webLogin", strings.NewReader(`{"username":"LEGACY_NAME","password":"correct horse"}`))
	login.Header.Set("Content-Type", "application/json")
	loginResponse := httptest.NewRecorder()
	server.ServeHTTP(loginResponse, login)
	if loginResponse.Code != http.StatusOK {
		t.Fatalf("网页登录返回 %d: %s", loginResponse.Code, loginResponse.Body.String())
	}
	var loginBody struct {
		Success  bool   `json:"success"`
		Session  string `json:"session"`
		Username string `json:"username"`
	}
	if err := json.Unmarshal(loginResponse.Body.Bytes(), &loginBody); err != nil {
		t.Fatal(err)
	}
	if !loginBody.Success || loginBody.Session == "" || loginBody.Username != "Legacy_Name" {
		t.Fatalf("网页登录输出错误: %+v", loginBody)
	}
	var lastLogin string
	if err := db.QueryRow("SELECT last_login FROM users WHERE id=1").Scan(&lastLogin); err != nil {
		t.Fatal(err)
	}
	parsedLogin, err := time.ParseInLocation("2006-01-02 15:04:05", lastLogin, time.FixedZone("GMT+8", 8*60*60))
	if err != nil || parsedLogin.Before(loginStarted.Add(-time.Second)) || parsedLogin.After(time.Now().Add(time.Second)) {
		t.Fatalf("网页登录时间不是当前 GMT+8 时间：%q，解析错误：%v", lastLogin, err)
	}

	sign := httptest.NewRequest(http.MethodPost, "/api/sign", strings.NewReader(`{"username":"legacy_name"}`))
	sign.Header.Set("Content-Type", "application/json")
	sign.Header.Set("X-Web-Session", loginBody.Session)
	signResponse := httptest.NewRecorder()
	server.ServeHTTP(signResponse, sign)
	if signResponse.Code != http.StatusOK || !strings.Contains(signResponse.Body.String(), `"pointsAwarded":15`) {
		t.Fatalf("首次签到奖励错误: %d %s", signResponse.Code, signResponse.Body.String())
	}

	duplicate := httptest.NewRequest(http.MethodPost, "/api/sign?username=Legacy_Name", nil)
	duplicate.Header.Set("X-Web-Session", loginBody.Session)
	duplicateResponse := httptest.NewRecorder()
	server.ServeHTTP(duplicateResponse, duplicate)
	if duplicateResponse.Code != http.StatusOK || !strings.Contains(duplicateResponse.Body.String(), "今天已经签到过了") {
		t.Fatalf("重复签到未按兼容语义拒绝: %d %s", duplicateResponse.Code, duplicateResponse.Body.String())
	}

	info := httptest.NewRequest(http.MethodPost, "/api/userInfo", nil)
	info.Header.Set("X-Web-Session", loginBody.Session)
	infoResponse := httptest.NewRecorder()
	server.ServeHTTP(infoResponse, info)
	if infoResponse.Code != http.StatusOK || !strings.Contains(infoResponse.Body.String(), `"points":15`) {
		t.Fatalf("用户资料积分未同步: %d %s", infoResponse.Code, infoResponse.Body.String())
	}

	grant := httptest.NewRequest(http.MethodPost, "/api?method=login&name=Legacy_Name", nil)
	grant.Header.Set("X-Web-Session", loginBody.Session)
	grantResponse := httptest.NewRecorder()
	server.ServeHTTP(grantResponse, grant)
	if grantResponse.Code != http.StatusOK || !strings.Contains(grantResponse.Body.String(), "玩家名称Legacy_Name已确认登录") {
		t.Fatalf("网页登录授权输出错误: %d %s", grantResponse.Code, grantResponse.Body.String())
	}
	var authorizedUntil int64
	if err := db.QueryRow("SELECT authorized_until FROM plugin_online_sessions WHERE server_id='default' AND user_id=1").Scan(&authorizedUntil); err != nil {
		t.Fatal(err)
	}
	if time.UnixMilli(authorizedUntil).Before(time.Now()) {
		t.Fatal("网页授权没有写入白名单服务")
	}
	info = httptest.NewRequest(http.MethodPost, "/api/userInfo", nil)
	info.Header.Set("X-Web-Session", loginBody.Session)
	infoResponse = httptest.NewRecorder()
	server.ServeHTTP(infoResponse, info)
	if infoResponse.Code != http.StatusOK || !strings.Contains(infoResponse.Body.String(), `"serverStatus":"authorized"`) {
		t.Fatalf("网页授权后应显示已授权而不是离线: %d %s", infoResponse.Code, infoResponse.Body.String())
	}
	now := time.Now().UnixMilli()
	if _, err := db.Exec(`UPDATE plugin_online_sessions
		SET login_at=?,last_seen_at=?,lease_expires_at=?,updated_at=?
		WHERE server_id='default' AND user_id=1`, now, now, now+90_000, now); err != nil {
		t.Fatal(err)
	}
	info = httptest.NewRequest(http.MethodPost, "/api/userInfo", nil)
	info.Header.Set("X-Web-Session", loginBody.Session)
	infoResponse = httptest.NewRecorder()
	server.ServeHTTP(infoResponse, info)
	if infoResponse.Code != http.StatusOK || !strings.Contains(infoResponse.Body.String(), `"serverStatus":"online"`) {
		t.Fatalf("插件确认入服后应显示在线: %d %s", infoResponse.Code, infoResponse.Body.String())
	}
}

func TestTimeFormattingUsesConfiguredFixedOffset(t *testing.T) {
	instant := time.Date(2026, 10, 31, 20, 15, 30, 0, time.UTC)
	if got := localSignDate(instant, 8); got != "2026-11-01" {
		t.Fatalf("GMT+8 日期=%q，want 2026-11-01", got)
	}
	if got := localSignTimestamp(instant, 8); got != "2026-11-01 04:15:30" {
		t.Fatalf("GMT+8 时间=%q，want 2026-11-01 04:15:30", got)
	}
	legacyUTC := sql.NullString{String: "2026-10-31T20:15:30Z", Valid: true}
	if got := displayLastLogin(legacyUTC, 8); got != "2026-11-01 04:15:30" {
		t.Fatalf("旧 UTC 登录时间未转换为 GMT+8：%v", got)
	}
	if got := displayLastLogin(sql.NullString{}, 8); got != nil {
		t.Fatalf("空登录时间应返回 null：%v", got)
	}
}

func TestNewDefaultsLoginAndSignTimezoneToGMT8(t *testing.T) {
	server, _ := testServer(t)
	if server.Config.SignTimezoneOffset != 8 || server.plugins.LoginTimezoneOffsetHours != 8 {
		t.Fatalf("默认时区不一致：sign=%d login=%d", server.Config.SignTimezoneOffset, server.plugins.LoginTimezoneOffsetHours)
	}
}

func TestPortsPublicConfigAndHealth(t *testing.T) {
	server, db := testServer(t)
	if _, err := db.Exec("INSERT INTO ports(key,port,updated_at) VALUES(?,?,?)", "survival.example", 25575, 1); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		path     string
		contains string
	}{
		{"/healthz", `"status":"ok"`},
		{"/api/publicConfig", `"maxCouponItemAmount":2304`},
		{"/ports", `"survival.example":25575`},
	}
	for _, test := range tests {
		request := httptest.NewRequest(http.MethodPost, test.path, nil)
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), test.contains) {
			t.Fatalf("%s 得到 %d %q", test.path, response.Code, response.Body.String())
		}
	}
}

func TestLeaderboardAcceptsAdminSession(t *testing.T) {
	server, _ := testServer(t)
	server.adminSessions.Put("admin-session", "admin", time.Now().Add(time.Hour))
	request := httptest.NewRequest(http.MethodPost, "/api/leaderboard", nil)
	request.Header.Set("X-Admin-Session", "admin-session")
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"success":true`) {
		t.Fatalf("排行榜不接受管理员会话: %d %s", response.Code, response.Body.String())
	}
}

func TestAdminSetupAndConfigPersistWithoutExposingSecrets(t *testing.T) {
	server, db := testServer(t)
	setup := httptest.NewRequest(http.MethodPost, "/api/admin/setup", strings.NewReader(`{"username":"root-admin","password":"correct-horse","totpSecret":"JBSWY3DPEHPK3PXP"}`))
	setup.RemoteAddr = "127.0.0.1:1234"
	setup.Header.Set("Content-Type", "application/json")
	setupResponse := httptest.NewRecorder()
	server.ServeHTTP(setupResponse, setup)
	if setupResponse.Code != http.StatusOK || !strings.Contains(setupResponse.Body.String(), `"success":true`) {
		t.Fatalf("管理员初始化失败: %d %s", setupResponse.Code, setupResponse.Body.String())
	}
	server.adminSessions.Put("admin-session", "root-admin", time.Now().Add(time.Hour))
	secretBytes, err := decodeTOTPSecret("JBSWY3DPEHPK3PXP")
	if err != nil {
		t.Fatal(err)
	}
	totpCode := calculateTOTP(secretBytes, uint64(time.Now().Unix()/30))
	updateBody := `{"httpPort":"18080","adminPath":"secure-admin","adminUsername":"new-admin","adminPassword":"new-password","currentPassword":"correct-horse","currentTotpCode":"` + totpCode + `","mailHost":"smtp.example.test","mailPort":"587","mailUsername":"mailer","mailPassword":"smtp-password","mailFromName":"GBC Server","mailFromAddress":"noreply@example.test","mailSecure":"true"}`
	update := httptest.NewRequest(http.MethodPost, "/api/admin/config", strings.NewReader(updateBody))
	update.Header.Set("Content-Type", "application/json")
	update.Header.Set("X-Admin-Session", "admin-session")
	updateResponse := httptest.NewRecorder()
	server.ServeHTTP(updateResponse, update)
	if updateResponse.Code != http.StatusOK || strings.Contains(updateResponse.Body.String(), "new-password") || strings.Contains(updateResponse.Body.String(), "smtp-password") || strings.Contains(updateResponse.Body.String(), "adminPasswordHash") || strings.Contains(updateResponse.Body.String(), `"mailPassword"`) || !strings.Contains(updateResponse.Body.String(), `"mailPasswordConfigured":true`) {
		t.Fatalf("管理员配置响应泄露敏感值或保存失败: %d %s", updateResponse.Code, updateResponse.Body.String())
	}
	var port, adminPath, username, passwordHash, mailHost, mailPort, mailPassword string
	if err := db.QueryRow("SELECT value FROM app_config WHERE key='httpPort'").Scan(&port); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT value FROM app_config WHERE key='adminPath'").Scan(&adminPath); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT value FROM app_config WHERE key='adminUsername'").Scan(&username); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT value FROM app_config WHERE key='adminPasswordHash'").Scan(&passwordHash); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT value FROM app_config WHERE key='mailHost'").Scan(&mailHost); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT value FROM app_config WHERE key='mailPort'").Scan(&mailPort); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT value FROM app_config WHERE key='mailPassword'").Scan(&mailPassword); err != nil {
		t.Fatal(err)
	}
	if port != "18080" || adminPath != "/secure-admin" || username != "new-admin" || bcrypt.CompareHashAndPassword([]byte(passwordHash), []byte("new-password")) != nil || mailHost != "smtp.example.test" || mailPort != "587" || mailPassword != "smtp-password" {
		t.Fatalf("管理员或 SMTP 配置未正确持久化: port=%q path=%q username=%q mailHost=%q mailPort=%q", port, adminPath, username, mailHost, mailPort)
	}
}

func TestAdminSetupAllowsOptionalTOTPAndPasswordOnlyLogin(t *testing.T) {
	server, db := testServer(t)
	setup := httptest.NewRequest(http.MethodPost, "/api/admin/setup", strings.NewReader(`{"username":"root-admin","password":"correct-horse"}`))
	setup.RemoteAddr = "127.0.0.1:1234"
	setup.Header.Set("Content-Type", "application/json")
	setupResponse := httptest.NewRecorder()
	server.ServeHTTP(setupResponse, setup)
	if setupResponse.Code != http.StatusOK {
		t.Fatalf("无 TOTP 初始化失败: %d %s", setupResponse.Code, setupResponse.Body.String())
	}

	var secret string
	if err := db.QueryRow("SELECT value FROM app_config WHERE key='adminTOTPSecret'").Scan(&secret); err == nil && secret != "" {
		t.Fatalf("初始化时未提供的 TOTP 不应写入数据库: %q", secret)
	}
	login := httptest.NewRequest(http.MethodPost, "/api/adminLogin", strings.NewReader(`{"name":"root-admin","passwd":"correct-horse"}`))
	login.Header.Set("Content-Type", "application/json")
	loginResponse := httptest.NewRecorder()
	server.ServeHTTP(loginResponse, login)
	if loginResponse.Code != http.StatusOK || !strings.Contains(loginResponse.Body.String(), `"success":true`) {
		t.Fatalf("未启用 TOTP 时密码登录失败: %d %s", loginResponse.Code, loginResponse.Body.String())
	}
	status := httptest.NewRecorder()
	server.ServeHTTP(status, httptest.NewRequest(http.MethodPost, "/api/admin/status", nil))
	if strings.Contains(status.Body.String(), `"totpEnabled":true`) {
		t.Fatalf("状态响应错误地标记 TOTP 已启用: %s", status.Body.String())
	}
}

func TestAdminSetupRejectsRemoteAndMalformedTOTPWithoutPartialConfiguration(t *testing.T) {
	server, db := testServer(t)
	remote := httptest.NewRequest(http.MethodPost, "/api/admin/setup", strings.NewReader(`{"username":"remote-admin","password":"correct-horse"}`))
	remote.RemoteAddr = "203.0.113.10:1234"
	remoteResponse := httptest.NewRecorder()
	server.ServeHTTP(remoteResponse, remote)
	if remoteResponse.Code != http.StatusForbidden {
		t.Fatalf("远程初始化应被拒绝: %d %s", remoteResponse.Code, remoteResponse.Body.String())
	}
	spoofedForward := httptest.NewRequest(http.MethodPost, "/api/admin/setup", strings.NewReader(`{"username":"remote-admin","password":"correct-horse"}`))
	spoofedForward.RemoteAddr = "127.0.0.1:1234"
	spoofedForward.Header.Set("X-Forwarded-For", "203.0.113.10")
	spoofedResponse := httptest.NewRecorder()
	server.ServeHTTP(spoofedResponse, spoofedForward)
	if spoofedResponse.Code != http.StatusForbidden {
		t.Fatalf("非本机转发请求应被拒绝: %d %s", spoofedResponse.Code, spoofedResponse.Body.String())
	}

	invalid := httptest.NewRequest(http.MethodPost, "/api/admin/setup", strings.NewReader(`{"username":"root-admin","password":"correct-horse","totpSecret":"invalid-secret"}`))
	invalid.RemoteAddr = "127.0.0.1:1234"
	invalidResponse := httptest.NewRecorder()
	server.ServeHTTP(invalidResponse, invalid)
	if invalidResponse.Code != http.StatusBadRequest {
		t.Fatalf("无效 TOTP 密钥应被拒绝: %d %s", invalidResponse.Code, invalidResponse.Body.String())
	}
	if server.adminConfigured() {
		t.Fatal("拒绝无效 TOTP 密钥后不应留下半初始化的管理员账户")
	}
	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM app_config WHERE key IN ('adminUsername','adminPasswordHash')").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("拒绝无效 TOTP 密钥后仍写入管理员配置: %d", count)
	}
}

func TestAdminTOTPEnrollmentRebindDisableAndSecretPrivacy(t *testing.T) {
	server, db := testServer(t)
	setup := httptest.NewRequest(http.MethodPost, "/api/admin/setup", strings.NewReader(`{"username":"root-admin","password":"correct-horse"}`))
	setup.RemoteAddr = "127.0.0.1:1234"
	setup.Header.Set("Content-Type", "application/json")
	setupResponse := httptest.NewRecorder()
	server.ServeHTTP(setupResponse, setup)
	if setupResponse.Code != http.StatusOK {
		t.Fatalf("管理员初始化失败: %d %s", setupResponse.Code, setupResponse.Body.String())
	}
	server.adminSessions.Put("admin-session", "root-admin", time.Now().Add(time.Hour))

	begin := func(currentCode string) map[string]any {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"currentCode": currentCode})
		request := httptest.NewRequest(http.MethodPost, "/api/admin/totp/begin", strings.NewReader(string(body)))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Admin-Session", "admin-session")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("开始绑定 TOTP 失败: %d %s", response.Code, response.Body.String())
		}
		if response.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("含 TOTP secret 的响应必须禁止缓存: %v", response.Header())
		}
		var result map[string]any
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		secret := result["secret"].(string)
		if !strings.HasPrefix(result["otpauthURI"].(string), "otpauth://totp/") || !strings.Contains(result["otpauthURI"].(string), url.QueryEscape(secret)) {
			t.Fatalf("绑定响应缺少本地 otpauth URI 或密钥: %#v", result)
		}
		qrDataURI := result["qrDataURI"].(string)
		const qrPrefix = "data:image/png;base64,"
		if !strings.HasPrefix(qrDataURI, qrPrefix) {
			t.Fatalf("绑定响应缺少内嵌 PNG 二维码: %#v", result)
		}
		qrBytes, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(qrDataURI, qrPrefix))
		if err != nil {
			t.Fatalf("二维码 data URI 的 base64 无效: %v", err)
		}
		if _, err := png.Decode(bytes.NewReader(qrBytes)); err != nil {
			t.Fatalf("二维码不是有效 PNG 图片: %v", err)
		}
		return result
	}
	codeFor := func(secret string) string {
		t.Helper()
		decoded, err := decodeTOTPSecret(secret)
		if err != nil {
			t.Fatal(err)
		}
		return calculateTOTP(decoded, totpCounter(time.Now()))
	}
	codeForCounter := func(secret string, counter int64) string {
		t.Helper()
		decoded, err := decodeTOTPSecret(secret)
		if err != nil {
			t.Fatal(err)
		}
		return calculateTOTP(decoded, uint64(counter))
	}
	confirm := func(code string, expectedStatus int, currentCodes ...string) string {
		t.Helper()
		input := map[string]string{"code": code}
		if len(currentCodes) > 0 {
			input["currentCode"] = currentCodes[0]
		}
		body, _ := json.Marshal(input)
		request := httptest.NewRequest(http.MethodPost, "/api/admin/totp/confirm", strings.NewReader(string(body)))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Admin-Session", "admin-session")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != expectedStatus {
			t.Fatalf("确认绑定得到 %d，期望 %d: %s", response.Code, expectedStatus, response.Body.String())
		}
		if expectedStatus != http.StatusOK {
			return ""
		}
		return response.Body.String()
	}

	first := begin("")
	firstSecret := first["secret"].(string)
	server.adminSessions.Put("other-admin-session", "root-admin", time.Now().Add(time.Hour))
	otherSession := httptest.NewRequest(http.MethodPost, "/api/admin/totp/confirm", strings.NewReader(`{"code":"000000"}`))
	otherSession.Header.Set("Content-Type", "application/json")
	otherSession.Header.Set("X-Admin-Session", "other-admin-session")
	otherSessionResponse := httptest.NewRecorder()
	server.ServeHTTP(otherSessionResponse, otherSession)
	if otherSessionResponse.Code != http.StatusConflict {
		t.Fatalf("pending secret 不应跨管理员 session 使用: %d %s", otherSessionResponse.Code, otherSessionResponse.Body.String())
	}
	var persisted string
	if err := db.QueryRow("SELECT value FROM app_config WHERE key='adminTOTPSecret'").Scan(&persisted); err == nil && persisted != "" {
		t.Fatalf("尚未确认的新密钥已持久化: %q", persisted)
	}
	if strings.Contains(first["otpauthURI"].(string), "https://") {
		t.Fatalf("otpauth URI 不应依赖第三方服务: %s", first["otpauthURI"])
	}
	confirm("000000", http.StatusUnauthorized)
	if err := db.QueryRow("SELECT value FROM app_config WHERE key='adminTOTPSecret'").Scan(&persisted); err == nil && persisted != "" {
		t.Fatalf("验证码错误后 TOTP 被持久化: %q", persisted)
	}
	confirm(codeForCounter(firstSecret, time.Now().Unix()/30-1), http.StatusOK)
	if err := db.QueryRow("SELECT value FROM app_config WHERE key='adminTOTPSecret'").Scan(&persisted); err != nil || persisted != firstSecret {
		t.Fatalf("确认后新密钥未正确保存: got=%q err=%v", persisted, err)
	}

	login := func(secret, code string) bool {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"name": "root-admin", "passwd": "correct-horse", "totp": code})
		request := httptest.NewRequest(http.MethodPost, "/api/adminLogin", strings.NewReader(string(body)))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		return response.Code == http.StatusOK && strings.Contains(response.Body.String(), `"success":true`)
	}
	if login(firstSecret, "") || login(firstSecret, "000000") {
		t.Fatal("启用 TOTP 后缺少或错误的验证码不应登录成功")
	}
	currentCounter := time.Now().Unix() / 30
	oldCode := codeForCounter(firstSecret, currentCounter)
	if !login(firstSecret, oldCode) {
		t.Fatal("启用 TOTP 后有效验证码登录失败")
	}
	if login(firstSecret, oldCode) {
		t.Fatal("已用于登录的 TOTP 验证码不应再次签发会话")
	}

	currentCodeForBegin := codeForCounter(firstSecret, currentCounter+1)
	second := begin(currentCodeForBegin)
	secondSecret := second["secret"].(string)
	if secondSecret == firstSecret {
		t.Fatal("重新绑定应生成新密钥")
	}
	confirm("000000", http.StatusUnauthorized)
	confirm(codeFor(secondSecret), http.StatusOK)
	if login(firstSecret, codeFor(firstSecret)) {
		t.Fatal("换绑后旧 TOTP 密钥仍可登录")
	}
	if !login(secondSecret, codeForCounter(secondSecret, currentCounter+1)) {
		t.Fatal("换绑后新 TOTP 密钥不能登录")
	}
	server.adminSessions.Put("other-admin-session", "root-admin", time.Now().Add(time.Hour))
	secretUpdate := httptest.NewRequest(http.MethodPost, "/api/admin/config", strings.NewReader(`{"action":"update","values":{"adminTOTPSecret":""}}`))
	secretUpdate.Header.Set("Content-Type", "application/json")
	secretUpdate.Header.Set("X-Admin-Session", "admin-session")
	secretUpdateResponse := httptest.NewRecorder()
	server.ServeHTTP(secretUpdateResponse, secretUpdate)
	if secretUpdateResponse.Code != http.StatusBadRequest {
		t.Fatalf("普通配置接口不应接受 TOTP 密钥修改: %d %s", secretUpdateResponse.Code, secretUpdateResponse.Body.String())
	}
	configRequest := httptest.NewRequest(http.MethodPost, "/api/admin/config", strings.NewReader(`{"action":"get"}`))
	configRequest.Header.Set("Content-Type", "application/json")
	configRequest.Header.Set("X-Admin-Session", "admin-session")
	configResponse := httptest.NewRecorder()
	server.ServeHTTP(configResponse, configRequest)
	if strings.Contains(configResponse.Body.String(), firstSecret) || strings.Contains(configResponse.Body.String(), secondSecret) || strings.Contains(configResponse.Body.String(), "adminTOTPSecret") || !strings.Contains(configResponse.Body.String(), `"adminTOTPConfigured":true`) {
		t.Fatalf("启用状态下配置响应未正确隐藏 TOTP 密钥: %s", configResponse.Body.String())
	}

	disable := func(password, code string, expectedStatus int) string {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"password": password, "code": code})
		request := httptest.NewRequest(http.MethodPost, "/api/admin/totp/disable", strings.NewReader(string(body)))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Admin-Session", "admin-session")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != expectedStatus {
			t.Fatalf("关闭 TOTP 得到 %d，期望 %d: %s", response.Code, expectedStatus, response.Body.String())
		}
		return response.Body.String()
	}
	disable("incorrect-password", codeFor(secondSecret), http.StatusUnauthorized)
	disable("correct-horse", "000000", http.StatusUnauthorized)
	if body := disable("correct-horse", codeForCounter(secondSecret, currentCounter-1), http.StatusOK); strings.Contains(body, secondSecret) {
		t.Fatalf("关闭 TOTP 响应泄露密钥: %s", body)
	}
	if err := db.QueryRow("SELECT value FROM app_config WHERE key='adminTOTPSecret'").Scan(&persisted); err != nil || persisted != "" {
		t.Fatalf("关闭后密钥未清除: got=%q err=%v", persisted, err)
	}
	if _, ok := server.adminSessions.Get("other-admin-session"); ok {
		t.Fatal("关闭双重验证后其他管理员 session 应失效")
	}
	if !login("", "") {
		t.Fatal("关闭 TOTP 后密码登录失败")
	}

	server.adminSessions.Put("admin-session", "root-admin", time.Now().Add(time.Hour))
	request := httptest.NewRequest(http.MethodPost, "/api/admin/config", strings.NewReader(`{"action":"get"}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Admin-Session", "admin-session")
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if strings.Contains(response.Body.String(), firstSecret) || strings.Contains(response.Body.String(), secondSecret) || strings.Contains(response.Body.String(), "adminTOTPSecret") {
		t.Fatalf("管理员配置响应泄露 TOTP 密钥: %s", response.Body.String())
	}
	if !strings.Contains(response.Body.String(), `"adminTOTPConfigured":false`) {
		t.Fatalf("管理员配置未返回 TOTP 状态: %s", response.Body.String())
	}
}

func TestAdminTOTPCustomSecretEnrollment(t *testing.T) {
	server, db := testServer(t)
	setup := httptest.NewRequest(http.MethodPost, "/api/admin/setup", strings.NewReader(`{"username":"root-admin","password":"correct-horse"}`))
	setup.RemoteAddr = "127.0.0.1:1234"
	setup.Header.Set("Content-Type", "application/json")
	setupResponse := httptest.NewRecorder()
	server.ServeHTTP(setupResponse, setup)
	if setupResponse.Code != http.StatusOK {
		t.Fatalf("管理员初始化失败: %d %s", setupResponse.Code, setupResponse.Body.String())
	}
	server.adminSessions.Put("admin-session", "root-admin", time.Now().Add(time.Hour))

	begin := func(secret string) *httptest.ResponseRecorder {
		t.Helper()
		body, err := json.Marshal(map[string]string{"secret": secret})
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodPost, "/api/admin/totp/begin", bytes.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Admin-Session", "admin-session")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		return response
	}
	if response := begin("invalid-secret!"); response.Code != http.StatusBadRequest {
		t.Fatalf("无效的自定义 TOTP 密钥应被拒绝: %d %s", response.Code, response.Body.String())
	}
	if response := begin("  jbsw y3dp ehpk 3pxp  "); response.Code != http.StatusOK {
		t.Fatalf("有效的自定义 TOTP 密钥应接受空格和小写输入: %d %s", response.Code, response.Body.String())
	} else {
		var result struct {
			Secret string `json:"secret"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		if result.Secret != "JBSWY3DPEHPK3PXP" {
			t.Fatalf("自定义密钥应规范化为无空格的大写 Base32: %q", result.Secret)
		}
	}

	var persisted string
	if err := db.QueryRow("SELECT value FROM app_config WHERE key='adminTOTPSecret'").Scan(&persisted); err == nil && persisted != "" {
		t.Fatalf("确认前不应持久化自定义密钥: %q", persisted)
	}
	confirm := func(code string) *httptest.ResponseRecorder {
		t.Helper()
		body, err := json.Marshal(map[string]string{"code": code})
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodPost, "/api/admin/totp/confirm", bytes.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Admin-Session", "admin-session")
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		return response
	}
	if response := confirm("invalid"); response.Code != http.StatusUnauthorized {
		t.Fatalf("错误验证码应拒绝自定义密钥绑定: %d %s", response.Code, response.Body.String())
	}
	if err := db.QueryRow("SELECT value FROM app_config WHERE key='adminTOTPSecret'").Scan(&persisted); err == nil && persisted != "" {
		t.Fatalf("错误验证码后不应持久化自定义密钥: %q", persisted)
	}
	decoded, err := decodeTOTPSecret("JBSWY3DPEHPK3PXP")
	if err != nil {
		t.Fatal(err)
	}
	code := calculateTOTP(decoded, totpCounter(time.Now()))
	if response := confirm(code); response.Code != http.StatusOK {
		t.Fatalf("正确验证码应启用自定义密钥: %d %s", response.Code, response.Body.String())
	}
	if err := db.QueryRow("SELECT value FROM app_config WHERE key='adminTOTPSecret'").Scan(&persisted); err != nil || persisted != "JBSWY3DPEHPK3PXP" {
		t.Fatalf("确认后自定义密钥未正确保存: got=%q err=%v", persisted, err)
	}
	configRequest := httptest.NewRequest(http.MethodPost, "/api/admin/config", strings.NewReader(`{"action":"get"}`))
	configRequest.Header.Set("Content-Type", "application/json")
	configRequest.Header.Set("X-Admin-Session", "admin-session")
	configResponse := httptest.NewRecorder()
	server.ServeHTTP(configResponse, configRequest)
	if strings.Contains(configResponse.Body.String(), persisted) || strings.Contains(configResponse.Body.String(), "adminTOTPSecret") || !strings.Contains(configResponse.Body.String(), `"adminTOTPConfigured":true`) {
		t.Fatalf("管理员配置响应不得泄露自定义密钥: %s", configResponse.Body.String())
	}
}

func TestAdminTOTPConfirmRejectsStaleEnrollmentFromAnotherSession(t *testing.T) {
	server, db := testServer(t)
	setup := httptest.NewRequest(http.MethodPost, "/api/admin/setup", strings.NewReader(`{"username":"root-admin","password":"correct-horse"}`))
	setup.RemoteAddr = "127.0.0.1:1234"
	setup.Header.Set("Content-Type", "application/json")
	setupResponse := httptest.NewRecorder()
	server.ServeHTTP(setupResponse, setup)
	if setupResponse.Code != http.StatusOK {
		t.Fatalf("管理员初始化失败: %d %s", setupResponse.Code, setupResponse.Body.String())
	}
	server.adminSessions.Put("admin-session-a", "root-admin", time.Now().Add(time.Hour))
	server.adminSessions.Put("admin-session-b", "root-admin", time.Now().Add(time.Hour))

	begin := func(sessionID string) string {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, "/api/admin/totp/begin", strings.NewReader(`{}`))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Admin-Session", sessionID)
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("开始绑定 TOTP 失败: %d %s", response.Code, response.Body.String())
		}
		var result struct {
			Secret string `json:"secret"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result.Secret
	}
	confirm := func(sessionID, secret string) *httptest.ResponseRecorder {
		t.Helper()
		decoded, err := decodeTOTPSecret(secret)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := json.Marshal(map[string]string{"code": calculateTOTP(decoded, totpCounter(time.Now()))})
		request := httptest.NewRequest(http.MethodPost, "/api/admin/totp/confirm", bytes.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Admin-Session", sessionID)
		response := httptest.NewRecorder()
		server.ServeHTTP(response, request)
		return response
	}

	secretA := begin("admin-session-a")
	secretB := begin("admin-session-b")
	if response := confirm("admin-session-a", secretA); response.Code != http.StatusOK {
		t.Fatalf("首次启用 TOTP 失败: %d %s", response.Code, response.Body.String())
	}
	if response := confirm("admin-session-b", secretB); response.Code != http.StatusUnauthorized {
		t.Fatalf("启用双重验证后旧管理员 session 应失效: %d %s", response.Code, response.Body.String())
	}
	if _, exists := server.adminTOTPEnrollments["admin-session-b"]; exists {
		t.Fatal("启用双重验证后其他 session 的 pending secret 应清除")
	}
	var persisted string
	if err := db.QueryRow("SELECT value FROM app_config WHERE key='adminTOTPSecret'").Scan(&persisted); err != nil || persisted != secretA {
		t.Fatalf("旧 pending 覆盖了已启用的 TOTP: got=%q err=%v", persisted, err)
	}
}

func TestAdminTOTPEnrollmentRequiresSessionAndExpires(t *testing.T) {
	server, _ := testServer(t)
	server.adminTOTPEnrollments["expired-session"] = adminTOTPEnrollment{Secret: "JBSWY3DPEHPK3PXP", ExpiresAt: time.Now().Add(-time.Second)}
	request := httptest.NewRequest(http.MethodPost, "/api/admin/totp/begin", strings.NewReader(`{}`))
	request.Header.Set("Content-Type", "application/json")
	unauthorized := httptest.NewRecorder()
	server.ServeHTTP(unauthorized, request)
	if unauthorized.Code != http.StatusUnauthorized {
		t.Fatalf("未登录开始绑定应拒绝: %d %s", unauthorized.Code, unauthorized.Body.String())
	}

	server.adminSessions.Put("expired-session", "admin", time.Now().Add(time.Hour))
	confirm := httptest.NewRequest(http.MethodPost, "/api/admin/totp/confirm", strings.NewReader(`{"code":"000000"}`))
	confirm.Header.Set("Content-Type", "application/json")
	confirm.Header.Set("X-Admin-Session", "expired-session")
	expired := httptest.NewRecorder()
	server.ServeHTTP(expired, confirm)
	if expired.Code != http.StatusConflict {
		t.Fatalf("过期绑定应拒绝: %d %s", expired.Code, expired.Body.String())
	}
}

func TestAdminTOTPRebindRequiresCurrentCode(t *testing.T) {
	server, db := testServer(t)
	server.adminSessions.Put("admin-session", "admin", time.Now().Add(time.Hour))
	oldSecret := "JBSWY3DPEHPK3PXP"
	if err := (store.ConfigStore{DB: db}).Set(context.Background(), "adminTOTPSecret", oldSecret); err != nil {
		t.Fatal(err)
	}

	request := httptest.NewRequest(http.MethodPost, "/api/admin/totp/begin", strings.NewReader(`{"currentCode":"000000"}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Admin-Session", "admin-session")
	response := httptest.NewRecorder()
	server.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("换绑未校验旧 TOTP: %d %s", response.Code, response.Body.String())
	}

	var persisted string
	if err := db.QueryRow("SELECT value FROM app_config WHERE key='adminTOTPSecret'").Scan(&persisted); err != nil || persisted != oldSecret {
		t.Fatalf("错误的当前验证码影响了现有 TOTP: secret=%q err=%v", persisted, err)
	}
}

func TestSiteBrandingCustomizationIsRemoved(t *testing.T) {
	server, db := testServer(t)
	server.adminSessions.Put("admin-session", "admin", time.Now().Add(time.Hour))
	configStore := store.ConfigStore{DB: db}
	if err := configStore.Set(context.Background(), "siteName", "旧自定义名称"); err != nil {
		t.Fatal(err)
	}

	adminGet := httptest.NewRequest(http.MethodPost, "/api/admin/config", strings.NewReader(`{"action":"get"}`))
	adminGet.Header.Set("Content-Type", "application/json")
	adminGet.Header.Set("X-Admin-Session", "admin-session")
	adminGetResponse := httptest.NewRecorder()
	server.ServeHTTP(adminGetResponse, adminGet)
	var initialAdmin struct {
		Config map[string]any `json:"config"`
	}
	if err := json.Unmarshal(adminGetResponse.Body.Bytes(), &initialAdmin); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"siteName", "loginPageTitle", "statusPageTitle", "statusPageFooter"} {
		if _, exists := initialAdmin.Config[key]; exists {
			t.Errorf("管理员配置仍暴露已移除的站点文案键 %q", key)
		}
	}

	publicGet := httptest.NewRequest(http.MethodPost, "/api/publicConfig", nil)
	publicGetResponse := httptest.NewRecorder()
	server.ServeHTTP(publicGetResponse, publicGet)
	var initialPublic struct {
		Success     bool              `json:"success"`
		Branding    map[string]string `json:"branding"`
		ShopEnabled bool              `json:"shopEnabled"`
		Limits      map[string]any    `json:"limits"`
	}
	if err := json.Unmarshal(publicGetResponse.Body.Bytes(), &initialPublic); err != nil {
		t.Fatal(err)
	}
	if !initialPublic.Success || initialPublic.Branding != nil || !initialPublic.ShopEnabled || len(initialPublic.Limits) == 0 || strings.Contains(publicGetResponse.Body.String(), "githubRelease") {
		t.Fatalf("公开配置应包含 shopEnabled 与限制配置且不暴露文案或 githubRelease: %#v %s", initialPublic, publicGetResponse.Body.String())
	}

	update := httptest.NewRequest(http.MethodPost, "/api/admin/config", strings.NewReader(`{"action":"update","values":{"siteName":"新名称"}}`))
	update.Header.Set("Content-Type", "application/json")
	update.Header.Set("X-Admin-Session", "admin-session")
	updateResponse := httptest.NewRecorder()
	server.ServeHTTP(updateResponse, update)
	if updateResponse.Code != http.StatusBadRequest {
		t.Fatalf("管理员 API 应拒绝站点文案配置: %d %s", updateResponse.Code, updateResponse.Body.String())
	}
	if value, exists, err := configStore.Get(context.Background(), "siteName"); err != nil || !exists || value != "旧自定义名称" {
		t.Fatalf("旧文案数据应保留且不被新请求覆盖: value=%q exists=%t err=%v", value, exists, err)
	}
}

func TestAdminPageIsOnlyAvailableAtConfiguredEntry(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if err := store.Migrate(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	if err := (store.ConfigStore{DB: db}).Set(context.Background(), "adminPath", "/private/console"); err != nil {
		t.Fatal(err)
	}
	server, err := New(db, "", "", Config{AdminPath: "/private/console", StaticFS: fstest.MapFS{
		"login.html":      &fstest.MapFile{Data: []byte("player page")},
		"admin.html":      &fstest.MapFile{Data: []byte("admin page")},
		"admin.css":       &fstest.MapFile{Data: []byte("admin style")},
		"admin-config.js": &fstest.MapFile{Data: []byte("admin config script")},
		"player.js":       &fstest.MapFile{Data: []byte("player script")},
		"admin-legacy.js": &fstest.MapFile{Data: []byte("admin script")},
		"i18n-admin.js":   &fstest.MapFile{Data: []byte("admin translations")},
	}})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		path         string
		wantStatus   int
		wantBody     string
		wantLocation string
	}{
		{path: "/", wantStatus: http.StatusFound, wantLocation: "/login.html"},
		{path: "/admin.html", wantStatus: http.StatusNotFound},
		{path: "/ADMIN.HTML", wantStatus: http.StatusNotFound},
		{path: "/admin.css", wantStatus: http.StatusNotFound},
		{path: "/admin-config.js", wantStatus: http.StatusNotFound},
		{path: "/admin-legacy.js", wantStatus: http.StatusNotFound},
		{path: "/i18n-admin.js", wantStatus: http.StatusNotFound},
		{path: "/admin/", wantStatus: http.StatusNotFound},
		{path: "/private/console", wantStatus: http.StatusPermanentRedirect, wantLocation: "/private/console/"},
		{path: "/private/console/", wantStatus: http.StatusOK, wantBody: "admin page"},
		{path: "/private/console/admin.css", wantStatus: http.StatusOK, wantBody: "admin style"},
		{path: "/private/console/admin-config.js", wantStatus: http.StatusOK, wantBody: "admin config script"},
		{path: "/private/console/admin-legacy.js", wantStatus: http.StatusOK, wantBody: "admin script"},
		{path: "/private/console/i18n-admin.js", wantStatus: http.StatusOK, wantBody: "admin translations"},
	} {
		response := httptest.NewRecorder()
		server.ServeHTTP(response, httptest.NewRequest(http.MethodGet, test.path, nil))
		if response.Code != test.wantStatus || (test.wantBody != "" && !strings.Contains(response.Body.String(), test.wantBody)) ||
			(test.wantLocation != "" && response.Header().Get("Location") != test.wantLocation) {
			t.Errorf("%s: got %d %q, want %d containing %q", test.path, response.Code, response.Body.String(), test.wantStatus, test.wantBody)
		}
	}
}

func TestEmbeddedAdminAssetsTakePrecedenceOverStaleDeploymentFiles(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if err := store.Migrate(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	staticDir := t.TempDir()
	for name, contents := range map[string]string{
		"admin.html":      "stale setup with TOTP",
		"material.css":    "stale material styles",
		"admin-config.js": "stale setup request",
		"admin-legacy.js": "stale login script",
		"admin-tokens.js": "stale token script",
		"i18n-admin.js":   "stale translation script",
		"login.html":      "custom player page",
	} {
		if err := os.WriteFile(filepath.Join(staticDir, name), []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	embedded := fstest.MapFS{
		"admin.html":      &fstest.MapFile{Data: []byte("current setup without TOTP")},
		"material.css":    &fstest.MapFile{Data: []byte("current material styles")},
		"admin-config.js": &fstest.MapFile{Data: []byte("current setup request")},
		"admin-legacy.js": &fstest.MapFile{Data: []byte("current login script")},
		"admin-tokens.js": &fstest.MapFile{Data: []byte("current token script")},
		"i18n-admin.js":   &fstest.MapFile{Data: []byte("current translation script")},
		"login.html":      &fstest.MapFile{Data: []byte("embedded player page")},
	}
	server, err := New(db, staticDir, "", Config{StaticFS: embedded})
	if err != nil {
		t.Fatal(err)
	}
	for requestPath, expected := range map[string]string{
		"/admin/":                "current setup without TOTP",
		"/material.css":          "current material styles",
		"/admin/admin-config.js": "current setup request",
		"/admin/admin-legacy.js": "current login script",
		"/admin/admin-tokens.js": "current token script",
		"/admin/i18n-admin.js":   "current translation script",
		"/login.html":            "custom player page",
	} {
		response := httptest.NewRecorder()
		server.ServeHTTP(response, httptest.NewRequest(http.MethodGet, requestPath, nil))
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), expected) {
			t.Errorf("%s returned %d %q, want %q", requestPath, response.Code, response.Body.String(), expected)
		}
		if strings.HasPrefix(requestPath, "/admin/") && response.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s must not be cached, got Cache-Control=%q", requestPath, response.Header().Get("Cache-Control"))
		}
	}
}

func TestAdminStatusDoesNotRevealConfiguredEntry(t *testing.T) {
	server, db := testServer(t)
	if err := (store.ConfigStore{DB: db}).Set(context.Background(), "adminPath", "/private/console"); err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	server.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/admin/status", nil))
	if response.Code != http.StatusOK || strings.Contains(response.Body.String(), "/private/console") || strings.Contains(response.Body.String(), "adminPath") {
		t.Fatalf("管理员状态接口泄露安全入口: %d %s", response.Code, response.Body.String())
	}
}

func TestConcurrentPurchaseCannotOversell(t *testing.T) {
	server, db := testServer(t)
	hash, err := bcrypt.GenerateFromPassword([]byte("purchase-password"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`
		INSERT INTO users(id,name,name_key,uuid,password_hash,email,email_key,status,join_date,online_time_ms,created_at,updated_at)
		VALUES(1,'Buyer','buyer','buyer-uuid',?,'buyer@example.test','buyer@example.test','active','2024-01-01',0,1,1);
		INSERT INTO sign_accounts(user_id,total_days,consecutive_days,last_sign,points,updated_at) VALUES(1,0,0,NULL,100,1);
		INSERT INTO shop_items(id,name,item_id,amount,points,stock,image,description,created_at,updated_at) VALUES('item-1','测试商品','minecraft:stone',1,10,1,'images/default_item.png','测试商品','2024-01-01',NULL);`, string(hash))
	if err != nil {
		t.Fatal(err)
	}
	server.sessions.Put("buyer-session", "Buyer", time.Now().Add(time.Hour))

	const attempts = 8
	var wait sync.WaitGroup
	results := make(chan string, attempts)
	for i := 0; i < attempts; i++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			request := httptest.NewRequest(http.MethodPost, "/api?method=purchaseItem&username=Buyer&itemId=item-1", nil)
			request.Header.Set("X-Web-Session", "buyer-session")
			response := httptest.NewRecorder()
			server.ServeHTTP(response, request)
			results <- response.Body.String()
		}()
	}
	wait.Wait()
	close(results)
	successes := 0
	var responses []string
	for body := range results {
		responses = append(responses, body)
		if strings.Contains(body, `"success":true`) {
			successes++
		}
	}
	if successes != 1 {
		t.Fatalf("并发购买成功次数=%d，预期恰好 1 次，响应=%v", successes, responses)
	}
	var points, stock, coupons int
	if err := db.QueryRow("SELECT points FROM sign_accounts WHERE user_id=1").Scan(&points); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT stock FROM shop_items WHERE id='item-1'").Scan(&stock); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT COUNT(*) FROM coupons WHERE designated_player='Buyer'").Scan(&coupons); err != nil {
		t.Fatal(err)
	}
	if points != 90 || stock != 0 || coupons != 1 {
		t.Fatalf("并发购买状态错误: points=%d stock=%d coupons=%d", points, stock, coupons)
	}
}

func TestFeatureTogglesShopPortWebhookAndMail(t *testing.T) {
	server, db := testServer(t)
	server.adminSessions.Put("admin-session", "admin", time.Now().Add(time.Hour))
	server.sessions.Put("player-session", "PlayerOne", time.Now().Add(time.Hour))
	cfg := store.ConfigStore{DB: db}

	// 1. shopEnabled=false 拦截玩家查询与兑换，但允许管理员管理。
	// English: shopEnabled=false blocks player queries and redemptions while allowing admin management.
	if err := cfg.Set(context.Background(), "shopEnabled", "false"); err != nil {
		t.Fatal(err)
	}
	pubRes := httptest.NewRecorder()
	server.ServeHTTP(pubRes, httptest.NewRequest(http.MethodPost, "/api/publicConfig", nil))
	if pubRes.Code != http.StatusOK || !strings.Contains(pubRes.Body.String(), `"shopEnabled":false`) {
		t.Fatalf("关闭商城后 publicConfig 应返回 shopEnabled=false: %d %s", pubRes.Code, pubRes.Body.String())
	}
	playerShopRes := httptest.NewRecorder()
	server.ServeHTTP(playerShopRes, httptest.NewRequest(http.MethodPost, "/api?method=getShopItems", nil))
	if playerShopRes.Code != http.StatusOK || !strings.Contains(playerShopRes.Body.String(), `"disabled":true`) || !strings.Contains(playerShopRes.Body.String(), "管理员未启用商城") {
		t.Fatalf("关闭商城后玩家查询应被拦截: %d %s", playerShopRes.Code, playerShopRes.Body.String())
	}
	adminShopReq := httptest.NewRequest(http.MethodPost, "/api?method=getShopItems", nil)
	adminShopReq.Header.Set("X-Admin-Session", "admin-session")
	adminShopRes := httptest.NewRecorder()
	server.ServeHTTP(adminShopRes, adminShopReq)
	if adminShopRes.Code != http.StatusOK || !strings.Contains(adminShopRes.Body.String(), `"success":true`) || !strings.Contains(adminShopRes.Body.String(), `"shopEnabled":false`) {
		t.Fatalf("关闭商城后管理员仍应可查看并收到 shopEnabled=false: %d %s", adminShopRes.Code, adminShopRes.Body.String())
	}
	buyReq := httptest.NewRequest(http.MethodPost, "/api?method=purchaseItem&username=PlayerOne&itemId=item-1", nil)
	buyReq.Header.Set("X-Web-Session", "player-session")
	buyRes := httptest.NewRecorder()
	server.ServeHTTP(buyRes, buyReq)
	if buyRes.Code != http.StatusOK || !strings.Contains(buyRes.Body.String(), `"disabled":true`) {
		t.Fatalf("关闭商城后兑换应被拦截: %d %s", buyRes.Code, buyRes.Body.String())
	}

	// 2. portWebhookEnabled=false 禁用端口更新与健康检查接口。
	// English: portWebhookEnabled=false disables the port update and health-check endpoints.
	server.Config.StatusServers = []StatusServerConfig{{Name: "主线", Host: "127.0.0.1", DefaultPort: 25565, RecordType: StatusRecordTypeA}}
	if err := cfg.Set(context.Background(), "portWebhookEnabled", "false"); err != nil {
		t.Fatal(err)
	}
	healthOff := httptest.NewRecorder()
	server.ServeHTTP(healthOff, httptest.NewRequest(http.MethodPost, "/webhook/update-port/health", nil))
	if healthOff.Code != http.StatusNotFound {
		t.Fatalf("portWebhookEnabled=false 时健康检查应返回 404，得到 %d", healthOff.Code)
	}
	postOff := httptest.NewRecorder()
	postOffReq := httptest.NewRequest(http.MethodPost, "/webhook/update-port", strings.NewReader(`{"name":"主线","host":"127.0.0.1","port":25570}`))
	postOffReq.Header.Set("Content-Type", "application/json")
	server.ServeHTTP(postOff, postOffReq)
	if postOff.Code != http.StatusNotFound {
		t.Fatalf("portWebhookEnabled=false 时端口更新应返回 404，得到 %d", postOff.Code)
	}
	if err := cfg.Set(context.Background(), "portWebhookEnabled", "true"); err != nil {
		t.Fatal(err)
	}
	if err := cfg.Set(context.Background(), "portWebhookAuthEnabled", "false"); err != nil {
		t.Fatal(err)
	}
	healthOn := httptest.NewRecorder()
	server.ServeHTTP(healthOn, httptest.NewRequest(http.MethodPost, "/webhook/update-port/health", nil))
	if healthOn.Code != http.StatusOK {
		t.Fatalf("portWebhookEnabled=true 时健康检查应返回 200，得到 %d", healthOn.Code)
	}
	postOn := httptest.NewRecorder()
	postOnReq := httptest.NewRequest(http.MethodPost, "/webhook/update-port", strings.NewReader(`{"name":"主线","host":"127.0.0.1","port":25570}`))
	postOnReq.Header.Set("Content-Type", "application/json")
	server.ServeHTTP(postOn, postOnReq)
	if postOn.Code != http.StatusOK {
		t.Fatalf("portWebhookEnabled=true 时端口更新应返回 200，得到 %d %s", postOn.Code, postOn.Body.String())
	}

	// 3. mailEnabled=false 停用邮件测试发送。
	// English: mailEnabled=false disables test email delivery.
	if err := cfg.Set(context.Background(), "mailEnabled", "false"); err != nil {
		t.Fatal(err)
	}
	if err := cfg.Set(context.Background(), "mailHost", "smtp.example.test"); err != nil {
		t.Fatal(err)
	}
	if err := cfg.Set(context.Background(), "mailFromAddress", "noreply@example.test"); err != nil {
		t.Fatal(err)
	}
	mailTestReq := httptest.NewRequest(http.MethodPost, "/api/admin/mail/test", strings.NewReader(`{"to":"ops@example.test","scene":"register"}`))
	mailTestReq.Header.Set("Content-Type", "application/json")
	mailTestReq.Header.Set("X-Admin-Session", "admin-session")
	mailTestRes := httptest.NewRecorder()
	server.ServeHTTP(mailTestRes, mailTestReq)
	if mailTestRes.Code != http.StatusBadRequest || !strings.Contains(mailTestRes.Body.String(), "未启用") {
		t.Fatalf("mailEnabled=false 时测试邮件应被拒绝: %d %s", mailTestRes.Code, mailTestRes.Body.String())
	}
}

func TestLeaderboardCachePreservedBySignHistoryAndInvalidatedBySign(t *testing.T) {
	server, db := testServer(t)
	hash, err := bcrypt.GenerateFromPassword([]byte("correct horse"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO users(id,name,name_key,uuid,password_hash,email,email_key,status,join_date,online_time_ms,created_at,updated_at)
		VALUES(1,'Signer','signer','signer-uuid',?,'signer@example.test','signer@example.test','active','2024-01-01',0,1,1)`, string(hash)); err != nil {
		t.Fatal(err)
	}
	loginReq := httptest.NewRequest(http.MethodPost, "/api/webLogin", strings.NewReader(`{"username":"Signer","password":"correct horse"}`))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRes := httptest.NewRecorder()
	server.ServeHTTP(loginRes, loginReq)
	if loginRes.Code != http.StatusOK {
		t.Fatalf("网页登录失败: %d %s", loginRes.Code, loginRes.Body.String())
	}
	var loginBody struct {
		Success bool   `json:"success"`
		Session string `json:"session"`
	}
	if err := json.Unmarshal(loginRes.Body.Bytes(), &loginBody); err != nil || !loginBody.Success || loginBody.Session == "" {
		t.Fatalf("网页登录响应异常: %+v err=%v", loginBody, err)
	}

	// 1. 预热排行榜缓存。
	lb1Req := httptest.NewRequest(http.MethodPost, "/api/leaderboard", nil)
	lb1Req.Header.Set("X-Web-Session", loginBody.Session)
	lb1Res := httptest.NewRecorder()
	server.ServeHTTP(lb1Res, lb1Req)
	if lb1Res.Code != http.StatusOK || !strings.Contains(lb1Res.Body.String(), `"points":0`) {
		t.Fatalf("首次查询排行榜失败: %d %s", lb1Res.Code, lb1Res.Body.String())
	}
	server.leaderboardMu.Lock()
	warmCount := len(server.leaderboardCache)
	server.leaderboardMu.Unlock()
	if warmCount == 0 {
		t.Fatal("排行榜查询后应写入缓存")
	}

	// 2. 只读接口 /api/signHistory 不应清空排行榜缓存。
	histReq := httptest.NewRequest(http.MethodPost, "/api/signHistory", nil)
	histReq.Header.Set("X-Web-Session", loginBody.Session)
	histRes := httptest.NewRecorder()
	server.ServeHTTP(histRes, histReq)
	if histRes.Code != http.StatusOK {
		t.Fatalf("查询签到历史失败: %d %s", histRes.Code, histRes.Body.String())
	}
	server.leaderboardMu.Lock()
	afterHistoryCount := len(server.leaderboardCache)
	server.leaderboardMu.Unlock()
	if afterHistoryCount == 0 {
		t.Fatal("只读的 /api/signHistory 不应清空排行榜缓存")
	}

	// 3. 写入接口 /api/sign 成功后应立即失效排行榜缓存，使后续查询返回最新积分。
	signReq := httptest.NewRequest(http.MethodPost, "/api/sign", strings.NewReader(`{"username":"Signer"}`))
	signReq.Header.Set("Content-Type", "application/json")
	signReq.Header.Set("X-Web-Session", loginBody.Session)
	signRes := httptest.NewRecorder()
	server.ServeHTTP(signRes, signReq)
	if signRes.Code != http.StatusOK || !strings.Contains(signRes.Body.String(), `"pointsAwarded":15`) {
		t.Fatalf("签到失败: %d %s", signRes.Code, signRes.Body.String())
	}
	server.leaderboardMu.Lock()
	afterSignCount := len(server.leaderboardCache)
	server.leaderboardMu.Unlock()
	if afterSignCount != 0 {
		t.Fatalf("签到提交后应清空排行榜缓存，剩余条目数=%d", afterSignCount)
	}

	lb2Req := httptest.NewRequest(http.MethodPost, "/api/leaderboard", nil)
	lb2Req.Header.Set("X-Web-Session", loginBody.Session)
	lb2Res := httptest.NewRecorder()
	server.ServeHTTP(lb2Res, lb2Req)
	if lb2Res.Code != http.StatusOK || !strings.Contains(lb2Res.Body.String(), `"points":15`) {
		t.Fatalf("签到后排行榜未立即反映新积分: %d %s", lb2Res.Code, lb2Res.Body.String())
	}
}

func TestPurchaseItemAndDeleteUserInvalidateLeaderboardAndCleanOldAvatar(t *testing.T) {
	server, db := testServer(t)
	server.avatarDir = t.TempDir()
	server.sessions.Put("web-sess", "Shopper", time.Now().Add(time.Hour))
	server.adminSessions.Put("admin-sess", "admin", time.Now().Add(time.Hour))

	if _, err := db.Exec(`INSERT INTO users(id,name,name_key,uuid,password_hash,email,email_key,status,join_date,online_time_ms,created_at,updated_at)
		VALUES(1,'Shopper','shopper','shopper-uuid','hash','shopper@example.test','shopper@example.test','active','2024-01-01',0,1,1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO sign_accounts(user_id,points,consecutive_days,updated_at) VALUES(1,100,1,1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO shop_items(id,name,item_id,amount,points,stock,image,description,created_at,updated_at)
		VALUES('item-1','钻石','minecraft:diamond',1,40,2,'','desc','2024-01-01T00:00:00Z',1)`); err != nil {
		t.Fatal(err)
	}

	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, image.NewRGBA(image.Rect(0, 0, 8, 8))); err != nil {
		t.Fatal(err)
	}
	avatarDataURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBuf.Bytes())

	// 1. 连续上传两次头像，旧头像文件应被清理。
	upload := func() string {
		body, _ := json.Marshal(map[string]string{"username": "Shopper", "avatar": avatarDataURL})
		req := httptest.NewRequest(http.MethodPost, "/api/uploadAvatar", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Web-Session", "web-sess")
		res := httptest.NewRecorder()
		server.ServeHTTP(res, req)
		if res.Code != http.StatusOK {
			t.Fatalf("上传头像失败: %d %s", res.Code, res.Body.String())
		}
		var out struct {
			AvatarURL string `json:"avatarUrl"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil || out.AvatarURL == "" {
			t.Fatalf("上传头像响应异常: %s err=%v", res.Body.String(), err)
		}
		return filepath.Base(out.AvatarURL)
	}
	firstAvatar := upload()
	secondAvatar := upload()
	if firstAvatar == secondAvatar {
		t.Fatal("两次上传头像不应复用同一文件名")
	}
	if _, err := os.Stat(filepath.Join(server.avatarDir, firstAvatar)); !os.IsNotExist(err) {
		t.Fatalf("更换头像后旧头像文件未清理: %v", err)
	}
	if _, err := os.Stat(filepath.Join(server.avatarDir, secondAvatar)); err != nil {
		t.Fatalf("新头像文件不存在: %v", err)
	}

	// 2. 预热排行榜缓存，随后商城兑换应扣减积分并立即失效排行榜缓存。
	lbReq := httptest.NewRequest(http.MethodPost, "/api/leaderboard", nil)
	lbReq.Header.Set("X-Web-Session", "web-sess")
	lbRes := httptest.NewRecorder()
	server.ServeHTTP(lbRes, lbReq)
	if lbRes.Code != http.StatusOK || !strings.Contains(lbRes.Body.String(), `"points":100`) {
		t.Fatalf("兑换前排行榜异常: %d %s", lbRes.Code, lbRes.Body.String())
	}

	buyReq := httptest.NewRequest(http.MethodPost, "/api", strings.NewReader(`{"method":"purchaseItem","username":"Shopper","itemId":"item-1"}`))
	buyReq.Header.Set("Content-Type", "application/json")
	buyReq.Header.Set("X-Web-Session", "web-sess")
	buyRes := httptest.NewRecorder()
	server.ServeHTTP(buyRes, buyReq)
	if buyRes.Code != http.StatusOK || !strings.Contains(buyRes.Body.String(), `"success":true`) {
		t.Fatalf("商城兑换失败: %d %s", buyRes.Code, buyRes.Body.String())
	}

	lbAfterBuyReq := httptest.NewRequest(http.MethodPost, "/api/leaderboard", nil)
	lbAfterBuyReq.Header.Set("X-Web-Session", "web-sess")
	lbAfterBuyRes := httptest.NewRecorder()
	server.ServeHTTP(lbAfterBuyRes, lbAfterBuyReq)
	if lbAfterBuyRes.Code != http.StatusOK || !strings.Contains(lbAfterBuyRes.Body.String(), `"points":60`) {
		t.Fatalf("商城兑换后排行榜未立即刷新为 60 积分: %d %s", lbAfterBuyRes.Code, lbAfterBuyRes.Body.String())
	}

	// 3. 删除用户后应立即失效排行榜缓存并删除该用户的头像文件。
	delReq := httptest.NewRequest(http.MethodPost, "/api", strings.NewReader(`{"method":"deleteUser","name":"Shopper","session":"admin-sess"}`))
	delReq.Header.Set("Content-Type", "application/json")
	delReq.Header.Set("X-Admin-Session", "admin-sess")
	delRes := httptest.NewRecorder()
	server.ServeHTTP(delRes, delReq)
	if delRes.Code != http.StatusOK || !strings.Contains(delRes.Body.String(), `"success":true`) {
		t.Fatalf("删除用户失败: %d %s", delRes.Code, delRes.Body.String())
	}
	if _, err := os.Stat(filepath.Join(server.avatarDir, secondAvatar)); !os.IsNotExist(err) {
		t.Fatalf("删除用户后头像文件未清理: %v", err)
	}
	lbAfterDelReq := httptest.NewRequest(http.MethodPost, "/api/leaderboard", nil)
	lbAfterDelReq.Header.Set("X-Admin-Session", "admin-sess")
	lbAfterDelRes := httptest.NewRecorder()
	server.ServeHTTP(lbAfterDelRes, lbAfterDelReq)
	if lbAfterDelRes.Code != http.StatusOK || strings.Contains(lbAfterDelRes.Body.String(), `"Shopper"`) {
		t.Fatalf("删除用户后排行榜未立即清除该用户: %d %s", lbAfterDelRes.Code, lbAfterDelRes.Body.String())
	}
}

func TestSMTPSDialRespectsCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	sender := SMTPMailSender{
		Host:        "127.0.0.1",
		Port:        465,
		FromAddress: "sender@example.test",
		Secure:      true,
		Timeout:     5 * time.Second,
	}
	err := sender.Send(ctx, "recv@example.test", "test", "body")
	if err == nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("SMTPS 拨号应响应已取消的 context，实际 err=%v", err)
	}
}

func TestAdminLoginTwoStepTOTPChallengeAndStatusHiding(t *testing.T) {
	server, _ := testServer(t)
	const secret = "JBSWY3DPEHPK3PXP"
	setup := httptest.NewRequest(http.MethodPost, "/api/admin/setup", strings.NewReader(`{"username":"root-admin","password":"correct-horse","totpSecret":"`+secret+`"}`))
	setup.RemoteAddr = "127.0.0.1:1234"
	setup.Header.Set("Content-Type", "application/json")
	setupRes := httptest.NewRecorder()
	server.ServeHTTP(setupRes, setup)
	if setupRes.Code != http.StatusOK {
		t.Fatalf("初始化带 TOTP 管理员失败: %d %s", setupRes.Code, setupRes.Body.String())
	}

	// 1. 未登录调用 /api/admin/status 不应暴露 totpEnabled
	anonStatus := httptest.NewRecorder()
	server.ServeHTTP(anonStatus, httptest.NewRequest(http.MethodPost, "/api/admin/status", nil))
	if anonStatus.Code != http.StatusOK || strings.Contains(anonStatus.Body.String(), `"totpEnabled"`) {
		t.Fatalf("未登录状态接口不应暴露 totpEnabled: %d %s", anonStatus.Code, anonStatus.Body.String())
	}

	// 2. 密码错误时不应返回 totpRequired
	badPass := httptest.NewRequest(http.MethodPost, "/api/adminLogin", strings.NewReader(`{"name":"root-admin","passwd":"wrong-password"}`))
	badPass.RemoteAddr = "198.51.100.10:1234"
	badPass.Header.Set("Content-Type", "application/json")
	badPassRes := httptest.NewRecorder()
	server.ServeHTTP(badPassRes, badPass)
	if badPassRes.Code != http.StatusOK || strings.Contains(badPassRes.Body.String(), `"totpRequired":true`) {
		t.Fatalf("密码错误时不应触发 TOTP 弹窗提示: %d %s", badPassRes.Code, badPassRes.Body.String())
	}

	// 3. 账号密码正确但未提供 TOTP 时，应返回 totpRequired: true 且不计入失败锁定次数
	for i := 0; i < 6; i++ {
		step1 := httptest.NewRequest(http.MethodPost, "/api/adminLogin", strings.NewReader(`{"name":"root-admin","passwd":"correct-horse"}`))
		step1.RemoteAddr = "198.51.100.20:1234"
		step1.Header.Set("Content-Type", "application/json")
		step1Res := httptest.NewRecorder()
		server.ServeHTTP(step1Res, step1)
		if step1Res.Code != http.StatusOK || !strings.Contains(step1Res.Body.String(), `"totpRequired":true`) || strings.Contains(step1Res.Body.String(), `"success":true`) {
			t.Fatalf("两步登录第一步未返回 totpRequired（第 %d 次）: %d %s", i+1, step1Res.Code, step1Res.Body.String())
		}
	}

	// 4. 第二步提交有效 TOTP 完成登录
	decodedSecret, err := decodeTOTPSecret(secret)
	if err != nil {
		t.Fatalf("解码测试 TOTP 密钥失败: %v", err)
	}
	code := calculateTOTP(decodedSecret, totpCounter(time.Now()))
	step2 := httptest.NewRequest(http.MethodPost, "/api/adminLogin", strings.NewReader(`{"name":"root-admin","passwd":"correct-horse","totp":"`+code+`"}`))
	step2.RemoteAddr = "198.51.100.20:1234"
	step2.Header.Set("Content-Type", "application/json")
	step2Res := httptest.NewRecorder()
	server.ServeHTTP(step2Res, step2)
	if step2Res.Code != http.StatusOK || !strings.Contains(step2Res.Body.String(), `"success":true`) {
		t.Fatalf("两步登录第二步验证 TOTP 失败: %d %s", step2Res.Code, step2Res.Body.String())
	}
	var loginPayload map[string]any
	if err := json.Unmarshal(step2Res.Body.Bytes(), &loginPayload); err != nil {
		t.Fatalf("解析登录响应失败: %v", err)
	}
	session, _ := loginPayload["session"].(string)
	if session == "" {
		t.Fatalf("登录响应缺少 session: %s", step2Res.Body.String())
	}

	// 5. 已登录调用 /api/admin/status 应返回 totpEnabled: true
	authStatusReq := httptest.NewRequest(http.MethodPost, "/api/admin/status", nil)
	authStatusReq.Header.Set("X-Admin-Session", session)
	authStatusRes := httptest.NewRecorder()
	server.ServeHTTP(authStatusRes, authStatusReq)
	if authStatusRes.Code != http.StatusOK || !strings.Contains(authStatusRes.Body.String(), `"totpEnabled":true`) {
		t.Fatalf("已登录状态接口应返回 totpEnabled:true: %d %s", authStatusRes.Code, authStatusRes.Body.String())
	}
}
