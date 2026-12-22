package trade_test

import (
	"sync"
	"testing"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/service/trade"
	"github.com/nodeloc/goepay/internal/store"
)

func TestMarkPaidCreditsOnce(t *testing.T) {
	e := newEnv(t)
	o := e.order(1000)
	info := channel.PaidInfo{APITradeNo: "A1", Buyer: "buyer-1", Amount: 1000}

	p, err := e.a.Trade.MarkPaid(e.ctx, o.TradeNo, info)
	if err != nil {
		t.Fatal(err)
	}
	if p.Status != model.OrderPaid || p.APITradeNo != "A1" || p.Buyer != "buyer-1" || p.PaidAt == nil {
		t.Fatalf("订单未正确置为已支付：%+v", p)
	}
	// 重复通知：幂等返回，不重复记账
	for i := 0; i < 3; i++ {
		again, err := e.a.Trade.MarkPaid(e.ctx, o.TradeNo, info)
		if err != nil || again.Status != model.OrderPaid {
			t.Fatalf("重复 MarkPaid：%v %+v", err, again)
		}
	}
	if got := e.balance(); got != 1000 {
		t.Fatalf("余额应为 10.00，得到 %s", got)
	}
	if rs := e.records(o.TradeNo); len(rs) != 1 || rs[0].BizType != model.BalOrderIncome || rs[0].Amount != 1000 {
		t.Fatalf("应只有一条订单收入流水：%+v", rs)
	}
	task, err := store.NotifyTaskGetByTradeNo(e.ctx, e.a.Pool, o.TradeNo)
	if err != nil || task.Status != model.NotifyPending {
		t.Fatalf("应登记一个待投递的回调任务：%v %+v", err, task)
	}
	st, err := store.StatsTotals(e.ctx, e.a.Pool, store.StatsFilter{MerchantID: e.m.ID})
	if err != nil || st.PaidCount != 1 || st.PaidAmount != 1000 || st.MerchantAmount != 1000 {
		t.Fatalf("统计不正确：%v %+v", err, st)
	}
	e.verifyLedger()
}

func TestMarkPaidConcurrent(t *testing.T) {
	e := newEnv(t)
	o := e.order(2500)
	const n = 50
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p, err := e.a.Trade.MarkPaid(e.ctx, o.TradeNo, channel.PaidInfo{APITradeNo: "A-CONC", Amount: 2500})
			if err == nil && p.Status != model.OrderPaid {
				err = model.Internal("状态不是已支付")
			}
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("并发 MarkPaid 出错：%v", err)
		}
	}
	if got := e.balance(); got != 2500 {
		t.Fatalf("50 个并发通知后余额应为 25.00，得到 %s", got)
	}
	if rs := e.records(o.TradeNo); len(rs) != 1 {
		t.Fatalf("应只有一条流水，得到 %d 条", len(rs))
	}
	st, _ := store.StatsTotals(e.ctx, e.a.Pool, store.StatsFilter{MerchantID: e.m.ID})
	if st.PaidCount != 1 || st.PaidAmount != 2500 {
		t.Fatalf("统计只应计一次：%+v", st)
	}
	e.verifyLedger()
}

func TestMarkPaidAmountMismatchRejected(t *testing.T) {
	e := newEnv(t)
	o := e.order(1000)
	_, err := e.a.Trade.MarkPaid(e.ctx, o.TradeNo, channel.PaidInfo{APITradeNo: "A1", Amount: 1})
	wantBiz(t, err, 422)
	if cur := e.getOrder(o.TradeNo); cur.Status != model.OrderUnpaid || cur.APITradeNo != "" {
		t.Fatalf("金额不符时订单必须保持未支付：%+v", cur)
	}
	if e.balance() != 0 {
		t.Fatal("金额不符时不得入账")
	}
	evs, _, err := store.RiskEventList(e.ctx, e.a.Pool, store.RiskEventFilter{}, store.Page{})
	if err != nil || len(evs) != 1 || evs[0].Kind != model.RiskAmountMismatch {
		t.Fatalf("应记录一条金额不符的风控事件：%v %+v", err, evs)
	}
	// 上游未提供金额（Amount=0）时不核对
	if _, err := e.a.Trade.MarkPaid(e.ctx, o.TradeNo, channel.PaidInfo{APITradeNo: "A2"}); err != nil {
		t.Fatal(err)
	}
	if e.balance() != 1000 {
		t.Fatal("未提供金额时应正常入账")
	}
}

func TestMarkPaidUnknownOrder(t *testing.T) {
	e := newEnv(t)
	_, err := e.a.Trade.MarkPaid(e.ctx, "2020010100000000001", channel.PaidInfo{})
	wantBiz(t, err, 404)
}

func TestMarkPaidClosedOrderStillCredited(t *testing.T) {
	e := newEnv(t)
	o := e.order(1000)
	if err := e.a.Trade.Close(e.ctx, e.m.ID, o.TradeNo); err != nil {
		t.Fatal(err)
	}
	if !e.getOrder(o.TradeNo).IsClosed() {
		t.Fatal("订单应已关闭")
	}
	// 已关闭的订单不能再发起支付
	_, _, err := e.a.Trade.Pay(e.ctx, trade.PayInput{TradeNo: o.TradeNo})
	wantBiz(t, err, model.CodeOrderClosed)

	p, err := e.a.Trade.MarkPaid(e.ctx, o.TradeNo, channel.PaidInfo{APITradeNo: "LATE", Amount: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if p.Status != model.OrderPaid || p.ClosedAt != nil {
		t.Fatalf("关闭后被支付的订单应入账并清除关闭标记：%+v", p)
	}
	if e.balance() != 1000 {
		t.Fatal("钱已收到，必须入账")
	}
	evs, _, _ := store.RiskEventList(e.ctx, e.a.Pool, store.RiskEventFilter{}, store.Page{})
	if len(evs) != 1 || evs[0].Kind != model.RiskClosedPaid {
		t.Fatalf("应记录一条风控事件：%+v", evs)
	}
}

func TestMarkPaidRechargeAndTest(t *testing.T) {
	e := newEnv(t)
	// 充值：记「余额充值」，不回调
	r := e.order(5000, func(in *trade.CreateOrderInput) {
		in.BizType, in.OutTradeNo, in.NotifyURL, in.ReturnURL = model.BizRecharge, "", "", ""
	})
	if r.OutTradeNo != r.TradeNo {
		t.Fatalf("内部订单的商户订单号应取平台订单号：%s", r.OutTradeNo)
	}
	if _, err := e.a.Trade.MarkPaid(e.ctx, r.TradeNo, channel.PaidInfo{APITradeNo: "R1", Amount: 5000}); err != nil {
		t.Fatal(err)
	}
	rs := e.records(r.TradeNo)
	if len(rs) != 1 || rs[0].BizType != model.BalRecharge || rs[0].Remark != "余额充值" {
		t.Fatalf("充值流水不正确：%+v", rs)
	}
	if _, err := store.NotifyTaskGetByTradeNo(e.ctx, e.a.Pool, r.TradeNo); err == nil {
		t.Fatal("充值订单不应有回调任务")
	}
	// 测试订单：按普通订单入账，但即使带了 notify_url 也不回调
	ts := e.order(100, func(in *trade.CreateOrderInput) { in.BizType = model.BizTest })
	if _, err := e.a.Trade.MarkPaid(e.ctx, ts.TradeNo, channel.PaidInfo{APITradeNo: "T1", Amount: 100}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.NotifyTaskGetByTradeNo(e.ctx, e.a.Pool, ts.TradeNo); err == nil {
		t.Fatal("测试订单不应有回调任务")
	}
	if e.balance() != 5100 {
		t.Fatalf("余额应为 51.00，得到 %s", e.balance())
	}
}

func TestMarkPaidDirectChannelChargesFee(t *testing.T) {
	e := newEnv(t, func(c *model.Channel) {
		c.Mode, c.RateBP = model.ChannelModeDirect, 9900 // 商户直清，平台服务费 1%
	})
	e.give(100) // 下单时余额要够付服务费（见 checkDirectBalance）
	// 两笔订单都在余额够付时下单（选路时的检查不预占余额），随后先后付款
	o, o2 := e.order(10000), e.order(10000)
	o, err := e.a.Trade.MarkPaid(e.ctx, o.TradeNo, paidInfo(o.PayAmount))
	if err != nil {
		t.Fatal(err)
	}
	if o.ChannelMode != model.ChannelModeDirect || o.MerchantAmount != 9900 {
		t.Fatalf("订单计费不正确：%+v", o)
	}
	// 货款不进余额，只扣 1.00 服务费
	if got := e.balance(); got != 0 {
		t.Fatalf("直清订单应只扣服务费，余额应为 0.00，得到 %s", got)
	}
	rs := e.records(o.TradeNo)
	if len(rs) != 1 || rs[0].BizType != model.BalOrderFee || rs[0].Direction != model.DirExpense || rs[0].Amount != 100 {
		t.Fatalf("应有一条服务费支出流水：%+v", rs)
	}
	// 第二笔付款时余额已经不够：货款已经到了商户手里，服务费照记，余额扣成负数
	if _, err := e.a.Trade.MarkPaid(e.ctx, o2.TradeNo, paidInfo(o2.PayAmount)); err != nil {
		t.Fatal(err)
	}
	if got := e.balance(); got != -100 {
		t.Fatalf("在途订单付款后余额应为 -1.00，得到 %s", got)
	}
	e.verifyLedger()
}

func TestMarkPaidBlacklistedBuyerAutoRefund(t *testing.T) {
	e := newEnv(t)
	e.setConf(sysconf.KeyBlacklistAutoRefund, "1")
	if _, err := e.a.Risk.BlacklistAdd(e.ctx, riskInput(model.BlackBuyer, "bad-buyer")); err != nil {
		t.Fatal(err)
	}
	o := e.order(1000)
	p, err := e.a.Trade.MarkPaid(e.ctx, o.TradeNo, channel.PaidInfo{APITradeNo: "B1", Buyer: "bad-buyer", Amount: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if p.Status != model.OrderRefunded || p.Refunded != 1000 {
		t.Fatalf("黑名单买家的订单应被自动全额退款：%+v", p)
	}
	if _, err := store.NotifyTaskGetByTradeNo(e.ctx, e.a.Pool, o.TradeNo); err == nil {
		t.Fatal("黑名单买家的订单不应回调商户")
	}
	if e.balance() != 0 {
		t.Fatalf("入账后又全额退款，余额应回到 0，得到 %s", e.balance())
	}
	// 回归：同步跳转与手动重发都不能再给出签名的支付成功参数
	if u, err := e.a.Trade.MerchantReturnURL(e.ctx, p); err != nil || u != "" {
		t.Fatalf("被拦截的订单不应生成带签名的跳转地址：%q %v", u, err)
	}
	wantBiz(t, e.a.Trade.Renotify(e.ctx, o.TradeNo), 422)
	e.verifyLedger()
}

func TestFeesBuyerAndMerchantPays(t *testing.T) {
	e := newEnv(t, func(c *model.Channel) { c.RateBP, c.CostBP = 9800, 60 }) // 商户得 98%，通道成本 0.6%

	// 商户承担：买家付 100.00，商户得 98.00，利润 = 100 − 98 − 0.60 = 1.40
	o := e.order(10000)
	if o.PayAmount != 10000 || o.MerchantAmount != 9800 || o.Profit != 140 || o.RateBP != 9800 {
		t.Fatalf("商户承担手续费计算不正确：pay=%s merchant=%s profit=%s", o.PayAmount, o.MerchantAmount, o.Profit)
	}
	// 买家承担：买家付 100 ÷ 0.98 = 102.04，商户得 100.00，利润 = 102.04 − 100 − 0.61 = 1.43
	fm := int16(model.FeeModeBuyer)
	b := e.order(10000, func(in *trade.CreateOrderInput) { in.FeeMode = &fm })
	if b.PayAmount != 10204 || b.MerchantAmount != 10000 || b.Profit != 143 {
		t.Fatalf("买家承担手续费计算不正确：pay=%s merchant=%s profit=%s", b.PayAmount, b.MerchantAmount, b.Profit)
	}
	// 上游按订单金额（而不是加价后的实付金额）通知：拒绝
	_, err := e.a.Trade.MarkPaid(e.ctx, b.TradeNo, channel.PaidInfo{APITradeNo: "X", Amount: 10000})
	wantBiz(t, err, 422)
	if _, err := e.a.Trade.MarkPaid(e.ctx, b.TradeNo, channel.PaidInfo{APITradeNo: "X", Amount: 10204}); err != nil {
		t.Fatal(err)
	}
	if e.balance() != 10000 {
		t.Fatalf("买家承担手续费时商户应得订单金额，余额 %s", e.balance())
	}

	// 商户组规则里的费率优先于通道费率
	g := newGroupWithRule(e, model.GroupPayRule{Mode: model.RuleAuto, RateBP: bp(9500)})
	e.exec(`UPDATE merchants SET group_id = $1 WHERE id = $2`, g, e.m.ID)
	e.a.Trade.InvalidateMerchant(e.ctx, e.m.ID)
	r := e.order(10000)
	if r.MerchantAmount != 9500 || r.RateBP != 9500 {
		t.Fatalf("组规则费率未生效：%+v", r)
	}
}

func bp(v money.BP) *money.BP { return &v }
