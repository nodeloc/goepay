package admin_test

import (
	"testing"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/testutil"
)

// 回归（安全审查 B1）：冻结订单的退款只允许平台发起——商户接口 / 商户中心被拒绝之后，管理后台的退款入口必须照常可用：
// 不扣商户余额、订单保持冻结；全额退完后订单终结为已退款。
func TestRefundFrozenOrderByAdmin(t *testing.T) {
	e := setup(t)
	m := testutil.NewMerchant(t, e.a.Pool)
	e.give(m.ID, 50_00)
	c, _ := e.super()
	ch := e.mockChannel(nil)
	o := testutil.NewPaidOrder(t, e.a.Pool, m.ID, func(o *model.Order) { o.ChannelID = ch.ID })

	c.post("/orders/"+o.TradeNo+"/freeze", nil).ok()
	bal := e.merchant(m.ID).Balance
	r := c.post("/orders/"+o.TradeNo+"/refund", map[string]any{"amount": "3.00"}).ok()
	if int16(r.num("refund.status")) != model.RefundSuccess || r.str("refund.deduct_amount") != "0.00" {
		t.Fatalf("后台应可退款冻结订单且不扣余额：%s", r.Raw)
	}
	if cur := e.order(o.TradeNo); cur.Status != model.OrderFrozen || cur.Refunded != 3_00 || e.merchant(m.ID).Balance != bal {
		t.Fatalf("退款后订单应保持冻结：%+v 余额 %s", cur, e.merchant(m.ID).Balance)
	}
	c.post("/orders/"+o.TradeNo+"/refund", nil).ok()
	if cur := e.order(o.TradeNo); cur.Status != model.OrderRefunded || cur.Refunded != cur.PayAmount {
		t.Fatalf("全额退款后应终结为已退款：%+v", cur)
	}
	e.verify(m.ID)
}
