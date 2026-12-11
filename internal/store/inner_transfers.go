package store

import (
	"context"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
)

// InnerTransferInsert 写入一笔站内转账并回填 t。(from_id, request_id) 重复返回唯一冲突错误。
func InnerTransferInsert(ctx context.Context, q db.Querier, t *model.InnerTransfer) error {
	row, err := getOne[model.InnerTransfer](ctx, q, `
		INSERT INTO inner_transfers (transfer_no, from_id, to_id, amount, fee, request_id, remark, client_ip, trade_date, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, COALESCE($10, now()))
		RETURNING `+cols[model.InnerTransfer](),
		t.TransferNo, t.FromID, t.ToID, t.Amount, t.Fee, t.RequestID, t.Remark, t.ClientIP, t.TradeDate, nullTime(t.CreatedAt))
	if err != nil {
		return err
	}
	*t = *row
	return nil
}

// InnerTransferGet 按转账单号查询。
func InnerTransferGet(ctx context.Context, q db.Querier, transferNo string) (*model.InnerTransfer, error) {
	return getOne[model.InnerTransfer](ctx, q,
		`SELECT `+cols[model.InnerTransfer]()+` FROM inner_transfers WHERE transfer_no = $1`, transferNo)
}

// InnerTransferGetByRequest 按付款方的幂等键查询；没有返回 (nil, nil)。
func InnerTransferGetByRequest(ctx context.Context, q db.Querier, fromID int64, requestID string) (*model.InnerTransfer, error) {
	return optional(getOne[model.InnerTransfer](ctx, q,
		`SELECT `+cols[model.InnerTransfer]()+` FROM inner_transfers WHERE from_id = $1 AND request_id = $2`, fromID, requestID))
}

// InnerTransferDaySum 返回付款方在某业务日已转出的金额合计（不含手续费）。
// 调用方应已锁定付款方的商户行，保证合计与随后的插入之间没有并发转账。
func InnerTransferDaySum(ctx context.Context, q db.Querier, fromID int64, day model.Date) (money.Amount, error) {
	return scalar[money.Amount](ctx, q,
		`SELECT COALESCE(sum(amount), 0)::bigint FROM inner_transfers WHERE from_id = $1 AND trade_date = $2`, fromID, day)
}

// InnerTransferFilter 是站内转账列表的过滤条件；零值字段不参与过滤。
type InnerTransferFilter struct {
	MerchantID int64 // 付款方或收款方为该商户（商户中心用）
	FromID     int64
	ToID       int64
	TransferNo string
	Created    TimeRange
}

// InnerTransferList 分页查询站内转账，按创建时间倒序。
func InnerTransferList(ctx context.Context, q db.Querier, f InnerTransferFilter, p Page) ([]model.InnerTransfer, int64, error) {
	var w where
	if f.MerchantID != 0 {
		w.add("(from_id = ? OR to_id = ?)", f.MerchantID, f.MerchantID)
	}
	if f.FromID != 0 {
		w.add("from_id = ?", f.FromID)
	}
	if f.ToID != 0 {
		w.add("to_id = ?", f.ToID)
	}
	if f.TransferNo != "" {
		w.add("transfer_no = ?", f.TransferNo)
	}
	w.timeRange("created_at", f.Created)
	return listPage[model.InnerTransfer](ctx, q, cols[model.InnerTransfer](), "inner_transfers", &w,
		" ORDER BY created_at DESC, transfer_no DESC", p)
}

// InnerTransferSums 是站内转账的合计。
type InnerTransferSums struct {
	Count  int64        `db:"count" json:"count"`
	Amount money.Amount `db:"amount" json:"amount"`
	Fee    money.Amount `db:"fee" json:"fee"`
}

// InnerTransferSum 按过滤条件统计笔数、金额与手续费合计。
func InnerTransferSum(ctx context.Context, q db.Querier, f InnerTransferFilter) (*InnerTransferSums, error) {
	var w where
	if f.MerchantID != 0 {
		w.add("(from_id = ? OR to_id = ?)", f.MerchantID, f.MerchantID)
	}
	if f.FromID != 0 {
		w.add("from_id = ?", f.FromID)
	}
	if f.ToID != 0 {
		w.add("to_id = ?", f.ToID)
	}
	if f.TransferNo != "" {
		w.add("transfer_no = ?", f.TransferNo)
	}
	w.timeRange("created_at", f.Created)
	return getOne[InnerTransferSums](ctx, q, `
		SELECT count(*) AS count, COALESCE(sum(amount), 0)::bigint AS amount, COALESCE(sum(fee), 0)::bigint AS fee
		FROM inner_transfers`+w.sql(), w.args...)
}
