package merchant_test

import (
	"encoding/csv"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/account"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
)

// 越权访问：商户 A 拿商户 B 的订单号 / 退款号 / 结算单 ID / 代付单号 / 投诉 ID / 域名 ID 访问，
// 一律与「不存在」返回同样的 404，写操作不产生任何效果。
func TestCrossMerchantIsolation(t *testing.T) {
	e := setup(t)
	a := e.newMerchant()
	b := e.newMerchant(func(m *model.Merchant) { m.TransferEnabled = true })
	ch := testutil.NewChannel(t, e.a.Pool)
	e.give(b.ID, 100_00)

	bo := testutil.NewPaidOrder(t, e.a.Pool, b.ID, func(o *model.Order) { o.ChannelID = ch.ID })
	brf := testutil.NewRefund(t, e.a.Pool, bo, 100)
	bst := testutil.NewSettlement(t, e.a.Pool, b.ID, 500)
	btr := testutil.NewTransfer(t, e.a.Pool, b.ID, ch.ID, 300)
	bcp := &model.Complaint{ChannelID: ch.ID, MerchantID: b.ID, TradeNo: bo.TradeNo, ThirdID: "MOCKC0001", Title: "付款后未收到商品", Content: "申请退款"}
	if _, err := store.ComplaintUpsert(e.ctx, e.a.Pool, bcp); err != nil {
		t.Fatal(err)
	}
	bdm := &model.MerchantDomain{MerchantID: b.ID, Domain: "b-shop.example.com", Status: model.DomainApproved}
	if err := store.DomainInsert(e.ctx, e.a.Pool, bdm); err != nil {
		t.Fatal(err)
	}
	if _, err := store.NotifyTaskInsert(e.ctx, e.a.Pool, bo.TradeNo, b.ID, e.a.Now()); err != nil {
		t.Fatal(err)
	}

	ca := e.as(a)
	cb := e.as(b)
	cid := strconv.FormatInt(bcp.ID, 10)
	sid := strconv.FormatInt(bst.ID, 10)

	// B 自己都能访问
	for _, p := range []string{
		"/orders/" + bo.TradeNo, "/refunds/" + brf.RefundNo, "/settlements/" + sid, "/transfers/" + btr.BizNo, "/complaints/" + cid,
	} {
		cb.get(p).ok().noSecrets(testutil.TestAPIKey)
	}

	// A 访问 B 的资源：与不存在的资源返回完全相同的响应
	pairs := [][2]string{
		{"/orders/" + bo.TradeNo, "/orders/2099010100000000001"},
		{"/refunds/" + brf.RefundNo, "/refunds/2099010100000000002"},
		{"/settlements/" + sid, "/settlements/987654321"},
		{"/transfers/" + btr.BizNo, "/transfers/2099010100000000003"},
		{"/complaints/" + cid, "/complaints/987654321"},
	}
	for _, p := range pairs {
		got := ca.get(p[0]).fail(http.StatusNotFound, 0)
		want := ca.get(p[1]).fail(http.StatusNotFound, 0)
		if string(got.Raw) != string(want.Raw) {
			t.Fatalf("%s：越权访问与不存在的响应应一致\n  越权：%s\n  不存在：%s", p[0], got.Raw, want.Raw)
		}
	}
	// 非法的路径参数同样是 404
	ca.get("/complaints/abc").fail(http.StatusNotFound, 0)
	ca.get("/settlements/-1").fail(http.StatusNotFound, 0)
	ca.get("/orders/"+strings.Repeat("9", 80)).fail(http.StatusNotFound, 0)

	// 写操作：即使密码正确也是 404，且不产生效果
	ca.post("/orders/"+bo.TradeNo+"/refund", map[string]any{"password": testPassword}).fail(http.StatusNotFound, 0)
	ca.post("/orders/"+bo.TradeNo+"/renotify", nil).fail(http.StatusNotFound, 0)
	ca.post("/transfers/"+btr.BizNo+"/query", nil).fail(http.StatusNotFound, 0)
	ca.post("/complaints/"+cid+"/reply", map[string]any{"content": "越权回复"}).fail(http.StatusNotFound, 0)
	ca.post("/complaints/"+cid+"/finish", nil).fail(http.StatusNotFound, 0)
	ca.del("/developer/domains/"+strconv.FormatInt(bdm.ID, 10)).fail(http.StatusNotFound, 0)

	if o, _ := store.OrderGet(e.ctx, e.a.Pool, bo.TradeNo); o.Refunded != 0 || o.Status != model.OrderPaid {
		t.Fatalf("越权退款不应改变订单：%+v", o)
	}
	if list, _ := store.RefundsByTradeNo(e.ctx, e.a.Pool, bo.TradeNo); len(list) != 1 {
		t.Fatalf("越权退款不应产生退款单，实际 %d 条", len(list))
	}
	if c, _ := store.ComplaintGet(e.ctx, e.a.Pool, bcp.ID); c.Status != model.ComplaintPending {
		t.Fatalf("越权操作不应改变投诉状态")
	}
	if rs, _ := store.ComplaintRepliesList(e.ctx, e.a.Pool, bcp.ID); len(rs) != 0 {
		t.Fatalf("越权回复不应落库")
	}
	if d, err := store.DomainGet(e.ctx, e.a.Pool, bdm.ID); err != nil || d.MerchantID != b.ID {
		t.Fatalf("越权删除域名不应生效")
	}
	if e.merchant(b.ID).Balance != 100_00 {
		t.Fatalf("越权操作不应影响对方余额")
	}

	// 列表：A 看不到 B 的任何数据，即使显式按 B 的单号过滤或试图传 merchant_id
	for _, p := range []string{
		"/orders", "/orders?trade_no=" + bo.TradeNo, "/orders?merchant_id=" + strconv.FormatInt(b.ID, 10),
		"/refunds", "/refunds?trade_no=" + bo.TradeNo, "/refunds?refund_no=" + brf.RefundNo,
		"/balance-records", "/balance-records?merchant_id=" + strconv.FormatInt(b.ID, 10),
		"/notify-tasks", "/notify-tasks?trade_no=" + bo.TradeNo,
		"/settlements", "/transfers", "/transfers?biz_no=" + btr.BizNo,
		"/complaints", "/complaints?trade_no=" + bo.TradeNo, "/developer/domains",
	} {
		r := ca.get(p).ok()
		if n := len(r.list("items")); n != 0 {
			t.Fatalf("GET %s：商户 A 不应看到商户 B 的数据（%d 条）：%s", p, n, r.Raw)
		}
		if strings.Contains(string(r.Raw), bo.TradeNo) || strings.Contains(string(r.Raw), btr.BizNo) {
			t.Fatalf("GET %s：响应中出现了其它商户的单号", p)
		}
	}
	if s := ca.get("/orders").ok(); s.num("summary.count") != 0 {
		t.Fatalf("合计不应包含其它商户的订单：%s", s.Raw)
	}
	// 导出同样只含自己的订单
	if csvBody := string(ca.get("/orders/export").Raw); strings.Contains(csvBody, bo.TradeNo) {
		t.Fatalf("导出中出现了其它商户的订单")
	}
	// 概览只统计自己的数据
	ov := ca.get("/overview").ok()
	if len(ov.list("recent_orders")) != 0 || ov.str("balance") != "0.00" {
		t.Fatalf("概览不应包含其它商户的数据：%s", ov.Raw)
	}

	// B 的列表里都有
	for _, p := range []string{"/orders", "/refunds", "/balance-records", "/notify-tasks", "/settlements", "/transfers", "/complaints", "/developer/domains"} {
		if n := len(cb.get(p).ok().noSecrets(testutil.TestAPIKey).list("items")); n != 1 {
			t.Fatalf("GET %s：商户 B 应看到自己的 1 条数据，实际 %d", p, n)
		}
	}
}

func TestOrderListAndDetail(t *testing.T) {
	e := setup(t)
	m := e.newMerchant()
	ch := testutil.NewChannel(t, e.a.Pool)
	unpaid := testutil.NewOrder(t, e.a.Pool, m.ID, func(o *model.Order) {
		o.Name = "未支付商品"
		o.Amount, o.PayAmount, o.MerchantAmount = 500, 500, 500
	})
	paid := testutil.NewPaidOrder(t, e.a.Pool, m.ID, func(o *model.Order) {
		o.ChannelID, o.Name, o.Param = ch.ID, "已支付商品", "attach-1"
		o.Amount, o.PayAmount, o.MerchantAmount, o.Profit = 2000, 2000, 1900, 60
	})
	c := e.as(m)

	r := c.get("/orders").ok()
	if r.num("total") != 2 || len(r.list("items")) != 2 || r.num("page") != 1 {
		t.Fatalf("列表不正确：%s", r.Raw)
	}
	if r.num("summary.count") != 2 || r.str("summary.amount") != "25.00" {
		t.Fatalf("合计不正确：%s", r.Raw)
	}
	// 内部字段（平台利润、通道 ID、成本）不出现在商户响应里
	for _, k := range []string{`"profit"`, `"channel_id"`, `"cost_amount"`, `"merchant_id"`, `"ext"`} {
		if strings.Contains(string(r.Raw), k) {
			t.Fatalf("订单列表不应包含内部字段 %s：%s", k, r.Raw)
		}
	}

	// 过滤
	if n := len(c.get("/orders?status=1").ok().list("items")); n != 1 {
		t.Fatalf("按状态过滤应有 1 条，实际 %d", n)
	}
	if n := len(c.get("/orders?out_trade_no=" + unpaid.OutTradeNo).ok().list("items")); n != 1 {
		t.Fatalf("按商户订单号过滤应有 1 条，实际 %d", n)
	}
	if n := len(c.get("/orders?amount_min=10&amount_max=30").ok().list("items")); n != 1 {
		t.Fatalf("按金额区间过滤应有 1 条，实际 %d", n)
	}
	if n := len(c.get("/orders?name=" + "%E5%B7%B2%E6%94%AF%E4%BB%98").ok().list("items")); n != 1 {
		t.Fatalf("按商品名过滤应有 1 条，实际 %d", n)
	}
	if n := len(c.get("/orders?created_to=2001-01-01").ok().list("items")); n != 0 {
		t.Fatalf("时间范围之外不应有数据")
	}
	// 非法参数返回 400，而不是被悄悄忽略
	for _, q := range []string{
		"status=abc", "created_from=yesterday", "amount_min=1.234", "amount_min=5&amount_max=1",
		"trade_no=" + "%27%20OR%201%3D1", "created_from=2020-01-01&created_to=2024-01-01", "pay_type_id=-1",
	} {
		c.get("/orders?"+q).fail(http.StatusBadRequest, 0)
	}

	// 详情
	d := c.get("/orders/" + paid.TradeNo).ok().noSecrets(testutil.TestAPIKey)
	if d.str("order.trade_no") != paid.TradeNo || d.str("order.amount") != "20.00" || d.str("order.merchant_amount") != "19.00" ||
		d.str("fee_amount") != "1.00" || d.str("refundable") != "20.00" || !d.boolean("can_refund") || !d.boolean("can_renotify") ||
		d.str("order.pay_type") != "alipay" || d.str("order.param") != "attach-1" {
		t.Fatalf("订单详情不正确：%s", d.Raw)
	}
	if strings.Contains(string(d.Raw), `"profit"`) || strings.Contains(string(d.Raw), `"channel_id"`) {
		t.Fatalf("订单详情不应包含内部字段：%s", d.Raw)
	}
	u := c.get("/orders/" + unpaid.TradeNo).ok()
	if u.boolean("can_refund") || u.boolean("can_renotify") || u.str("refundable") != "0.00" || u.str("refund_disabled_reason") == "" {
		t.Fatalf("未支付订单不能退款 / 重发通知：%s", u.Raw)
	}
}

func TestOrderRefund(t *testing.T) {
	e := setup(t)
	m := e.newMerchant()
	ch := testutil.NewChannel(t, e.a.Pool)
	e.give(m.ID, 50_00)
	o := testutil.NewPaidOrder(t, e.a.Pool, m.ID, func(o *model.Order) { o.ChannelID = ch.ID })
	unpaid := testutil.NewOrder(t, e.a.Pool, m.ID)
	c := e.as(m)
	path := "/orders/" + o.TradeNo + "/refund"

	// 二次验证：缺密码 / 密码错误
	c.post(path, map[string]any{"amount": "3.00"}).fail(http.StatusBadRequest, 0)
	c.post(path, map[string]any{"amount": "3.00", "password": "wrong-password"}).fail(http.StatusUnprocessableEntity, account.CodeBadPassword)
	if e.audits(m.ID, account.ActionReauthFail) != 1 {
		t.Fatalf("二次验证失败应写入审计日志")
	}
	// 参数与状态校验
	c.post(path, map[string]any{"amount": "-1", "password": testPassword}).fail(http.StatusBadRequest, 0)
	c.post(path, map[string]any{"amount": "10.01", "password": testPassword}).fail(http.StatusUnprocessableEntity, 0)
	c.post(path, map[string]any{"amount": "1.234", "password": testPassword}).fail(http.StatusBadRequest, 0)
	c.post(path, map[string]any{"amount": "1.00", "password": testPassword, "reason": strings.Repeat("长", 201)}).fail(http.StatusBadRequest, 0)
	c.post("/orders/"+unpaid.TradeNo+"/refund", map[string]any{"password": testPassword}).fail(http.StatusUnprocessableEntity, 0)
	if e.merchant(m.ID).Balance != 50_00 {
		t.Fatalf("校验失败不应扣款")
	}

	// 部分退款
	r := c.post(path, map[string]any{"amount": "3.00", "password": testPassword, "reason": "买家申请", "out_refund_no": "MRF-0001"}).ok().noSecrets()
	if r.str("amount") != "3.00" || int16(r.num("status")) != model.RefundSuccess || r.str("out_refund_no") != "MRF-0001" ||
		int16(r.num("source")) != model.RefundSourceMerchant || r.str("trade_no") != o.TradeNo {
		t.Fatalf("退款响应不正确：%s", r.Raw)
	}
	if got := e.merchant(m.ID).Balance; got != 47_00 {
		t.Fatalf("退款后余额应为 47.00，实际 %s", got)
	}
	if e.audits(m.ID, account.ActionOrderRefund) != 1 {
		t.Fatalf("退款应写入审计日志")
	}
	// 同一退款单号幂等
	r2 := c.post(path, map[string]any{"amount": "3.00", "password": testPassword, "out_refund_no": "MRF-0001"}).ok()
	if r2.str("refund_no") != r.str("refund_no") || e.merchant(m.ID).Balance != 47_00 {
		t.Fatalf("重复的退款单号应返回同一退款单且不重复扣款")
	}

	// 不传金额 = 退剩余全部
	r3 := c.post(path, map[string]any{"password": testPassword}).ok()
	if r3.str("amount") != "7.00" {
		t.Fatalf("应退剩余的 7.00：%s", r3.Raw)
	}
	c.post(path, map[string]any{"password": testPassword}).fail(http.StatusUnprocessableEntity, 0)

	d := c.get("/orders/" + o.TradeNo).ok()
	if len(d.list("refunds")) != 2 || d.str("order.refunded") != "10.00" || int16(d.num("order.status")) != model.OrderRefunded || d.boolean("can_refund") {
		t.Fatalf("退款后的订单详情不正确：%s", d.Raw)
	}
	l := c.get("/refunds?trade_no=" + o.TradeNo).ok()
	if l.num("total") != 2 {
		t.Fatalf("退款列表应有 2 条：%s", l.Raw)
	}
	rd := c.get("/refunds/" + r.str("refund_no")).ok()
	if rd.str("refund.refund_no") != r.str("refund_no") || rd.str("order.trade_no") != o.TradeNo {
		t.Fatalf("退款详情不正确：%s", rd.Raw)
	}
	// 资金明细里有退款支出
	br := c.get("/balance-records?direction=2").ok()
	if br.num("total") != 2 || br.str("summary.expense") != "10.00" || br.str("summary.income") != "50.00" {
		t.Fatalf("资金明细不正确：%s", br.Raw)
	}
	c.get("/balance-records?direction=9").fail(http.StatusBadRequest, 0)
}

func TestOrderRefundSwitches(t *testing.T) {
	e := setup(t)
	ch := testutil.NewChannel(t, e.a.Pool)
	off := e.newMerchant(func(m *model.Merchant) { m.RefundEnabled = false })
	on := e.newMerchant()
	e.give(off.ID, 20_00)
	e.give(on.ID, 20_00)
	o1 := testutil.NewPaidOrder(t, e.a.Pool, off.ID, func(o *model.Order) { o.ChannelID = ch.ID })
	o2 := testutil.NewPaidOrder(t, e.a.Pool, on.ID, func(o *model.Order) { o.ChannelID = ch.ID })

	// 商户未开通退款
	c1 := e.as(off)
	c1.post("/orders/"+o1.TradeNo+"/refund", map[string]any{"password": testPassword}).fail(http.StatusUnprocessableEntity, 0)
	if d := c1.get("/orders/" + o1.TradeNo).ok(); d.boolean("can_refund") || d.str("refund_disabled_reason") == "" {
		t.Fatalf("未开通退款的商户 can_refund 应为 false：%s", d.Raw)
	}

	// 系统关闭商户自助退款
	e.conf(map[string]string{sysconf.KeyMerchantRefundOpen: "0"})
	c2 := e.as(on)
	c2.post("/orders/"+o2.TradeNo+"/refund", map[string]any{"password": testPassword}).fail(http.StatusUnprocessableEntity, 0)
	if c2.get("/orders/" + o2.TradeNo).ok().boolean("can_refund") {
		t.Fatalf("系统关闭自助退款后 can_refund 应为 false")
	}
	e.conf(map[string]string{sysconf.KeyMerchantRefundOpen: "1"})
	c2.post("/orders/"+o2.TradeNo+"/refund", map[string]any{"password": testPassword}).ok()

	// 余额不足
	poor := e.newMerchant()
	o3 := testutil.NewPaidOrder(t, e.a.Pool, poor.ID, func(o *model.Order) { o.ChannelID = ch.ID })
	e.as(poor).post("/orders/"+o3.TradeNo+"/refund", map[string]any{"password": testPassword}).
		fail(http.StatusUnprocessableEntity, model.CodeInsufficientBalance)
}

// 二次验证失败计入限速：连续输错后被锁定，正确的密码也不能通过；不影响登录会话。
func TestReauthLockout(t *testing.T) {
	e := setup(t)
	m := e.newMerchant()
	ch := testutil.NewChannel(t, e.a.Pool)
	e.give(m.ID, 20_00)
	o := testutil.NewPaidOrder(t, e.a.Pool, m.ID, func(o *model.Order) { o.ChannelID = ch.ID })
	c := e.as(m)
	path := "/orders/" + o.TradeNo + "/refund"

	for i := 0; i < 4; i++ {
		c.post("/developer/key/reveal", map[string]any{"password": "wrong-password"}).fail(http.StatusUnprocessableEntity, account.CodeBadPassword)
	}
	c.post(path, map[string]any{"password": "wrong-password"}).fail(http.StatusTooManyRequests, model.CodeLoginLocked)
	// 锁定期间正确的密码也被拒绝，且不会退款
	c.post(path, map[string]any{"password": testPassword}).fail(http.StatusTooManyRequests, model.CodeLoginLocked)
	c.post("/developer/key/reset", map[string]any{"password": testPassword}).fail(http.StatusTooManyRequests, model.CodeLoginLocked)
	if e.merchant(m.ID).Balance != 20_00 {
		t.Fatalf("锁定期间不应退款")
	}
	// 会话仍然有效（二次验证失败不是 401，不会把用户踢下线）
	c.get("/auth/session").ok()
	if e.audits(m.ID, account.ActionReauthFail) != 5 {
		t.Fatalf("二次验证失败应逐次写入审计日志，实际 %d", e.audits(m.ID, account.ActionReauthFail))
	}
	// 二次验证的锁定不影响重新登录
	e.client().post("/auth/login", map[string]any{"account": *m.Email, "password": testPassword}).ok()
}

func TestOrderRenotify(t *testing.T) {
	e := setup(t)
	m := e.newMerchant()
	paid := testutil.NewPaidOrder(t, e.a.Pool, m.ID)
	unpaid := testutil.NewOrder(t, e.a.Pool, m.ID)
	noURL := testutil.NewPaidOrder(t, e.a.Pool, m.ID, func(o *model.Order) { o.NotifyURL = "" })
	c := e.as(m)

	c.post("/orders/"+unpaid.TradeNo+"/renotify", nil).fail(http.StatusUnprocessableEntity, 0)
	c.post("/orders/"+noURL.TradeNo+"/renotify", nil).fail(http.StatusUnprocessableEntity, 0)
	c.post("/orders/"+paid.TradeNo+"/renotify", nil).ok()
	if _, err := store.NotifyTaskGetByTradeNo(e.ctx, e.a.Pool, paid.TradeNo); err != nil {
		t.Fatalf("重发通知后应存在回调任务：%v", err)
	}
	if e.audits(m.ID, account.ActionOrderRenotify) != 1 {
		t.Fatalf("重发通知应写入审计日志")
	}
	l := c.get("/notify-tasks?trade_no=" + paid.TradeNo).ok()
	if l.num("total") != 1 || l.str("items.0.trade_no") != paid.TradeNo {
		t.Fatalf("通知记录不正确：%s", l.Raw)
	}
	if d := c.get("/orders/" + paid.TradeNo).ok(); d.at("notify") == nil {
		t.Fatalf("订单详情应包含通知状态：%s", d.Raw)
	}
}

func TestOrderExport(t *testing.T) {
	e := setup(t)
	m := e.newMerchant()
	other := e.newMerchant()
	testutil.NewPaidOrder(t, e.a.Pool, m.ID, func(o *model.Order) { o.Name = "=HYPERLINK(\"http://evil.example.com\")"; o.Param = "@cmd" })
	testutil.NewOrder(t, e.a.Pool, m.ID, func(o *model.Order) { o.Name = "普通商品,带逗号" })
	hidden := testutil.NewPaidOrder(t, e.a.Pool, other.ID)
	c := e.as(m)

	r := c.get("/orders/export")
	if r.Status != http.StatusOK || !strings.HasPrefix(r.Header.Get("Content-Type"), "text/csv") ||
		!strings.Contains(r.Header.Get("Content-Disposition"), "attachment") {
		t.Fatalf("导出响应头不正确：%d %v", r.Status, r.Header)
	}
	if !strings.HasPrefix(string(r.Raw), "\xEF\xBB\xBF") {
		t.Fatalf("导出文件应带 UTF-8 BOM")
	}
	rows, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(string(r.Raw), "\xEF\xBB\xBF"))).ReadAll()
	if err != nil {
		t.Fatalf("导出内容不是合法 CSV：%v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("应为表头 + 2 行，实际 %d 行", len(rows))
	}
	body := string(r.Raw)
	if strings.Contains(body, hidden.TradeNo) {
		t.Fatalf("导出中出现了其它商户的订单")
	}
	// 防 CSV 注入：以 = @ 开头的单元格被加上单引号
	for _, row := range rows[1:] {
		for _, cell := range row {
			if cell != "" && strings.ContainsRune("=+@", rune(cell[0])) {
				t.Fatalf("单元格未做公式注入防护：%q", cell)
			}
		}
	}
	if !strings.Contains(body, "'=HYPERLINK") || !strings.Contains(body, "'@cmd") {
		t.Fatalf("危险单元格应加单引号前缀：%s", body)
	}
	if n := len(c.get("/orders/export?status=1").Raw); n == 0 {
		t.Fatalf("带过滤条件的导出应成功")
	}
	c.get("/orders/export?status=abc").fail(http.StatusBadRequest, 0)
	if e.audits(m.ID, "merchant.order.export") != 2 {
		t.Fatalf("导出应写入审计日志")
	}

	// 导出限速：每分钟 6 次
	for i := 0; i < 3; i++ {
		c.get("/orders/export")
	}
	c.get("/orders/export").fail(http.StatusTooManyRequests, 0)
}

func TestOverviewAndDict(t *testing.T) {
	e := setup(t)
	m := e.newMerchant()
	c := e.as(m)
	e.give(m.ID, 12_34)

	ov := c.get("/overview").ok().noSecrets(testutil.TestAPIKey)
	if ov.str("balance") != "12.34" || len(ov.list("trend")) != 7 || ov.at("today") == nil || ov.at("todo") == nil {
		t.Fatalf("概览不正确：%s", ov.Raw)
	}
	if len(c.get("/overview?days=30").ok().list("trend")) != 30 {
		t.Fatalf("days=30 时趋势应为 30 天")
	}
	// 统计部分缓存 30 秒；余额是实时的
	testutil.NewPaidOrder(t, e.a.Pool, m.ID)
	e.give(m.ID, 1_00)
	ov2 := c.get("/overview").ok()
	if ov2.str("balance") != "13.34" {
		t.Fatalf("余额应为实时值：%s", ov2.Raw)
	}
	if ov2.str("generated_at") != ov.str("generated_at") {
		t.Fatalf("30 秒内应命中缓存")
	}

	c.get("/announcements").ok()
	d := c.get("/dict").ok()
	for _, k := range []string{"order_status", "refund_status", "settle_type", "transfer_status", "complaint_status", "balance_biz_type", "pay_types"} {
		if len(d.list(k)) == 0 {
			t.Fatalf("字典缺少 %s：%s", k, d.Raw)
		}
	}
}
