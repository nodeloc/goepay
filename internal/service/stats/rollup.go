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
	// 每个业务日只校准一次：用 Redis 标记去重；没有 Redis 时每次都校准（结果幂等，只是多一次表锁）
	marker := "stats:calibrated:" + yesterday.String()
	if s.d.Cache != nil {
		ok, err := s.d.Cache.SetNX(ctx, marker, "1", 48*time.Hour)
		if err != nil {
			s.d.Logger.Warn("stats: 读取校准标记失败，本轮跳过校准", "err", err)
			return res, nil
		}
		if !ok {
			return res, nil
		}
	}
	rows, err := s.Recalc(ctx, yesterday)
	if err != nil {
		if s.d.Cache != nil {
			_ = s.d.Cache.Del(ctx, marker) // 下一轮重试
		}
		return res, fmt.Errorf("stats: 校准 %s 失败：%w", yesterday, err)
	}
	res.Calibrated, res.CalibratedRows = true, rows
	if rows > 0 {
		s.d.Logger.Warn("stats: 昨日统计与订单事实不一致，已校准", "day", yesterday.String(), "rows", rows)
	}
	return res, nil
}

// Recalc 用 orders / refunds 的事实重算某个业务日的成交与退款统计，返回被改写的行数。
// 期间短暂持有 stats_daily 的表锁（阻塞支付成功事务里的统计累加，不阻塞读）。
func (s *Service) Recalc(ctx context.Context, day model.Date) (int64, error) {
	if day.IsZero() {
		return 0, model.BadRequest("请选择要重算的日期")
	}
	if s.today().Before(day) {
		return 0, model.BadRequest("不能重算未来的日期")
	}
	var rows int64
	err := db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
		n, err := store.StatsRecalcDay(ctx, tx, day)
		if err != nil {
			return err
		}
		// 地区统计在同一事务内校准（表锁顺序 stats_daily → stats_region_daily，与入账语句一致）
		m, err := store.StatsRegionRecalcDay(ctx, tx, day)
		rows = n + m
		return err
	})
	if err != nil {
		return 0, err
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
