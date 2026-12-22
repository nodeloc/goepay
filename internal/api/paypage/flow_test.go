package paypage_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/api/paypage"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/service/trade"
	"github.com/nodeloc/goepay/internal/sign"
	"github.com/nodeloc/goepay/internal/testutil"
)

type statusBody struct {
	Paid     bool   `json:"paid"`
	Expired  bool   `json:"expired"`
	Redirect string `json:"redirect"`
}

func (e *env) status(tradeNo string) statusBody {
	e.t.Helper()
	rec := e.get(e.path(trade.PageStatus, tradeNo), withHeader("Accept", "application/json"))
	wantStatus(e.t, rec, http.StatusOK)
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		e.t.Errorf("状态接口的 Cache-Control = %q，期望 no-store", cc)
	}
	var out statusBody
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		e.t.Fatalf("状态接口返回的不是 JSON：%v\n%s", err, rec.Body.String())
	}
	return out
}

// 令牌错误与订单不存在都是 404，并且页面内容完全一样（不泄露订单是否存在）。
func TestBadTokenIs404(t *testing.T) {
	e := newEnv(t, paypage.Options{})
	o := e.create()
	const ghost = "2099010112000099999"
	strip := func(s string) string { return nonceRe.ReplaceAllString(s, "") }

	for _, action := range []string{trade.PageSubmit, trade.PageOAuth, trade.PageReturn, trade.PageResult, trade.PageMock} {
		bad := e.get("/pay/" + action + "/" + o.TradeNo + "/" + strings.Repeat("0", len(e.a.Trade.PageToken(o.TradeNo))))
		wantStatus(t, bad, http.StatusNotFound)
		wantContains(t, bad, "页面不存在")
		wantStrictCSP(t, bad)

		missing := e.get(e.path(action, ghost))
		wantStatus(t, missing, http.StatusNotFound)
		if strip(bad.Body.String()) != strip(missing.Body.String()) {
			t.Errorf("%s：令牌错误与订单不存在的页面应当完全一致", action)
		}
		wantNotContains(t, bad, o.TradeNo, o.Name)

		// 令牌是按订单号算的，不能拿别的订单的令牌来用
		other := e.get("/pay/" + action + "/" + o.TradeNo + "/" + e.a.Trade.PageToken(ghost))
		wantStatus(t, other, http.StatusNotFound)
	}

	// 状态接口返回 JSON 404，两种情况同样无法区分
	bad := e.get("/pay/status/"+o.TradeNo+"/deadbeef", withHeader("Accept", "application/json"))
	missing := e.get(e.path(trade.PageStatus, ghost), withHeader("Accept", "application/json"))
	wantStatus(t, bad, http.StatusNotFound)
	wantStatus(t, missing, http.StatusNotFound)
	if !strings.HasPrefix(bad.Header().Get("Content-Type"), "application/json") {
		t.Errorf("状态接口的 404 应为 JSON：%q", bad.Header().Get("Content-Type"))
	}
	var b1, b2 map[string]any
	_ = json.Unmarshal(bad.Body.Bytes(), &b1)
	_ = json.Unmarshal(missing.Body.Bytes(), &b2)
	delete(b1, "request_id")
	delete(b2, "request_id")
	j1, _ := json.Marshal(b1)
	j2, _ := json.Marshal(b2)
	if string(j1) != string(j2) {
		t.Errorf("状态接口：令牌错误与订单不存在应返回相同内容：%s / %s", j1, j2)
	}

	// 不带令牌的 mock 入口：不存在的订单同样是 404
	wantStatus(t, e.get("/pay/mock/"+ghost), http.StatusNotFound)
	wantStatus(t, e.get("/pay/mock/..%2f..%2fetc"), http.StatusNotFound)
}

// 收银台：未选支付方式的订单先列出可用方式，选择后回到同一路由并渲染二维码。
func TestCashierThenQRCode(t *testing.T) {
	e := newEnv(t, paypage.Options{})
	o := e.create(func(in *trade.CreateOrderInput) {
		in.PayType = ""
		in.Name = `测试商品 <b>"加粗"</b>`
	})
	submit := e.path(trade.PageSubmit, o.TradeNo)

	rec := e.get(submit)
	wantStatus(t, rec, http.StatusOK)
	wantStrictCSP(t, rec)
	wantContains(t, rec, "选择支付方式", "10.00", o.TradeNo, submit+"?type=alipay", "测试商品 &lt;b&gt;")
	wantNotContains(t, rec, "<b>\"加粗\"</b>", "type=wxpay") // 商品名被转义；没有微信通道就不展示微信
	if e.order(o.TradeNo).ChannelID != 0 {
		t.Fatal("只是打开收银台不应选路")
	}

	// 非法的 type 参数
	wantStatus(t, e.get(submit+"?type=ALI%20PAY"), http.StatusBadRequest)

	// 选了一个没有通道的支付方式：友好提示 + 返回重选
	rec = e.get(submit + "?type=wxpay")
	if rec.Code < 400 || rec.Code >= 500 {
		t.Fatalf("没有通道的支付方式应返回 4xx，实际 %d", rec.Code)
	}
	wantContains(t, rec, "选择其他支付方式", submit)

	// 选择支付宝 → 二维码页
	rec = e.get(submit + "?type=alipay")
	wantStatus(t, rec, http.StatusOK)
	csp := wantStrictCSP(t, rec)
	if !strings.Contains(csp, "form-action 'self';") {
		t.Errorf("扫码页不应放宽 form-action：%s", csp)
	}
	wantContains(t, rec, `<svg `, "10.00", o.TradeNo, "支付宝", "扫一扫", "icons/alipay.svg",
		`"statusUrl":"`+e.path(trade.PageStatus, o.TradeNo)+`"`, `"expireIn":`, `"page":"qrcode"`)
	wantNotContains(t, rec, mockSecret, "pay.test.example/pay/mock") // 二维码内容只以图形出现
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("支付页不应被缓存：%q", rec.Header().Get("Cache-Control"))
	}
	got := e.order(o.TradeNo)
	if got.ChannelID != e.ch.ID || got.PayTypeID != testutil.PayTypeAlipay {
		t.Fatalf("选择后订单应已选路：channel=%d pay_type=%d", got.ChannelID, got.PayTypeID)
	}

	// 之后再进入（不带 type）直接是二维码页；带别的 type 也不会改变已选的支付方式
	rec = e.get(submit + "?type=wxpay")
	wantStatus(t, rec, http.StatusOK)
	wantContains(t, rec, `<svg `, "icons/alipay.svg")

	// 手机浏览器：mock 通道返回跳转 → 302 到模拟支付页
	rec = e.get(submit, withUA(uaMobile))
	wantStatus(t, rec, http.StatusFound)
	if loc := rec.Header().Get("Location"); !strings.HasSuffix(loc, "/pay/mock/"+o.TradeNo) {
		t.Errorf("手机端应跳到模拟支付页：%q", loc)
	}

	// 支付宝内：mock 通道返回自动提交表单 → 表单页（去掉内联脚本，放宽 form-action）
	rec = e.get(submit, withUA(uaAlipay))
	wantStatus(t, rec, http.StatusOK)
	csp = wantStrictCSP(t, rec)
	if !strings.Contains(csp, "form-action 'self' http: https:;") {
		t.Errorf("表单页应按上游表单的协议放宽 form-action：%s", csp)
	}
	wantContains(t, rec, `<form id="paysubmit" action="http://pay.test.example/pay/mock/`+o.TradeNo+`"`, `<button type="submit">`, `"page":"form"`)
	wantNotContains(t, rec, `getElementById("paysubmit").submit()`)
}

// 完整的 mock 支付流程：下单 → 扫码页 → 轮询未支付 → 打开 mock 页 → 模拟支付 → 状态变已支付 → 跳转地址带合法签名。
func TestMockPayFullFlow(t *testing.T) {
	e := newEnv(t, paypage.Options{})
	o := e.create(func(in *trade.CreateOrderInput) { in.Param = "attach-001" })
	submit := e.path(trade.PageSubmit, o.TradeNo)

	rec := e.get(submit)
	wantStatus(t, rec, http.StatusOK)
	wantContains(t, rec, `<svg `)

	if st := e.status(o.TradeNo); st.Paid || st.Expired || st.Redirect != "" {
		t.Fatalf("未支付订单的状态不正确：%+v", st)
	}
	// 未支付时的结果页与落地页
	rec = e.get(e.path(trade.PageResult, o.TradeNo))
	wantStatus(t, rec, http.StatusOK)
	wantContains(t, rec, "订单未支付", "继续支付")
	wantNotContains(t, rec, e.ms.ReturnURL())

	// mock 插件生成的二维码内容是不带令牌的地址
	rec = e.get("/pay/mock/" + o.TradeNo)
	wantStatus(t, rec, http.StatusFound)
	mockPath := e.path(trade.PageMock, o.TradeNo)
	if loc := rec.Header().Get("Location"); loc != mockPath {
		t.Fatalf("不带令牌的入口应跳到 %q，实际 %q", mockPath, loc)
	}
	rec = e.get(mockPath, withUA(uaMobile))
	wantStatus(t, rec, http.StatusOK)
	wantStrictCSP(t, rec)
	wantContains(t, rec, "模拟支付成功", "测试通道", "10.00", `method="post"`, `action="`+mockPath+`"`)
	wantNotContains(t, rec, mockSecret)

	// 模拟支付
	rec = e.do(http.MethodPost, mockPath, url.Values{}, withUA(uaMobile))
	wantStatus(t, rec, http.StatusOK)
	wantContains(t, rec, "支付成功", `http-equiv="refresh"`)
	wantNotContains(t, rec, mockSecret)

	paid := e.order(o.TradeNo)
	if paid.Status != model.OrderPaid || paid.PaidAt == nil || paid.APITradeNo != "MOCK"+o.TradeNo {
		t.Fatalf("订单应已支付：status=%d paid_at=%v api_trade_no=%q", paid.Status, paid.PaidAt, paid.APITradeNo)
	}

	st := e.status(o.TradeNo)
	if !st.Paid || st.Expired {
		t.Fatalf("支付后的状态不正确：%+v", st)
	}
	u, err := url.Parse(st.Redirect)
	if err != nil || !strings.HasPrefix(st.Redirect, e.ms.ReturnURL()+"?") {
		t.Fatalf("跳转地址应是订单自己的 return_url：%q", st.Redirect)
	}
	q := u.Query()
	if !sign.VerifyMD5(sign.FromValues(q), testutil.TestAPIKey, q.Get("sign")) {
		t.Fatalf("跳转地址的签名不合法：%s", u.RawQuery)
	}
	if q.Get("trade_no") != o.TradeNo || q.Get("out_trade_no") != o.OutTradeNo || q.Get("trade_status") != "TRADE_SUCCESS" ||
		q.Get("money") != "10.00" || q.Get("param") != "attach-001" {
		t.Errorf("跳转参数不正确：%v", q)
	}
	// 模拟支付后的中间页去的就是同一个地址
	wantContains(t, rec, o.OutTradeNo)

	// 支付后各入口的行为
	rec = e.get(submit)
	wantStatus(t, rec, http.StatusFound)
	if loc := rec.Header().Get("Location"); loc != e.path(trade.PageResult, o.TradeNo) {
		t.Errorf("已支付订单再次进入应去结果页：%q", loc)
	}
	rec = e.get(e.path(trade.PageResult, o.TradeNo))
	wantStatus(t, rec, http.StatusOK)
	wantContains(t, rec, "支付成功", "返回商户", "支付时间")
	rec = e.get(e.path(trade.PageReturn, o.TradeNo))
	wantStatus(t, rec, http.StatusFound)
	if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, e.ms.ReturnURL()+"?") {
		t.Errorf("已支付订单的落地页应跳回商户：%q", loc)
	}
	wantStatus(t, e.get(mockPath), http.StatusFound)

	// 重复点击「模拟支付成功」不会重复入账
	rec = e.do(http.MethodPost, mockPath, url.Values{})
	wantStatus(t, rec, http.StatusOK)
	again := e.order(o.TradeNo)
	if !again.PaidAt.Equal(*paid.PaidAt) {
		t.Error("重复模拟支付不应改变支付时间")
	}
	var tasks int
	if err := e.a.Pool.QueryRow(testutil.Ctx(t), `select count(*) from notify_tasks where trade_no = $1`, o.TradeNo).Scan(&tasks); err != nil {
		t.Fatal(err)
	}
	if tasks != 1 {
		t.Errorf("应恰好生成一条商户通知任务，实际 %d", tasks)
	}
}

// 没有 return_url 的订单支付后去平台结果页。
func TestPaidWithoutReturnURL(t *testing.T) {
	e := newEnv(t, paypage.Options{})
	o := e.create(func(in *trade.CreateOrderInput) { in.ReturnURL = "" })
	wantStatus(t, e.get(e.path(trade.PageSubmit, o.TradeNo)), http.StatusOK)
	rec := e.do(http.MethodPost, e.path(trade.PageMock, o.TradeNo), url.Values{})
	wantStatus(t, rec, http.StatusOK)
	result := e.path(trade.PageResult, o.TradeNo)
	if st := e.status(o.TradeNo); !st.Paid || st.Redirect != result {
		t.Fatalf("没有 return_url 时应去结果页：%+v", st)
	}
	rec = e.get(result)
	wantContains(t, rec, "支付成功")
	wantNotContains(t, rec, "返回商户")
}

// mock 支付页只对 mock 通道的订单开放：真实通道的订单不能在这里被标记为已支付。
func TestMockPageOnlyForMockChannel(t *testing.T) {
	e := newEnv(t, paypage.Options{})
	e.addChannel(func(c *model.Channel) {
		c.PayTypeID = testutil.PayTypeWxpay
		c.Plugin = returnPlugin
	})
	o := e.create(func(in *trade.CreateOrderInput) { in.PayType = "wxpay" })
	wantStatus(t, e.get(e.path(trade.PageSubmit, o.TradeNo)), http.StatusOK)

	wantStatus(t, e.get("/pay/mock/"+o.TradeNo), http.StatusNotFound)
	wantStatus(t, e.get(e.path(trade.PageMock, o.TradeNo)), http.StatusNotFound)
	wantStatus(t, e.do(http.MethodPost, e.path(trade.PageMock, o.TradeNo), url.Values{}), http.StatusNotFound)
	if e.order(o.TradeNo).Status != model.OrderUnpaid {
		t.Fatal("非 mock 通道的订单不应被模拟支付")
	}

	// 尚未选路的订单（收银台）同样没有 mock 页
	c := e.create(func(in *trade.CreateOrderInput) { in.PayType = "" })
	wantStatus(t, e.get("/pay/mock/"+c.TradeNo), http.StatusNotFound)
	wantStatus(t, e.do(http.MethodPost, e.path(trade.PageMock, c.TradeNo), url.Values{}), http.StatusNotFound)
}

// 同步跳转参数来自浏览器：没有通过验签就不能入账。
func TestReturnWithoutValidSignatureDoesNotCredit(t *testing.T) {
	e := newEnv(t, paypage.Options{})
	o := e.create()
	wantStatus(t, e.get(e.path(trade.PageSubmit, o.TradeNo)), http.StatusOK)
	ret := e.path(trade.PageReturn, o.TradeNo)

	forged := url.Values{
		"trade_no": {o.TradeNo}, "out_trade_no": {o.OutTradeNo}, "trade_status": {"TRADE_SUCCESS"},
		"amount": {"10.00"}, "api_trade_no": {"FAKE1"}, "buyer": {"attacker"}, "sign": {strings.Repeat("ab", 32)},
	}
	for _, rec := range []*httptest.ResponseRecorder{
		e.get(ret + "?" + forged.Encode()),
		e.do(http.MethodPost, ret, forged),
		e.get(ret),
	} {
		wantStatus(t, rec, http.StatusOK)
		wantStrictCSP(t, rec)
		wantContains(t, rec, "支付结果确认中", `"page":"pending"`, `"statusUrl"`)
		wantNotContains(t, rec, "attacker", "FAKE1")
	}
	if got := e.order(o.TradeNo); got.Status != model.OrderUnpaid {
		t.Fatalf("伪造的同步跳转不应让订单入账：status=%d", got.Status)
	}
	if st := e.status(o.TradeNo); st.Paid {
		t.Fatal("伪造的同步跳转后状态接口不应返回已支付")
	}
}

// 落地页会向上游主动查单一次（结果来自上游而不是浏览器），查到已支付才入账。
func TestReturnConfirmsByUpstreamQuery(t *testing.T) {
	e := newEnv(t, paypage.Options{}, func(c *model.Channel) { c.Config = mockConfig(`"query_paid":"1"`) })
	o := e.create()
	wantStatus(t, e.get(e.path(trade.PageSubmit, o.TradeNo)), http.StatusOK)

	rec := e.get(e.path(trade.PageReturn, o.TradeNo))
	wantStatus(t, rec, http.StatusFound)
	if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, e.ms.ReturnURL()+"?") {
		t.Fatalf("上游确认已支付后应跳回商户：%q", loc)
	}
	if e.order(o.TradeNo).Status != model.OrderPaid {
		t.Fatal("上游查单确认已支付后订单应入账")
	}
}

// 通道实现了 Returner：验签失败、订单号对不上都不入账；验签通过且上游确认成功才入账。
func TestReturnWithReturnerPlugin(t *testing.T) {
	e := newEnv(t, paypage.Options{})
	e.addChannel(func(c *model.Channel) {
		c.PayTypeID = testutil.PayTypeWxpay
		c.Plugin = returnPlugin
	})
	mk := func() (*model.Order, string) {
		o := e.create(func(in *trade.CreateOrderInput) { in.PayType = "wxpay" })
		rec := e.get(e.path(trade.PageSubmit, o.TradeNo))
		wantStatus(t, rec, http.StatusOK)
		wantContains(t, rec, `<svg `, "微信")
		return o, e.path(trade.PageReturn, o.TradeNo)
	}
	args := func(sig, outNo, state string) string {
		return "?" + url.Values{"sig": {sig}, "out_no": {outNo}, "state": {state}, "amount": {"10.00"}}.Encode()
	}

	o, ret := mk()
	other, _ := mk()
	cases := []struct{ name, query string }{
		{"签名不对", args("forged", o.TradeNo, "paid")},
		{"签名正确但订单号是别人的", args("valid", other.TradeNo, "paid")},
		{"签名正确但上游说未支付", args("valid", o.TradeNo, "wait")},
	}
	for _, c := range cases {
		rec := e.get(ret + c.query)
		wantStatus(t, rec, http.StatusOK)
		wantContains(t, rec, "支付结果确认中")
		if e.order(o.TradeNo).Status != model.OrderUnpaid || e.order(other.TradeNo).Status != model.OrderUnpaid {
			t.Fatalf("%s：不应入账", c.name)
		}
	}

	rec := e.get(ret + args("valid", o.TradeNo, "paid"))
	wantStatus(t, rec, http.StatusFound)
	if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, e.ms.ReturnURL()+"?") {
		t.Fatalf("验签通过后应跳回商户：%q", loc)
	}
	got := e.order(o.TradeNo)
	if got.Status != model.OrderPaid || got.APITradeNo != "UP"+o.TradeNo {
		t.Fatalf("验签通过后订单应入账：status=%d api_trade_no=%q", got.Status, got.APITradeNo)
	}
	if e.order(other.TradeNo).Status != model.OrderUnpaid {
		t.Fatal("另一笔订单不应受影响")
	}

	// 回归：同一订单每分钟只处理有限次跳转参数，超出后不再调用插件（页面照常显示，等异步通知或查单）
	third, ret3 := mk()
	for i := 0; i < 10; i++ {
		wantStatus(t, e.get(ret3+args("forged", third.TradeNo, "paid")), http.StatusOK)
	}
	wantStatus(t, e.get(ret3+args("valid", third.TradeNo, "paid")), http.StatusOK)
	if e.order(third.TradeNo).Status != model.OrderUnpaid {
		t.Fatal("超过次数后不应再处理跳转参数")
	}
}

// 已关闭、已超时的订单给出明确提示，不再发起支付。
func TestClosedAndExpiredOrders(t *testing.T) {
	e := newEnv(t, paypage.Options{})
	now := time.Now()
	past := now.Add(-time.Minute)
	closed := testutil.NewOrder(t, e.a.Pool, e.m.ID, func(o *model.Order) { o.ClosedAt = &past })
	expired := testutil.NewOrder(t, e.a.Pool, e.m.ID, func(o *model.Order) { o.ExpireAt = &past })

	for _, c := range []struct {
		o       *model.Order
		heading string
	}{{closed, "订单已关闭"}, {expired, "订单已超时"}} {
		for _, action := range []string{trade.PageSubmit, trade.PageReturn} {
			rec := e.get(e.path(action, c.o.TradeNo))
			wantStatus(t, rec, http.StatusGone)
			wantContains(t, rec, c.heading)
		}
		if st := e.status(c.o.TradeNo); st.Paid || !st.Expired {
			t.Errorf("%s：状态接口应返回 expired：%+v", c.heading, st)
		}
		rec := e.get(e.path(trade.PageResult, c.o.TradeNo))
		wantStatus(t, rec, http.StatusOK)
		wantContains(t, rec, "订单已关闭")
		wantNotContains(t, rec, "继续支付")
	}
}

// 状态轮询有限速，超限返回 429（JSON）。
func TestStatusRateLimit(t *testing.T) {
	e := newEnv(t, paypage.Options{})
	o := testutil.NewOrder(t, e.a.Pool, e.m.ID)
	p := e.path(trade.PageStatus, o.TradeNo)
	limited := 0
	for i := 0; i < 100; i++ {
		rec := e.get(p, withHeader("Accept", "application/json"))
		switch rec.Code {
		case http.StatusOK:
			if limited > 0 {
				t.Fatal("被限速之后不应再放行")
			}
		case http.StatusTooManyRequests:
			limited++
			if i < 60 {
				t.Fatalf("第 %d 次请求就被限速，阈值过低（前端每 2 秒轮询一次）", i+1)
			}
		default:
			t.Fatalf("意外的状态码 %d", rec.Code)
		}
	}
	if limited == 0 {
		t.Fatal("100 次连续请求应触发限速")
	}
	// 限速按 IP + 订单号计：别的 IP 不受影响
	wantStatus(t, e.get(p, withIP("192.0.2.77")), http.StatusOK)
}

var formIDRe = regexp.MustCompile(`name="form_id" value="([0-9a-f]{32})"`)

// 商户收款码：展示脱敏的商户名，校验金额，创建订单后进入支付流程；同一张表单只创建一笔订单。
func TestPayCode(t *testing.T) {
	e := newEnv(t, paypage.Options{})
	ctx := testutil.Ctx(t)
	page := "/paypage/" + itoa(e.m.ID) + "/" + e.a.Trade.PayCodeToken(e.m.ID)

	// 令牌错误、商户不存在：404
	wantStatus(t, e.get("/paypage/"+itoa(e.m.ID)+"/"+strings.Repeat("0", 32)), http.StatusNotFound)
	wantStatus(t, e.get("/paypage/"+itoa(e.m.ID+999)+"/"+e.a.Trade.PayCodeToken(e.m.ID)), http.StatusNotFound)
	wantStatus(t, e.get("/paypage/"+itoa(e.m.ID+999)+"/"+e.a.Trade.PayCodeToken(e.m.ID+999)), http.StatusNotFound)
	wantStatus(t, e.get("/paypage/abc/"+e.a.Trade.PayCodeToken(e.m.ID)), http.StatusNotFound)

	rec := e.get(page, withUA(uaMobile))
	wantStatus(t, rec, http.StatusOK)
	wantStrictCSP(t, rec)
	wantContains(t, rec, "测**户", `name="money"`, "确认付款", `value="alipay" checked`)
	wantNotContains(t, rec, "测试商户", *e.m.Email, e.m.SettleAccount, testutil.TestAPIKey)
	fm := formIDRe.FindStringSubmatch(rec.Body.String())
	if fm == nil {
		t.Fatal("页面上没有 form_id")
	}
	formID := fm[1]

	count := func() int {
		var n int
		if err := e.a.Pool.QueryRow(ctx, `select count(*) from orders where merchant_id = $1`, e.m.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// 金额校验
	for _, money := range []string{"", "abc", "0", "-5", "1.234", "0.00"} {
		rec := e.do(http.MethodPost, page, url.Values{"money": {money}, "type": {"alipay"}, "form_id": {formID}})
		wantStatus(t, rec, http.StatusUnprocessableEntity)
		wantContains(t, rec, `role="alert"`)
	}
	if err := e.a.Conf.Set(ctx, sysconf.KeyPayMaxAmount, "500.00"); err != nil {
		t.Fatal(err)
	}
	rec = e.do(http.MethodPost, page, url.Values{"money": {"500.01"}, "type": {"alipay"}, "form_id": {formID}})
	wantStatus(t, rec, http.StatusUnprocessableEntity)
	wantContains(t, rec, "金额不能超过 500.00 元", `value="500.01"`)
	// 表单编号不合法
	wantStatus(t, e.do(http.MethodPost, page, url.Values{"money": {"12.34"}, "type": {"alipay"}, "form_id": {"x"}}), http.StatusBadRequest)
	if count() != 0 {
		t.Fatal("校验未通过时不应创建订单")
	}

	// 正常下单
	form := url.Values{"money": {"12.34"}, "type": {"alipay"}, "remark": {"午餐 <script>"}, "form_id": {formID}}
	rec = e.do(http.MethodPost, page, form, withUA(uaMobile))
	skipIfStubPage(t, rec)
	wantStatus(t, rec, http.StatusOK)
	wantStrictCSP(t, rec)
	m := regexp.MustCompile(`/pay/submit/([0-9A-Za-z_-]+)/([0-9a-f]+)`).FindStringSubmatch(rec.Body.String())
	if m == nil {
		t.Fatalf("下单后应前往支付页：\n%s", excerpt(rec.Body.String()))
	}
	wantContains(t, rec, `http-equiv="refresh"`)
	o := e.order(m[1])
	if o.BizType != model.BizQRCode || o.Amount != 1234 || o.MerchantID != e.m.ID || o.PayTypeID != testutil.PayTypeAlipay ||
		!strings.Contains(o.Name, "午餐 <script>") || o.ReturnURL != "" || o.Device != "mobile" {
		t.Fatalf("收款码订单不正确：%+v", o)
	}
	if !e.a.Trade.VerifyPageToken(m[1], m[2]) {
		t.Fatal("下单后给出的支付页令牌不正确")
	}

	// 同一张表单重复提交：还是这笔订单
	rec = e.do(http.MethodPost, page, form, withUA(uaMobile))
	wantStatus(t, rec, http.StatusOK)
	wantContains(t, rec, m[0])
	if count() != 1 {
		t.Fatalf("重复提交不应再创建订单，实际 %d 笔", count())
	}

	// 进入支付流程：手机端 mock 通道跳到模拟支付页；备注作为商品名展示时被转义
	rec = e.get(m[0], withUA(uaMobile))
	wantStatus(t, rec, http.StatusFound)
	rec = e.get(m[0])
	wantStatus(t, rec, http.StatusOK)
	wantContains(t, rec, `<svg `, "12.34", "午餐 &lt;script&gt;")

	// 收款码订单支付后没有商户跳转，去平台结果页
	wantStatus(t, e.do(http.MethodPost, e.path(trade.PageMock, o.TradeNo), url.Values{}), http.StatusOK)
	if st := e.status(o.TradeNo); !st.Paid || st.Redirect != e.path(trade.PageResult, o.TradeNo) {
		t.Fatalf("收款码订单支付后的去向不正确：%+v", st)
	}

	// 商户被关闭收款后，收款码页不可用
	if _, err := e.a.Pool.Exec(ctx, `update merchants set pay_status = 0 where id = $1`, e.m.ID); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, e.get(page), http.StatusForbidden)
	wantStatus(t, e.do(http.MethodPost, page, url.Values{"money": {"1.00"}, "form_id": {strings.Repeat("a", 32)}}), http.StatusForbidden)
	if count() != 1 {
		t.Fatal("商户关闭收款后不应再创建订单")
	}
}

// 收款码下单按 IP 限速。
func TestPayCodeRateLimit(t *testing.T) {
	e := newEnv(t, paypage.Options{})
	page := "/paypage/" + itoa(e.m.ID) + "/" + e.a.Trade.PayCodeToken(e.m.ID)
	limited := false
	for i := 0; i < 20; i++ {
		id := strings.Repeat("0", 30) + string("0123456789abcdef"[i/16]) + string("0123456789abcdef"[i%16])
		rec := e.do(http.MethodPost, page, url.Values{"money": {"1.00"}, "type": {"alipay"}, "form_id": {id}})
		skipIfStubPage(t, rec)
		switch rec.Code {
		case http.StatusOK:
			if limited {
				t.Fatal("被限速之后不应再放行")
			}
		case http.StatusTooManyRequests:
			limited = true
			if i < 5 {
				t.Fatalf("第 %d 次下单就被限速", i+1)
			}
		default:
			t.Fatalf("意外的状态码 %d\n%s", rec.Code, excerpt(rec.Body.String()))
		}
	}
	if !limited {
		t.Fatal("连续 20 次下单应触发限速")
	}
	var n int
	if err := e.a.Pool.QueryRow(testutil.Ctx(t), `select count(*) from orders where merchant_id = $1`, e.m.ID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n >= 20 {
		t.Fatalf("限速后不应继续创建订单，实际 %d 笔", n)
	}
}

func skipIfStubPage(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if rec.Code == http.StatusNotImplemented {
		t.Skip("交易核心尚未实现，跳过")
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// 设置了「上游订单号前缀」：mock「上游」拿到的商户订单号带前缀，买家页面、商户回调与跳转参数里仍是平台订单号。
func TestMockPayFlowWithUpstreamPrefix(t *testing.T) {
	e := newEnv(t, paypage.Options{})
	ctx := testutil.Ctx(t)
	if err := e.a.Conf.Set(ctx, sysconf.KeyUpstreamTradeNoPrefix, "GP"); err != nil {
		t.Fatal(err)
	}
	o := e.create()
	if o.UpstreamNo != "GP"+o.TradeNo || strings.HasPrefix(o.TradeNo, "GP") {
		t.Fatalf("订单应记下带前缀的上游订单号：trade_no=%q upstream_no=%q", o.TradeNo, o.UpstreamNo)
	}
	submit := e.path(trade.PageSubmit, o.TradeNo)

	// 手机端：mock 通道返回的跳转地址里是上游订单号
	rec := e.get(submit, withUA(uaMobile))
	wantStatus(t, rec, http.StatusFound)
	if loc := rec.Header().Get("Location"); !strings.HasSuffix(loc, "/pay/mock/"+o.UpstreamNo) {
		t.Fatalf("mock 通道收到的商户订单号应带前缀：%q", loc)
	}
	// 入口按上游订单号找到订单，再跳到以平台订单号寻址的页面
	rec = e.get("/pay/mock/" + o.UpstreamNo)
	wantStatus(t, rec, http.StatusFound)
	mockPath := e.path(trade.PageMock, o.TradeNo)
	if loc := rec.Header().Get("Location"); loc != mockPath {
		t.Fatalf("入口应跳到 %q，实际 %q", mockPath, loc)
	}
	// 带前缀的订单不能用裸的平台订单号当作上游订单号找到
	wantStatus(t, e.get("/pay/mock/"+o.TradeNo), http.StatusNotFound)

	rec = e.do(http.MethodPost, mockPath, url.Values{}, withUA(uaMobile))
	wantStatus(t, rec, http.StatusOK)
	wantContains(t, rec, "支付成功")
	paid := e.order(o.TradeNo)
	if paid.Status != model.OrderPaid || paid.APITradeNo != "MOCK"+o.UpstreamNo {
		t.Fatalf("订单应已支付：status=%d api_trade_no=%q", paid.Status, paid.APITradeNo)
	}

	// 给商户的跳转参数里只有平台订单号
	st := e.status(o.TradeNo)
	u, err := url.Parse(st.Redirect)
	if err != nil || !st.Paid {
		t.Fatalf("支付后的状态不正确：%+v", st)
	}
	if q := u.Query(); q.Get("trade_no") != o.TradeNo || strings.Contains(u.RawQuery, o.UpstreamNo) {
		t.Fatalf("商户看到的订单号应是平台订单号：%s", u.RawQuery)
	}
}
