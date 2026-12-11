package store

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
)

// 本文件是管理后台 / 结算代付 / 统计所需的追加查询（不改动既有函数）。

// ---------------------------------------------------------------- 商户

// MerchantsByIDs 按 ID 批量查询商户（列表页给订单、退款等行补充商户信息用）；ids 为空返回空切片。
func MerchantsByIDs(ctx context.Context, q db.Querier, ids []int64) ([]model.Merchant, error) {
	if len(ids) == 0 {
		return []model.Merchant{}, nil
	}
	return getAll[model.Merchant](ctx, q,
		`SELECT `+cols[model.Merchant]()+` FROM merchants WHERE id = ANY($1::bigint[]) ORDER BY id`, ids)
}

// KeyCount 是「某个键 → 数量」的一行（按状态 / 分组统计用）。
type KeyCount struct {
	Key   int64 `db:"key" json:"key"`
	Count int64 `db:"count" json:"count"`
}

// countByTables 是 CountBy 允许的「表 → 可分组列」白名单。
var countByTables = map[string]map[string]bool{
	"merchants":        {"status": true, "group_id": true},
	"settlements":      {"status": true},
	"refunds":          {"status": true},
	"complaints":       {"status": true},
	"transfers":        {"status": true},
	"merchant_domains": {"status": true},
	"notify_tasks":     {"status": true},
	"invite_codes":     {"status": true},
}

// CountBy 统计某张表按某列分组的行数（表名与列名必须在白名单内，用于列表页的状态页签与侧栏角标）。
func CountBy(ctx context.Context, q db.Querier, table, col string) (map[int64]int64, error) {
	if !countByTables[table][col] {
		return nil, ErrNotFound
	}
	// 表名 / 列名来自白名单，可安全拼接
	rows, err := getAll[KeyCount](ctx, q, `SELECT `+col+`::bigint AS key, count(*) AS count FROM `+table+` GROUP BY `+col)
	if err != nil {
		return nil, err
	}
	out := make(map[int64]int64, len(rows))
	for _, r := range rows {
		out[r.Key] = r.Count
	}
	return out, nil
}

// ---------------------------------------------------------------- 结算

func settlementWhere(f SettlementFilter) *where {
	var w where
	if f.MerchantID != 0 {
		w.add("merchant_id = ?", f.MerchantID)
	}
	if f.Status != nil {
		w.add("status = ?", *f.Status)
	}
	if f.BatchNo != nil {
		w.add("batch_no = ?", *f.BatchNo)
	}
	if f.Auto != nil {
		w.add("auto = ?", *f.Auto)
	}
	if f.SettleType != 0 {
		w.add("settle_type = ?", f.SettleType)
	}
	if f.Account != "" {
		w.add("account = ?", f.Account)
	}
	w.timeRange("created_at", f.Created)
	return &w
}

// SettlementSum 按过滤条件汇总结算单的笔数与金额（列表页合计行）。
func SettlementSum(ctx context.Context, q db.Querier, f SettlementFilter) (*SettlementSums, error) {
	w := settlementWhere(f)
	return getOne[SettlementSums](ctx, q, `
		SELECT count(*) AS count,
		       COALESCE(sum(amount), 0)::bigint AS amount,
		       COALESCE(sum(fee), 0)::bigint AS fee,
		       COALESCE(sum(real_amount), 0)::bigint AS real_amount
		FROM settlements`+w.sql(), w.args...)
}

// SettlementSumFinished 汇总完成时间落在 r 内的已完成结算单（仪表盘「今日已结算」用）。
func SettlementSumFinished(ctx context.Context, q db.Querier, r TimeRange) (*SettlementSums, error) {
	var w where
	w.add("status = ?", int16(model.SettleDone))
	w.timeRange("finished_at", r)
	return getOne[SettlementSums](ctx, q, `
		SELECT count(*) AS count,
		       COALESCE(sum(amount), 0)::bigint AS amount,
		       COALESCE(sum(fee), 0)::bigint AS fee,
		       COALESCE(sum(real_amount), 0)::bigint AS real_amount
		FROM settlements`+w.sql(), w.args...)
}

// SettlementAutoExistsSince 判断商户在 since 之后是否已有系统自动生成的结算单（自动结算「每商户每天一单」的幂等闸门）。
// 已驳回的不算（驳回后余额已退回，允许重新生成）。
func SettlementAutoExistsSince(ctx context.Context, q db.Querier, merchantID int64, since time.Time) (bool, error) {
	return scalar[bool](ctx, q, `
		SELECT EXISTS (
			SELECT 1 FROM settlements WHERE merchant_id = $1 AND auto AND status <> 3 AND created_at >= $2
		)`, merchantID, since)
}

// SettlementsMarkDoneByBatch 把某批次内仍待结算的结算单全部置为已完成，返回命中的行数。
func SettlementsMarkDoneByBatch(ctx context.Context, q db.Querier, batchNo string, at time.Time) (int64, error) {
	if batchNo == "" {
		return 0, nil
	}
	return execN(ctx, q, `
		UPDATE settlements SET status = 1, finished_at = $2
		WHERE batch_no = $1 AND status = 0`, batchNo, at)
}

// SettlementsOpenInBatch 返回某批次内尚未结束（待结算 / 处理中）的结算单数量。
func SettlementsOpenInBatch(ctx context.Context, q db.Querier, batchNo string) (int64, error) {
	return scalar[int64](ctx, q, `SELECT count(*) FROM settlements WHERE batch_no = $1 AND status IN (0, 2)`, batchNo)
}

// ---------------------------------------------------------------- 退款

// RefundSums 是一组退款的笔数与金额合计。
type RefundSums struct {
	Count        int64        `db:"count" json:"count"`
	Amount       money.Amount `db:"amount" json:"amount"`
	DeductAmount money.Amount `db:"deduct_amount" json:"deduct_amount"`
}

// RefundSum 按过滤条件汇总退款（与 RefundList 相同的条件；不带单号/商户时请传 Created 时间范围）。
func RefundSum(ctx context.Context, q db.Querier, f RefundFilter) (*RefundSums, error) {
	var w where
	if f.RefundNo != "" {
		w.add("refund_no = ?", f.RefundNo)
	}
	if f.MerchantID != 0 {
		w.add("merchant_id = ?", f.MerchantID)
	}
	if f.OutRefundNo != "" {
		w.add("out_refund_no = ?", f.OutRefundNo)
	}
	if f.TradeNo != "" {
		w.add("trade_no = ?", f.TradeNo)
	}
	if f.Status != nil {
		w.add("status = ?", *f.Status)
	}
	if len(f.Statuses) > 0 {
		w.add("status = ANY(?)", f.Statuses)
	}
	if f.Source != nil {
		w.add("source = ?", *f.Source)
	}
	w.timeRange("created_at", f.Created)
	return getOne[RefundSums](ctx, q, `
		SELECT count(*) AS count,
		       COALESCE(sum(amount), 0)::bigint AS amount,
		       COALESCE(sum(deduct_amount), 0)::bigint AS deduct_amount
		FROM refunds`+w.sql(), w.args...)
}

// ---------------------------------------------------------------- 资金明细

// BalanceRecordEach 按过滤条件流式遍历余额流水（导出 CSV 用），按 id 倒序，最多 max 条（<=0 不限）。
// 遍历期间占用一个连接，fn 内不要再用同一个 q 发起查询。
func BalanceRecordEach(ctx context.Context, q db.Querier, f BalanceRecordFilter, max int, fn func(*model.BalanceRecord) error) error {
	var w where
	if f.MerchantID != 0 {
		w.add("merchant_id = ?", f.MerchantID)
	}
	if f.TradeNo != "" {
		w.add("trade_no = ?", f.TradeNo)
	}
	if f.BizType != "" {
		w.add("biz_type = ?", f.BizType)
	}
	if f.Direction != 0 {
		w.add("direction = ?", f.Direction)
	}
	w.timeRange("created_at", f.Created)
	sql := "SELECT " + cols[model.BalanceRecord]() + " FROM balance_records" + w.sql() + " ORDER BY id DESC LIMIT " + w.next(maxLimit(max))
	rows, err := q.Query(ctx, sql, w.args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		r, err := pgx.RowToAddrOfStructByName[model.BalanceRecord](rows)
		if err != nil {
			return err
		}
		if err := fn(r); err != nil {
			return err
		}
	}
	return rows.Err()
}

// ---------------------------------------------------------------- 通道引用

// ChannelRefs 是通道被引用的情况（删除前检查）。
type ChannelRefs struct {
	Orders    bool  `db:"orders" json:"orders"`       // 是否有订单使用过该通道
	Transfers bool  `db:"transfers" json:"transfers"` // 是否有代付单使用过该通道
	Rules     int64 `db:"rules" json:"rules"`         // 引用它的商户组规则数
	Rolls     int64 `db:"rolls" json:"rolls"`         // 包含它的轮询组数
}

// InUse 是否存在任何引用。
func (r *ChannelRefs) InUse() bool { return r.Orders || r.Transfers || r.Rules > 0 || r.Rolls > 0 }

// ChannelRefsGet 统计通道被订单、代付单、商户组规则、轮询组引用的情况。
func ChannelRefsGet(ctx context.Context, q db.Querier, id int64) (*ChannelRefs, error) {
	item := `[{"channel_id":` + strconv.FormatInt(id, 10) + `}]`
	return getOne[ChannelRefs](ctx, q, `
		SELECT EXISTS (SELECT 1 FROM orders WHERE channel_id = $1) AS orders,
		       EXISTS (SELECT 1 FROM transfers WHERE channel_id = $1) AS transfers,
		       (SELECT count(*) FROM group_pay_rules WHERE channel_id = $1) AS rules,
		       (SELECT count(*) FROM channel_rolls WHERE items @> $2::jsonb) AS rolls`, id, item)
}

// PayTypeChannelCount 返回某支付方式下的通道数量（删除支付方式前检查）。
func PayTypeChannelCount(ctx context.Context, q db.Querier, payTypeID int) (int64, error) {
	return scalar[int64](ctx, q, `SELECT count(*) FROM channels WHERE pay_type_id = $1`, payTypeID)
}

// ---------------------------------------------------------------- 统计

// StatsDayGroup 是「某天 × 某维度取值」的统计合计。
type StatsDayGroup struct {
	Day model.Date `db:"day" json:"day"`
	Key int64      `db:"key" json:"key"`
	StatsSums
}

// StatsByDayAndDim 按「天 × 维度」汇总（升序），用于趋势图按支付方式 / 通道分系列。dim 必须是 StatsDimXxx 之一。
func StatsByDayAndDim(ctx context.Context, q db.Querier, f StatsFilter, dim string) ([]StatsDayGroup, error) {
	if !statsDims[dim] {
		return nil, ErrNotFound
	}
	w := f.where()
	return getAll[StatsDayGroup](ctx, q, `SELECT day, `+dim+`::bigint AS key, `+statsSumCols+` FROM stats_daily`+w.sql()+
		` GROUP BY day, `+dim+` ORDER BY day, key`, w.args...)
}

// StatsDelta 是某个业务日、某个统计维度上「订单事实 − 聚合表现值」的差额（stats_daily 校准用）。
// 维度：stats_daily 为（商户，通道，支付方式），stats_region_daily 为（商户，省份），不用的列为零值。
type StatsDelta struct {
	MerchantID     int64        `db:"merchant_id"`
	ChannelID      int64        `db:"channel_id"`
	PayTypeID      int          `db:"pay_type_id"`
	Province       int16        `db:"province"`
	PaidCount      int64        `db:"paid_count"`
	PaidAmount     money.Amount `db:"paid_amount"`
	MerchantAmount money.Amount `db:"merchant_amount"`
	Profit         money.Amount `db:"profit"`
	RefundCount    int64        `db:"refund_count"`
	RefundAmount   money.Amount `db:"refund_amount"`
}

// statsFactsCTE 是某个业务日的成交与退款事实（$2 / $3 为当日起止时间），按 dims 分组。
//
// 口径：成交 = 支付时间落在当日、状态为已支付/已退款/已冻结的订单，金额取买家实付；退款 = 完成时间落在当日的成功退款。
// 支付时间与创建时间的跨度按 lookback 估计（订单有效期上限 1 天，回看 3 天；退款回看 30 天）。
func statsFactsCTE(dims string) string {
	return `
		paid AS (
			SELECT ` + dims + `,
			       count(*)::bigint AS paid_count,
			       COALESCE(sum(pay_amount), 0)::bigint AS paid_amount,
			       COALESCE(sum(merchant_amount), 0)::bigint AS merchant_amount,
			       COALESCE(sum(profit), 0)::bigint AS profit
			FROM orders o
			WHERE created_at >= $2::timestamptz - interval '3 days' AND created_at < $3
			  AND paid_at >= $2 AND paid_at < $3 AND status IN (1, 2, 3)
			GROUP BY ` + dims + `
		), refunded AS (
			SELECT ` + dims + `,
			       count(*)::bigint AS refund_count,
			       COALESCE(sum(r.amount), 0)::bigint AS refund_amount
			FROM refunds r JOIN orders o ON o.trade_no = r.trade_no
			WHERE r.created_at >= $2::timestamptz - interval '30 days' AND r.created_at < $3
			  AND r.status = 1 AND r.finished_at >= $2 AND r.finished_at < $3
			GROUP BY ` + dims + `
		)`
}

// statsDriftSQL 返回「事实 − 聚合表现值」不为零的维度（table 为 stats_daily 或 stats_region_daily）。
func statsDriftSQL(table, dims, using string) string {
	return `
		WITH ` + statsFactsCTE("o."+strings.ReplaceAll(dims, ", ", ", o.")) + `,
		cur AS (
			SELECT ` + dims + `, paid_count::bigint AS paid_count, paid_amount, merchant_amount, profit,
			       refund_count::bigint AS refund_count, refund_amount
			FROM ` + table + ` WHERE day = $1
		), keys AS (
			SELECT ` + dims + ` FROM paid UNION SELECT ` + dims + ` FROM refunded UNION SELECT ` + dims + ` FROM cur
		), diff AS (
			SELECT k.*,
			       COALESCE(p.paid_count, 0) - COALESCE(c.paid_count, 0) AS paid_count,
			       COALESCE(p.paid_amount, 0) - COALESCE(c.paid_amount, 0) AS paid_amount,
			       COALESCE(p.merchant_amount, 0) - COALESCE(c.merchant_amount, 0) AS merchant_amount,
			       COALESCE(p.profit, 0) - COALESCE(c.profit, 0) AS profit,
			       COALESCE(f.refund_count, 0) - COALESCE(c.refund_count, 0) AS refund_count,
			       COALESCE(f.refund_amount, 0) - COALESCE(c.refund_amount, 0) AS refund_amount
			FROM keys k
			LEFT JOIN paid p USING (` + using + `)
			LEFT JOIN refunded f USING (` + using + `)
			LEFT JOIN cur c USING (` + using + `)
		)
		SELECT * FROM diff
		WHERE (paid_count, paid_amount, merchant_amount, profit, refund_count, refund_amount) <> (0, 0, 0, 0, 0, 0)
		ORDER BY ` + dims
}

// StatsDriftDay 用 orders / refunds 的事实与 stats_daily 的现值对比某个业务日，返回有差额的维度（stats_rollup 校准昨日用）。
//
// 必须在 REPEATABLE READ 事务（或单条语句）内调用：事实与现值取自同一个快照。支付成功事务在同一事务内既改订单又累加统计，
// 因此快照内两者的差额只反映真正的偏差，与并发入账无关；之后用 StatsApplyDelta 以增量方式合并，
// 快照之后提交的入账照常累加，不会丢失也不会被覆盖。整个过程不加表锁、不阻塞入账。
func StatsDriftDay(ctx context.Context, q db.Querier, day model.Date) ([]StatsDelta, error) {
	return statsDrift(ctx, q, statsDriftSQL("stats_daily", "merchant_id, channel_id, pay_type_id", "merchant_id, channel_id, pay_type_id"), day)
}

func statsDrift(ctx context.Context, q db.Querier, sql string, day model.Date) ([]StatsDelta, error) {
	rows, err := q.Query(ctx, sql, day, day.Time(), day.AddDays(1).Time())
	if err != nil {
		return nil, err
	}
	// 两张表的维度列不同，按名宽松映射（缺的列保持零值）
	return pgx.CollectRows(rows, pgx.RowToStructByNameLax[StatsDelta])
}

// StatsApplyDelta 把 StatsDriftDay 算出的差额以增量方式合并进 stats_daily（只锁有差额的那几行），返回合并的行数。
// 与支付成功事务一样先锁 stats_daily 的行；调用方在同一事务内若还要合并地区统计，须放在之后（锁顺序 stats_daily → stats_region_daily）。
func StatsApplyDelta(ctx context.Context, q db.Querier, day model.Date, deltas []StatsDelta) (int64, error) {
	for _, d := range deltas {
		if _, err := q.Exec(ctx, `
			INSERT INTO stats_daily AS s (day, merchant_id, channel_id, pay_type_id,
				paid_count, paid_amount, merchant_amount, profit, refund_count, refund_amount)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
			ON CONFLICT (day, merchant_id, channel_id, pay_type_id) DO UPDATE SET
				paid_count = s.paid_count + EXCLUDED.paid_count, paid_amount = s.paid_amount + EXCLUDED.paid_amount,
				merchant_amount = s.merchant_amount + EXCLUDED.merchant_amount, profit = s.profit + EXCLUDED.profit,
				refund_count = s.refund_count + EXCLUDED.refund_count, refund_amount = s.refund_amount + EXCLUDED.refund_amount`,
			day, d.MerchantID, d.ChannelID, d.PayTypeID, d.PaidCount, d.PaidAmount, d.MerchantAmount, d.Profit, d.RefundCount, d.RefundAmount); err != nil {
			return 0, err
		}
	}
	return int64(len(deltas)), nil
}

// StatsRaiseOrderCount 回填某日某维度的创建订单数，但只增不减：
// 未支付订单会被清理任务删除，重新统计时数量可能变小，历史的下单数（成功率的分母）不应因此回退。
func StatsRaiseOrderCount(ctx context.Context, q db.Querier, day model.Date, merchantID, channelID int64, payTypeID int, count int) error {
	_, err := q.Exec(ctx, `
		INSERT INTO stats_daily (day, merchant_id, channel_id, pay_type_id, order_count)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (day, merchant_id, channel_id, pay_type_id) DO UPDATE
		SET order_count = GREATEST(stats_daily.order_count, EXCLUDED.order_count)
		WHERE stats_daily.order_count < EXCLUDED.order_count`,
		day, merchantID, channelID, payTypeID, count)
	return err
}

// ---------------------------------------------------------------- 仪表盘

// OrdersRecent 返回 since 之后创建的最新 limit 笔订单（走 orders_created_idx，不计算总数；仪表盘「最近订单」用）。
// merchantID 非 0 时只看该商户（走 orders_merchant_created_idx）。
func OrdersRecent(ctx context.Context, q db.Querier, merchantID int64, since time.Time, limit int) ([]model.Order, error) {
	if merchantID != 0 {
		return getAll[model.Order](ctx, q, `
			SELECT `+cols[model.Order]()+` FROM orders WHERE merchant_id = $1 AND created_at >= $2
			ORDER BY created_at DESC, trade_no DESC LIMIT $3`, merchantID, since, maxLimit(limit))
	}
	return getAll[model.Order](ctx, q, `
		SELECT `+cols[model.Order]()+` FROM orders WHERE created_at >= $1
		ORDER BY created_at DESC, trade_no DESC LIMIT $2`, since, maxLimit(limit))
}

// PendingCounts 是后台各模块「待处理」数量（侧栏角标与仪表盘待办）。
type PendingCounts struct {
	Complaints  int64 `db:"complaints" json:"complaints"`   // 待处理投诉
	Merchants   int64 `db:"merchants" json:"merchants"`     // 待审核商户
	Settlements int64 `db:"settlements" json:"settlements"` // 待结算
	Transfers   int64 `db:"transfers" json:"transfers"`     // 处理中的代付
	Refunds     int64 `db:"refunds" json:"refunds"`         // 处理中与异常待人工的退款
	Domains     int64 `db:"domains" json:"domains"`         // 待审核域名
}

// PendingCountsGet 一次查询取回全部待处理数量（各子查询都命中状态索引或小表）。
func PendingCountsGet(ctx context.Context, q db.Querier) (*PendingCounts, error) {
	return getOne[PendingCounts](ctx, q, `
		SELECT (SELECT count(*) FROM complaints WHERE status = 0) AS complaints,
		       (SELECT count(*) FROM merchants WHERE status = 2) AS merchants,
		       (SELECT count(*) FROM settlements WHERE status = 0) AS settlements,
		       (SELECT count(*) FROM transfers WHERE status = 0) AS transfers,
		       (SELECT count(*) FROM refunds WHERE status IN (0, 3)) AS refunds,
		       (SELECT count(*) FROM merchant_domains WHERE status = 0) AS domains`)
}

// RollRuleCount 返回引用某轮询组的商户组支付规则数量（删除轮询组前检查）。
func RollRuleCount(ctx context.Context, q db.Querier, rollID int64) (int64, error) {
	return scalar[int64](ctx, q, `SELECT count(*) FROM group_pay_rules WHERE roll_id = $1`, rollID)
}

// AdminsLock 在事务里锁住全部管理员行（按 id 顺序加 FOR UPDATE）。
// 修改或删除管理员前调用，保证「至少保留一个启用的超级管理员」的检查不被并发穿透。
func AdminsLock(ctx context.Context, tx pgx.Tx) error {
	rows, err := tx.Query(ctx, `SELECT id FROM admin_users ORDER BY id FOR UPDATE`)
	if err != nil {
		return err
	}
	rows.Close()
	return rows.Err()
}
