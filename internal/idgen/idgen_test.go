package idgen

import (
	"context"
	"regexp"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/nodeloc/goepay/internal/cache"
)

var noRe = regexp.MustCompile(`^\d{19}$`)

func newGen(t *testing.T) (*Generator, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	c := cache.NewFromClient(redis.NewClient(&redis.Options{Addr: mr.Addr()}))
	t.Cleanup(func() { _ = c.Close() })
	return New(c), mr
}

func fixedClock(t time.Time) func() time.Time { return func() time.Time { return t } }

func TestFormatAndTimezone(t *testing.T) {
	g, _ := newGen(t)
	// UTC 2024-07-17 16:30:05 = 北京时间 2024-07-18 00:30:05
	g = g.WithClock(fixedClock(time.Date(2024, 7, 17, 16, 30, 5, 0, time.UTC)))
	ctx := context.Background()
	for name, no := range map[string]string{"trade": g.TradeNo(ctx), "refund": g.RefundNo(ctx), "biz": g.BizNo(ctx), "batch": g.BatchNo(ctx)} {
		if !noRe.MatchString(no) {
			t.Errorf("%s 单号格式不对：%q", name, no)
		}
		if no[:14] != "20240718003005" {
			t.Errorf("%s 单号时间前缀应为北京时间：%q", name, no)
		}
	}
	ts, ok := ParseTime(g.TradeNo(ctx))
	if !ok || !ts.Equal(time.Date(2024, 7, 17, 16, 30, 5, 0, time.UTC)) {
		t.Errorf("ParseTime=%v ok=%v", ts, ok)
	}
	if _, ok := ParseTime("abc"); ok {
		t.Error("非法单号应解析失败")
	}
}

func TestUniqueWithinSameSecondConcurrent(t *testing.T) {
	g, _ := newGen(t)
	g = g.WithClock(fixedClock(time.Date(2024, 1, 2, 3, 4, 5, 0, Location)))
	ctx := context.Background()
	const workers, per = 16, 500
	var mu sync.Mutex
	seen := make(map[string]struct{}, workers*per)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			local := make([]string, 0, per)
			for i := 0; i < per; i++ {
				local = append(local, g.TradeNo(ctx))
			}
			mu.Lock()
			defer mu.Unlock()
			for _, no := range local {
				if _, dup := seen[no]; dup {
					t.Errorf("重复单号 %s", no)
				}
				seen[no] = struct{}{}
			}
		}()
	}
	wg.Wait()
	if len(seen) != workers*per {
		t.Fatalf("期望 %d 个不同单号，实际 %d", workers*per, len(seen))
	}
	for no := range seen {
		if no[:14] != "20240102030405" {
			t.Fatalf("8000 个号不应借用下一秒：%s", no)
		}
	}
}

func TestSequenceStartsAtRandomOffsetAndWraps(t *testing.T) {
	g, mr := newGen(t)
	g = g.WithClock(fixedClock(time.Date(2024, 1, 2, 3, 4, 5, 0, Location)))
	ctx := context.Background()
	// 人为把起点放在序列空间末尾，验证环形递增而不是溢出成 6 位
	_ = mr.Set("gp:idgen:t:20240102030405:s", "99998")
	got := []string{g.TradeNo(ctx), g.TradeNo(ctx), g.TradeNo(ctx)}
	want := []string{"2024010203040599998", "2024010203040599999", "2024010203040500000"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("第 %d 个：got %s want %s", i, got[i], want[i])
		}
	}
	// 不同种类的序列互不影响
	if r := g.RefundNo(ctx); !noRe.MatchString(r) {
		t.Fatalf("退款单号：%s", r)
	}
	if n, _ := mr.Get("gp:idgen:t:20240102030405"); n != "3" {
		t.Fatalf("订单序列计数应为 3：%s", n)
	}
	if mr.TTL("gp:idgen:t:20240102030405") <= 0 {
		t.Fatal("序列 key 必须带 TTL")
	}
}

func TestOverflowBorrowsNextSecond(t *testing.T) {
	g, mr := newGen(t)
	g = g.WithClock(fixedClock(time.Date(2024, 1, 2, 3, 4, 5, 0, Location)))
	ctx := context.Background()
	// 当前秒已发满 100000 个
	_ = mr.Set("gp:idgen:t:20240102030405", "100000")
	_ = mr.Set("gp:idgen:t:20240102030405:s", "0")
	no := g.TradeNo(ctx)
	if no[:14] != "20240102030406" {
		t.Fatalf("应借用下一秒：%s", no)
	}
	// 连续 6 秒都满：降级为随机，时间前缀回到当前秒
	for i := 5; i <= 10; i++ {
		ts := time.Date(2024, 1, 2, 3, 4, i, 0, Location).Format(timeLayout)
		_ = mr.Set("gp:idgen:t:"+ts, "100000")
		_ = mr.Set("gp:idgen:t:"+ts+":s", "0")
	}
	no = g.TradeNo(ctx)
	if !noRe.MatchString(no) || no[:14] != "20240102030405" {
		t.Fatalf("借用耗尽后应降级为随机：%s", no)
	}
}

func TestFallbackWhenRedisUnavailable(t *testing.T) {
	g, mr := newGen(t)
	mr.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	no := g.TradeNo(ctx)
	if !noRe.MatchString(no) {
		t.Fatalf("Redis 不可用时仍应产出合法单号：%q", no)
	}

	// 无 Redis 的生成器
	g2 := New(nil).WithClock(fixedClock(time.Date(2024, 1, 2, 3, 4, 5, 0, Location)))
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		no := g2.BizNo(context.Background())
		if !noRe.MatchString(no) || no[:14] != "20240102030405" {
			t.Fatalf("格式不对：%q", no)
		}
		seen[no] = true
	}
	if len(seen) < 150 {
		t.Fatalf("随机降级的离散度过低：%d/200", len(seen))
	}
}

func BenchmarkTradeNoRedis(b *testing.B) {
	mr := miniredis.RunT(b)
	c := cache.NewFromClient(redis.NewClient(&redis.Options{Addr: mr.Addr()}))
	defer c.Close()
	g := New(c)
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		_ = g.TradeNo(ctx)
	}
}

func BenchmarkTradeNoRandom(b *testing.B) {
	g := New(nil)
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		_ = g.TradeNo(ctx)
	}
}
