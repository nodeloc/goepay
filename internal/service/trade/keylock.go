package trade

import (
	"context"
	"net/http"
	"sync"

	"github.com/nodeloc/goepay/internal/metrics"
	"github.com/nodeloc/goepay/internal/model"
)

// keyLock 是按键（商户 ID）的进程内互斥锁。
//
// 同一商户的入账、退款确认都要在数据库里锁住该商户的余额行，天然是串行的。并发很高时，
// 若让每个请求都先拿数据库连接再去排行锁，等待者会占满连接池，连查询类请求都拿不到连接。
// 在进程内先按商户排队，排到了再开事务，就只有一个连接在等行锁；不同商户互不影响。
// 这不是正确性所需（正确性由数据库行锁保证），多进程部署时各进程各自排队即可。
//
// 排队可被 ctx 取消（请求超时、客户端断开），同一键的排队数超过 max 时直接返回可重试的错误（503），
// 让上游稍后重发通知，而不是无限堆积 goroutine 与请求。
type keyLock struct {
	name string // 指标标签
	max  int    // 同一键最多排队数（不含持有者）；<=0 用 defaultMaxWaiters

	mu sync.Mutex
	m  map[int64]*keyLockEntry
}

type keyLockEntry struct {
	ch   chan struct{} // 容量 1 的令牌：放进去 = 持有
	refs int           // 持有者 + 排队者
}

// defaultMaxWaiters 是同一商户默认的最大排队数。入账事务通常在十毫秒级，
// 排 256 个约等于数秒的积压，再多说明数据库已经跟不上，继续排队只会让所有请求一起超时。
const defaultMaxWaiters = 256

// errKeyLockBusy 是排队已满时返回的可重试错误。
var errKeyLockBusy = model.NewBizError(http.StatusServiceUnavailable, http.StatusServiceUnavailable, "系统繁忙，请稍后重试")

var mKeyLockWaiters = metrics.NewGauge("goepay_trade_keylock_waiters",
	"按商户排队锁（入账 / 退款确认前的进程内排队）当前的排队数（不含持有者）。", "lock")
var mKeyLockRejected = metrics.NewCounter("goepay_trade_keylock_rejected_total",
	"按商户排队锁因排队已满或请求取消而放弃的次数（reason: full / canceled）。", "lock", "reason")

// lock 获得 key 的锁，返回释放函数。ctx 取消时返回 ctx.Err()；排队已满时返回 errKeyLockBusy。
func (k *keyLock) lock(ctx context.Context, key int64) (func(), error) {
	max := k.max
	if max <= 0 {
		max = defaultMaxWaiters
	}
	name := k.name
	if name == "" {
		name = "default"
	}

	k.mu.Lock()
	if k.m == nil {
		k.m = make(map[int64]*keyLockEntry)
	}
	e := k.m[key]
	if e == nil {
		e = &keyLockEntry{ch: make(chan struct{}, 1)}
		k.m[key] = e
	}
	if e.refs > max { // refs = 1 个持有者 + (refs-1) 个排队者
		k.mu.Unlock()
		mKeyLockRejected.Inc(name, "full")
		return nil, errKeyLockBusy
	}
	e.refs++
	k.mu.Unlock()

	release := func() {
		k.mu.Lock()
		e.refs--
		if e.refs == 0 {
			delete(k.m, key)
		}
		k.mu.Unlock()
	}

	// 快路径：没人持有时不计入排队数
	select {
	case e.ch <- struct{}{}:
		return func() { <-e.ch; release() }, nil
	default:
	}
	mKeyLockWaiters.Add(1, name)
	select {
	case e.ch <- struct{}{}:
		mKeyLockWaiters.Add(-1, name)
		return func() { <-e.ch; release() }, nil
	case <-ctx.Done():
		mKeyLockWaiters.Add(-1, name)
		mKeyLockRejected.Inc(name, "canceled")
		release()
		return nil, ctx.Err()
	}
}
