package merchant_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/account"
	"github.com/nodeloc/goepay/internal/service/sysconf"
)

// 短信：绑定手机号 → 短信登录 → 手机号注册 → 手机号找回密码，全部经 HTTP 接口。
func TestSMSHTTPFlow(t *testing.T) {
	e := setup(t)
	sms := account.NewMemorySMS()
	e.a.Account.SetSMS(sms)
	e.conf(map[string]string{sysconf.KeyRegOpen: "1", sysconf.KeyRegMode: sysconf.RegModeBoth, sysconf.KeySMSLoginOpen: "1"})
	cfg := e.client().get("/auth/config").ok()
	if cfg.str("reg_mode") != "both" || !cfg.boolean("sms_ready") || !cfg.boolean("sms_login_open") {
		t.Fatalf("公开配置缺少短信开关：%s", cfg.Raw)
	}

	m := e.newMerchant()
	c := e.as(m)
	const phone = "13900000011"
	if r := c.get("/account/phone").ok(); r.boolean("phone_verified") || !r.boolean("sms_ready") {
		t.Fatalf("初始状态不正确：%s", r.Raw)
	}
	// bind 场景必须带会话
	e.client().post("/auth/send-code", map[string]any{"phone": phone, "scene": "bind"}).fail(http.StatusUnauthorized, 0)
	c.post("/auth/send-code", map[string]any{"phone": phone, "scene": "bind"}).ok()
	msg, ok := sms.LastTo(phone)
	if !ok || msg.Scene != "bind" {
		t.Fatal("应发出绑定验证码短信")
	}
	c.post("/account/phone", map[string]any{"phone": phone, "sms_code": msg.Code, "password": "wrong-password"}).fail(http.StatusUnprocessableEntity, 0)
	c.post("/account/phone", map[string]any{"phone": phone, "sms_code": "000000", "password": testPassword}).fail(http.StatusUnprocessableEntity, 0)
	c.post("/auth/send-code", map[string]any{"phone": phone, "scene": "bind"}).fail(http.StatusTooManyRequests, 0) // 60 秒冷却
	e.mr.FastForward(61e9)
	c.post("/auth/send-code", map[string]any{"phone": phone, "scene": "bind"}).ok()
	msg, _ = sms.LastTo(phone)
	c.post("/account/phone", map[string]any{"phone": phone, "sms_code": msg.Code, "password": testPassword}).ok()
	if r := c.get("/account/phone").ok(); !r.boolean("phone_verified") || r.str("phone") != phone {
		t.Fatalf("绑定后应为已验证：%s", r.Raw)
	}
	if e.audits(m.ID, account.ActionPhoneChange) != 1 {
		t.Fatal("绑定手机号应写审计")
	}

	// 短信登录
	anon := e.client()
	anon.post("/auth/send-code", map[string]any{"phone": phone, "scene": "login"}).ok()
	e.a.Account.Wait() // login / reset 场景在后台发送
	msg, _ = sms.LastTo(phone)
	if msg.Scene != "login" {
		t.Fatalf("应发出登录验证码：%+v", msg)
	}
	anon.post("/auth/login", map[string]any{"phone": phone, "sms_code": "000000"}).fail(http.StatusUnprocessableEntity, 0)
	r := anon.post("/auth/login", map[string]any{"phone": phone, "sms_code": msg.Code}).ok()
	if int64(r.num("merchant.id")) != m.ID || r.str("csrf_token") == "" {
		t.Fatalf("短信登录响应不正确：%s", r.Raw)
	}
	// 验证码一次性
	e.client().post("/auth/login", map[string]any{"phone": phone, "sms_code": msg.Code}).fail(http.StatusUnprocessableEntity, 0)

	// 未注册号码：login 场景同样返回成功但不发短信（防枚举）
	before := sms.Count()
	e.client().post("/auth/send-code", map[string]any{"phone": "13900000099", "scene": "login"}).ok()
	e.a.Account.Wait()
	if sms.Count() != before {
		t.Fatal("未注册号码不应真正发送短信")
	}

	// 手机号注册
	const phone2 = "13900000022"
	reg := e.client()
	reg.post("/auth/send-code", map[string]any{"phone": phone2, "scene": "register"}).ok()
	msg, _ = sms.LastTo(phone2)
	created := reg.post("/auth/register", map[string]any{"phone": phone2, "sms_code": msg.Code, "password": "N3w-Passw0rd!"}).ok()
	if created.num("id") <= 0 {
		t.Fatalf("手机号注册失败：%s", created.Raw)
	}
	e.client().post("/auth/login", map[string]any{"account": phone2, "password": "N3w-Passw0rd!"}).ok()

	// 手机号找回密码
	rs := e.client()
	rs.post("/auth/send-code", map[string]any{"phone": phone, "scene": "reset"}).ok()
	e.a.Account.Wait()
	msg, _ = sms.LastTo(phone)
	if msg.Scene != "reset" {
		t.Fatalf("应发出找回密码验证码：%+v", msg)
	}
	rs.post("/auth/reset-password", map[string]any{"phone": phone, "sms_code": msg.Code, "password": "An0ther-Passw0rd"}).ok()
	e.client().post("/auth/login", map[string]any{"account": *m.Email, "password": "An0ther-Passw0rd"}).ok()

	// 只允许邮箱注册时拒绝手机号注册
	e.conf(map[string]string{sysconf.KeyRegMode: sysconf.RegModeEmail})
	e.client().post("/auth/send-code", map[string]any{"phone": "13900000033", "scene": "register"}).fail(http.StatusUnprocessableEntity, 0)
}

// 消息通知：接收地址（密钥不回显）、测试发送、订阅、投递记录、越权。
func TestNoticeHTTP(t *testing.T) {
	e := setup(t)
	var hits atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		hits.Add(1)
	}))
	t.Cleanup(up.Close)
	m := e.newMerchant()
	c := e.as(m)

	cfg := c.get("/notice/config").ok()
	if !cfg.boolean("open") || len(cfg.list("kinds")) != 5 || len(cfg.list("events")) != 9 {
		t.Fatalf("通知配置不正确：%s", cfg.Raw)
	}
	const secret = "merchant-webhook-secret-123"
	// 新增 / 修改接收地址要二次验证登录密码：只有会话不能加外发地址
	hook := map[string]any{"kind": "webhook", "name": "我的系统", "url": up.URL + "/x", "secret": secret}
	c.post("/notice/receivers", hook).fail(http.StatusBadRequest, 0)
	hook["password"] = "wrong-password-1"
	c.post("/notice/receivers", hook).fail(http.StatusUnprocessableEntity, account.CodeBadPassword)
	if n := len(c.get("/notice/receivers").ok().list("items")); n != 0 {
		t.Fatal("未通过二次验证不应创建接收地址")
	}
	hook["password"] = testPassword
	rv := c.post("/notice/receivers", hook).ok()
	rv.noSecrets(secret)
	id := int64(rv.num("id"))
	if rv.str("hint") == "" || rv.str("kind") != "webhook" {
		t.Fatalf("接收地址响应不正确：%s", rv.Raw)
	}
	c.get("/notice/receivers").ok().noSecrets(secret)
	if r := c.post("/notice/receivers/"+itoa(id)+"/test", nil).ok(); !r.boolean("ok") || hits.Load() != 1 {
		t.Fatalf("测试发送失败：%s", r.Raw)
	}
	c.put("/notice/receivers/"+itoa(id), map[string]any{"name": "改名", "url": up.URL + "/y"}).fail(http.StatusBadRequest, 0)
	c.put("/notice/receivers/"+itoa(id), map[string]any{"name": "改名", "url": up.URL + "/y", "password": "wrong-password-1"}).
		fail(http.StatusUnprocessableEntity, account.CodeBadPassword)
	if r := c.put("/notice/receivers/"+itoa(id), map[string]any{"name": "我的系统二", "password": testPassword}).ok(); r.str("name") != "我的系统二" {
		t.Fatalf("修改接收地址响应不正确：%s", r.Raw)
	}
	c.put("/notice/subscriptions/order_paid", map[string]any{"enabled": true, "receiver_ids": []int64{id}, "params": map[string]string{"min_amount": "1"}}).ok()
	subs := c.get("/notice/subscriptions").ok()
	found := false
	for _, it := range subs.list("items") {
		s := it.(map[string]any)
		if s["event"] == "order_paid" && s["enabled"] == true {
			found = true
		}
	}
	if !found {
		t.Fatalf("订阅未保存：%s", subs.Raw)
	}
	c.put("/notice/subscriptions/admin_big_order", map[string]any{"enabled": true, "receiver_ids": []int64{id}}).fail(http.StatusBadRequest, 0)
	if d := c.get("/notice/deliveries").ok(); int(d.num("total")) != 1 || d.str("items.0.event_title") != "测试消息" {
		t.Fatalf("投递记录不正确：%s", d.Raw)
	}
	if e.audits(m.ID, "merchant.notice.receiver") != 2 || e.audits(m.ID, "merchant.notice.subscription") != 1 {
		t.Fatal("修改接收地址与订阅应写审计")
	}

	// 越权：其它商户看不到、改不了
	o := e.as(e.newMerchant())
	if n := len(o.get("/notice/receivers").ok().list("items")); n != 0 {
		t.Fatal("不应看到其它商户的接收地址")
	}
	o.post("/notice/receivers/"+itoa(id)+"/test", nil).fail(http.StatusNotFound, 0)
	o.do(http.MethodDelete, "/notice/receivers/"+itoa(id), map[string]any{"password": testPassword}).fail(http.StatusNotFound, 0)
	o.put("/notice/subscriptions/order_paid", map[string]any{"enabled": true, "receiver_ids": []int64{id}}).fail(http.StatusBadRequest, 0)

	// 回归（控制台审查 8）：停用订阅、删除接收地址要登录密码，否则被盗用的会话可以先关掉提醒
	off := map[string]any{"enabled": false, "receiver_ids": []int64{id}}
	c.put("/notice/subscriptions/order_paid", off).fail(http.StatusBadRequest, 0)
	c.put("/notice/subscriptions/order_paid", map[string]any{"enabled": true, "receiver_ids": []int64{id}, "params": map[string]string{"min_amount": "999999"}}).
		fail(http.StatusBadRequest, 0)
	c.do(http.MethodDelete, "/notice/receivers/"+itoa(id), map[string]any{"password": ""}).fail(http.StatusBadRequest, 0)
	c.do(http.MethodDelete, "/notice/receivers/"+itoa(id), map[string]any{"password": "wrong-password-1"}).fail(http.StatusUnprocessableEntity, account.CodeBadPassword)
	if n := len(c.get("/notice/receivers").ok().list("items")); n != 1 {
		t.Fatalf("没有密码不应删除接收地址：%d", n)
	}
	off["password"] = testPassword
	if r := c.put("/notice/subscriptions/order_paid", off).ok(); r.boolean("enabled") {
		t.Fatalf("带密码应能停用：%s", r.Raw)
	}
	delete(off, "password")
	off["enabled"] = true
	c.put("/notice/subscriptions/order_paid", off).ok() // 重新启用不需要密码
	c.do(http.MethodDelete, "/notice/receivers/"+itoa(id), map[string]any{"password": testPassword}).ok()
	if n := len(c.get("/notice/receivers").ok().list("items")); n != 0 {
		t.Fatal("删除后列表应为空")
	}
	if !strings.Contains(string(c.get("/notice/subscriptions").ok().Raw), `"receiver_ids":[]`) {
		t.Fatal("删除接收地址后订阅里的引用应被移除")
	}
	_ = model.NoticeWebhook
}

func itoa(n int64) string {
	const digits = "0123456789"
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{digits[n%10]}, b...)
		n /= 10
	}
	return string(b)
}
