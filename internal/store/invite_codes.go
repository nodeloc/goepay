package store

import (
	"context"
	"time"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
)

// InviteInsert 新增一个未使用的邀请码并返回。邀请码重复返回唯一冲突错误。
func InviteInsert(ctx context.Context, q db.Querier, code string) (*model.InviteCode, error) {
	return getOne[model.InviteCode](ctx, q,
		`INSERT INTO invite_codes (code) VALUES ($1) RETURNING `+cols[model.InviteCode](), code)
}

// InviteGetByCode 按邀请码查询。
func InviteGetByCode(ctx context.Context, q db.Querier, code string) (*model.InviteCode, error) {
	return getOne[model.InviteCode](ctx, q, `SELECT `+cols[model.InviteCode]()+` FROM invite_codes WHERE code = $1`, code)
}

// InviteUse 原子地核销邀请码：仅未使用时命中，并发注册只有一个成功。应与创建商户在同一事务内调用。
func InviteUse(ctx context.Context, q db.Querier, code string, usedBy int64, at time.Time) (bool, error) {
	return hit(ctx, q, `
		UPDATE invite_codes SET status = 1, used_by = $2, used_at = $3
		WHERE code = $1 AND status = 0`, code, usedBy, at)
}

// InviteList 分页查询邀请码，按 id 倒序；status 非 nil 时按状态过滤。
func InviteList(ctx context.Context, q db.Querier, status *int16, p Page) ([]model.InviteCode, int64, error) {
	var w where
	if status != nil {
		w.add("status = ?", *status)
	}
	return listPage[model.InviteCode](ctx, q, cols[model.InviteCode](), "invite_codes", &w, " ORDER BY id DESC", p)
}

// InviteDelete 删除邀请码，返回是否命中。
func InviteDelete(ctx context.Context, q db.Querier, id int64) (bool, error) {
	return hit(ctx, q, `DELETE FROM invite_codes WHERE id = $1`, id)
}
