package store

import (
	"context"
	"time"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
)

// SettlementGet 按 ID 查询结算单。
func SettlementGet(ctx context.Context, q db.Querier, id int64) (*model.Settlement, error) {
	return getOne[model.Settlement](ctx, q, `SELECT `+cols[model.Settlement]()+` FROM settlements WHERE id = $1`, id)
}

// SettlementGetForUpdate 查询并锁定结算单（事务内使用）。
func SettlementGetForUpdate(ctx context.Context, q db.Querier, id int64) (*model.Settlement, error) {
	return getOne[model.Settlement](ctx, q, `SELECT `+cols[model.Settlement]()+` FROM settlements WHERE id = $1 FOR UPDATE`, id)
}

// SettlementGetByTransferNo 按关联的代付单号查询结算单（自动打款回写结果时用）。
func SettlementGetByTransferNo(ctx context.Context, q db.Querier, transferNo string) (*model.Settlement, error) {
	if transferNo == "" {
		return nil, ErrNotFound
	}
	return getOne[model.Settlement](ctx, q,
		`SELECT `+cols[model.Settlement]()+` FROM settlements WHERE transfer_no = $1 ORDER BY id DESC LIMIT 1`, transferNo)
}

// SettlementInsert 插入结算单并回填 s（ID 由数据库生成）。余额扣减由调用方在同一事务内经 ledger 完成。
func SettlementInsert(ctx context.Context, q db.Querier, s *model.Settlement) error {
	row, err := getOne[model.Settlement](ctx, q, `
		INSERT INTO settlements (
			merchant_id, batch_no, auto, settle_type, account, name, amount, fee, real_amount,
			status, transfer_no, result, created_at, finished_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, COALESCE($13, now()), $14)
		RETURNING `+cols[model.Settlement](),
		s.MerchantID, s.BatchNo, s.Auto, s.SettleType, s.Account, s.Name, s.Amount, s.Fee, s.RealAmount,
		s.Status, s.TransferNo, s.Result, nullTime(s.CreatedAt), s.FinishedAt)
	if err != nil {
		return err
	}
	*s = *row
	return nil
}

// SettlementMark 把结算单从 from 中的任一状态迁移到 to。
// result 非空时覆盖处理结果；finishedAt 非 nil 时写入完成时间。返回是否命中（未命中 = 状态已被并发改变）。
func SettlementMark(ctx context.Context, q db.Querier, id int64, from []int16, to int16, result string, finishedAt *time.Time) (bool, error) {
	return hit(ctx, q, `
		UPDATE settlements SET status = $3,
			result = CASE WHEN $4 <> '' THEN $4 ELSE result END,
			finished_at = COALESCE($5, finished_at)
		WHERE id = $1 AND status = ANY($2::smallint[])`, id, from, to, truncate(result, 500), finishedAt)
}

// SettlementSetTransfer 记录结算单关联的代付单号。返回是否命中。
func SettlementSetTransfer(ctx context.Context, q db.Querier, id int64, transferNo string) (bool, error) {
	return hit(ctx, q, `UPDATE settlements SET transfer_no = $2 WHERE id = $1`, id, transferNo)
}

// SettlementsAssignBatch 把「待结算且尚未归批」的结算单归入批次 batchNo（按 id 升序最多 limit 条，<=0 不限），
// 返回归入的笔数与实际到账金额（real_amount）合计。应与 SettleBatchInsert / SettleBatchUpdateTotals 在同一事务内调用。
func SettlementsAssignBatch(ctx context.Context, q db.Querier, batchNo string, limit int) (count int, total money.Amount, err error) {
	err = q.QueryRow(ctx, `
		WITH picked AS MATERIALIZED (
			SELECT id FROM settlements WHERE status = 0 AND batch_no = ''
			ORDER BY id LIMIT $2 FOR UPDATE SKIP LOCKED
		), upd AS (
			UPDATE settlements s SET batch_no = $1 FROM picked WHERE s.id = picked.id
			RETURNING s.real_amount
		)
		SELECT count(*)::int, COALESCE(sum(real_amount), 0)::bigint FROM upd`, batchNo, maxLimit(limit)).Scan(&count, &total)
	return count, total, err
}

// SettlementsByBatch 返回某批次的全部结算单（命中 settlements_batch_idx），按 id 升序。
func SettlementsByBatch(ctx context.Context, q db.Querier, batchNo string) ([]model.Settlement, error) {
	if batchNo == "" {
		return []model.Settlement{}, nil
	}
	return getAll[model.Settlement](ctx, q,
		`SELECT `+cols[model.Settlement]()+` FROM settlements WHERE batch_no = $1 ORDER BY id`, batchNo)
}

// SettlementFilter 是结算记录的过滤条件；零值字段不参与过滤。
// MerchantID 命中 settlements_merchant_idx；Status 命中 settlements_status_idx；BatchNo 命中 settlements_batch_idx。
type SettlementFilter struct {
	MerchantID int64
	Status     *int16
	BatchNo    *string // 指向空串表示「尚未归批」
	Auto       *bool
	SettleType int16
	Account    string // 精确匹配收款账号
	Created    TimeRange
}

// SettlementList 分页查询结算单，按 id 倒序。
func SettlementList(ctx context.Context, q db.Querier, f SettlementFilter, p Page) ([]model.Settlement, int64, error) {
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
	return listPage[model.Settlement](ctx, q, cols[model.Settlement](), "settlements", &w, " ORDER BY id DESC", p)
}

// SettlementSums 是一组结算单的笔数与金额合计。
type SettlementSums struct {
	Count      int64        `db:"count" json:"count"`
	Amount     money.Amount `db:"amount" json:"amount"`
	Fee        money.Amount `db:"fee" json:"fee"`
	RealAmount money.Amount `db:"real_amount" json:"real_amount"`
}

// SettlementSumByStatus 汇总某状态下的结算单（merchantID 为 0 表示全部商户）。
func SettlementSumByStatus(ctx context.Context, q db.Querier, merchantID int64, status int16) (*SettlementSums, error) {
	var w where
	w.add("status = ?", status)
	if merchantID != 0 {
		w.add("merchant_id = ?", merchantID)
	}
	return getOne[SettlementSums](ctx, q, `
		SELECT count(*) AS count,
		       COALESCE(sum(amount), 0)::bigint AS amount,
		       COALESCE(sum(fee), 0)::bigint AS fee,
		       COALESCE(sum(real_amount), 0)::bigint AS real_amount
		FROM settlements`+w.sql(), w.args...)
}

// ---------------------------------------------------------------- settle_batches

// SettleBatchInsert 插入结算批次并回填 b。批次号重复返回唯一冲突错误。
func SettleBatchInsert(ctx context.Context, q db.Querier, b *model.SettleBatch) error {
	row, err := getOne[model.SettleBatch](ctx, q, `
		INSERT INTO settle_batches (batch_no, total_amount, count, status, created_at)
		VALUES ($1, $2, $3, $4, COALESCE($5, now()))
		RETURNING `+cols[model.SettleBatch](),
		b.BatchNo, b.TotalAmount, b.Count, b.Status, nullTime(b.CreatedAt))
	if err != nil {
		return err
	}
	*b = *row
	return nil
}

// SettleBatchGet 按批次号查询。
func SettleBatchGet(ctx context.Context, q db.Querier, batchNo string) (*model.SettleBatch, error) {
	return getOne[model.SettleBatch](ctx, q, `SELECT `+cols[model.SettleBatch]()+` FROM settle_batches WHERE batch_no = $1`, batchNo)
}

// SettleBatchList 分页查询结算批次，按创建时间倒序。
func SettleBatchList(ctx context.Context, q db.Querier, p Page) ([]model.SettleBatch, int64, error) {
	var w where
	return listPage[model.SettleBatch](ctx, q, cols[model.SettleBatch](), "settle_batches", &w, " ORDER BY created_at DESC, batch_no DESC", p)
}

// SettleBatchUpdateTotals 更新批次的合计金额与笔数。返回是否命中。
func SettleBatchUpdateTotals(ctx context.Context, q db.Querier, batchNo string, total money.Amount, count int) (bool, error) {
	return hit(ctx, q, `UPDATE settle_batches SET total_amount = $2, count = $3 WHERE batch_no = $1`, batchNo, total, count)
}

// SettleBatchMarkDone 把进行中的批次置为已完成。仅 status=0 时命中。
func SettleBatchMarkDone(ctx context.Context, q db.Querier, batchNo string) (bool, error) {
	return hit(ctx, q, `UPDATE settle_batches SET status = 1 WHERE batch_no = $1 AND status = 0`, batchNo)
}

// SettlementsMarkDoneByBatchReturning 与 SettlementsMarkDoneByBatch 相同，并返回被标记完成的结算单（记账用）。
func SettlementsMarkDoneByBatchReturning(ctx context.Context, q db.Querier, batchNo string, at time.Time) ([]model.Settlement, error) {
	if batchNo == "" {
		return nil, nil
	}
	return getAll[model.Settlement](ctx, q, `
		UPDATE settlements SET status = 1, finished_at = $2
		WHERE batch_no = $1 AND status = 0
		RETURNING `+cols[model.Settlement](), batchNo, at)
}
