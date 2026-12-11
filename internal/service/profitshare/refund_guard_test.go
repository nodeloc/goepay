package profitshare_test

import (
	"context"
	"testing"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/ledger"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
)

// 回归（安全审查 H2）：超额退款必须在任何分账联动之前被拒绝——待分账的分账单不能被取消、预扣不能退回。
func TestOverRefundKeepsPendingShare(t *testing.T) {
	e := newEnv(t)
	e.setConf(sysconf.KeyPSDelayMinutes, "60")
	e.receiver("2088000000000002", "30.00", e.m.ID, model.PSBearerMerchant)
	o := e.paid(yuan("100.00"))
	before := e.share(o.TradeNo)
	if before.Status != model.PSPending || before.Reserved != yuan("30.00") || e.balance() != yuan("70.00") {
		t.Fatalf("前提：%+v 余额 %s", before.PSOrder, e.balance())
	}
	_, err := e.refund(o, yuan("100.01"))
	wantCode(t, err, 422)
	v := e.share(o.TradeNo)
	if v.Status != model.PSPending || v.Amount != yuan("30.00") || v.Reserved != yuan("30.00") || v.FinishStatus != before.FinishStatus {
		t.Fatalf("超额退款被拒后分账单不应变化：%+v", v.PSOrder)
	}
	if b := e.balance(); b != yuan("70.00") {
		t.Fatalf("超额退款被拒后余额不应变化：%s", b)
	}
	// 合法的全额退款仍然可以：同一事务内取消分账、退回预扣并扣款
	if _, err := e.refund(o, 0); err != nil {
		t.Fatal(err)
	}
	if v := e.share(o.TradeNo); v.Status != model.PSCancelled || v.Reserved != 0 {
		t.Fatalf("全额退款后应取消：%+v", v.PSOrder)
	}
	if b := e.balance(); b != 0 {
		t.Fatalf("余额 %s", b)
	}
	e.verifyLedger()
}

// 回归（安全审查 H2）：已分账成功的订单，超额退款被拒时不能向接收方发起回退。
func TestOverRefundKeepsSuccessfulShare(t *testing.T) {
	e := newEnv(t)
	e.receiver("2088000000000002", "30.00", e.m.ID, model.PSBearerMerchant)
	o := e.paid(yuan("100.00"))
	e.runDue()
	if v := e.share(o.TradeNo); v.Status != model.PSSuccess || e.balance() != yuan("70.00") {
		t.Fatalf("前提：%+v 余额 %s", v.PSOrder, e.balance())
	}
	calls := testPlugin.returnCalls.Load()
	_, err := e.refund(o, yuan("100.01"))
	wantCode(t, err, 422)
	v := e.share(o.TradeNo)
	if v.Status != model.PSSuccess || v.Returned != 0 || len(v.Returns) != 0 {
		t.Fatalf("超额退款被拒后不应回退分账：%+v %+v", v.PSOrder, v.Returns)
	}
	if testPlugin.returnCalls.Load() != calls {
		t.Fatal("超额退款被拒后不应调用上游回退")
	}
	if b := e.balance(); b != yuan("70.00") {
		t.Fatalf("余额 %s", b)
	}
	e.verifyLedger()
}

// 回归（安全审查 H2）：余额不足的退款在前置校验阶段拒绝（计入分账会退回的金额），分账不动。
func TestRefundInsufficientBalanceKeepsShare(t *testing.T) {
	e := newEnv(t)
	e.setConf(sysconf.KeyPSDelayMinutes, "60")
	e.receiver("2088000000000002", "30.00", e.m.ID, model.PSBearerMerchant)
	o := e.paid(yuan("100.00"))
	// 商户把余额提走 50：剩 20，加上全额退款会退回的预扣 30 = 50 < 100
	if _, err := e.a.Ledger.ChangeAuto(e.ctx, ledger.ChangeInput{MerchantID: e.m.ID, Direction: model.DirExpense,
		Amount: yuan("50.00"), BizType: model.BalAdjust, Remark: "测试"}); err != nil {
		t.Fatal(err)
	}
	_, err := e.refund(o, 0)
	wantCode(t, err, model.CodeInsufficientBalance)
	if v := e.share(o.TradeNo); v.Status != model.PSPending || v.Reserved != yuan("30.00") {
		t.Fatalf("余额不足被拒后分账单不应变化：%+v", v.PSOrder)
	}
	if b := e.balance(); b != yuan("20.00") {
		t.Fatalf("余额 %s", b)
	}
	// 余额 20 + 退回预扣（剩余 50 时应分 15，退回 15）= 35 ≥ 50？不够；退 40：剩 60 应分 18，退回 12，20+12=32 < 40
	// 退 20：剩 80 应分 24，退回 6，20+6=26 ≥ 20，可以
	if _, err := e.refund(o, yuan("20.00")); err != nil {
		t.Fatalf("余额足够的部分退款应成功：%v", err)
	}
	if v := e.share(o.TradeNo); v.Reserved != yuan("24.00") {
		t.Fatalf("部分退款后预扣应调为 24：%+v", v.PSOrder)
	}
	if b := e.balance(); b != yuan("6.00") {
		t.Fatalf("余额 %s", b)
	}
	e.verifyLedger()
}

// 回归（安全审查 H2）：分账回退成功之后，事务 A 因并发（这里模拟回退之后余额被提走）失败时，
// 本次回退退回商户余额的金额要冲回，商户不能因为一笔没退成的退款多拿钱。
func TestRefundAbortCompensatesReturns(t *testing.T) {
	e := newEnv(t)
	e.receiver("2088000000000002", "30.00", e.m.ID, model.PSBearerMerchant)
	o := e.paid(yuan("100.00"))
	e.runDue()
	if e.balance() != yuan("70.00") {
		t.Fatalf("余额 %s", e.balance())
	}
	var drained money.Amount
	e.a.Trade.OnRefundBefore("test-drain", func(ctx context.Context, _ *model.Order, _ money.Amount) (func(context.Context), error) {
		b, err := e.a.Ledger.Balance(ctx, e.m.ID)
		if err != nil {
			return nil, err
		}
		drained = b
		_, err = e.a.Ledger.ChangeAuto(ctx, ledger.ChangeInput{MerchantID: e.m.ID, Direction: model.DirExpense,
			Amount: b, BizType: model.BalAdjust, Remark: "测试：并发提现"})
		return nil, err
	})
	_, err := e.refund(o, 0)
	wantCode(t, err, model.CodeInsufficientBalance)
	if drained != yuan("100.00") {
		t.Fatalf("回退后余额应为 100（70 + 回退 30）：%s", drained)
	}
	// 被提走 100，冲回 30：净额 = 70，与退款前一致
	if b := e.balance(); b != -yuan("30.00") {
		t.Fatalf("补偿后余额应为 -30：%s", b)
	}
	if e.riskCount(model.RiskPSReturnFail) == 0 {
		t.Fatal("补偿应记风控事件")
	}
	if cur := e.share(o.TradeNo); cur.Returned != yuan("30.00") {
		t.Fatalf("上游的回退已经发生，记录应如实保留：%+v", cur.PSOrder)
	}
	// 账本：多退的 30 元仍欠接收方（待人工重新分账），留在 PS:PAYABLE，与分账单的预扣不一致（对账只提示）
	acct, err := store.LedgerAccountByCode(e.ctx, e.a.Pool, model.AcctPSPayable)
	if err != nil {
		t.Fatal(err)
	}
	if dr, cr, err := store.LedgerAccountBalance(e.ctx, e.a.Pool, acct.ID); err != nil || cr-dr != yuan("30.00") {
		t.Fatalf("PS:PAYABLE 应为贷方 30：借 %s 贷 %s %v", dr, cr, err)
	}
	e.verifyLedger(model.AcctPSPayable)
}
