package cache

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func newTestCache(t *testing.T) (*Cache, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	c := NewFromClient(redis.NewClient(&redis.Options{Addr: mr.Addr()}))
	t.Cleanup(func() { _ = c.Close() })
	return c, mr
}

func TestStringAndJSON(t *testing.T) {
	c, mr := newTestCache(t)
	ctx := context.Background()

	if _, ok, err := c.Get(ctx, "nope"); ok || err != nil {
		t.Fatalf("不存在的 key：ok=%v err=%v", ok, err)
	}
	if err := c.Set(ctx, "a", "1", time.Minute); err != nil {
		t.Fatal(err)
	}
	if !mr.Exists("gp:a") {
		t.Fatal("key 应带 gp: 前缀")
	}
	if v, ok, _ := c.Get(ctx, "a"); !ok || v != "1" {
		t.Fatalf("got %q %v", v, ok)
	}
	if ok, _ := c.SetNX(ctx, "a", "2", time.Minute); ok {
		t.Fatal("SetNX 不应覆盖")
	}

	type item struct {
		N int    `json:"n"`
		S string `json:"s"`
	}
	if err := c.SetJSON(ctx, "j", item{N: 7, S: "中文"}, time.Minute); err != nil {
		t.Fatal(err)
	}
	var got item
	if ok, err := c.GetJSON(ctx, "j", &got); !ok || err != nil || got.N != 7 || got.S != "中文" {
		t.Fatalf("got %+v ok=%v err=%v", got, ok, err)
	}
	if ok, err := c.GetJSON(ctx, "missing", &got); ok || err != nil {
		t.Fatalf("不存在：ok=%v err=%v", ok, err)
	}
	mr.FastForward(2 * time.Minute)
	if ok, _ := c.GetJSON(ctx, "j", &got); ok {
		t.Fatal("应已过期")
	}
	if err := c.Del(ctx, "a", "j"); err != nil {
		t.Fatal(err)
	}
	if err := c.Del(ctx); err != nil {
		t.Fatal(err)
	}

	other := c.WithPrefix("x:")
	_ = other.Set(ctx, "k", "v", 0)
	if !mr.Exists("x:k") {
		t.Fatal("WithPrefix 未生效")
	}
}

func TestCounterWithTTL(t *testing.T) {
	c, mr := newTestCache(t)
	ctx := context.Background()
	for i := int64(1); i <= 3; i++ {
		n, err := c.Incr(ctx, "cnt", 1, time.Hour)
		if err != nil || n != i {
			t.Fatalf("第 %d 次：n=%d err=%v", i, n, err)
		}
	}
	if n, _ := c.Incr(ctx, "cnt", 10, time.Hour); n != 13 {
		t.Fatalf("n=%d", n)
	}
	if ttl := mr.TTL("gp:cnt"); ttl != time.Hour {
		t.Fatalf("ttl=%v", ttl)
	}
	mr.FastForward(30 * time.Minute)
	_, _ = c.Incr(ctx, "cnt", 1, time.Hour)
	if ttl := mr.TTL("gp:cnt"); ttl != 30*time.Minute {
		t.Fatalf("自增不应刷新 TTL，ttl=%v", ttl)
	}
	if n, _ := c.Count(ctx, "cnt"); n != 14 {
		t.Fatalf("count=%d", n)
	}
	if d, _ := c.TTL(ctx, "cnt"); d != 30*time.Minute {
		t.Fatalf("TTL=%v", d)
	}
	mr.FastForward(31 * time.Minute)
	if n, _ := c.Count(ctx, "cnt"); n != 0 {
		t.Fatalf("过期后 count=%d", n)
	}
	// 无 TTL 的遗留 key 也会被补上过期时间
	_ = mr.Set("gp:legacy", "5")
	if n, _ := c.Incr(ctx, "legacy", 1, time.Minute); n != 6 {
		t.Fatalf("n=%d", n)
	}
	if mr.TTL("gp:legacy") != time.Minute {
		t.Fatal("遗留 key 应被补 TTL")
	}
}

func TestLock(t *testing.T) {
	c, mr := newTestCache(t)
	ctx := context.Background()

	l1, err := c.TryLock(ctx, "job", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.TryLock(ctx, "job", time.Minute); !errors.Is(err, ErrLockNotAcquired) {
		t.Fatalf("重复加锁应失败：%v", err)
	}
	if err := l1.Extend(ctx, 2*time.Minute); err != nil {
		t.Fatal(err)
	}
	if mr.TTL("gp:lock:job") != 2*time.Minute {
		t.Fatalf("续期未生效：%v", mr.TTL("gp:lock:job"))
	}
	if err := l1.Unlock(ctx); err != nil {
		t.Fatal(err)
	}
	if err := l1.Unlock(ctx); !errors.Is(err, ErrLockLost) {
		t.Fatalf("重复释放应返回 ErrLockLost：%v", err)
	}

	// 过期后被他人获得：旧持有者不能释放或续期新锁
	old, _ := c.TryLock(ctx, "job", time.Second)
	mr.FastForward(2 * time.Second)
	cur, err := c.TryLock(ctx, "job", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := old.Unlock(ctx); !errors.Is(err, ErrLockLost) {
		t.Fatalf("旧锁释放：%v", err)
	}
	if err := old.Extend(ctx, time.Minute); !errors.Is(err, ErrLockLost) {
		t.Fatalf("旧锁续期：%v", err)
	}
	if !mr.Exists("gp:lock:job") {
		t.Fatal("新锁不应被旧持有者删除")
	}
	_ = cur.Unlock(ctx)

	// WithLock：占用时不执行
	held, _ := c.TryLock(ctx, "w", time.Minute)
	ran := false
	if err := c.WithLock(ctx, "w", time.Minute, func(context.Context) error { ran = true; return nil }); !errors.Is(err, ErrLockNotAcquired) || ran {
		t.Fatalf("err=%v ran=%v", err, ran)
	}
	_ = held.Unlock(ctx)
	if err := c.WithLock(ctx, "w", time.Minute, func(context.Context) error { ran = true; return nil }); err != nil || !ran {
		t.Fatalf("err=%v ran=%v", err, ran)
	}
	if mr.Exists("gp:lock:w") {
		t.Fatal("WithLock 结束后应释放")
	}
}

func TestLockMutualExclusion(t *testing.T) {
	c, _ := newTestCache(t)
	ctx := context.Background()
	var inside, maxInside, total int32
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			l, err := c.LockWait(ctx, "mx", time.Minute, 5*time.Second)
			if err != nil {
				t.Errorf("LockWait: %v", err)
				return
			}
			n := atomic.AddInt32(&inside, 1)
			for {
				m := atomic.LoadInt32(&maxInside)
				if n <= m || atomic.CompareAndSwapInt32(&maxInside, m, n) {
					break
				}
			}
			atomic.AddInt32(&total, 1)
			atomic.AddInt32(&inside, -1)
			_ = l.Unlock(ctx)
		}()
	}
	wg.Wait()
	if maxInside != 1 || total != 20 {
		t.Fatalf("maxInside=%d total=%d", maxInside, total)
	}
	if _, err := c.TryLock(ctx, "held", time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := c.LockWait(ctx, "held", time.Minute, 120*time.Millisecond); !errors.Is(err, ErrLockNotAcquired) {
		t.Fatalf("等待超时应返回 ErrLockNotAcquired：%v", err)
	}
}

func TestAllowFixed(t *testing.T) {
	c, mr := newTestCache(t)
	ctx := context.Background()
	for i := 1; i <= 3; i++ {
		r, err := c.AllowFixed(ctx, "login:u1", 3, time.Minute)
		if err != nil || !r.Allowed || r.Remaining != int64(3-i) {
			t.Fatalf("第 %d 次：%+v err=%v", i, r, err)
		}
	}
	r, _ := c.AllowFixed(ctx, "login:u1", 3, time.Minute)
	if r.Allowed || r.RetryAfter <= 0 || r.RetryAfter > time.Minute {
		t.Fatalf("第 4 次应被拒：%+v", r)
	}
	if r, _ := c.AllowFixed(ctx, "login:u2", 3, time.Minute); !r.Allowed {
		t.Fatal("不同 key 互不影响")
	}
	mr.FastForward(61 * time.Second)
	if r, _ := c.AllowFixed(ctx, "login:u1", 3, time.Minute); !r.Allowed || r.Count != 1 {
		t.Fatalf("窗口过后应重置：%+v", r)
	}
	_ = c.ResetRate(ctx, "login:u1")
	if r, _ := c.AllowFixed(ctx, "login:u1", 3, time.Minute); r.Count != 1 {
		t.Fatalf("重置后计数：%+v", r)
	}
}

func TestAllowSliding(t *testing.T) {
	c, _ := newTestCache(t)
	ctx := context.Background()
	t0 := time.Unix(1_700_000_000, 0)
	win := 10 * time.Second
	at := func(d time.Duration) RateResult {
		r, err := c.allowSlidingAt(ctx, "api", 3, win, t0.Add(d))
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	if r := at(0); !r.Allowed || r.Remaining != 2 {
		t.Fatalf("%+v", r)
	}
	if r := at(4 * time.Second); !r.Allowed {
		t.Fatalf("%+v", r)
	}
	if r := at(8 * time.Second); !r.Allowed || r.Remaining != 0 {
		t.Fatalf("%+v", r)
	}
	// 9s：窗口内已有 3 次，拒绝；最早一次在 0s，1s 后可重试
	if r := at(9 * time.Second); r.Allowed || r.RetryAfter != time.Second {
		t.Fatalf("%+v", r)
	}
	// 被拒绝的请求不计入：10.001s 时 0s 那次滑出，可再放行一次
	if r := at(10*time.Second + time.Millisecond); !r.Allowed {
		t.Fatalf("%+v", r)
	}
	// 固定窗口在边界会放行 2×limit，滑动窗口不会：此时窗口内是 4s、8s、10.001s
	if r := at(11 * time.Second); r.Allowed {
		t.Fatalf("%+v", r)
	}
	if r, err := c.AllowSliding(ctx, "real", 1, time.Minute); err != nil || !r.Allowed {
		t.Fatalf("%+v %v", r, err)
	}
	if r, _ := c.AllowSliding(ctx, "real", 1, time.Minute); r.Allowed {
		t.Fatal("第二次应被拒")
	}
}

func TestPubSub(t *testing.T) {
	c, _ := newTestCache(t)
	ctx := context.Background()
	got := make(chan string, 4)
	stop := c.Subscribe(ctx, ChanInvalidate, func(p string) { got <- p })
	if err := c.Publish(ctx, ChanInvalidate, "sysconf"); err != nil {
		t.Fatal(err)
	}
	select {
	case p := <-got:
		if p != "sysconf" {
			t.Fatalf("payload=%q", p)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("未收到广播")
	}
	stop()
	stop() // 可重复调用
	_ = c.Publish(ctx, ChanInvalidate, "after-stop")
	select {
	case p := <-got:
		t.Fatalf("stop 之后不应再收到消息：%q", p)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestRedisDownReturnsError(t *testing.T) {
	c, mr := newTestCache(t)
	mr.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := c.Ping(ctx); err == nil {
		t.Fatal("Redis 关闭后 Ping 应报错")
	}
	if _, err := c.TryLock(ctx, "x", time.Second); err == nil || errors.Is(err, ErrLockNotAcquired) {
		t.Fatalf("应返回连接错误而不是 ErrLockNotAcquired：%v", err)
	}
	if _, err := c.AllowFixed(ctx, "x", 1, time.Second); err == nil {
		t.Fatal("应返回错误，由调用方决定放行或拒绝")
	}
}

func TestNewParsesURL(t *testing.T) {
	if _, err := New("not a url"); err == nil {
		t.Fatal("非法连接串应报错")
	}
	c, err := New("redis://127.0.0.1:6391/1")
	if err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
}
