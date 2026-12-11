package growth_test

import (
	"testing"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/growth"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
)

func openDeposit(e *env, required, rate string) {
	e.conf(map[string]string{sysconf.KeyDepositOpen: "1", sysconf.KeyDepositDefaultRequired: required, sysconf.KeyDepositOrderRateBP: rate})
}

func TestDepositOrderHold(t *testing.T) {
	e := newEnv(t)
	openDeposit(e, "15.00", "10.00")
	m := e.merchant()

	// 每笔商户实收 100 元，按 10% 划入，直到缴足 15 元
	o1 := e.paid(m.ID, 10100, 10000)
	if got := e.balance(m.ID); got != 9000 {
		t.Fatalf("第一笔入账后余额应为 90.00，实际 %s", got)
	}
	e.paid(m.ID, 10100, 10000)
	if got := e.balance(m.ID); got != 9000+9500 {
		t.Fatalf("第二笔只应补足缺口 5.00，余额 %s", got)
	}
	e.paid(m.ID, 10100, 10000)
	if got := e.balance(m.ID); got != 9000+9500+10000 {
		t.Fatalf("缴足后不再划转，余额 %s", got)
	}
	v, err := e.g.Deposit(e.ctx, m.ID)
	if err != nil || v.Balance != 1500 || v.Shortfall != 0 || v.Required != 1500 || v.Custom {
		t.Fatalf("保证金状态：%+v %v", v, err)
	}
	recs, total, err := store.DepositRecordList(e.ctx, e.a.Pool, store.DepositRecordFilter{MerchantID: m.ID}, store.Page{})
	if err != nil || total != 2 || recs[1].TradeNo != o1.TradeNo || recs[1].BizType != model.DepOrderHold {
		t.Fatalf("保证金流水：%+v %v", recs, err)
	}
	if n := len(e.records(m.ID, model.BalDepositIn)); n != 2 {
		t.Fatalf("划入保证金的余额流水 %d 条", n)
	}
	e.verify(m.ID)

	// 测试支付、余额充值订单不划转
	e.conf(map[string]string{sysconf.KeyDepositDefaultRequired: "100.00"})
	before := e.balance(m.ID)
	e.paid(m.ID, 1000, 1000, func(o *model.Order) { o.BizType = model.BizRecharge })
	if got := e.balance(m.ID); got != before+1000 {
		t.Fatalf("充值订单不应划转保证金：%s", got)
	}

	// 单独设置额度为 0 的商户不需要保证金
	zero := money.Amount(0)
	if _, err := e.g.SetDepositRequired(e.ctx, m.ID, &zero); err != nil {
		t.Fatal(err)
	}
	before = e.balance(m.ID)
	e.paid(m.ID, 1000, 1000)
	if got := e.balance(m.ID); got != before+1000 {
		t.Fatalf("额度为 0 时不划转：%s", got)
	}
	e.verify(m.ID)
}

func TestDepositPayAndOps(t *testing.T) {
	e := newEnv(t)
	m := e.merchant()
	e.give(m.ID, 10000)
	pay := func(amount money.Amount, key string) (*model.DepositRecord, bool, error) {
		return e.g.PayDeposit(e.ctx, growth.DepositPayInput{MerchantID: m.ID, Amount: amount, RequestID: key})
	}
	_, _, err := pay(100, rid("d"))
	wantBiz(t, err, model.CodeFeatureClosed)

	openDeposit(e, "50.00", "0")
	_, _, err = pay(5001, rid("d"))
	wantStatus(t, err, 422) // 超过缺口
	key := rid("d")
	errs := parallel(8, func(int) error {
		_, _, err := e.g.PayDeposit(bg(), growth.DepositPayInput{MerchantID: m.ID, Amount: 3000, RequestID: key})
		return err
	})
	for _, err := range errs {
		if err != nil {
			if be, ok := model.AsBizError(err); !ok || be.HTTPStatus != 409 {
				t.Fatalf("意外错误：%v", err)
			}
		}
	}
	if got := e.balance(m.ID); got != 7000 {
		t.Fatalf("重复提交只扣一次，余额 %s", got)
	}
	if _, replayed, err := pay(3000, key); err != nil || !replayed {
		t.Fatalf("重放：%v %v", replayed, err)
	}
	_, _, err = pay(1000, key)
	wantBiz(t, err, model.CodeRequestReplay)
	if _, _, err := pay(2000, rid("d")); err != nil {
		t.Fatal(err)
	}
	_, _, err = pay(1, rid("d"))
	wantStatus(t, err, 422) // 已缴足

	// 扣罚：原因必填；钱归平台，余额不变
	_, err = e.g.DepositOp(e.ctx, growth.DepositOpInput{MerchantID: m.ID, Op: growth.DepositOpPenalty, Amount: 1000, Operator: "admin"})
	wantStatus(t, err, 400)
	if _, err := e.g.DepositOp(e.ctx, growth.DepositOpInput{MerchantID: m.ID, Op: growth.DepositOpPenalty, Amount: 1000, Reason: "违规", Operator: "admin"}); err != nil {
		t.Fatal(err)
	}
	if got := e.balance(m.ID); got != 5000 {
		t.Fatalf("扣罚不应影响余额：%s", got)
	}
	// 抵扣欠款：余额不为负时拒绝
	_, err = e.g.DepositOp(e.ctx, growth.DepositOpInput{MerchantID: m.ID, Op: growth.DepositOpOffset, Reason: "抵扣", Operator: "admin"})
	wantStatus(t, err, 422)
	// 后台把余额扣成 -12 元后抵扣：只补到 0
	if _, err := e.a.Ledger.ChangeAuto(e.ctx, ledgerExpense(m.ID, 6200)); err != nil {
		t.Fatal(err)
	}
	rec, err := e.g.DepositOp(e.ctx, growth.DepositOpInput{MerchantID: m.ID, Op: growth.DepositOpOffset, Reason: "抵扣退款欠款", Operator: "admin"})
	if err != nil || rec.Amount != 1200 {
		t.Fatalf("抵扣：%+v %v", rec, err)
	}
	if got := e.balance(m.ID); got != 0 {
		t.Fatalf("抵扣后余额应为 0，实际 %s", got)
	}
	// 退还：超过余额拒绝；退还后应缴额度下调到剩余金额
	_, err = e.g.DepositOp(e.ctx, growth.DepositOpInput{MerchantID: m.ID, Op: growth.DepositOpRefund, Amount: 99999, Reason: "退还", Operator: "admin"})
	wantStatus(t, err, 422)
	if _, err := e.g.DepositOp(e.ctx, growth.DepositOpInput{MerchantID: m.ID, Op: growth.DepositOpRefund, Amount: 2000, Reason: "清退", Operator: "admin"}); err != nil {
		t.Fatal(err)
	}
	v, _ := e.g.Deposit(e.ctx, m.ID)
	if v.Balance != 800 || v.Required != 800 || !v.Custom || e.balance(m.ID) != 2000 {
		t.Fatalf("退还后：%+v 余额 %s", v, e.balance(m.ID))
	}
	e.verify(m.ID)
}

// 保证金未缴足时关闭结算与代付，缴足后恢复；管理员手动关闭的开关不会被恢复。
func TestDepositGate(t *testing.T) {
	e := newEnv(t)
	openDeposit(e, "20.00", "0")
	e.conf(map[string]string{sysconf.KeyDepositRequireSettle: "1"})
	m := e.merchant(func(m *model.Merchant) { m.TransferEnabled = true })
	manual := e.merchant(func(m *model.Merchant) { m.SettleStatus = model.StatusOff })
	e.give(m.ID, 5000)

	if _, err := e.g.ReconcileGates(e.ctx, 0); err != nil {
		t.Fatal(err)
	}
	mm := e.get(m.ID)
	if mm.SettleStatus != model.StatusOff || mm.TransferEnabled || mm.PayStatus != model.StatusOn {
		t.Fatalf("未缴足应关闭结算与代付：%+v", mm)
	}
	if gates, _ := e.g.Gates(e.ctx, m.ID); len(gates) != 2 || gates[0].Reason != model.GateReasonDeposit {
		t.Fatalf("门禁记录：%+v", gates)
	}
	if _, _, err := e.g.PayDeposit(e.ctx, growth.DepositPayInput{MerchantID: m.ID, Amount: 2000, RequestID: rid("d")}); err != nil {
		t.Fatal(err)
	}
	// PayDeposit 之后立即对账
	mm = e.get(m.ID)
	if mm.SettleStatus != model.StatusOn || !mm.TransferEnabled {
		t.Fatalf("缴足后应恢复：%+v", mm)
	}
	if gates, _ := e.g.Gates(e.ctx, m.ID); len(gates) != 0 {
		t.Fatalf("门禁记录应清除：%+v", gates)
	}
	// 规则关闭后全量对账：手动关闭的不被打开
	e.conf(map[string]string{sysconf.KeyDepositRequireSettle: "0"})
	if _, err := e.g.ReconcileGates(e.ctx, 0); err != nil {
		t.Fatal(err)
	}
	if mm := e.get(manual.ID); mm.SettleStatus != model.StatusOff {
		t.Fatal("管理员手动关闭的结算开关不应被恢复")
	}
	// 再跑一次没有变化
	if n, err := e.g.ReconcileGates(e.ctx, 0); err != nil || n != 0 {
		t.Fatalf("幂等：n=%d err=%v", n, err)
	}
}
