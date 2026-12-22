package admin_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/api/admin"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/sign"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
)

// mockChannel 创建一个 mock 通道，cfg 为插件参数（明文 JSON；空表示默认行为）。
func (e *env) mockChannel(cfg map[string]string, opts ...func(*model.Channel)) *model.Channel {
	e.t.Helper()
	all := opts
	if len(cfg) > 0 {
		raw, _ := json.Marshal(cfg)
		all = append([]func(*model.Channel){func(c *model.Channel) { c.Config = string(raw) }}, opts...)
	}
	return testutil.NewChannel(e.t, e.a.Pool, all...)
}

func (e *env) order(no string) *model.Order {
	e.t.Helper()
	o, err := store.OrderGet(e.ctx, e.a.Pool, no)
	if err != nil {
		e.t.Fatalf("读取订单失败：%v", err)
	}
	return o
}

// skipIfNotImplemented 在交易核心尚未提供某能力（501）时跳过当前用例。
func (r *resp) skipIfNotImplemented() *resp {
	r.t.Helper()
	if r.Status == http.StatusNotImplemented {
		r.t.Skipf("交易核心尚未实现该能力：%s", r.Msg)
	}
	return r
}

// csv 断言响应是 CSV 下载并返回正文（去掉 BOM）。
func (r *resp) csv() string {
	r.t.Helper()
	if r.Status != http.StatusOK || !strings.HasPrefix(r.Header.Get("Content-Type"), "text/csv") ||
		!strings.Contains(r.Header.Get("Content-Disposition"), "attachment") {
		r.t.Fatalf("期望 CSV 下载，实际 HTTP %d %q：%s", r.Status, r.Header.Get("Content-Type"), r.Raw)
	}
	if !bytes.HasPrefix(r.Raw, []byte{0xEF, 0xBB, 0xBF}) {
		r.t.Fatalf("CSV 应以 UTF-8 BOM 开头")
	}
	return string(r.Raw[3:])
}

// ---------------------------------------------------------------- 订单

func TestOrderListAndDetail(t *testing.T) {
	e := setup(t)
	m := testutil.NewMerchant(t, e.a.Pool)
	other := testutil.NewMerchant(t, e.a.Pool)
	ch := e.mockChannel(nil)
	paid := testutil.NewPaidOrder(t, e.a.Pool, m.ID, func(o *model.Order) { o.ChannelID = ch.ID; o.Amount, o.PayAmount, o.MerchantAmount = 2000, 2000, 1900 })
	unpaid := testutil.NewOrder(t, e.a.Pool, m.ID)
	testutil.NewOrder(t, e.a.Pool, other.ID)
	c := e.as(e.newAdmin(model.PermOrderView))

	l := c.get("/orders").ok().lacks(testutil.TestAPIKey)
	if l.num("total") != 3 || len(l.list("items")) != 3 || l.at("summary") == nil || l.at("range.from") == nil {
		t.Fatalf("订单列表不符：%s", l.Raw)
	}
	if n := c.get("/orders?merchant_id=" + id(m.ID)).ok().num("total"); n != 2 {
		t.Fatalf("按商户筛选应有 2 条：%v", n)
	}
	if n := c.get("/orders?status=1").ok().num("total"); n != 1 {
		t.Fatalf("按状态筛选应有 1 条：%v", n)
	}
	one := c.get("/orders?trade_no=" + paid.TradeNo).ok()
	if one.num("total") != 1 || one.str("items.0.trade_no") != paid.TradeNo || one.str("items.0.amount") != "20.00" ||
		one.str("items.0.status_text") != "已支付" || one.str("items.0.channel_name") != ch.Name || one.str("items.0.refundable") != "20.00" {
		t.Fatalf("按订单号查询不符：%s", one.Raw)
	}
	// 统一搜索框：商户订单号、上游交易号
	if c.get("/orders?q="+unpaid.OutTradeNo).ok().str("items.0.trade_no") != unpaid.TradeNo {
		t.Fatal("q 应能按商户订单号找到订单")
	}
	if c.get("/orders?q=API"+paid.TradeNo).ok().str("items.0.trade_no") != paid.TradeNo {
		t.Fatal("q 应能按上游交易号找到订单")
	}
	if n := c.get("/orders?amount_min=15&amount_max=25").ok().num("total"); n != 1 {
		t.Fatalf("按金额区间筛选应有 1 条：%v", n)
	}
	c.get("/orders?amount_min=abc").fail(http.StatusBadRequest, 0)

	d := c.get("/orders/" + paid.TradeNo).ok().lacks(testutil.TestAPIKey)
	if d.str("order.trade_no") != paid.TradeNo || d.num("merchant.id") != float64(m.ID) || d.num("channel.id") != float64(ch.ID) ||
		len(d.list("timeline")) < 2 || !d.boolean("actions.refund") || d.boolean("actions.close") || d.str("pay_url") != "" {
		t.Fatalf("已支付订单详情不符：%s", d.Raw)
	}
	u := c.get("/orders/" + unpaid.TradeNo).ok()
	if !u.boolean("actions.close") || u.boolean("actions.refund") || u.str("pay_url") == "" {
		t.Fatalf("未支付订单详情不符：%s", u.Raw)
	}
	c.get("/orders/2099010100000000001").fail(http.StatusNotFound, 0)
	c.get("/orders/bad%20no").fail(http.StatusNotFound, 0)

	body := c.get("/orders/export?merchant_id=" + id(m.ID)).csv()
	if !strings.Contains(body, paid.TradeNo) || !strings.Contains(body, unpaid.TradeNo) || strings.Count(body, "\n") != 3 {
		t.Fatalf("导出内容不符：%s", body)
	}
}

func TestOrderRefund(t *testing.T) {
	e := setup(t)
	m := testutil.NewMerchant(t, e.a.Pool)
	ch := e.mockChannel(nil)
	e.give(m.ID, 50_00)
	o := testutil.NewPaidOrder(t, e.a.Pool, m.ID, func(o *model.Order) { o.ChannelID = ch.ID })
	admin := e.newAdmin(model.PermOrderView, model.PermOrderRefund)
	c := e.as(admin)
	path := "/orders/" + o.TradeNo + "/refund"

	// 只有查看权限不能退款
	e.as(e.newAdmin(model.PermOrderView)).post(path, map[string]any{"amount": "1.00"}).fail(http.StatusForbidden, 0)
	// 入参校验
	c.post(path, map[string]any{"amount": "-1"}).fail(http.StatusBadRequest, 0)
	c.post(path, map[string]any{"amount": "10.01"}).fail(http.StatusUnprocessableEntity, 0)
	c.post(path, map[string]any{"amount": "1.00", "no_deduct": true}).fail(http.StatusUnprocessableEntity, 0)
	c.post("/orders/2099010100000000001/refund", map[string]any{}).fail(http.StatusNotFound, 0)
	if e.merchant(m.ID).Balance != 50_00 {
		t.Fatal("被拒绝的退款不应扣款")
	}

	r := c.post(path, map[string]any{"amount": "3.00", "reason": "客服处理", "out_refund_no": "ARF-0001"}).skipIfNotImplemented().ok()
	if r.str("refund.amount") != "3.00" || int16(r.num("refund.status")) != model.RefundSuccess || int16(r.num("refund.source")) != model.RefundSourceAdmin {
		t.Fatalf("退款单不符：%s", r.Raw)
	}
	if e.merchant(m.ID).Balance != 47_00 {
		t.Fatalf("退款应从商户余额扣回 3.00，实际余额 %s", e.merchant(m.ID).Balance)
	}
	logs := e.audits(admin.ID, "order.refund")
	if len(logs) != 1 || logs[0].Target != o.TradeNo || !strings.Contains(string(logs[0].Detail), r.str("refund.refund_no")) {
		t.Fatalf("退款审计不符：%+v", logs)
	}
	// 同一退款单号重放：幂等，不重复扣款
	r2 := c.post(path, map[string]any{"amount": "3.00", "out_refund_no": "ARF-0001"}).ok()
	if r2.str("refund.refund_no") != r.str("refund.refund_no") || e.merchant(m.ID).Balance != 47_00 {
		t.Fatalf("重复提交应幂等：%s", r2.Raw)
	}
	// 不传金额 = 剩余全额
	c.post(path, nil).ok()
	if e.merchant(m.ID).Balance != 40_00 || e.order(o.TradeNo).Refunded != 10_00 {
		t.Fatalf("全额退款后余额应为 40.00：%s", e.merchant(m.ID).Balance)
	}
	e.verify(m.ID)

	l := c.get("/refunds?trade_no=" + o.TradeNo).ok()
	if l.num("total") != 2 || l.at("summary") == nil || l.str("items.0.status_text") != "退款成功" {
		t.Fatalf("退款列表不符：%s", l.Raw)
	}
	rd := c.get("/refunds/" + r.str("refund.refund_no")).ok()
	if rd.str("refund.refund_no") != r.str("refund.refund_no") || rd.str("order.trade_no") != o.TradeNo || rd.boolean("can_sync") {
		t.Fatalf("退款详情不符：%s", rd.Raw)
	}
	c.get("/refunds/2099010100000000001").fail(http.StatusNotFound, 0)
}

func TestRefundRejectedAndSync(t *testing.T) {
	e := setup(t)
	m := testutil.NewMerchant(t, e.a.Pool)
	e.give(m.ID, 50_00)
	c, _ := e.super()

	// 上游明确拒绝：失败信封里带着已置为失败的退款单，余额原样退回
	bad := e.mockChannel(map[string]string{"refund_result": "fail"})
	o1 := testutil.NewPaidOrder(t, e.a.Pool, m.ID, func(o *model.Order) { o.ChannelID = bad.ID })
	r := c.post("/orders/"+o1.TradeNo+"/refund", map[string]any{"amount": "2.00"}).skipIfNotImplemented()
	r.fail(http.StatusUnprocessableEntity, 0)
	if int16(r.num("refund.status")) != model.RefundFailed || e.merchant(m.ID).Balance != 50_00 {
		t.Fatalf("上游拒绝的退款应置失败并退回余额：%s 余额 %s", r.Raw, e.merchant(m.ID).Balance)
	}

	// 上游处理中：退款单保持处理中，手动同步后成功
	slow := e.mockChannel(map[string]string{"refund_result": "processing"})
	o2 := testutil.NewPaidOrder(t, e.a.Pool, m.ID, func(o *model.Order) { o.ChannelID = slow.ID })
	r = c.post("/orders/"+o2.TradeNo+"/refund", map[string]any{"amount": "4.00"}).ok()
	no := r.str("refund.refund_no")
	if int16(r.num("refund.status")) != model.RefundProcessing {
		t.Fatalf("退款应处于处理中：%s", r.Raw)
	}
	if !c.get("/refunds/" + no).ok().boolean("can_sync") {
		t.Fatal("处理中的退款应可同步")
	}
	if b := c.get("/badges").ok(); b.num("refunds") != 1 {
		t.Fatalf("待办角标应有 1 笔处理中的退款：%s", b.Raw)
	}
	s := c.post("/refunds/"+no+"/sync", nil).ok()
	if int16(s.num("refund.status")) != model.RefundSuccess || e.merchant(m.ID).Balance != 46_00 {
		t.Fatalf("同步后应退款成功：%s 余额 %s", s.Raw, e.merchant(m.ID).Balance)
	}
	e.verify(m.ID)
}

func TestOrderOperations(t *testing.T) {
	e := setup(t)
	m := testutil.NewMerchant(t, e.a.Pool)
	ch := e.mockChannel(nil)
	e.give(m.ID, 50_00)
	paid := testutil.NewPaidOrder(t, e.a.Pool, m.ID, func(o *model.Order) { o.ChannelID = ch.ID })
	unpaid := testutil.NewOrder(t, e.a.Pool, m.ID, func(o *model.Order) { o.ChannelID = ch.ID })
	admin := e.newAdmin(model.PermOrderView, model.PermOrderOperate)
	c := e.as(admin)

	// 冻结 / 解冻
	f := c.post("/orders/"+paid.TradeNo+"/freeze", nil).skipIfNotImplemented().ok()
	if int16(f.num("order.status")) != model.OrderFrozen || !f.boolean("actions.unfreeze") {
		t.Fatalf("冻结后订单状态不符：%s", f.Raw)
	}
	c.post("/orders/"+paid.TradeNo+"/freeze", nil).fail(http.StatusUnprocessableEntity, 0)
	u := c.post("/orders/"+paid.TradeNo+"/unfreeze", nil).ok()
	if int16(u.num("order.status")) != model.OrderPaid {
		t.Fatalf("解冻后订单状态不符：%s", u.Raw)
	}
	e.verify(m.ID)
	if len(e.audits(admin.ID, "order.freeze")) != 1 || len(e.audits(admin.ID, "order.unfreeze")) != 1 {
		t.Fatal("冻结 / 解冻应写审计")
	}
	// 时间线里能看到操作记录
	tl, _ := json.Marshal(c.get("/orders/" + paid.TradeNo).ok().list("timeline"))
	if !strings.Contains(string(tl), "operate") {
		t.Fatalf("时间线应包含后台操作：%s", tl)
	}

	// 关闭未支付订单
	cl := c.post("/orders/"+unpaid.TradeNo+"/close", nil).ok()
	if !cl.boolean("order.closed") || cl.str("order.status_text") != "已关闭" {
		t.Fatalf("关闭后订单不符：%s", cl.Raw)
	}
	c.post("/orders/"+paid.TradeNo+"/close", nil).fail(http.StatusUnprocessableEntity, 0)
	c.post("/orders/2099010100000000001/close", nil).fail(http.StatusNotFound, 0)

	// 更换通道：交易核心未提供该能力时返回 501
	other := e.mockChannel(nil)
	open := testutil.NewOrder(t, e.a.Pool, m.ID, func(o *model.Order) { o.ChannelID = ch.ID })
	cc := c.post("/orders/"+open.TradeNo+"/channel", map[string]any{"channel_id": other.ID})
	if cc.Status == http.StatusNotImplemented {
		if cc.Code != model.CodeNotImplemented || c.get("/orders/"+open.TradeNo).ok().boolean("actions.change_channel") {
			t.Fatalf("未实现时应返回 501 且详情里不提供该操作：%s", cc.Raw)
		}
	} else if cc.ok(); e.order(open.TradeNo).ChannelID != other.ID {
		t.Fatal("更换通道未生效")
	}
}

func TestOrderSyncAndRenotify(t *testing.T) {
	e := setup(t)
	ms := testutil.NewMerchantServer(t)
	m := testutil.NewMerchant(t, e.a.Pool)
	ch := e.mockChannel(map[string]string{"query_paid": "1"})
	o := testutil.NewOrder(t, e.a.Pool, m.ID, func(o *model.Order) { o.ChannelID = ch.ID; o.NotifyURL = ms.NotifyURL() })
	admin := e.newAdmin(model.PermOrderView, model.PermOrderOperate)
	c := e.as(admin)

	// 补单：上游查询为已支付 → 订单入账
	s := c.post("/orders/"+o.TradeNo+"/sync", nil).skipIfNotImplemented().ok()
	if int16(s.num("order.status")) != model.OrderPaid || e.merchant(m.ID).Balance != 10_00 {
		t.Fatalf("补单后应已支付并入账：%s 余额 %s", s.Raw, e.merchant(m.ID).Balance)
	}
	e.verify(m.ID)
	if len(e.audits(admin.ID, "order.sync")) != 1 {
		t.Fatal("补单应写审计")
	}

	// 通知记录 + 重发
	l := c.get("/notify-tasks?trade_no=" + o.TradeNo).ok()
	if l.num("total") != 1 {
		t.Fatalf("应有 1 条通知记录：%s", l.Raw)
	}
	taskID := int64(l.num("items.0.id"))
	c.post("/orders/"+o.TradeNo+"/renotify", nil).ok()
	c.post("/notify-tasks/"+id(taskID)+"/resend", nil).ok()
	c.post("/notify-tasks/999999999/resend", nil).fail(http.StatusNotFound, 0)
	if len(e.audits(admin.ID, "order.renotify")) != 2 {
		t.Fatal("重发通知应写审计")
	}
	if d := c.get("/orders/" + o.TradeNo).ok(); d.at("notify") == nil || !d.boolean("actions.renotify") {
		t.Fatalf("订单详情应带通知任务：%s", d.Raw)
	}

	// 批量重发已放弃的通知
	if _, err := e.a.Pool.Exec(e.ctx, `UPDATE notify_tasks SET status = $2 WHERE id = $1`, taskID, model.NotifyAbandoned); err != nil {
		t.Fatal(err)
	}
	b := c.post("/notify-tasks/resend-failed", nil).ok()
	if b.num("resent") != 1 || b.num("failed") != 0 {
		t.Fatalf("批量重发结果不符：%s", b.Raw)
	}
	if n := c.get("/notify-tasks?status=2").ok().num("total"); n != 0 {
		t.Fatalf("重发后不应再有已放弃的通知：%v", n)
	}
}

// ---------------------------------------------------------------- 商户

func TestMerchantCRUD(t *testing.T) {
	e := setup(t)
	g := testutil.NewGroup(t, e.a.Pool)
	admin := e.newAdmin(model.PermMerchantView, model.PermMerchantEdit)
	c := e.as(admin)
	viewer := e.as(e.newAdmin(model.PermMerchantView))

	// 新增：密钥明文只返回这一次
	r := c.post("/merchants", map[string]any{
		"email": "New.Shop@Example.com", "password": "Init-Passw0rd", "group_id": g.ID, "settle_account": "shop@example.com",
		"settle_name": "测试店铺", "pay_min": "1.00", "remark": "测试新增",
	}).ok()
	mid := int64(r.num("merchant.id"))
	key := r.str("api_key")
	if len(key) < 32 || r.str("merchant.email") != "new.shop@example.com" || r.str("merchant.group_name") != g.Name ||
		r.str("merchant.pay_min") != "1.00" || !r.boolean("merchant.has_password") || !r.boolean("merchant.has_key") {
		t.Fatalf("新增商户响应不符：%s", r.Raw)
	}
	m := e.merchant(mid)
	if m.APIKey == key || m.APIKey == "" {
		t.Fatal("API 密钥应加密落库")
	}
	if got, err := e.a.Secret.Open(m.APIKey); err != nil || got != key {
		t.Fatalf("落库的密钥应能解密为返回的明文：%v", err)
	}
	if ok, _ := auth.VerifyPassword(m.PasswordHash, "Init-Passw0rd", ""); !ok {
		t.Fatal("初始登录密码未生效")
	}
	if len(e.audits(admin.ID, "merchant.create")) != 1 {
		t.Fatal("新增商户应写审计")
	}
	// 邮箱重复、非法入参、无权限
	c.post("/merchants", map[string]any{"email": "new.shop@example.com"}).fail(http.StatusConflict, 0)
	c.post("/merchants", map[string]any{"email": "not-an-email"}).fail(http.StatusBadRequest, 0)
	c.post("/merchants", map[string]any{"group_id": 999999}).fail(http.StatusNotFound, 0)
	viewer.post("/merchants", map[string]any{"email": "x@example.com"}).fail(http.StatusForbidden, 0)

	// 列表与详情都不回显密钥、口令哈希
	l := viewer.get("/merchants?keyword=new.shop").ok().lacks(key, m.APIKey, m.PasswordHash, "password_hash", "api_key\"")
	if l.num("total") != 1 || l.at("summary") == nil {
		t.Fatalf("商户列表不符：%s", l.Raw)
	}
	d := viewer.get("/merchants/"+id(mid)).ok().lacks(key, m.APIKey, m.PasswordHash)
	if d.num("merchant.id") != float64(mid) || d.str("api_key_masked") == "" || strings.Contains(d.str("api_key_masked"), key) ||
		d.at("stats.today") == nil || d.at("balance_records") != nil {
		t.Fatalf("商户详情不符：%s", d.Raw)
	}
	viewer.get("/merchants/999999999").fail(http.StatusNotFound, 0)

	// 编辑
	u := c.put("/merchants/"+id(mid), map[string]any{"remark": "已核实", "transfer_enabled": false, "pay_min": nil, "fee_mode": 1}).ok()
	if u.str("remark") != "已核实" || u.boolean("transfer_enabled") || u.at("pay_min") != nil || int16(u.num("fee_mode")) != model.FeeModeBuyer {
		t.Fatalf("编辑商户响应不符：%s", u.Raw)
	}
	// 打开代付属于「商户安全设置」：只有 merchant.edit 不行（详见 merchant_security_test.go）
	c.put("/merchants/"+id(mid), map[string]any{"transfer_enabled": true}).fail(http.StatusForbidden, 0)
	c.put("/merchants/"+id(mid), map[string]any{}).fail(http.StatusBadRequest, 0)
	c.put("/merchants/"+id(mid), map[string]any{"password": "Another-Passw0rd"}).fail(http.StatusBadRequest, 0)
	c.put("/merchants/"+id(mid), map[string]any{"key_type": 1}).fail(http.StatusBadRequest, 0) // 还没有公钥
	c.put("/merchants/"+id(mid), map[string]any{"status": 7}).fail(http.StatusBadRequest, 0)
	viewer.put("/merchants/"+id(mid), map[string]any{"remark": "x"}).fail(http.StatusForbidden, 0)

	// 封禁：商户的会话立即失效
	token, _, err := e.a.Auth.CreateSession(e.ctx, auth.Session{Kind: auth.KindMerchant, SubjectID: mid, Name: "m"})
	if err != nil {
		t.Fatal(err)
	}
	c.put("/merchants/"+id(mid), map[string]any{"status": model.MerchantBanned}).ok()
	if _, err := e.a.Auth.GetSession(e.ctx, auth.KindMerchant, token); err == nil {
		t.Fatal("封禁后商户会话应被吊销")
	}
	if n := viewer.get("/merchants?status=0").ok().num("total"); n != 1 {
		t.Fatalf("按状态筛选应有 1 个封禁商户：%v", n)
	}
	viewer.get("/merchants/" + id(mid) + "/logs?kind=all").ok()
}

func TestMerchantSecrets(t *testing.T) {
	e := setup(t)
	m := testutil.NewMerchant(t, e.a.Pool)
	admin := e.newAdmin(model.PermMerchantView, model.PermMerchantEdit, model.PermMerchantSecurity)
	c := e.as(admin)
	base := "/merchants/" + id(m.ID)
	me := map[string]any{"admin_password": testPassword}
	with := func(kv ...any) map[string]any {
		out := map[string]any{"admin_password": testPassword}
		for i := 0; i+1 < len(kv); i += 2 {
			out[kv[i].(string)] = kv[i+1]
		}
		return out
	}

	// 重置登录密码：随机生成并只返回一次；商户旧会话失效
	token, _, err := e.a.Auth.CreateSession(e.ctx, auth.Session{Kind: auth.KindMerchant, SubjectID: m.ID, Name: "m"})
	if err != nil {
		t.Fatal(err)
	}
	r := c.post(base+"/reset-password", me).ok()
	pw := r.str("password")
	if !r.boolean("generated") || len(pw) < 12 {
		t.Fatalf("重置密码响应不符：%s", r.Raw)
	}
	if ok, _ := auth.VerifyPassword(e.merchant(m.ID).PasswordHash, pw, ""); !ok {
		t.Fatal("新密码未生效")
	}
	if _, err := e.a.Auth.GetSession(e.ctx, auth.KindMerchant, token); err == nil {
		t.Fatal("重置密码后商户会话应被吊销")
	}
	r = c.post(base+"/reset-password", with("password", "Chosen-Passw0rd")).ok()
	if r.boolean("generated") || r.at("password") != nil {
		t.Fatalf("指定密码时不应回显：%s", r.Raw)
	}
	c.post(base+"/reset-password", with("password", "short")).fail(http.StatusBadRequest, 0)
	for _, l := range e.audits(admin.ID, "merchant.password.admin_reset") {
		if strings.Contains(string(l.Detail), pw) || strings.Contains(string(l.Detail), "Chosen-Passw0rd") {
			t.Fatalf("审计日志不应包含口令：%s", l.Detail)
		}
	}

	// 重置 API 密钥
	old := e.merchant(m.ID).APIKey
	k := c.post(base+"/reset-key", me).ok()
	key := k.str("api_key")
	if len(key) < 32 || key == testutil.TestAPIKey || k.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("重置密钥响应不符：%s", k.Raw)
	}
	now := e.merchant(m.ID).APIKey
	if now == old || now == key {
		t.Fatal("新密钥应加密落库")
	}
	logs := e.audits(admin.ID, "merchant.key.admin_reset")
	if len(logs) != 1 || strings.Contains(string(logs[0].Detail), key) {
		t.Fatalf("重置密钥的审计不符：%+v", logs)
	}

	// RSA 公钥
	_, pub, err := sign.GenerateKeyPair(2048)
	if err != nil {
		t.Fatal(err)
	}
	c.put(base+"/public-key", with("public_key", "not a key")).fail(http.StatusBadRequest, 0)
	if got := c.put(base+"/public-key", with("public_key", pub)).ok().str("public_key"); got == "" || e.merchant(m.ID).PublicKey != got {
		t.Fatal("公钥未保存")
	}
	c.put(base, with("key_type", model.KeyTypeRSAOnly)).ok() // 签名方式属于商户安全设置：要带本人密码
	c.put(base+"/public-key", with("public_key", "")).fail(http.StatusUnprocessableEntity, 0)

	// 解锁、踢下线、关闭二次验证
	c.post(base+"/unlock", nil).ok()
	if _, _, err := e.a.Auth.CreateSession(e.ctx, auth.Session{Kind: auth.KindMerchant, SubjectID: m.ID, Name: "m"}); err != nil {
		t.Fatal(err)
	}
	if n := c.post(base+"/kick", nil).ok().num("revoked"); n != 1 {
		t.Fatalf("应踢掉 1 个会话：%v", n)
	}
	c.post(base+"/reset-totp", me).ok()
}

func TestMerchantImpersonate(t *testing.T) {
	e := setup(t)
	m := testutil.NewMerchant(t, e.a.Pool)
	c, admin := e.super()
	path := "/merchants/" + id(m.ID) + "/impersonate"

	// 非超管即使有商户编辑权限也不行
	e.as(e.newAdmin(model.PermMerchantView, model.PermMerchantEdit)).post(path, map[string]any{"password": testPassword}).fail(http.StatusForbidden, 0)
	c.post(path, map[string]any{"password": "wrong-password"}).fail(http.StatusUnprocessableEntity, 0)

	r := c.post(path, map[string]any{"password": testPassword}).ok()
	if r.str("redirect") == "" || !strings.Contains(strings.Join(r.Header.Values("Set-Cookie"), ";"), "gp_merchant=") {
		t.Fatalf("应种下商户会话 Cookie：%s %v", r.Raw, r.Header.Values("Set-Cookie"))
	}
	if len(e.audits(admin.ID, "merchant.impersonate")) != 1 {
		t.Fatal("以商户身份登录必须写审计")
	}
	// 商户自己的登录日志里也能看到
	actor := int16(model.ActorMerchant)
	logs, _, err := store.AuditList(e.ctx, e.a.Pool, store.AuditFilter{ActorType: &actor, ActorID: m.ID, Action: auth.ActionLogin}, store.Page{Page: 1, Size: 10})
	if err != nil || len(logs) != 1 || !strings.Contains(string(logs[0].Detail), "admin_impersonate") {
		t.Fatalf("商户侧登录日志不符：%+v %v", logs, err)
	}
	// 会话记下是哪位管理员，并带上短有效期（会话行为见 merchant 包 TestImpersonationSession）
	for _, ck := range c.hc.Jar.Cookies(mustURL(t, e.srv.URL)) {
		if ck.Name != auth.CookieName(auth.KindMerchant) {
			continue
		}
		sess, err := e.a.Auth.GetSession(e.ctx, auth.KindMerchant, ck.Value)
		if err != nil || sess.Impersonator == nil || sess.Impersonator.AdminID != admin.ID || sess.Impersonator.Name != admin.Username ||
			sess.ExpiresAt.Sub(sess.CreatedAt) > time.Hour {
			t.Fatalf("会话应带管理员身份与短有效期：%+v %v", sess, err)
		}
	}
	// 被封禁的商户不能登录
	banned := testutil.NewMerchant(t, e.a.Pool, func(m *model.Merchant) { m.Status = model.MerchantBanned })
	c.post("/merchants/"+id(banned.ID)+"/impersonate", map[string]any{"password": testPassword}).fail(http.StatusUnprocessableEntity, 0)
}

// ---------------------------------------------------------------- 调整余额 / 资金明细

func TestBalanceAdjust(t *testing.T) {
	e := setup(t)
	m := testutil.NewMerchant(t, e.a.Pool)
	admin := e.newAdmin(model.PermMerchantView, model.PermMerchantBalance)
	c := e.as(admin)
	path := "/merchants/" + id(m.ID) + "/balance"

	// 只有编辑权限不能调账
	e.as(e.newAdmin(model.PermMerchantView, model.PermMerchantEdit)).
		post(path, map[string]any{"direction": 1, "amount": "1.00", "remark": "x"}).fail(http.StatusForbidden, 0)
	// 入参校验
	c.post(path, map[string]any{"direction": 1, "amount": "100.00"}).fail(http.StatusBadRequest, 0)                  // 缺原因
	c.post(path, map[string]any{"direction": 1, "amount": "0", "remark": "x"}).fail(http.StatusBadRequest, 0)        // 金额为 0
	c.post(path, map[string]any{"direction": 3, "amount": "1.00", "remark": "x"}).fail(http.StatusBadRequest, 0)     // 方向不对
	c.post(path, map[string]any{"direction": 1, "amount": "1.001", "remark": "x"}).fail(http.StatusBadRequest, 0)    // 精度
	c.post(path, map[string]any{"direction": 1, "amount": "99999999", "remark": "x"}).fail(http.StatusBadRequest, 0) // 超上限
	c.post("/merchants/999999999/balance", map[string]any{"direction": 1, "amount": "1.00", "remark": "x"}).fail(http.StatusNotFound, 0)

	r := c.post(path, map[string]any{"direction": model.DirIncome, "amount": "100.00", "remark": "活动补贴"}).ok()
	if r.str("balance") != "100.00" || r.str("record.balance_before") != "0.00" || r.str("record.balance_after") != "100.00" ||
		r.str("record.biz_type") != model.BalAdjust || !strings.Contains(r.str("record.remark"), admin.Username) {
		t.Fatalf("加款响应不符：%s", r.Raw)
	}
	c.post(path, map[string]any{"direction": model.DirExpense, "amount": "30.00", "remark": "扣回多付款项"}).ok()
	// 余额不足：默认拒绝；显式允许时可以扣成负数
	c.post(path, map[string]any{"direction": model.DirExpense, "amount": "100.00", "remark": "风险处置"}).fail(http.StatusUnprocessableEntity, 0)
	if e.merchant(m.ID).Balance != 70_00 {
		t.Fatalf("被拒绝的扣款不应改动余额：%s", e.merchant(m.ID).Balance)
	}
	c.post(path, map[string]any{"direction": model.DirExpense, "amount": "100.00", "remark": "风险处置", "allow_negative": true}).ok()
	if e.merchant(m.ID).Balance != -30_00 {
		t.Fatalf("余额应为 -30.00：%s", e.merchant(m.ID).Balance)
	}
	e.verify(m.ID)

	// 账本流水
	recs := e.records(m.ID, model.BalAdjust)
	if len(recs) != 3 {
		t.Fatalf("应有 3 条调账流水：%d", len(recs))
	}
	// 审计：每次成功的调账一条，带调整前后余额
	logs := e.audits(admin.ID, "merchant.balance.adjust")
	if len(logs) != 3 {
		t.Fatalf("应有 3 条调账审计：%d", len(logs))
	}
	var detail map[string]any
	if err := json.Unmarshal(logs[0].Detail, &detail); err != nil {
		t.Fatal(err)
	}
	if logs[0].Target != id(m.ID) || detail["amount"] != "100.00" || detail["balance_before"] != "0.00" || detail["balance_after"] != "100.00" ||
		detail["remark"] != "活动补贴" || detail["record_id"] == nil {
		t.Fatalf("调账审计内容不符：%s", logs[0].Detail)
	}

	// 资金明细
	l := c.get("/balance-records?merchant_id=" + id(m.ID)).ok()
	if l.num("total") != 3 || l.str("items.0.biz_type_text") != "后台调账" || l.at("summary") == nil {
		t.Fatalf("资金明细不符：%s", l.Raw)
	}
	if n := c.get("/balance-records?merchant_id=" + id(m.ID) + "&direction=1").ok().num("total"); n != 1 {
		t.Fatalf("按方向筛选应有 1 条：%v", n)
	}
	body := c.get("/balance-records/export?merchant_id=" + id(m.ID)).csv()
	if strings.Count(body, "\n") != 4 || !strings.Contains(body, "活动补贴") || !strings.Contains(body, "-30.00") {
		t.Fatalf("资金明细导出不符：%s", body)
	}
	// 商户详情里带最近流水（有资金权限时）
	if d := c.get("/merchants/" + id(m.ID)).ok(); len(d.list("balance_records")) != 3 {
		t.Fatalf("商户详情应带最近流水：%s", d.Raw)
	}
	e.as(e.newAdmin(model.PermMerchantView)).get("/balance-records").fail(http.StatusForbidden, 0)
}

func TestBalanceAdjustConcurrent(t *testing.T) {
	e := setup(t)
	m := testutil.NewMerchant(t, e.a.Pool)
	e.give(m.ID, 10_00)
	c, admin := e.super()
	path := "/merchants/" + id(m.ID) + "/balance"

	// 20 个并发扣款，每笔 1.00，余额只够 10 笔：恰好成功 10 笔，余额归零且不为负
	const n = 20
	var wg sync.WaitGroup
	codes := make([]int, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			codes[i] = c.post(path, map[string]any{"direction": model.DirExpense, "amount": "1.00", "remark": "并发扣款"}).Status
		}(i)
	}
	wg.Wait()
	okN := 0
	for _, s := range codes {
		switch s {
		case http.StatusOK:
			okN++
		case http.StatusUnprocessableEntity:
		default:
			t.Fatalf("意外的状态码 %d", s)
		}
	}
	if okN != 10 || e.merchant(m.ID).Balance != 0 {
		t.Fatalf("应恰好成功 10 笔且余额为 0：成功 %d 笔，余额 %s", okN, e.merchant(m.ID).Balance)
	}
	if len(e.records(m.ID, model.BalAdjust)) != 10 || len(e.audits(admin.ID, "merchant.balance.adjust")) != 10 {
		t.Fatal("流水与审计条数应与成功笔数一致")
	}
	e.verify(m.ID)
}

// 订单列表：总数最多数到上限，超过时标记 total_capped 且默认不算合计；只给支付时间时自动补创建时间条件。
func TestOrderListCappedCountAndPaidRange(t *testing.T) {
	e := setup(t)
	m := testutil.NewMerchant(t, e.a.Pool)
	for i := 0; i < 4; i++ {
		testutil.NewOrder(t, e.a.Pool, m.ID)
	}
	c := e.as(e.newAdmin(model.PermOrderView))
	restore := admin.SetOrderCountCap(3)
	defer restore()

	l := c.get("/orders?page_size=2").ok()
	if l.num("total") != 3 || l.at("total_capped") != true || l.at("summary") != nil || len(l.list("items")) != 2 {
		t.Fatalf("超过上限时总数应为上限并标记、默认不算合计：%s", l.Raw)
	}
	if s := c.get("/orders?summary=1").ok(); s.num("summary.count") != 4 || s.at("total_capped") != true {
		t.Fatalf("summary=1 时照常给出完整合计：%s", s.Raw)
	}
	if l := c.get("/orders?merchant_id=" + id(m.ID) + "&amount_min=999").ok(); l.num("total") != 0 || l.at("total_capped") != false || l.at("summary") == nil {
		t.Fatalf("未超上限时总数精确、带合计：%s", l.Raw)
	}

	// 只给支付时间：创建时间自动取「支付起点 − 1 天」到支付终点
	paidAt := time.Now().Add(-time.Hour)
	inRange := testutil.NewOrder(t, e.a.Pool, m.ID, func(o *model.Order) {
		o.CreatedAt, o.PaidAt, o.Status = paidAt.Add(-20*time.Hour), &paidAt, model.OrderPaid
	})
	from, to := time.Now().Add(-2*time.Hour).Format(time.RFC3339), time.Now().Format(time.RFC3339)
	p := c.get("/orders?paid_from=" + url.QueryEscape(from) + "&paid_to=" + url.QueryEscape(to)).ok()
	if p.num("total") != 1 || p.str("items.0.trade_no") != inRange.TradeNo || p.at("range.from") == nil {
		t.Fatalf("按支付时间查询：%s", p.Raw)
	}
	wantFrom, _ := time.Parse(time.RFC3339, from)
	gotFrom, err := time.Parse(time.RFC3339Nano, p.str("range.from"))
	if err != nil || !gotFrom.Equal(wantFrom.Add(-24*time.Hour)) {
		t.Fatalf("创建时间起点应为支付起点前 1 天：%v %v", p.str("range.from"), err)
	}
}
