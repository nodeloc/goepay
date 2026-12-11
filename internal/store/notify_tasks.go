package store

import (
	"context"
	"time"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
)

// NotifyTaskInsert 为订单登记一个待投递的回调任务（支付成功事务内调用）。
// 每个订单只有一个任务：已存在时不做任何事并返回 false。nextAt 为零值时取 now()（立即投递）。
func NotifyTaskInsert(ctx context.Context, q db.Querier, tradeNo string, merchantID int64, nextAt time.Time) (bool, error) {
	return hit(ctx, q, `
		INSERT INTO notify_tasks (trade_no, merchant_id, next_at) VALUES ($1, $2, COALESCE($3, now()))
		ON CONFLICT (trade_no) DO NOTHING`, tradeNo, merchantID, nullTime(nextAt))
}

// NotifyTaskGet 按 ID 查询回调任务。
func NotifyTaskGet(ctx context.Context, q db.Querier, id int64) (*model.NotifyTask, error) {
	return getOne[model.NotifyTask](ctx, q, `SELECT `+cols[model.NotifyTask]()+` FROM notify_tasks WHERE id = $1`, id)
}

// NotifyTaskGetByTradeNo 按订单号查询回调任务。
func NotifyTaskGetByTradeNo(ctx context.Context, q db.Querier, tradeNo string) (*model.NotifyTask, error) {
	return getOne[model.NotifyTask](ctx, q, `SELECT `+cols[model.NotifyTask]()+` FROM notify_tasks WHERE trade_no = $1`, tradeNo)
}

// NotifyTasksClaimDue 领取到期的待投递任务（走 notify_tasks_due_idx）。
//
// 单条语句内完成「FOR UPDATE SKIP LOCKED 选取 + 把 next_at 推迟到 now+lease」：
// 多个 worker 并发领取不会拿到同一任务；领取后即使 worker 崩溃，任务也会在租约到期后被重新领取。
// 可以在事务内调用，也可以直接用连接池（语句本身是原子的）。lease 应大于单次投递的最长耗时（HTTP 超时 + 余量）。
// 返回的任务中 NextAt 已是租约到期时间；投递结束后必须调用 NotifyTaskSuccess / Retry / Abandon 之一。
func NotifyTasksClaimDue(ctx context.Context, q db.Querier, now time.Time, limit int, lease time.Duration) ([]model.NotifyTask, error) {
	return getAll[model.NotifyTask](ctx, q, `
		WITH due AS MATERIALIZED (
			SELECT id FROM notify_tasks
			WHERE status = 0 AND next_at <= $1
			ORDER BY next_at
			LIMIT $2
			FOR UPDATE SKIP LOCKED
		)
		UPDATE notify_tasks t SET next_at = $3
		FROM due WHERE t.id = due.id
		RETURNING `+colsAs[model.NotifyTask]("t"), now, maxLimit(limit), now.Add(lease))
}

// NotifyTaskSuccess 记录一次成功的投递：status=1，attempts+1。仅待投递状态命中。
func NotifyTaskSuccess(ctx context.Context, q db.Querier, id int64, at time.Time, code int) (bool, error) {
	return hit(ctx, q, `
		UPDATE notify_tasks SET status = 1, attempts = attempts + 1, last_at = $2, last_code = $3, last_error = ''
		WHERE id = $1 AND status = 0`, id, at, code)
}

// NotifyTaskRetry 记录一次失败的投递并安排下次重试：attempts+1，next_at=nextAt。仅待投递状态命中。
func NotifyTaskRetry(ctx context.Context, q db.Querier, id int64, at time.Time, code int, errMsg string, nextAt time.Time) (bool, error) {
	return hit(ctx, q, `
		UPDATE notify_tasks SET attempts = attempts + 1, last_at = $2, last_code = $3, last_error = $4, next_at = $5
		WHERE id = $1 AND status = 0`, id, at, code, truncate(errMsg, 500), nextAt)
}

// NotifyTaskAbandon 记录最后一次失败并放弃：status=2，attempts+1。仅待投递状态命中。
func NotifyTaskAbandon(ctx context.Context, q db.Querier, id int64, at time.Time, code int, errMsg string) (bool, error) {
	return hit(ctx, q, `
		UPDATE notify_tasks SET status = 2, attempts = attempts + 1, last_at = $2, last_code = $3, last_error = $4
		WHERE id = $1 AND status = 0`, id, at, code, truncate(errMsg, 500))
}

// NotifyTaskReset 手动重发：把任务重新置为待投递并立即到期（不清 attempts，便于看累计次数）。返回是否命中。
func NotifyTaskReset(ctx context.Context, q db.Querier, tradeNo string, now time.Time) (bool, error) {
	return hit(ctx, q, `UPDATE notify_tasks SET status = 0, next_at = $2 WHERE trade_no = $1`, tradeNo, now)
}

// NotifyTaskFilter 是通知记录的过滤条件；零值字段不参与过滤。
type NotifyTaskFilter struct {
	MerchantID int64
	TradeNo    string // 命中唯一索引
	Status     *int16
	Created    TimeRange
}

// NotifyTaskList 分页查询回调任务，按 id 倒序（id 与创建时间同序，走主键）。
func NotifyTaskList(ctx context.Context, q db.Querier, f NotifyTaskFilter, p Page) ([]model.NotifyTask, int64, error) {
	var w where
	if f.TradeNo != "" {
		w.add("trade_no = ?", f.TradeNo)
	}
	if f.MerchantID != 0 {
		w.add("merchant_id = ?", f.MerchantID)
	}
	if f.Status != nil {
		w.add("status = ?", *f.Status)
	}
	w.timeRange("created_at", f.Created)
	return listPage[model.NotifyTask](ctx, q, cols[model.NotifyTask](), "notify_tasks", &w, " ORDER BY id DESC", p)
}

// NotifyTasksDeleteBefore 删除 before 之前创建且已结束（成功或放弃）的回调任务（cleanup 任务用），返回删除行数。
func NotifyTasksDeleteBefore(ctx context.Context, q db.Querier, before time.Time) (int64, error) {
	return execN(ctx, q, `DELETE FROM notify_tasks WHERE status <> 0 AND created_at < $1`, before)
}
