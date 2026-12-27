package httpapi

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"database/sql"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	adminmod "gbcserver/source/internal/modules/admin"
	"gbcserver/source/internal/modules/shop"
	"gbcserver/source/internal/store"
	"golang.org/x/crypto/bcrypt"
)

type adminFailure struct {
	count     int
	windowAt  time.Time
	lockUntil time.Time
}

func (s *Server) handleAdminLogin(writer http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodPost {
		writer.Header().Set("Allow", http.MethodPost)
		http.Error(writer, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	params, err := ParseLegacyParams(request, s.Config.BodyLimitBytes)
	if err != nil {
		writeJSON(writer, http.StatusBadRequest, map[string]any{"success": false, "message": "参数不完整"})
		return
	}
	name := paramString(params["name"])
	password := paramString(params["passwd"])
	totp := paramString(params["totp"])
	if name == "" || password == "" {
		writeJSON(writer, http.StatusBadRequest, map[string]any{"success": false, "message": "参数不完整"})
		return
	}
	s.syncAdminLockoutReset(request.Context())
	pol := s.securityPolicy(request.Context())
	key := s.clientIP(request)
	if retryAfter := s.adminRetryAfterWithPolicy(key, time.Now(), pol); retryAfter > 0 {
		writer.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(retryAfter.Seconds()))))
		writeJSON(writer, http.StatusTooManyRequests, map[string]any{"success": false, "message": fmt.Sprintf("尝试次数过多，请在 %d 秒后再试", int(math.Ceil(retryAfter.Seconds())))})
		return
	}
	adminUsername, _, _ := s.configStore.Get(request.Context(), "adminUsername")
	adminPasswordHash, _, _ := s.configStore.Get(request.Context(), "adminPasswordHash")
	_, fallbackUsername, fallbackHash, _ := s.fallbackAdminConfig()
	if strings.TrimSpace(adminUsername) == "" {
		adminUsername = fallbackUsername
	}
	if strings.TrimSpace(adminPasswordHash) == "" {
		adminPasswordHash = fallbackHash
	}
	if adminUsername == "" || adminPasswordHash == "" {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "管理员配置缺失，请配置环境变量"})
		return
	}
	validPassword := bcryptCompare(password, adminPasswordHash) == nil
	validName := subtle.ConstantTimeCompare([]byte(name), []byte(adminUsername)) == 1
	if !validName || !validPassword {
		blocked := s.recordAdminFailureWithPolicy(key, time.Now(), pol)
		time.Sleep(150 * time.Millisecond)
		if blocked > 0 {
			writer.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(blocked.Seconds()))))
			writeJSON(writer, http.StatusTooManyRequests, map[string]any{"success": false, "message": fmt.Sprintf("尝试次数过多，请在 %d 秒后再试", int(math.Ceil(blocked.Seconds())))})
			return
		}
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "管理员账号或密码错误"})
		return
	}
	var (
		totpErrStatus  int
		totpErrBody    map[string]any
		totpBadCode    bool
		sessionID      string
		sessionGenFail bool
	)
	s.admin.WithTOTPLock(func(_ *adminmod.TOTPEnrollmentTx) {
		adminTOTPSecret, err := s.adminTOTPSecret(request.Context())
		if err != nil {
			totpErrStatus = http.StatusInternalServerError
			totpErrBody = map[string]any{"success": false, "message": "读取管理员验证配置失败"}
			return
		}
		if adminTOTPSecret != "" {
			if strings.TrimSpace(totp) == "" {
				totpErrStatus = http.StatusOK
				totpErrBody = map[string]any{
					"success":      false,
					"totpRequired": true,
					"message":      "请输入 TOTP 验证码",
				}
				return
			}
			if !s.consumeTOTPCode(request.Context(), adminTOTPSecret, totp, time.Now()) {
				totpBadCode = true
				return
			}
		}
		s.clearAdminFailuresAll(key)
		var random [32]byte
		if _, err := rand.Read(random[:]); err != nil {
			sessionGenFail = true
			return
		}
		sessionID = base64.RawURLEncoding.EncodeToString(random[:])
		s.adminSessions.PutWithLimit(sessionID, adminUsername, time.Now().Add(s.Config.AdminSessionTTL), pol.MaxSessionsPerUser)
	})
	if totpErrBody != nil {
		writeJSON(writer, totpErrStatus, totpErrBody)
		return
	}
	if totpBadCode {
		blocked := s.recordAdminFailureWithPolicy(key, time.Now(), pol)
		time.Sleep(150 * time.Millisecond)
		if blocked > 0 {
			writer.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(blocked.Seconds()))))
			writeJSON(writer, http.StatusTooManyRequests, map[string]any{"success": false, "message": fmt.Sprintf("尝试次数过多，请在 %d 秒后再试", int(math.Ceil(blocked.Seconds())))})
			return
		}
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "TOTP验证码错误"})
		return
	}
	if sessionGenFail {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "管理员登录失败: 随机会话生成失败"})
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"success": true, "session": sessionID, "message": "管理员登录成功"})
}

func (s *Server) adminRetryAfter(key string, now time.Time) time.Duration {
	s.failureMu.Lock()
	defer s.failureMu.Unlock()
	failure := s.adminFailures[key]
	if failure.lockUntil.After(now) {
		return failure.lockUntil.Sub(now)
	}
	return 0
}

func (s *Server) recordAdminFailure(key string, now time.Time) time.Duration {
	s.failureMu.Lock()
	defer s.failureMu.Unlock()
	if _, exists := s.adminFailures[key]; !exists {
		pruneFailureMapLocked(s.adminFailures, now, 10*time.Minute, maxFailureTrackEntries)
	}
	failure := s.adminFailures[key]
	if now.Sub(failure.windowAt) > 10*time.Minute {
		failure = adminFailure{windowAt: now}
	}
	failure.count++
	if failure.count >= 8 {
		failure.lockUntil = now.Add(15 * time.Minute)
		s.adminFailures[key] = failure
		return 15 * time.Minute
	}
	s.adminFailures[key] = failure
	return 0
}

func (s *Server) clearAdminFailures(key string) {
	s.failureMu.Lock()
	defer s.failureMu.Unlock()
	delete(s.adminFailures, key)
}

func verifyTOTP(code, secret string, now time.Time) bool {
	_, ok := matchingTOTPCounter(code, secret, now)
	return ok
}

func matchingTOTPCounter(code, secret string, now time.Time) (uint64, bool) {
	code = strings.TrimSpace(code)
	if len(code) != 6 {
		return 0, false
	}
	decoded, err := decodeTOTPSecret(secret)
	if err != nil || len(decoded) == 0 {
		return 0, false
	}
	currentCounter := now.Unix() / 30
	for offset := int64(-1); offset <= 1; offset++ {
		matchedCounter := currentCounter + offset
		if matchedCounter < 0 {
			continue
		}
		counter := uint64(matchedCounter)
		var message [8]byte
		binary.BigEndian.PutUint64(message[:], counter)
		mac := hmac.New(sha1.New, decoded)
		_, _ = mac.Write(message[:])
		sum := mac.Sum(nil)
		index := sum[len(sum)-1] & 0x0f
		value := (uint32(sum[index])&0x7f)<<24 | uint32(sum[index+1])<<16 | uint32(sum[index+2])<<8 | uint32(sum[index+3])
		expected := fmt.Sprintf("%06d", value%1_000_000)
		if subtle.ConstantTimeCompare([]byte(code), []byte(expected)) == 1 {
			return counter, true
		}
	}
	return 0, false
}

func decodeTOTPSecret(secret string) ([]byte, error) {
	secret = strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(secret), " ", ""))
	decoded, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(secret)
	if err != nil {
		decoded, err = base32.StdEncoding.DecodeString(secret)
	}
	if err == nil && len(decoded) == 0 {
		err = errors.New("empty TOTP secret")
	}
	return decoded, err
}

func legacyAdminMethodScope(method string) string {
	switch method {
	case "getAllUsers", "createUser", "activateUser", "banUser", "unbanUser", "deleteUser", "updateEmail":
		return adminScopeUsers
	case "addShopItem", "updateShopItem", "deleteShopItem":
		return adminScopeShop
	case "generateCoupon", "getCoupons", "deleteCoupon":
		return adminScopeCoupons
	default:
		return ""
	}
}

func (s *Server) handleAdminLegacyMethod(writer http.ResponseWriter, request *http.Request, method string, params map[string]any) {
	if hasForbiddenAPIKeyQuery(request) {
		writeJSON(writer, http.StatusBadRequest, map[string]any{
			"success": false,
			"error":   "query_auth_forbidden",
			"message": "禁止通过 URL 查询参数传递管理员 API 密钥，请改用 Authorization: Bearer 或 X-Admin-API-Key 请求头",
		})
		return
	}
	webUser, webOK := s.sessions.Get(paramString(params["session"]))
	_, adminOK := s.adminSessions.Get(paramString(params["session"]))
	if !adminOK {
		adminSession := request.Header.Get("X-Admin-Session")
		_, adminOK = s.adminSessions.Get(adminSession)
	}
	if !adminOK && method != "changePassword" && method != "purchaseItem" {
		if rawKey := extractAdminAPIKey(request); rawKey != "" {
			res, status, msg := s.verifyAdminAPIKey(request, rawKey, legacyAdminMethodScope(method))
			if !res.OK {
				writeJSON(writer, status, map[string]any{"success": false, "message": msg})
				return
			}
			adminOK = true
		}
	}
	if !adminOK && method == "changePassword" {
		webSession := request.Header.Get("X-Web-Session")
		if webSession == "" {
			webSession = paramString(params["session"])
		}
		webUser, webOK = s.sessions.Get(webSession)
	}
	if method != "changePassword" && method != "purchaseItem" && !adminOK {
		message := "管理员会话无效或已过期"
		if method == "getCoupons" {
			message = "需要有效的管理员会话"
		}
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": message})
		return
	}
	if (method == "changePassword" || method == "purchaseItem") && !webOK {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "会话无效或已过期，请重新登录"})
		return
	}
	ctx := request.Context()
	switch method {
	case "getAllUsers":
		s.adminGetUsers(writer, ctx, params)
	case "createUser":
		s.adminCreateUser(writer, request, paramString(params["name"]), paramString(params["passwd"]), paramString(params["email"]))
	case "activateUser", "banUser", "unbanUser":
		s.adminSetUserStatus(writer, ctx, method, paramString(params["name"]))
	case "deleteUser":
		s.adminDeleteUser(writer, ctx, paramString(params["name"]))
	case "updateEmail":
		s.adminUpdateEmail(writer, ctx, paramString(params["name"]), paramString(params["newEmail"]))
	case "changePassword":
		s.changePassword(writer, request, webUser, paramString(params["name"]), paramString(params["oldpasswd"]), paramString(params["newpasswd"]))
	case "addShopItem":
		s.adminAddShopItem(writer, request)
	case "updateShopItem":
		s.adminUpdateShopItem(writer, request)
	case "deleteShopItem":
		s.adminDeleteShopItem(writer, ctx, paramString(params["itemId"]))
	case "purchaseItem":
		s.purchaseItem(writer, request, webUser, paramString(params["username"]), paramString(params["itemId"]))
	case "generateCoupon":
		s.adminGenerateCoupon(writer, request)
	case "getCoupons":
		s.adminGetCoupons(writer, ctx, params)
	case "deleteCoupon":
		s.adminDeleteCoupon(writer, ctx, paramString(params["code"]))
	}
}

func (s *Server) adminCreateUser(writer http.ResponseWriter, request *http.Request, name, password, email string) {
	name = strings.TrimSpace(name)
	email = strings.TrimSpace(email)
	if !minecraftNamePattern.MatchString(name) || strings.EqualFold(name, "admin") {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "用户名格式不合法"})
		return
	}
	if !emailPattern.MatchString(email) {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "邮箱格式不合法"})
		return
	}
	if password == "" {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "初始密码不能为空"})
		return
	}
	passwordHash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "初始密码无效"})
		return
	}
	userUUID := offlineUUID(name)
	if s.Config.MojangLookup != nil {
		userUUID, err = s.Config.MojangLookup.Lookup(request.Context(), name)
		if err != nil {
			writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "获取 Minecraft UUID 失败"})
			return
		}
	}

	now := time.Now()
	tx, err := s.DB.BeginTx(request.Context(), nil)
	if err != nil {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "创建用户失败"})
		return
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(request.Context(), `INSERT INTO users
		(name,name_key,uuid,password_hash,email,email_key,status,join_date,online_time_ms,created_at,updated_at)
		VALUES(?,?,?,?,?,?,'active',?,0,?,?)`,
		name, strings.ToLower(name), userUUID, string(passwordHash), email, strings.ToLower(email),
		localSignDate(now, s.Config.SignTimezoneOffset), now.UnixMilli(), now.UnixMilli())
	if err != nil {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "用户名、邮箱或 UUID 已被使用"})
		return
	}
	userID, err := result.LastInsertId()
	if err != nil {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "创建用户失败"})
		return
	}
	if _, err := tx.ExecContext(request.Context(), `INSERT INTO sign_accounts
		(user_id,total_days,consecutive_days,last_sign,points,updated_at) VALUES(?,0,0,NULL,0,?)`, userID, now.UnixMilli()); err != nil {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "创建用户积分账户失败"})
		return
	}
	if err := tx.Commit(); err != nil {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "创建用户失败"})
		return
	}
	s.invalidateLeaderboardCache()
	writeJSON(writer, http.StatusOK, map[string]any{"success": true, "message": "用户已创建并激活"})
}

func parseOptionalPagination(params map[string]any) (limit int64, offset int64, paginated bool) {
	if params == nil {
		return 0, 0, false
	}
	rawLimit := strings.TrimSpace(paramString(params["limit"]))
	if rawLimit == "" {
		return 0, 0, false
	}
	parsedLimit, err := strconv.ParseInt(rawLimit, 10, 64)
	if err != nil || parsedLimit <= 0 {
		return 0, 0, false
	}
	if parsedLimit > 1000 {
		parsedLimit = 1000
	}
	parsedOffset := int64(0)
	if rawOffset := strings.TrimSpace(paramString(params["offset"])); rawOffset != "" {
		if v, offErr := strconv.ParseInt(rawOffset, 10, 64); offErr == nil && v >= 0 {
			parsedOffset = v
		}
	}
	return parsedLimit, parsedOffset, true
}

func (s *Server) adminGetUsers(writer http.ResponseWriter, ctx context.Context, params map[string]any) {
	limit, offset, paginated := parseOptionalPagination(params)
	query := `SELECT name,email,status,join_date,online_time_ms,last_login,avatar_filename FROM users ORDER BY id`
	var args []any
	if paginated {
		query += ` LIMIT ? OFFSET ?`
		args = []any{limit, offset}
	}
	rows, err := s.readDB().QueryContext(ctx, query, args...)
	if err != nil {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "读取用户数据失败"})
		return
	}
	defer rows.Close()
	type adminUserResp struct {
		Name       string `json:"name"`
		Email      string `json:"email"`
		Status     string `json:"status"`
		JoinDate   string `json:"joinDate"`
		OnlineTime int64  `json:"onlineTime"`
		LastLogin  any    `json:"lastLogin"`
		AvatarPath any    `json:"avatarPath"`
	}
	users := make([]adminUserResp, 0, 32)
	for rows.Next() {
		var name, email, status, joinDate string
		var onlineTime int64
		var lastLogin, avatar sql.NullString
		if err := rows.Scan(&name, &email, &status, &joinDate, &onlineTime, &lastLogin, &avatar); err != nil {
			writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "读取用户数据失败"})
			return
		}
		var avatarURL any
		if avatar.Valid {
			avatarURL = "/avatars/" + filepath.Base(avatar.String)
		}
		users = append(users, adminUserResp{
			Name:       name,
			Email:      email,
			Status:     status,
			JoinDate:   joinDate,
			OnlineTime: onlineTime,
			LastLogin:  displayLastLogin(lastLogin, s.Config.SignTimezoneOffset),
			AvatarPath: avatarURL,
		})
	}
	resp := map[string]any{"success": true, "users": users}
	if paginated {
		var total int64
		if err := s.readDB().QueryRowContext(ctx, "SELECT COUNT(*) FROM users").Scan(&total); err == nil {
			resp["total"] = total
			resp["limit"] = limit
			resp["offset"] = offset
		}
	}
	writeJSON(writer, http.StatusOK, resp)
}

func (s *Server) adminSetUserStatus(writer http.ResponseWriter, ctx context.Context, method, name string) {
	status := map[string]string{"activateUser": "active", "banUser": "banned", "unbanUser": "active"}[method]
	result, err := s.DB.ExecContext(ctx, "UPDATE users SET status=?,updated_at=? WHERE name_key=?", status, time.Now().UnixMilli(), strings.ToLower(name))
	if err != nil {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "用户状态更新失败"})
		return
	}
	count, _ := result.RowsAffected()
	if count == 0 {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "用户不存在"})
		return
	}
	if status == "banned" {
		s.sessions.DeleteUser(name)
	}
	s.invalidateLeaderboardCache()
	message := map[string]string{"activateUser": "用户已激活", "banUser": "用户已封禁", "unbanUser": "用户已解封"}[method]
	writeJSON(writer, http.StatusOK, map[string]any{"success": true, "message": message})
}

func (s *Server) adminDeleteUser(writer http.ResponseWriter, ctx context.Context, name string) {
	s.avatarUploadMu.Lock()
	defer s.avatarUploadMu.Unlock()
	var canonical string
	var avatar sql.NullString
	err := s.DB.QueryRowContext(ctx, "SELECT name, avatar_filename FROM users WHERE name_key=?", strings.ToLower(name)).Scan(&canonical, &avatar)
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "用户不存在"})
		return
	}
	if err != nil {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "删除用户失败"})
		return
	}
	if _, err := s.DB.ExecContext(ctx, "DELETE FROM users WHERE name_key=?", strings.ToLower(name)); err != nil {
		log.Printf("[ADMIN] delete user %q failed: %v", canonical, err)
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "删除用户失败"})
		return
	}
	cleanupPlayerAvatars(s.avatarDir, canonical, "", avatar.String)
	s.sessions.DeleteUser(canonical)
	s.invalidateLeaderboardCache()
	writeJSON(writer, http.StatusOK, map[string]any{"success": true, "message": "用户已删除"})
}

func (s *Server) adminUpdateEmail(writer http.ResponseWriter, ctx context.Context, name, email string) {
	trimmedEmail := strings.TrimSpace(email)
	if !emailPattern.MatchString(trimmedEmail) {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "邮箱格式不正确"})
		return
	}
	emailKey := strings.ToLower(trimmedEmail)
	var exists int
	if err := s.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM users WHERE email_key=? AND name_key<>?", emailKey, strings.ToLower(name)).Scan(&exists); err != nil {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "更新邮箱失败"})
		return
	}
	if exists > 0 {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "该邮箱已被其他用户使用"})
		return
	}
	result, err := s.DB.ExecContext(ctx, "UPDATE users SET email=?,email_key=?,updated_at=? WHERE name_key=?", trimmedEmail, emailKey, time.Now().UnixMilli(), strings.ToLower(name))
	if err != nil {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "更新邮箱失败"})
		return
	}
	count, _ := result.RowsAffected()
	if count == 0 {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "用户不存在"})
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"success": true, "message": "邮箱更新成功"})
}

func (s *Server) changePassword(writer http.ResponseWriter, request *http.Request, sessionUser, requestedUser, oldPassword, newPassword string) {
	if requestedUser == "" || !strings.EqualFold(requestedUser, sessionUser) {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "会话无效或已过期，请重新登录"})
		return
	}
	pol := s.securityPolicy(request.Context())
	if len([]byte(newPassword)) < pol.MinPasswordLength || len([]byte(newPassword)) > 72 {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": fmt.Sprintf("新密码长度必须为 %d-72 字节", pol.MinPasswordLength)})
		return
	}
	var userID int64
	var name, hash, status string
	err := s.DB.QueryRowContext(request.Context(), "SELECT id,name,password_hash,status FROM users WHERE name_key=?", strings.ToLower(sessionUser)).Scan(&userID, &name, &hash, &status)
	if errors.Is(err, sql.ErrNoRows) {
		s.sessions.DeleteUser(sessionUser)
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "用户不存在"})
		return
	}
	if err != nil {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "服务器内部错误"})
		return
	}
	if status != "active" {
		s.sessions.DeleteUser(name)
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "会话无效或已过期，请重新登录"})
		return
	}
	if bcryptCompare(oldPassword, hash) != nil {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "原密码错误"})
		return
	}
	newHash, err := bcryptHash(newPassword)
	if err != nil {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "服务器内部错误"})
		return
	}
	_, err = s.DB.ExecContext(request.Context(), "UPDATE users SET password_hash=?,updated_at=? WHERE id=?", newHash, time.Now().UnixMilli(), userID)
	if err != nil {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "服务器内部错误"})
		return
	}
	s.sessions.DeleteUser(name)
	writeJSON(writer, http.StatusOK, map[string]any{"success": true, "message": "密码修改成功"})
}

type shopItemPayload struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	ItemID      string  `json:"itemId"`
	Points      any     `json:"points"`
	Stock       any     `json:"stock"`
	Amount      any     `json:"amount"`
	Image       string  `json:"image"`
	Description string  `json:"description"`
	ServerID    *string `json:"serverId"`
}

func normalizeOptionalServerScope(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "*" || strings.EqualFold(trimmed, "all") {
		return "", nil
	}
	return store.ValidateServerID(trimmed)
}

func decodeBody(request *http.Request, limit int64, target any) error {
	body, err := io.ReadAll(http.MaxBytesReader(nil, request.Body, limit))
	if err != nil {
		return err
	}
	if len(body) == 0 {
		return errors.New("请求体为空")
	}
	return json.Unmarshal(body, target)
}

func (s *Server) adminAddShopItem(writer http.ResponseWriter, request *http.Request) {
	var item shopItemPayload
	if err := decodeBody(request, s.Config.BodyLimitBytes, &item); err != nil {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "添加商品失败"})
		return
	}
	points, ok := parseNonnegative(item.Points)
	if item.Name == "" || item.ItemID == "" || !ok {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "参数不完整或积分(points)不合法"})
		return
	}
	amount := positiveOrDefault(item.Amount, 1)
	stock, err := optionalNonnegative(item.Stock)
	if err != nil {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "库存(stock)不合法"})
		return
	}
	image, validImage := normalizeShopImageForWrite(item.Image)
	if !validImage {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": errInvalidShopImageReference.Error()})
		return
	}
	serverID := ""
	if item.ServerID != nil {
		var srvErr error
		serverID, srvErr = normalizeOptionalServerScope(*item.ServerID)
		if srvErr != nil {
			writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": srvErr.Error()})
			return
		}
	}
	created, total, err := s.shop.AddItem(request.Context(), shop.AddItemInput{
		Name:        item.Name,
		ItemID:      item.ItemID,
		Amount:      amount,
		Points:      points,
		Stock:       stock,
		Image:       image,
		Description: item.Description,
		ServerID:    serverID,
	})
	if err != nil {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "添加商品失败"})
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"success": true, "message": "商品添加成功", "item": created, "total": total})
}

func (s *Server) adminUpdateShopItem(writer http.ResponseWriter, request *http.Request) {
	var item shopItemPayload
	if err := decodeBody(request, s.Config.BodyLimitBytes, &item); err != nil {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "更新商品失败"})
		return
	}
	if item.ID == "" {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "缺少商品ID"})
		return
	}
	points, ok := parseNonnegative(item.Points)
	if !ok {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "积分(points)不合法"})
		return
	}
	stock, err := optionalNonnegative(item.Stock)
	if err != nil {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "库存(stock)不合法"})
		return
	}
	amount := positiveOrDefault(item.Amount, 1)
	var serverIDPtr *string
	if item.ServerID != nil {
		normalized, srvErr := normalizeOptionalServerScope(*item.ServerID)
		if srvErr != nil {
			writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": srvErr.Error()})
			return
		}
		serverIDPtr = &normalized
	}
	updated, err := s.shop.UpdateItem(request.Context(), shop.UpdateItemInput{
		ID:          item.ID,
		Name:        item.Name,
		ItemID:      item.ItemID,
		Amount:      amount,
		Points:      points,
		Stock:       stock,
		Image:       item.Image,
		Description: item.Description,
		ServerID:    serverIDPtr,
		ResolveImage: func(rawImage string) (string, error) {
			image, validImage := normalizeShopImageForWrite(rawImage)
			if validImage {
				return image, nil
			}
			if repaired, ok := normalizeLegacyShopImage(rawImage); ok {
				return repaired, nil
			}
			return "", errInvalidShopImageReference
		},
	})
	if errors.Is(err, shop.ErrItemNotFound) {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "商品不存在"})
		return
	}
	if errors.Is(err, errInvalidShopImageReference) {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": errInvalidShopImageReference.Error()})
		return
	}
	if err != nil {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "更新商品失败"})
		return
	}
	if updated.OldImage != "" {
		s.cleanupOrphanShopImage(request.Context(), updated.OldImage)
	}
	writeJSON(writer, http.StatusOK, map[string]any{"success": true, "message": "商品更新成功", "item": updated.Item})
}

func (s *Server) adminDeleteShopItem(writer http.ResponseWriter, ctx context.Context, id string) {
	oldImage, err := s.shop.DeleteItem(ctx, id)
	if errors.Is(err, shop.ErrItemNotFound) {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "商品不存在"})
		return
	}
	if err != nil {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "删除商品失败"})
		return
	}
	if oldImage != "" {
		s.cleanupOrphanShopImage(ctx, oldImage)
	}
	writeJSON(writer, http.StatusOK, map[string]any{"success": true, "message": "商品删除成功"})
}

func (s *Server) purchaseItem(writer http.ResponseWriter, request *http.Request, sessionUser, requestedUser, itemID string) {
	if !s.isShopEnabled(request.Context()) {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "disabled": true, "message": "管理员未启用商城"})
		return
	}
	if requestedUser == "" || !strings.EqualFold(requestedUser, sessionUser) {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "会话无效或已过期，请重新登录"})
		return
	}
	res, err := s.shop.PurchaseItem(request.Context(), sessionUser, itemID)
	if errors.Is(err, shop.ErrUserSessionInvalid) {
		s.sessions.DeleteUser(sessionUser)
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "会话无效或已过期，请重新登录"})
		return
	}
	if errors.Is(err, shop.ErrItemNotFound) {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "商品不存在"})
		return
	}
	if errors.Is(err, shop.ErrOutOfStock) {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "商品已售罄"})
		return
	}
	if errors.Is(err, shop.ErrInsufficientPoints) {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "积分不足"})
		return
	}
	if err != nil {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "兑换失败"})
		return
	}
	s.invalidateLeaderboardCache()
	writeJSON(writer, http.StatusOK, map[string]any{"success": true, "coupon": res.CouponCode, "item": res.Item, "message": "兑换成功！有效期3天，请尽快使用"})
}

type couponItemPayload struct {
	ItemID string `json:"itemId"`
	Amount int64  `json:"amount"`
}

type couponPayload struct {
	Type             string              `json:"type"`
	Items            []couponItemPayload `json:"items"`
	ExpiresAt        string              `json:"expiresAt"`
	DesignatedPlayer string              `json:"designatedPlayer"`
	OneTimeUse       any                 `json:"oneTimeUse"`
	ServerID         string              `json:"serverId"`
}

func (s *Server) adminGenerateCoupon(writer http.ResponseWriter, request *http.Request) {
	var payload couponPayload
	if err := decodeBody(request, s.Config.BodyLimitBytes, &payload); err != nil {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "生成兑换码失败"})
		return
	}
	expiry, err := time.Parse(time.RFC3339, payload.ExpiresAt)
	if err != nil {
		expiry, err = time.Parse(time.RFC3339Nano, payload.ExpiresAt)
	}
	if err != nil {
		var couponDate time.Time
		couponDate, err = time.Parse("2006-01-02", payload.ExpiresAt)
		if err == nil {
			location := time.FixedZone("configured", s.Config.SignTimezoneOffset*60*60)
			expiry = time.Date(couponDate.Year(), couponDate.Month(), couponDate.Day(), 23, 59, 59, int(time.Second-time.Nanosecond), location)
		}
	}
	if err != nil {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "expiresAt 不合法"})
		return
	}
	if payload.Type != "item" && payload.Type != "bundle" {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "兑换码类型不合法"})
		return
	}
	if len(payload.Items) == 0 || (payload.Type == "item" && len(payload.Items) != 1) {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "兑换码物品列表不合法"})
		return
	}
	rewards := make([]shop.CouponReward, 0, len(payload.Items))
	for _, item := range payload.Items {
		if strings.TrimSpace(item.ItemID) == "" || item.Amount < 1 || item.Amount > int64(s.Config.MaxCouponItemAmount) {
			writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "兑换码物品数量或物品ID不合法"})
			return
		}
		rewards = append(rewards, shop.CouponReward{ItemID: strings.TrimSpace(item.ItemID), Amount: item.Amount})
	}
	serverID, err := normalizeOptionalServerScope(payload.ServerID)
	if err != nil {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": err.Error()})
		return
	}
	oneTime := payload.OneTimeUse == true || payload.OneTimeUse == "true"
	code, err := s.shop.GenerateCoupon(request.Context(), shop.GenerateCouponInput{
		Type:             payload.Type,
		Items:            rewards,
		ExpiresAt:        expiry,
		DesignatedPlayer: payload.DesignatedPlayer,
		OneTimeUse:       oneTime,
		ServerID:         serverID,
	})
	if err != nil {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "生成兑换码失败"})
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"success": true, "couponCode": code, "serverId": serverID, "message": "兑换码生成成功"})
}

func (s *Server) adminGetCoupons(writer http.ResponseWriter, ctx context.Context, params map[string]any) {
	limit, offset, paginated := parseOptionalPagination(params)
	res, err := s.shop.ListCoupons(ctx, limit, offset, paginated)
	if err != nil {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "获取兑换码失败"})
		return
	}
	writer.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate, proxy-revalidate")
	writer.Header().Set("Pragma", "no-cache")
	writer.Header().Set("Expires", "0")
	resp := map[string]any{"success": true, "coupons": res.Coupons}
	if res.Paginated && res.HasTotal {
		resp["total"] = res.Total
		resp["limit"] = res.Limit
		resp["offset"] = res.Offset
	}
	writeJSON(writer, http.StatusOK, resp)
}

func (s *Server) adminDeleteCoupon(writer http.ResponseWriter, ctx context.Context, code string) {
	err := s.shop.DeleteCoupon(ctx, code)
	if errors.Is(err, shop.ErrCouponNotFound) {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "兑换码不存在"})
		return
	}
	if err != nil {
		writeJSON(writer, http.StatusOK, map[string]any{"success": false, "message": "删除兑换码失败"})
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"success": true, "message": "兑换码删除成功"})
}

func parseNonnegative(value any) (int64, bool) {
	text := strings.TrimSpace(paramString(value))
	if text == "" {
		return 0, false
	}
	parsed, err := strconv.ParseInt(text, 10, 64)
	return parsed, err == nil && parsed >= 0
}

func optionalNonnegative(value any) (*int64, error) {
	if value == nil || strings.TrimSpace(paramString(value)) == "" {
		return nil, nil
	}
	parsed, ok := parseNonnegative(value)
	if !ok {
		return nil, errors.New("数值不合法")
	}
	return &parsed, nil
}

func positiveOrDefault(value any, fallback int64) int64 {
	parsed, err := strconv.ParseInt(strings.TrimSpace(paramString(value)), 10, 64)
	if err != nil || parsed <= 0 {
		return fallback
	}
	return parsed
}

func nullableText(value string) any {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return nil
	}
	return trimmed
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func bcryptCompare(password, encoded string) error {
	return bcrypt.CompareHashAndPassword([]byte(encoded), []byte(password))
}

func bcryptHash(password string) (string, error) {
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	return string(hash), err
}

// 此处使用薄函数便于把密码算法与业务 handler 分开测试。
func totpCounter(now time.Time) uint64 { return uint64(now.Unix() / 30) }

var _ = totpCounter

func calculateTOTP(secret []byte, counter uint64) string {
	var message [8]byte
	binary.BigEndian.PutUint64(message[:], counter)
	mac := hmac.New(sha1.New, secret)
	_, _ = mac.Write(message[:])
	sum := mac.Sum(nil)
	index := sum[len(sum)-1] & 0x0f
	value := (uint32(sum[index])&0x7f)<<24 | uint32(sum[index+1])<<16 | uint32(sum[index+2])<<8 | uint32(sum[index+3])
	return fmt.Sprintf("%06d", value%1_000_000)
}

var _ = calculateTOTP
