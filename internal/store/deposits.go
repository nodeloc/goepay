package store

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
)

// int64List 查询单列 BIGINT；无结果返回空切片。
func int64List(ctx context.Context, q db.Querier, sql string, args ...any) ([]int64, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = []int64{}
	}
	return out, nil
}

// ---------------------------------------------------------------- merchant_deposits

// DepositGet 查询商户的保证金账户；没有记录返回 (nil, nil)（未缴过、也没有单独设置额度）。
func DepositGet(ctx context.Context, q db.Querier, merchantID int64) (*model.MerchantDeposit, error) {
	return optional(getOne[model.MerchantDeposit](ctx, q,
		`SELECT `+cols[model.MerchantDeposit]()+` FROM merchant_deposits WHERE merchant_id = $1`, merchantID))
}

// DepositGetForUpdate 取得并锁定商户的保证金账户，不存在时先创建一行空账户（事务内使用）。
// 加锁顺序约定：需要同时变更余额与保证金时，先锁商户行（ledger.Change），再锁保证金账户。
func DepositGetForUpdate(ctx context.Context, q db.Querier, merchantID int64) (*model.MerchantDeposit, error) {
	if _, err := q.Exec(ctx,
		`INSERT INTO merchant_deposits (merchant_id) VALUES ($1) ON CONFLICT (merchant_id) DO NOTHING`, merchantID); err != nil {
		return nil, err
	}
	return getOne[model.MerchantDeposit](ctx, q,
		`SELECT `+cols[model.MerchantDeposit]()+` FROM merchant_deposits WHERE merchant_id = $1 FOR UPDATE`, merchantID)
}

// DepositSetBalance 把保证金余额从 before 改为 after。仅供 growth 服务在已锁定账户行后调用；
// 返回 false 说明余额被未加锁的路径改动过（属于 bug）。
func DepositSetBalance(ctx context.Context, q db.Querier, merchantID int64, before, after money.Amount) (bool, error) {
	return hit(ctx, q,
		`UPDATE merchant_deposits SET balance = $3, updated_at = now() WHERE merchant_id = $1 AND balance = $2`,
		merchantID, before, after)
}

// DepositSetRequired 设置应缴额度（nil = 使用系统默认额度）。账户不存在时创建。
func DepositSetRequired(ctx context.Context, q db.Querier, merchantID int64, required *money.Amount) error {
	_, err := q.Exec(ctx, `
		INSERT INTO merchant_deposits (merchant_id, required) VALUES ($1, $2)
		ON CONFLICT (merchant_id) DO UPDATE SET required = EXCLUDED.required, updated_at = now()`, merchantID, required)
	return err
}

// DepositFilter 是保证金账户列表的过滤条件。
type DepositFilter struct {
	MerchantID int64
	OnlyHeld   bool         // 只看已缴金额 > 0 的账户
	OnlyOwing  bool         // 只看未缴足的账户（按 DefaultRequired 计算未单独设置额度的商户）
	Default    money.Amount // 系统默认应缴额度
}

// DepositList 分页查询保证金账户（只含有账户记录的商户），按商户 ID 倒序。
func DepositList(ctx context.Context, q db.Querier, f DepositFilter, p Page) ([]model.MerchantDeposit, int64, error) {
	var w where
	if f.MerchantID != 0 {
		w.add("merchant_id = ?", f.MerchantID)
	}
	if f.OnlyHeld {
		w.add("balance > 0")
	}
	if f.OnlyOwing {
		w.add("COALESCE(required, ?) > balance", f.Default)
	}
	return listPage[model.MerchantDeposit](ctx, q, cols[model.MerchantDeposit](), "merchant_deposits", &w,
		" ORDER BY merchant_id DESC", p)
}

// DepositTotals 是保证金总览。
type DepositTotals struct {
	Accounts int64        `db:"accounts" json:"accounts"`
	Balance  money.Amount `db:"balance" json:"balance"`
}

// DepositSummary 返回已缴保证金的账户数与合计。
func DepositSummary(ctx context.Context, q db.Querier) (*DepositTotals, error) {
	return getOne[DepositTotals](ctx, q, `
		SELECT count(*) FILTER (WHERE balance > 0) AS accounts, COALESCE(sum(balance), 0)::bigint AS balance
		FROM merchant_deposits`)
}

// ---------------------------------------------------------------- deposit_records

// DepositRecordInsert 写入一条保证金流水并回填 r。
func DepositRecordInsert(ctx context.Context, q db.Querier, r *model.DepositRecord) error {
	row, err := getOne[model.DepositRecord](ctx, q, `
		INSERT INTO deposit_records (merchant_id, direction, amount, balance_before, balance_after, biz_type, trade_no,
			request_id, remark, operator, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, COALESCE($11, now()))
		RETURNING `+cols[model.DepositRecord](),
		r.MerchantID, r.Direction, r.Amount, r.BalanceBefore, r.BalanceAfter, r.BizType, r.TradeNo,
		r.RequestID, r.Remark, r.Operator, nullTime(r.CreatedAt))
	if err != nil {
		return err
	}
	*r = *row
	return nil
}

// DepositRecordGetByRequest 按幂等键查询；没有返回 (nil, nil)。
func DepositRecordGetByRequest(ctx context.Context, q db.Querier, merchantID int64, requestID string) (*model.DepositRecord, error) {
	if requestID == "" {
		return nil, nil
	}
	return optional(getOne[model.DepositRecord](ctx, q,
		`SELECT `+cols[model.DepositRecord]()+` FROM deposit_records WHERE merchant_id = $1 AND request_id = $2`,
		merchantID, requestID))
}

// DepositRecordFilter 是保证金流水的过滤条件。
type DepositRecordFilter struct {
	MerchantID int64
	BizType    string
	TradeNo    string
	Created    TimeRange
}

// DepositRecordList 分页查询保证金流水，按 id 倒序。
func DepositRecordList(ctx context.Context, q db.Querier, f DepositRecordFilter, p Page) ([]model.DepositRecord, int64, error) {
	var w where
	if f.MerchantID != 0 {
		w.add("merchant_id = ?", f.MerchantID)
	}
	if f.BizType != "" {
		w.add("biz_type = ?", f.BizType)
	}
	if f.TradeNo != "" {
		w.add("trade_no = ?", f.TradeNo)
	}
	w.timeRange("created_at", f.Created)
	return listPage[model.DepositRecord](ctx, q, cols[model.DepositRecord](), "deposit_records", &w, " ORDER BY id DESC", p)
}

// DepositRecordsOfMerchant 返回某商户的全部保证金流水（按 id 升序）。用于对账与测试。
func DepositRecordsOfMerchant(ctx context.Context, q db.Querier, merchantID int64) ([]model.DepositRecord, error) {
	return getAll[model.DepositRecord](ctx, q,
		`SELECT `+cols[model.DepositRecord]()+` FROM deposit_records WHERE merchant_id = $1 ORDER BY id`, merchantID)
}

// DepositCrossSums 是保证金与余额两本账之间划转的合计（对账用）。
type DepositCrossSums struct {
	BalanceIn  money.Amount `db:"balance_in"`  // 余额流水「划入保证金」合计（余额减少）
	BalanceOut money.Amount `db:"balance_out"` // 余额流水「保证金转回」合计（余额增加）
	DepositIn  money.Amount `db:"deposit_in"`  // 保证金流水中来自余额的增加（订单收入划入、主动缴纳）
	DepositOut money.Amount `db:"deposit_out"` // 保证金流水中回到余额的减少（退还、抵扣欠款）
}

// DepositCross 统计某商户两本账之间的划转合计：两边应当分别相等（扣罚只出现在保证金一侧，不参与比对）。
func DepositCross(ctx context.Context, q db.Querier, merchantID int64) (*DepositCrossSums, error) {
	return getOne[DepositCrossSums](ctx, q, `
		SELECT
		  (SELECT COALESCE(sum(amount), 0) FROM balance_records WHERE merchant_id = $1 AND biz_type = $2)::bigint AS balance_in,
		  (SELECT COALESCE(sum(amount), 0) FROM balance_records WHERE merchant_id = $1 AND biz_type = $3)::bigint AS balance_out,
		  (SELECT COALESCE(sum(amount), 0) FROM deposit_records WHERE merchant_id = $1 AND biz_type IN ($4, $5))::bigint AS deposit_in,
		  (SELECT COALESCE(sum(amount), 0) FROM deposit_records WHERE merchant_id = $1 AND biz_type IN ($6, $7))::bigint AS deposit_out`,
		merchantID, model.BalDepositIn, model.BalDepositOut, model.DepOrderHold, model.DepPayIn, model.DepRefund, model.DepOffset)
}
