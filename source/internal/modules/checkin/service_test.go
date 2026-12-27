package checkin_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"gbcserver/source/internal/modules/checkin"
	"gbcserver/source/internal/store"
)

func openTestCheckinDB(t *testing.T) (*sql.DB, *sql.DB) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "checkin.db")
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

func seedUser(t *testing.T, db *sql.DB, name, status string) int64 {
	t.Helper()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := db.Exec(`
		INSERT INTO users(name,name_key,password_hash,email,email_key,status,uuid,join_date,online_time_ms,created_at,updated_at)
		VALUES(?,?, 'hash', ?, ?, ?, ?, ?, 0, ?, ?)`,
		name, name, name+"@example.com", name+"@example.com", status, "uuid-"+name, now, time.Now().UnixMilli(), time.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

func TestCheckinIdempotencyStreakCapAndLeaderboardCache(t *testing.T) {
	db, readDB := openTestCheckinDB(t)
	svc := checkin.NewService(db, readDB, 8)
	ctx := context.Background()

	seedUser(t, db, "alice", "active")
	seedUser(t, db, "banned", "banned")

	// 1. 封禁用户不可签到。
	if _, err := svc.SignIn(ctx, "banned"); !errors.Is(err, checkin.ErrUserInactive) {
		t.Fatalf("封禁用户应返回 ErrUserInactive，实际=%v", err)
	}

	// 2. 预热排行榜缓存。
	if _, err := svc.LeaderboardJSON(ctx); err != nil {
		t.Fatal(err)
	}
	if svc.LeaderboardCacheLen() != 1 {
		t.Fatalf("排行榜缓存应为 1，实际=%d", svc.LeaderboardCacheLen())
	}

	// 3. 连续 8 天签到验证奖励递增并在第 7 天封顶（15,20,25,30,35,40,45,45）。
	expected := []int64{15, 20, 25, 30, 35, 40, 45, 45}
	day0 := time.Date(2026, 12, 1, 2, 0, 0, 0, time.UTC) // UTC+8 = 10:00
	var total int64
	for i, wantAward := range expected {
		now := day0.Add(time.Duration(i) * 24 * time.Hour)
		svc.SetNowFunc(func() time.Time { return now })
		res, err := svc.SignIn(ctx, "alice")
		if err != nil {
			t.Fatalf("第 %d 天签到失败: %v", i+1, err)
		}
		if res.AlreadySigned || res.PointsAwarded != wantAward {
			t.Fatalf("第 %d 天奖励不匹配: got=%+v wantAward=%d", i+1, res, wantAward)
		}
		total += wantAward
		if res.TotalPoints != total {
			t.Fatalf("累计积分不匹配: got=%d want=%d", res.TotalPoints, total)
		}
		// 同一天重复签到应幂等拒绝且不加分。
		dup, err := svc.SignIn(ctx, "alice")
		if err != nil || !dup.AlreadySigned || dup.TotalPoints != total {
			t.Fatalf("同日重复签到应返回 AlreadySigned=true 且积分不变: dup=%+v err=%v", dup, err)
		}
	}

	// 4. 签到后排行榜缓存已失效，重新拉取应反映最新总积分。
	if svc.LeaderboardCacheLen() != 0 {
		t.Fatalf("签到后应清空排行榜缓存，实际=%d", svc.LeaderboardCacheLen())
	}
	raw, err := svc.LeaderboardJSON(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var resp struct {
		Success bool `json:"success"`
		Players []struct {
			Name   string `json:"name"`
			Points int64  `json:"points"`
		} `json:"players"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil || !resp.Success || len(resp.Players) != 1 || resp.Players[0].Points != total {
		t.Fatalf("排行榜最新积分不一致: %s", string(raw))
	}

	// 5. 缓存过期清理测试。
	if removed := svc.PruneExpiredCache(day0.Add(10 * 24 * time.Hour)); removed != 1 {
		t.Fatalf("应清理 1 条过期排行榜缓存，实际=%d", removed)
	}
}
