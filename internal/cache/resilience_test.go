package cache

import (
	"context"
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
)

// blackhole 是一个接受连接但从不应答的 TCP 服务（模拟卡死的 Redis）。
func blackhole(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var conns []net.Conn
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, c)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		mu.Lock()
		for _, c := range conns {
			_ = c.Close()
		}
		mu.Unlock()
	})
	return ln.Addr().String()
}

// 修复前：读超时 2s、go-redis 默认重试 3 次，一个卡死的 Redis 让每次调用阻塞 8 秒以上。
func TestHotPathTimeoutIsShort(t *testing.T) {
	c, err := New("redis://" + blackhole(t) + "/0")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	t0 := time.Now()
	_, _, err = c.Get(context.Background(), "k")
	if err == nil {
		t.Fatal("卡死的 Redis 应返回错误")
	}
	if d := time.Since(t0); d > time.Second {
		t.Fatalf("默认参数下一次调用应在 1 秒内失败，实际 %v", d)
	}
}

func TestBreakerOpensAndRecovers(t *testing.T) {
	mr := miniredis.RunT(t)
	addr := mr.Addr()
	c, err := NewWith("redis://"+addr+"/0", Options{OpTimeout: 100 * time.Millisecond, BreakerThreshold: 3, BreakerCooldown: 300 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx := context.Background()
	if err := c.Set(ctx, "k", "v", 0); err != nil {
		t.Fatal(err)
	}
	// 业务上的「不存在」不算故障
	for i := 0; i < 5; i++ {
		if _, ok, err := c.Get(ctx, "nope"); ok || err != nil {
			t.Fatal(ok, err)
		}
	}
	if c.Degraded() {
		t.Fatal("正常应答不应熔断")
	}

	mr.Close()
	for i := 0; i < 3; i++ {
		if _, _, err := c.Get(ctx, "k"); err == nil || errors.Is(err, ErrUnavailable) {
			t.Fatalf("第 %d 次：应是连接错误，实际 %v", i+1, err)
		}
	}
	if !c.Degraded() {
		t.Fatal("连续失败后应熔断")
	}
	t0 := time.Now()
	if _, _, err := c.Get(ctx, "k"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("熔断期间应直接返回 ErrUnavailable，实际 %v", err)
	}
	if time.Since(t0) > 20*time.Millisecond {
		t.Fatal("熔断期间不应发出网络请求")
	}
	if err := c.Ping(ctx); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Ping 也应被熔断：%v", err)
	}

	// Redis 恢复：冷却结束后的探测请求成功即关闭熔断
	if err := mr.StartAddr(addr); err != nil {
		t.Fatal(err)
	}
	time.Sleep(350 * time.Millisecond)
	deadline := time.Now().Add(3 * time.Second)
	for {
		err := c.Set(ctx, "k", "v2", 0)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("Redis 恢复后应关闭熔断：%v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if c.Degraded() {
		t.Fatal("探测成功后应关闭熔断")
	}
	if v, ok, err := c.Get(ctx, "k"); !ok || err != nil || v != "v2" {
		t.Fatal(v, ok, err)
	}
}

func TestCountsUsesOneRoundTrip(t *testing.T) {
	c, mr := newTestCache(t)
	ctx := context.Background()
	_, _ = c.Incr(ctx, "a", 5, time.Minute)
	_, _ = c.Incr(ctx, "c", 7, time.Minute)
	mr.Set("gp:bad", "x")
	got, err := c.Counts(ctx, "a", "b", "c", "bad")
	if err != nil {
		t.Fatal(err)
	}
	if got[0] != 5 || got[1] != 0 || got[2] != 7 || got[3] != 0 {
		t.Fatalf("Counts = %v", got)
	}
	if n, _ := c.Counts(ctx); len(n) != 0 {
		t.Fatal("空参数应返回空切片")
	}
}

func TestInfraErrorClassification(t *testing.T) {
	ctx := context.Background()
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if infraError(ctx, nil) || infraError(ctx, ErrUnavailable) {
		t.Fatal("nil / 熔断错误不算故障")
	}
	if infraError(canceled, errors.New("x")) {
		t.Fatal("调用方 ctx 已取消时不算 Redis 故障")
	}
	if !infraError(ctx, errors.New("dial tcp: connection refused")) {
		t.Fatal("连接错误应算故障")
	}
}
