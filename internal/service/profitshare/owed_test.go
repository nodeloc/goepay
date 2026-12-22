package profitshare_test

import (
	"strings"
	"testing"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/profitshare"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/migrations"
)

// 欠付的完整生命周期：退款失败挂账 → 再次退款按比例释放 / 再次失败恢复 / 人工补付后不再释放。
// 每个用例都断言商户余额与分账待付的最终数额，并要求账本与业务表完全一致（不容忍分账待付差额）。

func (e *env) mustRefund(o *model.Order, amount money.Amount) {
	e.t.Helper()
	rf, err := e.refundWith(o, amount, "")
	if err != nil || rf.Status != model.RefundSuccess {
		e.t.Fatalf("退款 %s 应成功：%v %+v", amount, err, rf)
	}
}

func (e *env) failRefund(o *model.Order, amount money.Amount) {
	e.t.Helper()
	rf, err := e.refundWith(o, amount, "mock:fail")
	if err == nil || rf == nil || rf.Status != model.RefundFailed {
		e.t.Fatalf("退款 %s 应被上游拒绝：%v %+v", amount, err, rf)
	}
}

func (e *env) wantMoney(balance, payable string) {
	e.t.Helper()
	if b, p := e.balance(), e.payable(); b != yuan(balance) || p != yuan(payable) {
		e.t.Fatalf("余额 %s、分账待付 %s，期望 %s、%s", b, p, balance, payable)
	}
}

func (e *env) channelConfig(extra string) {
	e.t.Helper()
	e.exec(`UPDATE channels SET config = $1 WHERE id = $2`, `{"secret":"`+mockSecret+`"`+extra+`}`, e.ch.ID)
	e.a.Trade.InvalidateChannels(e.ctx)
}

// sharedOrder 造一笔 100 元、30% 分给接收方（商户承担）且已分账成功的订单：余额 70。
func (e *env) sharedOrder() *model.Order {
	e.t.Helper()
	e.receiver("2088000000000002", "30.00", e.m.ID, model.PSBearerMerchant)
	o := e.paid(yuan("100.00"))
	e.runDue()
	e.wantMoney("70.00", "0.00")
	return o
}

// 部分退款反复失败、部分成功：每一步欠付都等于接收方应得减已得，全部退完后余额与分账待付都是 0。
func TestOwedReleasedByPartialRefunds(t *testing.T) {
	e := newEnv(t)
	o := e.sharedOrder()
	e.failRefund(o, yuan("50.00")) // 回退 15，失败后全部挂账
	e.wantMoney("70.00", "15.00")
	e.failRefund(o, yuan("50.00")) // 重试仍失败：释放后又挂回，不多不少
	e.wantMoney("70.00", "15.00")
	e.mustRefund(o, yuan("30.00")) // 剩 70，应得 21，已得 15 → 欠 6，释放 9
	e.wantMoney("49.00", "6.00")
	e.verifyLedger()
	e.failRefund(o, 0) // 全额失败：再回退 15，欠 21
	e.wantMoney("49.00", "21.00")
	e.verifyLedger()
	e.mustRefund(o, 0)
	e.wantMoney("0.00", "0.00")
	e.verifyLedger()
}

// 平台承担的分账：商户余额不参与，挂账与释放都走平台分账支出。
func TestOwedPlatformBorne(t *testing.T) {
	e := newEnv(t)
	e.receiver("2088000000000002", "30.00", 0, model.PSBearerPlatform)
	o := e.paid(yuan("100.00"))
	e.runDue()
	e.failRefund(o, 0)
	e.wantMoney("100.00", "30.00")
	e.verifyLedger()
	e.mustRefund(o, 0)
	e.wantMoney("0.00", "0.00")
	e.verifyLedger()
}

// 管理员已把欠付补给接收方：之后的退款不能再把这笔钱退给商户（否则同一笔钱付两次）。
func TestOwedResolvedIsNotReleased(t *testing.T) {
	e := newEnv(t)
	o := e.sharedOrder()
	shareNo := profitshare.ShareNoOf(o.TradeNo)
	if _, err := e.ps.ResolveOwed(e.ctx, shareNo, "admin"); err == nil {
		t.Fatal("没有欠付时不能登记补付")
	}
	e.failRefund(o, 0)
	e.wantMoney("70.00", "30.00")
	n, err := e.ps.ResolveOwed(e.ctx, shareNo, "admin")
	if err != nil || n != yuan("30.00") {
		t.Fatalf("登记补付：%s %v", n, err)
	}
	e.wantMoney("70.00", "0.00")
	if it := e.share(o.TradeNo).Items[0]; it.Owed != 0 || it.OwedMerchant != 0 || it.Resettled != yuan("30.00") {
		t.Fatalf("明细：%+v", it)
	}
	e.verifyLedger()
	if _, err := e.ps.ResolveOwed(e.ctx, shareNo, "admin"); err == nil {
		t.Fatal("不能重复登记")
	}
	// 商户发起的全额退款：余额只有 70，不会再凭空多出 30
	if _, err := e.refundWith(o, 0, ""); err == nil {
		t.Fatal("余额不足时不应能全额退款")
	}
	e.failRefund(o, yuan("50.00")) // 失败的退款也不会重新挂账
	e.wantMoney("70.00", "0.00")
	e.mustRefund(o, yuan("50.00"))
	e.wantMoney("20.00", "0.00")
	if e.riskCount(model.RiskPSOverShare) == 0 {
		t.Fatal("补付的钱超出应得，应提示人工追回")
	}
	e.verifyLedger()
}

// 修复前失败：回退结果未知 → 退款被拦下，之后回退才成功，退回的 30 元留在商户余额里（余额 100）。
func TestLateReturnAfterAbortedRefund(t *testing.T) {
	e := newEnv(t)
	o := e.sharedOrder()
	testPlugin.returnUnknown.Store(1)
	_, err := e.refundWith(o, 0, "")
	wantCode(t, err, model.CodePSProcessing)
	e.wantMoney("70.00", "0.00")
	no := e.share(o.TradeNo).Returns[0].ReturnNo
	r, err := e.ps.SyncReturn(e.ctx, no)
	if err != nil || r.Status != model.PSReturnSuccess {
		t.Fatalf("同步回退：%v %+v", err, r)
	}
	e.wantMoney("70.00", "30.00")
	if e.riskCount(model.RiskPSReturnFail) == 0 {
		t.Fatal("应记风控事件")
	}
	e.verifyLedger()
	e.mustRefund(o, 0) // 商户重试退款
	e.wantMoney("0.00", "0.00")
	e.verifyLedger()
}

// 前置回退之后进程退出：回退单一直没有归属，任务查到成功时按退款未生成处理。
func TestLateReturnOrphaned(t *testing.T) {
	e := newEnv(t)
	o := e.sharedOrder()
	testPlugin.returnUnknown.Store(1)
	if _, err := e.refundWith(o, 0, ""); err == nil {
		t.Fatal("回退处理中应拦下退款")
	}
	e.exec(`UPDATE ps_returns SET refund_no = '', created_at = now() - interval '1 hour'`)
	if _, err := e.ps.SyncReturn(e.ctx, e.share(o.TradeNo).Returns[0].ReturnNo); err != nil {
		t.Fatal(err)
	}
	e.wantMoney("70.00", "30.00")
	e.verifyLedger()
}

// 修复前失败：上游其实已经回退成功，再次同步时本地参数出错（请求没有发出）被当成「回退失败」，
// 钱从接收方退回来了却没有任何记录。
func TestReturnResyncLocalErrorKeepsProcessing(t *testing.T) {
	e := newEnv(t)
	o := e.sharedOrder()
	testPlugin.returnUnknown.Store(1)
	if _, err := e.refundWith(o, 0, ""); err == nil {
		t.Fatal("回退处理中应拦下退款")
	}
	no := e.share(o.TradeNo).Returns[0].ReturnNo
	testPlugin.returnNotSent.Store(1)
	r, err := e.ps.SyncReturn(e.ctx, no)
	if err != nil || r.Status != model.PSReturnProcessing {
		t.Fatalf("本地错误不能把回退判失败：%v %+v", err, r)
	}
	e.wantMoney("70.00", "0.00")
	if r, err = e.ps.SyncReturn(e.ctx, no); err != nil || r.Status != model.PSReturnSuccess {
		t.Fatalf("恢复后应查到成功：%v %+v", err, r)
	}
	e.wantMoney("70.00", "30.00")
	e.mustRefund(o, 0)
	e.wantMoney("0.00", "0.00")
	e.verifyLedger()
}

// 首次请求就确定没有发出：直接记失败，不留下处理中的回退单。
func TestReturnFirstCallLocalErrorFails(t *testing.T) {
	e := newEnv(t)
	o := e.sharedOrder()
	testPlugin.returnNotSent.Store(1)
	_, err := e.refundWith(o, 0, "")
	wantCode(t, err, model.CodePSReturnFail)
	if r := e.share(o.TradeNo).Returns[0]; r.Status != model.PSReturnFailed {
		t.Fatalf("回退单：%+v", r)
	}
	e.wantMoney("70.00", "0.00")
	e.verifyLedger()
}

// 修复前失败：退款处理中时管理员取消了分账，退款随后失败，却按「少分」向商户扣回 15 元、挂到分账待付。
func TestOperatorCancelOwesNothing(t *testing.T) {
	for _, finish := range []bool{false, true} {
		e := newEnv(t)
		e.setConf(sysconf.KeyPSDelayMinutes, "60")
		e.receiver("2088000000000002", "30.00", e.m.ID, model.PSBearerMerchant)
		o := e.paid(yuan("100.00"))
		rf, err := e.refundWith(o, yuan("50.00"), "mock:processing")
		if err != nil || rf.Status != model.RefundProcessing {
			t.Fatalf("退款应处理中：%v %+v", err, rf)
		}
		shareNo := profitshare.ShareNoOf(o.TradeNo)
		if _, err := e.ps.Cancel(e.ctx, shareNo, "admin"); err != nil {
			t.Fatal(err)
		}
		if finish { // 解冻失败会改写分账单上的说明，不能影响判断
			e.exec(`UPDATE ps_orders SET err_msg = '解冻失败：测试' WHERE share_no = $1`, shareNo)
		}
		e.wantMoney("50.00", "0.00")
		e.channelConfig(`,"refund_result":"processing","refund_query_result":"fail"`)
		got, err := e.a.Trade.RefundSync(e.ctx, rf.RefundNo)
		if err != nil || got.Status != model.RefundFailed {
			t.Fatalf("RefundSync：%v %+v", err, got)
		}
		e.wantMoney("100.00", "0.00")
		if v := e.share(o.TradeNo); v.Status != model.PSCancelled {
			t.Fatalf("分账单应保持已取消：%+v", v.PSOrder)
		}
		e.verifyLedger()
	}
}

// 分账失败待处理的分账单因全额退款取消、退款又失败：应原样恢复（明细上原来的失败原因不能被当成「别的原因取消」）。
func TestRefundFailRestoresFailedShare(t *testing.T) {
	e := newEnv(t)
	e.rawReceiver("fail_2088", "30.00", model.PSBearerMerchant)
	o := e.paid(yuan("100.00"))
	e.runDue()
	if v := e.share(o.TradeNo); v.Status != model.PSFailed {
		t.Fatalf("分账应失败：%+v", v.PSOrder)
	}
	before := e.balance()
	e.failRefund(o, 0)
	if v := e.share(o.TradeNo); v.Status != model.PSFailed || v.Amount != yuan("30.00") {
		t.Fatalf("分账单应恢复为失败待处理：%+v", v.PSOrder)
	}
	if b := e.balance(); b != before || e.payable() != e.share(o.TradeNo).Reserved {
		t.Fatalf("余额 %s（原 %s）待付 %s", b, before, e.payable())
	}
	e.mustRefund(o, 0)
	e.wantMoney("0.00", "0.00")
	e.verifyLedger()
}

// 升级前已挂账的欠付无从得知是否处理过：迁移回填为「已补付」，之后的退款不自动退给商户，也不重复挂账（与升级前一致）。
func TestLegacyOwedBackfill(t *testing.T) {
	e := newEnv(t)
	o := e.sharedOrder()
	e.failRefund(o, yuan("50.00"))
	e.wantMoney("70.00", "15.00")
	e.exec(`UPDATE ps_order_items SET short = 0, owed = 0, owed_merchant = 0, resettled = 0`) // 旧版本没有这些列
	raw, err := migrations.FS.ReadFile("0019_money_fixes.sql")
	if err != nil {
		t.Fatal(err)
	}
	_, stmt, ok := strings.Cut(string(raw), "UPDATE ps_order_items i")
	if !ok {
		t.Fatal("迁移里没有回填语句")
	}
	stmt, _, _ = strings.Cut(stmt, ";")
	e.exec("UPDATE ps_order_items i" + stmt)
	if it := e.share(o.TradeNo).Items[0]; it.Resettled != yuan("15.00") || it.Owed != 0 {
		t.Fatalf("回填：%+v", it)
	}
	e.failRefund(o, yuan("50.00"))
	e.wantMoney("70.00", "15.00")
	e.mustRefund(o, yuan("50.00"))
	e.wantMoney("20.00", "15.00")
}
