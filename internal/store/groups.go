package store

import (
	"context"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
)

var groupUpdatable = updatable[model.MerchantGroup]("id", "created_at")

// GroupGet 按 ID 查询商户组（0 为默认组）。
func GroupGet(ctx context.Context, q db.Querier, id int64) (*model.MerchantGroup, error) {
	return getOne[model.MerchantGroup](ctx, q, `SELECT `+cols[model.MerchantGroup]()+` FROM merchant_groups WHERE id = $1`, id)
}

// GroupList 列出全部商户组（数量很少，不分页），按 sort、id 升序。
func GroupList(ctx context.Context, q db.Querier) ([]model.MerchantGroup, error) {
	return getAll[model.MerchantGroup](ctx, q, `SELECT `+cols[model.MerchantGroup]()+` FROM merchant_groups ORDER BY sort, id`)
}

// GroupInsert 插入商户组并回填 g（ID 为 0 时由序列分配；默认组 0 由迁移创建，不能经此插入）。
func GroupInsert(ctx context.Context, q db.Querier, g *model.MerchantGroup) error {
	row, err := getOne[model.MerchantGroup](ctx, q, `
		INSERT INTO merchant_groups (id, name, remark, sort, settings, created_at)
		VALUES (COALESCE($1, nextval(pg_get_serial_sequence('merchant_groups', 'id'))), $2, $3, $4, $5::jsonb, COALESCE($6, now()))
		RETURNING `+cols[model.MerchantGroup](),
		nullID(g.ID), g.Name, g.Remark, g.Sort, jsonOr(g.Settings, "{}"), nullTime(g.CreatedAt))
	if err != nil {
		return err
	}
	*g = *row
	return nil
}

// GroupUpdate 更新商户组的若干列（name / remark / sort / settings）。返回是否命中。
func GroupUpdate(ctx context.Context, q db.Querier, id int64, f Fields) (bool, error) {
	return updateFields(ctx, q, "merchant_groups", groupUpdatable, f, "", "id = ?", id)
}

// GroupDelete 删除商户组（其路由规则级联删除），返回是否命中。
// 默认组（id=0）不可删除；仍有商户引用时返回外键冲突错误（db.IsForeignKeyViolation）。
func GroupDelete(ctx context.Context, q db.Querier, id int64) (bool, error) {
	return hit(ctx, q, `DELETE FROM merchant_groups WHERE id = $1 AND id <> 0`, id)
}

// ---------------------------------------------------------------- group_pay_rules

// GroupRulesList 返回某商户组的全部支付规则，按支付方式 ID 升序。
func GroupRulesList(ctx context.Context, q db.Querier, groupID int64) ([]model.GroupPayRule, error) {
	return getAll[model.GroupPayRule](ctx, q,
		`SELECT `+cols[model.GroupPayRule]()+` FROM group_pay_rules WHERE group_id = $1 ORDER BY pay_type_id`, groupID)
}

// GroupRulesAll 返回全部商户组的支付规则（整表，供进程内缓存加载）。
func GroupRulesAll(ctx context.Context, q db.Querier) ([]model.GroupPayRule, error) {
	return getAll[model.GroupPayRule](ctx, q,
		`SELECT `+cols[model.GroupPayRule]()+` FROM group_pay_rules ORDER BY group_id, pay_type_id`)
}

// GroupRuleGet 查询某组某支付方式的规则；没有记录返回 (nil, nil)，语义为「自动 + 通道费率」。
func GroupRuleGet(ctx context.Context, q db.Querier, groupID int64, payTypeID int) (*model.GroupPayRule, error) {
	return optional(getOne[model.GroupPayRule](ctx, q,
		`SELECT `+cols[model.GroupPayRule]()+` FROM group_pay_rules WHERE group_id = $1 AND pay_type_id = $2`, groupID, payTypeID))
}

// GroupRuleUpsert 写入（存在则覆盖）一条支付规则。
func GroupRuleUpsert(ctx context.Context, q db.Querier, r *model.GroupPayRule) error {
	_, err := q.Exec(ctx, `
		INSERT INTO group_pay_rules (group_id, pay_type_id, mode, channel_id, roll_id, rate_bp)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (group_id, pay_type_id) DO UPDATE
		SET mode = EXCLUDED.mode, channel_id = EXCLUDED.channel_id, roll_id = EXCLUDED.roll_id, rate_bp = EXCLUDED.rate_bp`,
		r.GroupID, r.PayTypeID, r.Mode, r.ChannelID, r.RollID, r.RateBP)
	return err
}

// GroupRuleDelete 删除一条支付规则（恢复为自动），返回是否命中。
func GroupRuleDelete(ctx context.Context, q db.Querier, groupID int64, payTypeID int) (bool, error) {
	return hit(ctx, q, `DELETE FROM group_pay_rules WHERE group_id = $1 AND pay_type_id = $2`, groupID, payTypeID)
}
