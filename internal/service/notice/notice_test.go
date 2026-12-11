package notice_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/app"
	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/notice"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
	"github.com/nodeloc/goepay/internal/testutil/apptest"
)

// fakeUpstream 同时扮演企业微信、钉钉、Telegram 与通用 Webhook 的接收端。
type fakeUpstream struct {
	*httptest.Server
	mu     sync.Mutex
	reqs   []*recorded
	status int // Webhook 的响应码
}

type recorded struct {
	Path   string
	Query  map[string]string
	Header http.Header
	Body   []byte
}

func newUpstream(t *testing.T) *fakeUpstream {
	u := &fakeUpstream{status: 200}
	u.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		q := map[string]string{}
		for k := range r.URL.Query() {
			q[k] = r.URL.Query().Get(k)
		}
		u.mu.Lock()
		u.reqs = append(u.reqs, &recorded{Path: r.URL.Path, Query: q, Header: r.Header.Clone(), Body: b})
		status := u.status
		u.mu.Unlock()
		switch {
		case strings.HasPrefix(r.URL.Path, "/cgi-bin/webhook/send"):
			if q["key"] == "bad-key-000000" {
				_, _ = io.WriteString(w, `{"errcode":93000,"errmsg":"invalid webhook url"}`)
				return
			}
			_, _ = io.WriteString(w, `{"errcode":0,"errmsg":"ok"}`)
		case strings.HasPrefix(r.URL.Path, "/robot/send"):
			_, _ = io.WriteString(w, `{"errcode":0,"errmsg":"ok"}`)
		case strings.HasPrefix(r.URL.Path, "/bot"):
			_, _ = io.WriteString(w, `{"ok":true,"result":{}}`)
		default:
			w.WriteHeader(status)
		}
	}))
	t.Cleanup(u.Close)
	return u
}

func (u *fakeUpstream) last() *recorded {
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(u.reqs) == 0 {
		return nil
	}
	return u.reqs[len(u.reqs)-1]
}

func (u *fakeUpstream) count(prefix string) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	n := 0
	for _, r := range u.reqs {
		if strings.HasPrefix(r.Path, prefix) {
			n++
		}
	}
	return n
}

type env struct {
	t    *testing.T
	ctx  context.Context
	a    *app.App
	up   *fakeUpstream
	svc  *notice.Service
	mail *mailBox
}

type mailBox struct {
	mu   sync.Mutex
	msgs []string
	fail error // 非 nil 时模拟 SMTP 失败
}

func (m *mailBox) send(_ context.Context, to, subject, text string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail != nil {
		return m.fail
	}
	m.msgs = append(m.msgs, to+"|"+subject+"|"+text)
	return nil
}

func setup(t *testing.T) *env {
	t.Helper()
	a := apptest.New(t)
	e := &env{t: t, ctx: testutil.Ctx(t), a: a, up: newUpstream(t), svc: a.Notice, mail: &mailBox{}}
	e.svc.SetEndpoints(notice.Endpoints{Wecom: e.up.URL, Dingtalk: e.up.URL, Telegram: e.up.URL})
	e.svc.SetMail(e.mail.send)
	return e
}

func (e *env) receiver(mid int64, in notice.ReceiverInput) *notice.ReceiverView {
	e.t.Helper()
	v, err := e.svc.CreateReceiver(e.ctx, mid, in)
	if err != nil {
		e.t.Fatalf("新增接收地址失败：%v", err)
	}
	return v
}

// setEmail 设置商户的登录邮箱。
func (e *env) setEmail(mid int64, email string) {
	e.t.Helper()
	if _, err := store.MerchantUpdate(e.ctx, e.a.Pool, mid, store.Fields{"email": email}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) subscribe(mid int64, event string, ids []int64, params map[string]string) {
	e.t.Helper()
	if _, err := e.svc.SaveSubscription(e.ctx, mid, event, notice.SubscriptionInput{Enabled: true, ReceiverIDs: ids, Params: params}); err != nil {
		e.t.Fatalf("保存订阅失败：%v", err)
	}
}

func (e *env) pump() {
	e.t.Helper()
	if _, err := e.svc.Dispatch(e.ctx); err != nil {
		e.t.Fatalf("分发失败：%v", err)
	}
	if _, err := e.svc.Deliver(e.ctx); err != nil {
		e.t.Fatalf("投递失败：%v", err)
	}
}

const webhookSecret = "test-webhook-secret-0123456789"

func webhookInput(u string) notice.ReceiverInput {
	return notice.ReceiverInput{Kind: model.NoticeWebhook, Name: "回调", ReceiverConfig: notice.ReceiverConfig{URL: u + "/hook", Secret: webhookSecret}}
}

// ---------------------------------------------------------------- 渠道

func TestChannelsTestSend(t *testing.T) {
	e := setup(t)
	m := testutil.NewMerchant(t, e.a.Pool)
	if err := e.a.Conf.Set(e.ctx, "notice_receiver_limit", "10"); err != nil {
		t.Fatal(err)
	}

	// 企业微信：粘贴完整地址，只保存 key
	wc := e.receiver(m.ID, notice.ReceiverInput{Kind: model.NoticeWecom, Name: "企微群",
		ReceiverConfig: notice.ReceiverConfig{URL: "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=wecom-key-123456"}})
	if !strings.HasPrefix(wc.Hint, "key ") || strings.Contains(wc.Hint, "wecom-key-123456") {
		t.Fatalf("企业微信摘要应遮挡 key：%q", wc.Hint)
	}
	res, err := e.svc.TestReceiver(e.ctx, m.ID, wc.ID)
	if err != nil || !res.OK {
		t.Fatalf("企业微信测试发送：%+v %v", res, err)
	}
	if r := e.up.last(); r.Query["key"] != "wecom-key-123456" || !strings.Contains(string(r.Body), `"msgtype":"markdown"`) {
		t.Fatalf("企业微信请求不正确：%+v %s", r.Query, r.Body)
	}

	// 企业微信拒绝：错误原因可展示
	bad := e.receiver(m.ID, notice.ReceiverInput{Kind: model.NoticeWecom, Name: "坏 key", ReceiverConfig: notice.ReceiverConfig{Key: "bad-key-000000"}})
	res, _ = e.svc.TestReceiver(e.ctx, m.ID, bad.ID)
	if res.OK || !strings.Contains(res.Error, "93000") {
		t.Fatalf("应返回企业微信的拒绝原因：%+v", res)
	}

	// 钉钉加签：timestamp + sign
	dt := e.receiver(m.ID, notice.ReceiverInput{Kind: model.NoticeDingtalk, Name: "钉钉",
		ReceiverConfig: notice.ReceiverConfig{URL: "https://oapi.dingtalk.com/robot/send?access_token=ding-token-123456", Secret: "SECdingsecret"}})
	if res, err := e.svc.TestReceiver(e.ctx, m.ID, dt.ID); err != nil || !res.OK {
		t.Fatalf("钉钉测试发送：%+v %v", res, err)
	}
	r := e.up.last()
	mac := hmac.New(sha256.New, []byte("SECdingsecret"))
	mac.Write([]byte(r.Query["timestamp"] + "\n" + "SECdingsecret"))
	if want := base64.StdEncoding.EncodeToString(mac.Sum(nil)); r.Query["access_token"] != "ding-token-123456" || r.Query["sign"] != want {
		t.Fatalf("钉钉加签不正确：%+v 期望 sign=%s", r.Query, want)
	}

	// Telegram
	tg := e.receiver(m.ID, notice.ReceiverInput{Kind: model.NoticeTelegram, Name: "TG",
		ReceiverConfig: notice.ReceiverConfig{Token: "123456789:AAtesttokentesttokentesttoken", ChatID: "-100123"}})
	if res, err := e.svc.TestReceiver(e.ctx, m.ID, tg.ID); err != nil || !res.OK {
		t.Fatalf("Telegram 测试发送：%+v %v", res, err)
	}
	if r := e.up.last(); r.Path != "/bot123456789:AAtesttokentesttokentesttoken/sendMessage" || !strings.Contains(string(r.Body), `"chat_id":"-100123"`) {
		t.Fatalf("Telegram 请求不正确：%s %s", r.Path, r.Body)
	}
	if strings.Contains(tg.Hint, "AAtesttoken") {
		t.Fatalf("Telegram 摘要不应包含 Token：%q", tg.Hint)
	}

	// 通用 Webhook：HMAC 签名
	wh := e.receiver(m.ID, webhookInput(e.up.URL))
	if res, err := e.svc.TestReceiver(e.ctx, m.ID, wh.ID); err != nil || !res.OK {
		t.Fatalf("Webhook 测试发送：%+v %v", res, err)
	}
	r = e.up.last()
	if got := r.Header.Get(notice.HeaderSignature); got != notice.WebhookSignature(webhookSecret, r.Header.Get(notice.HeaderTimestamp), r.Body) || got == "" {
		t.Fatalf("Webhook 签名不正确：%s", got)
	}

	// 邮件（商户的邮件接收地址只能是其登录邮箱）
	e.setEmail(m.ID, "ops@example.com")
	em := e.receiver(m.ID, notice.ReceiverInput{Kind: model.NoticeEmail, Name: "邮箱", ReceiverConfig: notice.ReceiverConfig{Email: "Ops@Example.com"}})
	if res, err := e.svc.TestReceiver(e.ctx, m.ID, em.ID); err != nil || !res.OK {
		t.Fatalf("邮件测试发送：%+v %v", res, err)
	}
	if len(e.mail.msgs) != 1 || !strings.HasPrefix(e.mail.msgs[0], "ops@example.com|") {
		t.Fatalf("邮件未发出：%v", e.mail.msgs)
	}

	// 测试发送留有投递记录（event_id = 0），且不可重发
	mid := m.ID
	list, total, err := e.svc.Deliveries(e.ctx, store.NoticeDeliveryFilter{MerchantID: &mid}, store.Page{})
	if err != nil || total != 6 || list[0].EventID != 0 {
		t.Fatalf("测试发送记录：total=%d err=%v", total, err)
	}
	if err := e.svc.Resend(e.ctx, list[0].ID, &mid); err == nil {
		t.Fatal("测试发送的记录不应可重发")
	}
	// 其它商户看不到、改不了
	other := testutil.NewMerchant(t, e.a.Pool)
	if _, err := e.svc.TestReceiver(e.ctx, other.ID, wh.ID); err == nil {
		t.Fatal("越权测试发送应失败")
	}
	if err := e.svc.DeleteReceiver(e.ctx, other.ID, wh.ID); err == nil {
		t.Fatal("越权删除应失败")
	}
}

func TestReceiverValidationAndSecrets(t *testing.T) {
	e := setup(t)
	m := testutil.NewMerchant(t, e.a.Pool)
	for _, in := range []notice.ReceiverInput{
		{Kind: "sms", Name: "x"},
		{Kind: model.NoticeEmail, Name: "x", ReceiverConfig: notice.ReceiverConfig{Email: "not-an-email"}},
		{Kind: model.NoticeWecom, Name: "x", ReceiverConfig: notice.ReceiverConfig{Key: "a b"}},
		{Kind: model.NoticeWebhook, Name: "x", ReceiverConfig: notice.ReceiverConfig{URL: "ftp://example.com/x", Secret: webhookSecret}},
		{Kind: model.NoticeWebhook, Name: "x", ReceiverConfig: notice.ReceiverConfig{URL: "https://user:pw@example.com/x", Secret: webhookSecret}},
		{Kind: model.NoticeWebhook, Name: "x", ReceiverConfig: notice.ReceiverConfig{URL: "https://example.com/x", Secret: "short"}},
		{Kind: model.NoticeTelegram, Name: "x", ReceiverConfig: notice.ReceiverConfig{Token: "bad", ChatID: "1"}},
		{Kind: model.NoticeEmail, Name: "", ReceiverConfig: notice.ReceiverConfig{Email: "a@example.com"}},
	} {
		if _, err := e.svc.CreateReceiver(e.ctx, m.ID, in); err == nil {
			t.Errorf("应拒绝：%+v", in)
		}
	}

	// 密文落库；修改时密钥留空表示沿用
	wh := e.receiver(m.ID, webhookInput(e.up.URL))
	row, err := store.NoticeReceiverGet(e.ctx, e.a.Pool, wh.ID)
	if err != nil || strings.Contains(row.Config, webhookSecret) || !strings.HasPrefix(row.Config, "enc:") {
		t.Fatalf("配置应加密存储：%q %v", row.Config, err)
	}
	if _, err := e.svc.UpdateReceiver(e.ctx, m.ID, wh.ID, notice.ReceiverInput{Name: "改名", ReceiverConfig: notice.ReceiverConfig{URL: e.up.URL + "/hook2"}}); err != nil {
		t.Fatal(err)
	}
	if res, _ := e.svc.TestReceiver(e.ctx, m.ID, wh.ID); !res.OK {
		t.Fatalf("沿用密钥后测试发送失败：%+v", res)
	}
	if r := e.up.last(); r.Path != "/hook2" || r.Header.Get(notice.HeaderSignature) != notice.WebhookSignature(webhookSecret, r.Header.Get(notice.HeaderTimestamp), r.Body) {
		t.Fatalf("修改后应沿用原签名密钥：%s", r.Path)
	}

	// 商户可用渠道受系统设置限制；数量上限
	if err := e.a.Conf.SetMany(e.ctx, map[string]string{"notice_merchant_kinds": "email", "notice_receiver_limit": "1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.CreateReceiver(e.ctx, m.ID, webhookInput(e.up.URL)); err == nil {
		t.Fatal("平台未开放的渠道应被拒绝")
	}
	e.setEmail(m.ID, "a@example.com")
	if _, err := e.svc.CreateReceiver(e.ctx, m.ID, notice.ReceiverInput{Kind: model.NoticeEmail, Name: "x", ReceiverConfig: notice.ReceiverConfig{Email: "a@example.com"}}); err == nil || !strings.Contains(err.Error(), "最多") {
		t.Fatalf("超过数量上限应被拒绝：%v", err)
	}
	// 平台级不受商户渠道白名单限制
	if _, err := e.svc.CreateReceiver(e.ctx, 0, webhookInput(e.up.URL)); err != nil {
		t.Fatalf("平台接收地址：%v", err)
	}
}

// 生产配置下（不放行内网），Webhook 指向回环地址被安全客户端拦截，错误信息不含地址。
func TestWebhookSSRFBlocked(t *testing.T) {
	e := setup(t)
	svc := notice.New(notice.Deps{
		Pool: e.a.Pool, Cache: e.a.Cache, Secret: e.a.Secret, Conf: e.a.Conf,
		HTTP: httpx.NewSafeClient(httpx.SafeClientOptions{AllowPrivate: false, Timeout: 3 * time.Second}),
	})
	m := testutil.NewMerchant(t, e.a.Pool)
	v, err := svc.CreateReceiver(e.ctx, m.ID, webhookInput(e.up.URL))
	if err != nil {
		t.Fatal(err)
	}
	res, err := svc.TestReceiver(e.ctx, m.ID, v.ID)
	if err != nil || res.OK || !strings.Contains(res.Error, "不允许访问") || strings.Contains(res.Error, "127.0.0.1") {
		t.Fatalf("应被 SSRF 防护拦截：%+v %v", res, err)
	}
	if e.up.count("/hook") != 0 {
		t.Fatal("请求不应到达内网地址")
	}
}

// ---------------------------------------------------------------- 订阅与模板

func TestSubscriptionValidation(t *testing.T) {
	e := setup(t)
	m := testutil.NewMerchant(t, e.a.Pool)
	other := testutil.NewMerchant(t, e.a.Pool)
	mine := e.receiver(m.ID, webhookInput(e.up.URL))
	theirs := e.receiver(other.ID, webhookInput(e.up.URL))
	cases := []struct {
		event string
		in    notice.SubscriptionInput
	}{
		{"no_such_event", notice.SubscriptionInput{Enabled: true, ReceiverIDs: []int64{mine.ID}}},
		{notice.EventAdminBigOrder, notice.SubscriptionInput{Enabled: true, ReceiverIDs: []int64{mine.ID}}}, // 平台事件
		{notice.EventOrderPaid, notice.SubscriptionInput{Enabled: true, ReceiverIDs: []int64{theirs.ID}}},   // 别人的接收地址
		{notice.EventOrderPaid, notice.SubscriptionInput{Enabled: true}},                                    // 没选接收地址
		{notice.EventBalanceLow, notice.SubscriptionInput{Enabled: true, ReceiverIDs: []int64{mine.ID}}},    // 缺阈值
		{notice.EventOrderPaid, notice.SubscriptionInput{Enabled: true, ReceiverIDs: []int64{mine.ID}, Params: map[string]string{"min_amount": "abc"}}},
	}
	for _, c := range cases {
		if _, err := e.svc.SaveSubscription(e.ctx, m.ID, c.event, c.in); err == nil {
			t.Errorf("应拒绝：%s %+v", c.event, c.in)
		}
	}
	v, err := e.svc.SaveSubscription(e.ctx, m.ID, notice.EventOrderPaid, notice.SubscriptionInput{
		Enabled: true, ReceiverIDs: []int64{mine.ID, mine.ID}, Params: map[string]string{"min_amount": "5", "junk": "1"}})
	if err != nil || len(v.ReceiverIDs) != 1 || v.Params["min_amount"] != "5.00" || v.Params["junk"] != "" {
		t.Fatalf("订阅保存结果不正确：%+v %v", v, err)
	}
	// 删除接收地址后从订阅中移除
	if err := e.svc.DeleteReceiver(e.ctx, m.ID, mine.ID); err != nil {
		t.Fatal(err)
	}
	subs, _ := e.svc.Subscriptions(e.ctx, m.ID)
	for _, s := range subs {
		if s.Event == notice.EventOrderPaid && len(s.ReceiverIDs) != 0 {
			t.Fatalf("删除的接收地址应从订阅移除：%+v", s)
		}
	}
	if len(subs) != len(notice.Events(notice.ScopeMerchant)) {
		t.Fatalf("应列出全部商户事件：%d", len(subs))
	}
}

func TestTemplates(t *testing.T) {
	e := setup(t)
	if err := e.svc.SaveTemplate(e.ctx, notice.EventOrderPaid, "收款 {amount}", "{nope} 不存在"); err == nil {
		t.Fatal("模板里的未知变量应被拒绝")
	}
	if err := e.svc.SaveTemplate(e.ctx, notice.EventOrderPaid, "{{.Secret}}", "x"); err == nil {
		// {{.Secret}} 不匹配变量语法，会原样保留——这里只确认不会被当作模板代码执行
		title, _, err := e.svc.PreviewTemplate(e.ctx, notice.EventOrderPaid, "", "")
		if err != nil || title != "{{.Secret}}" {
			t.Fatalf("非变量文本应原样输出：%q %v", title, err)
		}
	}
	if err := e.svc.SaveTemplate(e.ctx, notice.EventOrderPaid, "【{site_name}】收款 {amount} 元", "订单 {trade_no}"); err != nil {
		t.Fatal(err)
	}
	title, content, err := e.svc.PreviewTemplate(e.ctx, notice.EventOrderPaid, "", "")
	if err != nil || !strings.Contains(title, "〔订单金额〕") || !strings.Contains(content, "〔平台订单号〕") {
		t.Fatalf("预览不正确：%q %q %v", title, content, err)
	}
	list, _ := e.svc.Templates(e.ctx)
	for _, tv := range list {
		if tv.Event == notice.EventOrderPaid && !tv.Custom {
			t.Fatal("应标记为自定义模板")
		}
	}
	if err := e.svc.ResetTemplate(e.ctx, notice.EventOrderPaid); err != nil {
		t.Fatal(err)
	}
}

// ---------------------------------------------------------------- 支付成功：入账事务内登记 → 分发 → 投递

func TestOrderPaidFlow(t *testing.T) {
	e := setup(t)
	m := testutil.NewMerchant(t, e.a.Pool)
	ch := testutil.NewChannel(t, e.a.Pool)
	wh := e.receiver(m.ID, webhookInput(e.up.URL))
	e.subscribe(m.ID, notice.EventOrderPaid, []int64{wh.ID}, map[string]string{"min_amount": "5.00"})
	adm := e.receiver(0, notice.ReceiverInput{Kind: model.NoticeWecom, Name: "运营群", ReceiverConfig: notice.ReceiverConfig{Key: "ops-key-123456"}})
	e.subscribe(0, notice.EventAdminBigOrder, []int64{adm.ID}, map[string]string{"min_amount": "8.00"})

	pay := func(amount money.Amount) *model.Order {
		o := testutil.NewOrder(t, e.a.Pool, m.ID, func(o *model.Order) {
			o.ChannelID, o.Amount, o.PayAmount, o.MerchantAmount, o.Name = ch.ID, amount, amount, amount, "会员<VIP>"
		})
		if _, err := e.a.Trade.MarkPaid(e.ctx, o.TradeNo, channel.PaidInfo{APITradeNo: "API" + o.TradeNo, Amount: o.PayAmount}); err != nil {
			t.Fatalf("入账失败：%v", err)
		}
		return o
	}
	small := pay(300) // 低于商户门槛：不登记
	big := pay(1000)  // 商户与平台都登记
	if _, err := store.NoticeEventGetByKey(e.ctx, e.a.Pool, "paid:"+small.TradeNo); err == nil {
		t.Fatal("低于门槛的订单不应登记事件")
	}
	if _, err := store.NoticeEventGetByKey(e.ctx, e.a.Pool, "paid:"+big.TradeNo); err != nil {
		t.Fatalf("应在入账事务内登记事件：%v", err)
	}
	e.pump()
	var payload notice.WebhookPayload
	if err := json.Unmarshal(e.up.last().Body, &payload); err != nil && e.up.count("/hook") == 0 {
		t.Fatal("Webhook 未收到通知")
	}
	if e.up.count("/hook") != 1 || e.up.count("/cgi-bin/webhook/send") != 1 {
		t.Fatalf("应各投递一次：hook=%d wecom=%d", e.up.count("/hook"), e.up.count("/cgi-bin/webhook/send"))
	}
	for _, r := range e.up.reqs {
		if r.Path == "/hook" {
			_ = json.Unmarshal(r.Body, &payload)
		}
	}
	if payload.Event != notice.EventOrderPaid || payload.Data["trade_no"] != big.TradeNo || payload.Data["amount"] != "10.00" ||
		!strings.Contains(payload.Content, "会员<VIP>") || payload.Data["pay_type"] == "" || payload.DeliveryID == 0 {
		t.Fatalf("Webhook 内容不正确：%+v", payload)
	}
	// 重复分发 / 投递不会重发
	e.pump()
	if e.up.count("/hook") != 1 {
		t.Fatal("不应重复投递")
	}
	// 手动重发
	mid := m.ID
	list, _, _ := e.svc.Deliveries(e.ctx, store.NoticeDeliveryFilter{MerchantID: &mid}, store.Page{})
	if len(list) != 1 || list[0].Status != model.NoticeDelivered {
		t.Fatalf("投递记录：%+v", list)
	}
	if err := e.svc.Resend(e.ctx, list[0].ID, &mid); err != nil {
		t.Fatal(err)
	}
	e.pump()
	if e.up.count("/hook") != 2 {
		t.Fatal("重发后应再投递一次")
	}
}

// 订阅快照读取失败、事件插入失败都不能影响入账：用一个已关闭的连接池构造服务，直接调用钩子。
func TestPaidTxNeverFails(t *testing.T) {
	e := setup(t)
	m := testutil.NewMerchant(t, e.a.Pool)
	wh := e.receiver(m.ID, webhookInput(e.up.URL))
	e.subscribe(m.ID, notice.EventOrderPaid, []int64{wh.ID}, nil)
	o := testutil.NewPaidOrder(t, e.a.Pool, m.ID)

	// 让插入失败：事务里先把 notice_events 锁住不可写（改名），钩子应吞掉错误，事务仍可提交
	tx, err := e.a.Pool.Begin(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(e.ctx)
	if _, err := tx.Exec(e.ctx, `ALTER TABLE notice_events RENAME TO notice_events_x`); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.PaidTx(e.ctx, tx, o); err != nil {
		t.Fatalf("钩子不应返回错误：%v", err)
	}
	if _, err := tx.Exec(e.ctx, `SELECT 1`); err != nil {
		t.Fatalf("钩子失败后事务应仍可用：%v", err)
	}
}

// ---------------------------------------------------------------- 重试与放弃

func TestRetryBackoffAndAbandon(t *testing.T) {
	e := setup(t)
	clock := testutil.NewClock(time.Now())
	svc := notice.New(notice.Deps{Pool: e.a.Pool, Cache: e.a.Cache, Secret: e.a.Secret, Conf: e.a.Conf, Now: clock.Now, HTTP: http.DefaultClient})
	m := testutil.NewMerchant(t, e.a.Pool)
	wh, err := svc.CreateReceiver(e.ctx, m.ID, webhookInput(e.up.URL))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SaveSubscription(e.ctx, m.ID, notice.EventComplaintNew, notice.SubscriptionInput{Enabled: true, ReceiverIDs: []int64{wh.ID}}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Emit(e.ctx, notice.EventComplaintNew, m.ID, "test:retry", map[string]string{"trade_no": "T1"}); err != nil {
		t.Fatal(err)
	}
	e.up.mu.Lock()
	e.up.status = 500
	e.up.mu.Unlock()
	if _, err := svc.Dispatch(e.ctx); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < notice.MaxAttempts; i++ {
		st, err := svc.Deliver(e.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if i < notice.MaxAttempts-1 && st.Retried != 1 {
			t.Fatalf("第 %d 次应安排重试：%+v", i+1, st)
		}
		if i == notice.MaxAttempts-1 && st.Abandoned != 1 {
			t.Fatalf("最后一次应放弃：%+v", st)
		}
		// 未到重试时间不会再投递
		if st, _ := svc.Deliver(e.ctx); st.Sent+st.Retried+st.Abandoned != 0 {
			t.Fatal("退避期内不应再次投递")
		}
		clock.Advance(4 * time.Hour)
	}
	mid := m.ID
	list, _, _ := svc.Deliveries(e.ctx, store.NoticeDeliveryFilter{MerchantID: &mid}, store.Page{})
	if len(list) != 1 || list[0].Status != model.NoticeAbandoned || list[0].Attempts != notice.MaxAttempts || !strings.Contains(list[0].LastError, "HTTP 500") {
		t.Fatalf("应放弃并记录原因：%+v", list)
	}
	views, _ := svc.Receivers(e.ctx, m.ID)
	if views[0].LastError == "" || views[0].LastAt == nil {
		t.Fatal("接收地址应记录最近一次失败")
	}
}

// ---------------------------------------------------------------- 采集

func TestCollectors(t *testing.T) {
	e := setup(t)
	m := testutil.NewMerchant(t, e.a.Pool)
	ch := testutil.NewChannel(t, e.a.Pool)
	wh := e.receiver(m.ID, webhookInput(e.up.URL))
	for _, ev := range []string{notice.EventSettleResult, notice.EventRefundResult, notice.EventTransferResult, notice.EventComplaintNew, notice.EventDomainReview} {
		e.subscribe(m.ID, ev, []int64{wh.ID}, nil)
	}
	e.subscribe(m.ID, notice.EventBalanceLow, []int64{wh.ID}, map[string]string{"threshold": "50.00"})
	e.subscribe(m.ID, notice.EventLogin, []int64{wh.ID}, map[string]string{"new_ip_only": "1"})

	// 上线前就已完成的结算不补发
	old := testutil.NewSettlement(t, e.a.Pool, m.ID, 1000)
	if _, err := e.a.Pool.Exec(e.ctx, `UPDATE settlements SET status = 1, finished_at = now() - interval '1 hour' WHERE id = $1`, old.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.a.Pool.Exec(e.ctx, `UPDATE merchants SET balance = 100000 WHERE id = $1`, m.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Collect(e.ctx); err != nil { // 首次运行：初始化游标
		t.Fatal(err)
	}

	st := testutil.NewSettlement(t, e.a.Pool, m.ID, 2000)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := e.a.Pool.Exec(e.ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE settlements SET status = 3, result = '账户信息有误', finished_at = now() + interval '1 second' WHERE id = $1`, st.ID)
	o := testutil.NewPaidOrder(t, e.a.Pool, m.ID)
	rf := testutil.NewRefund(t, e.a.Pool, o, 500)
	if ok, err := store.RefundMarkSuccess(e.ctx, e.a.Pool, rf.RefundNo, "R1", model.RefundProcessing, time.Now().Add(time.Second)); err != nil || !ok {
		t.Fatal(err)
	}
	tf := testutil.NewTransfer(t, e.a.Pool, m.ID, ch.ID, 800)
	if ok, err := store.TransferMarkFailed(e.ctx, e.a.Pool, tf.BizNo, "收款账户不存在"); err != nil || !ok {
		t.Fatal(err)
	}
	if _, err := store.ComplaintUpsert(e.ctx, e.a.Pool, &model.Complaint{ChannelID: ch.ID, MerchantID: m.ID, TradeNo: o.TradeNo, ThirdID: "C1", Title: "未收到货", Kind: "服务", Amount: 1000}); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO audit_logs (actor_type, actor_id, action, target, detail, ip) VALUES (1, 1, 'domain.review', '9', $1, '192.0.2.1')`,
		`{"merchant_id":`+strconv.FormatInt(m.ID, 10)+`,"domain":"shop.example.com","status":1}`)
	// 登录：同一 IP 第二次不提醒
	for i := 0; i < 2; i++ {
		exec(`INSERT INTO audit_logs (actor_type, actor_id, action, target, detail, ip) VALUES (2, $1, 'login', 'merchant@example.com', '{"method":"sms"}', '192.0.2.7')`, m.ID)
	}
	exec(`UPDATE merchants SET balance = 1000 WHERE id = $1`, m.ID) // 10 元 < 50 元阈值

	stats, err := e.svc.Collect(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	// settle、refund、transfer、complaint（商户 + 平台）、domain、login × 2、balance
	if stats.Events != 9 {
		rows, _ := e.a.Pool.Query(e.ctx, `SELECT dedupe_key FROM notice_events`)
		for rows.Next() {
			var k string
			_ = rows.Scan(&k)
			t.Log(k)
		}
		rows.Close()
		t.Fatalf("应采集 9 个事件，实际 %d", stats.Events)
	}
	if _, err := store.NoticeEventGetByKey(e.ctx, e.a.Pool, "settle:"+strconv.FormatInt(old.ID, 10)+":1"); err == nil {
		t.Fatal("上线前完成的结算不应补发")
	}
	// 再采集一次：不重复；余额仍低于阈值也不重复提醒
	if stats, _ := e.svc.Collect(e.ctx); stats.Events != 0 {
		t.Fatalf("重复采集不应产生新事件：%d", stats.Events)
	}
	e.pump()
	got := map[string]int{}
	var bodies []string
	for _, r := range e.up.reqs {
		if r.Path == "/hook" {
			var p notice.WebhookPayload
			_ = json.Unmarshal(r.Body, &p)
			got[p.Event]++
			bodies = append(bodies, p.Content)
		}
	}
	want := map[string]int{notice.EventSettleResult: 1, notice.EventRefundResult: 1, notice.EventTransferResult: 1,
		notice.EventComplaintNew: 1, notice.EventDomainReview: 1, notice.EventLogin: 1, notice.EventBalanceLow: 1}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("事件 %s 投递 %d 次，期望 %d（全部：%v）", k, got[k], v, got)
		}
	}
	joined := strings.Join(bodies, "\n")
	for _, s := range []string{"被驳回", "账户信息有误", "收款账户不存在", "shop.example.com", "短信验证码", "10.00"} {
		if !strings.Contains(joined, s) {
			t.Errorf("通知正文缺少 %q", s)
		}
	}
	if strings.Contains(joined, "payee@example.com") {
		t.Error("收款账号应遮挡")
	}

	// 余额回到阈值以上后重新生效
	exec(`UPDATE merchants SET balance = 10000 WHERE id = $1`, m.ID)
	_, _ = e.svc.Collect(e.ctx)
	exec(`UPDATE merchants SET balance = 100 WHERE id = $1`, m.ID)
	if stats, _ := e.svc.Collect(e.ctx); stats.Events != 1 {
		t.Fatalf("余额再次跌破阈值应重新提醒：%d", stats.Events)
	}
}

func TestPlatformPendingAndChannelFail(t *testing.T) {
	e := setup(t)
	wh := e.receiver(0, webhookInput(e.up.URL))
	e.subscribe(0, notice.EventAdminPending, []int64{wh.ID}, nil)
	e.subscribe(0, notice.EventAdminChannelFail, []int64{wh.ID}, map[string]string{"count": "5"})
	if _, err := e.svc.Collect(e.ctx); err != nil {
		t.Fatal(err)
	}
	testutil.NewMerchant(t, e.a.Pool, func(m *model.Merchant) { m.Status = model.MerchantPending })
	testutil.NewMerchant(t, e.a.Pool, func(m *model.Merchant) { m.Status = model.MerchantPending })
	ch := testutil.NewChannel(t, e.a.Pool)
	m := testutil.NewMerchant(t, e.a.Pool)
	for i := 0; i < 5; i++ {
		o := testutil.NewOrder(t, e.a.Pool, m.ID, func(o *model.Order) { o.ChannelID = ch.ID })
		if _, err := e.a.Pool.Exec(e.ctx, `UPDATE orders SET created_at = now() - interval '30 minutes' WHERE trade_no = $1`, o.TradeNo); err != nil {
			t.Fatal(err)
		}
	}
	st, err := e.svc.Collect(e.ctx)
	if err != nil || st.Events != 2 {
		t.Fatalf("应采集待审核与通道失败两个事件：%+v %v", st, err)
	}
	if st, _ := e.svc.Collect(e.ctx); st.Events != 0 {
		t.Fatal("同一通道短时间内不应重复提醒")
	}
	e.pump()
	var contents []string
	for _, r := range e.up.reqs {
		var p notice.WebhookPayload
		_ = json.Unmarshal(r.Body, &p)
		contents = append(contents, p.Content)
	}
	joined := strings.Join(contents, "\n")
	if !strings.Contains(joined, "商户注册 2") || !strings.Contains(joined, ch.Name) {
		t.Fatalf("平台通知内容不正确：%s", joined)
	}
}

// 关闭消息通知后不采集、不投递。
func TestNoticeSwitchOff(t *testing.T) {
	e := setup(t)
	m := testutil.NewMerchant(t, e.a.Pool)
	wh := e.receiver(m.ID, webhookInput(e.up.URL))
	e.subscribe(m.ID, notice.EventComplaintNew, []int64{wh.ID}, nil)
	if err := e.a.Conf.Set(e.ctx, "notice_open", "0"); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Emit(e.ctx, notice.EventComplaintNew, m.ID, "off:1", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := store.NoticeEventGetByKey(e.ctx, e.a.Pool, "off:1"); err == nil {
		t.Fatal("关闭后不应登记事件")
	}
}
