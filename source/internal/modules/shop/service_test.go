package shop_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"gbcserver/source/internal/modules/shop"
	"gbcserver/source/internal/store"
)

func openTestShopDB(t *testing.T) (*sql.DB, *sql.DB) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "shop.db")
	db, err := store.OpenReadWrite(dbPath)
	if err != nil {
		t.Fatalf("打开测试数据库失败: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := store.Migrate(context.Background(), db); err != nil {
		t.Fatalf("初始化 Schema 失败: %v", err)
	}
	readDB, err := store.OpenReadOnly(dbPath)
	if err != nil {
		t.Fatalf("打开只读连接失败: %v", err)
	}
	t.Cleanup(func() { _ = readDB.Close() })
	return db, readDB
}

func seedActivePlayer(t *testing.T, db *sql.DB, username string, points int64) int64 {
	t.Helper()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := db.Exec(`
		INSERT INTO users(name,name_key,password_hash,email,email_key,status,uuid,join_date,online_time_ms,created_at,updated_at)
		VALUES(?,?, 'hash', ?, ?, 'active', ?, ?, 0, ?, ?)`,
		username, username, username+"@example.com", username+"@example.com", "uuid-"+username, now, time.Now().UnixMilli(), time.Now().UnixMilli())
	if err != nil {
		t.Fatalf("插入测试用户失败: %v", err)
	}
	userID, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
		INSERT INTO sign_accounts(user_id,points,total_days,consecutive_days,updated_at)
		VALUES(?,?,1,1,?)`, userID, points, time.Now().UnixMilli()); err != nil {
		t.Fatalf("插入测试积分失败: %v", err)
	}
	return userID
}

func TestPurchaseItemAtomicAndStockConcurrency(t *testing.T) {
	db, readDB := openTestShopDB(t)
	svc := shop.NewService(db, readDB)
	ctx := context.Background()

	u1 := seedActivePlayer(t, db, "alice", 100)
	u2 := seedActivePlayer(t, db, "bob", 100)
	u3 := seedActivePlayer(t, db, "charlie", 100)
	u4 := seedActivePlayer(t, db, "dave", 100)
	_ = u1

	stock := int64(1)
	created, total, err := svc.AddItem(ctx, shop.AddItemInput{
		Name:     "限量钻石",
		ItemID:   "minecraft:diamond",
		Amount:   3,
		Points:   60,
		Stock:    &stock,
		ServerID: "srv-a",
	})
	if err != nil || total != 1 {
		t.Fatalf("新增商品失败: err=%v total=%d", err, total)
	}

	players := []string{"alice", "bob", "charlie", "dave"}
	var wg sync.WaitGroup
	var mu sync.Mutex
	successCount := 0
	outOfStockCount := 0
	var winnerCode string

	for _, name := range players {
		wg.Add(1)
		go func(player string) {
			defer wg.Done()
			res, buyErr := svc.PurchaseItem(ctx, player, created.ID)
			mu.Lock()
			defer mu.Unlock()
			if buyErr == nil {
				successCount++
				winnerCode = res.CouponCode
			} else if errors.Is(buyErr, shop.ErrOutOfStock) {
				outOfStockCount++
			} else {
				t.Errorf("玩家 %s 并发购买返回非预期错误: %v", player, buyErr)
			}
		}(name)
	}
	wg.Wait()

	if successCount != 1 || outOfStockCount != 3 || winnerCode == "" {
		t.Fatalf("并发限量抢购不变量被破坏: success=%d outOfStock=%d code=%q", successCount, outOfStockCount, winnerCode)
	}

	// 验证剩余库存严格为 0，且仅赢家被扣减 60 积分，其余玩家积分未变动。
	var remainStock int64
	if err := db.QueryRow("SELECT stock FROM shop_items WHERE id=?", created.ID).Scan(&remainStock); err != nil {
		t.Fatal(err)
	}
	if remainStock != 0 {
		t.Fatalf("剩余库存应为 0，实际=%d", remainStock)
	}
	var totalPoints int64
	if err := db.QueryRow("SELECT SUM(points) FROM sign_accounts WHERE user_id IN (?,?,?,?)", u1, u2, u3, u4).Scan(&totalPoints); err != nil {
		t.Fatal(err)
	}
	if totalPoints != 400-60 {
		t.Fatalf("四人总积分应严格为 340，实际=%d", totalPoints)
	}
}

func TestRedeemCouponIdempotencyAndServerIsolation(t *testing.T) {
	db, readDB := openTestShopDB(t)
	svc := shop.NewService(db, readDB)
	ctx := context.Background()

	fixedNow := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	svc.SetNowFunc(func() time.Time { return fixedNow })

	code, err := svc.GenerateCoupon(ctx, shop.GenerateCouponInput{
		Type:             "bundle",
		Items:            []shop.CouponReward{{ItemID: "minecraft:diamond", Amount: 2}, {ItemID: "minecraft:emerald", Amount: 5}},
		ExpiresAt:        fixedNow.Add(24 * time.Hour),
		DesignatedPlayer: "Steve",
		OneTimeUse:       true,
		ServerID:         "srv-a",
	})
	if err != nil {
		t.Fatalf("生成兑换码失败: %v", err)
	}

	// 1. 跨服隔离：srv-b 不能核销绑定到 srv-a 的兑换码。
	crossSrv, err := svc.RedeemCoupon(ctx, "srv-b", "Steve", code, "req-cross-1")
	if err != nil {
		t.Fatalf("跨服核销返回错误: %v", err)
	}
	if crossSrv.Accepted || crossSrv.HTTPStatus != 200 {
		t.Fatalf("跨服核销应被业务拒绝: %+v", crossSrv)
	}

	// 2. 正确服务器首次核销成功。
	first, err := svc.RedeemCoupon(ctx, "srv-a", "Steve", code, "req-ok-1")
	if err != nil {
		t.Fatalf("首次核销失败: %v", err)
	}
	if !first.Accepted || len(first.Items) != 2 || first.HTTPStatus != 200 {
		t.Fatalf("首次核销结果异常: %+v", first)
	}

	// 3. 同一 requestId + 相同 payload 幂等重放应返回同样成功快照。
	replay, err := svc.RedeemCoupon(ctx, "srv-a", "steve", code, "req-ok-1")
	if err != nil {
		t.Fatalf("幂等重放失败: %v", err)
	}
	if !replay.Accepted || len(replay.Items) != 2 || replay.HTTPStatus != 200 {
		t.Fatalf("幂等重放应返回原成功结果: %+v", replay)
	}

	// 4. 同一 requestId 篡改 payload 必须返回 409 conflict。
	conflict, err := svc.RedeemCoupon(ctx, "srv-a", "Alex", code, "req-ok-1")
	if err != nil {
		t.Fatalf("冲突校验返回错误: %v", err)
	}
	if conflict.Accepted || conflict.HTTPStatus != 409 || conflict.Message != "request_id_conflict" {
		t.Fatalf("同 requestId 不同 payload 应返回 409 conflict，实际=%+v", conflict)
	}

	// 5. 新 requestId 再次消费一次性兑换码必须被拒绝。
	secondUse, err := svc.RedeemCoupon(ctx, "srv-a", "Steve", code, "req-ok-2")
	if err != nil {
		t.Fatalf("二次消费校验失败: %v", err)
	}
	if secondUse.Accepted {
		t.Fatalf("一次性兑换码不应允许二次消费: %+v", secondUse)
	}
}

func TestShopItemsCacheInvalidationAndExpiry(t *testing.T) {
	db, readDB := openTestShopDB(t)
	svc := shop.NewService(db, readDB)
	ctx := context.Background()

	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	svc.SetNowFunc(func() time.Time { return now })

	if _, _, err := svc.AddItem(ctx, shop.AddItemInput{
		Name:   "苹果",
		ItemID: "minecraft:apple",
		Amount: 1,
		Points: 5,
	}); err != nil {
		t.Fatal(err)
	}

	raw1, err := svc.ListItemsJSON(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var list1 []map[string]any
	if err := json.Unmarshal(raw1, &list1); err != nil || len(list1) != 1 {
		t.Fatalf("首次查询商品列表异常: %s", string(raw1))
	}

	// 过期前 Prune 不应清除缓存；过期后应清除 1 条缓存。
	if removed := svc.PruneExpiredCache(now.Add(5 * time.Second)); removed != 0 {
		t.Fatalf("未过期缓存不应被清理，实际 removed=%d", removed)
	}
	if removed := svc.PruneExpiredCache(now.Add(shop.DefaultItemsCacheTTL + time.Second)); removed != 1 {
		t.Fatalf("已过期缓存应清理 1 条，实际 removed=%d", removed)
	}

	// 再次填充后新增商品应立即失效缓存。
	if _, err := svc.ListItemsJSON(ctx); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.AddItem(ctx, shop.AddItemInput{
		Name:   "金苹果",
		ItemID: "minecraft:golden_apple",
		Amount: 1,
		Points: 20,
	}); err != nil {
		t.Fatal(err)
	}
	raw2, err := svc.ListItemsJSON(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var list2 []map[string]any
	if err := json.Unmarshal(raw2, &list2); err != nil || len(list2) != 2 {
		t.Fatalf("新增商品后缓存应立即失效并返回 2 条记录，实际=%s", string(raw2))
	}
}

func TestRedeemCouponAtConcurrentDoesNotMutateClock(t *testing.T) {
	db, readDB := openTestShopDB(t)
	svc := shop.NewService(db, readDB)
	ctx := context.Background()

	baseNow := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	svc.SetNowFunc(func() time.Time { return baseNow })

	code, err := svc.GenerateCoupon(ctx, shop.GenerateCouponInput{
		Type:       "item",
		Items:      []shop.CouponReward{{ItemID: "minecraft:diamond", Amount: 1}},
		ExpiresAt:  baseNow.Add(1 * time.Hour),
		OneTimeUse: false,
		ServerID:   "srv-a",
	})
	if err != nil {
		t.Fatalf("生成兑换码失败: %v", err)
	}

	// 并发执行：一批调用以显式过期时间 RedeemCouponAt，另一批并发读写 SetNowFunc 与 RedeemCoupon，
	// 确保无数据竞争且显式时间戳不会篡改共享 shop.Service 的默认时钟。
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func(idx int) {
			defer wg.Done()
			player := "Steve-" + string(rune('a'+idx))
			expiredRes, redeemErr := svc.RedeemCouponAt(ctx, "srv-a", player, code, "req-exp-"+string(rune('a'+idx)), baseNow.Add(2*time.Hour))
			if redeemErr != nil {
				t.Errorf("RedeemCouponAt 过期校验失败: %v", redeemErr)
				return
			}
			if expiredRes.Accepted {
				t.Errorf("超出过期时间的 RedeemCouponAt 不应成功: %+v", expiredRes)
			}
		}(i)
		go func(idx int) {
			defer wg.Done()
			player := "Alex-" + string(rune('a'+idx))
			svc.SetNowFunc(func() time.Time { return baseNow.Add(10 * time.Minute) })
			okRes, redeemErr := svc.RedeemCoupon(ctx, "srv-a", player, code, "req-ok-"+string(rune('a'+idx)))
			if redeemErr != nil {
				t.Errorf("并发 RedeemCoupon 失败: %v", redeemErr)
				return
			}
			if !okRes.Accepted {
				t.Errorf("有效期内的并发 RedeemCoupon 应成功: %+v", okRes)
			}
		}(i)
	}
	wg.Wait()
}

func TestShopRepairLegacyImagesAtomicallyAndInvalidatesCache(t *testing.T) {
	db, readDB := openTestShopDB(t)
	svc := shop.NewService(db, readDB)
	ctx := context.Background()

	if _, err := db.ExecContext(ctx, `
		INSERT INTO shop_items(id,name,item_id,amount,points,stock,image,description,server_id,created_at)
		VALUES('legacy-1','旧图商品','minecraft:diamond',1,10,5,'https://old.example/items/a.png','desc','default','2026-01-01'),
		      ('ok-1','正常商品','minecraft:iron_ingot',1,5,5,'/items/b.png','desc','default','2026-01-01')`); err != nil {
		t.Fatal(err)
	}
	// 先预热缓存
	if _, err := svc.ListItemsJSON(ctx); err != nil {
		t.Fatal(err)
	}
	if err := svc.RepairLegacyImages(ctx, func(raw string) (string, bool) {
		if raw == "https://old.example/items/a.png" {
			return "/items/a.png", true
		}
		return raw, true
	}); err != nil {
		t.Fatalf("RepairLegacyImages 失败: %v", err)
	}
	raw, err := svc.ListItemsJSON(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var items []shop.Item
	if err := json.Unmarshal(raw, &items); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, it := range items {
		got[it.ID] = it.Image
	}
	if got["legacy-1"] != "/items/a.png" || got["ok-1"] != "/items/b.png" {
		t.Fatalf("修复后的商品图片不符合预期: %+v", got)
	}
}
