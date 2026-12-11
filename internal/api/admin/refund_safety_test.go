package admin_test

import (
	"net/http"
	"testing"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/testutil"
)

// 问题 3：上游「异常」的退款转为异常待人工，后台列表 / 详情展示该状态，可以人工标记成功或确认失败（需 order.refund 权限、写审计）。
func TestRefundAbnormalResolveAPI(t *testing.T) {
	e := setup(t)
	m := testutil.NewMerchant(t, e.a.Pool)
	e.give(m.ID, 50_00)
	c, admin := e.super()
	ch := e.mockChannel(map[string]string{"refund_result": "abnormal"})
	o := testutil.NewPaidOrder(t, e.a.Pool, m.ID, func(o *model.Order) { o.ChannelID = ch.ID })

	r := c.post("/orders/"+o.TradeNo+"/refund", map[string]any{"amount": "4.00", "out_refund_no": "AB-0001"}).ok()
	no := r.str("refund.refund_no")
	if int16(r.num("refund.status")) != model.RefundAbnormal || e.merchant(m.ID).Balance != 46_00 {
		t.Fatalf("应为异常待人工且不补偿：%s 余额 %s", r.Raw, e.merchant(m.ID).Balance)
	}
	d := c.get("/refunds/" + no).ok()
	if d.str("refund.status_text") != "异常待人工" || !d.boolean("can_resolve") || d.boolean("can_sync") {
		t.Fatalf("详情：%s", d.Raw)
	}
	if l := c.get("/refunds?status=3&trade_no=" + o.TradeNo).ok(); l.num("total") != 1 {
		t.Fatalf("按状态筛选：%s", l.Raw)
	}
	if b := c.get("/badges").ok(); b.num("refunds") != 1 {
		t.Fatalf("待办角标应计入异常待人工：%s", b.Raw)
	}
	// 权限：只有查看权限的管理员不能处理
	e.as(e.newAdmin(model.PermOrderView)).post("/refunds/"+no+"/resolve", map[string]any{"result": "fail", "note": "x"}).fail(http.StatusForbidden, 0)
	// 入参校验
	c.post("/refunds/"+no+"/resolve", map[string]any{"result": "maybe", "note": "x"}).fail(http.StatusBadRequest, 0)
	c.post("/refunds/"+no+"/resolve", map[string]any{"result": "fail"}).fail(http.StatusBadRequest, 0)

	s := c.post("/refunds/"+no+"/resolve", map[string]any{"result": "fail", "note": "商户平台已关闭退款，资金退回商户号"}).ok()
	if int16(s.num("refund.status")) != model.RefundFailed || s.boolean("can_resolve") || e.merchant(m.ID).Balance != 50_00 {
		t.Fatalf("确认失败应补偿：%s 余额 %s", s.Raw, e.merchant(m.ID).Balance)
	}
	if logs := e.audits(admin.ID, "refund.resolve"); len(logs) != 1 || logs[0].Target != no {
		t.Fatalf("应写审计：%+v", logs)
	}
	// 已处理过的不能再处理
	c.post("/refunds/"+no+"/resolve", map[string]any{"result": "success", "note": "x"}).fail(http.StatusUnprocessableEntity, 0)

	r = c.post("/orders/"+o.TradeNo+"/refund", map[string]any{"amount": "4.00", "out_refund_no": "AB-0002"}).ok()
	s = c.post("/refunds/"+r.str("refund.refund_no")+"/resolve", map[string]any{"result": "success", "note": "上游核实买家已收到"}).ok()
	if int16(s.num("refund.status")) != model.RefundSuccess || e.merchant(m.ID).Balance != 46_00 {
		t.Fatalf("标记成功：%s 余额 %s", s.Raw, e.merchant(m.ID).Balance)
	}
	e.verify(m.ID)
}

// 问题 8（修复前失败：同一请求提交两次调了两次账）：后台调账以 request_id 幂等。
func TestBalanceAdjustIdempotent(t *testing.T) {
	e := setup(t)
	m := testutil.NewMerchant(t, e.a.Pool)
	admin := e.newAdmin(model.PermMerchantView, model.PermMerchantBalance)
	c := e.as(admin)
	path := "/merchants/" + id(m.ID) + "/balance"
	body := map[string]any{"direction": model.DirIncome, "amount": "10.00", "remark": "补偿", "request_id": "ADJ-REQ-0001"}
	r1 := c.post(path, body).ok()
	r2 := c.post(path, body).ok()
	if e.merchant(m.ID).Balance != 10_00 {
		t.Fatalf("重复提交只应调一次：%s", e.merchant(m.ID).Balance)
	}
	if r1.boolean("duplicate") || !r2.boolean("duplicate") || r2.num("record.id") != r1.num("record.id") || r2.str("balance") != "10.00" {
		t.Fatalf("重复请求应返回首次结果：%s / %s", r1.Raw, r2.Raw)
	}
	if logs := e.audits(admin.ID, "merchant.balance.adjust"); len(logs) != 1 {
		t.Fatalf("只应有一条审计：%d", len(logs))
	}
	// 同一请求号用于不同的调整：拒绝
	c.post(path, map[string]any{"direction": model.DirIncome, "amount": "20.00", "remark": "补偿", "request_id": "ADJ-REQ-0001"}).
		fail(http.StatusConflict, 0)
	// 失败的调账（余额不足）不占用请求号，可以用同一请求号重试
	neg := map[string]any{"direction": model.DirExpense, "amount": "30.00", "remark": "扣回", "request_id": "ADJ-REQ-0002"}
	c.post(path, neg).fail(http.StatusUnprocessableEntity, 0)
	neg["allow_negative"] = true
	c.post(path, neg).ok()
	if e.merchant(m.ID).Balance != -20_00 {
		t.Fatalf("余额：%s", e.merchant(m.ID).Balance)
	}
	// 不传 request_id：仍然可用（不做幂等）
	c.post(path, map[string]any{"direction": model.DirIncome, "amount": "1.00", "remark": "x"}).ok()
	e.verify(m.ID)
}
