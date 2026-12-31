package shop

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// DefaultItemsCacheTTL 控制商品列表 JSON 缓存的有效期。
	DefaultItemsCacheTTL = 15 * time.Second
	// DefaultPurchaseCouponTTL 控制商城购买后生成的兑换码有效期。
	DefaultPurchaseCouponTTL = 72 * time.Hour
)

var (
	ErrServiceNotInitialized = errors.New("shop service 未初始化")
	ErrItemNotFound          = errors.New("商品不存在")
	ErrCouponNotFound        = errors.New("兑换码不存在")
	ErrUserSessionInvalid    = errors.New("会话无效或已过期，请重新登录")
	ErrOutOfStock            = errors.New("商品已售罄")
	ErrInsufficientPoints    = errors.New("积分不足")
)

// Item 描述商城商品记录。
type Item struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	ItemID      string  `json:"itemId"`
	Amount      int64   `json:"amount"`
	Points      int64   `json:"points"`
	Stock       *int64  `json:"stock"`
	Image       string  `json:"image"`
	Description string  `json:"description"`
	ServerID    string  `json:"serverId"`
	CreatedAt   string  `json:"createdAt"`
	UpdatedAt   *string `json:"updatedAt,omitempty"`
}

// AddItemInput 描述创建商品的输入参数。
type AddItemInput struct {
	Name        string
	ItemID      string
	Amount      int64
	Points      int64
	Stock       *int64
	Image       string
	Description string
	ServerID    string
}

// UpdateItemInput 描述更新商品的输入参数。
type UpdateItemInput struct {
	ID           string
	Name         string
	ItemID       string
	Amount       int64
	Points       int64
	Stock        *int64
	Image        string
	Description  string
	ServerID     *string
	ResolveImage func(rawImage string) (string, error)
}

// UpdateItemResult 返回更新后的商品以及被替换的旧图片路径。
type UpdateItemResult struct {
	Item     Item
	OldImage string
}

// PurchaseResult 返回单事务购买的结果。
type PurchaseResult struct {
	CouponCode   string
	Item         Item
	StockChanged bool
}

// CouponReward 描述兑换码内包含的单个游戏物品奖励。
type CouponReward struct {
	ItemID string `json:"itemId"`
	Amount int64  `json:"amount"`
}

// GenerateCouponInput 描述管理员生成兑换码的输入参数。
type GenerateCouponInput struct {
	Type             string
	Items            []CouponReward
	ExpiresAt        time.Time
	DesignatedPlayer string
	OneTimeUse       bool
	ServerID         string
}

// CouponSummary 描述管理员查询到的兑换码记录。
type CouponSummary struct {
	Code             string         `json:"code"`
	Type             string         `json:"type"`
	Items            []CouponReward `json:"items"`
	DesignatedPlayer any            `json:"designatedPlayer"`
	ExpiresAt        string         `json:"expiresAt"`
	OneTimeUse       bool           `json:"oneTimeUse"`
	ServerID         string         `json:"serverId"`
	CreatedAt        string         `json:"createdAt"`
	Used             bool           `json:"used"`
	UsedBy           []string       `json:"usedBy"`
}

// ListCouponsResult 描述分页或全量兑换码查询结果。
type ListCouponsResult struct {
	Coupons   []CouponSummary
	Total     int64
	HasTotal  bool
	Limit     int64
	Offset    int64
	Paginated bool
}

// RedeemResult 描述兑换码核销的幂等结果。
type RedeemResult struct {
	Accepted   bool           `json:"accepted"`
	Message    string         `json:"message"`
	Items      []CouponReward `json:"items"`
	HTTPStatus int            `json:"-"`
}

type redeemSnapshot struct {
	Accepted bool           `json:"accepted"`
	Message  string         `json:"message"`
	Items    []CouponReward `json:"items"`
}

// Service 封装商城商品、购买事务、商品列表缓存与兑换码核销用例。
type Service struct {
	db            *sql.DB
	readDB        *sql.DB
	nowMu         sync.RWMutex
	nowFn         func() time.Time
	itemsCacheTTL time.Duration

	cacheMu        sync.RWMutex
	cacheGen       uint64
	cacheItemsJSON []byte
	cacheExpiresAt time.Time
	itemSeq        atomic.Int64
}

// NewService 创建商城与兑换码领域服务。
func NewService(db, readDB *sql.DB) *Service {
	return &Service{
		db:            db,
		readDB:        readDB,
		nowFn:         time.Now,
		itemsCacheTTL: DefaultItemsCacheTTL,
	}
}

// SetNowFunc 允许测试注入可控时钟（并发安全）。
func (s *Service) SetNowFunc(fn func() time.Time) {
	if s == nil {
		return
	}
	s.nowMu.Lock()
	if fn == nil {
		s.nowFn = time.Now
	} else {
		s.nowFn = fn
	}
	s.nowMu.Unlock()
}

func (s *Service) now() time.Time {
	if s == nil {
		return time.Now()
	}
	s.nowMu.RLock()
	fn := s.nowFn
	s.nowMu.RUnlock()
	if fn != nil {
		return fn()
	}
	return time.Now()
}

func (s *Service) reader() *sql.DB {
	if s.readDB != nil {
		return s.readDB
	}
	return s.db
}

func (s *Service) cacheTTL() time.Duration {
	if s != nil && s.itemsCacheTTL > 0 {
		return s.itemsCacheTTL
	}
	return DefaultItemsCacheTTL
}

// InvalidateItemsCache 主动失效商品列表缓存。
func (s *Service) InvalidateItemsCache() {
	if s == nil {
		return
	}
	s.cacheMu.Lock()
	s.cacheGen++
	s.cacheItemsJSON = nil
	s.cacheExpiresAt = time.Time{}
	s.cacheMu.Unlock()
}

// PruneExpiredCache 清理已过期的商品列表缓存，并返回清理条目数。
func (s *Service) PruneExpiredCache(now time.Time) int {
	if s == nil {
		return 0
	}
	removed := 0
	s.cacheMu.Lock()
	if len(s.cacheItemsJSON) > 0 && !s.cacheExpiresAt.After(now) {
		s.cacheItemsJSON = nil
		s.cacheExpiresAt = time.Time{}
		removed = 1
	}
	s.cacheMu.Unlock()
	return removed
}

// ListItemsJSON 返回序列化后的商品列表 JSON，并在有效期内复用模块内缓存。
func (s *Service) ListItemsJSON(ctx context.Context) (json.RawMessage, error) {
	if s == nil || s.db == nil {
		return nil, ErrServiceNotInitialized
	}
	now := s.now()
	s.cacheMu.RLock()
	if len(s.cacheItemsJSON) > 0 && now.Before(s.cacheExpiresAt) {
		cached := s.cacheItemsJSON
		s.cacheMu.RUnlock()
		return json.RawMessage(cached), nil
	}
	gen := s.cacheGen
	s.cacheMu.RUnlock()

	rows, err := s.reader().QueryContext(ctx, `
		SELECT id,name,item_id,amount,points,stock,image,description,COALESCE(server_id,''),created_at,updated_at
		FROM shop_items ORDER BY rowid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := make([]map[string]any, 0)
	for rows.Next() {
		var id, name, itemID, image, description, serverID, createdAt string
		var amount, points int64
		var stock sql.NullInt64
		var updatedAt sql.NullString
		if err := rows.Scan(&id, &name, &itemID, &amount, &points, &stock, &image, &description, &serverID, &createdAt, &updatedAt); err != nil {
			return nil, err
		}
		var stockValue any
		if stock.Valid {
			stockValue = stock.Int64
		}
		item := map[string]any{
			"id": id, "name": name, "itemId": itemID, "amount": amount,
			"points": points, "stock": stockValue, "image": image,
			"description": description, "serverId": serverID, "createdAt": createdAt,
		}
		if updatedAt.Valid {
			item["updatedAt"] = updatedAt.String
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(items)
	if err != nil {
		return nil, err
	}
	s.cacheMu.Lock()
	if s.cacheGen == gen {
		s.cacheItemsJSON = encoded
		s.cacheExpiresAt = s.now().Add(s.cacheTTL())
	}
	s.cacheMu.Unlock()
	return json.RawMessage(encoded), nil
}

// AddItem 新增商城商品并失效商品缓存。
func (s *Service) AddItem(ctx context.Context, input AddItemInput) (Item, int, error) {
	if s == nil || s.db == nil {
		return Item{}, 0, ErrServiceNotInitialized
	}
	id := s.NextItemID()
	createdAt := s.now().UTC().Format(time.RFC3339Nano)
	description := strings.TrimSpace(input.Description)
	if description == "" {
		description = "暂无描述"
	}
	var stockValue any
	if input.Stock != nil {
		stockValue = *input.Stock
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO shop_items(id,name,item_id,amount,points,stock,image,description,server_id,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,NULL)`,
		id, input.Name, input.ItemID, input.Amount, input.Points, stockValue, input.Image, description, input.ServerID, createdAt); err != nil {
		return Item{}, 0, err
	}
	s.InvalidateItemsCache()
	var total int
	_ = s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM shop_items").Scan(&total)
	return Item{
		ID:          id,
		Name:        input.Name,
		ItemID:      input.ItemID,
		Amount:      input.Amount,
		Points:      input.Points,
		Stock:       cloneInt64Ptr(input.Stock),
		Image:       input.Image,
		Description: description,
		ServerID:    input.ServerID,
		CreatedAt:   createdAt,
	}, total, nil
}

// UpdateItem 更新商品信息并失效商品缓存，返回被替换的旧图片路径供调用方清理。
func (s *Service) UpdateItem(ctx context.Context, input UpdateItemInput) (UpdateItemResult, error) {
	if s == nil || s.db == nil {
		return UpdateItemResult{}, ErrServiceNotInitialized
	}
	var curName, curItemID, curImage, curDesc, curServerID, createdAt string
	var curAmount, curPoints int64
	var curStock sql.NullInt64
	err := s.db.QueryRowContext(ctx,
		"SELECT name,item_id,amount,points,stock,image,description,COALESCE(server_id,''),created_at FROM shop_items WHERE id=?",
		input.ID).Scan(&curName, &curItemID, &curAmount, &curPoints, &curStock, &curImage, &curDesc, &curServerID, &createdAt)
	if errors.Is(err, sql.ErrNoRows) {
		return UpdateItemResult{}, ErrItemNotFound
	}
	if err != nil {
		return UpdateItemResult{}, err
	}
	name := input.Name
	if name == "" {
		name = curName
	}
	itemID := input.ItemID
	if itemID == "" {
		itemID = curItemID
	}
	rawImage := input.Image
	if rawImage == "" {
		rawImage = curImage
	}
	image := rawImage
	if input.ResolveImage != nil {
		resolved, resolveErr := input.ResolveImage(rawImage)
		if resolveErr != nil {
			return UpdateItemResult{}, resolveErr
		}
		image = resolved
	}
	description := input.Description
	if description == "" {
		description = curDesc
	}
	serverID := curServerID
	if input.ServerID != nil {
		serverID = *input.ServerID
	}
	var stockValue any
	if input.Stock != nil {
		stockValue = *input.Stock
	}
	updatedAt := s.now().UTC().Format(time.RFC3339Nano)
	if _, err := s.db.ExecContext(ctx,
		`UPDATE shop_items SET name=?,item_id=?,amount=?,points=?,stock=?,image=?,description=?,server_id=?,updated_at=? WHERE id=?`,
		name, itemID, input.Amount, input.Points, stockValue, image, description, serverID, updatedAt, input.ID); err != nil {
		return UpdateItemResult{}, err
	}
	s.InvalidateItemsCache()
	oldImage := ""
	if curImage != "" && curImage != image {
		oldImage = curImage
	}
	return UpdateItemResult{
		Item: Item{
			ID:          input.ID,
			Name:        name,
			ItemID:      itemID,
			Amount:      input.Amount,
			Points:      input.Points,
			Stock:       cloneInt64Ptr(input.Stock),
			Image:       image,
			Description: description,
			ServerID:    serverID,
			CreatedAt:   createdAt,
			UpdatedAt:   &updatedAt,
		},
		OldImage: oldImage,
	}, nil
}

// DeleteItem 删除商品并返回旧图片路径供调用方清理。
func (s *Service) DeleteItem(ctx context.Context, id string) (string, error) {
	if s == nil || s.db == nil {
		return "", ErrServiceNotInitialized
	}
	var oldImage string
	_ = s.db.QueryRowContext(ctx, "SELECT COALESCE(image,'') FROM shop_items WHERE id=?", id).Scan(&oldImage)
	result, err := s.db.ExecContext(ctx, "DELETE FROM shop_items WHERE id=?", id)
	if err != nil {
		return "", err
	}
	count, _ := result.RowsAffected()
	if count == 0 {
		return "", ErrItemNotFound
	}
	s.InvalidateItemsCache()
	return oldImage, nil
}

// PurchaseItem 在单个 SQLite 事务内原子完成积分扣减、库存扣减和兑换码签发。
func (s *Service) PurchaseItem(ctx context.Context, username, itemID string) (PurchaseResult, error) {
	if s == nil || s.db == nil {
		return PurchaseResult{}, ErrServiceNotInitialized
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return PurchaseResult{}, err
	}
	defer tx.Rollback()

	var userID int64
	var canonicalUser string
	var points int64
	var status string
	if err := tx.QueryRowContext(ctx, `SELECT u.id,u.name,u.status,COALESCE(a.points,0)
		FROM users u LEFT JOIN sign_accounts a ON a.user_id=u.id WHERE u.name_key=?`,
		strings.ToLower(strings.TrimSpace(username))).Scan(&userID, &canonicalUser, &status, &points); err != nil || status != "active" {
		return PurchaseResult{}, ErrUserSessionInvalid
	}

	var name, gameItem string
	var amount, cost int64
	var stock sql.NullInt64
	var image, description, itemServerID, createdAt string
	err = tx.QueryRowContext(ctx,
		"SELECT name,item_id,amount,points,stock,image,description,COALESCE(server_id,''),created_at FROM shop_items WHERE id=?",
		itemID).Scan(&name, &gameItem, &amount, &cost, &stock, &image, &description, &itemServerID, &createdAt)
	if errors.Is(err, sql.ErrNoRows) {
		return PurchaseResult{}, ErrItemNotFound
	}
	if err != nil {
		return PurchaseResult{}, err
	}
	if stock.Valid && stock.Int64 <= 0 {
		return PurchaseResult{}, ErrOutOfStock
	}
	if points < cost {
		return PurchaseResult{}, ErrInsufficientPoints
	}

	code, err := NewCouponCode()
	if err != nil {
		return PurchaseResult{}, err
	}
	now := s.now()
	if cost > 0 {
		var currentPoints int64
		if err := tx.QueryRowContext(ctx, "SELECT points FROM sign_accounts WHERE user_id=?", userID).Scan(&currentPoints); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return PurchaseResult{}, ErrInsufficientPoints
			}
			return PurchaseResult{}, err
		}
		if currentPoints < cost {
			return PurchaseResult{}, ErrInsufficientPoints
		}
		pointsResult, err := tx.ExecContext(ctx,
			"UPDATE sign_accounts SET points=points-?,updated_at=? WHERE user_id=? AND points>=?",
			cost, now.UnixMilli(), userID, cost)
		if err != nil {
			return PurchaseResult{}, err
		}
		if affected, _ := pointsResult.RowsAffected(); affected == 0 {
			return PurchaseResult{}, ErrInsufficientPoints
		}
	}
	if stock.Valid {
		stockResult, err := tx.ExecContext(ctx, "UPDATE shop_items SET stock=stock-1 WHERE id=? AND stock>0", itemID)
		if err != nil {
			return PurchaseResult{}, err
		}
		if affected, _ := stockResult.RowsAffected(); affected == 0 {
			return PurchaseResult{}, ErrOutOfStock
		}
	}

	expiresAt := now.Add(DefaultPurchaseCouponTTL).UTC().Format(time.RFC3339Nano)
	_, err = tx.ExecContext(ctx, `INSERT INTO coupons(code,type,designated_player,expires_at,one_time_use,used,server_id,created_at,updated_at)
		VALUES(?,'item',?,?,1,0,?,?,?)`,
		code, canonicalUser, expiresAt, itemServerID, now.UTC().Format(time.RFC3339Nano), now.UnixMilli())
	if err == nil {
		_, err = tx.ExecContext(ctx,
			"INSERT INTO coupon_items(coupon_code,position,item_id,amount) VALUES(?,0,?,?)",
			code, gameItem, amount)
	}
	if err != nil {
		return PurchaseResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return PurchaseResult{}, err
	}

	var remainingStock *int64
	stockChanged := false
	if stock.Valid {
		next := stock.Int64 - 1
		remainingStock = &next
		stockChanged = true
		s.InvalidateItemsCache()
	}
	return PurchaseResult{
		CouponCode: code,
		Item: Item{
			ID:          itemID,
			Name:        name,
			ItemID:      gameItem,
			Amount:      amount,
			Points:      cost,
			Stock:       remainingStock,
			Image:       image,
			Description: description,
			ServerID:    itemServerID,
			CreatedAt:   createdAt,
		},
		StockChanged: stockChanged,
	}, nil
}

// GenerateCoupon 在单个事务内创建兑换码及其物品明细。
func (s *Service) GenerateCoupon(ctx context.Context, input GenerateCouponInput) (string, error) {
	if s == nil || s.db == nil {
		return "", ErrServiceNotInitialized
	}
	code, err := NewCouponCode()
	if err != nil {
		return "", err
	}
	now := s.now()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()

	_, err = tx.ExecContext(ctx, `INSERT INTO coupons(code,type,designated_player,expires_at,one_time_use,used,server_id,created_at,updated_at)
		VALUES(?,?,?,?,?,0,?,?,?)`,
		code, input.Type, nullableText(input.DesignatedPlayer), input.ExpiresAt.UTC().Format(time.RFC3339Nano),
		boolInt(input.OneTimeUse), input.ServerID, now.UTC().Format(time.RFC3339Nano), now.UnixMilli())
	for index, item := range input.Items {
		if err != nil {
			break
		}
		_, err = tx.ExecContext(ctx,
			"INSERT INTO coupon_items(coupon_code,position,item_id,amount) VALUES(?,?,?,?)",
			code, index, strings.TrimSpace(item.ItemID), item.Amount)
	}
	if err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return code, nil
}

// ListCoupons 查询兑换码列表并按批次加载关联明细与核销记录。
func (s *Service) ListCoupons(ctx context.Context, limit, offset int64, paginated bool) (ListCouponsResult, error) {
	if s == nil || s.db == nil {
		return ListCouponsResult{}, ErrServiceNotInitialized
	}
	query := `SELECT code,type,designated_player,expires_at,one_time_use,used,COALESCE(server_id,''),created_at FROM coupons ORDER BY rowid`
	var args []any
	if paginated {
		query += ` LIMIT ? OFFSET ?`
		args = []any{limit, offset}
	}
	rows, err := s.reader().QueryContext(ctx, query, args...)
	if err != nil {
		return ListCouponsResult{}, err
	}
	defer rows.Close()

	type couponRow struct {
		code, kind, expires, serverID, created string
		designated                             sql.NullString
		oneTime, used                          int
	}
	var storedCoupons []couponRow
	for rows.Next() {
		var coupon couponRow
		if err := rows.Scan(&coupon.code, &coupon.kind, &coupon.designated, &coupon.expires, &coupon.oneTime, &coupon.used, &coupon.serverID, &coupon.created); err != nil {
			return ListCouponsResult{}, err
		}
		storedCoupons = append(storedCoupons, coupon)
	}
	if err := rows.Err(); err != nil {
		return ListCouponsResult{}, err
	}
	if err := rows.Close(); err != nil {
		return ListCouponsResult{}, err
	}

	itemsByCode := make(map[string][]CouponReward, len(storedCoupons))
	usagesByCode := make(map[string][]string, len(storedCoupons))
	if len(storedCoupons) > 0 {
		const inBatchSize = 200
		for start := 0; start < len(storedCoupons); start += inBatchSize {
			end := start + inBatchSize
			if end > len(storedCoupons) {
				end = len(storedCoupons)
			}
			chunk := storedCoupons[start:end]
			placeholders := strings.Repeat("?,", len(chunk))
			placeholders = placeholders[:len(placeholders)-1]
			codeArgs := make([]any, len(chunk))
			for i, c := range chunk {
				codeArgs[i] = c.code
			}

			itemRows, itemErr := s.reader().QueryContext(ctx,
				"SELECT coupon_code,item_id,amount FROM coupon_items WHERE coupon_code IN ("+placeholders+") ORDER BY coupon_code,position",
				codeArgs...)
			if itemErr != nil {
				return ListCouponsResult{}, itemErr
			}
			for itemRows.Next() {
				var couponCode, itemID string
				var amount int64
				if scanErr := itemRows.Scan(&couponCode, &itemID, &amount); scanErr != nil {
					itemRows.Close()
					return ListCouponsResult{}, scanErr
				}
				key := strings.ToUpper(couponCode)
				itemsByCode[key] = append(itemsByCode[key], CouponReward{ItemID: itemID, Amount: amount})
			}
			if rowsErr := itemRows.Err(); rowsErr != nil {
				itemRows.Close()
				return ListCouponsResult{}, rowsErr
			}
			itemRows.Close()

			usageRows, usageErr := s.reader().QueryContext(ctx,
				"SELECT coupon_code,username FROM coupon_usages WHERE coupon_code IN ("+placeholders+") ORDER BY coupon_code,used_at",
				codeArgs...)
			if usageErr != nil {
				return ListCouponsResult{}, usageErr
			}
			for usageRows.Next() {
				var couponCode, username string
				if scanErr := usageRows.Scan(&couponCode, &username); scanErr != nil {
					usageRows.Close()
					return ListCouponsResult{}, scanErr
				}
				key := strings.ToUpper(couponCode)
				usagesByCode[key] = append(usagesByCode[key], username)
			}
			if rowsErr := usageRows.Err(); rowsErr != nil {
				usageRows.Close()
				return ListCouponsResult{}, rowsErr
			}
			usageRows.Close()
		}
	}

	coupons := make([]CouponSummary, 0, len(storedCoupons))
	for _, coupon := range storedCoupons {
		key := strings.ToUpper(coupon.code)
		items := itemsByCode[key]
		if items == nil {
			items = make([]CouponReward, 0)
		}
		usedBy := usagesByCode[key]
		if usedBy == nil {
			usedBy = make([]string, 0)
		}
		var designated any
		if coupon.designated.Valid {
			designated = coupon.designated.String
		}
		coupons = append(coupons, CouponSummary{
			Code:             coupon.code,
			Type:             coupon.kind,
			Items:            items,
			DesignatedPlayer: designated,
			ExpiresAt:        coupon.expires,
			OneTimeUse:       coupon.oneTime == 1,
			ServerID:         coupon.serverID,
			CreatedAt:        coupon.created,
			Used:             coupon.used == 1,
			UsedBy:           usedBy,
		})
	}

	res := ListCouponsResult{
		Coupons:   coupons,
		Limit:     limit,
		Offset:    offset,
		Paginated: paginated,
	}
	if paginated {
		var total int64
		if err := s.reader().QueryRowContext(ctx, "SELECT COUNT(*) FROM coupons").Scan(&total); err == nil {
			res.Total = total
			res.HasTotal = true
		}
	}
	return res, nil
}

// DeleteCoupon 删除指定兑换码。
func (s *Service) DeleteCoupon(ctx context.Context, code string) error {
	if s == nil || s.db == nil {
		return ErrServiceNotInitialized
	}
	result, err := s.db.ExecContext(ctx, "DELETE FROM coupons WHERE code=? COLLATE NOCASE", strings.ToUpper(code))
	if err != nil {
		return err
	}
	count, _ := result.RowsAffected()
	if count == 0 {
		return ErrCouponNotFound
	}
	return nil
}

// RedeemCoupon 以单事务幂等核销兑换码，统一服务插件与任何其他核销入口。
func (s *Service) RedeemCoupon(ctx context.Context, serverID, username, code, requestID string) (RedeemResult, error) {
	return s.RedeemCouponAt(ctx, serverID, username, code, requestID, s.now())
}

// RedeemCouponAt 使用调用方显式提供的时刻执行单事务幂等核销，避免多入口并发改写共享时钟字段。
func (s *Service) RedeemCouponAt(ctx context.Context, serverID, username, code, requestID string, now time.Time) (RedeemResult, error) {
	if s == nil || s.db == nil {
		return RedeemResult{}, ErrServiceNotInitialized
	}
	if now.IsZero() {
		now = s.now()
	}
	serverID = strings.TrimSpace(serverID)
	username = strings.TrimSpace(username)
	code = strings.ToUpper(strings.TrimSpace(code))
	requestID = strings.TrimSpace(requestID)
	if serverID == "" || username == "" || code == "" || requestID == "" {
		return RedeemResult{}, errors.New("兑换参数不完整")
	}

	payloadHash := couponPayloadHash(username, code)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return RedeemResult{}, err
	}
	defer tx.Rollback()

	var storedHash, storedResponse string
	var storedStatus int
	err = tx.QueryRowContext(ctx, `
		SELECT payload_hash, status_code, response_json
		FROM plugin_coupon_requests WHERE server_id = ? AND request_id = ?`,
		serverID, requestID).Scan(&storedHash, &storedStatus, &storedResponse)
	if err == nil {
		if storedHash != payloadHash {
			return RedeemResult{Accepted: false, Message: "request_id_conflict", HTTPStatus: 409}, nil
		}
		var snapshot redeemSnapshot
		if err := json.Unmarshal([]byte(storedResponse), &snapshot); err != nil {
			return RedeemResult{}, fmt.Errorf("读取兑换幂等响应失败: %w", err)
		}
		if err := tx.Commit(); err != nil {
			return RedeemResult{}, err
		}
		return RedeemResult{
			Accepted:   snapshot.Accepted,
			Message:    snapshot.Message,
			Items:      snapshot.Items,
			HTTPStatus: storedStatus,
		}, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return RedeemResult{}, err
	}

	result, err := s.consumeCouponTx(ctx, tx, serverID, username, code, now)
	if err != nil {
		return RedeemResult{}, err
	}
	result.HTTPStatus = 200
	snapshot := redeemSnapshot{Accepted: result.Accepted, Message: result.Message, Items: result.Items}
	responseJSON, err := json.Marshal(snapshot)
	if err != nil {
		return RedeemResult{}, err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO plugin_coupon_requests(server_id,request_id,payload_hash,status_code,response_json,created_at)
		VALUES(?,?,?,?,?,?)`,
		serverID, requestID, payloadHash, result.HTTPStatus, string(responseJSON), now.UnixMilli()); err != nil {
		return RedeemResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return RedeemResult{}, err
	}
	return result, nil
}

func (s *Service) consumeCouponTx(ctx context.Context, tx *sql.Tx, serverID, username, code string, now time.Time) (RedeemResult, error) {
	var designatedPlayer sql.NullString
	var expiresAt, couponServerID string
	var oneTimeUse, used bool
	err := tx.QueryRowContext(ctx, `
		SELECT designated_player, expires_at, one_time_use, used, COALESCE(server_id, '')
		FROM coupons WHERE code = ? LIMIT 1`, code).
		Scan(&designatedPlayer, &expiresAt, &oneTimeUse, &used, &couponServerID)
	if errors.Is(err, sql.ErrNoRows) {
		return redeemDenied("兑换码无效"), nil
	}
	if err != nil {
		return RedeemResult{}, err
	}
	couponServerID = strings.TrimSpace(couponServerID)
	if couponServerID != "" && couponServerID != "*" && !strings.EqualFold(couponServerID, serverID) {
		return redeemDenied("该兑换码仅限服务器 " + couponServerID + " 使用"), nil
	}
	parsedExpiry, err := time.Parse(time.RFC3339Nano, expiresAt)
	if err != nil {
		return RedeemResult{}, fmt.Errorf("兑换码过期时间损坏: %w", err)
	}
	if !parsedExpiry.After(now) {
		return redeemDenied("兑换码已过期"), nil
	}
	if designatedPlayer.Valid && !strings.EqualFold(strings.TrimSpace(designatedPlayer.String), username) {
		return redeemDenied("该兑换码不属于您"), nil
	}
	if oneTimeUse && used {
		return redeemDenied("兑换码已被使用"), nil
	}
	usernameKey := strings.ToLower(username)
	var existingUsage int
	err = tx.QueryRowContext(ctx,
		"SELECT 1 FROM coupon_usages WHERE coupon_code = ? AND username_key = ? LIMIT 1",
		code, usernameKey).Scan(&existingUsage)
	if err == nil {
		return redeemDenied("您已使用过该兑换码"), nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return RedeemResult{}, err
	}

	rows, err := tx.QueryContext(ctx,
		"SELECT item_id, amount FROM coupon_items WHERE coupon_code = ? ORDER BY position", code)
	if err != nil {
		return RedeemResult{}, err
	}
	items := make([]CouponReward, 0)
	for rows.Next() {
		var item CouponReward
		if err := rows.Scan(&item.ItemID, &item.Amount); err != nil {
			rows.Close()
			return RedeemResult{}, err
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return RedeemResult{}, err
	}
	if err := rows.Close(); err != nil {
		return RedeemResult{}, err
	}
	if len(items) == 0 {
		return redeemDenied("兑换码没有可发放物品"), nil
	}
	if oneTimeUse {
		result, err := tx.ExecContext(ctx, "UPDATE coupons SET used = 1 WHERE code = ? AND used = 0", code)
		if err != nil {
			return RedeemResult{}, err
		}
		if affected, err := result.RowsAffected(); err != nil {
			return RedeemResult{}, err
		} else if affected == 0 {
			return redeemDenied("兑换码已被使用"), nil
		}
	}
	if _, err := tx.ExecContext(ctx,
		"INSERT INTO coupon_usages(coupon_code,username_key,username,used_at) VALUES(?,?,?,?)",
		code, usernameKey, username, now.UnixMilli()); err != nil {
		return RedeemResult{}, err
	}
	return RedeemResult{Accepted: true, Message: "兑换成功", Items: items}, nil
}

// NextItemID 生成单调递增的商品 ID。
func (s *Service) NextItemID() string {
	now := s.now().UnixMilli()
	for {
		prev := s.itemSeq.Load()
		next := now
		if next <= prev {
			next = prev + 1
		}
		if s.itemSeq.CompareAndSwap(prev, next) {
			return strconv.FormatInt(next, 10)
		}
	}
}

// NewCouponCode 生成 10 位大写十六进制随机兑换码。
func NewCouponCode() (string, error) {
	buf := make([]byte, 5)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return strings.ToUpper(hex.EncodeToString(buf)), nil
}

func redeemDenied(message string) RedeemResult {
	return RedeemResult{Accepted: false, Message: message, Items: []CouponReward{}}
}

// RepairLegacyImages 启动时在单事务内批量修复仍保留旧外链的商品图片路径，并在提交后失效商品缓存。
func (s *Service) RepairLegacyImages(ctx context.Context, normalize func(string) (string, bool)) error {
	if s == nil || s.db == nil {
		return ErrServiceNotInitialized
	}
	if normalize == nil {
		return nil
	}
	var tableExists int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='shop_items'").Scan(&tableExists); err != nil {
		return err
	}
	if tableExists == 0 {
		return nil
	}
	rows, err := s.db.QueryContext(ctx, "SELECT id,image FROM shop_items")
	if err != nil {
		return err
	}
	type repair struct{ id, image string }
	var repairs []repair
	for rows.Next() {
		var item repair
		if err := rows.Scan(&item.id, &item.image); err != nil {
			rows.Close()
			return err
		}
		if normalized, ok := normalize(item.image); ok && normalized != item.image {
			repairs = append(repairs, repair{id: item.id, image: normalized})
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if len(repairs) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, item := range repairs {
		if _, err := tx.ExecContext(ctx, "UPDATE shop_items SET image=? WHERE id=?", item.image, item.id); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.InvalidateItemsCache()
	return nil
}

func couponPayloadHash(username, code string) string {
	canonical := strings.ToLower(strings.TrimSpace(username)) + "\x00" + strings.ToUpper(strings.TrimSpace(code))
	hash := sha256.Sum256([]byte(canonical))
	return hex.EncodeToString(hash[:])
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

func cloneInt64Ptr(v *int64) *int64 {
	if v == nil {
		return nil
	}
	c := *v
	return &c
}
