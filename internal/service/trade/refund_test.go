package trade_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/ledger"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/service/trade"
	"github.com/nodeloc/goepay/internal/store"
)

func (e *env) refund(tradeNo string, amount money.Amount, outRefundNo string, opts ...func(*trade.RefundInput)) (*model.Refund, error) {
	in := trade.RefundInput{MerchantID: e.m.ID, TradeNo: tradeNo, Amount: amount, OutRefundNo: outRefundNo, Source: model.RefundSourceAPI}
	for _, fn := range opts {
		fn(&in)
	}
	return e.a.Trade.Refund(e.ctx, in)
}

// byAdmin 把退款改为管理后台发起（冻结中的订单只有平台可以退款）。
func byAdmin(in *trade.RefundInput) {
	in.MerchantID, in.Source, in.Operator = 0, model.RefundSourceAdmin, "admin"
}

func TestRefundPartialThenFull(t *testing.T) {
	e := newEnv(t)
	o := e.paid(1000)

	r1, err := e.refund(o.TradeNo, 300, "RF-1")
	if err != nil || r1.Status != model.RefundSuccess || r1.Amount != 300 || r1.DeductAmount != 300 || r1.APIRefundNo == "" {
		t.Fatalf("部分退款：%v %+v", err, r1)
	}
	if cur := e.getOrder(o.TradeNo); cur.Status != model.OrderRefunded || cur.Refunded != 300 {
		t.Fatalf("订单应为已退款（部分）：%+v", cur)
	}
	if e.balance() != 700 {
		t.Fatalf("余额应为 7.00：%s", e.balance())
	}

	// 相同商户退款单号重复请求：返回原退款单，不重复退
	again, err := e.refund(o.TradeNo, 300, "RF-1")
	if err != nil || again.RefundNo != r1.RefundNo || e.balance() != 700 {
		t.Fatalf("重复退款请求应幂等：%v %+v", err, again)
	}

	// 超过可退金额
	_, err = e.refund(o.TradeNo, 701, "RF-X")
	wantBiz(t, err, 422)

	// Amount=0：退剩余全部
	r2, err := e.refund(o.TradeNo, 0, "RF-2")
	if err != nil || r2.Amount != 700 || r2.Status != model.RefundSuccess {
		t.Fatalf("退剩余金额：%v %+v", err, r2)
	}
	if cur := e.getOrder(o.TradeNo); cur.Refunded != 1000 || cur.Status != model.OrderRefunded {
		t.Fatalf("订单应已全额退款：%+v", cur)
	}
	if e.balance() != 0 {
		t.Fatalf("余额应为 0：%s", e.balance())
	}
	_, err = e.refund(o.TradeNo, 1, "RF-3")
	wantBiz(t, err, 422)

	st, _ := store.StatsTotals(e.ctx, e.a.Pool, store.StatsFilter{MerchantID: e.m.ID})
	if st.RefundCount != 2 || st.RefundAmount != 1000 {
		t.Fatalf("退款统计不正确：%+v", st)
	}
	// 同一个商户退款单号不能用于另一笔订单
	o2 := e.paid(500)
	_, err = e.refund(o2.TradeNo, 100, "RF-1")
	wantBiz(t, err, 409)
	e.verifyLedger()
}

func TestRefundConcurrentNoOverRefund(t *testing.T) {
	e := newEnv(t)
	o := e.paid(1000)
	const n = 20
	var (
		wg sync.WaitGroup
		mu sync.Mutex
		ok int
	)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			rf, err := e.refund(o.TradeNo, 300, fmt.Sprintf("CONC-%d", i))
			if err == nil && rf.Status == model.RefundSuccess {
				mu.Lock()
				ok++
				mu.Unlock()
			} else if _, biz := model.AsBizError(err); !biz {
				t.Errorf("并发退款出现非业务错误：%v", err)
			}
		}(i)
	}
	wg.Wait()
	if ok != 3 {
		t.Fatalf("10.00 的订单每笔退 3.00，应恰好成功 3 笔，得到 %d", ok)
	}
	cur := e.getOrder(o.TradeNo)
	if cur.Refunded != 900 || cur.Refunded > cur.PayAmount {
		t.Fatalf("累计退款应为 9.00：%s", cur.Refunded)
	}
	if e.balance() != 100 {
		t.Fatalf("余额应为 1.00：%s", e.balance())
	}
	rfs, _ := e.a.Trade.RefundsOfOrder(e.ctx, o.TradeNo)
	if len(rfs) != 3 {
		t.Fatalf("应只有 3 张退款单，得到 %d", len(rfs))
	}
	e.verifyLedger()

	// 同一退款单号并发：只退一次
	o2 := e.paid(1000)
	bal := e.balance()
	var wg2 sync.WaitGroup
	nos := make(chan string, n)
	for i := 0; i < n; i++ {
		wg2.Add(1)
		go func() {
			defer wg2.Done()
			rf, err := e.refund(o2.TradeNo, 400, "SAME-NO")
			if err != nil {
				t.Errorf("相同退款单号并发请求应全部成功返回：%v", err)
				return
			}
			nos <- rf.RefundNo
		}()
	}
	wg2.Wait()
	close(nos)
	uniq := map[string]bool{}
	for no := range nos {
		uniq[no] = true
	}
	if len(uniq) != 1 || e.getOrder(o2.TradeNo).Refunded != 400 || e.balance() != bal-400 {
		t.Fatalf("相同退款单号只应退一次：%d 张退款单，已退 %s", len(uniq), e.getOrder(o2.TradeNo).Refunded)
	}
	e.verifyLedger()
}

func TestRefundUpstreamFailureCompensates(t *testing.T) {
	e := newEnv(t)
	o := e.paid(1000)
	rf, err := e.refund(o.TradeNo, 400, "F-1", func(in *trade.RefundInput) { in.Reason = "mock:fail" })
	be := wantBiz(t, err, model.CodeUpstream)
	if !strings.Contains(be.Msg, "退款失败") || rf == nil || rf.Status != model.RefundFailed || rf.ErrMsg == "" {
		t.Fatalf("上游明确失败：%v %+v", err, rf)
	}
	cur := e.getOrder(o.TradeNo)
	if cur.Refunded != 0 || cur.Status != model.OrderPaid {
		t.Fatalf("失败后应回滚已退金额并恢复已支付状态：%+v", cur)
	}
	if e.balance() != 1000 {
		t.Fatalf("失败后应退回扣款：%s", e.balance())
	}
	// 失败的退款单号重复请求：仍返回那张失败的退款单
	again, err := e.refund(o.TradeNo, 400, "F-1")
	if err != nil || again.Status != model.RefundFailed {
		t.Fatalf("重复请求失败的退款单：%v %+v", err, again)
	}
	// 之后仍可正常退款
	if rf, err := e.refund(o.TradeNo, 1000, "F-2"); err != nil || rf.Status != model.RefundSuccess {
		t.Fatalf("补偿后应能再次退款：%v", err)
	}
	e.verifyLedger()
}

func TestRefundProcessingThenSync(t *testing.T) {
	e := newEnv(t)
	o := e.paid(1000)
	rf, err := e.refund(o.TradeNo, 600, "P-1", func(in *trade.RefundInput) { in.Reason = "mock:processing" })
	if err != nil || rf.Status != model.RefundProcessing {
		t.Fatalf("上游处理中：%v %+v", err, rf)
	}
	// 处理中：余额已扣、已退金额已占用，另一笔退款不能超出剩余
	if e.balance() != 400 || e.getOrder(o.TradeNo).Refunded != 600 {
		t.Fatal("处理中的退款应已占用金额")
	}
	_, err = e.refund(o.TradeNo, 500, "P-2")
	wantBiz(t, err, 422)
	// 有处理中的退款时不能冻结
	wantBiz(t, e.a.Trade.Freeze(e.ctx, o.TradeNo), 0)

	// 查询收敛为成功（mock 的退款查询默认返回成功）
	done, err := e.a.Trade.RefundSync(e.ctx, rf.RefundNo)
	if err != nil || done.Status != model.RefundSuccess || done.FinishedAt == nil {
		t.Fatalf("RefundSync：%v %+v", err, done)
	}
	if e.balance() != 400 {
		t.Fatalf("收敛为成功后余额不变：%s", e.balance())
	}
	// 再次同步：无变化
	if again, err := e.a.Trade.RefundSync(e.ctx, rf.RefundNo); err != nil || again.Status != model.RefundSuccess {
		t.Fatalf("重复同步：%v", err)
	}

	// 查询收敛为失败：补偿
	e.exec(`UPDATE channels SET config = $1 WHERE id = $2`,
		`{"secret":"`+mockSecret+`","refund_result":"processing","refund_query_result":"fail"}`, e.ch.ID)
	e.a.Trade.InvalidateChannels(e.ctx)
	rf2, err := e.refund(o.TradeNo, 400, "P-3")
	if err != nil || rf2.Status != model.RefundProcessing || e.balance() != 0 {
		t.Fatalf("第二笔处理中：%v %+v", err, rf2)
	}
	st, err := e.a.Trade.SyncRefunds(e.ctx, 0, 10)
	if err != nil || st.Checked != 1 || st.Settled != 1 {
		t.Fatalf("SyncRefunds：%v %+v", err, st)
	}
	if got, _ := e.a.Trade.FindRefund(e.ctx, e.m.ID, rf2.RefundNo, ""); got.Status != model.RefundFailed {
		t.Fatalf("应收敛为失败：%+v", got)
	}
	if e.balance() != 400 || e.getOrder(o.TradeNo).Refunded != 600 {
		t.Fatalf("失败后应补偿：余额 %s", e.balance())
	}
	e.verifyLedger()
}

func TestRefundDeductRules(t *testing.T) {
	// 费率 98%：订单 100.00，商户实收 98.00
	e := newEnv(t, func(c *model.Channel) { c.RateBP = 9800 })

	// 扣款方式 0（默认）：全额退款扣商户实收 98.00
	o := e.paid(10000)
	rf, err := e.refund(o.TradeNo, 0, "")
	if err != nil || rf.Amount != 10000 || rf.DeductAmount != 9800 || rf.OutRefundNo != rf.RefundNo {
		t.Fatalf("全额退款应扣商户实收金额：%v %+v", err, rf)
	}
	if e.balance() != 0 {
		t.Fatalf("余额应为 0：%s", e.balance())
	}
	// 部分退款按退款额扣，但累计不超过商户实收
	o2 := e.paid(10000)
	a, _ := e.refund(o2.TradeNo, 6000, "")
	b, err := e.refund(o2.TradeNo, 4000, "")
	if err != nil || a.DeductAmount != 6000 || b.DeductAmount != 3800 || e.balance() != 0 {
		t.Fatalf("分两笔退完：%v 扣 %s + %s，余额 %s", err, a.DeductAmount, b.DeductAmount, e.balance())
	}

	// 扣款方式 1：扣买家实付金额，余额不足时 API 退款被拒绝，后台退款允许扣成负数
	e.setConf(sysconf.KeyRefundFeeType, "1")
	o3 := e.paid(10000)
	_, err = e.refund(o3.TradeNo, 0, "")
	wantBiz(t, err, model.CodeInsufficientBalance)
	if cur := e.getOrder(o3.TradeNo); cur.Refunded != 0 || cur.Status != model.OrderPaid {
		t.Fatalf("余额不足时不应留下任何改动：%+v", cur)
	}
	rf3, err := e.refund(o3.TradeNo, 0, "", func(in *trade.RefundInput) {
		in.MerchantID, in.Source, in.Operator = 0, model.RefundSourceAdmin, "admin"
	})
	if err != nil || rf3.DeductAmount != 10000 || e.balance() != -200 {
		t.Fatalf("后台退款：%v %+v 余额 %s", err, rf3, e.balance())
	}
	e.verifyLedger()
}

func TestRefundDirectChannelReturnsFee(t *testing.T) {
	e := newEnv(t, func(c *model.Channel) { c.Mode, c.RateBP = model.ChannelModeDirect, 9900 })
	e.give(100)        // 直清通道下单要求余额够付服务费
	o := e.paid(10000) // 扣服务费 1.00
	if e.balance() != 0 {
		t.Fatalf("余额应为 0.00：%s", e.balance())
	}
	// 部分退款：直清不扣余额，服务费暂不退回
	rf, err := e.refund(o.TradeNo, 4000, "")
	if err != nil || rf.DeductAmount != 0 || e.balance() != 0 {
		t.Fatalf("直清部分退款：%v %+v", err, rf)
	}
	// 退到全额：退回服务费（只退一次）
	rf, err = e.refund(o.TradeNo, 0, "")
	if err != nil || rf.DeductAmount != 0 || e.balance() != 100 {
		t.Fatalf("直清全额退款后应退回服务费：%v 余额 %s", err, e.balance())
	}
	var back int
	for _, r := range e.records(o.TradeNo) {
		if r.BizType == model.BalRefundFeeReturn {
			back++
		}
	}
	if back != 1 {
		t.Fatalf("服务费只应退回一次，得到 %d 次", back)
	}
	// 直清订单不能冻结
	o2 := e.paid(1000)
	wantBiz(t, e.a.Trade.Freeze(e.ctx, o2.TradeNo), 422)
	e.verifyLedger()
}

func TestRefundPreconditions(t *testing.T) {
	e := newEnv(t)
	o := e.order(1000)
	_, err := e.refund(o.TradeNo, 100, "")
	wantBiz(t, err, 422) // 未支付
	_, err = e.refund("2020010100000000001", 100, "")
	wantBiz(t, err, 404)
	// 其它商户的订单
	p := e.paid(1000)
	_, err = e.a.Trade.Refund(e.ctx, trade.RefundInput{MerchantID: newMerchant(e), TradeNo: p.TradeNo, Amount: 100})
	wantBiz(t, err, 404)
	// 按商户订单号退款
	rf, err := e.a.Trade.Refund(e.ctx, trade.RefundInput{MerchantID: e.m.ID, OutTradeNo: p.OutTradeNo, Amount: 100})
	if err != nil || rf.TradeNo != p.TradeNo {
		t.Fatalf("按商户订单号退款：%v", err)
	}
	// 没有上游单号
	q := e.order(1000)
	e.exec(`UPDATE orders SET status = 1, paid_at = now() WHERE trade_no = $1`, q.TradeNo)
	_, err = e.refund(q.TradeNo, 100, "")
	wantBiz(t, err, 422)
	// 负数金额
	_, err = e.refund(p.TradeNo, -1, "")
	wantBiz(t, err, 400)
}

// 回归（安全审查 H2）：订单状态、可退金额、余额的校验都在前置钩子之前完成，校验不通过时不调用任何钩子。
func TestRefundPrecheckBeforeHooks(t *testing.T) {
	e := newEnv(t)
	var calls int
	e.a.Trade.OnRefundBefore("test-count", func(context.Context, *model.Order, money.Amount) (func(context.Context), error) {
		calls++
		return nil, nil
	})
	o := e.paid(1000)
	_, err := e.refund(o.TradeNo, 1001, "")
	wantBiz(t, err, 422)
	unpaid := e.order(1000)
	_, err = e.refund(unpaid.TradeNo, 100, "")
	wantBiz(t, err, 422)
	e.setConf(sysconf.KeyRefundFeeType, "1")
	if _, err := e.a.Ledger.ChangeAuto(e.ctx, ledger.ChangeInput{MerchantID: e.m.ID, Direction: model.DirExpense,
		Amount: e.balance(), BizType: model.BalAdjust, Remark: "测试扣款"}); err != nil {
		t.Fatal(err)
	}
	_, err = e.refund(o.TradeNo, 500, "")
	wantBiz(t, err, model.CodeInsufficientBalance)
	if calls != 0 {
		t.Fatalf("校验不通过时不应调用前置钩子，实际调用 %d 次", calls)
	}
	e.give(1000)
	if _, err := e.refund(o.TradeNo, 500, ""); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("校验通过后应调用一次前置钩子：%d", calls)
	}
	e.verifyLedger()
}
