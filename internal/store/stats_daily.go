package store

import (
	"context"
	"fmt"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
)

// StatsAddPaid 在支付成功的事务内累加当日统计：paid_count+1，金额各自累加（行不存在则创建）。
// day 取支付时间所在的业务日（model.DateOf(paidAt)）。
func StatsAddPaid(ctx context.Context, q db.Querier, day model.Date, merchantID, channelID int64, payTypeID int, paidAmount, merchantAmount, profit money.Amount) error {
	_, err := q.Exec(ctx, `
		INSERT INTO stats_daily (day, merchant_id, channel_id, pay_type_id, paid_count, paid_amount, merchant_amount, profit)
		VALUES ($1, $2, $3, $4, 1, $5, $6, $7)
		ON CONFLICT (day, merchant_id, channel_id, pay_type_id) DO UPDATE SET
			paid_count = stats_daily.paid_count + 1,
			paid_amount = stats_daily.paid_amount + EXCLUDED.paid_amount,
			merchant_amount = stats_daily.merchant_amount + EXCLUDED.merchant_amount,
			profit = stats_daily.profit + EXCLUDED.profit`,
		day, merchantID, channelID, payTypeID, paidAmount, merchantAmount, profit)
	return err
}

// StatsAddRefund 在退款成功的事务内累加当日统计：refund_count+1，refund_amount 累加。
// day 取退款成功时间所在的业务日。
func StatsAddRefund(ctx context.Context, q db.Querier, day model.Date, merchantID, channelID int64, payTypeID int, amount money.Amount) error {
	_, err := q.Exec(ctx, `
		INSERT INTO stats_daily (day, merchant_id, channel_id, pay_type_id, refund_count, refund_amount)
		VALUES ($1, $2, $3, $4, 1, $5)
		ON CONFLICT (day, merchant_id, channel_id, pay_type_id) DO UPDATE SET
			refund_count = stats_daily.refund_count + 1,
			refund_amount = stats_daily.refund_amount + EXCLUDED.refund_amount`,
		day, merchantID, channelID, payTypeID, amount)
	return err
}

// StatsSetOrderCount 回填某日某维度的创建订单数（覆盖写，stats_rollup 任务配合 OrderCountByDay 使用）。
func StatsSetOrderCount(ctx context.Context, q db.Querier, day model.Date, merchantID, channelID int64, payTypeID int, count int) error {
	_, err := q.Exec(ctx, `
		INSERT INTO stats_daily (day, merchant_id, channel_id, pay_type_id, order_count)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (day, merchant_id, channel_id, pay_type_id) DO UPDATE SET order_count = EXCLUDED.order_count`,
		day, merchantID, channelID, payTypeID, count)
	return err
}

// StatsFilter 是报表查询条件；From / To 为闭区间的业务日，零值表示不限；其余零值字段不参与过滤。
// 带 MerchantID 时命中 stats_daily_merchant_idx，否则按主键前缀 day 范围扫描。
type StatsFilter struct {
	From       model.Date
	To         model.Date
	MerchantID int64
	ChannelID  int64
	PayTypeID  int
}

func (f *StatsFilter) where() *where {
	var w where
	if !f.From.IsZero() {
		w.add("day >= ?", f.From)
	}
	if !f.To.IsZero() {
		w.add("day <= ?", f.To)
	}
	if f.MerchantID != 0 {
		w.add("merchant_id = ?", f.MerchantID)
	}
	if f.ChannelID != 0 {
		w.add("channel_id = ?", f.ChannelID)
	}
	if f.PayTypeID != 0 {
		w.add("pay_type_id = ?", f.PayTypeID)
	}
	return &w
}

// StatsSums 是一组统计行的合计。
type StatsSums struct {
	OrderCount     int64        `db:"order_count" json:"order_count"`
	PaidCount      int64        `db:"paid_count" json:"paid_count"`
	PaidAmount     money.Amount `db:"paid_amount" json:"paid_amount"`
	MerchantAmount money.Amount `db:"merchant_amount" json:"merchant_amount"`
	Profit         money.Amount `db:"profit" json:"profit"`
	RefundCount    int64        `db:"refund_count" json:"refund_count"`
	RefundAmount   money.Amount `db:"refund_amount" json:"refund_amount"`
}

const statsSumCols = `
	COALESCE(sum(order_count), 0)::bigint AS order_count,
	COALESCE(sum(paid_count), 0)::bigint AS paid_count,
	COALESCE(sum(paid_amount), 0)::bigint AS paid_amount,
	COALESCE(sum(merchant_amount), 0)::bigint AS merchant_amount,
	COALESCE(sum(profit), 0)::bigint AS profit,
	COALESCE(sum(refund_count), 0)::bigint AS refund_count,
	COALESCE(sum(refund_amount), 0)::bigint AS refund_amount`

// StatsTotals 返回满足条件的统计合计（一行；没有数据时各项为 0）。
func StatsTotals(ctx context.Context, q db.Querier, f StatsFilter) (*StatsSums, error) {
	w := f.where()
	return getOne[StatsSums](ctx, q, `SELECT `+statsSumCols+` FROM stats_daily`+w.sql(), w.args...)
}

// StatsDay 是某一天的统计合计。
type StatsDay struct {
	Day model.Date `db:"day" json:"day"`
	StatsSums
}

// StatsByDay 按天汇总（升序）。只返回有数据的日期，缺失的日期由调用方补 0。
func StatsByDay(ctx context.Context, q db.Querier, f StatsFilter) ([]StatsDay, error) {
	w := f.where()
	return getAll[StatsDay](ctx, q, `SELECT day, `+statsSumCols+` FROM stats_daily`+w.sql()+` GROUP BY day ORDER BY day`, w.args...)
}

// StatsGroup 是按某个维度分组的统计合计，Key 为该维度的 ID。
type StatsGroup struct {
	Key int64 `db:"key" json:"key"`
	StatsSums
}

// 报表可用的分组维度。
const (
	StatsDimMerchant = "merchant_id"
	StatsDimChannel  = "channel_id"
	StatsDimPayType  = "pay_type_id"
)

var statsDims = map[string]bool{StatsDimMerchant: true, StatsDimChannel: true, StatsDimPayType: true}

// StatsGroupBy 按维度（merchant_id / channel_id / pay_type_id）分组汇总，按成交金额降序取前 limit 个（<=0 不限）。
// dim 不在白名单内时返回错误。
func StatsGroupBy(ctx context.Context, q db.Querier, f StatsFilter, dim string, limit int) ([]StatsGroup, error) {
	if !statsDims[dim] {
		return nil, fmt.Errorf("store: 不支持的统计维度 %q", dim)
	}
	w := f.where()
	// dim 来自白名单，可安全拼接
	sql := `SELECT ` + dim + `::bigint AS key, ` + statsSumCols + ` FROM stats_daily` + w.sql() +
		` GROUP BY ` + dim + ` ORDER BY paid_amount DESC, key LIMIT ` + w.next(maxLimit(limit))
	return getAll[StatsGroup](ctx, q, sql, w.args...)
}

// StatsDailyList 返回满足条件的原始统计行（按 day、merchant_id、channel_id、pay_type_id 升序），供导出与校准。
func StatsDailyList(ctx context.Context, q db.Querier, f StatsFilter) ([]model.StatsDaily, error) {
	w := f.where()
	return getAll[model.StatsDaily](ctx, q, `SELECT `+cols[model.StatsDaily]()+` FROM stats_daily`+w.sql()+
		` ORDER BY day, merchant_id, channel_id, pay_type_id`, w.args...)
}
