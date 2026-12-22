package localcache

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) Add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

func TestStaleWhileRevalidate(t *testing.T) {
	ck := &clock{t: time.Unix(1_000_000, 0)}
	var src atomic.Int64
	src.Store(1)
	release := make(chan struct{})
	var block atomic.Bool
	var loads atomic.Int32
	s := New(Options{Name: "t1", TTL: time.Minute, Now: ck.Now}, func(ctx context.Context) (int64, error) {
		loads.Add(1)
		if block.Load() {
			<-release
		}
		return src.Load(), nil
	})
	ctx := context.Background()
	if v, ok := s.Get(ctx); !ok || v != 1 {
		t.Fatal("冷启动应同步加载", v, ok)
	}
	// 过期：读取立即返回旧值，加载在后台进行（被阻塞也不影响读取）
	src.Store(2)
	block.Store(true)
	ck.Add(2 * time.Minute)
	done := make(chan struct{})
	go func() {
		for i := 0; i < 100; i++ {
			if v, _ := s.Get(ctx); v != 1 {
				t.Error("后台加载完成前应返回旧值")
			}
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("过期后的读取不应阻塞在加载上")
	}
	// 后台加载由 goroutine 发起，等它开始后再多读几次，确认不会再并发发起第二个
	for deadline := time.Now().Add(2 * time.Second); loads.Load() < 2 && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
	}
	for i := 0; i < 100; i++ {
		s.Get(ctx)
	}
	if n := loads.Load(); n != 2 {
		t.Fatalf("同一时刻只应有一个后台加载，实际加载 %d 次", n)
	}
	close(release)
	s.Wait()
	if v, _ := s.Get(ctx); v != 2 {
		t.Fatal("后台加载完成后应读到新值", v)
	}
}

// 修复前（trade 路由快照 / 商户缓存）：加载读到旧数据 → 失效 → 加载把旧数据写回。
func TestVersionDiscardsLoadRacingInvalidation(t *testing.T) {
	var src atomic.Int64
	src.Store(1)
	var hook func()
	s := New(Options{Name: "t2", TTL: time.Hour}, func(ctx context.Context) (int64, error) {
		v := src.Load()
		if hook != nil {
			h := hook
			hook = nil
			h()
		}
		return v, nil
	})
	ctx := context.Background()
	s.Get(ctx)
	// 后台刷新读到旧值 1 之后，数据被改为 2 并失效
	hook = func() { src.Store(2); s.mu.Lock(); s.ver++; s.mu.Unlock() }
	s.Invalidate()
	s.Wait()
	if v, _ := s.Get(ctx); v != 2 {
		t.Fatalf("加载期间发生失效时应丢弃旧结果并重新加载，实际 %d", v)
	}
}

func TestReloadAndFailures(t *testing.T) {
	var fail atomic.Bool
	var src atomic.Int64
	s := New(Options{Name: "t3", TTL: time.Hour}, func(ctx context.Context) (int64, error) {
		if _, ok := ctx.Deadline(); !ok {
			t.Error("加载应使用带超时的独立 context")
		}
		if fail.Load() {
			return 0, errors.New("db down")
		}
		return src.Load(), nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // 调用方 ctx 已取消也不影响加载
	src.Store(5)
	if err := s.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	if v, ok := s.Peek(); !ok || v != 5 {
		t.Fatal(v, ok)
	}
	fail.Store(true)
	src.Store(6)
	if err := s.Reload(context.Background()); err == nil {
		t.Fatal("加载失败应返回错误")
	}
	if v, _ := s.Get(context.Background()); v != 5 {
		t.Fatal("加载失败时应保留旧值")
	}
	s.Wait()
	// 从未加载成功：ok=false，调用方回落默认值
	s2 := New(Options{Name: "t4", TTL: time.Hour}, func(context.Context) (int, error) { return 0, errors.New("x") })
	if _, ok := s2.Get(context.Background()); ok {
		t.Fatal("从未加载成功时 ok 应为 false")
	}
}

// 后台刷新里的 panic 按一次加载失败处理：继续用旧值，之后还能恢复。
func TestBackgroundPanicKeepsOldValue(t *testing.T) {
	var boom atomic.Bool
	s := New(Options{Name: "t-panic", TTL: time.Minute}, func(context.Context) (int64, error) {
		if boom.Load() {
			panic("加载炸了")
		}
		return 7, nil
	})
	ctx := context.Background()
	s.Get(ctx)
	boom.Store(true)
	s.Invalidate()
	s.Wait()
	if v, ok := s.Get(ctx); !ok || v != 7 {
		t.Fatal("应继续使用旧值", v, ok)
	}
	if err := s.Reload(ctx); err == nil {
		t.Fatal("panic 应作为错误返回")
	}
	boom.Store(false)
	if err := s.Reload(ctx); err != nil {
		t.Fatal(err)
	}
}
