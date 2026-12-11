package profitshare_test

import (
	"testing"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/ledger"
	"github.com/nodeloc/goepay/internal/service/profitshare"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
)

func (e *env) merchantReceiver(rate string) {
	e.t.Helper()
	e.setConf(sysconf.KeyPSMerchantReceiver, "1")
	in := profitshare.ReceiverInput{ChannelID: e.ch.ID, AccountType: channel.PSAlipayUserID, Account: "2088000000000009", RateBP: bp(rate)}
	if _, err := e.ps.CreateReceiver(e.ctx, in, e.m.ID); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) setSettle(on int16) {
	e.t.Helper()
	if _, err := store.MerchantUpdate(e.ctx, e.a.Pool, e.m.ID, store.Fields{"settle_status": on}); err != nil {
		e.t.Fatal(err)
	}
}

// 回归（安全审查 M4）：结算被关闭的商户，自建接收方不参与分账；订单照常入账。
func TestMerchantReceiverBlockedWhenSettleClosed(t *testing.T) {
	e := newEnv(t)
	e.merchantReceiver("30.00")
	e.setSettle(model.StatusOff)
	o := e.paid(yuan("100.00"))
	if _, err := e.ps.GetOrder(e.ctx, profitshare.ShareNoOf(o.TradeNo), 0); err == nil {
		t.Fatal("结算关闭时不应为商户自建接收方生成分账")
	}
	if b := e.balance(); b != yuan("100.00") {
		t.Fatalf("订单应照常入账且不预扣：%s", b)
	}
	e.verifyLedger()
}

// 回归（安全审查 M4）：商户自建接收方的预扣不能把余额扣成负数。
func TestMerchantReceiverReserveNotNegative(t *testing.T) {
	e := newEnv(t)
	e.merchantReceiver("20.00")
	e.receiver("2088000000000002", "10.00", e.m.ID, model.PSBearerMerchant) // 平台配置、商户承担
	if _, err := e.a.Ledger.ChangeAuto(e.ctx, ledger.ChangeInput{MerchantID: e.m.ID, Direction: model.DirExpense,
		Amount: yuan("80.00"), BizType: model.BalAdjust, Remark: "测试：欠款", AllowNegative: true}); err != nil {
		t.Fatal(err)
	}
	o := e.paid(yuan("100.00")) // 入账后余额 20：平台的 10 照常预扣，再扣商户自建的 20 会成负数 → 不分
	v := e.share(o.TradeNo)
	if len(v.Items) != 1 || v.Items[0].Owner != model.PSOwnerPlatform || v.Reserved != yuan("10.00") {
		t.Fatalf("只应保留平台配置的接收方：%+v %+v", v.PSOrder, v.Items)
	}
	if b := e.balance(); b != yuan("10.00") {
		t.Fatalf("余额 %s", b)
	}
	e.verifyLedger()
}

// 回归（安全审查 M4）：下单入账后才被关闭结算的商户，发起分账时取消自建接收方的部分并退回预扣。
func TestMerchantReceiverDroppedAtSubmit(t *testing.T) {
	e := newEnv(t)
	e.merchantReceiver("20.00")
	e.receiver("2088000000000002", "10.00", 0, model.PSBearerPlatform)
	o := e.paid(yuan("100.00"))
	if v := e.share(o.TradeNo); v.Reserved != yuan("20.00") || len(v.Items) != 2 {
		t.Fatalf("前提：%+v", v.PSOrder)
	}
	e.setSettle(model.StatusOff)
	e.runDue()
	v := e.share(o.TradeNo)
	if v.Status != model.PSSuccess || v.Amount != yuan("10.00") || v.Reserved != 0 {
		t.Fatalf("应只分给平台配置的接收方：%+v", v.PSOrder)
	}
	for _, it := range v.Items {
		if it.Owner == model.PSOwnerMerchant && it.Status != model.PSItemCancelled {
			t.Fatalf("商户自建接收方应被取消：%+v", it)
		}
	}
	if b := e.balance(); b != yuan("100.00") {
		t.Fatalf("预扣应退回：%s", b)
	}

	// 只有商户自建接收方：整张分账单取消，等待解冻
	e.setSettle(model.StatusOn)
	e.receiverOff(t)
	o2 := e.paid(yuan("100.00"))
	if v := e.share(o2.TradeNo); len(v.Items) != 1 || v.Reserved != yuan("20.00") {
		t.Fatalf("前提：%+v", v.PSOrder)
	}
	e.setSettle(model.StatusOff)
	e.runDue()
	if v := e.share(o2.TradeNo); v.Status != model.PSCancelled || v.FinishStatus != model.PSFinishPending && v.FinishStatus != model.PSFinishDone {
		t.Fatalf("应取消并解冻：%+v", v.PSOrder)
	}
	e.verifyLedger()
}

// receiverOff 停用平台配置的接收方，只留下商户自建的。
func (e *env) receiverOff(t *testing.T) {
	t.Helper()
	if _, err := e.a.Pool.Exec(e.ctx, `UPDATE ps_receivers SET status = 0 WHERE owner = $1`, model.PSOwnerPlatform); err != nil {
		t.Fatal(err)
	}
	e.ps.InvalidateReceivers(e.ctx)
}
