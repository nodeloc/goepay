package store

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
)

// 消息通知：事件 outbox、投递任务，以及采集任务用到的只读扫描。

// NoticeEventInsert 登记一个事件；dedupeKey 已存在时不做任何事并返回 false（同一业务事实只产生一个事件）。
func NoticeEventInsert(ctx context.Context, q db.Querier, event string, merchantID int64, dedupeKey string, payload json.RawMessage) (bool, error) {
	return hit(ctx, q, `
		INSERT INTO notice_events (event, merchant_id, dedupe_key, payload) VALUES ($1, $2, $3, $4::jsonb)
		ON CONFLICT (dedupe_key) DO NOTHING`, event, merchantID, dedupeKey, jsonOr(payload, "{}"))
}

// NoticeEventGetByKey 按幂等键查询事件。
func NoticeEventGetByKey(ctx context.Context, q db.Querier, dedupeKey string) (*model.NoticeEvent, error) {
	return getOne[model.NoticeEvent](ctx, q, `SELECT `+cols[model.NoticeEvent]()+` FROM notice_events WHERE dedupe_key = $1`, dedupeKey)
}

// NoticeEventsLockPending 锁定最多 limit 个待分发事件（FOR UPDATE SKIP LOCKED，必须在事务内调用），按 id 升序。
func NoticeEventsLockPending(ctx context.Context, q db.Querier, limit int) ([]model.NoticeEvent, error) {
	return getAll[model.NoticeEvent](ctx, q, `
		SELECT `+cols[model.NoticeEvent]()+` FROM notice_events
		WHERE status = 0 ORDER BY id LIMIT $1 FOR UPDATE SKIP LOCKED`, maxLimit(limit))
}

// NoticeEventMarkDispatched 把事件置为已分发。仅待分发状态命中。
func NoticeEventMarkDispatched(ctx context.Context, q db.Querier, id int64, at time.Time) (bool, error) {
	return hit(ctx, q, `UPDATE notice_events SET status = 1, dispatched_at = $2 WHERE id = $1 AND status = 0`, id, at)
}

// NoticeEventsDeleteBefore 删除 before 之前创建且已分发的事件，返回删除行数。
func NoticeEventsDeleteBefore(ctx context.Context, q db.Querier, before time.Time) (int64, error) {
	return execN(ctx, q, `DELETE FROM notice_events WHERE status = 1 AND created_at < $1`, before)
}

// ---------------------------------------------------------------- 投递

// NoticeDeliveryInsert 登记一个投递任务并回填 d。同一事件 × 订阅事件 × 接收地址已存在时不做任何事并返回 false。
// d.Status 非 0 时按给定的结果直接写入（测试发送的记录）。
func NoticeDeliveryInsert(ctx context.Context, q db.Querier, d *model.NoticeDelivery) (bool, error) {
	row, err := optional(getOne[model.NoticeDelivery](ctx, q, `
		INSERT INTO notice_deliveries (event_id, event, merchant_id, receiver_id, kind, title, content, payload,
			status, attempts, next_at, last_at, last_error)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb, $9, $10, COALESCE($11, now()), $12, $13)
		ON CONFLICT (event_id, event, receiver_id) WHERE event_id > 0 DO NOTHING
		RETURNING `+cols[model.NoticeDelivery](),
		d.EventID, d.Event, d.MerchantID, d.ReceiverID, d.Kind, truncate(d.Title, 200), truncate(d.Content, 4000),
		jsonOr(d.Payload, "{}"), d.Status, d.Attempts, nullTime(d.NextAt), d.LastAt, truncate(d.LastError, 500)))
	if err != nil || row == nil {
		return false, err
	}
	*d = *row
	return true, nil
}

// NoticeDeliveryGet 按 ID 查询投递任务。
func NoticeDeliveryGet(ctx context.Context, q db.Querier, id int64) (*model.NoticeDelivery, error) {
	return getOne[model.NoticeDelivery](ctx, q, `SELECT `+cols[model.NoticeDelivery]()+` FROM notice_deliveries WHERE id = $1`, id)
}

// NoticeDeliveriesClaimDue 领取到期的待投递任务：单条语句内完成 SKIP LOCKED 选取与把 next_at 推迟到 now+lease，
// 多个 worker 并发领取不会拿到同一任务；worker 崩溃后任务在租约到期时被重新领取。
func NoticeDeliveriesClaimDue(ctx context.Context, q db.Querier, now time.Time, limit int, lease time.Duration) ([]model.NoticeDelivery, error) {
	return getAll[model.NoticeDelivery](ctx, q, `
		WITH due AS MATERIALIZED (
			SELECT id FROM notice_deliveries
			WHERE status = 0 AND next_at <= $1
			ORDER BY next_at
			LIMIT $2
			FOR UPDATE SKIP LOCKED
		)
		UPDATE notice_deliveries t SET next_at = $3
		FROM due WHERE t.id = due.id
		RETURNING `+colsAs[model.NoticeDelivery]("t"), now, maxLimit(limit), now.Add(lease))
}

// NoticeDeliverySuccess 记录一次成功的投递。仅待投递状态命中。
func NoticeDeliverySuccess(ctx context.Context, q db.Querier, id int64, at time.Time) (bool, error) {
	return hit(ctx, q, `
		UPDATE notice_deliveries SET status = 1, attempts = attempts + 1, last_at = $2, last_error = ''
		WHERE id = $1 AND status = 0`, id, at)
}

// NoticeDeliveryRetry 记录一次失败的投递并安排下次重试。仅待投递状态命中。
func NoticeDeliveryRetry(ctx context.Context, q db.Querier, id int64, at time.Time, errMsg string, nextAt time.Time) (bool, error) {
	return hit(ctx, q, `
		UPDATE notice_deliveries SET attempts = attempts + 1, last_at = $2, last_error = $3, next_at = $4
		WHERE id = $1 AND status = 0`, id, at, truncate(errMsg, 500), nextAt)
}

// NoticeDeliveryAbandon 记录最后一次失败并放弃。仅待投递状态命中。
func NoticeDeliveryAbandon(ctx context.Context, q db.Querier, id int64, at time.Time, errMsg string) (bool, error) {
	return hit(ctx, q, `
		UPDATE notice_deliveries SET status = 2, attempts = attempts + 1, last_at = $2, last_error = $3
		WHERE id = $1 AND status = 0`, id, at, truncate(errMsg, 500))
}

// NoticeDeliveryReset 手动重发：把已结束（成功或放弃）的真实投递重新置为待投递并立即到期。
// merchantID 非 nil 时要求投递属于该主体。测试发送的记录（event_id = 0）不可重发。返回是否命中。
func NoticeDeliveryReset(ctx context.Context, q db.Querier, id int64, merchantID *int64, now time.Time) (bool, error) {
	if merchantID != nil {
		return hit(ctx, q, `
			UPDATE notice_deliveries SET status = 0, next_at = $2
			WHERE id = $1 AND status <> 0 AND event_id > 0 AND merchant_id = $3`, id, now, *merchantID)
	}
	return hit(ctx, q, `
		UPDATE notice_deliveries SET status = 0, next_at = $2 WHERE id = $1 AND status <> 0 AND event_id > 0`, id, now)
}

// NoticeDeliveryFilter 是投递记录的过滤条件；零值字段不参与过滤。
type NoticeDeliveryFilter struct {
	MerchantID *int64 // nil 不限；指向 0 表示平台级
	Event      string
	Kind       string
	Status     *int16
	ReceiverID int64
	Created    TimeRange
}

// NoticeDeliveryList 分页查询投递记录，按 id 倒序。
func NoticeDeliveryList(ctx context.Context, q db.Querier, f NoticeDeliveryFilter, p Page) ([]model.NoticeDelivery, int64, error) {
	var w where
	if f.MerchantID != nil {
		w.add("merchant_id = ?", *f.MerchantID)
	}
	if f.Event != "" {
		w.add("event = ?", f.Event)
	}
	if f.Kind != "" {
		w.add("kind = ?", f.Kind)
	}
	if f.Status != nil {
		w.add("status = ?", *f.Status)
	}
	if f.ReceiverID != 0 {
		w.add("receiver_id = ?", f.ReceiverID)
	}
	w.timeRange("created_at", f.Created)
	return listPage[model.NoticeDelivery](ctx, q, cols[model.NoticeDelivery](), "notice_deliveries", &w, " ORDER BY id DESC", p)
}

// NoticeDeliveriesDeleteBefore 删除 before 之前创建且已结束的投递记录，返回删除行数。
func NoticeDeliveriesDeleteBefore(ctx context.Context, q db.Querier, before time.Time) (int64, error) {
	return execN(ctx, q, `DELETE FROM notice_deliveries WHERE status <> 0 AND created_at < $1`, before)
}

// ---------------------------------------------------------------- 采集扫描（只读）

// noticeScanTables 是允许取最大主键的表（表名来自常量，可安全拼接）。
var noticeScanTables = map[string]bool{
	"complaints": true, "audit_logs": true, "merchants": true, "merchant_domains": true, "settlements": true,
	"realname_applications": true,
}

// NoticeMaxID 返回表当前的最大自增主键（空表为 0）；只接受白名单内的表。
func NoticeMaxID(ctx context.Context, q db.Querier, table string) (int64, error) {
	if !noticeScanTables[table] {
		return 0, fmt.Errorf("store: 表 %s 不支持 NoticeMaxID", table)
	}
	return scalar[int64](ctx, q, `SELECT COALESCE(max(id), 0) FROM `+table)
}

// NoticeScanSettlements 返回 since 之后完成（已完成 / 已驳回）且尚未登记事件的结算单，按完成时间升序。
// 幂等键格式为 settle:<id>:<status>，与 notice 服务保持一致。
func NoticeScanSettlements(ctx context.Context, q db.Querier, since time.Time, limit int) ([]model.Settlement, error) {
	return getAll[model.Settlement](ctx, q, `
		SELECT `+colsAs[model.Settlement]("s")+` FROM settlements s
		WHERE s.finished_at >= $1 AND s.status IN (1, 3)
		  AND NOT EXISTS (SELECT 1 FROM notice_events e WHERE e.dedupe_key = 'settle:' || s.id || ':' || s.status)
		ORDER BY s.finished_at LIMIT $2`, since, maxLimit(limit))
}

// NoticeRefundRow 是退款结果扫描的一行：退款单 + 订单摘要。
type NoticeRefundRow struct {
	model.Refund
	OrderName  string `db:"order_name"`
	OutTradeNo string `db:"out_trade_no"`
}

// NoticeScanRefunds 返回 since 之后结束（成功 / 失败）且尚未登记事件的退款单。幂等键格式 refund:<refund_no>。
func NoticeScanRefunds(ctx context.Context, q db.Querier, since time.Time, limit int) ([]NoticeRefundRow, error) {
	return getAll[NoticeRefundRow](ctx, q, `
		SELECT `+colsAs[model.Refund]("r")+`, o.name AS order_name, o.out_trade_no
		FROM refunds r JOIN orders o ON o.trade_no = r.trade_no
		WHERE r.finished_at >= $1 AND r.status IN (1, 2)
		  AND NOT EXISTS (SELECT 1 FROM notice_events e WHERE e.dedupe_key = 'refund:' || r.refund_no)
		ORDER BY r.finished_at LIMIT $2`, since, maxLimit(limit))
}

// NoticeScanTransfers 返回 since 之后创建、已有结果（成功 / 失败）且尚未登记事件的商户代付单
// （不含平台发起的与结算打款产生的）。幂等键格式 transfer:<biz_no>。走 transfers_done_idx。
func NoticeScanTransfers(ctx context.Context, q db.Querier, since time.Time, limit int) ([]model.Transfer, error) {
	return getAll[model.Transfer](ctx, q, `
		SELECT `+colsAs[model.Transfer]("t")+` FROM transfers t
		WHERE t.created_at >= $1 AND t.status <> 0 AND t.merchant_id > 0 AND t.source <> 3
		  AND NOT EXISTS (SELECT 1 FROM notice_events e WHERE e.dedupe_key = 'transfer:' || t.biz_no)
		ORDER BY t.created_at LIMIT $2`, since, maxLimit(limit))
}

// NoticeScanComplaints 返回主键在 (fromID, toID] 内的投诉，按 id 升序。
func NoticeScanComplaints(ctx context.Context, q db.Querier, fromID, toID int64, limit int) ([]model.Complaint, error) {
	return getAll[model.Complaint](ctx, q, `
		SELECT `+cols[model.Complaint]()+` FROM complaints WHERE id > $1 AND id <= $2 ORDER BY id LIMIT $3`,
		fromID, toID, maxLimit(limit))
}

// NoticeScanAudit 返回主键在 (fromID, toID] 内、动作在 actions 之中的审计日志，按 id 升序。
func NoticeScanAudit(ctx context.Context, q db.Querier, fromID, toID int64, actions []string, limit int) ([]model.AuditLog, error) {
	return getAll[model.AuditLog](ctx, q, `
		SELECT `+cols[model.AuditLog]()+` FROM audit_logs
		WHERE id > $1 AND id <= $2 AND action = ANY($3::text[]) ORDER BY id LIMIT $4`,
		fromID, toID, actions, maxLimit(limit))
}

// NoticeLoginIPSeen 判断商户在 beforeID 之前、since 之后是否曾从该 IP 成功登录过（走 audit_logs_actor_idx）。
func NoticeLoginIPSeen(ctx context.Context, q db.Querier, merchantID int64, ip string, beforeID int64, since time.Time) (bool, error) {
	return scalar[bool](ctx, q, `
		SELECT EXISTS (
			SELECT 1 FROM audit_logs
			WHERE actor_type = 2 AND actor_id = $1 AND id < $3 AND action = 'login' AND ip = $2 AND created_at >= $4)`,
		merchantID, ip, beforeID, since)
}

// NoticeScanPendingMerchants 返回主键在 (fromID, toID] 内、仍处于待审核状态的商户。
func NoticeScanPendingMerchants(ctx context.Context, q db.Querier, fromID, toID int64, limit int) ([]model.Merchant, error) {
	return getAll[model.Merchant](ctx, q, `
		SELECT `+cols[model.Merchant]()+` FROM merchants WHERE id > $1 AND id <= $2 AND status = 2 ORDER BY id LIMIT $3`,
		fromID, toID, maxLimit(limit))
}

// NoticeScanPendingDomains 返回主键在 (fromID, toID] 内、仍待审核的授权域名。
func NoticeScanPendingDomains(ctx context.Context, q db.Querier, fromID, toID int64, limit int) ([]model.MerchantDomain, error) {
	return getAll[model.MerchantDomain](ctx, q, `
		SELECT `+cols[model.MerchantDomain]()+` FROM merchant_domains
		WHERE id > $1 AND id <= $2 AND status = 0 ORDER BY id LIMIT $3`, fromID, toID, maxLimit(limit))
}

// NoticeScanSettleApplies 返回主键在 (fromID, toID] 内、商户手动申请且仍待处理的结算单。
func NoticeScanSettleApplies(ctx context.Context, q db.Querier, fromID, toID int64, limit int) ([]model.Settlement, error) {
	return getAll[model.Settlement](ctx, q, `
		SELECT `+cols[model.Settlement]()+` FROM settlements
		WHERE id > $1 AND id <= $2 AND auto = false AND status = 0 ORDER BY id LIMIT $3`, fromID, toID, maxLimit(limit))
}

// NoticeBalanceRow 是余额预警扫描的一行：订阅了余额预警的商户及其当前余额。
type NoticeBalanceRow struct {
	MerchantID int64           `db:"merchant_id"`
	Balance    money.Amount    `db:"balance"`
	Params     json.RawMessage `db:"params"`
}

// NoticeScanBalances 返回已启用某事件订阅（且选了接收地址）的全部商户及其余额。
func NoticeScanBalances(ctx context.Context, q db.Querier, event string) ([]NoticeBalanceRow, error) {
	return getAll[NoticeBalanceRow](ctx, q, `
		SELECT s.merchant_id, m.balance, s.params
		FROM notice_subscriptions s JOIN merchants m ON m.id = s.merchant_id
		WHERE s.event = $1 AND s.enabled AND s.merchant_id > 0 AND cardinality(s.receiver_ids) > 0
		ORDER BY s.merchant_id`, event)
}

// NoticeChannelRecentStatuses 返回某通道在 [since, before) 内创建的最近 n 笔订单的状态（新的在前，走 orders_channel_created_idx）。
func NoticeChannelRecentStatuses(ctx context.Context, q db.Querier, channelID int64, since, before time.Time, n int) ([]int16, error) {
	rows, err := q.Query(ctx, `
		SELECT status FROM orders
		WHERE channel_id = $1 AND created_at >= $2 AND created_at < $3
		ORDER BY created_at DESC LIMIT $4`, channelID, since, before, n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int16
	for rows.Next() {
		var s int16
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// NoticeScanRealname 返回 since 之后审核完成（通过 / 驳回）且尚未登记事件的实名申请，按审核时间升序。
// 幂等键格式 realname:<id>:<status>。走 realname_reviewed_idx。
func NoticeScanRealname(ctx context.Context, q db.Querier, since time.Time, limit int) ([]model.RealnameApplication, error) {
	return getAll[model.RealnameApplication](ctx, q, `
		SELECT `+colsAs[model.RealnameApplication]("a")+` FROM realname_applications a
		WHERE a.reviewed_at >= $1 AND a.status IN (1, 2) AND a.kind <> 9
		  AND NOT EXISTS (SELECT 1 FROM notice_events e WHERE e.dedupe_key = 'realname:' || a.id || ':' || a.status)
		ORDER BY a.reviewed_at LIMIT $2`, since, maxLimit(limit))
}

// NoticeScanPendingRealname 返回主键在 (fromID, toID] 内、仍待审核的实名申请。
func NoticeScanPendingRealname(ctx context.Context, q db.Querier, fromID, toID int64, limit int) ([]model.RealnameApplication, error) {
	return getAll[model.RealnameApplication](ctx, q, `
		SELECT `+cols[model.RealnameApplication]()+` FROM realname_applications
		WHERE id > $1 AND id <= $2 AND status = 0 ORDER BY id LIMIT $3`, fromID, toID, maxLimit(limit))
}

// NoticeActiveChannels 返回已启用通道的 ID 与名称（通道连续失败检测用）。
func NoticeActiveChannels(ctx context.Context, q db.Querier) ([]model.Channel, error) {
	return getAll[model.Channel](ctx, q, `SELECT `+cols[model.Channel]()+` FROM channels WHERE status = 1 ORDER BY id`)
}
