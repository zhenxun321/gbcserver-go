package app_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"gbcserver/source/internal/app"
	"gbcserver/source/internal/plugin"
)

func TestCoordinatorOrderRollbackAndIdempotency(t *testing.T) {
	var events []string
	coord := app.NewCoordinator(
		app.Worker{
			Name:  "cleanup",
			Start: func(context.Context) error { events = append(events, "start:cleanup"); return nil },
			Stop:  func(context.Context) error { events = append(events, "stop:cleanup"); return nil },
		},
		app.Worker{
			Name:  "status",
			Start: func(context.Context) error { events = append(events, "start:status"); return nil },
			Stop:  func(context.Context) error { events = append(events, "stop:status"); return nil },
		},
	)

	ctx := context.Background()
	if err := coord.Start(ctx); err != nil {
		t.Fatalf("启动失败: %v", err)
	}
	// 重复 Start 应幂等忽略。
	if err := coord.Start(ctx); err != nil {
		t.Fatalf("重复启动不应报错: %v", err)
	}
	if !coord.Running() {
		t.Fatal("启动后 Running 应为 true")
	}
	if err := coord.Stop(ctx); err != nil {
		t.Fatalf("停止失败: %v", err)
	}
	if coord.Running() {
		t.Fatal("停止后 Running 应为 false")
	}

	want := []string{"start:cleanup", "start:status", "stop:status", "stop:cleanup"}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("启停顺序不符: got=%v want=%v", events, want)
	}

	// 启动失败时应逆序回滚已启动 Worker。
	var rollback []string
	boom := errors.New("boom")
	failing := app.NewCoordinator(
		app.Worker{
			Name:  "w1",
			Start: func(context.Context) error { rollback = append(rollback, "start:w1"); return nil },
			Stop:  func(context.Context) error { rollback = append(rollback, "stop:w1"); return nil },
		},
		app.Worker{
			Name:  "w2",
			Start: func(context.Context) error { return boom },
		},
	)
	if err := failing.Start(ctx); !errors.Is(err, boom) {
		t.Fatalf("应返回启动错误 boom，实际=%v", err)
	}
	if !reflect.DeepEqual(rollback, []string{"start:w1", "stop:w1"}) {
		t.Fatalf("失败回滚顺序异常: %v", rollback)
	}
}

func TestRuntimeBridgeConcurrencySafeCallbacks(t *testing.T) {
	bridge := app.NewRuntimeBridge(plugin.NewNodeTracker(), nil)
	bridge.SetStatuses([]plugin.EndpointStatus{{Key: "whitelist", Name: "白名单", Ready: true}})
	if got := bridge.Statuses(); len(got) != 1 || got[0].Key != "whitelist" || !got[0].Ready {
		t.Fatalf("Statuses 返回异常: %+v", got)
	}

	alertSeen := false
	bridge.SetAlertHandler(func(_ context.Context, ev plugin.AlertEvent) {
		alertSeen = ev.Event == "down" && ev.Endpoint.Key == "whitelist"
	})
	bridge.DispatchAlert(context.Background(), plugin.AlertEvent{
		Event:    "down",
		Endpoint: plugin.EndpointStatus{Key: "whitelist"},
	})
	if !alertSeen {
		t.Fatal("DispatchAlert 未触发已注册回调")
	}

	bridge.SetUnlockAdminHandler(func() int { return 3 })
	if unlocked := bridge.UnlockAdmin(); unlocked != 3 {
		t.Fatalf("UnlockAdmin 返回值异常: got=%d want=3", unlocked)
	}
}
