package store_test

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
)

func TestSettlements(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)
	m1, m2 := testutil.NewMerchant(t, pool), testutil.NewMerchant(t, pool)

	s1 := testutil.NewSettlement(t, pool, m1.ID, 10000, func(s *model.Settlement) { s.Fee = 50; s.RealAmount = 9950; s.Auto = true })
	s2 := testutil.NewSettlement(t, pool, m1.ID, 20000, func(s *model.Settlement) { s.SettleType = model.SettleBank; s.Account = "6222000000000001" })
	s3 := testutil.NewSettlement(t, pool, m2.ID, 30000)
	if s1.ID == 0 || s1.CreatedAt.IsZero() || s1.BatchNo != "" || s1.FinishedAt != nil {
		t.Fatalf("回填不完整：%+v", s1)
	}
	got, err := store.SettlementGet(ctx, pool, s1.ID)
	if err != nil || got.Fee != 50 || got.RealAmount != 9950 || !got.Auto || got.Status != model.SettlePending {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := store.SettlementGet(ctx, pool, 999999); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("%v", err)
	}
	if err := store.SettlementInsert(ctx, pool, &model.Settlement{MerchantID: m1.ID, SettleType: 1, Account: "a", Name: "n", Amount: 0}); !db.IsCheckViolation(err) {
		t.Fatalf("金额 0 应违反 CHECK：%v", err)
	}

	// 列表
	items, total, err := store.SettlementList(ctx, pool, store.SettlementFilter{}, store.Page{})
	if err != nil || total != 3 || items[0].ID != s3.ID {
		t.Fatalf("按 id 倒序：%d %v", total, err)
	}
	_, total, _ = store.SettlementList(ctx, pool, store.SettlementFilter{MerchantID: m1.ID}, store.Page{})
	if total != 2 {
		t.Fatalf("按商户：%d", total)
	}
	_, total, _ = store.SettlementList(ctx, pool, store.SettlementFilter{Auto: ptr(true)}, store.Page{})
	if total != 1 {
		t.Fatalf("自动结算：%d", total)
	}
	_, total, _ = store.SettlementList(ctx, pool, store.SettlementFilter{SettleType: model.SettleBank, Account: "6222000000000001"}, store.Page{})
	if total != 1 {
		t.Fatalf("按收款方式+账号：%d", total)
	}
	_, total, _ = store.SettlementList(ctx, pool, store.SettlementFilter{Created: store.TimeRange{From: time.Now().Add(time.Hour)}}, store.Page{})
	if total != 0 {
		t.Fatalf("按时间：%d", total)
	}

	// 归批：并发生成两个批次，结算单不会被重复归入
	type res struct {
		no    string
		count int
		total int64
	}
	results := make(chan res, 2)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			no := testutil.NewNo()
			err := db.InTx(ctx, pool, func(tx pgx.Tx) error {
				if err := store.SettleBatchInsert(ctx, tx, &model.SettleBatch{BatchNo: no}); err != nil {
					return err
				}
				n, sum, err := store.SettlementsAssignBatch(ctx, tx, no, 2)
				if err != nil {
					return err
				}
				if _, err := store.SettleBatchUpdateTotals(ctx, tx, no, sum, n); err != nil {
					return err
				}
				results <- res{no, n, int64(sum)}
				return nil
			})
			if err != nil {
				t.Errorf("归批失败：%v", err)
			}
		}()
	}
	wg.Wait()
	close(results)
	var batches []res
	sumCount, sumTotal := 0, int64(0)
	for r := range results {
		batches = append(batches, r)
		sumCount += r.count
		sumTotal += r.total
	}
	// 3 张结算单、每批最多 2 张：两批合计恰好 3 张，金额为 real_amount 合计
	if len(batches) != 2 || sumCount != 3 || sumTotal != 9950+20000+30000 {
		t.Fatalf("归批结果：%+v", batches)
	}
	for _, b := range batches {
		rows, _ := store.SettlementsByBatch(ctx, pool, b.no)
		if len(rows) != b.count {
			t.Errorf("批次 %s 应有 %d 张：%d", b.no, b.count, len(rows))
		}
		sb, err := store.SettleBatchGet(ctx, pool, b.no)
		if err != nil || sb.Count != b.count || int64(sb.TotalAmount) != b.total || sb.Status != model.BatchOpen {
			t.Errorf("%+v %v", sb, err)
		}
	}
	// 已归批的不会再被归入
	if n, sum, err := store.SettlementsAssignBatch(ctx, pool, "EMPTY", 0); err != nil || n != 0 || sum != 0 {
		t.Fatalf("%d %d %v", n, sum, err)
	}
	if rows, _ := store.SettlementsByBatch(ctx, pool, ""); len(rows) != 0 {
		t.Fatal("空批次号不应返回未归批的结算单")
	}
	_, total, _ = store.SettlementList(ctx, pool, store.SettlementFilter{BatchNo: ptr("")}, store.Page{})
	if total != 0 {
		t.Fatalf("未归批：%d", total)
	}
	_, total, _ = store.SettlementList(ctx, pool, store.SettlementFilter{BatchNo: &batches[0].no}, store.Page{})
	if int(total) != batches[0].count {
		t.Fatalf("按批次：%d", total)
	}
	if err := store.SettleBatchInsert(ctx, pool, &model.SettleBatch{BatchNo: batches[0].no}); !db.IsUniqueViolation(err) {
		t.Fatalf("批次号重复：%v", err)
	}
	bl, btotal, err := store.SettleBatchList(ctx, pool, store.Page{})
	if err != nil || btotal != 2 || len(bl) != 2 {
		t.Fatalf("%d %v", btotal, err)
	}
	if hit, _ := store.SettleBatchMarkDone(ctx, pool, batches[0].no); !hit {
		t.Fatal("应命中")
	}
	if hit, _ := store.SettleBatchMarkDone(ctx, pool, batches[0].no); hit {
		t.Fatal("重复完成不应命中")
	}

	// 状态迁移：并发「完成」与「驳回」只有一个成功
	var wins atomic.Int32
	now := time.Now().Truncate(time.Millisecond)
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			to, result := int16(model.SettleDone), "已打款"
			if i%2 == 1 {
				to, result = model.SettleRejected, "账号有误"
			}
			hit, err := store.SettlementMark(ctx, pool, s1.ID, []int16{model.SettlePending, model.SettleProcessing}, to, result, &now)
			if err != nil {
				t.Errorf("mark: %v", err)
			}
			if hit {
				wins.Add(1)
			}
		}(i)
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("终态迁移应恰好命中一次：%d", wins.Load())
	}
	got, _ = store.SettlementGet(ctx, pool, s1.ID)
	if (got.Status != model.SettleDone && got.Status != model.SettleRejected) || got.Result == "" || got.FinishedAt == nil || !got.FinishedAt.Equal(now) {
		t.Fatalf("%+v", got)
	}
	// 待结算 → 处理中（不写完成时间、空 result 不覆盖）→ 完成
	if hit, _ := store.SettlementMark(ctx, pool, s2.ID, []int16{model.SettlePending}, model.SettleProcessing, "", nil); !hit {
		t.Fatal("应命中")
	}
	if hit, _ := store.SettlementSetTransfer(ctx, pool, s2.ID, "TF0001"); !hit {
		t.Fatal("应命中")
	}
	got, _ = store.SettlementGet(ctx, pool, s2.ID)
	if got.Status != model.SettleProcessing || got.FinishedAt != nil || got.Result != "" || got.TransferNo != "TF0001" {
		t.Fatalf("%+v", got)
	}
	if g, err := store.SettlementGetByTransferNo(ctx, pool, "TF0001"); err != nil || g.ID != s2.ID {
		t.Fatalf("%v", err)
	}
	if _, err := store.SettlementGetByTransferNo(ctx, pool, ""); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("空代付单号不应命中：%v", err)
	}
	if hit, _ := store.SettlementMark(ctx, pool, s2.ID, []int16{model.SettlePending}, model.SettleDone, "x", &now); hit {
		t.Fatal("原状态不在 from 内不应命中")
	}
	if hit, _ := store.SettlementMark(ctx, pool, s2.ID, nil, model.SettleDone, "x", &now); hit {
		t.Fatal("from 为空不应命中")
	}
	_, total, _ = store.SettlementList(ctx, pool, store.SettlementFilter{Status: ptr(int16(model.SettleProcessing))}, store.Page{})
	if total != 1 {
		t.Fatalf("按状态：%d", total)
	}
	sums, err := store.SettlementSumByStatus(ctx, pool, 0, model.SettlePending)
	if err != nil || sums.Count != 1 || sums.Amount != 30000 || sums.RealAmount != 30000 {
		t.Fatalf("%+v %v", sums, err)
	}
	if sums, _ := store.SettlementSumByStatus(ctx, pool, m1.ID, model.SettlePending); sums.Count != 0 || sums.Amount != 0 {
		t.Fatalf("%+v", sums)
	}

	// 行锁
	tx, _ := pool.Begin(ctx)
	defer tx.Rollback(ctx)
	if _, err := store.SettlementGetForUpdate(ctx, tx, s3.ID); err != nil {
		t.Fatal(err)
	}
	done := make(chan bool, 1)
	go func() {
		hit, _ := store.SettlementMark(ctx, pool, s3.ID, []int16{model.SettlePending}, model.SettleDone, "ok", &now)
		done <- hit
	}()
	select {
	case <-done:
		t.Fatal("行锁未生效")
	case <-time.After(150 * time.Millisecond):
	}
	_ = tx.Commit(ctx)
	if !<-done {
		t.Fatal("锁释放后应命中")
	}
}

func TestTransfers(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)
	m := testutil.NewMerchant(t, pool)
	ch := testutil.NewChannel(t, pool)

	t1 := testutil.NewTransfer(t, pool, m.ID, ch.ID, 5000, func(tr *model.Transfer) { tr.OutBizNo = "PAY-001"; tr.CostAmount = 5030 })
	if t1.CreatedAt.IsZero() || t1.Status != model.TransferProcessing || t1.PaidAt != nil {
		t.Fatalf("回填不完整：%+v", t1)
	}
	got, err := store.TransferGet(ctx, pool, t1.BizNo)
	if err != nil || got.Amount != 5000 || got.CostAmount != 5030 || got.Account != "payee@example.com" {
		t.Fatalf("%+v %v", got, err)
	}
	if g, err := store.TransferGetByOutBizNo(ctx, pool, m.ID, "PAY-001"); err != nil || g.BizNo != t1.BizNo {
		t.Fatalf("幂等键查询：%v", err)
	}
	if _, err := store.TransferGetByOutBizNo(ctx, pool, m.ID, ""); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("空商户单号不应命中：%v", err)
	}

	// 唯一约束：同商户同 out_biz_no；空 out_biz_no 不参与（平台发起的可以有多笔）
	dup := &model.Transfer{BizNo: testutil.NewNo(), OutBizNo: "PAY-001", MerchantID: m.ID, PayType: "alipay", ChannelID: ch.ID, Account: "a", Amount: 1}
	if err := store.TransferInsert(ctx, pool, dup); !db.IsUniqueViolation(err) || db.ConstraintName(err) != "transfers_merchant_out_uq" {
		t.Fatalf("应违反 transfers_merchant_out_uq：%v (%s)", err, db.ConstraintName(err))
	}
	p1 := testutil.NewTransfer(t, pool, 0, ch.ID, 100, func(tr *model.Transfer) { tr.OutBizNo = ""; tr.Source = model.TransferSourceAdmin })
	p2 := testutil.NewTransfer(t, pool, 0, ch.ID, 200, func(tr *model.Transfer) {
		tr.OutBizNo = ""
		tr.Source = model.TransferSourceSettle
		tr.PayType = "bank"
		tr.CreatedAt = time.Now().Add(-10 * time.Minute)
	})
	if err := store.TransferInsert(ctx, pool, &model.Transfer{BizNo: testutil.NewNo(), MerchantID: m.ID, PayType: "alipay", ChannelID: ch.ID, Account: "a", Amount: 0}); !db.IsCheckViolation(err) {
		t.Fatalf("金额 0 应违反 CHECK：%v", err)
	}

	// 处理中（transfer_query 任务）
	pend, err := store.TransfersProcessing(ctx, pool, time.Now().Add(-time.Minute), 10)
	if err != nil || len(pend) != 1 || pend[0].BizNo != p2.BizNo {
		t.Fatalf("%d %v", len(pend), err)
	}
	if pend, _ := store.TransfersProcessing(ctx, pool, time.Now().Add(time.Minute), 0); len(pend) != 3 {
		t.Fatalf("%d", len(pend))
	}

	// 终态迁移只命中一次
	var okN, failN atomic.Int32
	var wg sync.WaitGroup
	paidAt := time.Now().Truncate(time.Millisecond)
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if i%2 == 0 {
				if hit, _ := store.TransferMarkSuccess(ctx, pool, t1.BizNo, "UP-TF-1", "", paidAt); hit {
					okN.Add(1)
				}
			} else if hit, _ := store.TransferMarkFailed(ctx, pool, t1.BizNo, "收款账号不存在"); hit {
				failN.Add(1)
			}
		}(i)
	}
	wg.Wait()
	if okN.Load()+failN.Load() != 1 {
		t.Fatalf("终态迁移应恰好命中一次：成功 %d 失败 %d", okN.Load(), failN.Load())
	}
	got, _ = store.TransferGet(ctx, pool, t1.BizNo)
	if okN.Load() == 1 && (got.Status != model.TransferSuccess || got.APIOrderNo != "UP-TF-1" || got.PaidAt == nil) {
		t.Fatalf("%+v", got)
	}
	if failN.Load() == 1 && (got.Status != model.TransferFailed || got.Result != "收款账号不存在" || got.PaidAt != nil) {
		t.Fatalf("%+v", got)
	}

	// 通用更新：仅非资金列
	if hit, err := store.TransferUpdate(ctx, pool, p1.BizNo, store.Fields{"api_order_no": "UP-2", "result": "已受理"}); err != nil || !hit {
		t.Fatalf("hit=%v err=%v", hit, err)
	}
	for _, bad := range []store.Fields{{"status": 1}, {"amount": 1}, {"cost_amount": 1}, {"merchant_id": 1}} {
		if _, err := store.TransferUpdate(ctx, pool, p1.BizNo, bad); err == nil {
			t.Errorf("%v 应被拒绝", bad)
		}
	}
	// 成功时空串不覆盖已记录的上游单号与结果
	if hit, _ := store.TransferMarkSuccess(ctx, pool, p1.BizNo, "", "", paidAt); !hit {
		t.Fatal("应命中")
	}
	if g, _ := store.TransferGet(ctx, pool, p1.BizNo); g.APIOrderNo != "UP-2" || g.Result != "已受理" || !g.PaidAt.Equal(paidAt) {
		t.Fatalf("%+v", g)
	}

	// 列表
	items, total, err := store.TransferList(ctx, pool, store.TransferFilter{}, store.Page{})
	if err != nil || total != 3 || items[2].BizNo != p2.BizNo {
		t.Fatalf("按创建时间倒序：%d %v", total, err)
	}
	_, total, _ = store.TransferList(ctx, pool, store.TransferFilter{MerchantID: ptr(int64(0))}, store.Page{})
	if total != 2 {
		t.Fatalf("平台发起：%d", total)
	}
	_, total, _ = store.TransferList(ctx, pool, store.TransferFilter{MerchantID: &m.ID, OutBizNo: "PAY-001"}, store.Page{})
	if total != 1 {
		t.Fatalf("按商户+商户单号：%d", total)
	}
	_, total, _ = store.TransferList(ctx, pool, store.TransferFilter{PayType: "bank", Source: ptr(int16(model.TransferSourceSettle)), Status: ptr(int16(model.TransferProcessing))}, store.Page{})
	if total != 1 {
		t.Fatalf("按方式+来源+状态：%d", total)
	}
	_, total, _ = store.TransferList(ctx, pool, store.TransferFilter{BizNo: t1.BizNo, ChannelID: ch.ID, Account: "payee@example.com"}, store.Page{})
	if total != 1 {
		t.Fatalf("按单号+通道+账号：%d", total)
	}
	_, total, _ = store.TransferList(ctx, pool, store.TransferFilter{Created: store.TimeRange{To: time.Now().Add(-5 * time.Minute)}}, store.Page{})
	if total != 1 {
		t.Fatalf("按时间：%d", total)
	}

	// 行锁
	tx, _ := pool.Begin(ctx)
	defer tx.Rollback(ctx)
	if _, err := store.TransferGetForUpdate(ctx, tx, p2.BizNo); err != nil {
		t.Fatal(err)
	}
	done := make(chan bool, 1)
	go func() {
		hit, _ := store.TransferMarkFailed(ctx, pool, p2.BizNo, "x")
		done <- hit
	}()
	select {
	case <-done:
		t.Fatal("行锁未生效")
	case <-time.After(150 * time.Millisecond):
	}
	_ = tx.Commit(ctx)
	if !<-done {
		t.Fatal("锁释放后应命中")
	}
}
