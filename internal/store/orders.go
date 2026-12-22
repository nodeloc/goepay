package store

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
)

// orderUpdatable 是 OrderUpdate 的白名单：只允许不影响资金与状态机的列。
var orderUpdatable = map[string]bool{
	"api_trade_no": true, "buyer": true, "ext": true, "expire_at": true,
	"notify_url": true, "return_url": true, "device": true, "domain": true,
}

// OrderGet 按平台订单号查询。
func OrderGet(ctx context.Context, q db.Querier, tradeNo string) (*model.Order, error) {
	return getOne[model.Order](ctx, q, `SELECT `+cols[model.Order]()+` FROM orders WHERE trade_no = $1`, tradeNo)
}

// OrderGetForUpdate 查询并锁定订单行（事务内使用）。
func OrderGetForUpdate(ctx context.Context, q db.Querier, tradeNo string) (*model.Order, error) {
	return getOne[model.Order](ctx, q, `SELECT `+cols[model.Order]()+` FROM orders WHERE trade_no = $1 FOR UPDATE`, tradeNo)
}

// OrderGetByOutTradeNo 按（商户，商户订单号）查询（命中 orders_merchant_out_uq）。
func OrderGetByOutTradeNo(ctx context.Context, q db.Querier, merchantID int64, outTradeNo string) (*model.Order, error) {
	return getOne[model.Order](ctx, q,
		`SELECT `+cols[model.Order]()+` FROM orders WHERE merchant_id = $1 AND out_trade_no = $2`, merchantID, outTradeNo)
}

// OrderGetByAPITradeNo 按上游单号查询（命中 orders_api_trade_no_idx）；多条时取最新的。
func OrderGetByAPITradeNo(ctx context.Context, q db.Querier, apiTradeNo string) (*model.Order, error) {
	if apiTradeNo == "" {
		return nil, ErrNotFound
	}
	return getOne[model.Order](ctx, q, `
		SELECT `+cols[model.Order]()+` FROM orders WHERE api_trade_no = $1 AND api_trade_no <> ''
		ORDER BY created_at DESC LIMIT 1`, apiTradeNo)
}

// OrdersPaidByAPITradeNo 返回除 exceptTradeNo 之外、记录了同一上游单号的已支付过的订单（命中 orders_api_trade_no_idx），至多 limit 条。
func OrdersPaidByAPITradeNo(ctx context.Context, q db.Querier, apiTradeNo, exceptTradeNo string, limit int) ([]model.Order, error) {
	if apiTradeNo == "" {
		return nil, nil
	}
	return getAll[model.Order](ctx, q, `
		SELECT `+cols[model.Order]()+` FROM orders
		WHERE api_trade_no = $1 AND api_trade_no <> '' AND trade_no <> $2 AND status <> 0
		ORDER BY created_at, trade_no LIMIT $3`, apiTradeNo, exceptTradeNo, limit)
}

// OrderGetByUpstreamNo 按「发给上游通道的商户订单号」查询订单（上游通知 / 投诉等只带回这个单号时用）。
//
// 上游订单号是 orders.upstream_no；该列为空的订单（未设置前缀时下的单）就是 trade_no 本身。带前缀的单号形如
// 前缀（字母开头、至多 model.MaxUpstreamPrefixLen 位字母数字）+ trade_no，这里枚举每一种切分得到候选 trade_no，
// 走主键查询后再要求 upstream_no 与整个单号完全相等——不需要给 upstream_no 单独建索引，
// 也不会把「恰好以另一笔订单号结尾」的单号误认成那笔订单。
func OrderGetByUpstreamNo(ctx context.Context, q db.Querier, no string) (*model.Order, error) {
	if no == "" {
		return nil, ErrNotFound
	}
	cands := []string{no}
	for i := 1; i <= model.MaxUpstreamPrefixLen && i < len(no); i++ {
		if model.ValidUpstreamPrefix(no[:i]) {
			cands = append(cands, no[i:])
		}
	}
	return getOne[model.Order](ctx, q, `
		SELECT `+cols[model.Order]()+` FROM orders
		WHERE trade_no = ANY($1) AND CASE WHEN upstream_no = '' THEN trade_no ELSE upstream_no END = $2
		ORDER BY upstream_no DESC LIMIT 1`, cands, no)
}

// OrderInsert 插入订单并回填 o。
//
// CreatedAt 为零值时取 now()；TradeDate 为零值时取创建时间在业务时区（Asia/Shanghai）的日期，不依赖会话时区。
// (merchant_id, out_trade_no) 或 trade_no 重复时原样返回唯一冲突错误（db.IsUniqueViolation + db.ConstraintName 区分）。
func OrderInsert(ctx context.Context, q db.Querier, o *model.Order) error {
	row, err := getOne[model.Order](ctx, q, `
		INSERT INTO orders (
			trade_no, out_trade_no, api_trade_no, merchant_id, biz_type, pay_type_id, channel_id, name,
			amount, pay_amount, merchant_amount, profit, refunded, rate_bp, channel_mode, status,
			notify_url, return_url, param, sign_version, client_ip, device, domain, buyer, ext,
			created_at, expire_at, paid_at, closed_at, trade_date, sub_channel_id, province, upstream_no
		) VALUES (
			$1, $2, $3, $4, $5, $6, $7, $8,
			$9, $10, $11, $12, $13, $14, $15, $16,
			$17, $18, $19, $20, $21, $22, $23, $24, $25::jsonb,
			COALESCE($26, now()), $27, $28, $29,
			COALESCE($30, (COALESCE($26, now()) AT TIME ZONE 'Asia/Shanghai')::date), $31, $32, $33
		) RETURNING `+cols[model.Order](),
		o.TradeNo, o.OutTradeNo, o.APITradeNo, o.MerchantID, o.BizType, o.PayTypeID, o.ChannelID, o.Name,
		o.Amount, o.PayAmount, o.MerchantAmount, o.Profit, o.Refunded, o.RateBP, o.ChannelMode, o.Status,
		o.NotifyURL, o.ReturnURL, o.Param, o.SignVersion, o.ClientIP, o.Device, o.Domain, o.Buyer, jsonOr(o.Ext, "{}"),
		nullTime(o.CreatedAt), o.ExpireAt, o.PaidAt, o.ClosedAt, o.TradeDate, o.SubChannelID, o.Province, o.UpstreamNo)
	if err != nil {
		return err
	}
	*o = *row
	return nil
}

// OrderMarkPaid 把未支付订单置为已支付（资金核心的幂等闸门）。
//
// 仅当 status=0 时命中并返回更新后的订单；hit=false 表示订单不存在或已被处理过（调用方应再查一次区分）。
// apiTradeNo / buyer 为空串时保留原值。已关闭（closed_at 非空）但仍未支付的订单同样会命中，是否接受由 service 决定。
func OrderMarkPaid(ctx context.Context, q db.Querier, tradeNo, apiTradeNo, buyer string, paidAt time.Time) (*model.Order, bool, error) {
	o, err := optional(getOne[model.Order](ctx, q, `
		UPDATE orders SET status = 1, paid_at = $4,
			api_trade_no = CASE WHEN $2 <> '' THEN $2 ELSE api_trade_no END,
			buyer = CASE WHEN $3 <> '' THEN $3 ELSE buyer END
		WHERE trade_no = $1 AND status = 0
		RETURNING `+cols[model.Order](), tradeNo, apiTradeNo, buyer, paidAt))
	if err != nil || o == nil {
		return nil, false, err
	}
	return o, true, nil
}

// OrderRoute 是选路与计费的结果，由 OrderSetChannel 写入订单。
type OrderRoute struct {
	PayTypeID      int
	ChannelID      int64
	PayAmount      money.Amount
	MerchantAmount money.Amount
	Profit         money.Amount
	RateBP         money.BP
	ChannelMode    int16

	SubChannelID int64           // 选中的子通道，0 = 未使用
	ExtPatch     json.RawMessage // 需要并入 orders.ext 的键值（JSON 对象），可空
}

// RouteExpect 是 OrderSetChannel 的乐观并发条件：调用方读到的订单支付方式与通道（未选定时均为 0）。
type RouteExpect struct {
	PayTypeID int
	ChannelID int64
}

// OrderSetChannel 写入选路与计费结果（收银台选定支付方式后、或重新选路时）。
//
// 仅当 status=0 且订单当前的 pay_type_id / channel_id 仍等于 expect 时命中（乐观并发）：
// 收银台上并发选择支付方式时只有一个请求能写入，其余请求应重新读取订单、沿用已选定的通道，
// 不能覆盖——否则先发出的上游下单与订单记录的通道不一致，买家付款后通知无法验签入账。
// r.ExtPatch 非空时并入 ext（同名键覆盖）。
func OrderSetChannel(ctx context.Context, q db.Querier, tradeNo string, expect RouteExpect, r OrderRoute) (bool, error) {
	return hit(ctx, q, `
		UPDATE orders SET pay_type_id = $2, channel_id = $3, pay_amount = $4, merchant_amount = $5,
			profit = $6, rate_bp = $7, channel_mode = $8, sub_channel_id = $9, ext = ext || $10::jsonb
		WHERE trade_no = $1 AND status = 0 AND pay_type_id = $11 AND channel_id = $12`,
		tradeNo, r.PayTypeID, r.ChannelID, r.PayAmount, r.MerchantAmount, r.Profit, r.RateBP, r.ChannelMode,
		r.SubChannelID, jsonOr(r.ExtPatch, "{}"), expect.PayTypeID, expect.ChannelID)
}

// OrderMergeExt 把 patch（JSON 对象）并入订单的 ext（顶层同名键覆盖），不影响其它键。仅未支付订单命中。
func OrderMergeExt(ctx context.Context, q db.Querier, tradeNo string, patch json.RawMessage) (bool, error) {
	return hit(ctx, q, `UPDATE orders SET ext = ext || $2::jsonb WHERE trade_no = $1 AND status = 0`,
		tradeNo, jsonOr(patch, "{}"))
}

// OrderSetIntercepted 设置 / 清除订单的「已拦截」标记（ext.intercepted，见 model.Order.Intercepted）。
func OrderSetIntercepted(ctx context.Context, q db.Querier, tradeNo string, on bool) error {
	sql := `UPDATE orders SET ext = ext || '{"intercepted":true}'::jsonb WHERE trade_no = $1`
	if !on {
		sql = `UPDATE orders SET ext = ext - 'intercepted' WHERE trade_no = $1`
	}
	_, err := q.Exec(ctx, sql, tradeNo)
	return err
}

// OrderSetFXRefund 在订单 ext.fx_refunds 里记下一笔退款折算的外币金额（键为平台退款单号）。
func OrderSetFXRefund(ctx context.Context, q db.Querier, tradeNo, refundNo string, minor int64) error {
	_, err := q.Exec(ctx, `
		UPDATE orders SET ext = ext || jsonb_build_object('fx_refunds',
			COALESCE(ext->'fx_refunds', '{}'::jsonb) || jsonb_build_object($2::text, $3::bigint))
		WHERE trade_no = $1`, tradeNo, refundNo, minor)
	return err
}

// OrderAddRefunded 累加已退款金额并把状态置为 newStatus。
// 仅当订单已支付/已退款/已冻结（status ∈ 1,2,3）、delta > 0 且累计不超过 pay_amount 时命中——并发退款不会超退。
func OrderAddRefunded(ctx context.Context, q db.Querier, tradeNo string, delta money.Amount, newStatus int16) (bool, error) {
	return hit(ctx, q, `
		UPDATE orders SET refunded = refunded + $2, status = $3
		WHERE trade_no = $1 AND $2 > 0 AND status IN (1, 2, 3) AND refunded + $2 <= pay_amount`,
		tradeNo, delta, newStatus)
}

// OrderSubRefunded 回滚已退款金额（上游明确退款失败时的补偿）并把状态置为 newStatus（由调用方按回滚后的余量决定）。
// 仅当 delta > 0 且 refunded >= delta 时命中。
func OrderSubRefunded(ctx context.Context, q db.Querier, tradeNo string, delta money.Amount, newStatus int16) (bool, error) {
	return hit(ctx, q, `
		UPDATE orders SET refunded = refunded - $2, status = $3
		WHERE trade_no = $1 AND $2 > 0 AND refunded >= $2`,
		tradeNo, delta, newStatus)
}

// OrderSetStatus 把订单状态从 from 迁移到 to（如冻结 1→3、解冻 3→1）。返回是否命中。
func OrderSetStatus(ctx context.Context, q db.Querier, tradeNo string, from, to int16) (bool, error) {
	return hit(ctx, q, `UPDATE orders SET status = $3 WHERE trade_no = $1 AND status = $2`, tradeNo, from, to)
}

// OrderClose 关闭未支付订单（写 closed_at）。仅当 status=0 且尚未关闭时命中。
func OrderClose(ctx context.Context, q db.Querier, tradeNo string, at time.Time) (bool, error) {
	return hit(ctx, q, `UPDATE orders SET closed_at = $2 WHERE trade_no = $1 AND status = 0 AND closed_at IS NULL`, tradeNo, at)
}

// OrdersExpireBatch 批量关闭超时未支付订单，返回被关闭的订单号（走 orders_unpaid_idx，SKIP LOCKED 多 worker 安全）。
//
// 判定：设置了 expire_at 的订单以 expire_at <= now 为准；没有 expire_at 的订单以 created_at < createdBefore 为准
// （createdBefore 通常是 now - 系统配置的超时分钟数）。每次最多处理 limit 条，调用方循环直到返回空。
func OrdersExpireBatch(ctx context.Context, q db.Querier, now, createdBefore time.Time, limit int) ([]string, error) {
	// 注意：必须用物化 CTE。写成 WHERE trade_no IN (SELECT ... LIMIT n FOR UPDATE SKIP LOCKED) 时，
	// 规划器可能对子查询重复求值，导致实际更新的行数超过 limit。
	return strList(ctx, q, `
		WITH picked AS MATERIALIZED (
			SELECT trade_no FROM orders
			WHERE status = 0 AND closed_at IS NULL
			  AND ((expire_at IS NOT NULL AND expire_at <= $1) OR (expire_at IS NULL AND created_at < $2))
			ORDER BY created_at
			LIMIT $3
			FOR UPDATE SKIP LOCKED
		)
		UPDATE orders o SET closed_at = $1
		FROM picked
		WHERE o.trade_no = picked.trade_no AND o.status = 0 AND o.closed_at IS NULL
		RETURNING o.trade_no`, now, createdBefore, maxLimit(limit))
}

// OrderQueryScan 是主动查单（order_query 任务）的取数条件。
type OrderQueryScan struct {
	ChannelIDs []int64   // 只取这些通道上的订单（调用方传入支持查单的通道）；为空时不返回任何订单
	Closed     bool      // false：未关闭的订单，按创建时间取 [From, To)；true：已关闭的订单，按关闭时间取 [From, To)
	From, To   time.Time // 时间范围
	AfterAt    time.Time // 游标：上一批最后一行的（时间，订单号），零值表示从头开始
	AfterNo    string
	Limit      int
}

// OrdersToQuery 返回需要向上游查单的未支付订单，按（时间，订单号）升序、从游标之后开始取。
// 未关闭的走 orders_unpaid_idx（按创建时间），已关闭的走 orders_closed_unpaid_idx（按关闭时间）。
func OrdersToQuery(ctx context.Context, q db.Querier, s OrderQueryScan) ([]model.Order, error) {
	if len(s.ChannelIDs) == 0 {
		return []model.Order{}, nil
	}
	col, cond := "created_at", "closed_at IS NULL"
	if s.Closed {
		col, cond = "closed_at", "closed_at IS NOT NULL"
	}
	after, afterNo := s.From, ""
	if !s.AfterAt.Before(after) { // 游标落在范围之前（时间窗已前移）时从范围起点开始
		after, afterNo = s.AfterAt, s.AfterNo
	}
	return getAll[model.Order](ctx, q, `
		SELECT `+cols[model.Order]()+` FROM orders
		WHERE status = 0 AND `+cond+` AND channel_id = ANY($1)
		  AND `+col+` >= $2 AND `+col+` < $3 AND (`+col+`, trade_no) > ($2, $4)
		ORDER BY `+col+`, trade_no LIMIT $5`, s.ChannelIDs, after, s.To, afterNo, maxLimit(s.Limit))
}

// OrderUpdate 更新订单的非资金列（api_trade_no / buyer / ext / expire_at / notify_url / return_url / device / domain）。返回是否命中。
func OrderUpdate(ctx context.Context, q db.Querier, tradeNo string, f Fields) (bool, error) {
	return updateFields(ctx, q, "orders", orderUpdatable, f, "", "trade_no = ?", tradeNo)
}

// OrderFilter 是订单列表的过滤条件；零值字段不参与过滤。
//
// 索引对应关系：TradeNo → 主键；MerchantID+OutTradeNo → orders_merchant_out_uq；APITradeNo → orders_api_trade_no_idx；
// MerchantID+Created → orders_merchant_created_idx；ChannelID+Created → orders_channel_created_idx；仅 Created → orders_created_idx。
// 不带单号的查询请务必传 Created 时间范围；Buyer / Name / Paid 等条件只做范围内的二次过滤。
type OrderFilter struct {
	MerchantID int64
	ChannelID  int64
	PayTypeID  int
	Status     *int16
	BizType    *int16
	Closed     *bool // true 仅已关闭；false 仅未关闭
	TradeNo    string
	OutTradeNo string
	APITradeNo string
	Buyer      string    // 精确匹配
	Name       string    // 商品名关键字（模糊）
	Created    TimeRange // 创建时间
	Paid       TimeRange // 支付时间
	Sort       string    // created_at / paid_at / amount，前缀 - 为降序；默认 -created_at
}

var orderSorts = map[string]string{"created_at": "created_at", "paid_at": "paid_at", "amount": "amount"}

func (f *OrderFilter) where() *where {
	var w where
	if f.TradeNo != "" {
		w.add("trade_no = ?", f.TradeNo)
	}
	if f.MerchantID != 0 {
		w.add("merchant_id = ?", f.MerchantID)
	}
	if f.OutTradeNo != "" {
		w.add("out_trade_no = ?", f.OutTradeNo)
	}
	if f.APITradeNo != "" {
		w.add("api_trade_no = ?", f.APITradeNo)
	}
	if f.ChannelID != 0 {
		w.add("channel_id = ?", f.ChannelID)
	}
	if f.PayTypeID != 0 {
		w.add("pay_type_id = ?", f.PayTypeID)
	}
	if f.Status != nil {
		w.add("status = ?", *f.Status)
	}
	if f.BizType != nil {
		w.add("biz_type = ?", *f.BizType)
	}
	if f.Closed != nil {
		if *f.Closed {
			w.add("closed_at IS NOT NULL")
		} else {
			w.add("closed_at IS NULL")
		}
	}
	if f.Buyer != "" {
		w.add("buyer = ?", f.Buyer)
	}
	if kw := strings.TrimSpace(f.Name); kw != "" {
		w.add("name ILIKE ?", likePattern(kw))
	}
	w.timeRange("created_at", f.Created)
	w.timeRange("paid_at", f.Paid)
	return &w
}

func (f *OrderFilter) order() string {
	// 追加 trade_no 作为次序键，保证翻页稳定
	return orderBy(f.Sort, orderSorts, "created_at DESC") + ", trade_no DESC"
}

// OrderList 分页查询订单。
func OrderList(ctx context.Context, q db.Querier, f OrderFilter, p Page) ([]model.Order, int64, error) {
	return listPage[model.Order](ctx, q, cols[model.Order](), "orders", f.where(), f.order(), p)
}

// OrderEach 按过滤条件流式遍历订单（导出 CSV 用），不计算总数；最多遍历 max 条（<=0 不限）。
// fn 返回 error 时中止并原样返回。遍历期间占用一个连接，fn 内不要再用同一个 q 发起查询。
func OrderEach(ctx context.Context, q db.Querier, f OrderFilter, max int, fn func(*model.Order) error) error {
	w := f.where()
	sql := "SELECT " + cols[model.Order]() + " FROM orders" + w.sql() + f.order() + " LIMIT " + w.next(maxLimit(max))
	rows, err := q.Query(ctx, sql, w.args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		o, err := pgx.RowToAddrOfStructByName[model.Order](rows)
		if err != nil {
			return err
		}
		if err := fn(o); err != nil {
			return err
		}
	}
	return rows.Err()
}

// OrderSums 是一组订单的数量与金额合计。
type OrderSums struct {
	Count          int64        `db:"count" json:"count"`
	Amount         money.Amount `db:"amount" json:"amount"`
	PayAmount      money.Amount `db:"pay_amount" json:"pay_amount"`
	MerchantAmount money.Amount `db:"merchant_amount" json:"merchant_amount"`
	Refunded       money.Amount `db:"refunded" json:"refunded"`
}

// OrderSum 按过滤条件汇总订单数量与金额（列表页的合计行；与 OrderList 一样需要带时间范围）。
func OrderSum(ctx context.Context, q db.Querier, f OrderFilter) (*OrderSums, error) {
	w := f.where()
	return getOne[OrderSums](ctx, q, `
		SELECT count(*) AS count,
		       COALESCE(sum(amount), 0)::bigint AS amount,
		       COALESCE(sum(pay_amount), 0)::bigint AS pay_amount,
		       COALESCE(sum(merchant_amount), 0)::bigint AS merchant_amount,
		       COALESCE(sum(refunded), 0)::bigint AS refunded
		FROM orders`+w.sql(), w.args...)
}

// OrderDayCount 是某天某（商户，通道，支付方式）维度的创建订单数。
type OrderDayCount struct {
	MerchantID int64 `db:"merchant_id" json:"merchant_id"`
	ChannelID  int64 `db:"channel_id" json:"channel_id"`
	PayTypeID  int   `db:"pay_type_id" json:"pay_type_id"`
	Count      int   `db:"count" json:"count"`
}

// OrderCountByDay 统计某个业务日内创建的订单数，按（商户，通道，支付方式）分组（stats_rollup 回填 order_count 用）。
// 用创建时间范围限定（命中 orders_created_idx），而不是无索引的 trade_date 列。
func OrderCountByDay(ctx context.Context, q db.Querier, day model.Date) ([]OrderDayCount, error) {
	return getAll[OrderDayCount](ctx, q, `
		SELECT merchant_id, channel_id, pay_type_id, count(*)::int AS count
		FROM orders WHERE created_at >= $1 AND created_at < $2
		GROUP BY merchant_id, channel_id, pay_type_id
		ORDER BY merchant_id, channel_id, pay_type_id`, day.Time(), day.AddDays(1).Time())
}

// OrdersDeleteUnpaidBefore 删除 before 之前创建、从未支付且没有退款/回调记录的订单（cleanup 任务用），返回删除行数。
// 每次最多删除 limit 条，调用方循环直到返回 0。选取走 orders_unpaid_any_created_idx（status = 0 的部分索引，含已关闭订单）。
func OrdersDeleteUnpaidBefore(ctx context.Context, q db.Querier, before time.Time, limit int) (int64, error) {
	return execN(ctx, q, `
		WITH picked AS MATERIALIZED (
			SELECT o.trade_no FROM orders o
			WHERE o.status = 0 AND o.created_at < $1
			  AND NOT EXISTS (SELECT 1 FROM refunds r WHERE r.trade_no = o.trade_no)
			  AND NOT EXISTS (SELECT 1 FROM notify_tasks n WHERE n.trade_no = o.trade_no)
			ORDER BY o.created_at
			LIMIT $2
			FOR UPDATE OF o SKIP LOCKED
		)
		DELETE FROM orders d USING picked
		WHERE d.trade_no = picked.trade_no AND d.status = 0`, before, maxLimit(limit))
}
