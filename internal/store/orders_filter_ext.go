package store

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
)

// OrderFilterEx 在 OrderFilter 之上追加金额区间过滤（商户中心 / 后台的订单列表、合计与导出共用）。
// 金额条件只做范围内的二次过滤，仍需由 OrderFilter 的单号或 Created 时间范围命中索引。
type OrderFilterEx struct {
	OrderFilter
	AmountMin *money.Amount // 订单金额下限（含）；nil 不限
	AmountMax *money.Amount // 订单金额上限（含）；nil 不限
}

func (f *OrderFilterEx) where() *where {
	w := f.OrderFilter.where()
	if f.AmountMin != nil {
		w.add("amount >= ?", *f.AmountMin)
	}
	if f.AmountMax != nil {
		w.add("amount <= ?", *f.AmountMax)
	}
	return w
}

// OrderListEx 分页查询订单（支持金额区间）。
func OrderListEx(ctx context.Context, q db.Querier, f OrderFilterEx, p Page) ([]model.Order, int64, error) {
	return listPage[model.Order](ctx, q, cols[model.Order](), "orders", f.where(), f.order(), p)
}

// OrderCountCapped 按过滤条件计数，但最多数到 limit+1 行就停（大表上用来代替精确的 count(*)）。
// 返回值大于 limit 表示「超过 limit 条」，调用方据此显示「limit+」并标记总数不精确。
func OrderCountCapped(ctx context.Context, q db.Querier, f OrderFilterEx, limit int) (int64, error) {
	w := f.where()
	return scalar[int64](ctx, q, `SELECT count(*) FROM (SELECT 1 FROM orders`+w.sql()+` LIMIT `+w.next(limit+1)+`) t`, w.args...)
}

// OrderPageEx 只取一页订单（不计总数；总数用 OrderCountCapped / OrderSumEx 另算）。
func OrderPageEx(ctx context.Context, q db.Querier, f OrderFilterEx, p Page) ([]model.Order, error) {
	w := f.where()
	limit, offset := p.limitOffset()
	return getAll[model.Order](ctx, q, "SELECT "+cols[model.Order]()+" FROM orders"+w.sql()+f.order()+
		" LIMIT "+w.next(limit)+" OFFSET "+w.next(offset), w.args...)
}

// OrderSumEx 按过滤条件汇总订单数量与金额（支持金额区间）。
func OrderSumEx(ctx context.Context, q db.Querier, f OrderFilterEx) (*OrderSums, error) {
	w := f.where()
	return getOne[OrderSums](ctx, q, `
		SELECT count(*) AS count,
		       COALESCE(sum(amount), 0)::bigint AS amount,
		       COALESCE(sum(pay_amount), 0)::bigint AS pay_amount,
		       COALESCE(sum(merchant_amount), 0)::bigint AS merchant_amount,
		       COALESCE(sum(refunded), 0)::bigint AS refunded
		FROM orders`+w.sql(), w.args...)
}

// OrderEachEx 按过滤条件流式遍历订单（支持金额区间），最多 max 条（<=0 不限）。用法同 OrderEach。
func OrderEachEx(ctx context.Context, q db.Querier, f OrderFilterEx, max int, fn func(*model.Order) error) error {
	w := f.where()
	sql := "SELECT " + cols[model.Order]() + " FROM orders" + w.sql() + f.order() + " LIMIT " + w.next(maxLimit(max))
	rows, err := q.Query(ctx, sql, w.args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		o, err := pgx.RowToAddrOfStructByName[model.Order](rows)
		if err != nil {
			return err
		}
		if err := fn(o); err != nil {
			return err
		}
	}
	return rows.Err()
}
