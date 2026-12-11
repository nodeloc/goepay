package store

import (
	"context"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
)

// 退款与分账联动的归属记录（migrations/0010_refund_safety.sql）：退款最终失败时据此撤销这笔退款引起的分账变动。

// PSReturnsClaim 把分账单上尚未归属的退款联动回退单归到退款 refundNo 名下（退款事务 A 内调用），返回条数。
func PSReturnsClaim(ctx context.Context, q db.Querier, shareNo, refundNo string) (int64, error) {
	return execN(ctx, q, `
		UPDATE ps_returns SET refund_no = $2
		WHERE share_no = $1 AND source = $3 AND refund_no = ''`, shareNo, refundNo, model.PSReturnByRefund)
}

// PSReturnsDisown 把尚未归属的回退单标记为「退款未生成、已补偿」（'-'），之后不会再被任何退款认领。
func PSReturnsDisown(ctx context.Context, q db.Querier, returnNos []string) error {
	if len(returnNos) == 0 {
		return nil
	}
	_, err := q.Exec(ctx, `UPDATE ps_returns SET refund_no = '-' WHERE return_no = ANY($1) AND refund_no = ''`, returnNos)
	return err
}

// PSReturnsByRefund 返回归属于某退款单的回退单（命中 ps_returns_refund_idx），按创建时间升序。
func PSReturnsByRefund(ctx context.Context, q db.Querier, refundNo string) ([]model.PSReturn, error) {
	return getAll[model.PSReturn](ctx, q,
		`SELECT `+cols[model.PSReturn]()+` FROM ps_returns WHERE refund_no = $1 ORDER BY created_at, return_no`, refundNo)
}

// PSRefundAdjustInsert 记录退款事务 A 对一个分账明细的调低。
func PSRefundAdjustInsert(ctx context.Context, q db.Querier, a *model.PSRefundAdjust) error {
	_, err := q.Exec(ctx, `
		INSERT INTO ps_refund_adjusts (refund_no, item_id, share_no, amount, reserved, item_status, ps_status)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		a.RefundNo, a.ItemID, a.ShareNo, a.Amount, a.Reserved, a.ItemStatus, a.PSStatus)
	return err
}

// PSRefundAdjustsPending 返回某退款尚未恢复的调低记录。
func PSRefundAdjustsPending(ctx context.Context, q db.Querier, refundNo string) ([]model.PSRefundAdjust, error) {
	return getAll[model.PSRefundAdjust](ctx, q, `
		SELECT `+cols[model.PSRefundAdjust]()+` FROM ps_refund_adjusts
		WHERE refund_no = $1 AND NOT restored ORDER BY item_id`, refundNo)
}

// PSRefundAdjustsDone 把某退款的调低记录标记为已处理（已恢复或已改为冲回）。
func PSRefundAdjustsDone(ctx context.Context, q db.Querier, refundNo string) error {
	_, err := q.Exec(ctx, `UPDATE ps_refund_adjusts SET restored = true WHERE refund_no = $1`, refundNo)
	return err
}
