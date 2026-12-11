package store

import (
	"context"
	"time"

	"github.com/nodeloc/goepay/internal/db"
)

// TradeLockTry 尝试取得租约锁 key（trade_locks）：没有人持有、或原持有者的租约已过期时取得，租期 ttl。
// 以数据库时间计算到期，不受各进程时钟偏差影响。返回是否取得。
func TradeLockTry(ctx context.Context, q db.Querier, key, owner string, ttl time.Duration) (bool, error) {
	rows, err := q.Query(ctx, `
		INSERT INTO trade_locks (lock_key, owner, expires_at)
		VALUES ($1, $2, now() + make_interval(secs => $3))
		ON CONFLICT (lock_key) DO UPDATE SET owner = EXCLUDED.owner, expires_at = EXCLUDED.expires_at
		WHERE trade_locks.expires_at < now()
		RETURNING 1`, key, owner, ttl.Seconds())
	if err != nil {
		return false, err
	}
	defer rows.Close()
	got := rows.Next()
	rows.Close()
	return got, rows.Err()
}

// TradeLockRelease 释放租约锁：只删除自己持有的（租约过期后被别人接管的不动）。
func TradeLockRelease(ctx context.Context, q db.Querier, key, owner string) error {
	_, err := q.Exec(ctx, `DELETE FROM trade_locks WHERE lock_key = $1 AND owner = $2`, key, owner)
	return err
}
