package importer

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/store"
)

// batchSize 是一次往返发送的语句数。
const batchSize = 500

// batcher 把逐行的 INSERT 攒成批量发送（pgx.Batch：一次网络往返、语句自动预编译），并保持入队顺序。
type batcher struct {
	tx    pgx.Tx
	batch *pgx.Batch
	items []batchItem
}

type batchItem struct {
	label string           // 出错时用于定位的说明（表名 + 记录标识，不含敏感值）
	after func(rows int64) // 可选：拿到受影响行数后的回调
}

func newBatcher(tx pgx.Tx) *batcher { return &batcher{tx: tx, batch: &pgx.Batch{}} }

// add 入队一条语句；攒满后自动发送。
func (b *batcher) add(ctx context.Context, label string, after func(int64), sql string, args ...any) error {
	b.batch.Queue(sql, args...)
	b.items = append(b.items, batchItem{label, after})
	if len(b.items) >= batchSize {
		return b.flush(ctx)
	}
	return nil
}

// flush 发送已入队的语句并依次执行回调。
func (b *batcher) flush(ctx context.Context) error {
	if len(b.items) == 0 {
		return nil
	}
	items, batch := b.items, b.batch
	b.items, b.batch = nil, &pgx.Batch{}
	br := b.tx.SendBatch(ctx, batch)
	for _, it := range items {
		tag, err := br.Exec()
		if err != nil {
			_ = br.Close()
			return fmt.Errorf("写入 %s 失败：%w", it.label, err)
		}
		if it.after != nil {
			it.after(tag.RowsAffected())
		}
	}
	return br.Close()
}

// ---------------------------------------------------------------- 统计重建

// rebuildStats 用导入后的 orders / refunds 重建 stats_daily，口径与交易核心一致：
//
//   - order_count：按创建时间所在的业务日（Asia/Shanghai）统计创建订单数；
//   - paid_count / paid_amount / merchant_amount / profit：按支付时间所在的业务日统计已支付（含已退款、已冻结）订单，
//     paid_amount 取买家实付；
//   - refund_count / refund_amount：按退款完成时间所在的业务日统计成功的退款，维度取原订单的通道与支付方式。
func (im *importer) rebuildStats(ctx context.Context) error {
	if _, err := im.tx.Exec(ctx, `DELETE FROM stats_daily`); err != nil {
		return err
	}
	tag, err := im.tx.Exec(ctx, `
		INSERT INTO stats_daily (day, merchant_id, channel_id, pay_type_id,
			order_count, paid_count, paid_amount, merchant_amount, profit, refund_count, refund_amount)
		SELECT day, merchant_id, channel_id, pay_type_id,
			sum(oc)::int, sum(pc)::int, sum(pa)::bigint, sum(ma)::bigint, sum(pf)::bigint, sum(rc)::int, sum(ra)::bigint
		FROM (
			SELECT (created_at AT TIME ZONE 'Asia/Shanghai')::date AS day, merchant_id, channel_id, pay_type_id,
				count(*) AS oc, 0 AS pc, 0 AS pa, 0 AS ma, 0 AS pf, 0 AS rc, 0 AS ra
			FROM orders GROUP BY 1, 2, 3, 4
			UNION ALL
			SELECT (paid_at AT TIME ZONE 'Asia/Shanghai')::date, merchant_id, channel_id, pay_type_id,
				0, count(*), sum(pay_amount), sum(merchant_amount), sum(profit), 0, 0
			FROM orders WHERE status IN (1, 2, 3) AND paid_at IS NOT NULL GROUP BY 1, 2, 3, 4
			UNION ALL
			SELECT (COALESCE(r.finished_at, r.created_at) AT TIME ZONE 'Asia/Shanghai')::date, o.merchant_id, o.channel_id, o.pay_type_id,
				0, 0, 0, 0, 0, count(*), sum(r.amount)
			FROM refunds r JOIN orders o ON o.trade_no = r.trade_no WHERE r.status = 1 GROUP BY 1, 2, 3, 4
		) t GROUP BY day, merchant_id, channel_id, pay_type_id`)
	if err != nil {
		return err
	}
	im.rep.Counters["重建的按日统计行数（stats_daily）"] = tag.RowsAffected()

	// 地区统计（stats_region_daily）：口径同上，维度换成（商户，省份）
	if _, err := im.tx.Exec(ctx, `DELETE FROM stats_region_daily`); err != nil {
		return err
	}
	tag, err = im.tx.Exec(ctx, `
		INSERT INTO stats_region_daily (day, merchant_id, province,
			order_count, paid_count, paid_amount, merchant_amount, profit, refund_count, refund_amount)
		SELECT day, merchant_id, province,
			sum(oc)::int, sum(pc)::int, sum(pa)::bigint, sum(ma)::bigint, sum(pf)::bigint, sum(rc)::int, sum(ra)::bigint
		FROM (
			SELECT (created_at AT TIME ZONE 'Asia/Shanghai')::date AS day, merchant_id, province,
				count(*) AS oc, 0 AS pc, 0 AS pa, 0 AS ma, 0 AS pf, 0 AS rc, 0 AS ra
			FROM orders GROUP BY 1, 2, 3
			UNION ALL
			SELECT (paid_at AT TIME ZONE 'Asia/Shanghai')::date, merchant_id, province,
				0, count(*), sum(pay_amount), sum(merchant_amount), sum(profit), 0, 0
			FROM orders WHERE status IN (1, 2, 3) AND paid_at IS NOT NULL GROUP BY 1, 2, 3
			UNION ALL
			SELECT (COALESCE(r.finished_at, r.created_at) AT TIME ZONE 'Asia/Shanghai')::date, o.merchant_id, o.province,
				0, 0, 0, 0, 0, count(*), sum(r.amount)
			FROM refunds r JOIN orders o ON o.trade_no = r.trade_no WHERE r.status = 1 GROUP BY 1, 2, 3
		) t GROUP BY day, merchant_id, province`)
	if err != nil {
		return err
	}
	im.rep.Counters["重建的地区统计行数（stats_region_daily）"] = tag.RowsAffected()
	return nil
}

// ---------------------------------------------------------------- 校验

// verify 在提交前对比源与目标：各表行数、金额合计、商户余额与账本自洽性。结果写入报告。
func (im *importer) verify(ctx context.Context) error {
	// 行数
	for _, t := range im.rep.Tables {
		if !t.Present || t.countSQL == "" {
			continue
		}
		if err := im.tx.QueryRow(ctx, t.countSQL, t.countArgs...).Scan(&t.InTarget); err != nil {
			return fmt.Errorf("统计目标表 %s 失败：%w", t.Target, err)
		}
		t.Mismatch = t.InTarget != t.Imported+t.extra
	}

	// 金额合计
	targetSums := map[string]string{
		sumOrderAmount:   `SELECT COALESCE(sum(amount), 0) FROM orders`,
		sumPaidAmount:    `SELECT COALESCE(sum(pay_amount), 0) FROM orders WHERE status IN (1, 2, 3)`,
		sumPaidMerchant:  `SELECT COALESCE(sum(merchant_amount), 0) FROM orders WHERE status IN (1, 2, 3)`,
		sumOrderRefunded: `SELECT COALESCE(sum(refunded), 0) FROM orders`,
		sumRefundAmount:  `SELECT COALESCE(sum(amount), 0) FROM refunds`,
		sumRefundDeduct:  `SELECT COALESCE(sum(deduct_amount), 0) FROM refunds`,
		sumRecordIn:      `SELECT COALESCE(sum(amount), 0) FROM balance_records WHERE direction = 1 AND remark <> '` + openingRemark + `'`,
		sumRecordOut:     `SELECT COALESCE(sum(amount), 0) FROM balance_records WHERE direction = 2 AND remark <> '` + openingRemark + `'`,
		sumSettleAmount:  `SELECT COALESCE(sum(amount), 0) FROM settlements`,
		sumTransfer:      `SELECT COALESCE(sum(amount), 0) FROM transfers`,
		sumBalance:       `SELECT COALESCE(sum(balance), 0) FROM merchants WHERE id = ANY($1)`,
	}
	for _, name := range im.sumOrder {
		s := im.sums[name]
		q, ok := targetSums[name]
		if !ok {
			return fmt.Errorf("没有为「%s」定义目标合计", name)
		}
		var args []any
		if name == sumBalance {
			args = append(args, im.importedMerchantIDs())
		}
		var v int64
		if err := im.tx.QueryRow(ctx, q, args...).Scan(&v); err != nil {
			return fmt.Errorf("统计「%s」失败：%w", name, err)
		}
		s.Target = moneyOf(v)
		im.rep.Money = append(im.rep.Money, *s)
	}

	// 商户余额与账本
	ids := im.importedMerchantIDs()
	if len(ids) > 0 {
		type agg struct {
			balance int64
			records int64
		}
		got := map[int64]*agg{}
		rows, err := im.tx.Query(ctx, `
			SELECT m.id, m.balance, (SELECT count(*) FROM balance_records b WHERE b.merchant_id = m.id)
			FROM merchants m WHERE m.id = ANY($1)`, ids)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id int64
			a := &agg{}
			if err := rows.Scan(&id, &a.balance, &a.records); err != nil {
				rows.Close()
				return err
			}
			got[id] = a
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		opening := map[int64]bool{}
		orows, err := im.tx.Query(ctx, `SELECT DISTINCT merchant_id FROM balance_records WHERE remark = $1 AND merchant_id = ANY($2)`, openingRemark, ids)
		if err != nil {
			return err
		}
		for orows.Next() {
			var id int64
			if err := orows.Scan(&id); err != nil {
				orows.Close()
				return err
			}
			opening[id] = true
		}
		orows.Close()
		if err := orows.Err(); err != nil {
			return err
		}
		checkLedger := im.selected["records"]
		for _, id := range ids {
			mc := MerchantCheck{ID: id, SourceBalance: im.srcBalances[id], Opening: opening[id]}
			if a := got[id]; a != nil {
				mc.TargetBalance, mc.Records = moneyOf(a.balance), a.records
			}
			if checkLedger {
				if err := im.d.Ledger.Verify(ctx, im.tx, id); err != nil {
					if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
						return err
					}
					mc.LedgerErr = err.Error()
				}
			} else {
				mc.LedgerErr = "本次未导入流水，未校验"
			}
			im.rep.Merchants = append(im.rep.Merchants, mc)
		}
	}

	// 订单的累计退款与成功退款单的合计是否一致（源数据自身的性质，只提示）
	if im.selected["orders"] && im.selected["refunds"] {
		var n int64
		err := im.tx.QueryRow(ctx, `
			SELECT count(*) FROM orders o
			WHERE o.refunded <> COALESCE((SELECT sum(r.amount) FROM refunds r WHERE r.trade_no = o.trade_no AND r.status = 1), 0)`).Scan(&n)
		if err != nil {
			return err
		}
		if n > 0 {
			im.rep.warn("order", "", fmt.Sprintf("有 %d 张订单的累计退款金额与其成功退款单的合计不一致（源数据如此，已原样导入）", n))
		}
	}
	return nil
}

func (im *importer) importedMerchantIDs() []int64 {
	ids := make([]int64, 0, len(im.srcBalances))
	for id := range im.srcBalances {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

// syncIdentities 把按原主键写入的表的自增序列推进到最大主键之后，避免后续新增时主键冲突。
func (im *importer) syncIdentities(ctx context.Context) error {
	for _, t := range []string{"wx_accounts", "channels", "channel_rolls", "merchant_groups", "merchants"} {
		if err := store.SyncIdentity(ctx, im.tx, t); err != nil {
			return fmt.Errorf("同步 %s 的自增序列失败：%w", t, err)
		}
	}
	return im.syncPayTypeSeq(ctx)
}

// payTypeSeqFloor 是初始迁移为 pay_types 自增序列预留的起点：小于它的编号留给内置支付方式。
const payTypeSeqFloor = 100

// syncPayTypeSeq 让 pay_types 的自增序列不落后于最大 ID，也不低于 payTypeSeqFloor。
// 序列只前进、不回退（当前值也参与比较），所以在演练里执行也无害。
func (im *importer) syncPayTypeSeq(ctx context.Context) error {
	_, err := im.tx.Exec(ctx, `SELECT setval(pg_get_serial_sequence('pay_types', 'id'),
		GREATEST((SELECT COALESCE(max(id), 0) FROM pay_types), $1::bigint,
			COALESCE(pg_sequence_last_value(pg_get_serial_sequence('pay_types', 'id')::regclass), 0)))`,
		int64(payTypeSeqFloor))
	if err != nil {
		return fmt.Errorf("同步 pay_types 的自增序列失败：%w", err)
	}
	return nil
}
