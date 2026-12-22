package store

import (
	"context"
	"time"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
)

// transferUpdatable 是 TransferUpdate 的白名单：不含金额与状态。
var transferUpdatable = map[string]bool{"api_order_no": true, "result": true, "remark": true, "confirm_package": true}

// TransferGet 按平台转账单号查询。
func TransferGet(ctx context.Context, q db.Querier, bizNo string) (*model.Transfer, error) {
	return getOne[model.Transfer](ctx, q, `SELECT `+cols[model.Transfer]()+` FROM transfers WHERE biz_no = $1`, bizNo)
}

// TransferGetForUpdate 查询并锁定转账单（事务内使用）。
func TransferGetForUpdate(ctx context.Context, q db.Querier, bizNo string) (*model.Transfer, error) {
	return getOne[model.Transfer](ctx, q, `SELECT `+cols[model.Transfer]()+` FROM transfers WHERE biz_no = $1 FOR UPDATE`, bizNo)
}

// TransferGetByOutBizNo 按（商户，商户转账单号）查询——代付的幂等键（命中 transfers_merchant_out_uq）。
func TransferGetByOutBizNo(ctx context.Context, q db.Querier, merchantID int64, outBizNo string) (*model.Transfer, error) {
	if outBizNo == "" {
		return nil, ErrNotFound
	}
	return getOne[model.Transfer](ctx, q,
		`SELECT `+cols[model.Transfer]()+` FROM transfers WHERE merchant_id = $1 AND out_biz_no = $2 AND out_biz_no <> ''`, merchantID, outBizNo)
}

// TransferInsert 插入转账单并回填 t。(merchant_id, out_biz_no) 或 biz_no 重复时原样返回唯一冲突错误。
func TransferInsert(ctx context.Context, q db.Querier, t *model.Transfer) error {
	row, err := getOne[model.Transfer](ctx, q, `
		INSERT INTO transfers (
			biz_no, out_biz_no, merchant_id, pay_type, channel_id, account, name, amount, cost_amount,
			status, api_order_no, source, remark, result, created_at, paid_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, COALESCE($15, now()), $16)
		RETURNING `+cols[model.Transfer](),
		t.BizNo, t.OutBizNo, t.MerchantID, t.PayType, t.ChannelID, t.Account, t.Name, t.Amount, t.CostAmount,
		t.Status, t.APIOrderNo, t.Source, t.Remark, t.Result, nullTime(t.CreatedAt), t.PaidAt)
	if err != nil {
		return err
	}
	*t = *row
	return nil
}

// TransferMarkSuccess 把处理中的转账置为成功。仅 status=0 时命中；apiOrderNo / result 为空时保留原值。
func TransferMarkSuccess(ctx context.Context, q db.Querier, bizNo, apiOrderNo, result string, paidAt time.Time) (bool, error) {
	return hit(ctx, q, `
		UPDATE transfers SET status = 1, paid_at = $4, confirm_package = '',
			api_order_no = CASE WHEN $2 <> '' THEN $2 ELSE api_order_no END,
			result = CASE WHEN $3 <> '' THEN $3 ELSE result END
		WHERE biz_no = $1 AND status = 0`, bizNo, apiOrderNo, truncate(result, 500), paidAt)
}

// TransferMarkFailed 把处理中的转账置为失败并记录原因。仅 status=0 时命中（退回余额由调用方在同一事务内完成）。
func TransferMarkFailed(ctx context.Context, q db.Querier, bizNo, result string) (bool, error) {
	return hit(ctx, q, `UPDATE transfers SET status = 2, result = $2, confirm_package = '' WHERE biz_no = $1 AND status = 0`, bizNo, truncate(result, 500))
}

// TransferUpdate 更新转账单的非资金列（api_order_no / result / remark / confirm_package）。返回是否命中。
func TransferUpdate(ctx context.Context, q db.Querier, bizNo string, f Fields) (bool, error) {
	return updateFields(ctx, q, "transfers", transferUpdatable, f, "", "biz_no = ?", bizNo)
}

// TransferUpdateProcessing 同 TransferUpdate，但只在转账仍处理中时命中：查询到「处理中」的答复可能晚于终态写入，不能覆盖终态的结果。
func TransferUpdateProcessing(ctx context.Context, q db.Querier, bizNo string, f Fields) (bool, error) {
	return updateFields(ctx, q, "transfers", transferUpdatable, f, "", "biz_no = ? AND status = 0", bizNo)
}

// TransfersProcessing 返回 olderThan 之前创建、仍在处理中的转账（transfer_query 任务用，走 transfers_pending_idx）。
// 各通道轮流取、同一通道内最久没查过的在前，理由同 RefundsProcessing；查询前用 TransferTouchChecked 记下时间。
func TransfersProcessing(ctx context.Context, q db.Querier, olderThan time.Time, limit int) ([]PendingRef, error) {
	return getAll[PendingRef](ctx, q, `
		SELECT no, channel_id FROM (
			SELECT biz_no AS no, channel_id, COALESCE(checked_at, created_at) AS seen,
			       row_number() OVER (PARTITION BY channel_id ORDER BY COALESCE(checked_at, created_at), biz_no) AS rn
			FROM transfers WHERE status = 0 AND created_at < $1
		) x ORDER BY rn, seen, no LIMIT $2`, olderThan, maxLimit(limit))
}

// TransferTouchChecked 记录开始向上游查询一笔转账的时间（轮转用）。
func TransferTouchChecked(ctx context.Context, q db.Querier, bizNo string, at time.Time) error {
	_, err := q.Exec(ctx, `UPDATE transfers SET checked_at = $2 WHERE biz_no = $1 AND status = 0`, bizNo, at)
	return err
}

// TransferFilter 是代付记录的过滤条件；零值字段不参与过滤。
// MerchantID 是指针：指向 0 表示「平台发起」，nil 表示不限（此时请传 Created 时间范围）。
type TransferFilter struct {
	MerchantID *int64 // 命中 transfers_merchant_idx
	BizNo      string
	OutBizNo   string
	ChannelID  int64
	PayType    string
	Account    string // 精确匹配
	Status     *int16
	Source     *int16
	Created    TimeRange
}

// TransferList 分页查询转账单，按创建时间倒序。
func TransferList(ctx context.Context, q db.Querier, f TransferFilter, p Page) ([]model.Transfer, int64, error) {
	var w where
	if f.BizNo != "" {
		w.add("biz_no = ?", f.BizNo)
	}
	if f.MerchantID != nil {
		w.add("merchant_id = ?", *f.MerchantID)
	}
	if f.OutBizNo != "" {
		w.add("out_biz_no = ?", f.OutBizNo)
	}
	if f.ChannelID != 0 {
		w.add("channel_id = ?", f.ChannelID)
	}
	if f.PayType != "" {
		w.add("pay_type = ?", f.PayType)
	}
	if f.Account != "" {
		w.add("account = ?", f.Account)
	}
	if f.Status != nil {
		w.add("status = ?", *f.Status)
	}
	if f.Source != nil {
		w.add("source = ?", *f.Source)
	}
	w.timeRange("created_at", f.Created)
	return listPage[model.Transfer](ctx, q, cols[model.Transfer](), "transfers", &w, " ORDER BY created_at DESC, biz_no DESC", p)
}
