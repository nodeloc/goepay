package paypal

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
	"github.com/nodeloc/goepay/internal/money"
)

var ctx = context.Background()

// isUnknown 断言 err 属于「结果未知」：不是业务错误，且能被 chutil.IsUnknownOutcome 识别。
func isUnknown(err error) bool {
	var ce *channel.Error
	return err != nil && !errors.As(err, &ce) && chutil.IsUnknownOutcome(err)
}

func bizError(err error) *channel.Error {
	var ce *channel.Error
	if errors.As(err, &ce) {
		return ce
	}
	return nil
}

// ---------------------------------------------------------------- access token

// queryOnce 发起一次最简单的业务调用（查一个未支付的订单）。
func queryOnce(t *testing.T, p *Plugin, ch *channel.Channel) {
	t.Helper()
	o := testOrder()
	o.APITradeNo = testOrderID
	if paid, err := p.Query(ctx, ch, o); err != nil || paid != nil {
		t.Fatalf("Query = %+v, %v", paid, err)
	}
}

func createdOrderServer(t *testing.T) *ppServer {
	s := newPPServer(t)
	s.reply("GET /v2/checkout/orders/"+testOrderID, http.StatusOK, orderBody(testOrderID, "CREATED"))
	return s
}

func TestTokenFetchedOnceAndSentAsBearer(t *testing.T) {
	s := createdOrderServer(t)
	p, _ := newPlugin(s.srv.Client())
	ch := testChannel(s.srv.URL)
	for i := 0; i < 3; i++ {
		queryOnce(t, p, ch)
	}
	if n, bad := s.stats(); n != 1 || bad != 0 {
		t.Fatalf("取 token %d 次、鉴权失败 %d 次，期望 1 / 0", n, bad)
	}
	for _, c := range s.all() {
		if got := c.Header.Get("Authorization"); got != "Bearer A21AAtest-access-token-0001" {
			t.Errorf("Authorization = %q", got)
		}
	}
}

func TestTokenConcurrentSingleFetch(t *testing.T) {
	s := createdOrderServer(t)
	s.tokenDelay = 30 * time.Millisecond // 拉长取 token 的时间，让并发请求都撞上
	p, _ := newPlugin(s.srv.Client())
	ch := testChannel(s.srv.URL)
	var wg sync.WaitGroup
	errs := make(chan error, 20)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			o := testOrder()
			o.APITradeNo = testOrderID
			if _, err := p.Query(ctx, ch, o); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("并发调用失败: %v", err)
	}
	if n, _ := s.stats(); n != 1 {
		t.Fatalf("20 个并发请求取了 %d 次 token，期望 1 次", n)
	}
	if got := len(s.all()); got != 20 {
		t.Errorf("业务请求 %d 次，期望 20 次", got)
	}
}

func TestTokenRefreshedBeforeExpiry(t *testing.T) {
	s := createdOrderServer(t)
	s.tokenTTL = 3600
	p, ck := newPlugin(s.srv.Client())
	ch := testChannel(s.srv.URL)
	queryOnce(t, p, ch)
	ck.Add(3539 * time.Second) // 距到期 61 秒：仍可用
	queryOnce(t, p, ch)
	if n, _ := s.stats(); n != 1 {
		t.Fatalf("到期前 61 秒不应刷新, 取 token %d 次", n)
	}
	ck.Add(2 * time.Second) // 距到期 59 秒：提前刷新
	queryOnce(t, p, ch)
	if n, _ := s.stats(); n != 2 {
		t.Fatalf("到期前 60 秒内应刷新, 取 token %d 次", n)
	}
	if got := s.last().Header.Get("Authorization"); got != "Bearer A21AAtest-access-token-0002" {
		t.Errorf("刷新后应使用新 token, Authorization = %q", got)
	}
}

func TestTokenRefetchedAfter401(t *testing.T) {
	s := createdOrderServer(t)
	p, _ := newPlugin(s.srv.Client())
	ch := testChannel(s.srv.URL)
	queryOnce(t, p, ch)
	s.revoke() // 上游提前作废了 token，但本地缓存还认为它有效
	queryOnce(t, p, ch)
	if n, bad := s.stats(); n != 2 || bad != 1 {
		t.Fatalf("取 token %d 次、鉴权失败 %d 次，期望 2 / 1", n, bad)
	}
	queryOnce(t, p, ch) // 新 token 已进缓存
	if n, bad := s.stats(); n != 2 || bad != 1 {
		t.Fatalf("重取的 token 应被缓存, 取 token %d 次、鉴权失败 %d 次", n, bad)
	}
}

func TestPersistent401IsUnknown(t *testing.T) {
	s := newPPServer(t)
	s.rejectAll = true
	p, _ := newPlugin(s.srv.Client())
	res, err := p.Refund(ctx, refundReq(testChannel(s.srv.URL)))
	if res != nil || !isUnknown(err) {
		t.Fatalf("鉴权反复失败应为结果未知, got res=%+v err=%v", res, err)
	}
	if n, bad := s.stats(); n != 2 || bad != 2 {
		t.Errorf("应重取一次 token 后放弃, 取 token %d 次、鉴权失败 %d 次", n, bad)
	}
	assertNoLeak(t, s, err)
}

func TestTokenBadCredentials(t *testing.T) {
	s := newPPServer(t)
	p, _ := newPlugin(s.srv.Client())
	const wrong = "wrong-secret-value-0000000000000000"
	_, err := p.Submit(ctx, submitReq(testChannel(s.srv.URL, "client_secret", wrong)))
	ce := bizError(err)
	if ce == nil || ce.Code != "invalid_client" || !strings.Contains(ce.Msg, "凭证") {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), wrong) || strings.Contains(err.Error(), testClientID) {
		t.Errorf("错误信息不得包含凭证: %v", err)
	}
	if s.keys() != "" {
		t.Errorf("凭证错误不应请求业务接口, got %s", s.keys())
	}
}

func TestTokenIsolatedPerCredential(t *testing.T) {
	s := createdOrderServer(t)
	s.creds["AnotherClientId0000000000000001"] = "another-secret-0000000000000001"
	p, _ := newPlugin(s.srv.Client())
	a := testChannel(s.srv.URL)
	b := testChannel(s.srv.URL, "client_id", "AnotherClientId0000000000000001", "client_secret", "another-secret-0000000000000001")
	queryOnce(t, p, a)
	queryOnce(t, p, b)
	queryOnce(t, p, a)
	queryOnce(t, p, b)
	if n, _ := s.stats(); n != 2 {
		t.Fatalf("两套凭证应各取一次 token, 实际 %d 次", n)
	}
	calls := s.all()
	if calls[0].Header.Get("Authorization") == calls[1].Header.Get("Authorization") {
		t.Error("不同凭证不应共用 token")
	}
	// 同一 Client ID 但密钥填错的通道拿不到别人缓存的 token。
	_, err := p.Query(ctx, testChannel(s.srv.URL, "client_secret", "typo"), &channel.Order{TradeNo: testTradeNo, APITradeNo: testOrderID})
	if bizError(err) == nil {
		t.Fatalf("密钥错误的通道应取 token 失败, err = %v", err)
	}
}

func TestTokenEndpointFailureIsUnknown(t *testing.T) {
	s := newPPServer(t)
	s.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "<html>bad gateway</html>", http.StatusBadGateway)
	})
	p, _ := newPlugin(s.srv.Client())
	res, err := p.Refund(ctx, refundReq(testChannel(s.srv.URL)))
	if res != nil || !isUnknown(err) {
		t.Fatalf("res = %+v err = %v", res, err)
	}
}

func TestTokenCacheUnit(t *testing.T) {
	tc := newTokenCache()
	now := fixedNow
	if tc.get("k", now) != "" {
		t.Fatal("空缓存不应返回 token")
	}
	e := tc.entry("k", now)
	tc.put(e, "tok-1", now.Add(time.Hour))
	if tc.get("k", now) != "tok-1" || tc.get("k", now.Add(time.Hour-tokenSkew)) != "" {
		t.Error("有效期判断不正确")
	}
	tc.invalidate("k", "tok-0") // 作废的不是当前 token：不受影响
	if tc.get("k", now) != "tok-1" {
		t.Error("作废旧 token 不应影响新 token")
	}
	tc.invalidate("k", "tok-1")
	if tc.get("k", now) != "" {
		t.Error("作废后不应再返回")
	}
	if tc.entry("k", now) != e {
		t.Error("同一个 key 应复用条目")
	}
	// 条目过多时清理已过期的。
	for i := 0; i < maxTokenEntries+10; i++ {
		tc.put(tc.entry("old-"+strings.Repeat("x", i), now), "t", now.Add(-time.Minute))
	}
	tc.mu.Lock()
	n := len(tc.items)
	tc.mu.Unlock()
	if n > maxTokenEntries {
		t.Errorf("过期条目未被清理, 共 %d 条", n)
	}
}

// ---------------------------------------------------------------- 配置

func TestLoadConfig(t *testing.T) {
	c, err := loadConfig(&channel.Channel{Config: map[string]string{"client_id": " id ", "client_secret": "s"}})
	if err != nil || c.apiBase != liveAPIBase || c.currency != "USD" || c.decimals != 2 || c.rate != 0 || c.clientID != "id" {
		t.Fatalf("默认配置 = %+v, %v", c, err)
	}
	c, err = loadConfig(&channel.Channel{Config: map[string]string{"client_id": "id", "client_secret": "s", "mode": "sandbox", "currency": "jpy", "exchange_rate": "0.047"}})
	if err != nil || c.apiBase != sandboxAPIBase || c.currency != "JPY" || c.decimals != 0 || c.rate != 4_700_000 {
		t.Fatalf("沙箱配置 = %+v, %v", c, err)
	}
	c, err = loadConfig(testChannel("https://paypal-proxy.example.com/", "mode", "live"))
	if err != nil || c.apiBase != "https://paypal-proxy.example.com" {
		t.Fatalf("自定义接口地址 = %+v, %v", c, err)
	}
	bad := []struct {
		name string
		ch   *channel.Channel
		want string
	}{
		{"通道为空", nil, "通道参数缺失"},
		{"缺 client_id", testChannel("", "client_id", ""), "Client ID"},
		{"缺 client_secret", testChannel("", "client_secret", " "), "Client Secret"},
		{"未知环境", testChannel("", "mode", "prod"), "运行环境"},
		{"接口地址非法", testChannel("ftp://paypal.example.com"), "接口地址"},
		{"不支持的货币", testChannel("", "currency", "XYZ"), "收款货币"},
		{"汇率非法", testChannel("", "exchange_rate", "abc"), "汇率"},
		{"汇率为 0", testChannel("", "exchange_rate", "0"), "汇率"},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			_, err := loadConfig(tc.ch)
			if ce := bizError(err); ce == nil || !strings.Contains(ce.Msg, tc.want) {
				t.Fatalf("err = %v, 期望包含 %q 的业务错误", err, tc.want)
			}
		})
	}
	for _, cur := range currencies {
		if d, ok := currencyDecimals(cur.code); !ok || d != cur.decimals || (d != 0 && d != 2) {
			t.Errorf("货币 %s 的小数位数定义不正确", cur.code)
		}
	}
	for _, zero := range []string{"JPY", "HUF", "TWD"} {
		if d, _ := currencyDecimals(zero); d != 0 {
			t.Errorf("%s 应为零小数货币", zero)
		}
	}
}

func TestValidID(t *testing.T) {
	for _, ok := range []string{testOrderID, "abc-DEF-123", "0"} {
		if !validID(ok) {
			t.Errorf("validID(%q) 应为 true", ok)
		}
	}
	for _, bad := range []string{"", "a/b", "../x", "a b", "a?b=1", "a%2Fb", "订单", strings.Repeat("A", 65)} {
		if validID(bad) {
			t.Errorf("validID(%q) 应为 false", bad)
		}
	}
}

// ---------------------------------------------------------------- 下单

func submitReq(ch *channel.Channel) *channel.PayRequest {
	return &channel.PayRequest{
		Channel: ch, Order: testOrder(), Method: channel.MethodWeb, Device: channel.DevicePC,
		NotifyURL: "https://pay.example.com/pay/notify/2026121110000000001",
		ReturnURL: testReturnURL,
		SiteURL:   "https://pay.example.com/",
	}
}

const approveURL = "https://www.example.com/checkoutnow?token=" + testOrderID

func createdResp(rel string) string {
	return `{"id":"` + testOrderID + `","status":"PAYER_ACTION_REQUIRED","links":[` +
		`{"href":"https://api.example.com/v2/checkout/orders/` + testOrderID + `","rel":"self","method":"GET"},` +
		`{"href":"` + approveURL + `","rel":"` + rel + `","method":"GET"}]}`
}

func TestSubmitMatrix(t *testing.T) {
	cases := []struct {
		name    string
		method  channel.Method
		device  channel.Device
		rel     string
		wantErr error
	}{
		{name: "web PC", method: channel.MethodWeb, device: channel.DevicePC, rel: "payer-action"},
		{name: "web 手机", method: channel.MethodWeb, device: channel.DeviceMobile, rel: "payer-action"},
		{name: "web 微信内", method: channel.MethodWeb, device: channel.DeviceWechat, rel: "payer-action"},
		{name: "web 支付宝内", method: channel.MethodWeb, device: channel.DeviceAlipay, rel: "payer-action"},
		{name: "jump", method: channel.MethodJump, device: channel.DeviceMobile, rel: "payer-action"},
		{name: "未指定方法", method: "", device: "", rel: "payer-action"},
		{name: "旧式 approve 链接", method: channel.MethodWeb, device: channel.DevicePC, rel: "approve"},
		{name: "jsapi", method: channel.MethodJSAPI, device: channel.DeviceWechat, wantErr: channel.ErrNotSupported},
		{name: "app", method: channel.MethodApp, device: channel.DeviceMobile, wantErr: channel.ErrNotSupported},
		{name: "scan", method: channel.MethodScan, device: channel.DevicePC, wantErr: channel.ErrNotSupported},
		{name: "applet", method: channel.MethodApplet, device: channel.DeviceWechat, wantErr: channel.ErrNotSupported},
		{name: "未知方法", method: "weird", device: channel.DevicePC, wantErr: channel.ErrNotSupported},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newPPServer(t)
			s.reply("POST /v2/checkout/orders", http.StatusCreated, createdResp(tc.rel))
			p, _ := newPlugin(s.srv.Client())
			req := submitReq(testChannel(s.srv.URL))
			req.Method, req.Device = tc.method, tc.device
			res, err := p.Submit(ctx, req)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				if n, _ := s.stats(); n != 0 || s.keys() != "" {
					t.Errorf("不支持的场景不应请求上游")
				}
				return
			}
			if err != nil {
				t.Fatalf("Submit: %v", err)
			}
			if res.Type != channel.ResultJump || res.URL != approveURL || res.APITradeNo != testOrderID {
				t.Fatalf("res = %+v", res)
			}
			if s.keys() != "POST /v2/checkout/orders" {
				t.Errorf("keys = %s", s.keys())
			}
		})
	}
}

// dig 按路径取嵌套 JSON 中的值；数字下标用于数组。
func dig(v any, path ...any) any {
	for _, k := range path {
		switch key := k.(type) {
		case string:
			m, ok := v.(map[string]any)
			if !ok {
				return nil
			}
			v = m[key]
		case int:
			a, ok := v.([]any)
			if !ok || key >= len(a) {
				return nil
			}
			v = a[key]
		}
	}
	return v
}

func TestSubmitRequest(t *testing.T) {
	s := newPPServer(t)
	s.reply("POST /v2/checkout/orders", http.StatusCreated, createdResp("payer-action"))
	p, ck := newPlugin(s.srv.Client())
	ch := testChannel(s.srv.URL)
	if _, err := p.Submit(ctx, submitReq(ch)); err != nil {
		t.Fatal(err)
	}
	c := s.last()
	if got := c.Header.Get("PayPal-Request-Id"); got != testTradeNo {
		t.Errorf("PayPal-Request-Id = %q，应为平台订单号", got)
	}
	if got := c.Header.Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q", got)
	}
	want := []struct {
		path []any
		val  any
	}{
		{[]any{"intent"}, "CAPTURE"},
		{[]any{"purchase_units", 0, "amount", "currency_code"}, "USD"},
		{[]any{"purchase_units", 0, "amount", "value"}, "12.30"},
		{[]any{"purchase_units", 0, "description"}, "VIP会员 <1&2>"},
		{[]any{"purchase_units", 0, "custom_id"}, testTradeNo},
		{[]any{"purchase_units", 0, "invoice_id"}, testTradeNo},
		{[]any{"payment_source", "paypal", "experience_context", "return_url"}, testReturnURL},
		{[]any{"payment_source", "paypal", "experience_context", "cancel_url"}, testReturnURL},
		{[]any{"payment_source", "paypal", "experience_context", "user_action"}, "PAY_NOW"},
	}
	for _, w := range want {
		if got := dig(c.JSON, w.path...); got != w.val {
			t.Errorf("%v = %v, want %v", w.path, got, w.val)
		}
	}
	if units, _ := c.JSON["purchase_units"].([]any); len(units) != 1 {
		t.Errorf("purchase_units 应只有一项")
	}

	// 幂等：同一订单在不同时间、不同设备再次提交，请求体必须逐字节相同（否则上游不会返回同一个订单）。
	ck.Add(10 * time.Minute)
	again := submitReq(ch)
	again.Device, again.Method = channel.DeviceMobile, channel.MethodJump
	if _, err := p.Submit(ctx, again); err != nil {
		t.Fatal(err)
	}
	calls := s.all()
	if !bytes.Equal(calls[0].Body, calls[1].Body) || calls[1].Header.Get("PayPal-Request-Id") != testTradeNo {
		t.Errorf("重复提交的请求不一致:\n%s\n%s", calls[0].Body, calls[1].Body)
	}
}

func TestSubmitDescription(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"超长截断到 127 个字符", strings.Repeat("会员", 100), strings.Repeat("会员", 63) + "会"},
		{"为空用订单号", "   ", testTradeNo},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newPPServer(t)
			s.reply("POST /v2/checkout/orders", http.StatusCreated, createdResp("payer-action"))
			p, _ := newPlugin(s.srv.Client())
			req := submitReq(testChannel(s.srv.URL))
			req.Order.Name = tc.in
			if _, err := p.Submit(ctx, req); err != nil {
				t.Fatal(err)
			}
			if got := dig(s.last().JSON, "purchase_units", 0, "description"); got != tc.want {
				t.Errorf("description = %v", got)
			}
		})
	}
}

func TestSubmitAmounts(t *testing.T) {
	// 期望值按「人民币 ÷ 汇率」手工计算后四舍五入到最小货币单位。
	cases := []struct {
		name      string
		currency  string
		rate      string
		amount    money.Amount
		wantValue string
	}{
		{"美元 不换汇", "USD", "", 1230, "12.30"},
		{"美元 12.30÷7.2=1.708→1.71", "USD", "7.2", 1230, "1.71"},
		{"欧元 100÷7.85=12.738→12.74", "EUR", "7.85", 10000, "12.74"},
		{"小写货币代码", "usd", "7.2", 10000, "13.89"},
		{"日元 12.30÷0.047=261.7→262", "JPY", "0.047", 1230, "262"},
		{"日元 不换汇取整", "JPY", "", 1230, "12"},
		{"新台币 12.30÷0.22=55.9→56", "TWD", "0.22", 1230, "56"},
		{"福林 100÷0.02=5000", "HUF", "0.02", 10000, "5000"},
		{"人民币", "CNY", "", 1, "0.01"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newPPServer(t)
			s.reply("POST /v2/checkout/orders", http.StatusCreated, createdResp("payer-action"))
			p, _ := newPlugin(s.srv.Client())
			req := submitReq(testChannel(s.srv.URL, "currency", tc.currency, "exchange_rate", tc.rate))
			req.Order.Amount = tc.amount
			if _, err := p.Submit(ctx, req); err != nil {
				t.Fatal(err)
			}
			body := s.last().JSON
			if got := dig(body, "purchase_units", 0, "amount", "value"); got != tc.wantValue {
				t.Errorf("value = %v, want %s", got, tc.wantValue)
			}
			if got := dig(body, "purchase_units", 0, "amount", "currency_code"); got != strings.ToUpper(tc.currency) {
				t.Errorf("currency_code = %v", got)
			}
		})
	}
}

func TestSubmitRejectedLocally(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(r *channel.PayRequest)
		want   string
	}{
		{"缺同步跳转地址", func(r *channel.PayRequest) { r.ReturnURL = "" }, "同步跳转地址"},
		{"换算后不足一分", func(r *channel.PayRequest) { r.Order.Amount = 3; r.Channel.Config["exchange_rate"] = "7.2" }, "金额换算失败"},
		{"不足一日元", func(r *channel.PayRequest) { r.Order.Amount = 40; r.Channel.Config["currency"] = "JPY" }, "金额换算失败"},
		{"金额为 0", func(r *channel.PayRequest) { r.Order.Amount = 0 }, "金额换算失败"},
		{"配置错误", func(r *channel.PayRequest) { r.Channel.Config["currency"] = "XYZ" }, "收款货币"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newPPServer(t)
			p, _ := newPlugin(s.srv.Client())
			req := submitReq(testChannel(s.srv.URL))
			tc.mutate(req)
			_, err := p.Submit(ctx, req)
			if ce := bizError(err); ce == nil || !strings.Contains(ce.Msg, tc.want) {
				t.Fatalf("err = %v", err)
			}
			if n, _ := s.stats(); n != 0 || s.keys() != "" {
				t.Error("本地校验失败不应请求上游")
			}
		})
	}
	p, _ := newPlugin(http.DefaultClient)
	if _, err := p.Submit(ctx, nil); err == nil {
		t.Error("空请求应失败")
	}
	if _, err := p.Submit(ctx, &channel.PayRequest{Channel: testChannel("")}); err == nil {
		t.Error("缺订单应失败")
	}
}

func TestSubmitUpstreamResults(t *testing.T) {
	cases := []struct {
		name     string
		status   int
		body     string
		wantCode string
		wantMsg  string
		unknown  bool
	}{
		{name: "业务拒绝", status: 422, body: `{"name":"UNPROCESSABLE_ENTITY","message":"The requested action could not be performed.","details":[{"issue":"CURRENCY_NOT_SUPPORTED","description":"Currency code is not currently supported."}]}`,
			wantCode: "CURRENCY_NOT_SUPPORTED", wantMsg: "PayPal下单失败：Currency code is not currently supported."},
		{name: "只有 name 的错误", status: 400, body: `{"name":"INVALID_REQUEST","message":"Request is not well-formed."}`,
			wantCode: "INVALID_REQUEST", wantMsg: "PayPal下单失败：Request is not well-formed."},
		{name: "订单已支付（幂等重放）", status: 200, body: completedOrder(), wantMsg: "已在 PayPal 完成支付"},
		{name: "没有确认链接", status: 201, body: `{"id":"` + testOrderID + `","status":"CREATED","links":[]}`, wantMsg: "未返回支付链接"},
		{name: "确认链接不是 http(s)", status: 201, body: `{"id":"` + testOrderID + `","status":"CREATED","links":[{"href":"javascript:alert(1)","rel":"approve"}]}`, wantMsg: "未返回支付链接"},
		{name: "缺订单号", status: 201, body: `{"status":"CREATED","links":[{"href":"` + approveURL + `","rel":"approve"}]}`, wantMsg: "未返回支付链接"},
		{name: "应答不是 JSON", status: 200, body: `<html>ok</html>`, unknown: true},
		{name: "5xx", status: 503, body: `{"name":"SERVICE_UNAVAILABLE"}`, unknown: true},
		{name: "限流", status: 429, body: `{"name":"RATE_LIMIT_REACHED","message":"Too many requests."}`, unknown: true},
		{name: "代理返回的 403 页面", status: 403, body: `<html>forbidden</html>`, unknown: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newPPServer(t)
			s.reply("POST /v2/checkout/orders", tc.status, tc.body)
			p, _ := newPlugin(s.srv.Client())
			res, err := p.Submit(ctx, submitReq(testChannel(s.srv.URL)))
			if res != nil {
				t.Fatalf("res = %+v", res)
			}
			if tc.unknown {
				if !isUnknown(err) {
					t.Fatalf("err = %v, 期望结果未知", err)
				}
				return
			}
			ce := bizError(err)
			if ce == nil || ce.Code != tc.wantCode || !strings.Contains(ce.Msg, tc.wantMsg) {
				t.Fatalf("err = %#v", err)
			}
		})
	}
}

// ---------------------------------------------------------------- 回跳

func returnReq(ch *channel.Channel, token string) *channel.NotifyRequest {
	return &channel.NotifyRequest{
		Channel: ch, Method: http.MethodGet, TradeNo: testTradeNo,
		Query: url.Values{"token": {token}, "PayerID": {"QYR5Z8XDVJNXQ"}},
	}
}

func TestReturn(t *testing.T) {
	const capturePath = "POST /v2/checkout/orders/" + testOrderID + "/capture"
	const orderPath = "GET /v2/checkout/orders/" + testOrderID
	pending := orderBody(testOrderID, "COMPLETED", captureBody(testCaptureID, "PENDING", "12.30", "USD", testTradeNo))
	cases := []struct {
		name       string
		cfg        []string
		capture    func() (int, string)
		order      string // GET 订单的应答
		wantKeys   string
		wantPaid   bool
		wantAmount money.Amount
		wantCode   string // 期望的业务错误码
		wantErr    bool   // 期望非业务错误
	}{
		{name: "扣款完成", capture: func() (int, string) { return 201, completedOrder() },
			wantKeys: capturePath, wantPaid: true, wantAmount: 1230},
		{name: "设置汇率后不回传金额", cfg: []string{"exchange_rate", "7.2"}, capture: func() (int, string) { return 201, completedOrder() },
			wantKeys: capturePath, wantPaid: true, wantAmount: 0},
		{name: "扣款待定", capture: func() (int, string) { return 201, pending }, wantKeys: capturePath},
		{name: "早已扣款→读取订单", capture: func() (int, string) { return issueBody(422, "ORDER_ALREADY_CAPTURED", "Order already captured.") },
			order: completedOrder(), wantKeys: capturePath + "," + orderPath, wantPaid: true, wantAmount: 1230},
		{name: "买家未确认", capture: func() (int, string) {
			return issueBody(422, "ORDER_NOT_APPROVED", "Payer has not yet approved the Order for payment.")
		}, wantKeys: capturePath, wantCode: "ORDER_NOT_APPROVED"},
		{name: "订单不存在", capture: func() (int, string) { return 404, notFoundBody }, wantKeys: capturePath, wantCode: "INVALID_RESOURCE_ID"},
		{name: "扣款货币与配置不符", cfg: []string{"currency", "EUR"}, capture: func() (int, string) { return 201, completedOrder() },
			wantKeys: capturePath, wantErr: true},
		{name: "上游 5xx", capture: func() (int, string) { return 500, `{"name":"INTERNAL_SERVER_ERROR"}` }, wantKeys: capturePath, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newPPServer(t)
			s.on(capturePath, func(ppCall) (int, string) { return tc.capture() })
			if tc.order != "" {
				s.reply(orderPath, 200, tc.order)
			}
			p, _ := newPlugin(s.srv.Client())
			res, err := p.Return(ctx, returnReq(testChannel(s.srv.URL, tc.cfg...), testOrderID))
			if s.keys() != tc.wantKeys {
				t.Errorf("keys = %s, want %s", s.keys(), tc.wantKeys)
			}
			first := s.all()[0]
			if got := first.Header.Get("PayPal-Request-Id"); got != "capture-"+testOrderID {
				t.Errorf("扣款的 PayPal-Request-Id = %q", got)
			}
			if string(first.Body) != "{}" {
				t.Errorf("扣款请求体 = %q", first.Body)
			}
			switch {
			case tc.wantCode != "":
				if ce := bizError(err); ce == nil || ce.Code != tc.wantCode || res != nil {
					t.Fatalf("res = %+v err = %v", res, err)
				}
				return
			case tc.wantErr:
				if err == nil || bizError(err) != nil || res != nil {
					t.Fatalf("res = %+v err = %v", res, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if res.TradeNo != testTradeNo {
				t.Errorf("TradeNo = %q", res.TradeNo)
			}
			if !tc.wantPaid {
				if res.Paid != nil {
					t.Fatalf("不应判为已支付: %+v", res.Paid)
				}
				return
			}
			want := channel.PaidInfo{APITradeNo: testCaptureID, Buyer: "buyer@example.com", Amount: tc.wantAmount,
				PaidAt: time.Date(2026, 12, 11, 2, 0, 7, 0, time.UTC)}
			if res.Paid == nil || !res.Paid.PaidAt.Equal(want.PaidAt) || res.Paid.APITradeNo != want.APITradeNo ||
				res.Paid.Buyer != want.Buyer || res.Paid.Amount != want.Amount {
				t.Fatalf("paid = %+v, want %+v", res.Paid, want)
			}
		})
	}
}

func TestReturnTradeNoComesFromUpstream(t *testing.T) {
	s := newPPServer(t)
	s.reply("POST /v2/checkout/orders/"+testOrderID+"/capture", 201, completedOrder())
	p, _ := newPlugin(s.srv.Client())
	// 回跳 URL 里的订单号被换成了别的订单：结果必须仍指向 PayPal 订单上记录的那笔平台订单。
	req := returnReq(testChannel(s.srv.URL), testOrderID)
	req.TradeNo = "2026121199999999999"
	res, err := p.Return(ctx, req)
	if err != nil || res.TradeNo != testTradeNo || res.Paid == nil {
		t.Fatalf("res = %+v err = %v", res, err)
	}
	// token 也可以来自表单；买家邮箱缺失时用 payer_id。
	s.reply("POST /v2/checkout/orders/"+testOrderID+"/capture", 201,
		strings.Replace(completedOrder(), `"email_address":"buyer@example.com",`, "", 1))
	res, err = p.Return(ctx, &channel.NotifyRequest{Channel: testChannel(s.srv.URL), Form: url.Values{"token": {testOrderID}}})
	if err != nil || res.Paid == nil || res.Paid.Buyer != "QYR5Z8XDVJNXQ" {
		t.Fatalf("res = %+v err = %v", res, err)
	}
	// 订单上没有平台订单号：无法归属，拒绝。
	blank := strings.ReplaceAll(orderBody(testOrderID, "COMPLETED", captureBody(testCaptureID, "COMPLETED", "12.30", "USD", "")), testTradeNo, "")
	s.reply("POST /v2/checkout/orders/"+testOrderID+"/capture", 201, blank)
	if _, err = p.Return(ctx, returnReq(testChannel(s.srv.URL), testOrderID)); bizError(err) == nil {
		t.Fatalf("缺平台订单号应返回业务错误, err = %v", err)
	}
}

// 回跳参数里的 token 与下单时保存的 PayPal 订单号不一致：不请求上游，更不扣款。
func TestReturnRejectsForeignToken(t *testing.T) {
	s := newPPServer(t)
	s.reply("POST /v2/checkout/orders/"+testOrderID+"/capture", 201, completedOrder())
	p, _ := newPlugin(s.srv.Client())
	req := returnReq(testChannel(s.srv.URL), testOrderID)
	req.APITradeNo = "ANOTHERORDER12345"
	if res, err := p.Return(ctx, req); bizError(err) == nil || res != nil {
		t.Fatalf("res = %+v err = %v", res, err)
	}
	if n, _ := s.stats(); n != 0 || s.keys() != "" {
		t.Fatalf("不应请求上游：%s", s.keys())
	}
	req.APITradeNo = testOrderID
	if res, err := p.Return(ctx, req); err != nil || res.Paid == nil {
		t.Fatalf("一致时应照常扣款：%+v %v", res, err)
	}
}

func TestReturnRejectsBadToken(t *testing.T) {
	s := newPPServer(t)
	p, _ := newPlugin(s.srv.Client())
	for _, token := range []string{"", "../../v1/oauth2/token", "abc def", "abc/capture", "a?x=1", strings.Repeat("A", 100)} {
		res, err := p.Return(ctx, returnReq(testChannel(s.srv.URL), token))
		if ce := bizError(err); ce == nil || res != nil {
			t.Errorf("token %q: res = %+v err = %v", token, res, err)
		}
	}
	if n, _ := s.stats(); n != 0 || s.keys() != "" {
		t.Error("非法 token 不应请求上游")
	}
	if _, err := p.Return(ctx, nil); err == nil {
		t.Error("空请求应失败")
	}
}

// ---------------------------------------------------------------- Webhook

func notifyReq(ch *channel.Channel, body []byte) *channel.NotifyRequest {
	return &channel.NotifyRequest{Channel: ch, Method: http.MethodPost, Header: webhookHeaders(), Body: body}
}

func captureEvent() []byte {
	return eventBody("PAYMENT.CAPTURE.COMPLETED", captureBody(testCaptureID, "COMPLETED", "12.30", "USD", testTradeNo))
}

func TestNotifyCaptureCompleted(t *testing.T) {
	s := newPPServer(t)
	body := captureEvent()
	s.trustEvent(body)
	p, _ := newPlugin(s.srv.Client())
	res, err := p.Notify(ctx, notifyReq(testChannel(s.srv.URL), body))
	if err != nil {
		t.Fatalf("Notify: %v", err)
	}
	if res.Ack.Status != http.StatusOK || !strings.Contains(res.Ack.ContentType, "application/json") || len(res.Ack.Body) == 0 {
		t.Errorf("ack = %+v", res.Ack)
	}
	if res.TradeNo != testTradeNo || res.Paid == nil || res.Paid.APITradeNo != testCaptureID || res.Paid.Amount != 1230 ||
		!res.Paid.PaidAt.Equal(time.Date(2026, 12, 11, 2, 0, 7, 0, time.UTC)) {
		t.Fatalf("res = %+v paid = %+v", res, res.Paid)
	}
	if s.keys() != "POST /v1/notifications/verify-webhook-signature" {
		t.Fatalf("keys = %s", s.keys())
	}
	// 独立校验转发给验签接口的报文：事件原文逐字节保留，其余字段来自请求头与通道配置。
	c := s.last()
	if !bytes.HasSuffix(c.Body, append(append([]byte(`,"webhook_event":`), body...), '}')) {
		t.Errorf("webhook_event 不是事件原文:\n%s", c.Body)
	}
	h := webhookHeaders()
	want := map[string]string{
		"auth_algo": h.Get("Paypal-Auth-Algo"), "cert_url": h.Get("Paypal-Cert-Url"),
		"transmission_id": h.Get("Paypal-Transmission-Id"), "transmission_sig": h.Get("Paypal-Transmission-Sig"),
		"transmission_time": h.Get("Paypal-Transmission-Time"), "webhook_id": testWebhookID,
	}
	for k, v := range want {
		if c.JSON[k] != v {
			t.Errorf("%s = %v, want %s", k, c.JSON[k], v)
		}
	}
	if len(c.JSON) != len(want)+1 {
		t.Errorf("验签请求含多余字段: %v", c.JSON)
	}
	if c.Header.Get("PayPal-Request-Id") != "" {
		t.Error("验签请求不需要幂等头")
	}
}

func TestNotifyRejects(t *testing.T) {
	authentic := captureEvent()
	tampered := bytes.Replace(authentic, []byte(`"value":"12.30"`), []byte(`"value":"0.01"`), 1)
	retradeNo := bytes.Replace(authentic, []byte(testTradeNo), []byte("2026121199999999999"), 2)
	if bytes.Equal(tampered, authentic) || bytes.Equal(retradeNo, authentic) {
		t.Fatal("测试数据构造有误")
	}
	without := func(key string) http.Header {
		h := webhookHeaders()
		h.Del(key)
		return h
	}
	with := func(key, val string) http.Header {
		h := webhookHeaders()
		h.Set(key, val)
		return h
	}
	cases := []struct {
		name       string
		cfg        []string
		header     http.Header
		body       []byte
		verify     func() (int, string) // 覆盖验签接口的应答
		wantAck    int
		wantVerify bool // 是否应调用验签接口
		unknown    bool
	}{
		{name: "金额被篡改", body: tampered, wantAck: 400, wantVerify: true},
		{name: "订单号被篡改", body: retradeNo, wantAck: 400, wantVerify: true},
		{name: "多了一个空格", body: append([]byte(" "), authentic...), wantAck: 400, wantVerify: true},
		{name: "签名被替换", header: with("Paypal-Transmission-Sig", "Zm9yZ2VkLXNpZ25hdHVyZQ=="), wantAck: 400, wantVerify: true},
		{name: "传输时间被改", header: with("Paypal-Transmission-Time", "2026-12-11T03:00:00Z"), wantAck: 400, wantVerify: true},
		{name: "通道的 Webhook ID 不匹配", cfg: []string{"webhook_id", "WH-OTHER000000000001"}, wantAck: 400, wantVerify: true},
		{name: "缺 Transmission-Id", header: without("Paypal-Transmission-Id"), wantAck: 400},
		{name: "缺 Transmission-Time", header: without("Paypal-Transmission-Time"), wantAck: 400},
		{name: "缺 Transmission-Sig", header: without("Paypal-Transmission-Sig"), wantAck: 400},
		{name: "缺 Cert-Url", header: without("Paypal-Cert-Url"), wantAck: 400},
		{name: "缺 Auth-Algo", header: without("Paypal-Auth-Algo"), wantAck: 400},
		{name: "没有任何请求头", header: http.Header{}, wantAck: 400},
		{name: "未配置 Webhook ID", cfg: []string{"webhook_id", ""}, wantAck: 500},
		{name: "通道配置错误", cfg: []string{"client_secret", ""}, wantAck: 500},
		{name: "报文为空", body: []byte{}, wantAck: 400},
		{name: "报文不是 JSON", body: []byte(`event_type=PAYMENT.CAPTURE.COMPLETED`), wantAck: 400},
		{name: "JSON 后带垃圾", body: append(append([]byte{}, authentic...), []byte(`,"x":1}`)...), wantAck: 400},
		{name: "报文不是对象", body: []byte(`[1,2,3]`), wantAck: 400},
		{name: "缺事件类型", body: []byte(`{"resource":{}}`), wantAck: 400},
		{name: "验签接口明确拒绝请求", verify: func() (int, string) {
			return 400, `{"name":"VALIDATION_ERROR","message":"Invalid request - see details","details":[{"issue":"Invalid cert_url","description":"cert_url is not valid"}]}`
		}, wantAck: 400, wantVerify: true},
		{name: "验签接口 5xx", verify: func() (int, string) { return 500, `{"name":"INTERNAL_SERVICE_ERROR"}` }, wantAck: 503, wantVerify: true, unknown: true},
		{name: "验签接口应答无法解析", verify: func() (int, string) { return 200, `not json` }, wantAck: 503, wantVerify: true, unknown: true},
		{name: "验签接口未给出状态", verify: func() (int, string) { return 200, `{}` }, wantAck: 400, wantVerify: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newPPServer(t)
			s.trustEvent(authentic)
			if tc.verify != nil {
				s.on("POST /v1/notifications/verify-webhook-signature", func(ppCall) (int, string) { return tc.verify() })
			}
			p, _ := newPlugin(s.srv.Client())
			req := notifyReq(testChannel(s.srv.URL, tc.cfg...), authentic)
			if tc.header != nil {
				req.Header = tc.header
			}
			if tc.body != nil {
				req.Body = tc.body
			}
			res, err := p.Notify(ctx, req)
			if err == nil {
				t.Fatalf("必须失败, res = %+v", res)
			}
			if res == nil || res.Paid != nil || res.TradeNo != "" {
				t.Fatalf("失败时不得给出支付结果: %+v", res)
			}
			if res.Ack.Status != tc.wantAck || len(res.Ack.Body) == 0 {
				t.Errorf("ack = %d %s, want %d", res.Ack.Status, res.Ack.Body, tc.wantAck)
			}
			if got := s.keys() != ""; got != tc.wantVerify {
				t.Errorf("是否调用验签接口 = %v, want %v (%s)", got, tc.wantVerify, s.keys())
			}
			if tc.unknown != chutil.IsUnknownOutcome(err) {
				t.Errorf("IsUnknownOutcome = %v, want %v (%v)", !tc.unknown, tc.unknown, err)
			}
			assertNoLeak(t, s, err)
		})
	}
	p, _ := newPlugin(http.DefaultClient)
	if res, err := p.Notify(ctx, nil); err == nil || res == nil || res.Ack.Status != 400 {
		t.Errorf("空请求: res = %+v err = %v", res, err)
	}
}

func TestNotifyVerifyTimeout(t *testing.T) {
	s := newPPServer(t)
	body := captureEvent()
	s.trustEvent(body)
	p, _ := newPlugin(s.srv.Client())
	ch := testChannel(s.srv.URL)
	if _, err := p.Notify(ctx, notifyReq(ch, body)); err != nil { // 先让 token 进缓存
		t.Fatal(err)
	}
	s.mu.Lock()
	s.delay = 300 * time.Millisecond
	s.mu.Unlock()
	tctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	res, err := p.Notify(tctx, notifyReq(ch, body))
	if !isUnknown(err) || res == nil || res.Paid != nil || res.Ack.Status != http.StatusServiceUnavailable {
		t.Fatalf("验签超时应答 503 并返回未知错误, res = %+v err = %v", res, err)
	}
	assertNoLeak(t, s, err)
}

func TestNotifyEvents(t *testing.T) {
	const capturePath = "POST /v2/checkout/orders/" + testOrderID + "/capture"
	approved := orderBody(testOrderID, "APPROVED")
	cases := []struct {
		name        string
		cfg         []string
		event       []byte
		capture     func() (int, string)
		wantCapture bool
		wantAck     int
		wantTradeNo string
		wantPaid    string // 期望的上游单号，空表示未支付
		wantAmount  money.Amount
		wantErr     bool
	}{
		{name: "买家确认→立即扣款", event: eventBody("CHECKOUT.ORDER.APPROVED", approved),
			capture: func() (int, string) { return 201, completedOrder() }, wantCapture: true,
			wantAck: 200, wantTradeNo: testTradeNo, wantPaid: testCaptureID, wantAmount: 1230},
		{name: "买家确认→已被回跳扣过款", event: eventBody("CHECKOUT.ORDER.APPROVED", approved),
			capture: func() (int, string) { return issueBody(422, "ORDER_ALREADY_CAPTURED", "Order already captured.") }, wantCapture: true,
			wantAck: 200, wantTradeNo: testTradeNo, wantPaid: testCaptureID, wantAmount: 1230},
		{name: "买家确认→扣款待定", event: eventBody("CHECKOUT.ORDER.APPROVED", approved),
			capture: func() (int, string) {
				return 201, orderBody(testOrderID, "COMPLETED", captureBody(testCaptureID, "PENDING", "12.30", "USD", testTradeNo))
			}, wantCapture: true, wantAck: 200, wantTradeNo: testTradeNo},
		{name: "买家确认→扣款被拒", event: eventBody("CHECKOUT.ORDER.APPROVED", approved),
			capture: func() (int, string) {
				return issueBody(422, "INSTRUMENT_DECLINED", "The instrument presented was declined.")
			},
			wantCapture: true, wantAck: 200, wantTradeNo: testTradeNo},
		{name: "买家确认→扣款结果未知", event: eventBody("CHECKOUT.ORDER.APPROVED", approved),
			capture:     func() (int, string) { return 503, `{"name":"SERVICE_UNAVAILABLE"}` },
			wantCapture: true, wantAck: 503, wantTradeNo: testTradeNo, wantErr: true},
		{name: "买家确认→扣款货币不符", cfg: []string{"currency", "EUR"}, event: eventBody("CHECKOUT.ORDER.APPROVED", approved),
			capture: func() (int, string) { return 201, completedOrder() }, wantCapture: true, wantAck: 400, wantTradeNo: testTradeNo, wantErr: true},
		{name: "买家确认→订单号非法", event: eventBody("CHECKOUT.ORDER.APPROVED", orderBody("../x", "APPROVED")), wantAck: 400, wantErr: true},
		{name: "扣款完成 有汇率不回传金额", cfg: []string{"exchange_rate", "7.2"}, event: captureEvent(),
			wantAck: 200, wantTradeNo: testTradeNo, wantPaid: testCaptureID, wantAmount: 0},
		{name: "扣款完成 日元", cfg: []string{"currency", "JPY"},
			event:   eventBody("PAYMENT.CAPTURE.COMPLETED", captureBody(testCaptureID, "COMPLETED", "12", "JPY", testTradeNo)),
			wantAck: 200, wantTradeNo: testTradeNo, wantPaid: testCaptureID, wantAmount: 0},
		{name: "扣款完成 仅有 invoice_id", event: eventBody("PAYMENT.CAPTURE.COMPLETED",
			strings.Replace(captureBody(testCaptureID, "COMPLETED", "12.30", "USD", testTradeNo), `"custom_id":"`+testTradeNo+`",`, "", 1)),
			wantAck: 200, wantTradeNo: testTradeNo, wantPaid: testCaptureID, wantAmount: 1230},
		{name: "扣款完成 但状态不是 COMPLETED", event: eventBody("PAYMENT.CAPTURE.COMPLETED", captureBody(testCaptureID, "PENDING", "12.30", "USD", testTradeNo)), wantAck: 200},
		{name: "扣款完成 不带平台订单号", event: eventBody("PAYMENT.CAPTURE.COMPLETED", captureBody(testCaptureID, "COMPLETED", "12.30", "USD", "")), wantAck: 200},
		{name: "扣款完成 货币不符", cfg: []string{"currency", "EUR"}, event: captureEvent(), wantAck: 400, wantErr: true},
		{name: "扣款完成 金额非法", event: eventBody("PAYMENT.CAPTURE.COMPLETED", captureBody(testCaptureID, "COMPLETED", "12.345", "USD", testTradeNo)), wantAck: 400, wantErr: true},
		{name: "扣款完成 resource 不是对象", event: eventBody("PAYMENT.CAPTURE.COMPLETED", `"oops"`), wantAck: 400, wantErr: true},
		{name: "扣款被拒事件", event: eventBody("PAYMENT.CAPTURE.DENIED", captureBody(testCaptureID, "DECLINED", "12.30", "USD", testTradeNo)), wantAck: 200},
		{name: "退款事件", event: eventBody("PAYMENT.CAPTURE.REFUNDED", `{"id":"1JU08902781691411","status":"COMPLETED"}`), wantAck: 200},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newPPServer(t)
			s.trustEvent(tc.event)
			if tc.capture != nil {
				s.on(capturePath, func(ppCall) (int, string) { return tc.capture() })
			}
			s.reply("GET /v2/checkout/orders/"+testOrderID, 200, completedOrder())
			p, _ := newPlugin(s.srv.Client())
			res, err := p.Notify(ctx, notifyReq(testChannel(s.srv.URL, tc.cfg...), tc.event))
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr = %v", err, tc.wantErr)
			}
			if res == nil || res.Ack.Status != tc.wantAck {
				t.Fatalf("res = %+v, want ack %d", res, tc.wantAck)
			}
			if res.TradeNo != tc.wantTradeNo {
				t.Errorf("TradeNo = %q, want %q", res.TradeNo, tc.wantTradeNo)
			}
			if got := strings.Contains(s.keys(), capturePath); got != tc.wantCapture {
				t.Errorf("是否扣款 = %v, want %v (%s)", got, tc.wantCapture, s.keys())
			}
			if tc.wantPaid == "" {
				if res.Paid != nil {
					t.Fatalf("不应判为已支付: %+v", res.Paid)
				}
				return
			}
			if res.Paid == nil || res.Paid.APITradeNo != tc.wantPaid || res.Paid.Amount != tc.wantAmount {
				t.Fatalf("paid = %+v", res.Paid)
			}
		})
	}
}

// ---------------------------------------------------------------- 查单

func TestQuery(t *testing.T) {
	const (
		orderPath   = "GET /v2/checkout/orders/" + testOrderID
		capturePath = "POST /v2/checkout/orders/" + testOrderID + "/capture"
		// 订单支付成功后，网关保存的上游单号是扣款单号。
		asCapture  = "GET /v2/payments/captures/" + testCaptureID
		asOrder404 = "GET /v2/checkout/orders/" + testCaptureID
	)
	type reply struct {
		status int
		body   string
	}
	cases := []struct {
		name       string
		cfg        []string
		apiTradeNo string
		amount     money.Amount
		replies    map[string]reply
		wantKeys   string
		wantPaid   bool
		wantAmount money.Amount
		wantBiz    string // 期望业务错误包含的文字
		wantErr    string // 期望非业务错误包含的文字
		unknown    bool
	}{
		{name: "未保存上游单号", apiTradeNo: "", wantKeys: ""},
		{name: "上游单号非法", apiTradeNo: "../../x", wantBiz: "格式不正确"},
		{name: "尚未确认", apiTradeNo: testOrderID, replies: map[string]reply{orderPath: {200, orderBody(testOrderID, "PAYER_ACTION_REQUIRED")}}, wantKeys: orderPath},
		{name: "已创建", apiTradeNo: testOrderID, replies: map[string]reply{orderPath: {200, orderBody(testOrderID, "CREATED")}}, wantKeys: orderPath},
		{name: "已作废", apiTradeNo: testOrderID, replies: map[string]reply{orderPath: {200, orderBody(testOrderID, "VOIDED")}}, wantKeys: orderPath},
		{name: "已完成", apiTradeNo: testOrderID, replies: map[string]reply{orderPath: {200, completedOrder()}}, wantKeys: orderPath, wantPaid: true, wantAmount: 1230},
		{name: "已完成但扣款待定", apiTradeNo: testOrderID, replies: map[string]reply{
			orderPath: {200, orderBody(testOrderID, "COMPLETED", captureBody(testCaptureID, "PENDING", "12.30", "USD", testTradeNo))}}, wantKeys: orderPath},
		{name: "已确认未扣款→代为扣款", apiTradeNo: testOrderID, replies: map[string]reply{
			orderPath: {200, orderBody(testOrderID, "APPROVED")}, capturePath: {201, completedOrder()}},
			wantKeys: orderPath + "," + capturePath, wantPaid: true, wantAmount: 1230},
		{name: "代为扣款被拒", apiTradeNo: testOrderID, replies: map[string]reply{
			orderPath:   {200, orderBody(testOrderID, "APPROVED")},
			capturePath: {422, `{"name":"UNPROCESSABLE_ENTITY","details":[{"issue":"INSTRUMENT_DECLINED","description":"The instrument presented was declined."}]}`}},
			wantKeys: orderPath + "," + capturePath, wantBiz: "PayPal扣款失败"},
		{name: "代为扣款结果未知", apiTradeNo: testOrderID, replies: map[string]reply{
			orderPath: {200, orderBody(testOrderID, "APPROVED")}, capturePath: {502, `bad gateway`}},
			wantKeys: orderPath + "," + capturePath, unknown: true},
		{name: "上游单号是扣款单号", apiTradeNo: testCaptureID, replies: map[string]reply{
			asCapture: {200, captureBody(testCaptureID, "COMPLETED", "12.30", "USD", testTradeNo)}},
			wantKeys: asOrder404 + "," + asCapture, wantPaid: true, wantAmount: 1230},
		{name: "扣款单已退回等其它状态", apiTradeNo: testCaptureID, replies: map[string]reply{
			asCapture: {200, captureBody(testCaptureID, "PENDING", "12.30", "USD", testTradeNo)}},
			wantKeys: asOrder404 + "," + asCapture},
		{name: "订单与扣款单都不存在", apiTradeNo: testCaptureID, wantKeys: asOrder404 + "," + asCapture},
		{name: "商户订单号不一致", apiTradeNo: testOrderID, replies: map[string]reply{
			orderPath: {200, strings.ReplaceAll(completedOrder(), testTradeNo, "2026121199999999999")}}, wantKeys: orderPath, wantErr: "不一致"},
		{name: "金额不一致", apiTradeNo: testOrderID, amount: 2000, replies: map[string]reply{orderPath: {200, completedOrder()}}, wantKeys: orderPath, wantErr: "金额"},
		{name: "货币不一致", cfg: []string{"currency", "EUR"}, apiTradeNo: testOrderID, replies: map[string]reply{orderPath: {200, completedOrder()}}, wantKeys: orderPath, wantErr: "货币"},
		{name: "设置汇率后不核对也不回传金额", cfg: []string{"exchange_rate", "7.2"}, apiTradeNo: testOrderID, amount: 8856,
			replies: map[string]reply{orderPath: {200, completedOrder()}}, wantKeys: orderPath, wantPaid: true, wantAmount: 0},
		{name: "日元 不换汇 12.30→12", cfg: []string{"currency", "JPY"}, apiTradeNo: testOrderID, replies: map[string]reply{
			orderPath: {200, orderBody(testOrderID, "COMPLETED", captureBody(testCaptureID, "COMPLETED", "12", "JPY", testTradeNo))}},
			wantKeys: orderPath, wantPaid: true, wantAmount: 0},
		{name: "日元 金额不一致", cfg: []string{"currency", "JPY"}, apiTradeNo: testOrderID, replies: map[string]reply{
			orderPath: {200, orderBody(testOrderID, "COMPLETED", captureBody(testCaptureID, "COMPLETED", "13", "JPY", testTradeNo))}},
			wantKeys: orderPath, wantErr: "金额"},
		{name: "上游 5xx", apiTradeNo: testOrderID, replies: map[string]reply{orderPath: {500, `{"name":"INTERNAL_SERVER_ERROR"}`}}, wantKeys: orderPath, unknown: true},
		{name: "上游拒绝", apiTradeNo: testOrderID, replies: map[string]reply{
			orderPath: {403, `{"name":"NOT_AUTHORIZED","message":"Authorization failed due to insufficient permissions."}`}}, wantKeys: orderPath, wantBiz: "PayPal查单失败"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newPPServer(t)
			for k, r := range tc.replies {
				s.reply(k, r.status, r.body)
			}
			p, _ := newPlugin(s.srv.Client())
			o := testOrder()
			o.APITradeNo = tc.apiTradeNo
			if tc.amount != 0 {
				o.Amount = tc.amount
			}
			paid, err := p.Query(ctx, testChannel(s.srv.URL, tc.cfg...), o)
			if s.keys() != tc.wantKeys {
				t.Errorf("keys = %s, want %s", s.keys(), tc.wantKeys)
			}
			switch {
			case tc.wantBiz != "":
				if ce := bizError(err); ce == nil || !strings.Contains(ce.Msg, tc.wantBiz) || paid != nil {
					t.Fatalf("paid = %+v err = %v", paid, err)
				}
			case tc.wantErr != "":
				if err == nil || bizError(err) != nil || !strings.Contains(err.Error(), tc.wantErr) || paid != nil {
					t.Fatalf("paid = %+v err = %v", paid, err)
				}
			case tc.unknown:
				if !isUnknown(err) || paid != nil {
					t.Fatalf("paid = %+v err = %v", paid, err)
				}
			case !tc.wantPaid:
				if err != nil || paid != nil {
					t.Fatalf("paid = %+v err = %v", paid, err)
				}
			default:
				if err != nil {
					t.Fatal(err)
				}
				if paid == nil || paid.APITradeNo != testCaptureID || paid.Amount != tc.wantAmount {
					t.Fatalf("paid = %+v", paid)
				}
			}
		})
	}
	p, _ := newPlugin(http.DefaultClient)
	if _, err := p.Query(ctx, testChannel(""), nil); err == nil {
		t.Error("订单为空应失败")
	}
	if _, err := p.Query(ctx, nil, testOrder()); bizError(err) == nil {
		t.Error("通道为空应返回业务错误")
	}
}

func TestQueryWithoutUpstreamIDSendsNothing(t *testing.T) {
	s := newPPServer(t)
	p, _ := newPlugin(s.srv.Client())
	if paid, err := p.Query(ctx, testChannel(s.srv.URL), testOrder()); paid != nil || err != nil {
		t.Fatalf("paid = %+v err = %v", paid, err)
	}
	if n, _ := s.stats(); n != 0 {
		t.Error("没有上游单号时连 token 都不应该取")
	}
}

// ---------------------------------------------------------------- 退款

const (
	testRefundNo = "R2026121110000000001"
	refundPath   = "POST /v2/payments/captures/" + testCaptureID + "/refund"
)

func refundReq(ch *channel.Channel) *channel.RefundRequest {
	o := testOrder()
	o.APITradeNo = testCaptureID
	return &channel.RefundRequest{Channel: ch, Order: o, RefundNo: testRefundNo, Amount: 500, Reason: "测试退款"}
}

func refundBody(status string) string {
	return `{"id":"1JU08902781691411","status":"` + status + `","amount":{"currency_code":"USD","value":"5.00"},"invoice_id":"` + testRefundNo + `"}`
}

func TestRefund(t *testing.T) {
	cases := []struct {
		name       string
		cfg        []string
		mutate     func(r *channel.RefundRequest)
		status     int
		body       string
		wantStatus channel.RefundStatus
		wantMsg    string
		unknown    bool
		wantAmount any // 期望的 amount.value；nil 表示请求体不带 amount
		wantNote   any
	}{
		{name: "完成", status: 201, body: refundBody("COMPLETED"), wantStatus: channel.StatusSuccess, wantAmount: "5.00", wantNote: "测试退款"},
		{name: "待定→处理中", status: 201, body: refundBody("PENDING"), wantStatus: channel.StatusProcessing, wantAmount: "5.00", wantNote: "测试退款"},
		{name: "失败", status: 201, body: refundBody("FAILED"), wantStatus: channel.StatusFailed, wantMsg: "退款失败", wantAmount: "5.00", wantNote: "测试退款"},
		{name: "已取消", status: 201, body: refundBody("CANCELLED"), wantStatus: channel.StatusFailed, wantMsg: "已取消", wantAmount: "5.00", wantNote: "测试退款"},
		{name: "幂等重放返回 200", status: 200, body: refundBody("COMPLETED"), wantStatus: channel.StatusSuccess, wantAmount: "5.00", wantNote: "测试退款"},
		{name: "未知状态→未知", status: 201, body: refundBody("WHAT"), unknown: true, wantAmount: "5.00", wantNote: "测试退款"},
		{name: "整单退不带金额", mutate: func(r *channel.RefundRequest) { r.Amount = r.Order.Amount; r.Reason = "" },
			status: 201, body: refundBody("COMPLETED"), wantStatus: channel.StatusSuccess, wantAmount: nil, wantNote: nil},
		{name: "按汇率换算 5.00÷7.2=0.694→0.69", cfg: []string{"exchange_rate", "7.2"},
			status: 201, body: refundBody("COMPLETED"), wantStatus: channel.StatusSuccess, wantAmount: "0.69", wantNote: "测试退款"},
		{name: "日元 5.00÷0.047=106.4→106", cfg: []string{"currency", "JPY", "exchange_rate", "0.047"},
			status: 201, body: refundBody("COMPLETED"), wantStatus: channel.StatusSuccess, wantAmount: "106", wantNote: "测试退款"},
		{name: "超长说明截断", mutate: func(r *channel.RefundRequest) { r.Reason = strings.Repeat("退", 300) },
			status: 201, body: refundBody("COMPLETED"), wantStatus: channel.StatusSuccess, wantAmount: "5.00", wantNote: strings.Repeat("退", 255)},
		{name: "已全额退款→失败", status: 422, body: `{"name":"UNPROCESSABLE_ENTITY","message":"The requested action could not be performed.","details":[{"issue":"CAPTURE_FULLY_REFUNDED","description":"The capture has already been fully refunded."}]}`,
			wantStatus: channel.StatusFailed, wantMsg: "[CAPTURE_FULLY_REFUNDED]The capture has already been fully refunded.", wantAmount: "5.00", wantNote: "测试退款"},
		{name: "扣款单不存在→失败", status: 404, body: notFoundBody,
			wantStatus: channel.StatusFailed, wantMsg: "[INVALID_RESOURCE_ID]Specified resource ID does not exist.", wantAmount: "5.00", wantNote: "测试退款"},
		{name: "5xx→未知", status: 500, body: `{"name":"INTERNAL_SERVER_ERROR","message":"An internal server error has occurred."}`, unknown: true, wantAmount: "5.00", wantNote: "测试退款"},
		{name: "限流→未知", status: 429, body: `{"name":"RATE_LIMIT_REACHED","message":"Too many requests. Blocked due to rate limiting."}`, unknown: true, wantAmount: "5.00", wantNote: "测试退款"},
		{name: "非 PayPal 格式的 4xx→未知", status: 400, body: `<html>Bad Request</html>`, unknown: true, wantAmount: "5.00", wantNote: "测试退款"},
		{name: "应答无法解析→未知", status: 201, body: `{"id":`, unknown: true, wantAmount: "5.00", wantNote: "测试退款"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newPPServer(t)
			s.reply(refundPath, tc.status, tc.body)
			p, _ := newPlugin(s.srv.Client())
			req := refundReq(testChannel(s.srv.URL, tc.cfg...))
			if tc.mutate != nil {
				tc.mutate(req)
			}
			res, err := p.Refund(ctx, req)
			if s.keys() != refundPath {
				t.Fatalf("keys = %s", s.keys())
			}
			c := s.last()
			// 幂等键：PayPal-Request-Id 等于平台退款单号。
			if got := c.Header.Get("PayPal-Request-Id"); got != testRefundNo {
				t.Errorf("PayPal-Request-Id = %q", got)
			}
			if got := dig(c.JSON, "amount", "value"); got != tc.wantAmount {
				t.Errorf("amount.value = %v, want %v", got, tc.wantAmount)
			}
			if tc.wantAmount == nil {
				if _, has := c.JSON["amount"]; has {
					t.Error("整单退款不应携带 amount")
				}
			} else if got := dig(c.JSON, "amount", "currency_code"); got != chutil.FirstNonEmpty(cfgValue(tc.cfg, "currency"), "USD") {
				t.Errorf("amount.currency_code = %v", got)
			}
			if c.JSON["invoice_id"] != testRefundNo || c.JSON["note_to_payer"] != tc.wantNote {
				t.Errorf("body = %s", c.Body)
			}
			if tc.unknown {
				if res != nil || !isUnknown(err) {
					t.Fatalf("结果未知时应返回非业务错误, got res=%+v err=%v", res, err)
				}
				assertNoLeak(t, s, err)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if res.Status != tc.wantStatus || !strings.Contains(res.Msg, tc.wantMsg) || (tc.wantMsg == "") != (res.Msg == "") {
				t.Fatalf("res = %+v", res)
			}
			if tc.status < 300 && res.APIRefundNo != "1JU08902781691411" {
				t.Errorf("APIRefundNo = %q", res.APIRefundNo)
			}
		})
	}
}

func cfgValue(kv []string, key string) string {
	for i := 0; i+1 < len(kv); i += 2 {
		if kv[i] == key {
			return kv[i+1]
		}
	}
	return ""
}

func TestRefundRejectedLocally(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(r *channel.RefundRequest)
		want   string
	}{
		{"缺退款单号", func(r *channel.RefundRequest) { r.RefundNo = "" }, "不完整"},
		{"缺订单", func(r *channel.RefundRequest) { r.Order = nil }, "不完整"},
		{"金额为 0", func(r *channel.RefundRequest) { r.Amount = 0 }, "金额"},
		{"超过订单金额", func(r *channel.RefundRequest) { r.Amount = 2000 }, "金额"},
		{"缺扣款单号", func(r *channel.RefundRequest) { r.Order.APITradeNo = "" }, "扣款单号"},
		{"扣款单号非法", func(r *channel.RefundRequest) { r.Order.APITradeNo = "x/../y" }, "扣款单号"},
		{"换算后不足一分", func(r *channel.RefundRequest) { r.Amount = 3; r.Channel.Config["exchange_rate"] = "7.2" }, "金额换算失败"},
		{"配置错误", func(r *channel.RefundRequest) { r.Channel.Config["client_id"] = "" }, "Client ID"},
	}
	for _, tc := range cases {
		for _, query := range []bool{false, true} {
			t.Run(tc.name, func(t *testing.T) {
				s := newPPServer(t)
				p, _ := newPlugin(s.srv.Client())
				req := refundReq(testChannel(s.srv.URL))
				tc.mutate(req)
				call := p.Refund
				if query {
					call = p.RefundQuery
				}
				res, err := call(ctx, req)
				if ce := bizError(err); ce == nil || !strings.Contains(ce.Msg, tc.want) || res != nil {
					t.Fatalf("res = %+v err = %v", res, err)
				}
				if n, _ := s.stats(); n != 0 || s.keys() != "" {
					t.Error("本地校验失败不应请求上游")
				}
			})
		}
	}
	p, _ := newPlugin(http.DefaultClient)
	if _, err := p.Refund(ctx, nil); bizError(err) == nil {
		t.Error("空请求应返回业务错误")
	}
}

func TestRefundQueryReplaysRefund(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(r *channel.RefundRequest)
		status  int
		body    string
		want    channel.RefundStatus
		unknown bool
	}{
		{name: "完成", status: 200, body: refundBody("COMPLETED"), want: channel.StatusSuccess},
		{name: "仍在处理", status: 200, body: refundBody("PENDING"), want: channel.StatusProcessing},
		{name: "失败", status: 200, body: refundBody("FAILED"), want: channel.StatusFailed},
		{name: "已取消", status: 200, body: refundBody("CANCELLED"), want: channel.StatusFailed},
		{name: "整单退", mutate: func(r *channel.RefundRequest) { r.Amount = r.Order.Amount }, status: 200, body: refundBody("COMPLETED"), want: channel.StatusSuccess},
		// 重放时上游的任何错误都不能当作退款失败：原请求可能早已成功。
		{name: "业务错误→未知", status: 422, body: `{"name":"UNPROCESSABLE_ENTITY","details":[{"issue":"CAPTURE_FULLY_REFUNDED","description":"The capture has already been fully refunded."}]}`, unknown: true},
		{name: "参数与原请求不符→未知", status: 400, body: `{"name":"INVALID_REQUEST","message":"Request is not well-formed, syntactically incorrect, or violates schema."}`, unknown: true},
		{name: "404→未知", status: 404, body: notFoundBody, unknown: true},
		{name: "5xx→未知", status: 503, body: `{"name":"SERVICE_UNAVAILABLE"}`, unknown: true},
		{name: "未知状态→未知", status: 200, body: refundBody("WHAT"), unknown: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newPPServer(t)
			s.reply(refundPath, 201, refundBody("PENDING"))
			p, ck := newPlugin(s.srv.Client())
			req := refundReq(testChannel(s.srv.URL))
			if tc.mutate != nil {
				tc.mutate(req)
			}
			if res, err := p.Refund(ctx, req); err != nil || res.Status != channel.StatusProcessing {
				t.Fatalf("Refund: %+v, %v", res, err)
			}
			ck.Add(5 * time.Minute)
			s.reply(refundPath, tc.status, tc.body)
			res, err := p.RefundQuery(ctx, req)
			calls := s.all()
			if len(calls) != 2 || calls[1].Key != refundPath {
				t.Fatalf("keys = %s", s.keys())
			}
			// 查询就是重放：幂等头与请求体都必须与原退款请求逐字节一致。
			if calls[1].Header.Get("PayPal-Request-Id") != testRefundNo || !bytes.Equal(calls[0].Body, calls[1].Body) {
				t.Errorf("重放的请求与原请求不一致:\n%s\n%s", calls[0].Body, calls[1].Body)
			}
			if tc.unknown {
				if res != nil || !isUnknown(err) {
					t.Fatalf("应为结果未知, got res=%+v err=%v", res, err)
				}
				return
			}
			if err != nil || res.Status != tc.want || res.APIRefundNo != "1JU08902781691411" {
				t.Fatalf("res = %+v err = %v", res, err)
			}
		})
	}
}

// ---------------------------------------------------------------- 网络错误

func TestTimeoutIsUnknownAndLeaksNothing(t *testing.T) {
	s := createdOrderServer(t)
	s.reply(refundPath, 201, refundBody("COMPLETED"))
	client := s.srv.Client()
	client.Timeout = 50 * time.Millisecond
	p, _ := newPlugin(client)
	ch := testChannel(s.srv.URL)
	queryOnce(t, p, ch) // 先取到 token，让超时发生在退款请求上
	s.mu.Lock()
	s.delay = 300 * time.Millisecond
	s.mu.Unlock()

	res, err := p.Refund(ctx, refundReq(ch))
	var ne *chutil.NetError
	if res != nil || !errors.As(err, &ne) || !ne.Timeout() {
		t.Fatalf("应为超时错误, got res=%+v err=%T %v", res, err, err)
	}
	if bizError(err) != nil {
		t.Error("超时不能被当作明确的业务失败")
	}
	assertNoLeak(t, s, err)
	if strings.Contains(err.Error(), s.srv.URL) {
		t.Error("错误信息不应包含请求地址")
	}

	res, err = p.RefundQuery(ctx, refundReq(ch))
	if res != nil || !isUnknown(err) {
		t.Fatalf("查询超时同样是结果未知, got res=%+v err=%v", res, err)
	}
	if _, err = p.Submit(ctx, submitReq(ch)); !isUnknown(err) {
		t.Fatalf("下单超时 err = %v", err)
	}
}

func TestTokenTimeoutIsUnknown(t *testing.T) {
	s := newPPServer(t)
	s.tokenDelay = 300 * time.Millisecond
	client := s.srv.Client()
	client.Timeout = 50 * time.Millisecond
	p, _ := newPlugin(client)
	res, err := p.Refund(ctx, refundReq(testChannel(s.srv.URL)))
	if res != nil || !isUnknown(err) {
		t.Fatalf("res = %+v err = %v", res, err)
	}
	if strings.Contains(err.Error(), testSecret) || strings.Contains(err.Error(), base64.StdEncoding.EncodeToString([]byte(testClientID+":"+testSecret))) {
		t.Errorf("错误信息泄露了凭证: %v", err)
	}
	if s.keys() != "" {
		t.Error("没有 token 时不应发出业务请求")
	}
}

func TestCanceledWhileWaitingForToken(t *testing.T) {
	s := createdOrderServer(t)
	s.tokenDelay = 200 * time.Millisecond
	p, _ := newPlugin(s.srv.Client())
	ch := testChannel(s.srv.URL)
	done := make(chan struct{})
	go func() { // 第一个请求占住取 token 的名额
		defer close(done)
		o := testOrder()
		o.APITradeNo = testOrderID
		p.Query(ctx, ch, o)
	}()
	for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(time.Millisecond) {
		if n, _ := s.stats(); n == 1 { // 第一个请求已经在取 token
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("第一个请求迟迟没有开始取 token")
		}
	}
	tctx, cancel := context.WithTimeout(ctx, 30*time.Millisecond)
	defer cancel()
	o := testOrder()
	o.APITradeNo = testOrderID
	start := time.Now()
	_, err := p.Query(tctx, ch, o)
	if !isUnknown(err) || time.Since(start) > 150*time.Millisecond {
		t.Fatalf("排队等 token 时应随 ctx 取消立即返回, err = %v, 耗时 %v", err, time.Since(start))
	}
	<-done
	if n, _ := s.stats(); n != 1 {
		t.Errorf("取 token %d 次", n)
	}
}

// ---------------------------------------------------------------- 元信息

func TestInfoAndCapabilities(t *testing.T) {
	p := New(channel.Deps{})
	info := p.Info()
	if info.Name != "paypal" || info.Title != "PayPal" || len(info.AppTypes) != 0 || info.NeedWxMP || info.NeedWxMini ||
		len(info.PayTypes) != 1 || info.PayTypes[0] != "paypal" || len(info.TransTypes) != 0 {
		t.Fatalf("info = %+v", info)
	}
	keys := map[string]channel.Input{}
	for _, in := range info.Inputs {
		if _, dup := keys[in.Key]; dup {
			t.Errorf("参数 %s 重复", in.Key)
		}
		keys[in.Key] = in
	}
	for _, k := range []string{"client_id", "client_secret", "mode", "currency", "exchange_rate", "webhook_id", "api_base"} {
		if _, ok := keys[k]; !ok {
			t.Errorf("缺少参数 %s", k)
		}
	}
	if len(keys) != 7 {
		t.Errorf("参数数量 = %d", len(keys))
	}
	if !keys["client_secret"].Secret || keys["client_id"].Secret || !keys["client_id"].Required || !keys["client_secret"].Required ||
		keys["exchange_rate"].Required || keys["webhook_id"].Required || keys["api_base"].Required {
		t.Errorf("参数定义不正确: %+v", keys)
	}
	if keys["mode"].Default != "live" || len(keys["mode"].Options) != 2 || keys["currency"].Default != "USD" || len(keys["currency"].Options) != len(currencies) {
		t.Errorf("select 参数定义不正确")
	}
	// select 的默认值必须在选项内；默认值能通过配置解析。
	for _, k := range []string{"mode", "currency"} {
		found := false
		for _, o := range keys[k].Options {
			found = found || o.Value == keys[k].Default
		}
		if !found {
			t.Errorf("%s 的默认值不在选项内", k)
		}
	}
	caps := channel.CapsOf(p)
	if !caps.Query || !caps.Refund || caps.Close || caps.Transfer || caps.Complaint || caps.ProfitShare {
		t.Errorf("caps = %+v", caps)
	}
	if _, ok := any(p).(channel.Returner); !ok {
		t.Error("应实现 Returner")
	}
	if _, ok := any(p).(channel.RefundQuerier); !ok {
		t.Error("应实现 RefundQuerier")
	}
}

// ---------------------------------------------------------------- 基准

func BenchmarkTokenCacheGet(b *testing.B) {
	tc := newTokenCache()
	c := &config{apiBase: liveAPIBase, clientID: testClientID, secret: testSecret}
	key := c.tokenKey()
	tc.put(tc.entry(key, fixedNow), "tok", fixedNow.Add(time.Hour))
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if tc.get(c.tokenKey(), fixedNow) == "" {
			b.Fatal("miss")
		}
	}
}

// BenchmarkNotify 衡量一次完整的 Webhook 处理（含一次到模拟上游的验签往返）。
func BenchmarkNotify(b *testing.B) {
	s := newPPServer(b)
	body := captureEvent()
	s.trustEvent(body)
	p, _ := newPlugin(s.srv.Client())
	ch := testChannel(s.srv.URL)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := p.Notify(ctx, notifyReq(ch, body)); err != nil {
			b.Fatal(err)
		}
	}
}
