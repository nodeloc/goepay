package store

import (
	"context"
	"time"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
)

// 邀请返利相关的 SQL：推广码、归属商户的一次性邀请码、邀请关系、返利明细。
// 邀请关系以 merchants.parent_id 为准，invite_relations 只是附加信息。

// ---------------------------------------------------------------- referral_codes

// ReferralCodeGet 查询商户的推广码；没有返回 (nil, nil)。
func ReferralCodeGet(ctx context.Context, q db.Querier, merchantID int64) (*model.ReferralCode, error) {
	return optional(getOne[model.ReferralCode](ctx, q,
		`SELECT `+cols[model.ReferralCode]()+` FROM referral_codes WHERE merchant_id = $1`, merchantID))
}

// ReferralCodeGetByCode 按推广码查询；没有返回 (nil, nil)。
func ReferralCodeGetByCode(ctx context.Context, q db.Querier, code string) (*model.ReferralCode, error) {
	return optional(getOne[model.ReferralCode](ctx, q,
		`SELECT `+cols[model.ReferralCode]()+` FROM referral_codes WHERE code = $1`, code))
}

// ReferralCodeInsert 为商户写入推广码；商户已有推广码时不覆盖（返回 false）。推广码与他人重复返回唯一冲突错误。
func ReferralCodeInsert(ctx context.Context, q db.Querier, merchantID int64, code string) (bool, error) {
	return hit(ctx, q,
		`INSERT INTO referral_codes (merchant_id, code) VALUES ($1, $2) ON CONFLICT (merchant_id) DO NOTHING`, merchantID, code)
}

// ---------------------------------------------------------------- invite_codes（归属商户）

// InviteInsertOwned 新增一个归属于 ownerID 的未使用邀请码。
func InviteInsertOwned(ctx context.Context, q db.Querier, code string, ownerID int64) (*model.InviteCode, error) {
	return getOne[model.InviteCode](ctx, q,
		`INSERT INTO invite_codes (code, owner_id) VALUES ($1, $2) RETURNING `+cols[model.InviteCode](), code, ownerID)
}

// InviteListByOwner 分页查询某商户名下的邀请码，按 id 倒序。
func InviteListByOwner(ctx context.Context, q db.Querier, ownerID int64, p Page) ([]model.InviteCode, int64, error) {
	var w where
	w.add("owner_id = ?", ownerID)
	return listPage[model.InviteCode](ctx, q, cols[model.InviteCode](), "invite_codes", &w, " ORDER BY id DESC", p)
}

// InviteUnusedCountByOwner 返回某商户名下未使用的邀请码数量。
func InviteUnusedCountByOwner(ctx context.Context, q db.Querier, ownerID int64) (int64, error) {
	return scalar[int64](ctx, q, `SELECT count(*) FROM invite_codes WHERE owner_id = $1 AND status = 0`, ownerID)
}

// InviteDeleteOwned 删除某商户名下一个未使用的邀请码，返回是否命中。
func InviteDeleteOwned(ctx context.Context, q db.Querier, id, ownerID int64) (bool, error) {
	return hit(ctx, q, `DELETE FROM invite_codes WHERE id = $1 AND owner_id = $2 AND status = 0`, id, ownerID)
}

// ---------------------------------------------------------------- 邀请关系

// MerchantParent 是商户的邀请人与注册时间。
type MerchantParent struct {
	ParentID  int64     `db:"parent_id"`
	CreatedAt time.Time `db:"created_at"`
}

// MerchantParentGet 读取商户的邀请人（0 = 没有）与注册时间。
func MerchantParentGet(ctx context.Context, q db.Querier, merchantID int64) (*MerchantParent, error) {
	return getOne[MerchantParent](ctx, q, `SELECT parent_id, created_at FROM merchants WHERE id = $1`, merchantID)
}

// MerchantSetParent 设置商户的邀请人（0 = 解除），返回是否命中。onlyIfNone 为 true 时仅在尚无邀请人时生效。
func MerchantSetParent(ctx context.Context, q db.Querier, merchantID, parentID int64, onlyIfNone bool) (bool, error) {
	if onlyIfNone {
		return hit(ctx, q,
			`UPDATE merchants SET parent_id = $2, updated_at = now() WHERE id = $1 AND parent_id = 0`, merchantID, parentID)
	}
	return hit(ctx, q, `UPDATE merchants SET parent_id = $2, updated_at = now() WHERE id = $1`, merchantID, parentID)
}

// MerchantChildCount 返回某商户邀请的商户数量。
func MerchantChildCount(ctx context.Context, q db.Querier, parentID int64) (int64, error) {
	return scalar[int64](ctx, q, `SELECT count(*) FROM merchants WHERE parent_id = $1`, parentID)
}

// InviteRelationGetForUpdate 查询并锁定邀请关系的附加信息；没有返回 (nil, nil)。
func InviteRelationGetForUpdate(ctx context.Context, q db.Querier, inviteeID int64) (*model.InviteRelation, error) {
	return optional(getOne[model.InviteRelation](ctx, q,
		`SELECT `+cols[model.InviteRelation]()+` FROM invite_relations WHERE invitee_id = $1 FOR UPDATE`, inviteeID))
}

// InviteRelationSet 写入（存在则覆盖）邀请关系的附加信息；邀请人变化时累计返利清零。
func InviteRelationSet(ctx context.Context, q db.Querier, r *model.InviteRelation) error {
	_, err := q.Exec(ctx, `
		INSERT INTO invite_relations (invitee_id, inviter_id, source, bound_at, rebate_total)
		VALUES ($1, $2, $3, $4, 0)
		ON CONFLICT (invitee_id) DO UPDATE
		SET source = EXCLUDED.source, bound_at = EXCLUDED.bound_at,
		    rebate_total = CASE WHEN invite_relations.inviter_id = EXCLUDED.inviter_id THEN invite_relations.rebate_total ELSE 0 END,
		    inviter_id = EXCLUDED.inviter_id`,
		r.InviteeID, r.InviterID, r.Source, r.BoundAt)
	return err
}

// InviteRelationEnsure 在没有记录时补一行（历史数据），已有记录不动。
func InviteRelationEnsure(ctx context.Context, q db.Querier, r *model.InviteRelation) error {
	_, err := q.Exec(ctx, `
		INSERT INTO invite_relations (invitee_id, inviter_id, source, bound_at, rebate_total)
		VALUES ($1, $2, $3, $4, 0) ON CONFLICT (invitee_id) DO NOTHING`,
		r.InviteeID, r.InviterID, r.Source, r.BoundAt)
	return err
}

// InviteRelationAddTotal 调整累计返利净额（delta 可为负；结果不会小于 0）。
func InviteRelationAddTotal(ctx context.Context, q db.Querier, inviteeID int64, delta money.Amount) error {
	_, err := q.Exec(ctx,
		`UPDATE invite_relations SET rebate_total = GREATEST(rebate_total + $2, 0) WHERE invitee_id = $1`, inviteeID, delta)
	return err
}

// InviteRelationDelete 删除邀请关系的附加信息。
func InviteRelationDelete(ctx context.Context, q db.Querier, inviteeID int64) error {
	_, err := q.Exec(ctx, `DELETE FROM invite_relations WHERE invitee_id = $1`, inviteeID)
	return err
}

// InviteeRow 是「邀请关系」列表的一行：被邀请商户的摘要 + 关系附加信息。
type InviteeRow struct {
	ID          int64        `db:"id" json:"id"`
	ParentID    int64        `db:"parent_id" json:"parent_id"`
	Email       *string      `db:"email" json:"email"`
	Phone       *string      `db:"phone" json:"phone"`
	Status      int16        `db:"status" json:"status"`
	CreatedAt   time.Time    `db:"created_at" json:"created_at"`
	Source      int16        `db:"source" json:"source"`
	BoundAt     *time.Time   `db:"bound_at" json:"bound_at"`
	RebateTotal money.Amount `db:"rebate_total" json:"rebate_total"`
}

// InviteeFilter 是邀请关系列表的过滤条件。
type InviteeFilter struct {
	InviterID int64
	InviteeID int64
}

// InviteeList 分页查询邀请关系（parent_id 非 0 的商户），按被邀请商户 ID 倒序。
func InviteeList(ctx context.Context, q db.Querier, f InviteeFilter, p Page) ([]InviteeRow, int64, error) {
	var w where
	if f.InviterID != 0 {
		w.add("m.parent_id = ?", f.InviterID)
	} else {
		w.add("m.parent_id <> 0")
	}
	if f.InviteeID != 0 {
		w.add("m.id = ?", f.InviteeID)
	}
	const sel = `m.id, m.parent_id, m.email, m.phone, m.status, m.created_at,
		COALESCE(r.source, 0)::smallint AS source, r.bound_at, COALESCE(r.rebate_total, 0)::bigint AS rebate_total`
	const from = `merchants m LEFT JOIN invite_relations r ON r.invitee_id = m.id AND r.inviter_id = m.parent_id`
	return listPage[InviteeRow](ctx, q, sel, from, &w, " ORDER BY m.id DESC", p)
}

// ---------------------------------------------------------------- invite_rebates

// InviteRebateInsert 写入一条返利并回填 r；(kind, trade_no) 已存在时不写入，返回 false。
func InviteRebateInsert(ctx context.Context, q db.Querier, r *model.InviteRebate) (bool, error) {
	row, err := optional(getOne[model.InviteRebate](ctx, q, `
		INSERT INTO invite_rebates (inviter_id, invitee_id, kind, trade_no, order_amount, base_amount, rate_bp, amount,
			status, settle_at, remark, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, COALESCE($12, now()))
		ON CONFLICT (kind, trade_no) DO NOTHING
		RETURNING `+cols[model.InviteRebate](),
		r.InviterID, r.InviteeID, r.Kind, r.TradeNo, r.OrderAmount, r.BaseAmount, r.RateBP, r.Amount,
		r.Status, r.SettleAt, r.Remark, nullTime(r.CreatedAt)))
	if err != nil || row == nil {
		return false, err
	}
	*r = *row
	return true, nil
}

// InviteRebateGet 按 ID 查询返利。
func InviteRebateGet(ctx context.Context, q db.Querier, id int64) (*model.InviteRebate, error) {
	return getOne[model.InviteRebate](ctx, q, `SELECT `+cols[model.InviteRebate]()+` FROM invite_rebates WHERE id = $1`, id)
}

// InviteRebateGetForUpdate 按 ID 查询并锁定返利（事务内）。
func InviteRebateGetForUpdate(ctx context.Context, q db.Querier, id int64) (*model.InviteRebate, error) {
	return getOne[model.InviteRebate](ctx, q,
		`SELECT `+cols[model.InviteRebate]()+` FROM invite_rebates WHERE id = $1 FOR UPDATE`, id)
}

// InviteRebateGetByTradeForUpdate 按业务单号查询并锁定返利；没有返回 (nil, nil)。
func InviteRebateGetByTradeForUpdate(ctx context.Context, q db.Querier, kind int16, tradeNo string) (*model.InviteRebate, error) {
	return optional(getOne[model.InviteRebate](ctx, q,
		`SELECT `+cols[model.InviteRebate]()+` FROM invite_rebates WHERE kind = $1 AND trade_no = $2 FOR UPDATE`, kind, tradeNo))
}

// InviteRebateAddReversal 登记一次退款冲回：累加已处理的退款金额与应冲回金额；
// 尚未入账且已全部冲回的返利直接置为「已取消」。应冲回金额有变化时清空欠款标记（debt_at），
// 让扣回任务按新的金额重新评估（仍然扣不到时会再次告警）。
func InviteRebateAddReversal(ctx context.Context, q db.Querier, id int64, refundDelta, reverseDelta money.Amount) error {
	_, err := q.Exec(ctx, `
		UPDATE invite_rebates
		SET refunded_base = refunded_base + $2, reversed = reversed + $3,
		    status = CASE WHEN status = 0 AND reversed + $3 >= amount THEN 2 ELSE status END,
		    remark = CASE WHEN status = 0 AND reversed + $3 >= amount THEN '入账前订单已全额退款' ELSE remark END,
		    debt_at = CASE WHEN $3 > 0 THEN NULL ELSE debt_at END
		WHERE id = $1`, id, refundDelta, reverseDelta)
	return err
}

// InviteRebateMarkSettled 把待入账的返利置为已入账（入账时已扣除当时的应冲回金额）。返回是否命中。
func InviteRebateMarkSettled(ctx context.Context, q db.Querier, id int64, at time.Time) (bool, error) {
	return hit(ctx, q, `
		UPDATE invite_rebates SET status = 1, settled_at = $2, reversed_applied = reversed
		WHERE id = $1 AND status = 0`, id, at)
}

// InviteRebateMarkCanceled 取消一条待入账的返利。返回是否命中。
func InviteRebateMarkCanceled(ctx context.Context, q db.Querier, id int64, remark string) (bool, error) {
	return hit(ctx, q, `UPDATE invite_rebates SET status = 2, remark = $2 WHERE id = $1 AND status = 0`, id, remark)
}

// InviteRebateApplyClaw 登记一次扣回：已入账返利的冲回金额中，本次从邀请人余额实际扣回了 taken（可以为 0）。
// 扣清（reversed_applied 追平 reversed）时清空欠款标记；仍有欠款时把 debt_at 记为首次发现的时间 at（已有则保留）。
// 返回是否命中（返利须为已入账，且尚未扣回的金额不小于 taken）。
func InviteRebateApplyClaw(ctx context.Context, q db.Querier, id int64, taken money.Amount, at time.Time) (bool, error) {
	return hit(ctx, q, `
		UPDATE invite_rebates
		SET reversed_applied = reversed_applied + $2,
		    debt_at = CASE WHEN reversed_applied + $2 >= reversed THEN NULL ELSE COALESCE(debt_at, $3) END
		WHERE id = $1 AND status = 1 AND $2 >= 0 AND reversed - reversed_applied >= $2 AND reversed > reversed_applied`,
		id, taken, at)
}

// InviteRebateDueIDs 返回到达入账时间的待入账返利 ID（按入账时间升序）。
func InviteRebateDueIDs(ctx context.Context, q db.Querier, now time.Time, limit int) ([]int64, error) {
	return int64List(ctx, q,
		`SELECT id FROM invite_rebates WHERE status = 0 AND settle_at <= $1 ORDER BY settle_at, id LIMIT $2`, now, maxLimit(limit))
}

// InviteRebateClawIDs 返回已入账、还有冲回金额未扣回、且此刻值得处理的返利 ID：
// 尚未评估过的（debt_at 为空），或已标记欠款但邀请人余额已经转正、可以继续扣回的。
// 已标记欠款且邀请人仍然没有余额的不返回——否则它们每一轮都占着队列前面的位置，挡住后面新产生的冲回。
func InviteRebateClawIDs(ctx context.Context, q db.Querier, limit int) ([]int64, error) {
	return int64List(ctx, q, `
		SELECT r.id FROM invite_rebates r
		WHERE r.status = 1 AND r.reversed > r.reversed_applied
		  AND (r.debt_at IS NULL OR EXISTS (SELECT 1 FROM merchants m WHERE m.id = r.inviter_id AND m.balance > 0))
		ORDER BY r.id LIMIT $1`, maxLimit(limit))
}

// InviteRebateDebtSum 返回已入账返利上尚未扣回的冲回金额合计（邀请人欠平台的返利款）与涉及的返利条数。
// inviterID 为 0 表示全站。
func InviteRebateDebtSum(ctx context.Context, q db.Querier, inviterID int64) (total money.Amount, n int64, err error) {
	err = q.QueryRow(ctx, `
		SELECT COALESCE(sum(reversed - reversed_applied), 0)::bigint, count(*)
		FROM invite_rebates
		WHERE status = 1 AND reversed > reversed_applied AND debt_at IS NOT NULL AND ($1 = 0 OR inviter_id = $1)`,
		inviterID).Scan(&total, &n)
	return total, n, err
}

// InviteRebateFilter 是返利明细的过滤条件。
type InviteRebateFilter struct {
	InviterID int64
	InviteeID int64
	Kind      *int16
	Status    *int16
	TradeNo   string
	Created   TimeRange
}

func inviteRebateWhere(f InviteRebateFilter) *where {
	var w where
	if f.InviterID != 0 {
		w.add("inviter_id = ?", f.InviterID)
	}
	if f.InviteeID != 0 {
		w.add("invitee_id = ?", f.InviteeID)
	}
	if f.Kind != nil {
		w.add("kind = ?", *f.Kind)
	}
	if f.Status != nil {
		w.add("status = ?", *f.Status)
	}
	if f.TradeNo != "" {
		w.add("trade_no = ?", f.TradeNo)
	}
	w.timeRange("created_at", f.Created)
	return &w
}

// InviteRebateList 分页查询返利明细，按 id 倒序。
func InviteRebateList(ctx context.Context, q db.Querier, f InviteRebateFilter, p Page) ([]model.InviteRebate, int64, error) {
	return listPage[model.InviteRebate](ctx, q, cols[model.InviteRebate](), "invite_rebates", inviteRebateWhere(f), " ORDER BY id DESC", p)
}

// InviteRebateSums 是返利合计（净额 = 返利金额 − 应冲回金额）。
type InviteRebateSums struct {
	Pending money.Amount `db:"pending" json:"pending"` // 待入账
	Settled money.Amount `db:"settled" json:"settled"` // 已入账
}

// InviteRebateSum 按过滤条件统计待入账与已入账的返利净额。
func InviteRebateSum(ctx context.Context, q db.Querier, f InviteRebateFilter) (*InviteRebateSums, error) {
	w := inviteRebateWhere(f)
	return getOne[InviteRebateSums](ctx, q, `
		SELECT COALESCE(sum(amount - reversed) FILTER (WHERE status = 0), 0)::bigint AS pending,
		       COALESCE(sum(amount - reversed) FILTER (WHERE status = 1), 0)::bigint AS settled
		FROM invite_rebates`+w.sql(), w.args...)
}
