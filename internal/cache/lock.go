package cache

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"time"

	"github.com/redis/go-redis/v9"
)

// ErrLockNotAcquired 表示锁被其它持有者占用。
var ErrLockNotAcquired = errors.New("cache: 未获得锁")

// ErrLockLost 表示释放/续期时锁已不属于自己（已过期或被他人获得）。
var ErrLockLost = errors.New("cache: 锁已丢失")

// Lock 是一把已获得的分布式锁（SET NX PX + 随机令牌，释放与续期用 Lua 校验令牌）。
type Lock struct {
	c     *Cache
	key   string // 已带前缀
	token string
}

var unlockScript = redis.NewScript(`
if redis.call('GET', KEYS[1]) == ARGV[1] then
  return redis.call('DEL', KEYS[1])
end
return 0`)

var extendScript = redis.NewScript(`
if redis.call('GET', KEYS[1]) == ARGV[1] then
  return redis.call('PEXPIRE', KEYS[1], ARGV[2])
end
return 0`)

// TryLock 尝试获得锁，立即返回；被占用时返回 ErrLockNotAcquired。
// ttl 是锁的自动过期时间，应明显大于临界区的预期耗时；长任务用 Extend 续期。
func (c *Cache) TryLock(ctx context.Context, key string, ttl time.Duration) (*Lock, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return nil, err
	}
	l := &Lock{c: c, key: c.Key("lock:" + key), token: hex.EncodeToString(buf)}
	ok, err := c.rdb.SetNX(ctx, l.key, l.token, ttl).Result()
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrLockNotAcquired
	}
	return l, nil
}

// LockWait 在 wait 时长内反复尝试获得锁（每 50ms 一次），超时返回 ErrLockNotAcquired。
func (c *Cache) LockWait(ctx context.Context, key string, ttl, wait time.Duration) (*Lock, error) {
	deadline := time.Now().Add(wait)
	for {
		l, err := c.TryLock(ctx, key, ttl)
		if err == nil || !errors.Is(err, ErrLockNotAcquired) {
			return l, err
		}
		if time.Now().After(deadline) {
			return nil, ErrLockNotAcquired
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// WithLock 获得锁后执行 fn 并释放；未获得锁返回 ErrLockNotAcquired（fn 不会执行）。
func (c *Cache) WithLock(ctx context.Context, key string, ttl time.Duration, fn func(ctx context.Context) error) error {
	l, err := c.TryLock(ctx, key, ttl)
	if err != nil {
		return err
	}
	defer func() {
		uctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = l.Unlock(uctx)
	}()
	return fn(ctx)
}

// Unlock 释放锁；锁已不属于自己时返回 ErrLockLost。
func (l *Lock) Unlock(ctx context.Context) error {
	n, err := unlockScript.Run(ctx, l.c.rdb, []string{l.key}, l.token).Int64()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrLockLost
	}
	return nil
}

// Extend 把锁的过期时间重设为 ttl；锁已不属于自己时返回 ErrLockLost。
func (l *Lock) Extend(ctx context.Context, ttl time.Duration) error {
	n, err := extendScript.Run(ctx, l.c.rdb, []string{l.key}, l.token, ttl.Milliseconds()).Int64()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrLockLost
	}
	return nil
}
