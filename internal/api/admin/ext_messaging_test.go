package admin_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/sysconf"
)

// 短信：配置走 /settings（密钥不回显），测试发送打到假短信宝，发送记录手机号遮挡；权限点区分查看与操作。
func TestAdminSMS(t *testing.T) {
	e := setup(t)
	var got atomic.Value
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.Store(r.URL.Query().Get("m") + "|" + r.URL.Query().Get("c"))
		_, _ = io.WriteString(w, "0")
	}))
	t.Cleanup(up.Close)
	e.a.SMS.SetEndpoint(up.URL + "/sms")

	viewer := e.as(e.newAdmin(model.PermMessagingView))
	editor := e.as(e.newAdmin(model.PermMessagingEdit, model.PermMessagingView))
	viewer.post("/messaging/sms/test", map[string]any{"phone": "13800000001"}).fail(http.StatusForbidden, 0)
	if st := viewer.get("/messaging/sms/status").ok(); st.str("provider") != "off" || st.boolean("ready") || len(st.list("providers")) != 3 {
		t.Fatalf("短信状态不正确：%s", st.Raw)
	}
	editor.post("/messaging/sms/test", map[string]any{"phone": "13800000001"}).fail(http.StatusUnprocessableEntity, 0) // 未配置

	e.conf(map[string]string{
		sysconf.KeySMSProvider: "smsbao", sysconf.KeySMSKeyID: "demo-user", sysconf.KeySMSKeySecret: "demo-password-secret",
		sysconf.KeySMSSignName: "示例", sysconf.KeySMSTplCode: "验证码{code}，5 分钟内有效",
	})
	super, _ := e.super()
	super.get("/settings").ok().lacks("demo-password-secret")

	editor.post("/messaging/sms/test", map[string]any{"phone": "1380000"}).fail(http.StatusBadRequest, 0)
	r := editor.post("/messaging/sms/test", map[string]any{"phone": "13800000001", "scene": "login"}).ok()
	if r.num("status") != model.SMSSent || r.str("phone_mask") != "138****0001" || r.str("scene") != "test" {
		t.Fatalf("测试发送结果不正确：%s", r.Raw)
	}
	if v, _ := got.Load().(string); v != "13800000001|【示例】验证码123456，5 分钟内有效" {
		t.Fatalf("假短信宝收到的内容不正确：%q", v)
	}
	logs := viewer.get("/messaging/sms/logs?phone=13800000001").ok().lacks("13800000001")
	if int(logs.num("total")) != 1 {
		t.Fatalf("按完整手机号应能检索到记录：%s", logs.Raw)
	}
	if st := viewer.get("/messaging/sms/status").ok(); !st.boolean("ready") || st.num("today_sent") != 1 {
		t.Fatalf("短信状态不正确：%s", st.Raw)
	}
}

// 平台通知：接收地址、订阅、模板、投递记录。
func TestAdminNotice(t *testing.T) {
	e := setup(t)
	var hits atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		hits.Add(1)
	}))
	t.Cleanup(up.Close)
	viewer := e.as(e.newAdmin(model.PermMessagingView))
	editorAdmin := e.newAdmin(model.PermMessagingEdit, model.PermMessagingView)
	editor := e.as(editorAdmin)

	if c := viewer.get("/messaging/notice/config").ok(); len(c.list("events")) != 14 || len(c.list("kinds")) != 5 {
		t.Fatalf("通知配置不正确：%s", c.Raw)
	}
	const secret = "platform-webhook-secret-01"
	body := map[string]any{"kind": "webhook", "name": "运维", "url": up.URL + "/ops", "secret": secret}
	viewer.post("/messaging/notice/receivers", body).fail(http.StatusForbidden, 0)
	rv := editor.post("/messaging/notice/receivers", body).ok().lacks(secret)
	rid := int64(rv.num("id"))
	if res := editor.post("/messaging/notice/receivers/"+id(rid)+"/test", nil).ok(); !res.boolean("ok") || hits.Load() != 1 {
		t.Fatalf("测试发送失败：%s", res.Raw)
	}
	viewer.get("/messaging/notice/receivers").ok().lacks(secret)

	editor.put("/messaging/notice/subscriptions/admin_big_order", map[string]any{"enabled": true, "receiver_ids": []int64{rid}}).fail(http.StatusBadRequest, 0) // 缺门槛
	editor.put("/messaging/notice/subscriptions/admin_big_order", map[string]any{"enabled": true, "receiver_ids": []int64{rid}, "params": map[string]string{"min_amount": "1000"}}).ok()
	editor.put("/messaging/notice/subscriptions/order_paid", map[string]any{"enabled": true, "receiver_ids": []int64{rid}}).fail(http.StatusBadRequest, 0) // 商户事件
	subs := viewer.get("/messaging/notice/subscriptions").ok()
	if n := len(subs.list("items")); n != 5 {
		t.Fatalf("平台事件应有 5 个：%s", subs.Raw)
	}

	// 模板
	editor.put("/messaging/notice/templates/order_paid", map[string]any{"title": "x {secret_key}", "content": "y"}).fail(http.StatusBadRequest, 0)
	editor.put("/messaging/notice/templates/order_paid", map[string]any{"title": "收款 {amount} 元", "content": "订单 {trade_no}"}).ok()
	pv := editor.post("/messaging/notice/templates/order_paid/preview", nil).ok()
	if !strings.Contains(pv.str("title"), "〔订单金额〕") {
		t.Fatalf("预览不正确：%s", pv.Raw)
	}
	tpls := viewer.get("/messaging/notice/templates").ok()
	if n := len(tpls.list("items")); n != 14 || !tpls.boolean("items.0.custom") {
		t.Fatalf("模板列表不正确：%s", tpls.Raw)
	}
	editor.del("/messaging/notice/templates/order_paid").ok()

	// 投递记录（全部 / 平台级）
	d := viewer.get("/messaging/notice/deliveries?merchant_id=0").ok()
	if int(d.num("total")) != 1 {
		t.Fatalf("投递记录不正确：%s", d.Raw)
	}
	editor.post("/messaging/notice/deliveries/"+id(int64(d.num("items.0.id")))+"/resend", nil).fail(http.StatusNotFound, 0) // 测试记录不可重发
	if len(e.audits(editorAdmin.ID, "notice.receiver")) != 1 || len(e.audits(editorAdmin.ID, "notice.template")) != 2 ||
		len(e.audits(editorAdmin.ID, "notice.subscription")) != 1 {
		t.Fatal("通知配置变更应写审计")
	}
	editor.del("/messaging/notice/receivers/" + id(rid)).ok()
	editor.del("/messaging/notice/receivers/"+id(rid)).fail(http.StatusNotFound, 0)
}
