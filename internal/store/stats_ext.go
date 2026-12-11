package store

import (
	"context"
	"fmt"
	"time"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
)

// 直接聚合明细表的统计（支付用户、代付、投诉）。调用方负责限制时间跨度；查询都带时间范围，
// 分别命中 0009 迁移里的 orders_buyer_paid_idx、transfers_created_idx、complaints_created_idx。

// ---------------------------------------------------------------- 支付用户

// BuyerStatFilter 是支付用户统计的条件：Paid 为支付时间范围（必须两端都给出）。
type BuyerStatFilter struct {
	Paid       TimeRange
	MerchantID int64
	Buyer      string // 精确匹配
	Sort       string // amount（默认）/ count / last
}

// BuyerStat 是一个支付账号在时间范围内的汇总。
type BuyerStat struct {
	Buyer         string       `db:"buyer" json:"buyer"`
	PaidCount     int64        `db:"paid_count" json:"paid_count"`
	PaidAmount    money.Amount `db:"paid_amount" json:"paid_amount"`
	MerchantCount int64        `db:"merchant_count" json:"merchant_count"`
	IPCount       int64        `db:"ip_count" json:"ip_count"`
	LastPaidAt    time.Time    `db:"last_paid_at" json:"last_paid_at"`
	Blacklisted   bool         `db:"blacklisted" json:"blacklisted"` // 当前是否在支付账号黑名单中（未过期）
	Total         int64        `db:"total" json:"-"`
}

var buyerSorts = map[string]string{
	"amount": "paid_amount DESC, paid_count DESC, buyer",
	"count":  "paid_count DESC, paid_amount DESC, buyer",
	"last":   "last_paid_at DESC, buyer",
}

// BuyerStats 按支付账号（orders.buyer）聚合已支付订单（含已退款、已冻结），返回第 offset 起的 limit 个账号与账号总数。
// now 用于判断黑名单是否过期。
func BuyerStats(ctx context.Context, q db.Querier, f BuyerStatFilter, limit, offset int, now time.Time) ([]BuyerStat, int64, error) {
	order, ok := buyerSorts[f.Sort]
	if !ok {
		order = buyerSorts["amount"]
	}
	var w where
	w.add("buyer <> ''")
	w.add("paid_at >= ?", f.Paid.From)
	w.add("paid_at < ?", f.Paid.To)
	w.add("status IN (1, 2, 3)")
	if f.MerchantID != 0 {
		w.add("merchant_id = ?", f.MerchantID)
	}
	if f.Buyer != "" {
		w.add("buyer = ?", f.Buyer)
	}
	countSQL, countArgs := `SELECT count(DISTINCT buyer) FROM orders`+w.sql(), append([]any(nil), w.args...)
	// order 来自白名单，可安全拼接
	sql := `
		WITH g AS (
			SELECT buyer, count(*)::bigint AS paid_count, COALESCE(sum(pay_amount), 0)::bigint AS paid_amount,
			       count(DISTINCT merchant_id)::bigint AS merchant_count,
			       count(DISTINCT NULLIF(client_ip, ''))::bigint AS ip_count,
			       max(paid_at) AS last_paid_at, count(*) OVER ()::bigint AS total
			FROM orders` + w.sql() + `
			GROUP BY buyer
			ORDER BY ` + order + `
			LIMIT ` + w.next(limit) + ` OFFSET ` + w.next(offset) + `
		)
		SELECT g.*, EXISTS (
			SELECT 1 FROM blacklist b
			WHERE b.kind = ` + fmt.Sprint(model.BlackBuyer) + ` AND b.content = g.buyer
			  AND (b.expire_at IS NULL OR b.expire_at > ` + w.next(now) + `)
		) AS blacklisted
		FROM g ORDER BY ` + order
	rows, err := getAll[BuyerStat](ctx, q, sql, w.args...)
	if err != nil {
		return nil, 0, err
	}
	var total int64
	if len(rows) > 0 {
		total = rows[0].Total
	} else if offset > 0 {
		// 越过末页：单独数一次总数，便于前端回到有效页
		total, err = scalar[int64](ctx, q, countSQL, countArgs...)
		if err != nil {
			return nil, 0, err
		}
	}
	return rows, total, nil
}

// ---------------------------------------------------------------- 代付

// 代付统计的分组维度。
const (
	TransferDimAccount  = "account"
	TransferDimChannel  = "channel"
	TransferDimMerchant = "merchant"
)

// TransferStatFilter 是代付统计的条件：Created 为申请时间范围（必须两端都给出）。
type TransferStatFilter struct {
	Created    TimeRange
	MerchantID int64
	ChannelID  int64
	PayType    string
	Account    string // 精确匹配收款账号
}

func (f *TransferStatFilter) where() *where {
	var w where
	w.add("created_at >= ?", f.Created.From)
	w.add("created_at < ?", f.Created.To)
	if f.MerchantID != 0 {
		w.add("merchant_id = ?", f.MerchantID)
	}
	if f.ChannelID != 0 {
		w.add("channel_id = ?", f.ChannelID)
	}
	if f.PayType != "" {
		w.add("pay_type = ?", f.PayType)
	}
	if f.Account != "" {
		w.add("account = ?", f.Account)
	}
	return &w
}

// TransferSums 是一组代付的合计。金额按状态拆开：成功的计入 success_*，处理中的计入 processing_*。
type TransferSums struct {
	Count            int64        `db:"count" json:"count"`
	Amount           money.Amount `db:"amount" json:"amount"` // 申请金额合计（全部状态）
	SuccessCount     int64        `db:"success_count" json:"success_count"`
	SuccessAmount    money.Amount `db:"success_amount" json:"success_amount"`
	SuccessCost      money.Amount `db:"success_cost" json:"success_cost"` // 成功代付从商户余额扣减的合计（含手续费）
	ProcessingCount  int64        `db:"processing_count" json:"processing_count"`
	ProcessingAmount money.Amount `db:"processing_amount" json:"processing_amount"`
	FailedCount      int64        `db:"failed_count" json:"failed_count"`
	FailedAmount     money.Amount `db:"failed_amount" json:"failed_amount"`
	MerchantCount    int64        `db:"merchant_count" json:"merchant_count"`
	LastCreatedAt    *time.Time   `db:"last_created_at" json:"last_created_at"`
	LastPaidAt       *time.Time   `db:"last_paid_at" json:"last_paid_at"`
}

const transferSumCols = `
	count(*)::bigint AS count,
	COALESCE(sum(amount), 0)::bigint AS amount,
	count(*) FILTER (WHERE status = 1)::bigint AS success_count,
	COALESCE(sum(amount) FILTER (WHERE status = 1), 0)::bigint AS success_amount,
	COALESCE(sum(cost_amount) FILTER (WHERE status = 1), 0)::bigint AS success_cost,
	count(*) FILTER (WHERE status = 0)::bigint AS processing_count,
	COALESCE(sum(amount) FILTER (WHERE status = 0), 0)::bigint AS processing_amount,
	count(*) FILTER (WHERE status = 2)::bigint AS failed_count,
	COALESCE(sum(amount) FILTER (WHERE status = 2), 0)::bigint AS failed_amount,
	count(DISTINCT merchant_id)::bigint AS merchant_count,
	max(created_at) AS last_created_at,
	max(paid_at) AS last_paid_at`

// TransferStatRow 是代付统计的一行：按账号分组时 PayType / Account / Name 有值，按通道 / 商户分组时 Key 为其 ID。
type TransferStatRow struct {
	Key     int64  `db:"key" json:"key"`
	PayType string `db:"pay_type" json:"pay_type"`
	Account string `db:"account" json:"account"`
	Name    string `db:"name" json:"name"`
	TransferSums
	Total int64 `db:"total" json:"-"`
}

// TransferStatsTotal 返回满足条件的代付合计。
func TransferStatsTotal(ctx context.Context, q db.Querier, f TransferStatFilter) (*TransferSums, error) {
	w := f.where()
	return getOne[TransferSums](ctx, q, `SELECT `+transferSumCols+` FROM transfers`+w.sql(), w.args...)
}

// TransferStats 按维度分组汇总代付，按成功金额降序返回第 offset 起的 limit 组与分组总数。dim 为 TransferDimXxx 之一。
func TransferStats(ctx context.Context, q db.Querier, f TransferStatFilter, dim string, limit, offset int) ([]TransferStatRow, int64, error) {
	var keyCols, group string
	switch dim {
	case TransferDimAccount:
		// 同一账号的户名可能不同（输入差异），取最近一次的
		keyCols = `0::bigint AS key, pay_type, account, (array_agg(name ORDER BY created_at DESC))[1] AS name`
		group = `pay_type, account`
	case TransferDimChannel:
		keyCols, group = `channel_id::bigint AS key, '' AS pay_type, '' AS account, '' AS name`, `channel_id`
	case TransferDimMerchant:
		keyCols, group = `merchant_id::bigint AS key, '' AS pay_type, '' AS account, '' AS name`, `merchant_id`
	default:
		return nil, 0, fmt.Errorf("store: 不支持的代付统计维度 %q", dim)
	}
	w := f.where()
	rows, err := getAll[TransferStatRow](ctx, q, `
		SELECT `+keyCols+`, `+transferSumCols+`, count(*) OVER ()::bigint AS total
		FROM transfers`+w.sql()+`
		GROUP BY `+group+`
		ORDER BY success_amount DESC, amount DESC, `+group+`
		LIMIT `+w.next(limit)+` OFFSET `+w.next(offset), w.args...)
	if err != nil {
		return nil, 0, err
	}
	var total int64
	if len(rows) > 0 {
		total = rows[0].Total
	}
	return rows, total, nil
}

// ---------------------------------------------------------------- 投诉

// ComplaintStatFilter 是投诉统计的条件：Created 为投诉时间范围（必须两端都给出）。
type ComplaintStatFilter struct {
	Created    TimeRange
	MerchantID int64
	ChannelID  int64
}

func (f *ComplaintStatFilter) where() *where {
	var w where
	w.add("created_at >= ?", f.Created.From)
	w.add("created_at < ?", f.Created.To)
	if f.MerchantID != 0 {
		w.add("merchant_id = ?", f.MerchantID)
	}
	if f.ChannelID != 0 {
		w.add("channel_id = ?", f.ChannelID)
	}
	return &w
}

// ComplaintSums 是一组投诉的数量与金额，按处理状态拆分。
type ComplaintSums struct {
	Count           int64        `db:"count" json:"count"`
	Amount          money.Amount `db:"amount" json:"amount"`
	PendingCount    int64        `db:"pending_count" json:"pending_count"`
	ProcessingCount int64        `db:"processing_count" json:"processing_count"`
	DoneCount       int64        `db:"done_count" json:"done_count"`
}

const complaintSumCols = `
	count(*)::bigint AS count,
	COALESCE(sum(amount), 0)::bigint AS amount,
	count(*) FILTER (WHERE status = 0)::bigint AS pending_count,
	count(*) FILTER (WHERE status = 1)::bigint AS processing_count,
	count(*) FILTER (WHERE status = 2)::bigint AS done_count`

// ComplaintStatGroup 是投诉按某个维度分组的一行：Key 为通道 / 商户 ID，Kind 为投诉类型，Day 为投诉日期。
type ComplaintStatGroup struct {
	Key  int64      `db:"key" json:"key"`
	Kind string     `db:"kind" json:"kind"`
	Day  model.Date `db:"day" json:"day"`
	ComplaintSums
}

// 投诉统计的分组维度。
const (
	ComplaintDimDay      = "day"
	ComplaintDimChannel  = "channel"
	ComplaintDimMerchant = "merchant"
	ComplaintDimKind     = "kind"
)

// ComplaintStatsTotal 返回满足条件的投诉合计。
func ComplaintStatsTotal(ctx context.Context, q db.Querier, f ComplaintStatFilter) (*ComplaintSums, error) {
	w := f.where()
	return getOne[ComplaintSums](ctx, q, `SELECT `+complaintSumCols+` FROM complaints`+w.sql(), w.args...)
}

// ComplaintStats 按维度分组汇总投诉：按天时按日期升序（日期按 Asia/Shanghai），其余按数量降序取前 limit 项（<=0 不限）。
func ComplaintStats(ctx context.Context, q db.Querier, f ComplaintStatFilter, dim string, limit int) ([]ComplaintStatGroup, error) {
	var keyCols, group, order string
	switch dim {
	case ComplaintDimDay:
		keyCols = `0::bigint AS key, '' AS kind, (created_at AT TIME ZONE 'Asia/Shanghai')::date AS day`
		group, order = `3`, `day`
	case ComplaintDimChannel:
		keyCols, group, order = `channel_id::bigint AS key, '' AS kind, DATE '2000-01-01' AS day`, `channel_id`, `count DESC, key`
	case ComplaintDimMerchant:
		keyCols, group, order = `merchant_id::bigint AS key, '' AS kind, DATE '2000-01-01' AS day`, `merchant_id`, `count DESC, key`
	case ComplaintDimKind:
		keyCols, group, order = `0::bigint AS key, kind, DATE '2000-01-01' AS day`, `kind`, `count DESC, kind`
	default:
		return nil, fmt.Errorf("store: 不支持的投诉统计维度 %q", dim)
	}
	w := f.where()
	return getAll[ComplaintStatGroup](ctx, q, `
		SELECT `+keyCols+`, `+complaintSumCols+`
		FROM complaints`+w.sql()+`
		GROUP BY `+group+`
		ORDER BY `+order+`
		LIMIT `+w.next(maxLimit(limit)), w.args...)
}
