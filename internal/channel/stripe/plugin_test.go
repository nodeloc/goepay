package stripe

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
	"github.com/nodeloc/goepay/internal/money"
)

// ---------------------------------------------------------------- 配置与金额

func TestLoadConfig(t *testing.T) {
	c, err := loadConfig(testChannel("", "stripe", "currency", " USD ", "exchange_rate", "7.2",
		"payment_method_types", "card, alipay,,wechat_pay,card"), true)
	if err != nil {
		t.Fatal(err)
	}
	if c.currency != "usd" || c.decimals != 2 || c.unitMult != 1 || c.apiBase != defaultAPIBase || c.rate == 0 {
		t.Errorf("config = %+v", c)
	}
	if got := strings.Join(c.methodTypes, ","); got != "card,alipay,wechat_pay" {
		t.Errorf("支付方式 = %s", got)
	}
	// 缺省货币为人民币；末尾的斜杠会被去掉。
	c, err = loadConfig(testChannel("https://stripe.example.com/", "stripe"), true)
	if err != nil || c.currency != "cny" || c.apiBase != "https://stripe.example.com" || c.rate != 0 {
		t.Fatalf("config = %+v err = %v", c, err)
	}

	bad := []struct {
		name string
		kv   []string
		want string
	}{
		{"缺少密钥", []string{"secret_key", ""}, "密钥"},
		{"货币不是三位字母", []string{"currency", "rmb1"}, "货币"},
		{"货币含非字母", []string{"currency", "u$d"}, "货币"},
		{"三位小数货币", []string{"currency", "KWD"}, "三位小数"},
		{"汇率格式错误", []string{"exchange_rate", "abc"}, "汇率"},
		{"汇率为 0", []string{"exchange_rate", "0"}, "汇率"},
		{"支付方式含非法字符", []string{"payment_method_types", "card,Ali-Pay"}, "支付方式"},
		{"接口地址不合法", []string{"api_base", "ftp://stripe.example.com"}, "接口地址"},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			_, err := loadConfig(testChannel("", "stripe", tc.kv...), true)
			var ce *channel.Error
			if !errors.As(err, &ce) || !strings.Contains(ce.Msg, tc.want) {
				t.Fatalf("err = %v", err)
			}
		})
	}
	if _, err := loadConfig(nil, true); err == nil {
		t.Error("通道为空应失败")
	}
	// 验签通知不需要 API 密钥。
	if _, err := loadConfig(testChannel("", "stripe", "secret_key", ""), false); err != nil {
		t.Errorf("needKey=false 时不应要求密钥: %v", err)
	}
}

func TestAmountConversion(t *testing.T) {
	cases := []struct {
		name     string
		currency string
		rate     string
		amount   money.Amount
		want     int64        // 发给上游的整数金额
		wantCNY  money.Amount // 由 want 还原的人民币金额
		wantBack bool         // 是否可还原
	}{
		// 期望值按「人民币 ÷ 汇率，四舍五入到最小货币单位」手工计算。
		{"人民币 不换汇", "cny", "", 1230, 1230, 1230, true},
		{"美元 12.30÷7.2=1.708→1.71", "usd", "7.2", 1230, 171, 0, false},
		{"美元 100÷7.2=13.888→13.89", "usd", "7.2", 10000, 1389, 0, false},
		{"美元 不换汇按 1:1", "usd", "", 1230, 1230, 1230, true},
		{"日元 不换汇 12.30→12", "jpy", "", 1230, 12, 1200, true},
		{"日元 100÷0.047=2127.66→2128", "jpy", "0.047", 10000, 2128, 0, false},
		{"韩元 100÷0.0052=19230.77→19231", "krw", "0.0052", 10000, 19231, 0, false},
		{"冰岛克朗 不换汇 12.30→12 克朗→1200", "isk", "", 1230, 1200, 1200, true},
		{"冰岛克朗 12.30÷0.05=246 克朗→24600", "isk", "0.05", 1230, 24600, 0, false},
		{"乌干达先令 100÷0.002=50000→5000000", "ugx", "0.002", 10000, 5000000, 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, err := loadConfig(testChannel("", "stripe", "currency", tc.currency, "exchange_rate", tc.rate), true)
			if err != nil {
				t.Fatal(err)
			}
			got, err := c.toMinor(tc.amount)
			if err != nil || got != tc.want {
				t.Fatalf("toMinor = %d, %v; want %d", got, err, tc.want)
			}
			back, ok := c.toCNY(got)
			if ok != tc.wantBack || back != tc.wantCNY {
				t.Errorf("toCNY = %d, %v; want %d, %v", back, ok, tc.wantCNY, tc.wantBack)
			}
		})
	}
	// 换算结果不足一个最小货币单位：业务错误，而不是生成 0 金额的订单。
	c, _ := loadConfig(testChannel("", "stripe", "currency", "usd", "exchange_rate", "7.2"), true)
	var ce *channel.Error
	if _, err := c.toMinor(3); !errors.As(err, &ce) || !strings.Contains(ce.Msg, "换算") {
		t.Errorf("err = %v", err)
	}
	// 整数单位货币：上游金额不是 100 的整数倍时无法还原。
	isk, _ := loadConfig(testChannel("", "stripe", "currency", "isk"), true)
	if _, ok := isk.toCNY(1250); ok {
		t.Error("isk 金额 1250 不应被还原")
	}
	if err := c.checkCurrency("USD"); err != nil {
		t.Errorf("货币比较应忽略大小写: %v", err)
	}
	if err := c.checkCurrency("eur"); err == nil {
		t.Error("货币不一致应报错")
	}
}

// ---------------------------------------------------------------- 下单

func TestSubmitFields(t *testing.T) {
	cases := []struct {
		name        string
		payType     string
		kv          []string
		wantMethods []string
		wantAmount  string
		wantCur     string
	}{
		{"支付宝", "alipay", nil, []string{"alipay"}, "1230", "cny"},
		{"微信", "wxpay", nil, []string{"wechat_pay"}, "1230", "cny"},
		{"银行卡 美元换汇", "bank", []string{"currency", "usd", "exchange_rate", "7.2"}, []string{"card"}, "171", "usd"},
		{"买家已选支付宝时忽略通道的支付方式参数", "alipay", []string{"payment_method_types", "card"}, []string{"alipay"}, "1230", "cny"},
		{"聚合 使用通道参数", "stripe", []string{"payment_method_types", "card,alipay,wechat_pay"}, []string{"card", "alipay", "wechat_pay"}, "1230", "cny"},
		{"聚合 未配置则不传", "stripe", nil, nil, "1230", "cny"},
		{"聚合 日元", "stripe", []string{"currency", "JPY", "exchange_rate", "0.047"}, nil, "262", "jpy"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeStripe(t)
			f.reply("POST /v1/checkout/sessions", 200,
				sessionJSON("cs_test_a1B2", "open", "unpaid", 1230, "cny", `"url":"https://checkout.example.com/c/pay/cs_test_a1B2"`))
			p := newPlugin(f.srv.Client())
			res, err := p.Submit(context.Background(), payRequest(testChannel(f.srv.URL, tc.payType, tc.kv...)))
			if err != nil {
				t.Fatal(err)
			}
			if res.Type != channel.ResultJump || res.URL != "https://checkout.example.com/c/pay/cs_test_a1B2" || res.APITradeNo != "cs_test_a1B2" {
				t.Fatalf("res = %+v", res)
			}
			c := f.last()
			if f.paths() != "POST /v1/checkout/sessions" {
				t.Fatalf("paths = %s", f.paths())
			}
			if c.Auth != "Bearer "+testSecretKey || c.IdemKey != testTradeNo || c.CType != "application/x-www-form-urlencoded" {
				t.Errorf("请求头不正确: auth=%q idem=%q ctype=%q", c.Auth, c.IdemKey, c.CType)
			}
			want := map[string]string{
				"mode":                "payment",
				"client_reference_id": testTradeNo,
				"metadata[trade_no]":  testTradeNo,
				"payment_intent_data[metadata][trade_no]": testTradeNo,
				"success_url":                                   testReturnURL,
				"cancel_url":                                    testReturnURL,
				"line_items[0][quantity]":                       "1",
				"line_items[0][price_data][currency]":           tc.wantCur,
				"line_items[0][price_data][unit_amount]":        tc.wantAmount,
				"line_items[0][price_data][product_data][name]": "VIP会员 <1&2>",
			}
			for k, v := range want {
				if c.Form.Get(k) != v {
					t.Errorf("%s = %q, want %q", k, c.Form.Get(k), v)
				}
			}
			var gotMethods []string
			for i := 0; ; i++ {
				v, ok := c.Form["payment_method_types["+strconv.Itoa(i)+"]"]
				if !ok {
					break
				}
				gotMethods = append(gotMethods, v[0])
			}
			if strings.Join(gotMethods, ",") != strings.Join(tc.wantMethods, ",") {
				t.Errorf("支付方式 = %v, want %v", gotMethods, tc.wantMethods)
			}
			wantClient := ""
			if contains(tc.wantMethods, "wechat_pay") {
				wantClient = "web"
			}
			if got := c.Form.Get("payment_method_options[wechat_pay][client]"); got != wantClient {
				t.Errorf("wechat_pay client = %q, want %q", got, wantClient)
			}
			for k := range c.Form {
				if strings.Contains(k, "expires_at") {
					t.Errorf("不应发送随时间变化的参数 %s", k)
				}
			}
		})
	}
}

// 同一订单重复下单：即使当前时间、设备、接口类型不同，发给上游的参数与幂等键也必须逐字节一致。
func TestSubmitIsDeterministic(t *testing.T) {
	f := newFakeStripe(t)
	f.reply("POST /v1/checkout/sessions", 200, sessionJSON("cs_test_1", "open", "unpaid", 1230, "cny", `"url":"https://checkout.example.com/c/1"`))
	now := fixedNow
	p := New(channel.Deps{HTTP: f.srv.Client(), Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: func() time.Time { return now }})
	ch := testChannel(f.srv.URL, "alipay")

	if _, err := p.Submit(context.Background(), payRequest(ch)); err != nil {
		t.Fatal(err)
	}
	now = fixedNow.Add(25 * time.Minute)
	second := payRequest(ch)
	second.Method, second.Device = channel.MethodJump, channel.DeviceMobile
	second.Order.ClientIP = "198.51.100.7"
	if _, err := p.Submit(context.Background(), second); err != nil {
		t.Fatal(err)
	}
	a, b := f.call(0), f.call(1)
	if a.Form.Encode() != b.Form.Encode() {
		t.Errorf("两次下单的参数不一致:\n%s\n%s", a.Form.Encode(), b.Form.Encode())
	}
	if a.IdemKey != testTradeNo || b.IdemKey != testTradeNo {
		t.Errorf("幂等键 = %q / %q", a.IdemKey, b.IdemKey)
	}
}

func TestSubmitMethods(t *testing.T) {
	f := newFakeStripe(t)
	f.reply("POST /v1/checkout/sessions", 200, sessionJSON("cs_test_1", "open", "unpaid", 1230, "cny", `"url":"https://checkout.example.com/c/1"`))
	p := newPlugin(f.srv.Client())
	for _, m := range []channel.Method{channel.MethodWeb, channel.MethodJump, ""} {
		req := payRequest(testChannel(f.srv.URL, "stripe"))
		req.Method = m
		if res, err := p.Submit(context.Background(), req); err != nil || res.Type != channel.ResultJump {
			t.Errorf("method %q: res = %+v err = %v", m, res, err)
		}
	}
	before := f.paths()
	for _, m := range []channel.Method{channel.MethodScan, channel.MethodJSAPI, channel.MethodApp, channel.MethodApplet, "weird"} {
		req := payRequest(testChannel(f.srv.URL, "stripe"))
		req.Method = m
		if _, err := p.Submit(context.Background(), req); !errors.Is(err, channel.ErrNotSupported) {
			t.Errorf("method %q: err = %v", m, err)
		}
	}
	if f.paths() != before {
		t.Error("不支持的接口类型不应请求上游")
	}
	if _, err := p.Submit(context.Background(), nil); err == nil {
		t.Error("空请求应失败")
	}
}

func TestSubmitErrors(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(r *channel.PayRequest)
		status  int
		body    string
		wantMsg string
		noCall  bool
		unknown bool
	}{
		{name: "幂等重放拿回已支付的会话", status: 200, body: sessionJSON("cs_test_1", "complete", "paid", 1230, "cny", `"url":null`), wantMsg: "已支付"},
		{name: "幂等重放拿回已过期的会话", status: 200, body: sessionJSON("cs_test_1", "expired", "unpaid", 1230, "cny", `"url":null`), wantMsg: "已过期"},
		{name: "未返回链接", status: 200, body: sessionJSON("cs_test_1", "open", "unpaid", 1230, "cny", ""), wantMsg: "已过期"},
		{name: "链接协议不合法", status: 200, body: sessionJSON("cs_test_1", "open", "unpaid", 1230, "cny", `"url":"javascript:alert(1)"`), wantMsg: "不合法"},
		{name: "上游拒绝", status: 400, body: stripeErr("invalid_request_error", "payment_method_unactivated", "The payment method type alipay is invalid."), wantMsg: "Stripe 下单失败：The payment method type alipay is invalid."},
		{name: "缺少跳转地址", mutate: func(r *channel.PayRequest) { r.ReturnURL = "" }, wantMsg: "跳转地址", noCall: true},
		{name: "缺少订单号", mutate: func(r *channel.PayRequest) { r.Order.TradeNo = "" }, wantMsg: "订单号", noCall: true},
		{name: "金额为 0", mutate: func(r *channel.PayRequest) { r.Order.Amount = 0 }, wantMsg: "金额换算失败", noCall: true},
		{name: "配置缺密钥", mutate: func(r *channel.PayRequest) { r.Channel.Config["secret_key"] = "" }, wantMsg: "密钥", noCall: true},
		{name: "上游 5xx", status: 502, body: "<html>bad gateway</html>", unknown: true},
		{name: "成功应答不是 JSON", status: 200, body: "<html>ok</html>", unknown: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeStripe(t)
			f.reply("POST /v1/checkout/sessions", tc.status, tc.body)
			p := newPlugin(f.srv.Client())
			req := payRequest(testChannel(f.srv.URL, "alipay"))
			if tc.mutate != nil {
				tc.mutate(req)
			}
			res, err := p.Submit(context.Background(), req)
			if res != nil || err == nil {
				t.Fatalf("res = %+v err = %v", res, err)
			}
			if tc.unknown {
				if !chutil.IsUnknownOutcome(err) {
					t.Fatalf("err = %T %v", err, err)
				}
				return
			}
			var ce *channel.Error
			if !errors.As(err, &ce) || !strings.Contains(ce.Msg, tc.wantMsg) {
				t.Fatalf("err = %v", err)
			}
			if tc.noCall && f.paths() != "" {
				t.Errorf("不应请求上游, got %s", f.paths())
			}
		})
	}
}

func TestProductName(t *testing.T) {
	o := testOrder()
	o.Name = "  "
	if got := productName(o); got != testTradeNo {
		t.Errorf("空商品名应以订单号兜底, got %q", got)
	}
	o.Name = strings.Repeat("会", 200)
	if got := []rune(productName(o)); len(got) != 120 {
		t.Errorf("商品名应截到 120 个字符, got %d", len(got))
	}
}

// ---------------------------------------------------------------- Webhook

// 固定向量：期望签名由外部工具（openssl dgst -sha256 -hmac）独立计算得出。
func TestVerifySignatureVector(t *testing.T) {
	const (
		secret = "whsec_test_vector_secret"
		body   = `{"id":"evt_test_vector","type":"ping"}`
		header = "t=1796954400,v1=e6fd498aa365f46d4db02990a2c70b9d09cd846890c116afaf0c01301d1ca383"
	)
	if err := verifySignature(secret, header, []byte(body), fixedNow); err != nil {
		t.Fatalf("固定向量应通过: %v", err)
	}
	if err := verifySignature(secret, header, []byte(body+" "), fixedNow); err == nil {
		t.Error("请求体多一个空格必须失败")
	}
	// 测试内的独立实现与固定向量一致。
	if got := signHeader(secret, fixedNow, []byte(body)); got != header {
		t.Errorf("signHeader = %s", got)
	}
}

func TestNotifySignature(t *testing.T) {
	body := eventJSON("checkout.session.completed", sessionJSON("cs_test_1", "complete", "paid", 1230, "cny", `"payment_intent":"pi_test_1"`))
	good := signHeader(testWebhookSecret, fixedNow, []byte(body))
	_, goodSig, _ := strings.Cut(good, ",v1=")
	ts := strconv.FormatInt(fixedNow.Unix(), 10)
	cases := []struct {
		name    string
		header  string
		body    string
		kv      []string
		wantOK  bool
		wantErr string
	}{
		{name: "合法", header: good, wantOK: true},
		{name: "带空格与 v0", header: "t=" + ts + ", v1=" + goodSig + ", v0=deadbeef", wantOK: true},
		{name: "多个 v1 其一匹配（密钥轮换）", header: "t=" + ts + ",v1=" + strings.Repeat("0", 64) + ",v1=" + goodSig, wantOK: true},
		{name: "边界：恰好早 5 分钟", header: signHeader(testWebhookSecret, fixedNow.Add(-5*time.Minute), []byte(body)), wantOK: true},
		{name: "边界：恰好晚 5 分钟", header: signHeader(testWebhookSecret, fixedNow.Add(5*time.Minute), []byte(body)), wantOK: true},
		{name: "请求体被篡改", header: good, body: strings.Replace(body, `"amount_total":1230`, `"amount_total":1`, 1), wantErr: "签名校验失败"},
		{name: "订单号被篡改", header: good, body: strings.Replace(body, testTradeNo, "2026121110000000002", 1), wantErr: "签名校验失败"},
		{name: "密钥错误", header: signHeader("whsec_another_secret", fixedNow, []byte(body)), wantErr: "签名校验失败"},
		{name: "时间戳被改写", header: "t=" + strconv.FormatInt(fixedNow.Unix()+1, 10) + ",v1=" + goodSig, wantErr: "签名校验失败"},
		{name: "过期：早于 5 分钟", header: signHeader(testWebhookSecret, fixedNow.Add(-5*time.Minute-time.Second), []byte(body)), wantErr: "时间戳"},
		{name: "超前：晚于 5 分钟", header: signHeader(testWebhookSecret, fixedNow.Add(5*time.Minute+time.Second), []byte(body)), wantErr: "时间戳"},
		{name: "缺少 t", header: "v1=" + goodSig, wantErr: "缺少时间戳"},
		{name: "t 不是数字", header: "t=abc,v1=" + goodSig, wantErr: "缺少时间戳"},
		{name: "缺少 v1", header: "t=" + ts, wantErr: "缺少 v1"},
		{name: "只有 v0", header: "t=" + ts + ",v0=" + goodSig, wantErr: "缺少 v1"},
		{name: "v1 不是十六进制", header: "t=" + ts + ",v1=zzzz", wantErr: "缺少 v1"},
		{name: "缺少签名头", header: "", wantErr: "缺少时间戳"},
		{name: "通道未配置签名密钥", header: good, kv: []string{"webhook_secret", ""}, wantErr: "未配置"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newPlugin(http.DefaultClient)
			b := body
			if tc.body != "" {
				b = tc.body
			}
			h := http.Header{}
			if tc.header != "" {
				h.Set("Stripe-Signature", tc.header)
			}
			res, err := p.Notify(context.Background(), &channel.NotifyRequest{
				Channel: testChannel("", "alipay", tc.kv...), Header: h, Body: []byte(b),
			})
			if tc.wantOK {
				if err != nil || res.Paid == nil || res.Ack.Status != 200 {
					t.Fatalf("res = %+v err = %v", res, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want 包含 %q", err, tc.wantErr)
			}
			if res == nil || res.Paid != nil || res.Ack.Status != http.StatusBadRequest {
				t.Fatalf("验签失败必须应答 400 且不产生支付结果: %+v", res)
			}
			for _, secret := range []string{testWebhookSecret, goodSig} {
				if strings.Contains(err.Error(), secret) || strings.Contains(string(res.Ack.Body), secret) {
					t.Error("错误或应答中不得出现密钥 / 签名")
				}
			}
		})
	}
}

func TestNotifyEvents(t *testing.T) {
	paidSession := sessionJSON("cs_test_1", "complete", "paid", 1230, "cny",
		`"payment_intent":"pi_test_9","customer_details":{"email":"buyer@example.com"}`)
	cases := []struct {
		name      string
		body      string
		wantPaid  bool
		wantTrade string
		wantAPI   string
	}{
		{"completed 已付款", eventJSON("checkout.session.completed", paidSession), true, testTradeNo, "pi_test_9"},
		{"completed payment_intent 为展开对象", eventJSON("checkout.session.completed",
			sessionJSON("cs_test_1", "complete", "paid", 1230, "cny", `"payment_intent":{"id":"pi_test_obj","object":"payment_intent"}`)), true, testTradeNo, "pi_test_obj"},
		{"completed 无 payment_intent 时用会话号", eventJSON("checkout.session.completed",
			sessionJSON("cs_test_1", "complete", "paid", 1230, "cny", `"payment_intent":null`)), true, testTradeNo, "cs_test_1"},
		{"completed 异步方式待到账", eventJSON("checkout.session.completed",
			sessionJSON("cs_test_1", "complete", "unpaid", 1230, "cny", `"payment_intent":"pi_test_9"`)), false, testTradeNo, ""},
		{"completed 无需付款", eventJSON("checkout.session.completed",
			sessionJSON("cs_test_1", "complete", "no_payment_required", 0, "cny", "")), false, testTradeNo, ""},
		{"async_payment_succeeded", eventJSON("checkout.session.async_payment_succeeded", paidSession), true, testTradeNo, "pi_test_9"},
		{"async_payment_failed", eventJSON("checkout.session.async_payment_failed",
			sessionJSON("cs_test_1", "complete", "unpaid", 1230, "cny", "")), false, testTradeNo, ""},
		{"expired", eventJSON("checkout.session.expired", sessionJSON("cs_test_1", "expired", "unpaid", 1230, "cny", "")), false, testTradeNo, ""},
		{"只有 metadata 带订单号", eventJSON("checkout.session.completed",
			`{"id":"cs_test_2","mode":"payment","status":"complete","payment_status":"paid","client_reference_id":null,"metadata":{"trade_no":"`+testTradeNo+`"},"amount_total":1230,"currency":"cny","payment_intent":"pi_test_9"}`), true, testTradeNo, "pi_test_9"},
		{"订阅模式的会话忽略", eventJSON("checkout.session.completed",
			strings.Replace(paidSession, `"mode":"payment"`, `"mode":"subscription"`, 1)), false, "", ""},
		{"只有 client_reference_id（买家可自设）的会话忽略", eventJSON("checkout.session.completed",
			`{"id":"cs_test_4","mode":"payment","status":"complete","payment_status":"paid","client_reference_id":"`+testTradeNo+`","amount_total":1,"currency":"cny","payment_intent":"pi_x"}`), false, "", ""},
		{"client_reference_id 与 metadata 不一致的会话忽略", eventJSON("checkout.session.completed",
			`{"id":"cs_test_5","mode":"payment","status":"complete","payment_status":"paid","client_reference_id":"`+testTradeNo+`","metadata":{"trade_no":"OTHER"},"amount_total":1,"currency":"cny","payment_intent":"pi_x"}`), false, "", ""},
		{"不带平台订单号的会话忽略", eventJSON("checkout.session.completed",
			`{"id":"cs_test_3","mode":"payment","status":"complete","payment_status":"paid","amount_total":1230,"currency":"cny"}`), false, "", ""},
		{"其它事件", eventJSON("payment_intent.succeeded", `{"id":"pi_test_9","object":"payment_intent"}`), false, "", ""},
	}
	p := newPlugin(http.DefaultClient)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := p.Notify(context.Background(), notifyRequest(testChannel("", "alipay"), tc.body))
			if err != nil {
				t.Fatal(err)
			}
			if res.Ack.Status != 200 || !strings.Contains(string(res.Ack.Body), "received") {
				t.Errorf("ack = %+v", res.Ack)
			}
			if res.TradeNo != tc.wantTrade || (res.Paid != nil) != tc.wantPaid {
				t.Fatalf("res = %+v paid = %+v", res, res.Paid)
			}
			if !tc.wantPaid {
				return
			}
			if res.Paid.APITradeNo != tc.wantAPI || res.Paid.Amount != 1230 || !res.Paid.PaidAt.Equal(fixedNow.Add(-3*time.Second)) {
				t.Errorf("paid = %+v", res.Paid)
			}
			if tc.name == "completed 已付款" && res.Paid.Buyer != "buyer@example.com" {
				t.Errorf("buyer = %q", res.Paid.Buyer)
			}
		})
	}
}

func TestNotifyAmountAndCurrency(t *testing.T) {
	event := func(amount int64, currency string) string {
		return eventJSON("checkout.session.completed", sessionJSON("cs_test_1", "complete", "paid", amount, currency, `"payment_intent":"pi_test_9"`))
	}
	cases := []struct {
		name    string
		kv      []string
		body    string
		want    money.Amount
		wantErr bool
	}{
		{"人民币原样回传", nil, event(1230, "cny"), 1230, false},
		{"货币大小写不敏感", nil, event(1230, "CNY"), 1230, false},
		{"设置汇率后不回传金额", []string{"currency", "usd", "exchange_rate", "7.2"}, event(171, "usd"), 0, false},
		{"日元不换汇 ×100 还原", []string{"currency", "jpy"}, event(12, "jpy"), 1200, false},
		{"冰岛克朗不换汇 ÷100 再还原", []string{"currency", "isk"}, event(1200, "isk"), 1200, false},
		{"货币与通道配置不一致", []string{"currency", "usd"}, event(1230, "cny"), 0, true},
	}
	p := newPlugin(http.DefaultClient)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := p.Notify(context.Background(), notifyRequest(testChannel("", "stripe", tc.kv...), tc.body))
			if tc.wantErr {
				if err == nil || res.Paid != nil || res.Ack.Status != http.StatusBadRequest || res.TradeNo != testTradeNo {
					t.Fatalf("res = %+v err = %v", res, err)
				}
				return
			}
			if err != nil || res.Paid == nil || res.Paid.Amount != tc.want {
				t.Fatalf("res = %+v paid = %+v err = %v", res, res.Paid, err)
			}
		})
	}
}

func TestNotifyMalformed(t *testing.T) {
	p := newPlugin(http.DefaultClient)
	ch := testChannel("", "alipay")
	for name, body := range map[string]string{
		"不是 JSON":   "not-json",
		"缺少事件类型":    `{"id":"evt_1"}`,
		"会话对象类型不对":  `{"type":"checkout.session.completed","data":{"object":"oops"}}`,
		"会话对象是空字符串": `{"type":"checkout.session.completed","data":{"object":""}}`,
	} {
		res, err := p.Notify(context.Background(), notifyRequest(ch, body))
		if err == nil || res == nil || res.Ack.Status != http.StatusBadRequest || res.Paid != nil {
			t.Errorf("%s: res = %+v err = %v", name, res, err)
		}
	}
	if res, err := p.Notify(context.Background(), &channel.NotifyRequest{Channel: ch, Header: http.Header{}}); err == nil || res.Ack.Status != 400 {
		t.Errorf("空请求体应失败: %+v %v", res, err)
	}
	if res, err := p.Notify(context.Background(), nil); err == nil || res == nil || res.Ack.Status != 400 {
		t.Errorf("空请求应失败: %+v %v", res, err)
	}
	if res, err := p.Notify(context.Background(), notifyRequest(testChannel("", "alipay", "currency", "kwd"), "{}")); err == nil || res.Ack.Status != 400 {
		t.Errorf("配置错误应失败: %+v %v", res, err)
	}
}

// ---------------------------------------------------------------- 查单

func intentJSON(id, status string, amount int64, currency, tradeNo string) string {
	return `{"id":"` + id + `","object":"payment_intent","status":"` + status + `","amount":` + strconv.FormatInt(amount, 10) +
		`,"amount_received":` + strconv.FormatInt(amount, 10) + `,"currency":"` + currency +
		`","metadata":{"trade_no":"` + tradeNo + `"},"receipt_email":"buyer@example.com"}`
}

func TestQueryBySession(t *testing.T) {
	cases := []struct {
		name     string
		kv       []string
		status   int
		body     string
		wantPaid bool
		wantAmt  money.Amount
		wantErr  string
		unknown  bool
	}{
		{name: "已支付", status: 200, body: sessionJSON("cs_test_1", "complete", "paid", 1230, "cny", `"payment_intent":"pi_test_9","customer_details":{"email":"buyer@example.com"}`), wantPaid: true, wantAmt: 1230},
		{name: "未支付", status: 200, body: sessionJSON("cs_test_1", "open", "unpaid", 1230, "cny", "")},
		{name: "已过期", status: 200, body: sessionJSON("cs_test_1", "expired", "unpaid", 1230, "cny", "")},
		{name: "换汇后不回传金额", kv: []string{"currency", "usd", "exchange_rate", "7.2"}, status: 200,
			body: sessionJSON("cs_test_1", "complete", "paid", 171, "usd", `"payment_intent":"pi_test_9"`), wantPaid: true},
		{name: "汇率调整后金额不符只告警", kv: []string{"currency", "usd", "exchange_rate", "7.3"}, status: 200,
			body: sessionJSON("cs_test_1", "complete", "paid", 171, "usd", `"payment_intent":"pi_test_9"`), wantPaid: true},
		{name: "订单号不一致", status: 200, body: strings.ReplaceAll(sessionJSON("cs_test_1", "complete", "paid", 1230, "cny", ""), testTradeNo, "2026121110000000002"), wantErr: "不一致"},
		{name: "货币不一致", status: 200, body: sessionJSON("cs_test_1", "complete", "paid", 1230, "usd", ""), wantErr: "货币"},
		{name: "会话不存在", status: 404, body: stripeErr("invalid_request_error", "resource_missing", "No such checkout.session"), wantErr: "Stripe 查单失败"},
		{name: "上游 5xx", status: 500, body: stripeErr("api_error", "", "server error"), unknown: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeStripe(t)
			f.reply("GET /v1/checkout/sessions/cs_test_1", tc.status, tc.body)
			p := newPlugin(f.srv.Client())
			o := testOrder()
			o.APITradeNo = "cs_test_1"
			paid, err := p.Query(context.Background(), testChannel(f.srv.URL, "alipay", tc.kv...), o)
			switch {
			case tc.unknown:
				if !chutil.IsUnknownOutcome(err) || paid != nil {
					t.Fatalf("paid = %+v err = %v", paid, err)
				}
				return
			case tc.wantErr != "":
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || paid != nil {
					t.Fatalf("paid = %+v err = %v", paid, err)
				}
				return
			}
			if err != nil || (paid != nil) != tc.wantPaid {
				t.Fatalf("paid = %+v err = %v", paid, err)
			}
			if tc.wantPaid && (paid.APITradeNo != "pi_test_9" || paid.Amount != tc.wantAmt) {
				t.Errorf("paid = %+v", paid)
			}
			if c := f.last(); c.Method != "GET" || len(c.Form) != 0 || c.IdemKey != "" {
				t.Errorf("call = %+v", c)
			}
		})
	}
}

func TestQueryByIntent(t *testing.T) {
	cases := []struct {
		name     string
		body     string
		wantPaid bool
		wantErr  bool
	}{
		{"已成功", intentJSON("pi_test_9", "succeeded", 1230, "cny", testTradeNo), true, false},
		{"处理中", intentJSON("pi_test_9", "processing", 1230, "cny", testTradeNo), false, false},
		{"待付款", intentJSON("pi_test_9", "requires_payment_method", 1230, "cny", testTradeNo), false, false},
		{"订单号不一致", intentJSON("pi_test_9", "succeeded", 1230, "cny", "2026121110000000002"), false, true},
		{"货币不一致", intentJSON("pi_test_9", "succeeded", 1230, "eur", testTradeNo), false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeStripe(t)
			f.reply("GET /v1/payment_intents/pi_test_9", 200, tc.body)
			p := newPlugin(f.srv.Client())
			o := testOrder()
			o.APITradeNo = "pi_test_9"
			paid, err := p.Query(context.Background(), testChannel(f.srv.URL, "bank"), o)
			if (err != nil) != tc.wantErr || (paid != nil) != tc.wantPaid {
				t.Fatalf("paid = %+v err = %v", paid, err)
			}
			if tc.wantPaid && (paid.APITradeNo != "pi_test_9" || paid.Amount != 1230 || paid.Buyer != "buyer@example.com") {
				t.Errorf("paid = %+v", paid)
			}
		})
	}
}

func TestQueryBySearch(t *testing.T) {
	other := intentJSON("pi_other", "succeeded", 999, "cny", "2026121110000000002")
	cases := []struct {
		name     string
		status   int
		body     string
		wantPaid bool
		wantErr  bool
	}{
		{"命中已成功的一条", 200, `{"object":"search_result","data":[` + intentJSON("pi_test_8", "canceled", 1230, "cny", testTradeNo) + "," + intentJSON("pi_test_9", "succeeded", 1230, "cny", testTradeNo) + `],"has_more":false}`, true, false},
		{"没有结果", 200, `{"object":"search_result","data":[],"has_more":false}`, false, false},
		{"只有未成功的", 200, `{"object":"search_result","data":[` + intentJSON("pi_test_8", "requires_payment_method", 1230, "cny", testTradeNo) + `]}`, false, false},
		{"结果里的订单号不是本单（防御搜索的模糊匹配）", 200, `{"object":"search_result","data":[` + other + `]}`, false, false},
		{"搜索接口不可用", 400, stripeErr("invalid_request_error", "", "Search is not supported in your region"), false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeStripe(t)
			f.reply("GET /v1/payment_intents/search", tc.status, tc.body)
			p := newPlugin(f.srv.Client())
			paid, err := p.Query(context.Background(), testChannel(f.srv.URL, "alipay"), testOrder())
			if (err != nil) != tc.wantErr || (paid != nil) != tc.wantPaid {
				t.Fatalf("paid = %+v err = %v", paid, err)
			}
			if tc.wantPaid && (paid.APITradeNo != "pi_test_9" || paid.Amount != 1230) {
				t.Errorf("paid = %+v", paid)
			}
			if got, want := f.last().Query.Get("query"), "metadata['trade_no']:'"+testTradeNo+"'"; got != want {
				t.Errorf("query = %q, want %q", got, want)
			}
		})
	}
}

func TestQueryRejectsUnsafeTradeNo(t *testing.T) {
	f := newFakeStripe(t)
	p := newPlugin(f.srv.Client())
	for _, no := range []string{"T1' OR status:'succeeded", `T1"`, "T 1", "订单1", "T1\\"} {
		o := testOrder()
		o.TradeNo = no
		if paid, err := p.Query(context.Background(), testChannel(f.srv.URL, "alipay"), o); err == nil || paid != nil {
			t.Errorf("订单号 %q 应被拒绝", no)
		}
	}
	if f.paths() != "" {
		t.Errorf("不应请求上游, got %s", f.paths())
	}
	if _, err := p.Query(context.Background(), testChannel(f.srv.URL, "alipay"), nil); err == nil {
		t.Error("订单为空应失败")
	}
	if !safeTradeNo("Ab_9-z") || safeTradeNo("") {
		t.Error("safeTradeNo 判断不正确")
	}
}

// ---------------------------------------------------------------- 关单

func TestCloseBySession(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		body       string
		expStatus  int
		wantPaths  string
		wantBizErr string
		wantErr    bool
		unknown    bool
	}{
		{name: "未支付→过期", status: 200, body: sessionJSON("cs_test_1", "open", "unpaid", 1230, "cny", ""), expStatus: 200,
			wantPaths: "GET /v1/checkout/sessions/cs_test_1,POST /v1/checkout/sessions/cs_test_1/expire"},
		{name: "已过期", status: 200, body: sessionJSON("cs_test_1", "expired", "unpaid", 1230, "cny", ""), wantPaths: "GET /v1/checkout/sessions/cs_test_1"},
		{name: "已支付", status: 200, body: sessionJSON("cs_test_1", "complete", "paid", 1230, "cny", ""), wantPaths: "GET /v1/checkout/sessions/cs_test_1", wantBizErr: "已支付"},
		{name: "会话不存在", status: 404, body: stripeErr("invalid_request_error", "resource_missing", "No such session"), wantPaths: "GET /v1/checkout/sessions/cs_test_1"},
		{name: "订单号不一致", status: 200, body: strings.ReplaceAll(sessionJSON("cs_test_1", "open", "unpaid", 1230, "cny", ""), testTradeNo, "X2"),
			wantPaths: "GET /v1/checkout/sessions/cs_test_1", wantErr: true},
		{name: "过期请求被拒绝", status: 200, body: sessionJSON("cs_test_1", "open", "unpaid", 1230, "cny", ""), expStatus: 400,
			wantPaths: "GET /v1/checkout/sessions/cs_test_1,POST /v1/checkout/sessions/cs_test_1/expire", wantBizErr: "Stripe 关单失败"},
		{name: "过期请求 5xx", status: 200, body: sessionJSON("cs_test_1", "open", "unpaid", 1230, "cny", ""), expStatus: 503,
			wantPaths: "GET /v1/checkout/sessions/cs_test_1,POST /v1/checkout/sessions/cs_test_1/expire", unknown: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeStripe(t)
			f.reply("GET /v1/checkout/sessions/cs_test_1", tc.status, tc.body)
			expBody := sessionJSON("cs_test_1", "expired", "unpaid", 1230, "cny", "")
			if tc.expStatus >= 400 {
				expBody = stripeErr("invalid_request_error", "", "This Checkout Session cannot be expired.")
			}
			f.reply("POST /v1/checkout/sessions/cs_test_1/expire", tc.expStatus, expBody)
			p := newPlugin(f.srv.Client())
			o := testOrder()
			o.APITradeNo = "cs_test_1"
			err := p.Close(context.Background(), testChannel(f.srv.URL, "alipay"), o)
			var ce *channel.Error
			switch {
			case tc.unknown:
				if !chutil.IsUnknownOutcome(err) {
					t.Fatalf("err = %v", err)
				}
			case tc.wantBizErr != "":
				if !errors.As(err, &ce) || !strings.Contains(ce.Msg, tc.wantBizErr) {
					t.Fatalf("err = %v", err)
				}
			case tc.wantErr:
				if err == nil {
					t.Fatal("应失败")
				}
			default:
				if err != nil {
					t.Fatal(err)
				}
			}
			if f.paths() != tc.wantPaths {
				t.Errorf("paths = %s", f.paths())
			}
		})
	}
}

// 网关没有保存会话号时：列出 open 会话并按订单号定位，必要时翻页。
func TestCloseFallbackList(t *testing.T) {
	otherSession := func(id string) string {
		return `{"id":"` + id + `","mode":"payment","status":"open","client_reference_id":"OTHER-` + id + `"}`
	}
	mine := sessionJSON("cs_test_mine", "open", "unpaid", 1230, "cny", "")

	t.Run("第二页命中", func(t *testing.T) {
		f := newFakeStripe(t)
		f.on("GET /v1/checkout/sessions", func(c stripeCall) (int, string) {
			if c.Query.Get("starting_after") == "" {
				return 200, `{"object":"list","data":[` + otherSession("cs_a") + "," + otherSession("cs_b") + `],"has_more":true}`
			}
			return 200, `{"object":"list","data":[` + otherSession("cs_c") + "," + mine + `],"has_more":true}`
		})
		f.reply("POST /v1/checkout/sessions/cs_test_mine/expire", 200, sessionJSON("cs_test_mine", "expired", "unpaid", 1230, "cny", ""))
		p := newPlugin(f.srv.Client())
		if err := p.Close(context.Background(), testChannel(f.srv.URL, "alipay"), testOrder()); err != nil {
			t.Fatal(err)
		}
		if got := f.paths(); got != "GET /v1/checkout/sessions,GET /v1/checkout/sessions,POST /v1/checkout/sessions/cs_test_mine/expire" {
			t.Fatalf("paths = %s", got)
		}
		first, second := f.call(0), f.call(1)
		wantSince := strconv.FormatInt(fixedNow.Add(-5*time.Minute).Unix(), 10)
		if first.Query.Get("status") != "open" || first.Query.Get("limit") != "100" || first.Query.Get("created[gte]") != wantSince || first.Query.Get("starting_after") != "" {
			t.Errorf("第一页查询参数 = %v", first.Query)
		}
		if second.Query.Get("starting_after") != "cs_b" || second.Query.Get("created[gte]") != wantSince {
			t.Errorf("第二页查询参数 = %v", second.Query)
		}
	})

	t.Run("找不到视为无需关闭", func(t *testing.T) {
		f := newFakeStripe(t)
		f.reply("GET /v1/checkout/sessions", 200, `{"object":"list","data":[`+otherSession("cs_a")+`],"has_more":false}`)
		p := newPlugin(f.srv.Client())
		o := testOrder()
		o.APITradeNo = "pi_test_9" // 不是会话号，同样走兜底
		if err := p.Close(context.Background(), testChannel(f.srv.URL, "alipay"), o); err != nil {
			t.Fatal(err)
		}
		if f.paths() != "GET /v1/checkout/sessions" {
			t.Errorf("paths = %s", f.paths())
		}
	})

	t.Run("翻页有上限", func(t *testing.T) {
		f := newFakeStripe(t)
		n := 0
		f.on("GET /v1/checkout/sessions", func(c stripeCall) (int, string) {
			n++
			return 200, `{"object":"list","data":[` + otherSession("cs_p"+strconv.Itoa(n)) + `],"has_more":true}`
		})
		p := newPlugin(f.srv.Client())
		if err := p.Close(context.Background(), testChannel(f.srv.URL, "alipay"), testOrder()); err != nil {
			t.Fatal(err)
		}
		if n != listMaxPages {
			t.Errorf("翻了 %d 页, want %d", n, listMaxPages)
		}
	})

	t.Run("订单无创建时间则不兜底", func(t *testing.T) {
		f := newFakeStripe(t)
		p := newPlugin(f.srv.Client())
		o := testOrder()
		o.CreatedAt = time.Time{}
		if err := p.Close(context.Background(), testChannel(f.srv.URL, "alipay"), o); err != nil || f.paths() != "" {
			t.Fatalf("err = %v paths = %s", err, f.paths())
		}
	})

	t.Run("列表接口失败", func(t *testing.T) {
		f := newFakeStripe(t)
		f.reply("GET /v1/checkout/sessions", 500, stripeErr("api_error", "", "oops"))
		p := newPlugin(f.srv.Client())
		if err := p.Close(context.Background(), testChannel(f.srv.URL, "alipay"), testOrder()); !chutil.IsUnknownOutcome(err) {
			t.Fatalf("err = %v", err)
		}
	})

	if err := newPlugin(http.DefaultClient).Close(context.Background(), testChannel("", "alipay"), nil); err == nil {
		t.Error("订单为空应失败")
	}
}

// ---------------------------------------------------------------- 退款

func refundReq(ch *channel.Channel) *channel.RefundRequest {
	o := testOrder()
	o.APITradeNo = "pi_test_9"
	return &channel.RefundRequest{Channel: ch, Order: o, RefundNo: "R2026121110000000001", Amount: 500, Reason: "测试退款"}
}

func refundJSON(id, status, refundNo, extra string) string {
	s := `{"id":"` + id + `","object":"refund","status":"` + status + `","metadata":{"refund_no":"` + refundNo + `"}`
	if extra != "" {
		s += "," + extra
	}
	return s + "}"
}

func TestRefund(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		body       string
		wantStatus channel.RefundStatus
		wantMsg    string
		unknown    bool
	}{
		{name: "成功", status: 200, body: refundJSON("re_test_1", "succeeded", "R2026121110000000001", ""), wantStatus: channel.StatusSuccess},
		{name: "处理中", status: 200, body: refundJSON("re_test_1", "pending", "R2026121110000000001", ""), wantStatus: channel.StatusProcessing},
		{name: "待买家操作→处理中", status: 200, body: refundJSON("re_test_1", "requires_action", "R2026121110000000001", ""), wantStatus: channel.StatusProcessing},
		{name: "失败", status: 200, body: refundJSON("re_test_1", "failed", "R2026121110000000001", `"failure_reason":"expired_or_canceled_card"`), wantStatus: channel.StatusFailed, wantMsg: "Stripe 退款失败：expired_or_canceled_card"},
		{name: "已取消", status: 200, body: refundJSON("re_test_1", "canceled", "R2026121110000000001", ""), wantStatus: channel.StatusFailed, wantMsg: "Stripe 退款已取消"},
		{name: "未知状态→未知", status: 200, body: refundJSON("re_test_1", "weird", "R2026121110000000001", ""), unknown: true},
		{name: "已全额退款→失败", status: 400, body: stripeErr("invalid_request_error", "charge_already_refunded", "Charge has already been refunded."), wantStatus: channel.StatusFailed, wantMsg: "[charge_already_refunded]Charge has already been refunded."},
		{name: "余额不足→失败", status: 402, body: stripeErr("invalid_request_error", "balance_insufficient", "Insufficient funds."), wantStatus: channel.StatusFailed, wantMsg: "[balance_insufficient]Insufficient funds."},
		{name: "幂等键参数不一致→未知", status: 400, body: stripeErr("idempotency_error", "", "Keys for idempotent requests can only be used with the same parameters."), unknown: true},
		{name: "同一幂等键仍在处理→未知", status: 409, body: stripeErr("idempotency_error", "idempotency_key_in_use", "in use"), unknown: true},
		{name: "限流→未知", status: 429, body: stripeErr("invalid_request_error", "rate_limit", "Too many requests"), unknown: true},
		{name: "上游 5xx→未知", status: 500, body: stripeErr("api_error", "", "server error"), unknown: true},
		{name: "网关错误页→未知", status: 502, body: "<html>bad gateway</html>", unknown: true},
		{name: "成功应答不是 JSON→未知", status: 200, body: "ok", unknown: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeStripe(t)
			f.reply("POST /v1/refunds", tc.status, tc.body)
			p := newPlugin(f.srv.Client())
			res, err := p.Refund(context.Background(), refundReq(testChannel(f.srv.URL, "alipay")))
			if tc.unknown {
				var ce *channel.Error
				if err == nil || errors.As(err, &ce) || res != nil || !chutil.IsUnknownOutcome(err) {
					t.Fatalf("结果未知时应返回非业务错误, got res=%+v err=%v", res, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if res.Status != tc.wantStatus || res.Msg != tc.wantMsg {
				t.Fatalf("res = %+v", res)
			}
			if tc.status == 200 && res.APIRefundNo != "re_test_1" {
				t.Errorf("APIRefundNo = %q", res.APIRefundNo)
			}
			c := f.last()
			// 幂等键等于平台退款单号；部分退款带金额（最小货币单位）。
			if c.IdemKey != "R2026121110000000001" || c.Auth != "Bearer "+testSecretKey {
				t.Errorf("请求头不正确: idem=%q", c.IdemKey)
			}
			want := map[string]string{"payment_intent": "pi_test_9", "amount": "500", "reason": "requested_by_customer",
				"metadata[refund_no]": "R2026121110000000001", "metadata[reason]": "测试退款"}
			for k, v := range want {
				if c.Form.Get(k) != v {
					t.Errorf("%s = %q, want %q", k, c.Form.Get(k), v)
				}
			}
		})
	}
}

func TestRefundAmountRules(t *testing.T) {
	f := newFakeStripe(t)
	f.reply("POST /v1/refunds", 200, refundJSON("re_test_1", "succeeded", "R2026121110000000001", ""))
	p := newPlugin(f.srv.Client())

	// 整单退款：不带 amount，由上游退回实收的全部金额。
	full := refundReq(testChannel(f.srv.URL, "alipay", "currency", "usd", "exchange_rate", "7.2"))
	full.Amount, full.Reason = full.Order.Amount, ""
	if _, err := p.Refund(context.Background(), full); err != nil {
		t.Fatal(err)
	}
	c := f.last()
	if _, ok := c.Form["amount"]; ok {
		t.Errorf("整单退款不应发送 amount: %v", c.Form)
	}
	if _, ok := c.Form["metadata[reason]"]; ok {
		t.Error("退款原因为空时不应发送 metadata[reason]")
	}

	// 部分退款按汇率换算：5.00÷7.2=0.694→0.69。
	part := refundReq(testChannel(f.srv.URL, "alipay", "currency", "usd", "exchange_rate", "7.2"))
	if _, err := p.Refund(context.Background(), part); err != nil {
		t.Fatal(err)
	}
	if got := f.last().Form.Get("amount"); got != "69" {
		t.Errorf("换汇后的退款金额 = %s, want 69", got)
	}

	// 同一退款单号重复请求：参数与幂等键完全一致。
	if _, err := p.Refund(context.Background(), part); err != nil {
		t.Fatal(err)
	}
	a, b := f.call(-2), f.call(-1)
	if a.Form.Encode() != b.Form.Encode() || a.IdemKey != b.IdemKey {
		t.Errorf("重复退款的请求不一致:\n%s\n%s", a.Form.Encode(), b.Form.Encode())
	}
}

func TestRefundRejectedBeforeSending(t *testing.T) {
	f := newFakeStripe(t)
	p := newPlugin(f.srv.Client())
	cases := []struct {
		name   string
		mutate func(r *channel.RefundRequest)
		want   string
	}{
		{"缺少退款单号", func(r *channel.RefundRequest) { r.RefundNo = "" }, "不完整"},
		{"缺少订单", func(r *channel.RefundRequest) { r.Order = nil }, "不完整"},
		{"金额为 0", func(r *channel.RefundRequest) { r.Amount = 0 }, "金额"},
		{"超过订单金额", func(r *channel.RefundRequest) { r.Amount = 2000 }, "金额"},
		{"缺少上游单号", func(r *channel.RefundRequest) { r.Order.APITradeNo = "" }, "支付单号"},
		{"配置缺密钥", func(r *channel.RefundRequest) { r.Channel.Config["secret_key"] = "" }, "密钥"},
		{"退款金额换算后不足最小单位", func(r *channel.RefundRequest) {
			r.Channel.Config["currency"], r.Channel.Config["exchange_rate"] = "usd", "7.2"
			r.Amount = 3
		}, "换算"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := refundReq(testChannel(f.srv.URL, "alipay"))
			tc.mutate(req)
			res, err := p.Refund(context.Background(), req)
			var ce *channel.Error
			if res != nil || !errors.As(err, &ce) || !strings.Contains(ce.Msg, tc.want) {
				t.Fatalf("res = %+v err = %v", res, err)
			}
		})
	}
	if _, err := p.Refund(context.Background(), nil); err == nil {
		t.Error("空请求应失败")
	}
	if f.paths() != "" {
		t.Errorf("参数问题不应请求上游, got %s", f.paths())
	}
}

// 订单上保存的是会话号时，先查会话换出 PaymentIntent 再退款。
func TestRefundResolvesSession(t *testing.T) {
	f := newFakeStripe(t)
	f.reply("GET /v1/checkout/sessions/cs_test_1", 200, sessionJSON("cs_test_1", "complete", "paid", 1230, "cny", `"payment_intent":"pi_from_session"`))
	f.reply("POST /v1/refunds", 200, refundJSON("re_test_1", "succeeded", "R2026121110000000001", ""))
	p := newPlugin(f.srv.Client())
	req := refundReq(testChannel(f.srv.URL, "alipay"))
	req.Order.APITradeNo = "cs_test_1"
	res, err := p.Refund(context.Background(), req)
	if err != nil || res.Status != channel.StatusSuccess {
		t.Fatalf("res = %+v err = %v", res, err)
	}
	if f.paths() != "GET /v1/checkout/sessions/cs_test_1,POST /v1/refunds" || f.last().Form.Get("payment_intent") != "pi_from_session" {
		t.Errorf("paths = %s form = %v", f.paths(), f.last().Form)
	}

	// 会话尚未产生付款 / 会话不存在：退款请求不会发出，按业务错误处理。
	for name, reply := range map[string][2]string{
		"未付款": {"200", sessionJSON("cs_test_1", "open", "unpaid", 1230, "cny", `"payment_intent":null`)},
		"不存在": {"404", stripeErr("invalid_request_error", "resource_missing", "No such session")},
	} {
		f2 := newFakeStripe(t)
		status, _ := strconv.Atoi(reply[0])
		f2.reply("GET /v1/checkout/sessions/cs_test_1", status, reply[1])
		req := refundReq(testChannel(f2.srv.URL, "alipay"))
		req.Order.APITradeNo = "cs_test_1"
		var ce *channel.Error
		if res, err := newPlugin(f2.srv.Client()).Refund(context.Background(), req); res != nil || !errors.As(err, &ce) {
			t.Errorf("%s: res = %+v err = %v", name, res, err)
		}
		if f2.paths() != "GET /v1/checkout/sessions/cs_test_1" {
			t.Errorf("%s: 不应发出退款请求, paths = %s", name, f2.paths())
		}
	}
}

func TestRefundQuery(t *testing.T) {
	const no = "R2026121110000000001"
	wrap := func(hasMore bool, items ...string) string {
		return `{"object":"list","data":[` + strings.Join(items, ",") + `],"has_more":` + strconv.FormatBool(hasMore) + `}`
	}
	other := refundJSON("re_other", "succeeded", "R-other", "")
	cases := []struct {
		name    string
		status  int
		body    string
		want    channel.RefundStatus
		wantNo  string
		wantErr bool
	}{
		{name: "成功（多笔退款中定位本单）", status: 200, body: wrap(false, other, refundJSON("re_test_1", "succeeded", no, "")), want: channel.StatusSuccess, wantNo: "re_test_1"},
		{name: "处理中", status: 200, body: wrap(false, refundJSON("re_test_1", "pending", no, "")), want: channel.StatusProcessing, wantNo: "re_test_1"},
		{name: "失败", status: 200, body: wrap(false, refundJSON("re_test_1", "failed", no, `"failure_reason":"lost_or_stolen_card"`)), want: channel.StatusFailed, wantNo: "re_test_1"},
		{name: "查不到→失败", status: 200, body: wrap(false, other), want: channel.StatusFailed},
		{name: "空列表→失败", status: 200, body: wrap(false), want: channel.StatusFailed},
		{name: "未知状态→未知", status: 200, body: wrap(false, refundJSON("re_test_1", "weird", no, "")), wantErr: true},
		{name: "接口 4xx→未知而不是失败", status: 400, body: stripeErr("invalid_request_error", "", "bad request"), wantErr: true},
		{name: "接口 5xx→未知", status: 500, body: stripeErr("api_error", "", "oops"), wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeStripe(t)
			f.reply("GET /v1/refunds", tc.status, tc.body)
			p := newPlugin(f.srv.Client())
			res, err := p.RefundQuery(context.Background(), refundReq(testChannel(f.srv.URL, "alipay")))
			if tc.wantErr {
				var ce *channel.Error
				if err == nil || res != nil || errors.As(err, &ce) {
					t.Fatalf("应为结果未知, got res=%+v err=%v", res, err)
				}
				return
			}
			if err != nil || res.Status != tc.want || res.APIRefundNo != tc.wantNo {
				t.Fatalf("res = %+v err = %v", res, err)
			}
			if res.NotFound != (tc.want == channel.StatusFailed && tc.wantNo == "") {
				t.Errorf("NotFound = %v", res.NotFound)
			}
			if c := f.last(); c.Query.Get("payment_intent") != "pi_test_9" || c.Query.Get("limit") != "100" || c.IdemKey != "" {
				t.Errorf("call = %+v", c)
			}
		})
	}

	t.Run("翻页后命中", func(t *testing.T) {
		f := newFakeStripe(t)
		f.on("GET /v1/refunds", func(c stripeCall) (int, string) {
			if c.Query.Get("starting_after") == "" {
				return 200, wrap(true, other)
			}
			return 200, wrap(false, refundJSON("re_test_2", "succeeded", no, ""))
		})
		res, err := newPlugin(f.srv.Client()).RefundQuery(context.Background(), refundReq(testChannel(f.srv.URL, "alipay")))
		if err != nil || res.Status != channel.StatusSuccess || res.APIRefundNo != "re_test_2" {
			t.Fatalf("res = %+v err = %v", res, err)
		}
		if f.last().Query.Get("starting_after") != "re_other" {
			t.Errorf("query = %v", f.last().Query)
		}
	})

	t.Run("退款过多仍未定位→未知", func(t *testing.T) {
		f := newFakeStripe(t)
		f.reply("GET /v1/refunds", 200, wrap(true, other))
		res, err := newPlugin(f.srv.Client()).RefundQuery(context.Background(), refundReq(testChannel(f.srv.URL, "alipay")))
		if res != nil || !chutil.IsUnknownOutcome(err) {
			t.Fatalf("res = %+v err = %v", res, err)
		}
	})

	t.Run("查会话失败→未知", func(t *testing.T) {
		f := newFakeStripe(t) // 未注册会话接口：返回 404
		req := refundReq(testChannel(f.srv.URL, "alipay"))
		req.Order.APITradeNo = "cs_test_1"
		res, err := newPlugin(f.srv.Client()).RefundQuery(context.Background(), req)
		var ce *channel.Error
		if res != nil || err == nil || errors.As(err, &ce) {
			t.Fatalf("res = %+v err = %v", res, err)
		}
	})

	t.Run("请求不完整", func(t *testing.T) {
		p := newPlugin(http.DefaultClient)
		var ce *channel.Error
		req := refundReq(testChannel("", "alipay"))
		req.RefundNo = ""
		if _, err := p.RefundQuery(context.Background(), req); !errors.As(err, &ce) {
			t.Fatalf("err = %v", err)
		}
		if _, err := p.RefundQuery(context.Background(), nil); !errors.As(err, &ce) {
			t.Fatalf("err = %v", err)
		}
	})
}

// ---------------------------------------------------------------- 网络错误与密钥保护

func TestTimeoutIsUnknownAndLeaksNothing(t *testing.T) {
	f := newFakeStripe(t)
	f.delay = 300 * time.Millisecond
	client := f.srv.Client()
	client.Timeout = 50 * time.Millisecond
	logs := &syncBuffer{}
	p := New(channel.Deps{HTTP: client, Logger: slog.New(slog.NewTextHandler(logs, nil)), Now: func() time.Time { return fixedNow }})
	ch := testChannel(f.srv.URL, "alipay")

	res, err := p.Refund(context.Background(), refundReq(ch))
	var ne *chutil.NetError
	if res != nil || !errors.As(err, &ne) || !ne.Timeout() {
		t.Fatalf("应为超时错误, got res=%+v err=%T %v", res, err, err)
	}
	var ce *channel.Error
	if errors.As(err, &ce) {
		t.Error("超时不能被当作明确的业务失败")
	}
	_, subErr := p.Submit(context.Background(), payRequest(ch))
	_, qErr := p.Query(context.Background(), ch, testOrder())
	for _, e := range []error{err, subErr, qErr} {
		if !chutil.IsUnknownOutcome(e) {
			t.Errorf("超时应归为结果未知: %v", e)
			continue
		}
		for _, secret := range []string{testSecretKey, "Bearer", f.srv.URL} {
			if strings.Contains(e.Error(), secret) {
				t.Errorf("错误信息泄露了敏感内容 %q: %v", secret, e)
			}
		}
	}
	if strings.Contains(logs.String(), testSecretKey) || strings.Contains(logs.String(), testWebhookSecret) {
		t.Error("日志中出现了密钥")
	}
}

// 密钥错误：上游的原始提示带有密钥片段，不得透传。
func TestAuthFailureDoesNotEchoKey(t *testing.T) {
	const wrongKey = "sk_test_WrongKeyValue0000000000000002"
	f := newFakeStripe(t)
	p := newPlugin(f.srv.Client())
	ch := testChannel(f.srv.URL, "alipay", "secret_key", wrongKey)

	_, err := p.Submit(context.Background(), payRequest(ch))
	var ce *channel.Error
	if !errors.As(err, &ce) || !strings.Contains(ce.Msg, "密钥无效") {
		t.Fatalf("err = %v", err)
	}
	res, rerr := p.Refund(context.Background(), refundReq(ch))
	if rerr != nil || res.Status != channel.StatusFailed {
		t.Fatalf("鉴权失败属于明确失败: res = %+v err = %v", res, rerr)
	}
	for _, text := range []string{err.Error(), res.Msg} {
		if strings.Contains(text, wrongKey) || strings.Contains(text, "sk_test") {
			t.Errorf("错误信息泄露了密钥: %s", text)
		}
	}
}

func TestErrorMessageIsSanitized(t *testing.T) {
	f := newFakeStripe(t)
	f.reply("POST /v1/refunds", 400, stripeErr("invalid_request_error", "parameter_invalid", "bad key "+testSecretKey+" "+strings.Repeat("x", 600)))
	p := newPlugin(f.srv.Client())
	res, err := p.Refund(context.Background(), refundReq(testChannel(f.srv.URL, "alipay")))
	if err != nil || res.Status != channel.StatusFailed {
		t.Fatalf("res = %+v err = %v", res, err)
	}
	if strings.Contains(res.Msg, testSecretKey) || len(res.Msg) > 400 {
		t.Errorf("上游提示未脱敏或未截断: %d 字节", len(res.Msg))
	}
	// 错误体不是 JSON 的 4xx：仍是明确失败，提示里带状态码。
	f.reply("POST /v1/refunds", 400, "plain text")
	res, err = p.Refund(context.Background(), refundReq(testChannel(f.srv.URL, "alipay")))
	if err != nil || res.Status != channel.StatusFailed || !strings.Contains(res.Msg, "400") {
		t.Fatalf("res = %+v err = %v", res, err)
	}
}

func TestRefUnmarshal(t *testing.T) {
	var s session
	for in, want := range map[string]string{
		`{"payment_intent":"pi_1"}`:          "pi_1",
		`{"payment_intent":{"id":"pi_2"}}`:   "pi_2",
		`{"payment_intent":null}`:            "",
		`{}`:                                 "",
		`{"payment_intent":{"object":"x"}}`:  "",
		`{"payment_intent":"pi_3","id":"a"}`: "pi_3",
	} {
		s = session{}
		if err := jsonUnmarshal(in, &s); err != nil || string(s.PaymentIntent) != want {
			t.Errorf("%s → %q, %v; want %q", in, s.PaymentIntent, err, want)
		}
	}
	if err := jsonUnmarshal(`{"payment_intent":123}`, &s); err == nil {
		t.Error("数字不是合法的引用")
	}
}

// ---------------------------------------------------------------- 元信息

func TestInfoAndCapabilities(t *testing.T) {
	p := New(channel.Deps{})
	info := p.Info()
	if info.Name != "stripe" || info.Title != "Stripe" || len(info.AppTypes) != 0 || info.NeedWxMP || info.NeedWxMini {
		t.Fatalf("info = %+v", info)
	}
	if got := strings.Join(info.PayTypes, ","); got != "alipay,wxpay,bank,stripe" {
		t.Errorf("PayTypes = %s", got)
	}
	keys := map[string]channel.Input{}
	for _, in := range info.Inputs {
		if _, dup := keys[in.Key]; dup || in.Label == "" {
			t.Errorf("参数 %s 重复或缺少名称", in.Key)
		}
		keys[in.Key] = in
	}
	for _, k := range []string{"secret_key", "webhook_secret", "currency", "payment_method_types", "exchange_rate", "api_base"} {
		if _, ok := keys[k]; !ok {
			t.Errorf("缺少参数 %s", k)
		}
	}
	if len(keys) != 6 {
		t.Errorf("参数个数 = %d", len(keys))
	}
	if !keys["secret_key"].Secret || !keys["secret_key"].Required || !keys["webhook_secret"].Secret || keys["currency"].Default != "cny" {
		t.Errorf("参数定义不正确: %+v", keys)
	}
	caps := channel.CapsOf(p)
	if !caps.Query || !caps.Refund || !caps.Close || caps.Transfer || caps.Complaint || caps.ProfitShare {
		t.Errorf("caps = %+v", caps)
	}
	if _, ok := any(p).(channel.RefundQuerier); !ok {
		t.Error("应实现 RefundQuerier")
	}
}

// ---------------------------------------------------------------- 基准

// BenchmarkNotify 衡量一次完整的通知处理：验签 + 事件解析。
func BenchmarkNotify(b *testing.B) {
	p := newPlugin(http.DefaultClient)
	req := notifyRequest(testChannel("", "alipay"), eventJSON("checkout.session.completed",
		sessionJSON("cs_test_1", "complete", "paid", 1230, "cny", `"payment_intent":"pi_test_9"`)))
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := p.Notify(context.Background(), req); err != nil {
			b.Fatal(err)
		}
	}
}
