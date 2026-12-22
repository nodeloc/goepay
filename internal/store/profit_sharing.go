package store

import (
	"context"
	"strings"
	"time"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
)

// 分账：接收方（ps_receivers）、分账单（ps_orders / ps_order_items）、分账回退（ps_returns）。
// 账号、姓名列为密文原值，加解密在 service 层。

// ---------------------------------------------------------------- 接收方

// 接收方创建后只允许改这些列：通道、子通道、适用商户、配置方、账号类型、账号、姓名都不可变（订单快照靠接收方 ID 回查）。
var psReceiverUpdatable = map[string]bool{
	"bearer": true, "relation": true, "rate_bp": true, "min_amount": true, "status": true, "remark": true,
}

// PSReceiverGet 按 ID 查询接收方（含已软删除的）。
func PSReceiverGet(ctx context.Context, q db.Querier, id int64) (*model.PSReceiver, error) {
	return getOne[model.PSReceiver](ctx, q, `SELECT `+cols[model.PSReceiver]()+` FROM ps_receivers WHERE id = $1`, id)
}

// PSReceiverGetForUpdate 查询并锁定接收方行（事务内使用）。
func PSReceiverGetForUpdate(ctx context.Context, q db.Querier, id int64) (*model.PSReceiver, error) {
	return getOne[model.PSReceiver](ctx, q, `SELECT `+cols[model.PSReceiver]()+` FROM ps_receivers WHERE id = $1 FOR UPDATE`, id)
}

// PSReceiversActive 返回全部已启用、未删除的接收方（供进程内缓存整表加载），按 id 升序。
func PSReceiversActive(ctx context.Context, q db.Querier) ([]model.PSReceiver, error) {
	return getAll[model.PSReceiver](ctx, q, `
		SELECT `+cols[model.PSReceiver]()+` FROM ps_receivers WHERE status = 1 AND deleted_at IS NULL ORDER BY id`)
}

// PSReceiversByIDs 按 ID 批量查询接收方（含已停用、已软删除的），按 id 升序。
func PSReceiversByIDs(ctx context.Context, q db.Querier, ids []int64) ([]model.PSReceiver, error) {
	if len(ids) == 0 {
		return []model.PSReceiver{}, nil
	}
	return getAll[model.PSReceiver](ctx, q,
		`SELECT `+cols[model.PSReceiver]()+` FROM ps_receivers WHERE id = ANY($1) ORDER BY id`, ids)
}

// PSReceiversOfChannel 返回某通道下未删除的全部接收方（命中 ps_receivers_channel_idx），按 id 升序。
func PSReceiversOfChannel(ctx context.Context, q db.Querier, channelID int64) ([]model.PSReceiver, error) {
	return getAll[model.PSReceiver](ctx, q, `
		SELECT `+cols[model.PSReceiver]()+` FROM ps_receivers WHERE channel_id = $1 AND deleted_at IS NULL ORDER BY id`, channelID)
}

// PSReceiverInsert 插入接收方并回填 r。
func PSReceiverInsert(ctx context.Context, q db.Querier, r *model.PSReceiver) error {
	row, err := getOne[model.PSReceiver](ctx, q, `
		INSERT INTO ps_receivers (
			channel_id, sub_channel_id, merchant_id, owner, bearer, account_type, account, account_mask, name, relation,
			rate_bp, min_amount, status, remark, created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, COALESCE($15, now()), COALESCE($15, now()))
		RETURNING `+cols[model.PSReceiver](),
		r.ChannelID, r.SubChannelID, r.MerchantID, r.Owner, r.Bearer, r.AccountType, r.Account, r.AccountMask, r.Name, r.Relation,
		r.RateBP, r.MinAmount, r.Status, r.Remark, nullTime(r.CreatedAt))
	if err != nil {
		return err
	}
	*r = *row
	return nil
}

// PSReceiverUpdate 更新接收方的可变列（承担方、关系、比例、最低金额、状态、备注）并刷新 updated_at。
// 已软删除的不命中。
func PSReceiverUpdate(ctx context.Context, q db.Querier, id int64, f Fields) (bool, error) {
	return updateFields(ctx, q, "ps_receivers", psReceiverUpdatable, f, "updated_at", "id = ? AND deleted_at IS NULL", id)
}

// PSReceiverSoftDelete 软删除接收方（同时置为停用）。返回是否命中。
func PSReceiverSoftDelete(ctx context.Context, q db.Querier, id int64, at time.Time) (bool, error) {
	return hit(ctx, q, `
		UPDATE ps_receivers SET deleted_at = $2, status = 0, updated_at = $2 WHERE id = $1 AND deleted_at IS NULL`, id, at)
}

// PSReceiverOpenItems 返回仍有多少张未终结的分账单（待分账 / 处理中 / 失败待处理）引用了该接收方。
func PSReceiverOpenItems(ctx context.Context, q db.Querier, receiverID int64) (int64, error) {
	return scalar[int64](ctx, q, `
		SELECT count(*) FROM ps_order_items i JOIN ps_orders o ON o.share_no = i.share_no
		WHERE i.receiver_id = $1 AND o.status IN (0, 1, 3)`, receiverID)
}

// PSReceiverFilter 是接收方列表的过滤条件；零值字段不参与过滤。
type PSReceiverFilter struct {
	ChannelID    int64
	SubChannelID *int64
	MerchantID   *int64 // 适用商户；指向 0 表示只看「全部商户」的
	Owner        *int16
	Status       *int16
	Keyword      string // 模糊匹配账号掩码与备注；纯数字时同时精确匹配 ID
}

// PSReceiverList 分页查询未删除的接收方，按 id 倒序。
func PSReceiverList(ctx context.Context, q db.Querier, f PSReceiverFilter, p Page) ([]model.PSReceiver, int64, error) {
	var w where
	w.add("deleted_at IS NULL")
	if f.ChannelID != 0 {
		w.add("channel_id = ?", f.ChannelID)
	}
	if f.SubChannelID != nil {
		w.add("sub_channel_id = ?", *f.SubChannelID)
	}
	if f.MerchantID != nil {
		w.add("merchant_id = ?", *f.MerchantID)
	}
	if f.Owner != nil {
		w.add("owner = ?", *f.Owner)
	}
	if f.Status != nil {
		w.add("status = ?", *f.Status)
	}
	if kw := strings.TrimSpace(f.Keyword); kw != "" {
		w.add("(id::text = ? OR account_mask ILIKE ? OR remark ILIKE ?)", kw, likePattern(kw), likePattern(kw))
	}
	return listPage[model.PSReceiver](ctx, q, cols[model.PSReceiver](), "ps_receivers", &w, " ORDER BY id DESC", p)
}

// ---------------------------------------------------------------- 分账单

var psOrderUpdatable = updatable[model.PSOrder]("share_no", "trade_no", "merchant_id", "channel_id", "sub_channel_id",
	"channel_mode", "order_amount", "created_at", "updated_at")

var psItemUpdatable = map[string]bool{
	"amount": true, "reserved": true, "returned": true, "in_return": true, "status": true, "err_msg": true,
	"short": true, "owed": true, "owed_merchant": true, "resettled": true,
}

// PSOrderInsert 插入分账单。订单已有分账单（trade_no 或 share_no 冲突）时不插入、返回 inserted=false——
// 这是「同一订单只生成一张分账单」的最后一道闸门。
func PSOrderInsert(ctx context.Context, q db.Querier, p *model.PSOrder) (inserted bool, err error) {
	return hit(ctx, q, `
		INSERT INTO ps_orders (
			share_no, trade_no, merchant_id, channel_id, sub_channel_id, channel_mode, order_amount, amount, reserved,
			status, finish_status, err_msg, due_at, finished_at, created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, COALESCE($15, now()), COALESCE($15, now()))
		ON CONFLICT DO NOTHING`,
		p.ShareNo, p.TradeNo, p.MerchantID, p.ChannelID, p.SubChannelID, p.ChannelMode, p.OrderAmount, p.Amount, p.Reserved,
		p.Status, p.FinishStatus, p.ErrMsg, p.DueAt, p.FinishedAt, nullTime(p.CreatedAt))
}

// PSOrderGet 按分账单号查询。
func PSOrderGet(ctx context.Context, q db.Querier, shareNo string) (*model.PSOrder, error) {
	return getOne[model.PSOrder](ctx, q, `SELECT `+cols[model.PSOrder]()+` FROM ps_orders WHERE share_no = $1`, shareNo)
}

// PSOrderGetForUpdate 查询并锁定分账单（事务内使用；需要同时锁订单时先锁订单）。
func PSOrderGetForUpdate(ctx context.Context, q db.Querier, shareNo string) (*model.PSOrder, error) {
	return getOne[model.PSOrder](ctx, q, `SELECT `+cols[model.PSOrder]()+` FROM ps_orders WHERE share_no = $1 FOR UPDATE`, shareNo)
}

// PSOrderGetByTradeNo 按订单号查询分账单（命中 trade_no 唯一索引）。
func PSOrderGetByTradeNo(ctx context.Context, q db.Querier, tradeNo string) (*model.PSOrder, error) {
	return getOne[model.PSOrder](ctx, q, `SELECT `+cols[model.PSOrder]()+` FROM ps_orders WHERE trade_no = $1`, tradeNo)
}

// PSOrderUpdate 更新分账单的若干列并刷新 updated_at。返回是否命中。
func PSOrderUpdate(ctx context.Context, q db.Querier, shareNo string, f Fields) (bool, error) {
	return updateFields(ctx, q, "ps_orders", psOrderUpdatable, f, "updated_at", "share_no = ?", shareNo)
}

// PSOrderItemInsert 插入一条分账明细并回填 it。
func PSOrderItemInsert(ctx context.Context, q db.Querier, it *model.PSOrderItem) error {
	row, err := getOne[model.PSOrderItem](ctx, q, `
		INSERT INTO ps_order_items (
			share_no, receiver_id, owner, bearer, account_type, account, account_mask, name, relation, rate_bp,
			amount, reserved, status, err_msg
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
		RETURNING `+cols[model.PSOrderItem](),
		it.ShareNo, it.ReceiverID, it.Owner, it.Bearer, it.AccountType, it.Account, it.AccountMask, it.Name, it.Relation, it.RateBP,
		it.Amount, it.Reserved, it.Status, it.ErrMsg)
	if err != nil {
		return err
	}
	*it = *row
	return nil
}

// PSOrderItems 返回分账单的全部明细，按 id 升序。
func PSOrderItems(ctx context.Context, q db.Querier, shareNo string) ([]model.PSOrderItem, error) {
	return getAll[model.PSOrderItem](ctx, q,
		`SELECT `+cols[model.PSOrderItem]()+` FROM ps_order_items WHERE share_no = $1 ORDER BY id`, shareNo)
}

// PSOrderItemsOf 批量返回多张分账单的明细（列表页用），按 share_no、id 升序。
func PSOrderItemsOf(ctx context.Context, q db.Querier, shareNos []string) ([]model.PSOrderItem, error) {
	if len(shareNos) == 0 {
		return []model.PSOrderItem{}, nil
	}
	return getAll[model.PSOrderItem](ctx, q,
		`SELECT `+cols[model.PSOrderItem]()+` FROM ps_order_items WHERE share_no = ANY($1) ORDER BY share_no, id`, shareNos)
}

// PSOrderItemGet 按 ID 查询分账明细。
func PSOrderItemGet(ctx context.Context, q db.Querier, id int64) (*model.PSOrderItem, error) {
	return getOne[model.PSOrderItem](ctx, q, `SELECT `+cols[model.PSOrderItem]()+` FROM ps_order_items WHERE id = $1`, id)
}

// PSOrderItemUpdate 更新分账明细的金额 / 状态类列。返回是否命中。
func PSOrderItemUpdate(ctx context.Context, q db.Querier, id int64, f Fields) (bool, error) {
	return updateFields(ctx, q, "ps_order_items", psItemUpdatable, f, "", "id = ?", id)
}

// PSOrdersDue 返回到期待发起的分账单号（命中 ps_orders_due_idx），按到期时间升序。
func PSOrdersDue(ctx context.Context, q db.Querier, now time.Time, limit int) ([]string, error) {
	return strList(ctx, q, `SELECT share_no FROM ps_orders WHERE status = 0 AND due_at <= $1 ORDER BY due_at LIMIT $2`, now, maxLimit(limit))
}

// PSOrdersProcessing 返回 submittedBefore 之前发起、仍在处理中、且最近一次查询早于 checkedBefore 的分账单号
// （命中 ps_orders_processing_idx），最久没查过的在前。
func PSOrdersProcessing(ctx context.Context, q db.Querier, submittedBefore, checkedBefore time.Time, limit int) ([]string, error) {
	return strList(ctx, q, `
		SELECT share_no FROM ps_orders
		WHERE status = 1 AND submitted_at < $1 AND (checked_at IS NULL OR checked_at < $2)
		ORDER BY checked_at NULLS FIRST, submitted_at LIMIT $3`, submittedBefore, checkedBefore, maxLimit(limit))
}

// PSOrdersFinishPending 返回等待解冻剩余资金、且最近一次尝试早于 checkedBefore 的分账单号（命中 ps_orders_finish_idx）。
func PSOrdersFinishPending(ctx context.Context, q db.Querier, checkedBefore time.Time, limit int) ([]string, error) {
	return strList(ctx, q, `
		SELECT share_no FROM ps_orders
		WHERE finish_status = 1 AND status IN (2, 4, 5) AND (checked_at IS NULL OR checked_at < $1)
		ORDER BY updated_at LIMIT $2`, checkedBefore, maxLimit(limit))
}

// PSOrdersStuck 返回尚未告警、长时间没有进展的分账单：
// 处理中且发起早于 before；待分账且到期早于 before；失败 / 解冻失败且最后更新早于 before。
func PSOrdersStuck(ctx context.Context, q db.Querier, before time.Time, limit int) ([]model.PSOrder, error) {
	return getAll[model.PSOrder](ctx, q, `
		SELECT `+cols[model.PSOrder]()+` FROM ps_orders
		WHERE alarmed_at IS NULL AND (
			(status = 1 AND submitted_at < $1) OR
			(status = 0 AND due_at < $1) OR
			(status = 3 AND updated_at < $1) OR
			(finish_status IN (1, 3) AND status IN (2, 4, 5) AND updated_at < $1)
		)
		ORDER BY created_at LIMIT $2`, before, maxLimit(limit))
}

// PSOrderMarkAlarmed 记录已对该分账单发出过告警（只记第一次）。返回是否命中。
func PSOrderMarkAlarmed(ctx context.Context, q db.Querier, shareNo string, at time.Time) (bool, error) {
	return hit(ctx, q, `UPDATE ps_orders SET alarmed_at = $2 WHERE share_no = $1 AND alarmed_at IS NULL`, shareNo, at)
}

// PSOrderFilter 是分账单列表的过滤条件；零值字段不参与过滤。
// 不带单号 / 商户的查询请传 Created 时间范围（命中 ps_orders_created_idx）。
type PSOrderFilter struct {
	MerchantID   int64
	ChannelID    int64
	ReceiverID   int64 // 含有该接收方明细的分账单
	ShareNo      string
	TradeNo      string
	Status       *int16
	FinishStatus *int16
	Created      TimeRange
}

func (f *PSOrderFilter) where() *where {
	var w where
	if f.ShareNo != "" {
		w.add("share_no = ?", f.ShareNo)
	}
	if f.TradeNo != "" {
		w.add("trade_no = ?", f.TradeNo)
	}
	if f.MerchantID != 0 {
		w.add("merchant_id = ?", f.MerchantID)
	}
	if f.ChannelID != 0 {
		w.add("channel_id = ?", f.ChannelID)
	}
	if f.ReceiverID != 0 {
		w.add("share_no IN (SELECT share_no FROM ps_order_items WHERE receiver_id = ?)", f.ReceiverID)
	}
	if f.Status != nil {
		w.add("status = ?", *f.Status)
	}
	if f.FinishStatus != nil {
		w.add("finish_status = ?", *f.FinishStatus)
	}
	w.timeRange("created_at", f.Created)
	return &w
}

// PSOrderList 分页查询分账单，按创建时间倒序。
func PSOrderList(ctx context.Context, q db.Querier, f PSOrderFilter, p Page) ([]model.PSOrder, int64, error) {
	return listPage[model.PSOrder](ctx, q, cols[model.PSOrder](), "ps_orders", f.where(), " ORDER BY created_at DESC, share_no DESC", p)
}

// PSOrderTotals 是分账单的汇总数字。
type PSOrderTotals struct {
	Count          int64        `db:"count" json:"count"`
	Amount         money.Amount `db:"amount" json:"amount"`                   // 分账金额合计（全部状态）
	SuccessCount   int64        `db:"success_count" json:"success_count"`     //
	SuccessAmount  money.Amount `db:"success_amount" json:"success_amount"`   // 分账成功的金额
	ReturnedAmount money.Amount `db:"returned_amount" json:"returned_amount"` // 已回退金额
	FailedCount    int64        `db:"failed_count" json:"failed_count"`       //
	PendingCount   int64        `db:"pending_count" json:"pending_count"`     // 待分账 + 处理中
}

// PSOrderSummary 返回符合条件的分账单汇总。
func PSOrderSummary(ctx context.Context, q db.Querier, f PSOrderFilter) (*PSOrderTotals, error) {
	w := f.where()
	return getOne[PSOrderTotals](ctx, q, `
		SELECT count(*) AS count,
			COALESCE(sum(amount), 0)::bigint AS amount,
			count(*) FILTER (WHERE status IN (2, 5)) AS success_count,
			COALESCE(sum(amount) FILTER (WHERE status IN (2, 5)), 0)::bigint AS success_amount,
			COALESCE(sum(returned), 0)::bigint AS returned_amount,
			count(*) FILTER (WHERE status = 3) AS failed_count,
			count(*) FILTER (WHERE status IN (0, 1)) AS pending_count
		FROM ps_orders`+w.sql(), w.args...)
}

// ---------------------------------------------------------------- 分账回退

var psReturnUpdatable = map[string]bool{
	"status": true, "api_return_no": true, "err_msg": true, "finished_at": true, "alarmed_at": true,
}

// PSReturnInsert 插入一条分账回退并回填 r。
func PSReturnInsert(ctx context.Context, q db.Querier, r *model.PSReturn) error {
	row, err := getOne[model.PSReturn](ctx, q, `
		INSERT INTO ps_returns (
			return_no, share_no, item_id, trade_no, merchant_id, amount, status, source, operator, created_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, COALESCE($10, now()))
		RETURNING `+cols[model.PSReturn](),
		r.ReturnNo, r.ShareNo, r.ItemID, r.TradeNo, r.MerchantID, r.Amount, r.Status, r.Source, r.Operator, nullTime(r.CreatedAt))
	if err != nil {
		return err
	}
	*r = *row
	return nil
}

// PSReturnGet 按回退单号查询。
func PSReturnGet(ctx context.Context, q db.Querier, returnNo string) (*model.PSReturn, error) {
	return getOne[model.PSReturn](ctx, q, `SELECT `+cols[model.PSReturn]()+` FROM ps_returns WHERE return_no = $1`, returnNo)
}

// PSReturnGetForUpdate 查询并锁定回退单（事务内使用）。
func PSReturnGetForUpdate(ctx context.Context, q db.Querier, returnNo string) (*model.PSReturn, error) {
	return getOne[model.PSReturn](ctx, q, `SELECT `+cols[model.PSReturn]()+` FROM ps_returns WHERE return_no = $1 FOR UPDATE`, returnNo)
}

// PSReturnUpdate 更新回退单的状态类列。返回是否命中。
func PSReturnUpdate(ctx context.Context, q db.Querier, returnNo string, f Fields) (bool, error) {
	return updateFields(ctx, q, "ps_returns", psReturnUpdatable, f, "", "return_no = ?", returnNo)
}

// PSReturnsByShareNo 返回某分账单的全部回退记录，按创建时间升序。
func PSReturnsByShareNo(ctx context.Context, q db.Querier, shareNo string) ([]model.PSReturn, error) {
	return getAll[model.PSReturn](ctx, q,
		`SELECT `+cols[model.PSReturn]()+` FROM ps_returns WHERE share_no = $1 ORDER BY created_at, return_no`, shareNo)
}

// PSReturnsProcessing 返回 olderThan 之前创建、仍在处理中的回退单号（命中 ps_returns_pending_idx），按创建时间升序。
func PSReturnsProcessing(ctx context.Context, q db.Querier, olderThan time.Time, limit int) ([]string, error) {
	return strList(ctx, q, `
		SELECT return_no FROM ps_returns WHERE status = 0 AND created_at < $1 ORDER BY created_at LIMIT $2`, olderThan, maxLimit(limit))
}

// PSReturnsStuck 返回尚未告警、创建早于 before 仍在处理中的回退单。
func PSReturnsStuck(ctx context.Context, q db.Querier, before time.Time, limit int) ([]model.PSReturn, error) {
	return getAll[model.PSReturn](ctx, q, `
		SELECT `+cols[model.PSReturn]()+` FROM ps_returns
		WHERE status = 0 AND alarmed_at IS NULL AND created_at < $1 ORDER BY created_at LIMIT $2`, before, maxLimit(limit))
}
