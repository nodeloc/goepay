package gateway_test

import (
	"net/http"
	"testing"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/trade"
)

// paidOrder 走 V2 下单 + 上游通知，得到一笔已支付订单的平台订单号。
func (e *env) paidOrder(money string) string {
	e.t.Helper()
	p := e.orderParams(money)
	p["method"] = "web"
	r := e.v2("/api/pay/create", p)
	wantCode(e.t, r, 0, "")
	no := r.str("trade_no")
	o := e.order(no)
	if up := e.upstream(no, o.PayAmount); up.Body != "success" {
		e.t.Fatalf("上游通知失败：%s", up.Body)
	}
	return no
}

// 回归（安全审查 B1）：冻结中的订单不能通过商户接口退款（V1 的 /api.php?act=refund 与 V2 的 /api/pay/refund）。
// 冻结订单的退款不扣商户余额、也不检查余额，修复前商户可以借此让平台垫付退款；管理后台的退款不受影响。
func TestFrozenOrderRefundRejectedOnMerchantAPI(t *testing.T) {
	e := newEnv(t)
	no := e.paidOrder("10.00")
	if err := e.a.Trade.Freeze(e.ctx, no); err != nil {
		t.Fatal(err)
	}
	bal := e.balance(e.m.ID)

	wantCode(t, e.api(http.MethodPost, "refund", map[string]string{"trade_no": no, "money": "1.00"}), -1, "冻结")
	wantCode(t, e.v2("/api/pay/refund", map[string]string{"trade_no": no, "money": "1.00", "out_refund_no": "FZ-" + no}), -1, "冻结")
	if o := e.order(no); o.Refunded != 0 || o.Status != model.OrderFrozen || e.balance(e.m.ID) != bal {
		t.Fatalf("被拒绝的退款不应改变订单与余额：%+v", o)
	}
	if n := e.count(`SELECT count(*) FROM refunds WHERE trade_no = $1`, no); n != 0 {
		t.Fatalf("不应生成退款单：%d", n)
	}

	// 管理后台发起的退款照常受理
	rf, err := e.a.Trade.Refund(e.ctx, trade.RefundInput{TradeNo: no, Amount: 300, Source: model.RefundSourceAdmin, Operator: "admin"})
	if err != nil || rf.Status != model.RefundSuccess || rf.DeductAmount != 0 {
		t.Fatalf("管理后台应可退款冻结订单：%v %+v", err, rf)
	}
	// 解冻后商户接口恢复可用
	if err := e.a.Trade.Unfreeze(e.ctx, no); err != nil {
		t.Fatal(err)
	}
	wantCode(t, e.v2("/api/pay/refund", map[string]string{"trade_no": no, "money": "1.00", "out_refund_no": "FZ2-" + no}), 0, "退款成功")
	e.verifyLedger(e.m.ID)
}
