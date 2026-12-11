package trade

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func mustLock(t *testing.T, k *keyLock, key int64) func() {
	t.Helper()
	u, err := k.lock(context.Background(), key)
	if err != nil {
		t.Fatalf("lock(%d): %v", key, err)
	}
	return u
}

func TestKeyLockSerializesSameKey(t *testing.T) {
	var k keyLock
	var inside, maxInside atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 64; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			unlock, err := k.lock(context.Background(), 7)
			if err != nil {
				t.Error(err)
				return
			}
			n := inside.Add(1)
			for {
				m := maxInside.Load()
				if n <= m || maxInside.CompareAndSwap(m, n) {
					break
				}
			}
			inside.Add(-1)
			unlock()
		}()
	}
	wg.Wait()
	if maxInside.Load() != 1 {
		t.Fatalf("同一键最多应有 1 个持有者，实际 %d", maxInside.Load())
	}
	if len(k.m) != 0 {
		t.Fatalf("释放后不应残留条目：%d", len(k.m))
	}
}

func TestKeyLockDifferentKeysIndependent(t *testing.T) {
	var k keyLock
	u1 := mustLock(t, &k, 1)
	done := make(chan struct{})
	go func() {
		u2 := mustLock(t, &k, 2) // 不同键不应被键 1 阻塞
		u2()
		close(done)
	}()
	<-done
	u1()
}

// 修复前 keyLock 用 sync.Mutex，排队者不看 ctx：请求超时 / 客户端断开后仍然一直等下去。
func TestKeyLockHonorsContext(t *testing.T) {
	k := keyLock{name: "test"}
	u1 := mustLock(t, &k, 9)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	t0 := time.Now()
	if _, err := k.lock(ctx, 9); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("ctx 超时应返回 DeadlineExceeded，实际 %v", err)
	}
	if time.Since(t0) > time.Second {
		t.Fatal("ctx 超时后应立即返回")
	}
	u1()
	// 取消的排队者不应残留引用：锁仍可正常获得与释放
	mustLock(t, &k, 9)()
	if len(k.m) != 0 {
		t.Fatalf("释放后不应残留条目：%d", len(k.m))
	}
}

// 修复前没有排队上限：同一商户的积压会无限堆积 goroutine。
func TestKeyLockMaxWaiters(t *testing.T) {
	k := keyLock{name: "test", max: 2}
	u := mustLock(t, &k, 5)
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if un, err := k.lock(ctx, 5); err == nil {
				un()
			}
		}()
	}
	// 等两个排队者就位
	deadline := time.Now().Add(2 * time.Second)
	for {
		k.mu.Lock()
		refs := k.m[5].refs
		k.mu.Unlock()
		if refs == 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("排队者未就位：refs=%d", refs)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := k.lock(context.Background(), 5); !errors.Is(err, errKeyLockBusy) {
		t.Fatalf("排队已满应返回 errKeyLockBusy，实际 %v", err)
	}
	// 不同键不受影响
	mustLock(t, &k, 6)()
	cancel()
	wg.Wait()
	u()
	if len(k.m) != 0 {
		t.Fatalf("释放后不应残留条目：%d", len(k.m))
	}
}
