package trade

import (
	"sync"
	"sync/atomic"
	"testing"
)

func TestKeyLockSerializesSameKey(t *testing.T) {
	var k keyLock
	var inside, maxInside atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 64; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			unlock := k.lock(7)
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
	u1 := k.lock(1)
	done := make(chan struct{})
	go func() {
		u2 := k.lock(2) // 不同键不应被键 1 阻塞
		u2()
		close(done)
	}()
	<-done
	u1()
}
