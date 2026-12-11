package ledger

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/store"
)

// rollupDelay 是业务日结束后多久才日结（给跨零点提交的事务留出时间）。
const rollupDelay = 10 * time.Minute

// maxRollupDays 是一轮日结最多处理的天数（首次启用或长时间停机后分几轮补齐）。
const maxRollupDays = 400

// RollupResult 是一轮日结的结果。
type RollupResult struct {
	From    model.Date `json:"from"`
	To      model.Date `json:"to"`
	Days    int        `json:"days"`
	Entries int64      `json:"entries"`
}

// Rollup 把尚未日结、且已经结束（业务日次日 00:10 之后）的业务日汇总进 ledger_daily（ledger_rollup 任务调用）。
// 从上次日结到的那一天开始重算（兜住跨零点提交的事务），之后逐日补齐；可重复执行。
func (s *Service) Rollup(ctx context.Context) (*RollupResult, error) {
	last := model.DateOf(s.d.Now().Add(-rollupDelay)).AddDays(-1) // 最后一个可以日结的业务日
	through, err := store.LedgerRolledThrough(ctx, s.d.Pool)
	if err != nil {
		return nil, err
	}
	from := through
	if from.IsZero() {
		if from, err = store.LedgerFirstDay(ctx, s.d.Pool); err != nil {
			return nil, err
		}
		if from.IsZero() {
			return &RollupResult{}, nil // 还没有任何凭证
		}
	} else if !through.Before(last) {
		return &RollupResult{From: through, To: through}, nil // 已经日结到最新
	}
	if last.Before(from) {
		// 最早的凭证所在业务日还没结束（例如刚升级：期初凭证记在今天），暂时没有可日结的日子
		return &RollupResult{}, nil
	}
	return s.RollupRange(ctx, from, last)
}

// RollupRange 重算 [from, to] 内每个业务日的科目发生额（后台「重新日结」与 Rollup 共用）。to 不能晚于昨天。
func (s *Service) RollupRange(ctx context.Context, from, to model.Date) (*RollupResult, error) {
	yesterday := model.DateOf(s.d.Now()).AddDays(-1)
	if yesterday.Before(to) {
		return nil, model.BadRequest("只能日结已经结束的业务日（最晚 %s）", yesterday)
	}
	if to.Before(from) {
		return nil, model.BadRequest("日期范围不正确")
	}
	// 日结必须连续：余额 = 日结到 W 的 ledger_daily + W 之后的分录，中间不能留下没有日结的空档
	through, err := store.LedgerRolledThrough(ctx, s.d.Pool)
	if err != nil {
		return nil, err
	}
	start := through.AddDays(1)
	if through.IsZero() {
		if start, err = store.LedgerFirstDay(ctx, s.d.Pool); err != nil {
			return nil, err
		}
	}
	if !start.IsZero() && start.Before(from) {
		return nil, model.BadRequest("日结必须连续：请从 %s 开始", start)
	}
	res := &RollupResult{From: from}
	for d := from; !to.Before(d); d = d.AddDays(1) {
		if res.Days >= maxRollupDays {
			break
		}
		var n int64
		err := db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
			var err error
			n, err = store.LedgerRollupDay(ctx, tx, d)
			return err
		})
		if err != nil {
			return res, fmt.Errorf("ledger: 日结 %s 失败：%w", d, err)
		}
		res.To = d
		res.Days++
		res.Entries += n
	}
	return res, nil
}
