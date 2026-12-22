package stats

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/store"
)

// CalibrateGrace 是零点之后等待多久才校准昨日（给跨零点的支付成功事务留出提交时间）。
const CalibrateGrace = 20 * time.Minute

// RollupResult 是一次 Rollup 的结果。
type RollupResult struct {
	OrderCountRows int   `json:"order_count_rows"` // 回填下单数涉及的（日 × 商户 × 通道 × 支付方式）行数
	Calibrated     bool  `json:"calibrated"`       // 本次是否执行了昨日校准
	CalibratedRows int64 `json:"calibrated_rows"`  // 校准改写的行数（0 表示聚合与事实一致）
}

// Rollup 维护 stats_daily（stats_rollup 任务周期调用，可重复执行）：
//  1. 回填今天与昨天的创建订单数（order_count，只增不减）；
//  2. 每个业务日一次，用 orders / refunds 的事实校准昨日的成交与退款统计。
func (s *Service) Rollup(ctx context.Context) (*RollupResult, error) {
	res := &RollupResult{}
	today := s.today()
	yesterday := today.AddDays(-1)
	for _, day := range []model.Date{yesterday, today} {
		n, err := s.fillOrderCount(ctx, day)
		if err != nil {
			return res, fmt.Errorf("stats: 回填 %s 下单数失败：%w", day, err)
		}
		res.OrderCountRows += n
	}
	if s.d.Now().Sub(today.Time()) < CalibrateGrace {
		return res, nil
	}
	// 每个业务日只校准一次：用 Redis 标记去重；没有 Redis 时每次都校准（结果幂等，只是多一次聚合查询）。
	// 标记在校准成功之后才写：中途失败、超时或进程被杀，下一轮会重试（同时跑两次也由 Recalc 的 advisory lock 串行，结果一致）。
	marker := "stats:calibrated:" + yesterday.String()
	if s.d.Cache != nil {
		_, done, err := s.d.Cache.Get(ctx, marker)
		if err != nil {
			s.d.Logger.Warn("stats: 读取校准标记失败，本轮跳过校准", "err", err)
			return res, nil
		}
		if done {
			return res, nil
		}
	}
	rows, err := s.Recalc(ctx, yesterday)
	if err != nil {
		return res, fmt.Errorf("stats: 校准 %s 失败：%w", yesterday, err)
	}
	if s.d.Cache != nil {
		if err := s.d.Cache.Set(context.WithoutCancel(ctx), marker, "1", 48*time.Hour); err != nil {
			s.d.Logger.Warn("stats: 写入校准标记失败，下一轮会重复校准一次", "err", err)
		}
	}
	res.Calibrated, res.CalibratedRows = true, rows
	if rows > 0 {
		s.d.Logger.Warn("stats: 昨日统计与订单事实不一致，已校准", "day", yesterday.String(), "rows", rows)
	}
	return res, nil
}

// Recalc 用 orders / refunds 的事实校准某个业务日的成交与退款统计（stats_daily 与地区统计），返回改写的行数。
//
// 分两步，全程不加表锁、不阻塞支付成功事务：
//  1. 在 REPEATABLE READ 只读快照里同时读取订单事实与聚合表现值，算出两者的差额（大聚合都在这一步，不持有任何写锁）；
//  2. 在一个很短的事务里只把有差额的几行以「现值 + 差额」的方式合并（行锁，与入账的累加互不覆盖）。
//
// 入账事务在同一事务内改订单并累加统计，所以快照里两边同时包含或同时不包含某笔入账；快照之后提交的入账在第 2 步之前或之后
// 累加都不影响结果。同一时刻只允许一个校准（advisory lock），避免两次校准基于相同的快照把同一份差额合并两次。
func (s *Service) Recalc(ctx context.Context, day model.Date) (int64, error) {
	if day.IsZero() {
		return 0, model.BadRequest("请选择要重算的日期")
	}
	if s.today().Before(day) {
		return 0, model.BadRequest("不能重算未来的日期")
	}
	conn, err := s.d.Pool.Acquire(ctx)
	if err != nil {
		return 0, err
	}
	defer conn.Release()
	const lockSQL = `SELECT pg_advisory_lock(hashtextextended('goepay:stats_recalc:' || current_schema(), 0))`
	const unlockSQL = `SELECT pg_advisory_unlock(hashtextextended('goepay:stats_recalc:' || current_schema(), 0))`
	if _, err := conn.Exec(ctx, lockSQL); err != nil {
		return 0, err
	}
	defer func() {
		uctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = conn.Exec(uctx, unlockSQL)
	}()

	// 第 1 步：快照内算差额
	var daily, region []store.StatsDelta
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return 0, err
	}
	daily, err = store.StatsDriftDay(ctx, tx, day)
	if err == nil {
		region, err = store.StatsRegionDriftDay(ctx, tx, day)
	}
	if err != nil {
		_ = tx.Rollback(ctx)
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	if s.afterSnapshot != nil {
		s.afterSnapshot()
	}

	// 第 2 步：短事务合并差额（行锁顺序 stats_daily → stats_region_daily，与入账语句一致）
	var rows int64
	if len(daily)+len(region) > 0 {
		err = db.InTx(ctx, conn, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '5s'`); err != nil {
				return err
			}
			n, err := store.StatsApplyDelta(ctx, tx, day, daily)
			if err != nil {
				return err
			}
			m, err := store.StatsRegionApplyDelta(ctx, tx, day, region)
			rows = n + m
			return err
		})
		if err != nil {
			return 0, err
		}
	}
	if _, err := s.fillOrderCount(ctx, day); err != nil {
		return rows, err
	}
	return rows, nil
}

// fillOrderCount 把某天的创建订单数回填到聚合表（stats_daily 与地区统计 stats_region_daily），返回 stats_daily 涉及的行数。
func (s *Service) fillOrderCount(ctx context.Context, day model.Date) (int, error) {
	counts, err := store.OrderCountByDay(ctx, s.d.Pool, day)
	if err != nil {
		return 0, err
	}
	for _, c := range counts {
		if err := store.StatsRaiseOrderCount(ctx, s.d.Pool, day, c.MerchantID, c.ChannelID, c.PayTypeID, c.Count); err != nil {
			return 0, err
		}
	}
	if _, err := store.StatsRegionRaiseOrderCount(ctx, s.d.Pool, day); err != nil {
		return 0, err
	}
	return len(counts), nil
}

// freshenToday 在读报表前把今天的下单数回填一次（一分钟内最多一次；失败只记日志）。
func (s *Service) freshenToday(ctx context.Context, today model.Date) {
	if s.d.Cache != nil {
		ok, err := s.d.Cache.SetNX(ctx, "stats:fresh:"+today.String(), "1", time.Minute)
		if err != nil || !ok {
			return
		}
	}
	if _, err := s.fillOrderCount(ctx, today); err != nil {
		s.d.Logger.Warn("stats: 回填今日下单数失败", "err", err)
	}
}
