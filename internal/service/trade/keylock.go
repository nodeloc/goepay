package trade

import "sync"

// keyLock 是按键（商户 ID）的进程内互斥锁。
//
// 同一商户的入账、退款确认都要在数据库里锁住该商户的余额行，天然是串行的。并发很高时，
// 若让每个请求都先拿数据库连接再去排行锁，等待者会占满连接池，连查询类请求都拿不到连接。
// 在进程内先按商户排队，排到了再开事务，就只有一个连接在等行锁；不同商户互不影响。
// 这不是正确性所需（正确性由数据库行锁保证），多进程部署时各进程各自排队即可。
type keyLock struct {
	mu sync.Mutex
	m  map[int64]*keyLockEntry
}

type keyLockEntry struct {
	mu   sync.Mutex
	refs int
}

func (k *keyLock) lock(key int64) func() {
	k.mu.Lock()
	if k.m == nil {
		k.m = make(map[int64]*keyLockEntry)
	}
	e := k.m[key]
	if e == nil {
		e = &keyLockEntry{}
		k.m[key] = e
	}
	e.refs++
	k.mu.Unlock()

	e.mu.Lock()
	return func() {
		e.mu.Unlock()
		k.mu.Lock()
		e.refs--
		if e.refs == 0 {
			delete(k.m, key)
		}
		k.mu.Unlock()
	}
}
