package profitshare_test

import (
	"context"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/service/trade"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
)

// 退款最终失败时，退款为分账做的调低 / 取消 / 回退都要撤销：否则商户可以借一笔必然失败的退款，
// 把预扣的分账款或已分出去的分账款拿回自己的余额（审查问题 2）。

func (e *env) refundWith(o *model.Order, amount money.Amount, reason string) (*model.Refund, error) {
	return e.a.Trade.Refund(e.ctx, trade.RefundInput{
		MerchantID: o.MerchantID, TradeNo: o.TradeNo, Amount: amount, OutRefundNo: "R" + testutil.NewNo(),
		Source: model.RefundSourceMerchant, Reason: reason,
	})
}

func (e *env) payable() money.Amount {
	e.t.Helper()
	acct, err := store.LedgerAccountByCode(e.ctx, e.a.Pool, model.AcctPSPayable)
	if err != nil {
		e.t.Fatal(err)
	}
	dr, cr, err := store.LedgerAccountBalance(e.ctx, e.a.Pool, acct.ID)
	if err != nil {
		e.t.Fatal(err)
	}
	return cr - dr
}

// 修复前失败：全额退款被上游拒绝后，分账单仍是「已取消」，预扣的 30 元留在商户余额里（余额 100）。
func TestRefundFailRestoresCancelledShare(t *testing.T) {
	e := newEnv(t)
	e.setConf(sysconf.KeyPSDelayMinutes, "60")
	e.receiver("2088000000000002", "30.00", e.m.ID, model.PSBearerMerchant)
	o := e.paid(yuan("100.00"))
	if b := e.balance(); b != yuan("70.00") {
		t.Fatalf("入账后余额 %s", b)
	}
	rf, err := e.refundWith(o, 0, "mock:fail")
	wantCode(t, err, model.CodeUpstream)
	if rf == nil || rf.Status != model.RefundFailed {
		t.Fatalf("退款应失败：%+v", rf)
	}
	v := e.share(o.TradeNo)
	if v.Status != model.PSPending || v.Amount != yuan("30.00") || v.Reserved != yuan("30.00") ||
		v.FinishStatus != model.PSFinishNone || v.ErrMsg != "" || v.FinishedAt != nil {
		t.Fatalf("退款失败后分账单应恢复为待分账：%+v", v.PSOrder)
	}
	if it := v.Items[0]; it.Status != model.PSItemPending || it.Amount != yuan("30.00") || it.Reserved != yuan("30.00") {
		t.Fatalf("明细应恢复：%+v", it)
	}
	if b := e.balance(); b != yuan("70.00") {
		t.Fatalf("退款失败后余额应回到 70（预扣重新扣回）：%s", b)
	}
	if cur, _ := store.OrderGet(e.ctx, e.a.Pool, o.TradeNo); cur.Refunded != 0 || cur.Status != model.OrderPaid {
		t.Fatalf("订单：%+v", cur)
	}
	e.verifyLedger()

	// 恢复后的分账照常进行，之后的退款照常调低
	e.exec(`UPDATE ps_orders SET due_at = now() - interval '1 minute' WHERE trade_no = $1`, o.TradeNo)
	e.runDue()
	if v := e.share(o.TradeNo); v.Status != model.PSSuccess || v.Amount != yuan("30.00") {
		t.Fatalf("恢复后应能分账：%+v", v.PSOrder)
	}
	e.verifyLedger()
}

// 修复前失败：部分退款失败后分账金额停留在调低后的 15 元，商户多拿 15 元预扣。
func TestRefundFailRestoresReducedShare(t *testing.T) {
	e := newEnv(t)
	e.setConf(sysconf.KeyPSDelayMinutes, "60")
	e.receiver("2088000000000002", "20.00", e.m.ID, model.PSBearerMerchant)
	e.receiver("2088000000000003", "10.00", 0, model.PSBearerPlatform)
	o := e.paid(yuan("100.00"))
	// 先成功退 20（调低到 16 / 8，退回预扣 4）
	if _, err := e.refundWith(o, yuan("20.00"), ""); err != nil {
		t.Fatal(err)
	}
	before := e.balance()
	if _, err := e.refundWith(o, yuan("30.00"), "mock:fail"); err == nil {
		t.Fatal("退款应失败")
	}
	v := e.share(o.TradeNo)
	if v.Status != model.PSPending || v.Items[0].Amount != yuan("16.00") || v.Items[0].Reserved != yuan("16.00") ||
		v.Items[1].Amount != yuan("8.00") || v.Reserved != yuan("16.00") || v.Amount != yuan("24.00") {
		t.Fatalf("失败的那笔退款的调低应撤销，成功的保留：%+v %+v", v.PSOrder, v.Items)
	}
	if b := e.balance(); b != before {
		t.Fatalf("余额应与失败退款之前一致：%s → %s", before, b)
	}
	e.verifyLedger()
}

// 修复前失败：分账成功后全额退款被拒绝，回退的 30 元留在商户余额里（余额 100）。
func TestRefundFailUndoesReturns(t *testing.T) {
	e := newEnv(t)
	e.receiver("2088000000000002", "30.00", e.m.ID, model.PSBearerMerchant)
	o := e.paid(yuan("100.00"))
	e.runDue()
	if b := e.balance(); b != yuan("70.00") {
		t.Fatalf("余额 %s", b)
	}
	if _, err := e.refundWith(o, 0, "mock:fail"); err == nil {
		t.Fatal("退款应失败")
	}
	if v := e.share(o.TradeNo); v.Returned != yuan("30.00") || len(v.Returns) != 1 || v.Returns[0].RefundNo == "" {
		t.Fatalf("上游的回退已经发生，记录应如实保留并归属到退款：%+v %+v", v.PSOrder, v.Returns)
	}
	if b := e.balance(); b != yuan("70.00") {
		t.Fatalf("回退退回的 30 元应从商户余额冲回：%s", b)
	}
	if e.riskCount(model.RiskPSReturnFail) == 0 {
		t.Fatal("应记风控事件提示人工重新分账")
	}
	if p := e.payable(); p != yuan("30.00") {
		t.Fatalf("多退的 30 元仍欠接收方，应记在分账待付：%s", p)
	}
	e.verifyLedger()

	// 已归属的回退不会被之后的退款重复认领（否则那笔退款失败时会再冲回一次）
	first := e.share(o.TradeNo).Returns[0].RefundNo
	rf2, err := e.a.Trade.Refund(e.ctx, trade.RefundInput{TradeNo: o.TradeNo, Source: model.RefundSourceAdmin, Operator: "admin"})
	if err != nil || rf2.Status != model.RefundSuccess {
		t.Fatalf("再次退款：%v %+v", err, rf2)
	}
	if v := e.share(o.TradeNo); v.Returns[0].RefundNo != first || len(v.Returns) != 1 {
		t.Fatalf("回退单归属不应变化：%+v", v.Returns)
	}
	// 全额退款成功：接收方没有分到钱，挂在分账待付的 30 元要还给商户，商户余额恰好为 0
	if b := e.balance(); b != 0 {
		t.Fatalf("全额退款后余额应为 0：%s", b)
	}
	if p := e.payable(); p != 0 {
		t.Fatalf("全额退款后分账待付应清零：%s", p)
	}
	if it := e.share(o.TradeNo).Items[0]; it.Owed != 0 || it.OwedMerchant != 0 {
		t.Fatalf("明细不应再有欠付：%+v", it)
	}
	e.verifyLedger()
}

// 退款处理中时分账已按调低后的金额完成，之后退款查询失败：无法恢复分账，少分的金额从商户余额扣回、记分账待付。
func TestRefundFailAfterShareDoneDebitsMerchant(t *testing.T) {
	e := newEnv(t)
	e.setConf(sysconf.KeyPSDelayMinutes, "60")
	e.receiver("2088000000000002", "30.00", e.m.ID, model.PSBearerMerchant)
	o := e.paid(yuan("100.00"))
	rf, err := e.refundWith(o, yuan("50.00"), "mock:processing")
	if err != nil || rf.Status != model.RefundProcessing {
		t.Fatalf("退款应处理中：%v %+v", err, rf)
	}
	// 70 + 15（调低退回预扣）- 50
	if b := e.balance(); b != yuan("35.00") {
		t.Fatalf("余额 %s", b)
	}
	e.exec(`UPDATE ps_orders SET due_at = now() - interval '1 minute' WHERE trade_no = $1`, o.TradeNo)
	e.runDue()
	if v := e.share(o.TradeNo); v.Status != model.PSSuccess || v.Amount != yuan("15.00") {
		t.Fatalf("分账应按调低后的金额完成：%+v", v.PSOrder)
	}
	// 退款查询结果：失败
	e.exec(`UPDATE channels SET config = $1 WHERE id = $2`,
		`{"secret":"`+mockSecret+`","refund_result":"processing","refund_query_result":"fail"}`, e.ch.ID)
	e.a.Trade.InvalidateChannels(e.ctx)
	got, err := e.a.Trade.RefundSync(e.ctx, rf.RefundNo)
	if err != nil || got.Status != model.RefundFailed {
		t.Fatalf("RefundSync：%v %+v", err, got)
	}
	// 35 + 50（退款失败退回）- 15（少分给接收方的预扣扣回）
	if b := e.balance(); b != yuan("70.00") {
		t.Fatalf("余额 %s", b)
	}
	if p := e.payable(); p != yuan("15.00") {
		t.Fatalf("少分的 15 元应记在分账待付：%s", p)
	}
	if e.riskCount(model.RiskPSReturnFail) == 0 {
		t.Fatal("应记风控事件提示人工补分")
	}
	e.verifyLedger()

	// 再退 50 成功：接收方只应得 15（已分到），挂账的 15 元退回商户：70 + 15 - 50 = 35
	e.exec(`UPDATE channels SET config = $1 WHERE id = $2`, `{"secret":"`+mockSecret+`"}`, e.ch.ID)
	e.a.Trade.InvalidateChannels(e.ctx)
	e.mustRefund(o, yuan("50.00"))
	e.wantMoney("35.00", "0.00")
	// 退掉剩下的 50：回退已分出的 15，余额 0
	e.mustRefund(o, 0)
	e.wantMoney("0.00", "0.00")
	e.verifyLedger()
}

func (e *env) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.a.Pool.Exec(e.ctx, sql, args...); err != nil {
		e.t.Fatalf("exec: %v", err)
	}
}

// 问题 5（修复前失败：分账钩子总是注册，退款必须先拿 Redis 锁，Redis 不可用时所有退款都失败）：
// 退款的串行锁改用 PostgreSQL 租约，Redis 故障不影响退款（含分账回退联动）。
func TestRefundWorksWithoutRedis(t *testing.T) {
	e := newEnv(t)
	e.receiver("2088000000000002", "30.00", e.m.ID, model.PSBearerMerchant)
	o := e.paid(yuan("100.00"))
	e.runDue()
	e.mr.Close() // Redis 不可用
	rf, err := e.refund(o, yuan("50.00"))
	if err != nil || rf.Status != model.RefundSuccess {
		t.Fatalf("Redis 不可用时退款应照常进行：%v %+v", err, rf)
	}
	if v := e.share(o.TradeNo); v.Returned != yuan("15.00") {
		t.Fatalf("分账回退联动：%+v", v.PSOrder)
	}
	var n int
	if err := e.a.Pool.QueryRow(e.ctx, `SELECT count(*) FROM trade_locks`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("退款完成后应释放锁：%d %v", n, err)
	}
	e.verifyLedger()
}

// 串行锁：同一订单被别的进程持有锁（租约未到期）时退款等待后返回 409；租约到期后可以接管。
func TestRefundLockHeldElsewhere(t *testing.T) {
	e := newEnv(t)
	e.receiver("2088000000000002", "30.00", e.m.ID, model.PSBearerMerchant)
	o := e.paid(yuan("100.00"))
	ok, err := store.TradeLockTry(e.ctx, e.a.Pool, "refund:"+o.TradeNo, "other-process", time.Hour)
	if err != nil || !ok {
		t.Fatalf("TradeLockTry：%v %v", ok, err)
	}
	ctx, cancel := context.WithTimeout(e.ctx, 2*time.Second)
	defer cancel()
	_, err = e.a.Trade.Refund(ctx, trade.RefundInput{MerchantID: o.MerchantID, TradeNo: o.TradeNo, Amount: yuan("10.00"),
		OutRefundNo: "R" + testutil.NewNo(), Source: model.RefundSourceMerchant})
	if err == nil {
		t.Fatal("锁被占用时不应发起退款")
	}
	// 持有者崩溃、租约到期：可以接管
	e.exec(`UPDATE trade_locks SET expires_at = now() - interval '1 second'`)
	if rf, err := e.refund(o, yuan("10.00")); err != nil || rf.Status != model.RefundSuccess {
		t.Fatalf("租约到期后应能退款：%v %+v", err, rf)
	}
	e.verifyLedger()
}
