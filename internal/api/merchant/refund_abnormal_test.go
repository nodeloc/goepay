package merchant_test

import (
	"testing"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/testutil"
)

// 问题 3：平台内部的「异常待人工」退款对商户按处理中展示（状态码与筛选），不暴露内部原因。
func TestRefundAbnormalShownAsProcessing(t *testing.T) {
	e := setup(t)
	m := e.newMerchant()
	ch := testutil.NewChannel(t, e.a.Pool)
	o := testutil.NewPaidOrder(t, e.a.Pool, m.ID, func(o *model.Order) { o.ChannelID = ch.ID })
	rf := testutil.NewRefund(t, e.a.Pool, o, 100, func(r *model.Refund) {
		r.Status, r.ErrMsg = model.RefundAbnormal, "退款异常：退回买家账户失败（内部原因）"
	})
	c := e.as(m)
	d := c.get("/refunds/" + rf.RefundNo).ok()
	if int16(d.num("refund.status")) != model.RefundProcessing || d.str("refund.err_msg") != "" {
		t.Fatalf("异常待人工应按处理中展示且不带内部原因：%s", d.Raw)
	}
	if l := c.get("/refunds?status=0").ok(); l.num("total") != 1 || int16(l.num("items.0.status")) != model.RefundProcessing {
		t.Fatalf("按「处理中」筛选应包含异常待人工：%s", l.Raw)
	}
	if l := c.get("/refunds?status=3").ok(); l.num("total") != 0 {
		t.Fatalf("内部状态不对商户公开：%s", l.Raw)
	}
}
