package cache

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/nodeloc/goepay/internal/safego"
)

// 约定的广播频道（逻辑名，实际频道会加前缀）。
const (
	ChanInvalidate = "invalidate"  // 进程内缓存失效：payload 为缓存域，如 sysconf / merchant:1001 / channels
	ChanNotifyWake = "notify:wake" // 唤醒 notify 投递循环：payload 为 trade_no
	ChanJobWake    = "job:wake"    // 唤醒任务调度器：payload 为任务名
)

// Publish 向频道广播一条消息。
func (c *Cache) Publish(ctx context.Context, channel, payload string) error {
	return c.rdb.Publish(ctx, c.Key(channel), payload).Err()
}

// Subscribe 订阅频道并在后台 goroutine 中对每条消息调用 fn，直到 ctx 取消或调用返回的 stop。
// 连接断开由 go-redis 自动重连；断线期间的消息会丢失，因此订阅方必须另有 TTL/轮询兜底。
// stop 会等待后台 goroutine 退出，可重复调用。
func (c *Cache) Subscribe(ctx context.Context, channel string, fn func(payload string)) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	ps := c.rdb.Subscribe(ctx, c.Key(channel))
	// 等待订阅确认，保证 Subscribe 返回后发布的消息不会丢；Redis 不可达时不阻塞启动（后台自动重连）。
	rctx, rcancel := context.WithTimeout(ctx, 2*time.Second)
	_, _ = ps.Receive(rctx)
	rcancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer ps.Close()
		ch := ps.Channel()
		for {
			select {
			case <-ctx.Done():
				return
			case msg, ok := <-ch:
				if !ok {
					return
				}
				if err := safego.Do(func() error { fn(msg.Payload); return nil }); err != nil {
					slog.Error("cache: 处理订阅消息时发生 panic，已恢复", "channel", channel, "err", err)
				}
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			cancel()
			<-done
		})
	}
}
