package cache

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/nodeloc/goepay/internal/metrics"
)

// Redis 是可降级依赖：下单、回调、登录等热路径上的每次调用都必须快速失败，而不是被一个半死的 Redis 拖住。
//
//   - 单次命令的读写超时默认 200ms（Options.OpTimeout），建连超时 1s，连接池取连接最多等 1s；
//   - go-redis 默认「失败重试 3 次 × 建连重试 5 次」，Redis 黑洞时一次调用可能卡几十秒；这里改为重试 1 次、建连不重试；
//   - 简单熔断：连续 BreakerThreshold 次基础设施错误（超时、连接失败）后熔断 BreakerCooldown，
//     期间所有命令直接返回 ErrUnavailable（不发网络请求），冷却结束放一个探测请求，成功即恢复；
//   - 各调用点拿到错误后按自己的语义降级（限流放行、锁改走数据库认领……），见 docs/architecture.md「Redis 故障时的行为」。
//
// Pub/Sub 订阅走独立连接，不受熔断影响（断线由 go-redis 自动重连，订阅方另有 TTL 兜底）。

// ErrUnavailable 表示 Redis 已熔断，命令未发出。
var ErrUnavailable = errors.New("cache: Redis 暂不可用（已熔断）")

// Options 是客户端的韧性参数；零值使用默认。
type Options struct {
	OpTimeout        time.Duration // 单次命令读写超时，默认 200ms（连接串里写了 read_timeout / write_timeout 时以连接串为准）
	DialTimeout      time.Duration // 建连超时，默认 1s（连接串里写了 dial_timeout 时以连接串为准）
	BreakerThreshold int           // 连续失败多少次后熔断，默认 5；<0 关闭熔断
	BreakerCooldown  time.Duration // 熔断时长，默认 10s
	Logger           *slog.Logger
}

const (
	defaultOpTimeout   = 200 * time.Millisecond
	defaultDialTimeout = time.Second
	defaultThreshold   = 5
	defaultCooldown    = 10 * time.Second
)

var (
	mRedisFailures = metrics.NewCounter("goepay_redis_failures_total",
		"Redis 命令的基础设施错误次数（超时、连接失败；不含 key 不存在等正常应答）。")
	mRedisShortCircuited = metrics.NewCounter("goepay_redis_short_circuited_total",
		"熔断期间被直接拒绝（未发出）的 Redis 命令数：调用方随之走降级路径。")
	mRedisBreakerOpen  = metrics.NewCounter("goepay_redis_breaker_open_total", "Redis 熔断器打开的次数。")
	mRedisBreakerState = metrics.NewGauge("goepay_redis_breaker_state",
		"Redis 熔断器状态：0 正常，1 熔断中，2 半开（探测中）。")
)

// ---------------------------------------------------------------- 熔断器

type breakerState int

const (
	stateClosed breakerState = iota
	stateOpen
	stateHalfOpen
)

// breaker 是计数型熔断器，可并发使用。
type breaker struct {
	threshold int
	cooldown  time.Duration
	logger    *slog.Logger
	now       func() time.Time

	mu       sync.Mutex
	state    breakerState
	fails    int
	openedAt time.Time
	probing  bool
}

func newBreaker(threshold int, cooldown time.Duration, logger *slog.Logger) *breaker {
	return &breaker{threshold: threshold, cooldown: cooldown, logger: logger, now: time.Now}
}

// allow 判断命令能否发出；返回的 probe 为 true 表示这是半开状态下的探测请求。
func (b *breaker) allow() (ok, probe bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch b.state {
	case stateClosed:
		return true, false
	case stateOpen:
		if b.now().Sub(b.openedAt) < b.cooldown {
			return false, false
		}
		b.state = stateHalfOpen
		mRedisBreakerState.Set(float64(stateHalfOpen))
		fallthrough
	default: // 半开：只放一个探测请求
		if b.probing {
			return false, false
		}
		b.probing = true
		return true, true
	}
}

// done 记录一次命令的结果。failed 只对基础设施错误为 true。
func (b *breaker) done(probe, failed bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if probe {
		b.probing = false
	}
	if !failed {
		if b.state != stateClosed && probe {
			b.logger.Info("cache: Redis 已恢复，关闭熔断")
		}
		if probe || b.state == stateClosed {
			b.state, b.fails = stateClosed, 0
			mRedisBreakerState.Set(float64(stateClosed))
		}
		return
	}
	b.fails++
	if probe || (b.state == stateClosed && b.fails >= b.threshold) {
		if b.state == stateClosed {
			b.logger.Warn("cache: Redis 连续失败，熔断", "failures", b.fails, "cooldown", b.cooldown.String())
		}
		b.state, b.openedAt = stateOpen, b.now()
		mRedisBreakerOpen.Inc()
		mRedisBreakerState.Set(float64(stateOpen))
	}
}

// infraError 判断 err 是否算作 Redis 故障：nil、key 不存在、服务器的错误应答（WRONGTYPE、NOSCRIPT…）、
// 调用方自己的 ctx 已结束都不算。
func infraError(ctx context.Context, err error) bool {
	if err == nil || errors.Is(err, redis.Nil) || errors.Is(err, ErrUnavailable) {
		return false
	}
	if ctx.Err() != nil {
		return false // 调用方放弃了（请求超时 / 取消），不是 Redis 的问题
	}
	var re redis.Error
	if errors.As(err, &re) {
		return false
	}
	var ne net.Error
	if errors.As(err, &ne) {
		return true
	}
	return true // 连接池超时、连接被关闭等
}

// breakerHook 把熔断器挂到 go-redis 的命令执行链上。
type breakerHook struct{ b *breaker }

func (h breakerHook) DialHook(next redis.DialHook) redis.DialHook { return next }

func (h breakerHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		ok, probe := h.b.allow()
		if !ok {
			mRedisShortCircuited.Inc()
			cmd.SetErr(ErrUnavailable)
			return ErrUnavailable
		}
		err := next(ctx, cmd)
		failed := infraError(ctx, err)
		if failed {
			mRedisFailures.Inc()
		}
		h.b.done(probe, failed)
		return err
	}
}

func (h breakerHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		ok, probe := h.b.allow()
		if !ok {
			mRedisShortCircuited.Inc()
			for _, c := range cmds {
				c.SetErr(ErrUnavailable)
			}
			return ErrUnavailable
		}
		err := next(ctx, cmds)
		failed := infraError(ctx, err)
		if failed {
			mRedisFailures.Inc()
		}
		h.b.done(probe, failed)
		return err
	}
}

// applyOptions 按韧性参数调整 go-redis 的连接参数（连接串里显式写了的超时保持不变）。
func applyOptions(opt *redis.Options, o Options) {
	if o.OpTimeout <= 0 {
		o.OpTimeout = defaultOpTimeout
	}
	if o.DialTimeout <= 0 {
		o.DialTimeout = defaultDialTimeout
	}
	if opt.DialTimeout == 0 {
		opt.DialTimeout = o.DialTimeout
	}
	if opt.ReadTimeout == 0 {
		opt.ReadTimeout = o.OpTimeout
	}
	if opt.WriteTimeout == 0 {
		opt.WriteTimeout = o.OpTimeout
	}
	if opt.PoolTimeout == 0 {
		opt.PoolTimeout = time.Second
	}
	if opt.MaxRetries == 0 { // 连接串没写 max_retries：只重试 1 次（go-redis 默认 3 次）
		opt.MaxRetries = 1
	}
	if opt.DialerRetries == 0 { // 建连失败不重试（go-redis 默认 5 次），交给熔断器
		opt.DialerRetries = 1
	}
	// 调用方 ctx 的截止时间也作用到套接字读写上（否则 go-redis 只看 ReadTimeout）
	opt.ContextTimeoutEnabled = true
}
