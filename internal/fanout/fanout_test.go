package fanout

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type item struct {
	key int64
	n   int
}

func keyOf(i *item) int64 { return i.key }

// 一个通道卡住时其它通道照常处理；同一通道内串行且保持顺序。
func TestByKeyIsolatesSlowKey(t *testing.T) {
	block := make(chan struct{})
	var mu sync.Mutex
	got := map[int64][]int{}
	fast := make(chan struct{})
	var left atomic.Int32
	left.Store(4)
	go func() {
		select {
		case <-fast:
		case <-time.After(10 * time.Second):
			t.Error("其它通道被卡住的通道拖住")
		}
		close(block)
	}()
	items := []item{{1, 1}, {1, 2}, {2, 1}, {3, 1}, {2, 2}, {3, 2}}
	skipped := ByKey(context.Background(), items, keyOf, func(_ context.Context, i *item) error {
		if i.key == 1 {
			<-block
		}
		mu.Lock()
		got[i.key] = append(got[i.key], i.n)
		mu.Unlock()
		if i.key != 1 && left.Add(-1) == 0 {
			close(fast)
		}
		return nil
	})
	if skipped != 0 {
		t.Fatalf("skipped=%d", skipped)
	}
	for k, v := range got {
		if len(v) != 2 || v[0] != 1 || v[1] != 2 {
			t.Fatalf("通道 %d 的顺序：%v", k, v)
		}
	}
}

func TestByKeyStopsAfterConsecutiveErrors(t *testing.T) {
	var items []item
	for i := range 10 {
		items = append(items, item{1, i}, item{2, i})
	}
	var bad, good atomic.Int32
	skipped := ByKey(context.Background(), items, keyOf, func(_ context.Context, i *item) error {
		if i.key == 1 {
			if bad.Add(1) == 2 {
				panic("测试")
			}
			return errors.New("测试")
		}
		good.Add(1)
		if i.n%2 == 0 {
			return errors.New("不连续的错误不影响")
		}
		return nil
	})
	if bad.Load() != 3 || good.Load() != 10 || skipped != 7 {
		t.Fatalf("bad=%d good=%d skipped=%d", bad.Load(), good.Load(), skipped)
	}
}

func TestByKeyBoundedAndCancel(t *testing.T) {
	var cur, peak atomic.Int32
	items := make([]item, 20)
	for i := range items {
		items[i].key = int64(i)
	}
	byKey(context.Background(), items, keyOf, func(context.Context, *item) error {
		if n := cur.Add(1); n > peak.Load() {
			peak.Store(n)
		}
		time.Sleep(2 * time.Millisecond)
		cur.Add(-1)
		return nil
	}, 3, 3)
	if peak.Load() > 3 {
		t.Fatalf("并发 %d 超过上限", peak.Load())
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if n := ByKey(ctx, items, keyOf, func(context.Context, *item) error { t.Error("不应执行"); return nil }); n != 20 {
		t.Fatalf("skipped=%d", n)
	}
}
