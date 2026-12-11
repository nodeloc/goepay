package store

import (
	"context"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
)

// BalanceRecordInsert 写入一条余额流水并回填 r（不记凭证；在线业务的流水与凭证由 JournalPost 一并写入）。
func BalanceRecordInsert(ctx context.Context, q db.Querier, r *model.BalanceRecord) error {
	row, err := getOne[model.BalanceRecord](ctx, q, `
		INSERT INTO balance_records (merchant_id, direction, amount, balance_before, balance_after, biz_type, trade_no, remark, created_at, entry_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, COALESCE($9, now()), $10)
		RETURNING `+cols[model.BalanceRecord](),
		r.MerchantID, r.Direction, r.Amount, r.BalanceBefore, r.BalanceAfter, r.BizType, r.TradeNo, r.Remark, nullTime(r.CreatedAt), r.EntryID)
	if err != nil {
		return err
	}
	*r = *row
	return nil
}

// BalanceRecordFilter 是资金明细的过滤条件。
// 后台不带 MerchantID 的全量查询请务必带 Created 时间范围或 TradeNo。
type BalanceRecordFilter struct {
	MerchantID int64  // 命中 balance_records_merchant_idx
	TradeNo    string // 命中 balance_records_trade_idx
	BizType    string
	Direction  int16
	Created    TimeRange
}

// BalanceRecordList 分页查询余额流水，按 id 倒序。
func BalanceRecordList(ctx context.Context, q db.Querier, f BalanceRecordFilter, p Page) ([]model.BalanceRecord, int64, error) {
	var w where
	if f.MerchantID != 0 {
		w.add("merchant_id = ?", f.MerchantID)
	}
	if f.TradeNo != "" {
		w.add("trade_no = ?", f.TradeNo)
	}
	if f.BizType != "" {
		w.add("biz_type = ?", f.BizType)
	}
	if f.Direction != 0 {
		w.add("direction = ?", f.Direction)
	}
	w.timeRange("created_at", f.Created)
	return listPage[model.BalanceRecord](ctx, q, cols[model.BalanceRecord](), "balance_records", &w, " ORDER BY id DESC", p)
}

// BalanceRecordsByTradeNo 返回某业务单号关联的全部流水（按 id 升序）。
func BalanceRecordsByTradeNo(ctx context.Context, q db.Querier, tradeNo string) ([]model.BalanceRecord, error) {
	return getAll[model.BalanceRecord](ctx, q,
		`SELECT `+cols[model.BalanceRecord]()+` FROM balance_records WHERE trade_no = $1 AND trade_no <> '' ORDER BY id`, tradeNo)
}

// BalanceRecordsOfMerchant 返回某商户的全部流水（按 id 升序）。用于对账与测试，不要在请求路径上对大商户调用。
func BalanceRecordsOfMerchant(ctx context.Context, q db.Querier, merchantID int64) ([]model.BalanceRecord, error) {
	return getAll[model.BalanceRecord](ctx, q,
		`SELECT `+cols[model.BalanceRecord]()+` FROM balance_records WHERE merchant_id = $1 ORDER BY id`, merchantID)
}

// BalanceSums 是一段时间内的收支合计。
type BalanceSums struct {
	Income  money.Amount `db:"income" json:"income"`
	Expense money.Amount `db:"expense" json:"expense"`
}

// BalanceRecordSum 统计某商户在时间范围内的收入与支出合计。
func BalanceRecordSum(ctx context.Context, q db.Querier, merchantID int64, r TimeRange) (*BalanceSums, error) {
	var w where
	w.add("merchant_id = ?", merchantID)
	w.timeRange("created_at", r)
	return getOne[BalanceSums](ctx, q, `
		SELECT COALESCE(sum(amount) FILTER (WHERE direction = 1), 0)::bigint AS income,
		       COALESCE(sum(amount) FILTER (WHERE direction = 2), 0)::bigint AS expense
		FROM balance_records`+w.sql(), w.args...)
}
