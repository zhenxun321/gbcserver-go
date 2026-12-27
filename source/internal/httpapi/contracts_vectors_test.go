package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gbcserver/source/internal/modules/checkin"
	"gbcserver/source/internal/modules/shop"
	"gbcserver/source/internal/plugin"
)

type protocolContractsFixture struct {
	SchemaVersion string `json:"schemaVersion"`
	Checkin       struct {
		BasePoints           int64 `json:"basePoints"`
		PerStreakDayBonus    int64 `json:"perStreakDayBonus"`
		MaxBonusStreakDays   int64 `json:"maxBonusStreakDays"`
		RepeatSameDayAllowed bool  `json:"repeatSameDayAllowed"`
		StreakRewardVectors  []struct {
			Streak         int64 `json:"streak"`
			ExpectedPoints int64 `json:"expectedPoints"`
		} `json:"streakRewardVectors"`
	} `json:"checkin"`
	CouponRedemption struct {
		Idempotency struct {
			SameRequestIdSamePayload struct {
				ExpectedStatus int  `json:"expectedStatus"`
				ExpectReplayed bool `json:"expectReplayed"`
				ExpectConflict bool `json:"expectConflict"`
			} `json:"sameRequestIdSamePayload"`
			SameRequestIdDifferentPayload struct {
				ExpectedStatus    int    `json:"expectedStatus"`
				ExpectedErrorCode string `json:"expectedErrorCode"`
				ExpectConflict    bool   `json:"expectConflict"`
			} `json:"sameRequestIdDifferentPayload"`
			OneTimeUseNewRequestId struct {
				ExpectSuccess bool `json:"expectSuccess"`
			} `json:"oneTimeUseNewRequestId"`
			CrossServerId struct {
				ExpectSuccess bool `json:"expectSuccess"`
			} `json:"crossServerId"`
		} `json:"idempotency"`
	} `json:"couponRedemption"`
	PluginProtocol struct {
		VersionHeader        string   `json:"versionHeader"`
		RequestIdHeader      string   `json:"requestIdHeader"`
		LoginAttemptIdHeader string   `json:"loginAttemptIdHeader"`
		Endpoints            []string `json:"endpoints"`
	} `json:"pluginProtocol"`
	SessionIsolation struct {
		PlayerSessionHeader  string `json:"playerSessionHeader"`
		AdminSessionHeader   string `json:"adminSessionHeader"`
		CrossSessionAccepted bool   `json:"crossSessionAccepted"`
	} `json:"sessionIsolation"`
}

func loadProtocolContracts(t *testing.T) protocolContractsFixture {
	t.Helper()
	path := filepath.Join("..", "..", "..", "contracts", "protocol_vectors.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取共享契约向量失败 (%s): %v", path, err)
	}
	var fixture protocolContractsFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("解析共享契约向量 JSON 失败: %v", err)
	}
	return fixture
}

func TestSharedProtocolContractsVectors(t *testing.T) {
	contracts := loadProtocolContracts(t)
	if contracts.SchemaVersion == "" {
		t.Fatal("contracts.schemaVersion 不能为空")
	}

	// 1. 签到连续奖励曲线契约校验
	for _, vec := range contracts.Checkin.StreakRewardVectors {
		got := checkin.CalculateReward(vec.Streak)
		if got != vec.ExpectedPoints {
			t.Fatalf("签到奖励契约偏离: streak=%d got=%d want=%d", vec.Streak, got, vec.ExpectedPoints)
		}
	}

	// 2. 插件协议头契约校验
	if contracts.PluginProtocol.VersionHeader != plugin.HeaderPluginVersion {
		t.Fatalf("插件版本头契约偏离: contracts=%q go=%q", contracts.PluginProtocol.VersionHeader, plugin.HeaderPluginVersion)
	}

	// 3. 兑换码幂等与跨服隔离契约校验
	srv, _ := testServer(t)
	ctx := context.Background()

	code, err := srv.shop.GenerateCoupon(ctx, shop.GenerateCouponInput{
		Type:             "bundle",
		Items:            []shop.CouponReward{{ItemID: "minecraft:diamond", Amount: 1}},
		ExpiresAt:        time.Now().Add(24 * time.Hour),
		DesignatedPlayer: "Steve",
		OneTimeUse:       true,
		ServerID:         "srv-a",
	})
	if err != nil {
		t.Fatalf("生成契约兑换码失败: %v", err)
	}

	// 3a. 跨服核销必须被拒绝
	crossSrv, err := srv.shop.RedeemCoupon(ctx, "srv-b", "Steve", code, "req-cross-1")
	if err != nil {
		t.Fatalf("跨服核销调用异常: %v", err)
	}
	if crossSrv.Accepted != contracts.CouponRedemption.Idempotency.CrossServerId.ExpectSuccess {
		t.Fatalf("跨服兑换契约偏离: got=%v want=%v", crossSrv.Accepted, contracts.CouponRedemption.Idempotency.CrossServerId.ExpectSuccess)
	}

	// 3b. 首次核销成功
	first, err := srv.shop.RedeemCoupon(ctx, "srv-a", "Steve", code, "req-idem-1")
	if err != nil || !first.Accepted || first.HTTPStatus != 200 {
		t.Fatalf("首次核销失败: err=%v result=%+v", err, first)
	}

	// 3c. 同 requestId + 同 payload 必须幂等重放
	replay, err := srv.shop.RedeemCoupon(ctx, "srv-a", "Steve", code, "req-idem-1")
	if err != nil {
		t.Fatalf("同 requestId 同 payload 重放失败: %v", err)
	}
	if !replay.Accepted || replay.HTTPStatus != contracts.CouponRedemption.Idempotency.SameRequestIdSamePayload.ExpectedStatus {
		t.Fatalf("重放契约偏离: got=%+v", replay)
	}

	// 3d. 同 requestId + 异 payload 必须返回 409 request_id_conflict
	conflict, err := srv.shop.RedeemCoupon(ctx, "srv-a", "Alex", code, "req-idem-1")
	if err != nil {
		t.Fatalf("同 requestId 异 payload 校验异常: %v", err)
	}
	if contracts.CouponRedemption.Idempotency.SameRequestIdDifferentPayload.ExpectConflict {
		if conflict.Accepted ||
			conflict.HTTPStatus != contracts.CouponRedemption.Idempotency.SameRequestIdDifferentPayload.ExpectedStatus ||
			conflict.Message != contracts.CouponRedemption.Idempotency.SameRequestIdDifferentPayload.ExpectedErrorCode {
			t.Fatalf("同 requestId 异 payload 契约偏离: got=%+v", conflict)
		}
	}

	// 3e. 一次性兑换码更换 requestId 二次核销必须失败
	secondUse, err := srv.shop.RedeemCoupon(ctx, "srv-a", "Steve", code, "req-idem-2")
	if err != nil {
		t.Fatalf("二次核销校验异常: %v", err)
	}
	if secondUse.Accepted != contracts.CouponRedemption.Idempotency.OneTimeUseNewRequestId.ExpectSuccess {
		t.Fatalf("一次性兑换码二次核销契约偏离: got=%+v", secondUse)
	}

	// 4. 管理员与玩家 Session 隔离契约校验
	if !contracts.SessionIsolation.CrossSessionAccepted {
		srv.sessions.Put("player-contract-session", "Steve", time.Now().Add(time.Hour))
		req := httptest.NewRequest(http.MethodPost, "/api/admin/config", nil)
		req.Header.Set(contracts.SessionIsolation.AdminSessionHeader, "player-contract-session")
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("玩家会话跨用到管理员头契约偏离: got=%d want=401", rec.Code)
		}
	}
}
