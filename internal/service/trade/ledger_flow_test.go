package trade_test

import (
	"strconv"
	"testing"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/trade"
)

// lines 汇总业务单号 bizNo（可限定业务类型）的全部凭证分录：科目代码 → 借方 − 贷方。
func (e *env) lines(bizNo, bizType string) map[string]int64 {
	e.t.Helper()
	rows, err := e.a.Pool.Query(e.ctx, `
		SELECT a.code, sum(l.debit - l.credit)::bigint
		FROM journal_entries je
		JOIN journal_lines l ON l.entry_id = je.id
		JOIN ledger_accounts a ON a.id = l.account_id
		WHERE je.biz_no = $1 AND ($2 = '' OR je.biz_type = $2)
		GROUP BY a.code`, bizNo, bizType)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var code string
		var v int64
		if err := rows.Scan(&code, &v); err != nil {
			e.t.Fatal(err)
		}
		if v != 0 {
			out[code] = v
		}
	}
	if err := rows.Err(); err != nil {
		e.t.Fatal(err)
	}
	return out
}

func (e *env) wantLines(bizNo, bizType string, want map[string]int64) {
	e.t.Helper()
	got := e.lines(bizNo, bizType)
	for k, v := range want {
		if v == 0 {
			delete(want, k)
		}
	}
	if len(got) != len(want) {
		e.t.Fatalf("%s %s 分录不符：得到 %v，期望 %v", bizType, bizNo, got, want)
	}
	for k, v := range want {
		if got[k] != v {
			e.t.Fatalf("%s %s 分录不符：得到 %v，期望 %v", bizType, bizNo, got, want)
		}
	}
}

func (e *env) avail() string    { return "M:" + itoa(e.m.ID) + ":AVAIL" }
func (e *env) frozen() string   { return "M:" + itoa(e.m.ID) + ":FROZEN" }
func (e *env) clearing() string { return "CH:" + strconv.FormatInt(e.ch.ID, 10) + ":CLEARING" }

// 平台代收：借 通道待清算（实付）/ 贷 商户可用余额（实收）/ 贷 订单手续费收入；退款按比例冲回。
func TestLedgerOrderPlatform(t *testing.T) {
	e := newEnv(t, func(c *model.Channel) { c.RateBP = 9800 })
	o := e.paid(10000)
	e.wantLines(o.TradeNo, model.BalOrderIncome, map[string]int64{
		e.clearing(): 10000, e.avail(): -9800, model.AcctIncOrderFee: -200,
	})
	rf, err := e.refund(o.TradeNo, 5000, "")
	if err != nil {
		t.Fatal(err)
	}
	e.wantLines(rf.RefundNo, model.BalRefund, map[string]int64{
		e.clearing(): -5000, e.avail(): int64(rf.DeductAmount), model.AcctIncOrderFee: 5000 - int64(rf.DeductAmount),
	})
	e.verifyLedger()
}

// 余额充值：与订单入账同样的三行分录，业务类型为 recharge。
func TestLedgerRecharge(t *testing.T) {
	e := newEnv(t, func(c *model.Channel) { c.RateBP = 9900 })
	r := e.order(5000, func(in *trade.CreateOrderInput) {
		in.BizType, in.OutTradeNo, in.NotifyURL, in.ReturnURL = model.BizRecharge, "", "", ""
	})
	if _, err := e.a.Trade.MarkPaid(e.ctx, r.TradeNo, channel.PaidInfo{APITradeNo: "R1", Amount: 5000}); err != nil {
		t.Fatal(err)
	}
	e.wantLines(r.TradeNo, model.BalRecharge, map[string]int64{
		e.clearing(): 5000, e.avail(): -4950, model.AcctIncOrderFee: -50,
	})
	e.verifyLedger()
}

// 直清：货款不经平台，只记「借 商户可用余额 / 贷 订单手续费收入」；全额退款时退回服务费。
func TestLedgerOrderDirect(t *testing.T) {
	e := newEnv(t, func(c *model.Channel) { c.Mode, c.RateBP = model.ChannelModeDirect, 9900 })
	e.give(100) // 直清通道下单要求余额够付服务费
	o := e.paid(10000)
	e.wantLines(o.TradeNo, model.BalOrderFee, map[string]int64{e.avail(): 100, model.AcctIncOrderFee: -100})
	if _, err := e.refund(o.TradeNo, 10000, ""); err != nil {
		t.Fatal(err)
	}
	// 订单号下的全部凭证合计：服务费收了又退，净额为 0
	if got := e.lines(o.TradeNo, ""); len(got) != 0 {
		t.Fatalf("直清全额退款后应无净额：%v", got)
	}
	e.verifyLedger()
}

// 冻结 / 解冻在商户可用余额与冻结款之间划转；冻结期间的退款从冻结款中扣。
func TestLedgerFreeze(t *testing.T) {
	e := newEnv(t, func(c *model.Channel) { c.RateBP = 9800 })
	o := e.paid(10000)
	if err := e.a.Trade.Freeze(e.ctx, o.TradeNo); err != nil {
		t.Fatal(err)
	}
	e.wantLines(o.TradeNo, model.BalOrderFreeze, map[string]int64{e.avail(): 9800, e.frozen(): -9800})
	e.verifyLedger()
	rf, err := e.refund(o.TradeNo, 3000, "", byAdmin)
	if err != nil {
		t.Fatal(err)
	}
	// 退 30.00：冻结款按「实收 − 已退」重算后扣减（超出实收的部分冲减手续费收入），不动可用余额
	got := e.lines(rf.RefundNo, model.BalRefund)
	if got[e.clearing()] != -3000 || got[e.frozen()] <= 0 || got[e.frozen()]+got[model.AcctIncOrderFee] != 3000 || got[e.avail()] != 0 {
		t.Fatalf("冻结订单退款分录不符：%v", got)
	}
	e.verifyLedger()
	if err := e.a.Trade.Unfreeze(e.ctx, o.TradeNo); err != nil {
		t.Fatal(err)
	}
	if left := e.lines(o.TradeNo, "")[e.frozen()] + e.lines(rf.RefundNo, "")[e.frozen()]; left != 0 {
		t.Fatalf("解冻后冻结款应清零：%d", left)
	}
	if e.balance() != 6800 {
		t.Fatalf("解冻应退回 实收 − 已退：%s", e.balance())
	}
	e.verifyLedger()
}
