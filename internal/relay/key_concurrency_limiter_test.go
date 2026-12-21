package relay

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestKeyConcurrencyLimiterTryAcquireReleaseAndUnlimited(t *testing.T) {
	lim := newKeyConcurrencyLimiter()

	if !lim.TryAcquire(11, 2) || !lim.TryAcquire(11, 2) {
		t.Fatalf("first two acquires should succeed")
	}
	if lim.TryAcquire(11, 2) {
		t.Fatalf("third acquire should fail at limit 2")
	}
	if got := lim.Active(11); got != 2 {
		t.Fatalf("active = %d, want 2", got)
	}
	// 一个凭据的计数互不影响其他凭据。
	if !lim.TryAcquire(12, 1) {
		t.Fatalf("other key should acquire independently")
	}

	lim.Release(11)
	if got := lim.Active(11); got != 1 {
		t.Fatalf("active after release = %d, want 1", got)
	}
	if !lim.TryAcquire(11, 2) {
		t.Fatalf("acquire after release should succeed")
	}
	lim.Release(11)
	lim.Release(11)
	if got := lim.Active(11); got != 0 {
		t.Fatalf("active after all releases = %d, want 0", got)
	}
	// 多余释放不能把计数减成负数。
	lim.Release(11)
	if got := lim.Active(11); got != 0 {
		t.Fatalf("active after extra release = %d, want 0", got)
	}
	lim.Release(12)

	// 0 与负数表示不限制, 仍记录在途数供动态调整上限时保持准确。
	for i := 0; i < 5; i++ {
		if !lim.TryAcquire(13, 0) || !lim.TryAcquire(14, -1) {
			t.Fatalf("unlimited acquire %d should succeed", i)
		}
	}
	if got := lim.Active(13); got != 5 {
		t.Fatalf("unlimited active = %d, want 5", got)
	}
	if got := lim.Active(14); got != 5 {
		t.Fatalf("negative-limit active = %d, want 5", got)
	}
	for i := 0; i < 5; i++ {
		lim.Release(13)
		lim.Release(14)
	}
	if lim.trackedKeys() != 0 {
		t.Fatalf("tracked keys = %d, want 0 after all releases", lim.trackedKeys())
	}
}

func TestKeyConcurrencyLimiterDynamicLimit(t *testing.T) {
	lim := newKeyConcurrencyLimiter()

	if !lim.TryAcquire(21, 1) {
		t.Fatalf("first acquire at limit 1 should succeed")
	}
	if lim.TryAcquire(21, 1) {
		t.Fatalf("second acquire at limit 1 should fail")
	}
	// 调高上限后立即放行, 同时保留既有在途计数。
	if !lim.TryAcquire(21, 2) {
		t.Fatalf("acquire after raising limit to 2 should succeed")
	}
	if lim.TryAcquire(21, 2) {
		t.Fatalf("acquire at limit 2 with 2 active should fail")
	}
	// 调为不限后全部放行, 但在途数继续累计。
	if !lim.TryAcquire(21, 0) || !lim.TryAcquire(21, 0) {
		t.Fatalf("acquires with unlimited should succeed")
	}
	if got := lim.Active(21); got != 4 {
		t.Fatalf("active = %d, want 4", got)
	}
	// 调低上限后按实际在途数拦截, 释放准确递减直到归零。
	if lim.TryAcquire(21, 1) {
		t.Fatalf("acquire after lowering limit to 1 with 4 active should fail")
	}
	for i := 3; i >= 1; i-- {
		lim.Release(21)
		if got := lim.Active(21); got != i {
			t.Fatalf("active = %d, want %d", got, i)
		}
		if lim.TryAcquire(21, 1) {
			t.Fatalf("acquire with %d active at limit 1 should fail", i)
		}
	}
	lim.Release(21)
	if got := lim.Active(21); got != 0 {
		t.Fatalf("active = %d, want 0", got)
	}
	if !lim.TryAcquire(21, 1) {
		t.Fatalf("acquire after active drained should succeed")
	}
	lim.Release(21)
	if lim.trackedKeys() != 0 {
		t.Fatalf("tracked keys = %d, want 0", lim.trackedKeys())
	}
}

func TestKeyConcurrencyLimiterConcurrentAcquireReleaseNoLeak(t *testing.T) {
	lim := newKeyConcurrencyLimiter()
	const (
		limit    = 3
		workers  = 30
		keyID    = 31
		timeout  = 5 * time.Second
		acquireN = workers
	)
	var current atomic.Int32
	var maxSeen atomic.Int32
	acquired := make(chan struct{}, acquireN)
	release := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx := context.Background()
			for {
				if lim.TryAcquire(keyID, limit) {
					now := current.Add(1)
					for {
						old := maxSeen.Load()
						if now <= old || maxSeen.CompareAndSwap(old, now) {
							break
						}
					}
					acquired <- struct{}{}
					<-release
					current.Add(-1)
					lim.Release(keyID)
					return
				}
				if err := lim.Wait(ctx); err != nil {
					return
				}
			}
		}()
	}

	// 恰好 limit 个请求进入临界区, 其余请求必须在 TryAcquire 处被拦截。
	for i := 0; i < limit; i++ {
		select {
		case <-acquired:
		case <-time.After(timeout):
			t.Fatalf("only %d workers acquired within timeout", i)
		}
	}
	if lim.TryAcquire(keyID, limit) {
		t.Fatalf("extra acquire succeeded while %d workers active", limit)
	}
	if got := lim.Active(keyID); got != limit {
		t.Fatalf("active = %d, want %d", got, limit)
	}

	close(release)
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(timeout):
		t.Fatalf("waiting workers did not finish after releases")
	}
	if got := maxSeen.Load(); got > limit {
		t.Fatalf("max concurrent in-flight = %d, want <= %d", got, limit)
	}
	if got := lim.Active(keyID); got != 0 {
		t.Fatalf("active after all workers = %d, want 0", got)
	}
	if lim.trackedKeys() != 0 {
		t.Fatalf("tracked keys = %d, want 0 (no leak)", lim.trackedKeys())
	}
}

func TestKeyConcurrencyLimiterWaitWakeAndCancel(t *testing.T) {
	t.Run("release wakes waiters", func(t *testing.T) {
		lim := newKeyConcurrencyLimiter()
		if !lim.TryAcquire(41, 1) {
			t.Fatalf("acquire failed")
		}
		waitDone := make(chan error, 1)
		go func() {
			waitDone <- lim.Wait(context.Background())
		}()
		// 稍作让出, 确保等待者已阻塞在 Wait; 即使未阻塞, 快照语义也保证不会丢失唤醒。
		time.Sleep(10 * time.Millisecond)
		lim.Release(41)
		select {
		case err := <-waitDone:
			if err != nil {
				t.Fatalf("Wait returned error: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("Wait did not wake after Release")
		}
	})

	t.Run("snapshot before release never loses wakeup", func(t *testing.T) {
		lim := newKeyConcurrencyLimiter()
		if !lim.TryAcquire(42, 1) {
			t.Fatalf("acquire failed")
		}
		snapshot := lim.NotifyChan()
		lim.Release(42)
		// 快照取得后立刻发生释放: 使用旧快照等待必须立即返回而不是错过本次释放。
		done := make(chan error, 1)
		go func() {
			done <- lim.WaitChan(context.Background(), snapshot)
		}()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("WaitChan returned error: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("WaitChan missed release that happened after snapshot")
		}
	})

	t.Run("context cancellation exits promptly", func(t *testing.T) {
		lim := newKeyConcurrencyLimiter()
		if !lim.TryAcquire(43, 1) {
			t.Fatalf("acquire failed")
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			done <- lim.WaitChan(ctx, lim.NotifyChan())
		}()
		time.Sleep(10 * time.Millisecond)
		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("WaitChan error = %v, want context.Canceled", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("WaitChan did not exit after context cancellation")
		}
		lim.Release(43)
		if lim.Active(43) != 0 || lim.trackedKeys() != 0 {
			t.Fatalf("active=%d tracked=%d, want zero after release", lim.Active(43), lim.trackedKeys())
		}
	})

	t.Run("already canceled context returns immediately", func(t *testing.T) {
		lim := newKeyConcurrencyLimiter()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := lim.Wait(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("Wait error = %v, want context.Canceled", err)
		}
	})
}

func TestKeyConcurrencySlotReleaseIdempotent(t *testing.T) {
	const keyID = 999001
	if keyConcurrency.Active(keyID) != 0 {
		t.Fatalf("test key %d must start idle", keyID)
	}
	var nilSlot *keyConcurrencySlot
	nilSlot.Release()

	slot := acquireKeyConcurrencySlot(keyID, 1)
	if slot == nil || keyConcurrency.Active(keyID) != 1 {
		t.Fatalf("slot=%v active=%d, want acquired with active=1", slot, keyConcurrency.Active(keyID))
	}
	if acquireKeyConcurrencySlot(keyID, 1) != nil {
		t.Fatalf("second acquire at limit 1 should fail")
	}
	slot.Release()
	slot.Release()
	if got := keyConcurrency.Active(keyID); got != 0 {
		t.Fatalf("active after duplicate release = %d, want 0", got)
	}
}

func TestKeyConcurrencySlotReleasedOnPanic(t *testing.T) {
	const keyID = 999002
	if keyConcurrency.Active(keyID) != 0 {
		t.Fatalf("test key %d must start idle", keyID)
	}
	func() {
		defer func() {
			if recovered := recover(); recovered == nil {
				t.Fatalf("expected simulated panic to propagate to defer")
			}
		}()
		slot := acquireKeyConcurrencySlot(keyID, 1)
		if slot == nil {
			t.Fatalf("acquire failed")
		}
		defer slot.Release()
		if keyConcurrency.Active(keyID) != 1 {
			t.Fatalf("active while held = %d, want 1", keyConcurrency.Active(keyID))
		}
		panic("simulated handler panic")
	}()
	if got := keyConcurrency.Active(keyID); got != 0 {
		t.Fatalf("active after panic recovery = %d, want 0", got)
	}
}
