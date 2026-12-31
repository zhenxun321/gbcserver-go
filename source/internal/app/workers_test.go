package app_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"gbcserver/source/internal/app"
)

func TestCleanupWorkerIndependentLifecycleAndMaintenance(t *testing.T) {
	worker := app.NewCleanupWorker()
	var pruneCalls atomic.Int32
	var maintCalls atomic.Int32

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	opts := app.CleanupOptions{
		Interval:            15 * time.Millisecond,
		MaintenanceInterval: 25 * time.Millisecond,
		Prune: func(time.Time) int {
			pruneCalls.Add(1)
			return 1
		},
		Maintain: func(context.Context) error {
			maintCalls.Add(1)
			return nil
		},
	}
	// 幂等重复启动不应创建多个协程。
	worker.Start(ctx, opts)
	worker.Start(ctx, opts)
	if !worker.Running() {
		t.Fatal("CleanupWorker 启动后 Running() 应为 true")
	}

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if pruneCalls.Load() >= 2 && maintCalls.Load() >= 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if pruneCalls.Load() < 2 || maintCalls.Load() < 1 {
		t.Fatalf("CleanupWorker 未按周期触发清理与维护: prune=%d maint=%d", pruneCalls.Load(), maintCalls.Load())
	}

	stopCtx, stopCancel := context.WithTimeout(context.Background(), time.Second)
	defer stopCancel()
	if err := worker.Stop(stopCtx); err != nil {
		t.Fatalf("CleanupWorker Stop 失败: %v", err)
	}
	if worker.Running() {
		t.Fatal("CleanupWorker 停止后 Running() 应为 false")
	}
	if stats := worker.Stats(); stats.RunCount < 2 || stats.LastRunAt == 0 {
		t.Fatalf("CleanupWorker Stats 统计异常: %+v", stats)
	}
}

func TestUpdateCheckerWorkerIndependentLifecycle(t *testing.T) {
	worker := app.NewUpdateCheckerWorker()
	var runs atomic.Int32

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	opts := app.UpdateCheckerOptions{
		DisableInitialDelay: true,
		MinInterval:         15 * time.Millisecond,
		Interval:            func(context.Context) time.Duration { return 15 * time.Millisecond },
		Run: func(context.Context) {
			runs.Add(1)
		},
	}
	worker.Start(ctx, opts)
	worker.Start(ctx, opts)

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if runs.Load() >= 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if runs.Load() < 2 {
		t.Fatalf("UpdateCheckerWorker 未按预期执行: runs=%d", runs.Load())
	}

	stopCtx, stopCancel := context.WithTimeout(context.Background(), time.Second)
	defer stopCancel()
	if err := worker.Stop(stopCtx); err != nil {
		t.Fatalf("UpdateCheckerWorker Stop 失败: %v", err)
	}
	if worker.Running() {
		t.Fatal("UpdateCheckerWorker 停止后 Running() 应为 false")
	}
}

func TestBackupSchedulerWorkerIndependentLifecycleAndOutcome(t *testing.T) {
	worker := app.NewBackupSchedulerWorker()
	var runs atomic.Int32

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	opts := app.BackupSchedulerOptions{
		DisableInitialDelay: true,
		MinPollInterval:     15 * time.Millisecond,
		MaxPollInterval:     30 * time.Millisecond,
		Interval:            func(context.Context) time.Duration { return 15 * time.Millisecond },
		Run: func(context.Context) {
			worker.LockOp()
			defer worker.UnlockOp()
			n := runs.Add(1)
			if n == 1 {
				worker.RecordOutcome("", errors.New("simulated failure"))
			} else {
				worker.RecordOutcome("backup-ok.zip", nil)
			}
		},
	}
	worker.Start(ctx, opts)
	worker.Start(ctx, opts)

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if runs.Load() >= 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if runs.Load() < 2 {
		t.Fatalf("BackupSchedulerWorker 未按预期执行: runs=%d", runs.Load())
	}

	stopCtx, stopCancel := context.WithTimeout(context.Background(), time.Second)
	defer stopCancel()
	if err := worker.Stop(stopCtx); err != nil {
		t.Fatalf("BackupSchedulerWorker Stop 失败: %v", err)
	}
	if worker.Running() {
		t.Fatal("BackupSchedulerWorker 停止后 Running() 应为 false")
	}
	lastAt, lastFile, lastErr := worker.LastOutcome()
	if lastAt == 0 || lastFile != "backup-ok.zip" || lastErr != "" {
		t.Fatalf("BackupSchedulerWorker LastOutcome 异常: at=%d file=%q err=%q", lastAt, lastFile, lastErr)
	}
}
