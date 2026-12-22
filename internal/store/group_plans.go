package store

import (
	"context"
	"time"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
)

// ---------------------------------------------------------------- group_plans

// GroupPlanGet 查询某商户组的售卖配置；没有记录返回 (nil, nil)，语义为「不可购买」。
func GroupPlanGet(ctx context.Context, q db.Querier, groupID int64) (*model.GroupPlan, error) {
	return optional(getOne[model.GroupPlan](ctx, q,
		`SELECT `+cols[model.GroupPlan]()+` FROM group_plans WHERE group_id = $1`, groupID))
}

// GroupPlansAll 返回全部售卖配置（数量很少），按 sort、group_id 升序。
func GroupPlansAll(ctx context.Context, q db.Querier) ([]model.GroupPlan, error) {
	return getAll[model.GroupPlan](ctx, q, `SELECT `+cols[model.GroupPlan]()+` FROM group_plans ORDER BY sort, group_id`)
}

// GroupPlanUpsert 写入（存在则覆盖）一个商户组的售卖配置并回填 p。
func GroupPlanUpsert(ctx context.Context, q db.Querier, p *model.GroupPlan) error {
	row, err := getOne[model.GroupPlan](ctx, q, `
		INSERT INTO group_plans (group_id, buyable, price, duration_days, sort, description, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, now())
		ON CONFLICT (group_id) DO UPDATE
		SET buyable = EXCLUDED.buyable, price = EXCLUDED.price, duration_days = EXCLUDED.duration_days,
		    sort = EXCLUDED.sort, description = EXCLUDED.description, updated_at = now()
		RETURNING `+cols[model.GroupPlan](),
		p.GroupID, p.Buyable, p.Price, p.DurationDays, p.Sort, p.Description)
	if err != nil {
		return err
	}
	*p = *row
	return nil
}

// ---------------------------------------------------------------- merchant_group_terms

// GroupTermGet 查询商户买来的用户组；没有返回 (nil, nil)。
func GroupTermGet(ctx context.Context, q db.Querier, merchantID int64) (*model.GroupTerm, error) {
	return optional(getOne[model.GroupTerm](ctx, q,
		`SELECT `+cols[model.GroupTerm]()+` FROM merchant_group_terms WHERE merchant_id = $1`, merchantID))
}

// GroupTermGetForUpdate 查询并锁定（事务内；应先锁商户行）。没有返回 (nil, nil)。
func GroupTermGetForUpdate(ctx context.Context, q db.Querier, merchantID int64) (*model.GroupTerm, error) {
	return optional(getOne[model.GroupTerm](ctx, q,
		`SELECT `+cols[model.GroupTerm]()+` FROM merchant_group_terms WHERE merchant_id = $1 FOR UPDATE`, merchantID))
}

// GroupTermUpsert 写入（存在则覆盖）商户的用户组期限。
func GroupTermUpsert(ctx context.Context, q db.Querier, t *model.GroupTerm) error {
	_, err := q.Exec(ctx, `
		INSERT INTO merchant_group_terms (merchant_id, group_id, fallback_group_id, unit_price, unit_days, started_at, expire_at,
			paid_value, value_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, now())
		ON CONFLICT (merchant_id) DO UPDATE
		SET group_id = EXCLUDED.group_id, fallback_group_id = EXCLUDED.fallback_group_id, unit_price = EXCLUDED.unit_price,
		    unit_days = EXCLUDED.unit_days, started_at = EXCLUDED.started_at, expire_at = EXCLUDED.expire_at,
		    paid_value = EXCLUDED.paid_value, value_at = EXCLUDED.value_at, updated_at = now()`,
		t.MerchantID, t.GroupID, t.FallbackGroupID, t.UnitPrice, t.UnitDays, t.StartedAt, t.ExpireAt, t.PaidValue, t.ValueAt)
	return err
}

// GroupTermDelete 删除商户的用户组期限，返回是否命中。
func GroupTermDelete(ctx context.Context, q db.Querier, merchantID int64) (bool, error) {
	return hit(ctx, q, `DELETE FROM merchant_group_terms WHERE merchant_id = $1`, merchantID)
}

// GroupTermsDue 返回已到期的期限所属的商户 ID（按到期时间升序，最多 limit 个）。
func GroupTermsDue(ctx context.Context, q db.Querier, now time.Time, limit int) ([]int64, error) {
	return int64List(ctx, q, `
		SELECT merchant_id FROM merchant_group_terms
		WHERE expire_at IS NOT NULL AND expire_at <= $1 ORDER BY expire_at LIMIT $2`, now, maxLimit(limit))
}

// MerchantSetGroup 修改商户所属的用户组，返回是否命中。
func MerchantSetGroup(ctx context.Context, q db.Querier, merchantID, groupID int64) (bool, error) {
	return hit(ctx, q, `UPDATE merchants SET group_id = $2, updated_at = now() WHERE id = $1`, merchantID, groupID)
}

// ---------------------------------------------------------------- group_orders

// GroupOrderInsert 写入一条用户组购买记录并回填 o。(merchant_id, request_id) 重复返回唯一冲突错误。
func GroupOrderInsert(ctx context.Context, q db.Querier, o *model.GroupOrder) error {
	row, err := getOne[model.GroupOrder](ctx, q, `
		INSERT INTO group_orders (order_no, merchant_id, kind, group_id, group_name, from_group_id, periods, unit_price,
			duration_days, credit, amount, expire_before, expire_after, request_id, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, COALESCE($15, now()))
		RETURNING `+cols[model.GroupOrder](),
		o.OrderNo, o.MerchantID, o.Kind, o.GroupID, o.GroupName, o.FromGroupID, o.Periods, o.UnitPrice,
		o.DurationDays, o.Credit, o.Amount, o.ExpireBefore, o.ExpireAfter, o.RequestID, nullTime(o.CreatedAt))
	if err != nil {
		return err
	}
	*o = *row
	return nil
}

// GroupOrderGetByRequest 按幂等键查询；没有返回 (nil, nil)。
func GroupOrderGetByRequest(ctx context.Context, q db.Querier, merchantID int64, requestID string) (*model.GroupOrder, error) {
	return optional(getOne[model.GroupOrder](ctx, q,
		`SELECT `+cols[model.GroupOrder]()+` FROM group_orders WHERE merchant_id = $1 AND request_id = $2`, merchantID, requestID))
}

// GroupOrderFilter 是用户组购买记录的过滤条件。
type GroupOrderFilter struct {
	MerchantID int64
	GroupID    int64
	Kind       *int16
	Created    TimeRange
}

// GroupOrderList 分页查询用户组购买记录，按创建时间倒序。
func GroupOrderList(ctx context.Context, q db.Querier, f GroupOrderFilter, p Page) ([]model.GroupOrder, int64, error) {
	var w where
	if f.MerchantID != 0 {
		w.add("merchant_id = ?", f.MerchantID)
	}
	if f.GroupID != 0 {
		w.add("group_id = ?", f.GroupID)
	}
	if f.Kind != nil {
		w.add("kind = ?", *f.Kind)
	}
	w.timeRange("created_at", f.Created)
	return listPage[model.GroupOrder](ctx, q, cols[model.GroupOrder](), "group_orders", &w,
		" ORDER BY created_at DESC, order_no DESC", p)
}
