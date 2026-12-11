package cache

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"time"

	"github.com/redis/go-redis/v9"
)

// RateResult 是一次限流判定的结果。
type RateResult struct {
	Allowed    bool
	Count      int64         // 窗口内已计入的次数（含本次，若被放行）
	Remaining  int64         // 窗口内剩余可用次数
	RetryAfter time.Duration // 被拒绝时，建议多久后重试
}

var fixedScript = redis.NewScript(`
local n = redis.call('INCR', KEYS[1])
if n == 1 then
  redis.call('PEXPIRE', KEYS[1], ARGV[1])
end
local ttl = redis.call('PTTL', KEYS[1])
if ttl < 0 then
  redis.call('PEXPIRE', KEYS[1], ARGV[1])
  ttl = tonumber(ARGV[1])
end
return {n, ttl}`)

// AllowFixed 固定窗口限流：window 内最多 limit 次。开销最小（一次 INCR），窗口边界处最多放行 2×limit。
// 适合登录失败计数、短信/邮件发送频率等场景。
func (c *Cache) AllowFixed(ctx context.Context, key string, limit int, window time.Duration) (RateResult, error) {
	res, err := fixedScript.Run(ctx, c.rdb, []string{c.Key("rl:f:" + key)}, window.Milliseconds()).Int64Slice()
	if err != nil {
		return RateResult{}, err
	}
	n, ttl := res[0], time.Duration(res[1])*time.Millisecond
	r := RateResult{Allowed: n <= int64(limit), Count: n}
	if r.Allowed {
		r.Remaining = int64(limit) - n
	} else {
		r.RetryAfter = ttl
	}
	return r, nil
}

// slidingScript：用有序集合记录每次请求的时间戳（毫秒）。被拒绝的请求不计入。
var slidingScript = redis.NewScript(`
local key = KEYS[1]
local now = tonumber(ARGV[1])
local window = tonumber(ARGV[2])
local limit = tonumber(ARGV[3])
redis.call('ZREMRANGEBYSCORE', key, '-inf', now - window)
local n = redis.call('ZCARD', key)
if n >= limit then
  local oldest = redis.call('ZRANGE', key, 0, 0, 'WITHSCORES')
  local retry = window
  if oldest[2] then
    retry = tonumber(oldest[2]) + window - now
  end
  return {0, n, retry}
end
redis.call('ZADD', key, now, ARGV[4])
redis.call('PEXPIRE', key, window)
return {1, n + 1, 0}`)

// AllowSliding 滑动窗口限流：任意连续 window 内最多 limit 次，精确但每个 key 占用 O(limit) 内存。
// 适合下单限速、API 限速。
func (c *Cache) AllowSliding(ctx context.Context, key string, limit int, window time.Duration) (RateResult, error) {
	return c.allowSlidingAt(ctx, key, limit, window, time.Now())
}

func (c *Cache) allowSlidingAt(ctx context.Context, key string, limit int, window time.Duration, now time.Time) (RateResult, error) {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return RateResult{}, err
	}
	member := hex.EncodeToString(buf)
	res, err := slidingScript.Run(ctx, c.rdb, []string{c.Key("rl:s:" + key)},
		now.UnixMilli(), window.Milliseconds(), limit, member).Int64Slice()
	if err != nil {
		return RateResult{}, err
	}
	r := RateResult{Allowed: res[0] == 1, Count: res[1]}
	if r.Allowed {
		r.Remaining = int64(limit) - res[1]
	} else {
		r.RetryAfter = time.Duration(res[2]) * time.Millisecond
	}
	return r, nil
}

// ResetRate 清除某个 key 的限流状态（固定与滑动窗口都清）。
func (c *Cache) ResetRate(ctx context.Context, key string) error {
	return c.Del(ctx, "rl:f:"+key, "rl:s:"+key)
}
