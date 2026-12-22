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

// NotifyClaim 是领取回调任务的参数。
type NotifyClaim struct {
	Now   time.Time     // 当前时间：next_at <= Now 的任务到期
	Limit int           // 本次最多领取的任务数
	Lease time.Duration // 租约：应大于单次投递的最长耗时（HTTP 超时 + 余量）
	// PerMerchant 是单个商户同时在途的任务数上限（<=0 不限）。Busy 是调用方各商户已在途的任务数，计入上限。
	// 领取按商户轮转：先给每个商户各 1 个，再各第 2 个……一个商户积压再多，也只占用 PerMerchant 个投递并发。
	PerMerchant int
	Busy        map[int64]int
}

// NotifyTasksClaimDue 领取到期的待投递任务（走 notify_tasks_due_idx）。
//
// 单条语句内完成「按商户轮转选取 + FOR UPDATE SKIP LOCKED + 把 next_at 推迟到 now+lease」：
// 多个 worker 并发领取不会拿到同一任务；领取后即使 worker 崩溃，任务也会在租约到期后被重新领取。
// 可以在事务内调用，也可以直接用连接池（语句本身是原子的）。
// 返回的任务中 NextAt 已是租约到期时间，它同时是本次领取的租约令牌：投递结束后必须带着它调用
// NotifyTaskSuccess / Retry / Abandon / Defer 之一；租约过期被别的 worker 重新领取后，旧令牌写回不会命中。
func NotifyTasksClaimDue(ctx context.Context, q db.Querier, c NotifyClaim) ([]model.NotifyTask, error) {
	per := c.PerMerchant
	if per <= 0 {
		per = 1 << 30
	}
	ids := make([]int64, 0, len(c.Busy))
	busy := make([]int32, 0, len(c.Busy))
	for id, n := range c.Busy {
		if n > 0 {
			ids, busy = append(ids, id), append(busy, int32(n))
		}
	}
	// cand 只读快照、不加锁；pick 锁行时重新检查 status / next_at（READ COMMITTED 下会对最新版本复核），
	// 防止领取到别的 worker 刚刚领走并提交的任务。
	return getAll[model.NotifyTask](ctx, q, `
		WITH busy AS (
			SELECT * FROM unnest($4::bigint[], $5::int[]) AS b (merchant_id, n)
		), cand AS MATERIALIZED (
			SELECT t.id, t.next_at,
			       row_number() OVER (PARTITION BY t.merchant_id ORDER BY t.next_at, t.id) + COALESCE(b.n, 0) AS rn
			FROM notify_tasks t LEFT JOIN busy b ON b.merchant_id = t.merchant_id
			WHERE t.status = 0 AND t.next_at <= $1
		), pick AS MATERIALIZED (
			SELECT t.id FROM notify_tasks t JOIN cand c ON c.id = t.id
			WHERE c.rn <= $6 AND t.status = 0 AND t.next_at <= $1
			ORDER BY c.rn, c.next_at, c.id
			LIMIT $2
			FOR UPDATE OF t SKIP LOCKED
		)
		UPDATE notify_tasks t SET next_at = $3
		FROM pick WHERE t.id = pick.id
		RETURNING `+colsAs[model.NotifyTask]("t"), c.Now, maxLimit(c.Limit), c.Now.Add(c.Lease), ids, busy, per)
}

// NotifyTaskSuccess 记录一次成功的投递：status=1，attempts+1。仅待投递状态、且租约令牌（领取时返回的 next_at）未变时命中。
func NotifyTaskSuccess(ctx context.Context, q db.Querier, id int64, lease, at time.Time, code int) (bool, error) {
	return hit(ctx, q, `
		UPDATE notify_tasks SET status = 1, attempts = attempts + 1, last_at = $3, last_code = $4, last_error = ''
		WHERE id = $1 AND status = 0 AND next_at = $2`, id, lease, at, code)
}

// NotifyTaskRetry 记录一次失败的投递并安排下次重试：attempts+1，next_at=nextAt。命中条件同 NotifyTaskSuccess。
func NotifyTaskRetry(ctx context.Context, q db.Querier, id int64, lease, at time.Time, code int, errMsg string, nextAt time.Time) (bool, error) {
	return hit(ctx, q, `
		UPDATE notify_tasks SET attempts = attempts + 1, last_at = $3, last_code = $4, last_error = $5, next_at = $6
		WHERE id = $1 AND status = 0 AND next_at = $2`, id, lease, at, code, truncate(errMsg, 500), nextAt)
}

// NotifyTaskAbandon 记录最后一次失败并放弃：status=2，attempts+1。命中条件同 NotifyTaskSuccess。
func NotifyTaskAbandon(ctx context.Context, q db.Querier, id int64, lease, at time.Time, code int, errMsg string) (bool, error) {
	return hit(ctx, q, `
		UPDATE notify_tasks SET status = 2, attempts = attempts + 1, last_at = $3, last_code = $4, last_error = $5
		WHERE id = $1 AND status = 0 AND next_at = $2`, id, lease, at, code, truncate(errMsg, 500))
}

// NotifyTaskDefer 把已领取的任务延后到 nextAt 再投递，不计尝试次数（目标主机熔断时用）。命中条件同 NotifyTaskSuccess。
func NotifyTaskDefer(ctx context.Context, q db.Querier, id int64, lease, nextAt time.Time, reason string) (bool, error) {
	return hit(ctx, q, `
		UPDATE notify_tasks SET next_at = $3, last_error = $4
		WHERE id = $1 AND status = 0 AND next_at = $2`, id, lease, nextAt, truncate(reason, 500))
}

// NotifyTaskReset 手动重发：把任务重新置为待投递并立即到期（不清 attempts，便于看累计次数）。返回是否命中。
// 同时清空 last_error：「待投递、投递过、没有错误信息」只会出现在手动重发之后，见 NotifyTaskResent。
func NotifyTaskReset(ctx context.Context, q db.Querier, tradeNo string, now time.Time) (bool, error) {
	return hit(ctx, q, `UPDATE notify_tasks SET status = 0, next_at = $2, last_error = '' WHERE trade_no = $1`, tradeNo, now)
}

// NotifyTaskResent 判断一个待投递任务是否刚被手动重发、还没有投递过。
// 失败的投递（NotifyTaskRetry / Abandon / Defer）都会写下非空的错误信息，已结束的任务 attempts 至少为 1。
func NotifyTaskResent(t model.NotifyTask) bool { return t.Attempts > 0 && t.LastError == "" }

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
// 每次最多删除 limit 条（走 notify_tasks_done_created_idx），调用方循环直到返回 0。
func NotifyTasksDeleteBefore(ctx context.Context, q db.Querier, before time.Time, limit int) (int64, error) {
	return execN(ctx, q, `
		WITH picked AS MATERIALIZED (
			SELECT id FROM notify_tasks WHERE status <> 0 AND created_at < $1
			ORDER BY created_at LIMIT $2
			FOR UPDATE SKIP LOCKED
		)
		DELETE FROM notify_tasks d USING picked WHERE d.id = picked.id AND d.status <> 0`, before, maxLimit(limit))
}
