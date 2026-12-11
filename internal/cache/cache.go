// Package cache 是 go-redis 的薄封装：分布式锁、限流、带 TTL 的计数器、Pub/Sub 失效广播与通用 JSON 读写。
//
// 约定：
//   - 所有方法的 key 参数都是「逻辑 key」，会自动加上前缀（默认 gp:）；直接用 Client() 操作时请用 Key() 拼前缀；
//   - Redis 不是事实来源：任何方法失败都不应影响资金正确性，调用方按「失败即放行/降级」或「失败即拒绝」自行决定
//     （各调用点的选择见 docs/architecture.md 4.8）；
//   - New 创建的客户端带短超时与熔断（见 resilience.go）：Redis 卡死或宕机时调用快速失败，熔断期间返回 ErrUnavailable。
package cache

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

// DefaultPrefix 是默认的 key 前缀。
const DefaultPrefix = "gp:"

// Cache 封装一个 Redis 客户端。
type Cache struct {
	rdb    *redis.Client
	prefix string
	br     *breaker // 可为 nil（NewFromClient 构造的客户端不熔断）
}

// New 按 redis:// 连接串创建客户端（不立即连接，用 Ping 验证），使用默认的韧性参数（见 resilience.go）。
func New(redisURL string) (*Cache, error) { return NewWith(redisURL, Options{}) }

// NewWith 与 New 相同，但可指定超时与熔断参数。
func NewWith(redisURL string, o Options) (*Cache, error) {
	opt, err := redis.ParseURL(redisURL)
	if err != nil {
		return nil, fmt.Errorf("cache: 解析 Redis 连接串失败：%w", err)
	}
	applyOptions(opt, o)
	rdb := redis.NewClient(opt)
	c := NewFromClient(rdb)
	if o.BreakerThreshold >= 0 {
		if o.BreakerThreshold == 0 {
			o.BreakerThreshold = defaultThreshold
		}
		if o.BreakerCooldown <= 0 {
			o.BreakerCooldown = defaultCooldown
		}
		if o.Logger == nil {
			o.Logger = slog.Default()
		}
		c.br = newBreaker(o.BreakerThreshold, o.BreakerCooldown, o.Logger)
		rdb.AddHook(breakerHook{c.br})
	}
	return c, nil
}

// NewFromClient 用现成的客户端构造（测试时接 miniredis）。不挂熔断器。
func NewFromClient(rdb *redis.Client) *Cache {
	return &Cache{rdb: rdb, prefix: DefaultPrefix}
}

// Degraded 报告熔断器是否处于熔断 / 半开状态（健康检查展示用）。
func (c *Cache) Degraded() bool {
	if c.br == nil {
		return false
	}
	c.br.mu.Lock()
	defer c.br.mu.Unlock()
	return c.br.state != stateClosed
}

// WithPrefix 返回使用另一前缀的视图（共享同一连接）。
func (c *Cache) WithPrefix(prefix string) *Cache {
	return &Cache{rdb: c.rdb, prefix: prefix, br: c.br}
}

// Client 返回底层客户端，供需要原生命令的场景使用（记得用 Key 拼前缀）。
func (c *Cache) Client() *redis.Client { return c.rdb }

// Key 返回加前缀后的实际 key。
func (c *Cache) Key(k string) string { return c.prefix + k }

// Ping 检查连通性。
func (c *Cache) Ping(ctx context.Context) error { return c.rdb.Ping(ctx).Err() }

// Close 关闭连接。
func (c *Cache) Close() error { return c.rdb.Close() }

// ---------------------------------------------------------------- 字符串 / JSON

// Get 读取字符串；不存在时 ok=false。
func (c *Cache) Get(ctx context.Context, key string) (val string, ok bool, err error) {
	val, err = c.rdb.Get(ctx, c.Key(key)).Result()
	if errors.Is(err, redis.Nil) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return val, true, nil
}

// Set 写入字符串；ttl<=0 表示不过期。
func (c *Cache) Set(ctx context.Context, key, val string, ttl time.Duration) error {
	if ttl < 0 {
		ttl = 0
	}
	return c.rdb.Set(ctx, c.Key(key), val, ttl).Err()
}

// SetNX 仅当 key 不存在时写入，返回是否写入成功。
func (c *Cache) SetNX(ctx context.Context, key, val string, ttl time.Duration) (bool, error) {
	return c.rdb.SetNX(ctx, c.Key(key), val, ttl).Result()
}

// Del 删除若干 key。
func (c *Cache) Del(ctx context.Context, keys ...string) error {
	if len(keys) == 0 {
		return nil
	}
	full := make([]string, len(keys))
	for i, k := range keys {
		full[i] = c.Key(k)
	}
	return c.rdb.Del(ctx, full...).Err()
}

// Expire 重设过期时间，返回 key 是否存在。
func (c *Cache) Expire(ctx context.Context, key string, ttl time.Duration) (bool, error) {
	return c.rdb.PExpire(ctx, c.Key(key), ttl).Result()
}

// GetJSON 读取并反序列化到 dst；不存在时 ok=false。
func (c *Cache) GetJSON(ctx context.Context, key string, dst any) (ok bool, err error) {
	b, err := c.rdb.Get(ctx, c.Key(key)).Bytes()
	if errors.Is(err, redis.Nil) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := json.Unmarshal(b, dst); err != nil {
		return false, fmt.Errorf("cache: 反序列化 %s 失败：%w", key, err)
	}
	return true, nil
}

// SetJSON 序列化并写入；ttl<=0 表示不过期。
func (c *Cache) SetJSON(ctx context.Context, key string, v any, ttl time.Duration) error {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("cache: 序列化 %s 失败：%w", key, err)
	}
	if ttl < 0 {
		ttl = 0
	}
	return c.rdb.Set(ctx, c.Key(key), b, ttl).Err()
}

// ---------------------------------------------------------------- 计数器

// incrScript：自增并在 key 没有过期时间时设置 TTL（首次创建或历史遗留的无 TTL key）。
var incrScript = redis.NewScript(`
local n = redis.call('INCRBY', KEYS[1], ARGV[1])
local ttl = tonumber(ARGV[2])
if ttl > 0 and redis.call('PTTL', KEYS[1]) < 0 then
  redis.call('PEXPIRE', KEYS[1], ttl)
end
return n`)

// Incr 把计数器增加 delta 并返回新值；ttl>0 时保证 key 带过期时间（不会刷新已有的 TTL）。
// 典型用途：通道日限额（key 带日期，TTL 2 天）、登录失败计数。
func (c *Cache) Incr(ctx context.Context, key string, delta int64, ttl time.Duration) (int64, error) {
	return incrScript.Run(ctx, c.rdb, []string{c.Key(key)}, delta, ttl.Milliseconds()).Int64()
}

// Count 读取计数器当前值，不存在返回 0。
func (c *Cache) Count(ctx context.Context, key string) (int64, error) {
	n, err := c.rdb.Get(ctx, c.Key(key)).Int64()
	if errors.Is(err, redis.Nil) {
		return 0, nil
	}
	return n, err
}

// Counts 用一次 MGET 读取多个计数器，返回与 keys 一一对应的值（不存在或不是整数时为 0）。
func (c *Cache) Counts(ctx context.Context, keys ...string) ([]int64, error) {
	out := make([]int64, len(keys))
	if len(keys) == 0 {
		return out, nil
	}
	full := make([]string, len(keys))
	for i, k := range keys {
		full[i] = c.Key(k)
	}
	vals, err := c.rdb.MGet(ctx, full...).Result()
	if err != nil {
		return nil, err
	}
	for i, v := range vals {
		if s, ok := v.(string); ok {
			out[i], _ = strconv.ParseInt(s, 10, 64)
		}
	}
	return out, nil
}

// TTL 返回 key 的剩余存活时间；不存在或无过期时间时返回 0。
func (c *Cache) TTL(ctx context.Context, key string) (time.Duration, error) {
	d, err := c.rdb.PTTL(ctx, c.Key(key)).Result()
	if err != nil || d < 0 {
		return 0, err
	}
	return d, nil
}
