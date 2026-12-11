package trade

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"time"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/store"
)

// lockRefund 取得订单的退款串行锁（PostgreSQL 租约，trade_locks），返回释放函数。
//
// 它保护的竞态：退款前置钩子（分账回退，访问上游）做过的动作要与随后事务 A 的结果一一对应——
// 同一订单的两笔退款若交错执行「前置校验 → 前置钩子 → 事务 A」，一笔的钩子会按另一笔还没提交的已退金额计算，
// 回退多了或少了；事务 A 失败时的补偿也会把别人的回退算进来。持锁期间要调用上游（可能几十秒），
// 不能用事务级 / 会话级锁占住数据库连接（并发退款会把连接池占满），因此用带租期的锁行：
// 不依赖 Redis，进程崩溃时租约到期后自动失效。等待超过 refundLockWait 返回 409。
func (s *Service) lockRefund(ctx context.Context, tradeNo string) (func(), error) {
	key := "refund:" + tradeNo
	var b [12]byte
	_, _ = rand.Read(b[:])
	owner := hex.EncodeToString(b[:])
	deadline := time.Now().Add(refundLockWait)
	wait := 20 * time.Millisecond
	for {
		ok, err := store.TradeLockTry(ctx, s.d.Pool, key, owner, refundLockTTL)
		if err != nil {
			return nil, err
		}
		if ok {
			return func() {
				uctx, cancel := detach(ctx, 2*time.Second)
				defer cancel()
				if err := store.TradeLockRelease(uctx, s.d.Pool, key, owner); err != nil {
					s.d.Logger.WarnContext(ctx, "trade: 释放退款锁失败（租约到期后自动失效）", "trade_no", tradeNo, "err", err)
				}
			}, nil
		}
		if time.Now().Add(wait).After(deadline) {
			return nil, model.Conflict("该订单有退款正在处理，请稍后再试")
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil, ctx.Err()
		case <-t.C:
		}
		wait = min(wait*2, 500*time.Millisecond)
	}
}
