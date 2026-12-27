package account_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"gbcserver/source/internal/modules/account"
	"gbcserver/source/internal/store"
	"golang.org/x/crypto/bcrypt"
)

func openTestAccountDB(t *testing.T) (*sql.DB, *sql.DB) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "account.db")
	db, err := store.OpenReadWrite(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := store.Migrate(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	readDB, err := store.OpenReadOnly(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = readDB.Close() })
	return db, readDB
}

func TestSessionStoreEvictionAndPrune(t *testing.T) {
	st := account.NewSessionStore()
	now := time.Now()
	st.PutWithLimit("s1", "Alice", now.Add(10*time.Minute), 2)
	st.PutWithLimit("s2", "Alice", now.Add(20*time.Minute), 2)
	st.PutWithLimit("s3", "Alice", now.Add(30*time.Minute), 2)

	if _, ok := st.Get("s1"); ok {
		t.Fatal("超出单用户会话上限 2 时应淘汰最早的 s1")
	}
	if user, ok := st.Get("s3"); !ok || user != "Alice" {
		t.Fatalf("最新会话 s3 应有效: user=%q ok=%v", user, ok)
	}
	st.Put("expired", "Bob", now.Add(-time.Second))
	if removed := st.Prune(now); removed != 1 {
		t.Fatalf("Prune 应清理 1 条过期会话，实际=%d", removed)
	}
	st.DeleteUser("alice")
	if st.Len() != 0 {
		t.Fatalf("DeleteUser 后会话应清零，实际=%d", st.Len())
	}
}

func TestAccountLoginLogoutAndMultiServerProfile(t *testing.T) {
	db, readDB := openTestAccountDB(t)
	svc := account.NewService(db, readDB, account.Options{
		WebSessionTTL:       time.Hour,
		TimezoneOffsetHours: 8,
		DefaultServerID:     "survival",
	})
	ctx := context.Background()

	hash, err := bcrypt.GenerateFromPassword([]byte("Secret123!"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	nowMs := time.Now().UnixMilli()
	res, err := db.Exec(`
		INSERT INTO users(name,name_key,password_hash,email,email_key,status,uuid,join_date,online_time_ms,created_at,updated_at)
		VALUES('Steve','steve',?,'steve@example.com','steve@example.com','active','uuid-steve','2026-12-27',3600000,?,?)`,
		string(hash), nowMs, nowMs)
	if err != nil {
		t.Fatal(err)
	}
	userID, _ := res.LastInsertId()

	// 错误密码与不存在用户校验。
	if _, err := svc.Login(ctx, "nonexistent", "x", account.LoginOptions{HideUserEnumeration: true}); !errors.Is(err, account.ErrUserNotFound) {
		t.Fatalf("不存在用户应返回 ErrUserNotFound，实际=%v", err)
	}
	if _, err := svc.Login(ctx, "Steve", "wrong", account.LoginOptions{}); !errors.Is(err, account.ErrInvalidPassword) {
		t.Fatalf("错误密码应返回 ErrInvalidPassword，实际=%v", err)
	}

	// 正常登录并验证会话签发。
	loginRes, err := svc.Login(ctx, "steve", "Secret123!", account.LoginOptions{MaxSessionsPerUser: 3})
	if err != nil || loginRes.SessionID == "" || loginRes.Username != "Steve" {
		t.Fatalf("正常登录失败: res=%+v err=%v", loginRes, err)
	}

	// 写入多服在线租约并验证 Profile 聚合状态。
	_, _ = db.Exec(`INSERT INTO servers(server_id,name,enabled,created_at,updated_at) VALUES('survival','生存服',1,?,?),('creative','创造服',1,?,?) ON CONFLICT(server_id) DO NOTHING`, nowMs, nowMs, nowMs, nowMs)
	_, err = db.Exec(`INSERT INTO plugin_online_sessions(user_id,server_id,authorized_until,lease_expires_at,updated_at) VALUES(?,?,?,?,?)`,
		userID, "survival", nowMs+60000, nowMs+60000, nowMs)
	if err != nil {
		t.Fatal(err)
	}
	profile, err := svc.Profile(ctx, "Steve")
	if err != nil {
		t.Fatalf("读取 Profile 失败: %v", err)
	}
	if profile.ServerStatus != "online" || profile.ServerStatuses["survival"] != "online" {
		t.Fatalf("多服在线状态聚合异常: %+v", profile)
	}

	// 注销会话后应失效。
	svc.Logout(loginRes.SessionID)
	if _, ok := svc.Sessions().Get(loginRes.SessionID); ok {
		t.Fatal("Logout 后会话应已删除")
	}
}

func TestVerifiedRegistrationAndPasswordRecoveryPersistence(t *testing.T) {
	db, readDB := openTestAccountDB(t)
	svc := account.NewService(db, readDB, account.Options{TimezoneOffsetHours: 8})
	ctx := context.Background()

	oldHash, err := bcrypt.GenerateFromPassword([]byte("OldSecret123!"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.RegisterVerified(ctx, "NewPlayer", "offline-uuid", string(oldHash), "player@example.test", "2026-12-27"); err != nil {
		t.Fatalf("register verified account failed: %v", err)
	}
	target, err := svc.FindRecoveryTarget(ctx, "newplayer")
	if err != nil || target.UserID <= 0 || target.Username != "NewPlayer" || target.Email != "player@example.test" {
		t.Fatalf("find recovery target mismatch: target=%+v err=%v", target, err)
	}

	newHash, err := bcrypt.GenerateFromPassword([]byte("NewSecret123!"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	updated, err := svc.ResetPassword(ctx, target.UserID, target.Username, "wrong@example.test", string(newHash))
	if err != nil || updated {
		t.Fatalf("reset with mismatched email must not update account: updated=%v err=%v", updated, err)
	}
	updated, err = svc.ResetPassword(ctx, target.UserID, target.Username, target.Email, string(newHash))
	if err != nil || !updated {
		t.Fatalf("valid password reset failed: updated=%v err=%v", updated, err)
	}
	var storedHash string
	if err := db.QueryRowContext(ctx, "SELECT password_hash FROM users WHERE id=?", target.UserID).Scan(&storedHash); err != nil {
		t.Fatal(err)
	}
	if err := bcrypt.CompareHashAndPassword([]byte(storedHash), []byte("NewSecret123!")); err != nil {
		t.Fatal("new password hash was not stored")
	}
}

func TestAdministratorAccountMutations(t *testing.T) {
	db, readDB := openTestAccountDB(t)
	svc := account.NewService(db, readDB, account.Options{})
	ctx := context.Background()
	now := time.Now().UnixMilli()
	for _, user := range []struct {
		name, nameKey, email, emailKey, avatar string
	}{
		{name: "Alice", nameKey: "alice", email: "alice@example.test", emailKey: "alice@example.test", avatar: "alice.png"},
		{name: "Bob", nameKey: "bob", email: "bob@example.test", emailKey: "bob@example.test"},
	} {
		if _, err := db.ExecContext(ctx, `INSERT INTO users(name,name_key,uuid,password_hash,email,email_key,status,join_date,avatar_filename,created_at,updated_at)
			VALUES(?,?,?,?,?,?,'active','2026-12-27',?,?,?)`, user.name, user.nameKey, "uuid-"+user.nameKey, "hash", user.email, user.emailKey, user.avatar, now, now); err != nil {
			t.Fatal(err)
		}
	}

	updated, err := svc.SetUserStatus(ctx, "ALICE", "banned")
	if err != nil || !updated {
		t.Fatalf("ban account failed: updated=%v err=%v", updated, err)
	}
	updated, err = svc.SetUserStatus(ctx, "missing", "active")
	if err != nil || updated {
		t.Fatalf("missing account status should report not found: updated=%v err=%v", updated, err)
	}

	if err := svc.UpdateEmail(ctx, "Alice", " bob@example.test "); !errors.Is(err, account.ErrEmailAlreadyInUse) {
		t.Fatalf("duplicate email should be rejected: %v", err)
	}
	if err := svc.UpdateEmail(ctx, "Alice", " new@example.test "); err != nil {
		t.Fatalf("update email failed: %v", err)
	}
	if err := svc.UpdateEmail(ctx, "missing", "newer@example.test"); !errors.Is(err, account.ErrUserNotFound) {
		t.Fatalf("missing account email update should report not found: %v", err)
	}

	deleted, found, err := svc.DeleteUser(ctx, "alice")
	if err != nil || !found || deleted.Username != "Alice" || deleted.AvatarFilename != "alice.png" {
		t.Fatalf("delete account result mismatch: deleted=%+v found=%v err=%v", deleted, found, err)
	}
	if _, found, err := svc.DeleteUser(ctx, "alice"); err != nil || found {
		t.Fatalf("second delete should report missing account: found=%v err=%v", found, err)
	}
}

func TestCreateActiveUserAndChangePassword(t *testing.T) {
	db, readDB := openTestAccountDB(t)
	svc := account.NewService(db, readDB, account.Options{})
	ctx := context.Background()

	initialHash, err := bcrypt.GenerateFromPassword([]byte("InitialSecret123!"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.CreateActiveUser(ctx, "ActiveUser", "active-uuid", string(initialHash), "active@example.test", "2026-12-27"); err != nil {
		t.Fatalf("create active user failed: %v", err)
	}
	if err := svc.CreateActiveUser(ctx, "ActiveUser", "another-uuid", string(initialHash), "other@example.test", "2026-12-27"); !errors.Is(err, account.ErrAccountAlreadyExists) {
		t.Fatalf("duplicate account should be rejected: %v", err)
	}
	var pointsAccountCount int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sign_accounts a JOIN users u ON u.id=a.user_id WHERE u.name_key='activeuser'`).Scan(&pointsAccountCount); err != nil {
		t.Fatal(err)
	}
	if pointsAccountCount != 1 {
		t.Fatalf("active account should have exactly one points account, got %d", pointsAccountCount)
	}
	if _, err := db.ExecContext(ctx, `CREATE TRIGGER reject_points_account BEFORE INSERT ON sign_accounts WHEN NEW.user_id <> 0 BEGIN SELECT RAISE(ABORT, 'forced points write failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err := svc.CreateActiveUser(ctx, "BrokenUser", "broken-uuid", string(initialHash), "broken@example.test", "2026-12-27"); !errors.Is(err, account.ErrPointsAccountCreate) {
		t.Fatalf("points account failure should be reported: %v", err)
	}
	var rolledBackUsers int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM users WHERE name_key='brokenuser'").Scan(&rolledBackUsers); err != nil {
		t.Fatal(err)
	}
	if rolledBackUsers != 0 {
		t.Fatalf("account insert should roll back after points failure, got %d rows", rolledBackUsers)
	}

	if _, err := svc.ChangePassword(ctx, "ActiveUser", "wrong", "NextSecret123!"); !errors.Is(err, account.ErrInvalidPassword) {
		t.Fatalf("wrong current password should be rejected: %v", err)
	}
	if _, err := svc.ChangePassword(ctx, "ActiveUser", "InitialSecret123!", "NextSecret123!"); err != nil {
		t.Fatalf("change password failed: %v", err)
	}
	if _, err := svc.Login(ctx, "ActiveUser", "NextSecret123!", account.LoginOptions{}); err != nil {
		t.Fatalf("new password should authenticate: %v", err)
	}
}
