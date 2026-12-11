package store

import (
	"context"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
)

// StatsAddPaidOrder 在支付成功的事务内同时累加 stats_daily（商户 × 通道 × 支付方式）与 stats_region_daily（商户 × 省份），
// 一条语句完成，不增加往返。day 取支付时间所在的业务日。
//
// 行锁顺序必须固定为 stats_daily → stats_region_daily，与校准时合并差额的 StatsApplyDelta / StatsRegionApplyDelta 一致，否则会死锁。
// 两个 INSERT 都写成 CTE、外层只是 SELECT：首次解析时按 CTE 书写顺序取锁；预备语句复用缓存计划时
// 先锁外层的范围表（这里没有表）再按 CTE 顺序取锁，两种路径的顺序相同。
// 不要把其中一个 INSERT 挪到外层——那样缓存计划会先锁外层的表，顺序就反了。
func StatsAddPaidOrder(ctx context.Context, q db.Querier, day model.Date, o *model.Order) error {
	_, err := q.Exec(ctx, `
		WITH d AS (
			INSERT INTO stats_daily (day, merchant_id, channel_id, pay_type_id, paid_count, paid_amount, merchant_amount, profit)
			VALUES ($1, $2, $3, $4, 1, $6, $7, $8)
			ON CONFLICT (day, merchant_id, channel_id, pay_type_id) DO UPDATE SET
				paid_count = stats_daily.paid_count + 1,
				paid_amount = stats_daily.paid_amount + EXCLUDED.paid_amount,
				merchant_amount = stats_daily.merchant_amount + EXCLUDED.merchant_amount,
				profit = stats_daily.profit + EXCLUDED.profit
		), r AS (
			INSERT INTO stats_region_daily (day, merchant_id, province, paid_count, paid_amount, merchant_amount, profit)
			VALUES ($1, $2, $5, 1, $6, $7, $8)
			ON CONFLICT (day, merchant_id, province) DO UPDATE SET
				paid_count = stats_region_daily.paid_count + 1,
				paid_amount = stats_region_daily.paid_amount + EXCLUDED.paid_amount,
				merchant_amount = stats_region_daily.merchant_amount + EXCLUDED.merchant_amount,
				profit = stats_region_daily.profit + EXCLUDED.profit
		)
		SELECT 1`,
		day, o.MerchantID, o.ChannelID, o.PayTypeID, o.Province, o.PayAmount, o.MerchantAmount, o.Profit)
	return err
}

// StatsAddRefundOrder 在退款成功的事务内同时累加 stats_daily 与 stats_region_daily 的退款笔数与金额（维度取原订单）。
// day 取退款成功时间所在的业务日。语句结构与表锁顺序的约束同 StatsAddPaidOrder。
func StatsAddRefundOrder(ctx context.Context, q db.Querier, day model.Date, o *model.Order, amount money.Amount) error {
	_, err := q.Exec(ctx, `
		WITH d AS (
			INSERT INTO stats_daily (day, merchant_id, channel_id, pay_type_id, refund_count, refund_amount)
			VALUES ($1, $2, $3, $4, 1, $6)
			ON CONFLICT (day, merchant_id, channel_id, pay_type_id) DO UPDATE SET
				refund_count = stats_daily.refund_count + 1,
				refund_amount = stats_daily.refund_amount + EXCLUDED.refund_amount
		), r AS (
			INSERT INTO stats_region_daily (day, merchant_id, province, refund_count, refund_amount)
			VALUES ($1, $2, $5, 1, $6)
			ON CONFLICT (day, merchant_id, province) DO UPDATE SET
				refund_count = stats_region_daily.refund_count + 1,
				refund_amount = stats_region_daily.refund_amount + EXCLUDED.refund_amount
		)
		SELECT 1`,
		day, o.MerchantID, o.ChannelID, o.PayTypeID, o.Province, amount)
	return err
}

// StatsRegionRaiseOrderCount 把某个业务日的创建订单数按（商户，省份）回填到 stats_region_daily，只增不减
// （未支付订单会被清理，重新统计时可能变小）。一条语句完成，返回被改写的行数。
func StatsRegionRaiseOrderCount(ctx context.Context, q db.Querier, day model.Date) (int64, error) {
	return execN(ctx, q, `
		INSERT INTO stats_region_daily AS s (day, merchant_id, province, order_count)
		SELECT $1, merchant_id, province, count(*)::int
		FROM orders WHERE created_at >= $2 AND created_at < $3
		GROUP BY merchant_id, province
		ON CONFLICT (day, merchant_id, province) DO UPDATE SET order_count = EXCLUDED.order_count
		WHERE s.order_count < EXCLUDED.order_count`,
		day, day.Time(), day.AddDays(1).Time())
}

// StatsRegionDriftDay 与 StatsDriftDay 相同，但对比的是地区统计 stats_region_daily（维度：商户，省份）。
func StatsRegionDriftDay(ctx context.Context, q db.Querier, day model.Date) ([]StatsDelta, error) {
	return statsDrift(ctx, q, statsDriftSQL("stats_region_daily", "merchant_id, province", "merchant_id, province"), day)
}

// StatsRegionApplyDelta 把差额以增量方式合并进 stats_region_daily，返回合并的行数。
// 与 StatsApplyDelta 在同一事务时必须在它之后调用（锁顺序 stats_daily → stats_region_daily，与入账语句一致）。
func StatsRegionApplyDelta(ctx context.Context, q db.Querier, day model.Date, deltas []StatsDelta) (int64, error) {
	for _, d := range deltas {
		if _, err := q.Exec(ctx, `
			INSERT INTO stats_region_daily AS s (day, merchant_id, province,
				paid_count, paid_amount, merchant_amount, profit, refund_count, refund_amount)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
			ON CONFLICT (day, merchant_id, province) DO UPDATE SET
				paid_count = s.paid_count + EXCLUDED.paid_count, paid_amount = s.paid_amount + EXCLUDED.paid_amount,
				merchant_amount = s.merchant_amount + EXCLUDED.merchant_amount, profit = s.profit + EXCLUDED.profit,
				refund_count = s.refund_count + EXCLUDED.refund_count, refund_amount = s.refund_amount + EXCLUDED.refund_amount`,
			day, d.MerchantID, d.Province, d.PaidCount, d.PaidAmount, d.MerchantAmount, d.Profit, d.RefundCount, d.RefundAmount); err != nil {
			return 0, err
		}
	}
	return int64(len(deltas)), nil
}

// StatsRegionFilter 是地区统计的查询条件；From / To 为闭区间业务日（必须给出），MerchantID 为 0 表示全部商户。
// 带 MerchantID 时命中 stats_region_daily_merchant_idx，否则按主键前缀 day 范围扫描。
type StatsRegionFilter struct {
	From       model.Date
	To         model.Date
	MerchantID int64
}

func (f *StatsRegionFilter) where() *where {
	var w where
	w.add("day >= ?", f.From)
	w.add("day <= ?", f.To)
	if f.MerchantID != 0 {
		w.add("merchant_id = ?", f.MerchantID)
	}
	return &w
}

// StatsRegionGroup 是某个省份的统计合计。
type StatsRegionGroup struct {
	Province int16 `db:"province" json:"province"`
	StatsSums
}

// StatsRegionByProvince 按省份汇总（成交金额降序；同额按省份代码升序）。只返回有数据的省份。
func StatsRegionByProvince(ctx context.Context, q db.Querier, f StatsRegionFilter) ([]StatsRegionGroup, error) {
	w := f.where()
	return getAll[StatsRegionGroup](ctx, q, `SELECT province, `+statsSumCols+` FROM stats_region_daily`+w.sql()+
		` GROUP BY province ORDER BY paid_amount DESC, province`, w.args...)
}
