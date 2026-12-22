package store

import (
	"context"
	"time"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
)

// RefundGet 按平台退款单号查询。
func RefundGet(ctx context.Context, q db.Querier, refundNo string) (*model.Refund, error) {
	return getOne[model.Refund](ctx, q, `SELECT `+cols[model.Refund]()+` FROM refunds WHERE refund_no = $1`, refundNo)
}

// RefundGetForUpdate 查询并锁定退款行（事务内使用）。
func RefundGetForUpdate(ctx context.Context, q db.Querier, refundNo string) (*model.Refund, error) {
	return getOne[model.Refund](ctx, q, `SELECT `+cols[model.Refund]()+` FROM refunds WHERE refund_no = $1 FOR UPDATE`, refundNo)
}

// RefundGetByOutRefundNo 按（商户，商户退款单号）查询——退款的幂等键（命中 refunds_merchant_out_uq）。
func RefundGetByOutRefundNo(ctx context.Context, q db.Querier, merchantID int64, outRefundNo string) (*model.Refund, error) {
	return getOne[model.Refund](ctx, q,
		`SELECT `+cols[model.Refund]()+` FROM refunds WHERE merchant_id = $1 AND out_refund_no = $2`, merchantID, outRefundNo)
}

// RefundsByTradeNo 返回某订单的全部退款（命中 refunds_trade_no_idx），按创建时间升序。
func RefundsByTradeNo(ctx context.Context, q db.Querier, tradeNo string) ([]model.Refund, error) {
	return getAll[model.Refund](ctx, q,
		`SELECT `+cols[model.Refund]()+` FROM refunds WHERE trade_no = $1 ORDER BY created_at, refund_no`, tradeNo)
}

// RefundInsert 插入退款单并回填 r。(merchant_id, out_refund_no) 或 refund_no 重复时原样返回唯一冲突错误。
func RefundInsert(ctx context.Context, q db.Querier, r *model.Refund) error {
	row, err := getOne[model.Refund](ctx, q, `
		INSERT INTO refunds (
			refund_no, out_refund_no, trade_no, merchant_id, amount, deduct_amount, status,
			api_refund_no, source, operator, err_msg, created_at, finished_at, reason
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, COALESCE($12, now()), $13, $14)
		RETURNING `+cols[model.Refund](),
		r.RefundNo, r.OutRefundNo, r.TradeNo, r.MerchantID, r.Amount, r.DeductAmount, r.Status,
		r.APIRefundNo, r.Source, r.Operator, r.ErrMsg, nullTime(r.CreatedAt), r.FinishedAt, r.Reason)
	if err != nil {
		return err
	}
	*r = *row
	return nil
}

// RefundMarkSuccess 把状态为 from（处理中 / 异常待人工）的退款置为成功。仅 status=from 时命中；apiRefundNo 为空时保留原值。
func RefundMarkSuccess(ctx context.Context, q db.Querier, refundNo, apiRefundNo string, from int16, at time.Time) (bool, error) {
	return hit(ctx, q, `
		UPDATE refunds SET status = 1, finished_at = $3, err_msg = '',
			api_refund_no = CASE WHEN $2 <> '' THEN $2 ELSE api_refund_no END
		WHERE refund_no = $1 AND status = $4`, refundNo, apiRefundNo, at, from)
}

// RefundMarkFailed 把状态为 from（处理中 / 异常待人工）的退款置为失败并记录原因。仅 status=from 时命中。
func RefundMarkFailed(ctx context.Context, q db.Querier, refundNo, errMsg string, from int16, at time.Time) (bool, error) {
	return hit(ctx, q, `
		UPDATE refunds SET status = 2, finished_at = $3, err_msg = $2
		WHERE refund_no = $1 AND status = $4`, refundNo, truncate(errMsg, 500), at, from)
}

// RefundMarkAbnormal 把处理中的退款置为异常待人工并记录原因（不结束：finished_at 仍为空）。仅 status=0 时命中；
// apiRefundNo 为空时保留原值。
func RefundMarkAbnormal(ctx context.Context, q db.Querier, refundNo, apiRefundNo, errMsg string) (bool, error) {
	return hit(ctx, q, `
		UPDATE refunds SET status = 3, err_msg = $3,
			api_refund_no = CASE WHEN $2 <> '' THEN $2 ELSE api_refund_no END
		WHERE refund_no = $1 AND status = 0`, refundNo, apiRefundNo, truncate(errMsg, 500))
}

// RefundSetAPIRefundNo 在退款仍处理中时记录上游退款单号（上游已受理但结果未知）。返回是否命中。
func RefundSetAPIRefundNo(ctx context.Context, q db.Querier, refundNo, apiRefundNo string) (bool, error) {
	return hit(ctx, q, `UPDATE refunds SET api_refund_no = $2 WHERE refund_no = $1 AND status = 0`, refundNo, apiRefundNo)
}

// PendingRef 是一笔等待向上游查询结果的单据（退款 / 代付）及其通道。
type PendingRef struct {
	No        string `db:"no"`
	ChannelID int64  `db:"channel_id"`
}

// RefundsProcessing 返回 olderThan 之前创建、仍在处理中的退款（refund_query 任务用，走 refunds_pending_idx）。
//
// 各通道轮流取（每个通道的第 1 笔、第 2 笔……），同一通道内最久没查过的在前（没查过的按创建时间）。
// 因此某个通道积压再多也不会占满名额，查不出结果的老单据也不会一直排在最前面；调用方查询前用 RefundTouchChecked 记下时间。
func RefundsProcessing(ctx context.Context, q db.Querier, olderThan time.Time, limit int) ([]PendingRef, error) {
	return getAll[PendingRef](ctx, q, `
		SELECT no, channel_id FROM (
			SELECT r.refund_no AS no, o.channel_id, COALESCE(r.checked_at, r.created_at) AS seen,
			       row_number() OVER (PARTITION BY o.channel_id ORDER BY COALESCE(r.checked_at, r.created_at), r.refund_no) AS rn
			FROM refunds r JOIN orders o ON o.trade_no = r.trade_no
			WHERE r.status = 0 AND r.created_at < $1
		) x ORDER BY rn, seen, no LIMIT $2`, olderThan, maxLimit(limit))
}

// RefundTouchChecked 记录开始向上游查询一笔退款的时间（轮转用）。
func RefundTouchChecked(ctx context.Context, q db.Querier, refundNo string, at time.Time) error {
	_, err := q.Exec(ctx, `UPDATE refunds SET checked_at = $2 WHERE refund_no = $1 AND status = 0`, refundNo, at)
	return err
}

// RefundFilter 是退款列表的过滤条件；零值字段不参与过滤。
// 不带单号/商户的查询请传 Created 时间范围（命中 refunds_created_idx）。
type RefundFilter struct {
	MerchantID  int64
	RefundNo    string
	OutRefundNo string
	TradeNo     string // 命中 refunds_trade_no_idx
	Status      *int16
	Statuses    []int16 // 状态在其中之一（与 Status 同时给出时两者都要满足）
	Source      *int16
	Created     TimeRange
	Sort        string // created_at / amount，前缀 - 为降序；默认 -created_at
}

var refundSorts = map[string]string{"created_at": "created_at", "amount": "amount"}

// RefundList 分页查询退款。
func RefundList(ctx context.Context, q db.Querier, f RefundFilter, p Page) ([]model.Refund, int64, error) {
	var w where
	if f.RefundNo != "" {
		w.add("refund_no = ?", f.RefundNo)
	}
	if f.MerchantID != 0 {
		w.add("merchant_id = ?", f.MerchantID)
	}
	if f.OutRefundNo != "" {
		w.add("out_refund_no = ?", f.OutRefundNo)
	}
	if f.TradeNo != "" {
		w.add("trade_no = ?", f.TradeNo)
	}
	if f.Status != nil {
		w.add("status = ?", *f.Status)
	}
	if len(f.Statuses) > 0 {
		w.add("status = ANY(?)", f.Statuses)
	}
	if f.Source != nil {
		w.add("source = ?", *f.Source)
	}
	w.timeRange("created_at", f.Created)
	return listPage[model.Refund](ctx, q, cols[model.Refund](), "refunds", &w,
		orderBy(f.Sort, refundSorts, "created_at DESC")+", refund_no DESC", p)
}
