package store

import (
	"context"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
)

// BalanceAdjustRequestClaim 登记一次后台调账的幂等键（balance_adjust_requests）。同一 request_id 已登记时不插入、
// 返回 false；并发的同一 request_id 会在主键上等到先到者的事务结束再判断。必须在调账事务内调用。
func BalanceAdjustRequestClaim(ctx context.Context, q db.Querier, r *model.BalanceAdjustRequest) (bool, error) {
	n, err := execN(ctx, q, `
		INSERT INTO balance_adjust_requests (request_id, merchant_id, direction, amount, operator, created_at)
		VALUES ($1, $2, $3, $4, $5, COALESCE($6, now()))
		ON CONFLICT (request_id) DO NOTHING`,
		r.RequestID, r.MerchantID, r.Direction, r.Amount, r.Operator, nullTime(r.CreatedAt))
	return n == 1, err
}

// BalanceAdjustRequestSetRecord 记下调账生成的余额流水。
func BalanceAdjustRequestSetRecord(ctx context.Context, q db.Querier, requestID string, recordID int64) error {
	_, err := q.Exec(ctx, `UPDATE balance_adjust_requests SET record_id = $2 WHERE request_id = $1`, requestID, recordID)
	return err
}

// BalanceAdjustRequestGet 按幂等键查询。
func BalanceAdjustRequestGet(ctx context.Context, q db.Querier, requestID string) (*model.BalanceAdjustRequest, error) {
	return getOne[model.BalanceAdjustRequest](ctx, q,
		`SELECT `+cols[model.BalanceAdjustRequest]()+` FROM balance_adjust_requests WHERE request_id = $1`, requestID)
}

// BalanceRecordGet 按 id 查询余额流水。
func BalanceRecordGet(ctx context.Context, q db.Querier, id int64) (*model.BalanceRecord, error) {
	return getOne[model.BalanceRecord](ctx, q, `SELECT `+cols[model.BalanceRecord]()+` FROM balance_records WHERE id = $1`, id)
}
