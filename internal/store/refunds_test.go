package store_test

import (
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
)

func TestRefunds(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)
	m := testutil.NewMerchant(t, pool)
	o := testutil.NewPaidOrder(t, pool, m.ID)
	o2 := testutil.NewPaidOrder(t, pool, m.ID)

	r1 := testutil.NewRefund(t, pool, o, 300, func(r *model.Refund) { r.OutRefundNo = "RF-001"; r.Operator = "api" })
	if r1.CreatedAt.IsZero() || r1.Status != model.RefundProcessing || r1.FinishedAt != nil || r1.DeductAmount != 300 {
		t.Fatalf("回填不完整：%+v", r1)
	}
	got, err := store.RefundGet(ctx, pool, r1.RefundNo)
	if err != nil || got.TradeNo != o.TradeNo || got.Amount != 300 || got.Operator != "api" {
		t.Fatalf("%+v %v", got, err)
	}
	if g, err := store.RefundGetByOutRefundNo(ctx, pool, m.ID, "RF-001"); err != nil || g.RefundNo != r1.RefundNo {
		t.Fatalf("幂等键查询：%v", err)
	}
	if _, err := store.RefundGetByOutRefundNo(ctx, pool, m.ID+1, "RF-001"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("%v", err)
	}

	// 唯一约束：同商户同 out_refund_no（幂等键）
	dup := &model.Refund{RefundNo: testutil.NewNo(), OutRefundNo: "RF-001", TradeNo: o2.TradeNo, MerchantID: m.ID, Amount: 1}
	if err := store.RefundInsert(ctx, pool, dup); !db.IsUniqueViolation(err) || db.ConstraintName(err) != "refunds_merchant_out_uq" {
		t.Fatalf("应违反 refunds_merchant_out_uq：%v (%s)", err, db.ConstraintName(err))
	}
	// 订单必须存在；金额必须为正
	if err := store.RefundInsert(ctx, pool, &model.Refund{RefundNo: testutil.NewNo(), OutRefundNo: "X1", TradeNo: "no-such-order", MerchantID: m.ID, Amount: 1}); !db.IsForeignKeyViolation(err) {
		t.Fatalf("不存在的订单应外键冲突：%v", err)
	}
	if err := store.RefundInsert(ctx, pool, &model.Refund{RefundNo: testutil.NewNo(), OutRefundNo: "X2", TradeNo: o.TradeNo, MerchantID: m.ID, Amount: 0}); !db.IsCheckViolation(err) {
		t.Fatalf("金额 0 应违反 CHECK：%v", err)
	}

	// 状态迁移只命中一次：成功与失败并发竞争
	var okN, failN atomic.Int32
	var wg sync.WaitGroup
	at := time.Now().Truncate(time.Millisecond)
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			var hit bool
			var err error
			if i%2 == 0 {
				hit, err = store.RefundMarkSuccess(ctx, pool, r1.RefundNo, "UPSTREAM-RF-1", model.RefundProcessing, at)
				if hit {
					okN.Add(1)
				}
			} else {
				hit, err = store.RefundMarkFailed(ctx, pool, r1.RefundNo, "上游拒绝", model.RefundProcessing, at)
				if hit {
					failN.Add(1)
				}
			}
			if err != nil {
				t.Errorf("mark: %v", err)
			}
		}(i)
	}
	wg.Wait()
	if okN.Load()+failN.Load() != 1 {
		t.Fatalf("终态迁移应恰好命中一次：成功 %d 失败 %d", okN.Load(), failN.Load())
	}
	got, _ = store.RefundGet(ctx, pool, r1.RefundNo)
	if got.FinishedAt == nil || !got.FinishedAt.Equal(at) {
		t.Fatalf("%+v", got)
	}
	if okN.Load() == 1 && (got.Status != model.RefundSuccess || got.APIRefundNo != "UPSTREAM-RF-1" || got.ErrMsg != "") {
		t.Fatalf("%+v", got)
	}
	if failN.Load() == 1 && (got.Status != model.RefundFailed || got.ErrMsg != "上游拒绝") {
		t.Fatalf("%+v", got)
	}

	// 失败原因过长时按字符截断；上游单号可在处理中阶段先行记录，成功时空串不覆盖
	r2 := testutil.NewRefund(t, pool, o, 100)
	if hit, _ := store.RefundSetAPIRefundNo(ctx, pool, r2.RefundNo, "UP-2"); !hit {
		t.Fatal("处理中应可记录上游单号")
	}
	if hit, _ := store.RefundMarkSuccess(ctx, pool, r2.RefundNo, "", model.RefundProcessing, at); !hit {
		t.Fatal("应命中")
	}
	if g, _ := store.RefundGet(ctx, pool, r2.RefundNo); g.APIRefundNo != "UP-2" || g.Status != model.RefundSuccess {
		t.Fatalf("%+v", g)
	}
	if hit, _ := store.RefundSetAPIRefundNo(ctx, pool, r2.RefundNo, "UP-3"); hit {
		t.Fatal("已结束的退款不应再改上游单号")
	}
	r3 := testutil.NewRefund(t, pool, o2, 50)
	if hit, _ := store.RefundMarkFailed(ctx, pool, r3.RefundNo, strings.Repeat("错", 800), model.RefundProcessing, at); !hit {
		t.Fatal("应命中")
	}
	if g, _ := store.RefundGet(ctx, pool, r3.RefundNo); len([]rune(g.ErrMsg)) != 500 {
		t.Fatalf("错误信息应截断到 500 字：%d", len([]rune(g.ErrMsg)))
	}
	if hit, _ := store.RefundMarkSuccess(ctx, pool, "nope", "", model.RefundProcessing, at); hit {
		t.Fatal("不存在的退款单不应命中")
	}

	// 处理中的退款（refund_query 任务）
	old := testutil.NewRefund(t, pool, o2, 10, func(r *model.Refund) { r.CreatedAt = time.Now().Add(-10 * time.Minute) })
	fresh := testutil.NewRefund(t, pool, o2, 20)
	pend, err := store.RefundsProcessing(ctx, pool, time.Now().Add(-time.Minute), 10)
	if err != nil || len(pend) != 1 || pend[0].RefundNo != old.RefundNo {
		t.Fatalf("%+v %v", pend, err)
	}
	if pend, _ := store.RefundsProcessing(ctx, pool, time.Now().Add(time.Minute), 0); len(pend) != 2 || pend[1].RefundNo != fresh.RefundNo {
		t.Fatalf("%d", len(pend))
	}

	// 按订单
	byTrade, _ := store.RefundsByTradeNo(ctx, pool, o.TradeNo)
	if len(byTrade) != 2 || byTrade[0].RefundNo != r1.RefundNo {
		t.Fatalf("%d", len(byTrade))
	}
	if none, _ := store.RefundsByTradeNo(ctx, pool, "nope"); len(none) != 0 {
		t.Fatal("应为空")
	}

	// 列表
	items, total, err := store.RefundList(ctx, pool, store.RefundFilter{MerchantID: m.ID}, store.Page{})
	if err != nil || total != 5 || items[0].RefundNo != fresh.RefundNo {
		t.Fatalf("默认按创建时间倒序：%d %v", total, err)
	}
	_, total, _ = store.RefundList(ctx, pool, store.RefundFilter{TradeNo: o2.TradeNo, Status: ptr(int16(model.RefundProcessing))}, store.Page{})
	if total != 2 {
		t.Fatalf("按订单+状态：%d", total)
	}
	_, total, _ = store.RefundList(ctx, pool, store.RefundFilter{OutRefundNo: "RF-001", MerchantID: m.ID}, store.Page{})
	if total != 1 {
		t.Fatalf("按商户退款单号：%d", total)
	}
	_, total, _ = store.RefundList(ctx, pool, store.RefundFilter{RefundNo: r3.RefundNo}, store.Page{})
	if total != 1 {
		t.Fatalf("按退款单号：%d", total)
	}
	_, total, _ = store.RefundList(ctx, pool, store.RefundFilter{Source: ptr(int16(model.RefundSourceAdmin))}, store.Page{})
	if total != 0 {
		t.Fatalf("按来源：%d", total)
	}
	_, total, _ = store.RefundList(ctx, pool, store.RefundFilter{Created: store.TimeRange{To: time.Now().Add(-5 * time.Minute)}}, store.Page{})
	if total != 1 {
		t.Fatalf("按时间：%d", total)
	}
	items, _, _ = store.RefundList(ctx, pool, store.RefundFilter{Sort: "-amount"}, store.Page{Size: 1})
	if len(items) != 1 || items[0].RefundNo != r1.RefundNo {
		t.Fatalf("-amount 排序：%+v", items)
	}
	if _, _, err := store.RefundList(ctx, pool, store.RefundFilter{Sort: "status,(select 1)"}, store.Page{}); err != nil {
		t.Fatalf("非法排序键应回落默认：%v", err)
	}

	// 行锁
	tx, _ := pool.Begin(ctx)
	defer tx.Rollback(ctx)
	if _, err := store.RefundGetForUpdate(ctx, tx, fresh.RefundNo); err != nil {
		t.Fatal(err)
	}
	done := make(chan bool, 1)
	go func() {
		hit, _ := store.RefundMarkSuccess(ctx, pool, fresh.RefundNo, "", model.RefundProcessing, time.Now())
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
