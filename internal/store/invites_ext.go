package store

import (
	"context"
	"time"

	"github.com/nodeloc/goepay/internal/db"
)

// InviteRebateDefer 把一条待入账返利的入账时间推迟到 at（仅待入账状态生效）。
func InviteRebateDefer(ctx context.Context, q db.Querier, id int64, at time.Time) (bool, error) {
	tag, err := q.Exec(ctx, `UPDATE invite_rebates SET settle_at = $2 WHERE id = $1 AND status = 0`, id, at)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}
