package plugin

import (
	"context"
	"errors"
	"testing"
	"time"

	"gbcserver/source/internal/store"
)

func TestTokenStoreAuthCacheAndInstantCrossInstanceRevoke(t *testing.T) {
	ctx := context.Background()
	db, err := store.OpenReadWrite(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := store.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}

	pluginTokens := NewTokenStore(db)
	adminTokens := NewTokenStore(db)

	issued, err := adminTokens.Issue(ctx, "survival-1", ScopeWhitelist, nil)
	if err != nil {
		t.Fatal(err)
	}

	// 首次鉴权命中数据库并写入缓存，第二次命中缓存
	p1, err := pluginTokens.Authenticate(ctx, issued.Secret, ScopeWhitelist)
	if err != nil || p1.ServerID != "survival-1" {
		t.Fatalf("首次鉴权失败: principal=%+v err=%v", p1, err)
	}
	p2, err := pluginTokens.Authenticate(ctx, issued.Secret, ScopeWhitelist)
	if err != nil || p2.TokenID != issued.TokenID {
		t.Fatalf("缓存鉴权失败: principal=%+v err=%v", p2, err)
	}

	// 管理员使用另一个 TokenStore 实例撤销令牌，插件侧缓存必须立即失效
	if err := adminTokens.Revoke(ctx, issued.TokenID); err != nil {
		t.Fatal(err)
	}
	if _, err := pluginTokens.Authenticate(ctx, issued.Secret, ScopeWhitelist); !errors.Is(err, ErrRevokedToken) {
		t.Fatalf("跨实例撤销后应立即返回 ErrRevokedToken，得到: %v", err)
	}
}

func TestHeartbeatBatchRenewsAndRejects(t *testing.T) {
	ctx := context.Background()
	db, err := store.OpenReadWrite(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := store.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	svc := NewSQLiteService(db)
	svc.Now = func() time.Time { return now }

	for _, u := range []struct {
		id     int64
		name   string
		status string
	}{
		{1, "Alice", "active"},
		{2, "Bob", "active"},
		{3, "BannedUser", "banned"},
	} {
		if _, err := db.ExecContext(ctx, `
			INSERT INTO users(id,name,name_key,uuid,password_hash,email,email_key,status,join_date,online_time_ms,created_at,updated_at)
			VALUES(?,?,?,?,?,?,?,?,?,0,?,?)`,
			u.id, u.name, u.name, "uuid-"+u.name, "hash", u.name+"@example.com", u.name+"@example.com", u.status, "2026-06-01", now.UnixMilli(), now.UnixMilli()); err != nil {
			t.Fatal(err)
		}
	}
	// 规范化 name_key 为小写
	if _, err := db.ExecContext(ctx, "UPDATE users SET name_key = LOWER(name), email_key = LOWER(email)"); err != nil {
		t.Fatal(err)
	}

	// 为 Alice 和 Bob 创建已确认入服的在线会话
	for _, uid := range []int64{1, 2} {
		if _, err := db.ExecContext(ctx, `
			INSERT INTO plugin_online_sessions(server_id,user_id,authorized_until,login_at,last_seen_at,lease_expires_at,updated_at)
			VALUES('srv1',?,?,?,?,?,?)`,
			uid, now.Add(time.Hour).UnixMilli(), now.UnixMilli(), now.UnixMilli(), now.Add(SessionLeaseTTL).UnixMilli(), now.UnixMilli()); err != nil {
			t.Fatal(err)
		}
	}

	// 推进 30 秒后批量心跳
	now = now.Add(30 * time.Second)
	res, err := svc.Heartbeat(ctx, "srv1", []string{"Alice", "Bob", "BannedUser", "GhostPlayer", "alice"})
	if err != nil {
		t.Fatalf("批量 Heartbeat 失败: %v", err)
	}
	if len(res.RejectedPlayers) != 2 || res.RejectedPlayers[0] != "BannedUser" || res.RejectedPlayers[1] != "GhostPlayer" {
		t.Fatalf("RejectedPlayers 不符合预期: %#v", res.RejectedPlayers)
	}

	// 验证 Alice 与 Bob 的租约都已续期到 now + SessionLeaseTTL
	expectedLease := now.Add(SessionLeaseTTL).UnixMilli()
	for _, uid := range []int64{1, 2} {
		var lease int64
		if err := db.QueryRowContext(ctx, "SELECT lease_expires_at FROM plugin_online_sessions WHERE server_id='srv1' AND user_id=?", uid).Scan(&lease); err != nil {
			t.Fatal(err)
		}
		if lease != expectedLease {
			t.Fatalf("user %d lease=%d, want %d", uid, lease, expectedLease)
		}
	}
}
