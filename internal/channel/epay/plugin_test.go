package epay

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
)

const (
	testPID = "1001"
	testKey = "testkey0123456789"
)

// upstream 是模拟的易支付上游站点。
type upstream struct {
	t     testing.TB
	srv   *httptest.Server
	mu    sync.Mutex
	calls []upCall
	mapi  func(w http.ResponseWriter, form url.Values)
	api   func(w http.ResponseWriter, act string, params url.Values)
	delay time.Duration
}

type upCall struct {
	Path   string
	Method string
	Query  url.Values
	Form   url.Values
}

func newUpstream(t testing.TB) *upstream {
	u := &upstream{t: t}
	u.srv = httptest.NewTLSServer(http.HandlerFunc(u.serve))
	t.Cleanup(u.srv.Close)
	return u
}

func (u *upstream) serve(w http.ResponseWriter, r *http.Request) {
	if u.delay > 0 {
		select {
		case <-time.After(u.delay):
		case <-r.Context().Done():
			return
		}
	}
	_ = r.ParseForm()
	u.mu.Lock()
	u.calls = append(u.calls, upCall{Path: r.URL.Path, Method: r.Method, Query: r.URL.Query(), Form: r.PostForm})
	u.mu.Unlock()
	switch r.URL.Path {
	case "/mapi.php":
		if u.mapi == nil {
			http.NotFound(w, r)
			return
		}
		if !verifyMD5(chutil.Flatten(r.PostForm), testKey) {
			u.t.Errorf("mapi 请求签名无效")
		}
		u.mapi(w, r.PostForm)
	case "/api.php":
		params := r.URL.Query()
		if r.Method == http.MethodPost {
			params = r.PostForm
		}
		if params.Get("pid") != testPID || params.Get("key") != testKey {
			io.WriteString(w, `{"code":-3,"msg":"商户密钥错误"}`)
			return
		}
		u.api(w, r.URL.Query().Get("act"), params)
	default:
		http.NotFound(w, r)
	}
}

func (u *upstream) last() upCall {
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(u.calls) == 0 {
		u.t.Fatalf("上游没有收到任何请求")
	}
	return u.calls[len(u.calls)-1]
}

func newPlugin(client *http.Client) *Plugin {
	return New(channel.Deps{HTTP: client, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
}

func testChannel(apiURL string) *channel.Channel {
	return &channel.Channel{ID: 3, Plugin: "epay", PayType: "alipay",
		Config: map[string]string{"apiurl": apiURL, "pid": testPID, "key": testKey}}
}

func testOrder() *channel.Order {
	return &channel.Order{TradeNo: "2026121110000000001", Name: "VIP会员", Amount: 1230, ClientIP: "203.0.113.9"}
}

func payReq(ch *channel.Channel, method channel.Method, dev channel.Device) *channel.PayRequest {
	return &channel.PayRequest{Channel: ch, Order: testOrder(), Method: method, Device: dev,
		NotifyURL: "https://pay.example.com/pay/notify/2026121110000000001",
		ReturnURL: "https://pay.example.com/pay/return/2026121110000000001"}
}

func TestSignVector(t *testing.T) {
	// 期望值由独立脚本按「排序拼接 + 密钥，取 MD5」规则计算得出。
	params := map[string]string{
		"pid": "1001", "trade_no": "U20260001", "out_trade_no": "20260001", "type": "alipay", "name": "VIP",
		"money": "1.00", "trade_status": "TRADE_SUCCESS", "param": "", "sign": "x", "sign_type": "MD5",
	}
	if got := signMD5(params, testKey); got != "8453069af699c01275a00766c73bdf26" {
		t.Fatalf("sign = %s", got)
	}
	params["sign"] = "8453069AF699C01275A00766C73BDF26"
	if !verifyMD5(params, testKey) {
		t.Error("大写签名也应通过")
	}
	params["money"] = "100.00"
	if verifyMD5(params, testKey) {
		t.Error("篡改后必须失败")
	}
}

func TestSubmit(t *testing.T) {
	cases := []struct {
		name     string
		method   channel.Method
		mapi     func(w http.ResponseWriter, form url.Values)
		wantType channel.ResultType
		wantVal  string
		wantErr  error
		wantMsg  string
		unknown  bool
	}{
		{name: "payurl→jump", mapi: func(w http.ResponseWriter, f url.Values) {
			io.WriteString(w, `{"code":1,"trade_no":"U1","payurl":"https://up.example.com/pay/alipay/U1/"}`)
		}, wantType: channel.ResultJump, wantVal: "https://up.example.com/pay/alipay/U1/"},
		{name: "qrcode", mapi: func(w http.ResponseWriter, f url.Values) {
			io.WriteString(w, `{"code":1,"trade_no":"U1","qrcode":"weixin://wxpay/bizpayurl?pr=abc"}`)
		}, wantType: channel.ResultQRCode, wantVal: "weixin://wxpay/bizpayurl?pr=abc"},
		{name: "urlscheme", mapi: func(w http.ResponseWriter, f url.Values) {
			io.WriteString(w, `{"code":"1","urlscheme":"weixin://dl/business/?ticket=abc"}`)
		}, wantType: channel.ResultURLScheme, wantVal: "weixin://dl/business/?ticket=abc"},
		{name: "上游业务错误", mapi: func(w http.ResponseWriter, f url.Values) {
			io.WriteString(w, `{"code":-1,"msg":"商户余额不足"}`)
		}, wantMsg: "商户余额不足"},
		{name: "未返回链接", mapi: func(w http.ResponseWriter, f url.Values) { io.WriteString(w, `{"code":1}`) }, wantMsg: "未返回支付链接"},
		{name: "上游没有 mapi(404)→表单", mapi: nil, wantType: channel.ResultHTML},
		{name: "上游返回网页→表单", mapi: func(w http.ResponseWriter, f url.Values) { io.WriteString(w, "<html>首页</html>") }, wantType: channel.ResultHTML},
		{name: "上游 502→未知", mapi: func(w http.ResponseWriter, f url.Values) { http.Error(w, "bad gateway", http.StatusBadGateway) }, unknown: true},
		{name: "jump→submit.php 链接", method: channel.MethodJump, wantType: channel.ResultJump},
		{name: "jsapi 不支持", method: channel.MethodJSAPI, wantErr: channel.ErrNotSupported},
		{name: "scan 不支持", method: channel.MethodScan, wantErr: channel.ErrNotSupported},
		{name: "app 不支持", method: channel.MethodApp, wantErr: channel.ErrNotSupported},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			u := newUpstream(t)
			u.mapi = tc.mapi
			p := newPlugin(u.srv.Client())
			method := tc.method
			if method == "" {
				method = channel.MethodWeb
			}
			res, err := p.Submit(context.Background(), payReq(testChannel(u.srv.URL), method, channel.DeviceWechat))
			var ce *channel.Error
			switch {
			case tc.wantErr != nil:
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v", err)
				}
				return
			case tc.wantMsg != "":
				if !errors.As(err, &ce) || !strings.Contains(ce.Msg, tc.wantMsg) {
					t.Fatalf("err = %v", err)
				}
				return
			case tc.unknown:
				if !chutil.IsUnknownOutcome(err) {
					t.Fatalf("err = %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if res.Type != tc.wantType {
				t.Fatalf("type = %s, want %s", res.Type, tc.wantType)
			}
			switch {
			case tc.method == channel.MethodJump:
				if !strings.HasPrefix(res.URL, u.srv.URL+"/submit.php?") {
					t.Fatalf("url = %s", res.URL)
				}
				pu, _ := url.Parse(res.URL)
				q := chutil.Flatten(pu.Query())
				if !verifyMD5(q, testKey) || q["money"] != "12.30" || q["sign_type"] != "MD5" || q["device"] != "" {
					t.Errorf("跳转链接参数不正确: %v", q)
				}
				if len(u.calls) != 0 {
					t.Error("jump 不应请求上游")
				}
			case res.Type == channel.ResultHTML:
				if !strings.Contains(res.HTML, `action="`+u.srv.URL+`/submit.php"`) || !strings.Contains(res.HTML, `name="sign"`) ||
					strings.Contains(res.HTML, `name="clientip"`) {
					t.Errorf("表单不正确: %s", res.HTML)
				}
			case res.Type == channel.ResultQRCode:
				if res.QRCode != tc.wantVal {
					t.Errorf("qrcode = %s", res.QRCode)
				}
			default:
				if res.URL != tc.wantVal {
					t.Errorf("url = %s", res.URL)
				}
			}
		})
	}
}

func TestMapiRequestFields(t *testing.T) {
	u := newUpstream(t)
	u.mapi = func(w http.ResponseWriter, f url.Values) { io.WriteString(w, `{"code":1,"qrcode":"x"}`) }
	p := newPlugin(u.srv.Client())
	ch := testChannel(u.srv.URL + "/") // 结尾带不带 / 都可以
	ch.PayType = "wxpay"
	if _, err := p.Submit(context.Background(), payReq(ch, channel.MethodWeb, channel.DeviceWechat)); err != nil {
		t.Fatal(err)
	}
	f := u.last().Form
	want := map[string]string{
		"pid": testPID, "type": "wxpay", "out_trade_no": "2026121110000000001", "name": "VIP会员",
		"money": "12.30", "device": "wechat", "clientip": "203.0.113.9", "sign_type": "MD5",
		"notify_url": "https://pay.example.com/pay/notify/2026121110000000001",
		"return_url": "https://pay.example.com/pay/return/2026121110000000001",
	}
	for k, v := range want {
		if f.Get(k) != v {
			t.Errorf("%s = %q, want %q", k, f.Get(k), v)
		}
	}
	if f.Get("key") != "" {
		t.Error("下单请求不得携带商户密钥")
	}
	if device(channel.DevicePC) != "pc" || device("") != "pc" || device(channel.DeviceAlipay) != "alipay" {
		t.Error("设备映射不正确")
	}
}

func TestConfigErrors(t *testing.T) {
	p := newPlugin(http.DefaultClient)
	for key, want := range map[string]string{"apiurl": "接口地址", "pid": "商户ID", "key": "商户密钥"} {
		ch := testChannel("https://up.example.com/")
		ch.Config[key] = ""
		_, err := p.Submit(context.Background(), payReq(ch, channel.MethodWeb, channel.DevicePC))
		var ce *channel.Error
		if !errors.As(err, &ce) || !strings.Contains(ce.Msg, want) {
			t.Errorf("缺 %s: err = %v", key, err)
		}
	}
	ch := testChannel("javascript:alert(1)")
	var ce *channel.Error
	if _, err := p.Submit(context.Background(), payReq(ch, channel.MethodJump, channel.DevicePC)); !errors.As(err, &ce) {
		t.Errorf("非法接口地址: err = %v", err)
	}
}

func notifyQuery(mutate func(m map[string]string)) url.Values {
	m := map[string]string{
		"pid": testPID, "trade_no": "U2026121100000001", "out_trade_no": "2026121110000000001", "type": "alipay",
		"name": "VIP会员", "money": "12.30", "trade_status": "TRADE_SUCCESS", "buyer": "buyer-1",
	}
	if mutate != nil {
		mutate(m)
	}
	return signed(m, testKey)
}

func TestNotify(t *testing.T) {
	p := newPlugin(http.DefaultClient)
	cases := []struct {
		name     string
		query    func() url.Values
		wantErr  string
		wantPaid bool
	}{
		{name: "支付成功", query: func() url.Values { return notifyQuery(nil) }, wantPaid: true},
		{name: "未成功状态", query: func() url.Values {
			return notifyQuery(func(m map[string]string) { m["trade_status"] = "TRADE_CLOSED" })
		}},
		{name: "金额被篡改", query: func() url.Values { q := notifyQuery(nil); q.Set("money", "0.01"); return q }, wantErr: "签名"},
		{name: "订单号被篡改", query: func() url.Values { q := notifyQuery(nil); q.Set("out_trade_no", "2026121110000000002"); return q }, wantErr: "签名"},
		{name: "状态被篡改", query: func() url.Values {
			q := notifyQuery(func(m map[string]string) { m["trade_status"] = "WAIT" })
			q.Set("trade_status", "TRADE_SUCCESS")
			return q
		}, wantErr: "签名"},
		{name: "缺少签名", query: func() url.Values { q := notifyQuery(nil); q.Del("sign"); return q }, wantErr: "签名"},
		{name: "空请求", query: func() url.Values { return url.Values{} }, wantErr: "签名"},
		{name: "别的商户（签名有效）", query: func() url.Values { return notifyQuery(func(m map[string]string) { m["pid"] = "1002" }) }, wantErr: "商户ID"},
		{name: "金额格式非法", query: func() url.Values { return notifyQuery(func(m map[string]string) { m["money"] = "1.234" }) }, wantErr: "金额"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := p.Notify(context.Background(), &channel.NotifyRequest{Channel: testChannel("https://up.example.com/"), Method: "GET", Query: tc.query()})
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || string(res.Ack.Body) != "fail" || res.Paid != nil {
					t.Fatalf("res = %+v err = %v", res, err)
				}
				return
			}
			if err != nil || string(res.Ack.Body) != "success" {
				t.Fatalf("res = %+v err = %v", res, err)
			}
			if (res.Paid != nil) != tc.wantPaid {
				t.Fatalf("paid = %+v", res.Paid)
			}
			if tc.wantPaid && (res.TradeNo != "2026121110000000001" || res.Paid.Amount != 1230 || res.Paid.APITradeNo != "U2026121100000001" || res.Paid.Buyer != "buyer-1") {
				t.Errorf("res = %+v paid = %+v", res, res.Paid)
			}
		})
	}
	t.Run("POST 表单通知", func(t *testing.T) {
		res, err := p.Notify(context.Background(), &channel.NotifyRequest{Channel: testChannel("https://up.example.com/"), Method: "POST", Form: notifyQuery(nil)})
		if err != nil || res.Paid == nil {
			t.Fatalf("res = %+v err = %v", res, err)
		}
	})
}

func TestReturn(t *testing.T) {
	p := newPlugin(http.DefaultClient)
	ch := testChannel("https://up.example.com/")
	res, err := p.Return(context.Background(), &channel.NotifyRequest{Channel: ch, Query: notifyQuery(nil)})
	if err != nil || res.Paid == nil || res.Paid.Amount != 1230 {
		t.Fatalf("res = %+v err = %v", res, err)
	}
	q := notifyQuery(nil)
	q.Set("money", "0.01")
	var ce *channel.Error
	if _, err := p.Return(context.Background(), &channel.NotifyRequest{Channel: ch, Query: q}); !errors.As(err, &ce) {
		t.Fatalf("err = %v", err)
	}
}

func TestQuery(t *testing.T) {
	cases := []struct {
		name     string
		body     string
		wantPaid bool
		wantErr  bool
	}{
		{"已支付(数字状态)", `{"code":1,"msg":"succ","trade_no":"U1","out_trade_no":"2026121110000000001","money":"12.30","status":1,"buyer":"b1","endtime":"2026-12-11 10:00:05"}`, true, false},
		{"已支付(字符串状态)", `{"code":"1","trade_no":"U1","money":"12.3","status":"1","buyer":"b1","endtime":""}`, true, false},
		{"已支付但缺少金额", `{"code":1,"trade_no":"U1","status":1,"buyer":"b1"}`, false, true},
		{"已支付但金额不符", `{"code":1,"trade_no":"U1","money":"0.01","status":1,"buyer":"b1"}`, false, true},
		{"已支付但订单号不符", `{"code":1,"trade_no":"U1","out_trade_no":"2026121110000000009","money":"12.30","status":1}`, false, true},
		{"未支付", `{"code":1,"trade_no":"U1","money":"12.30","status":0}`, false, false},
		{"订单不存在", `{"code":-1,"msg":"订单号不存在"}`, false, false},
		{"密钥错误", `{"code":-3,"msg":"商户密钥错误"}`, false, true},
		{"金额异常", `{"code":1,"trade_no":"U1","money":"abc","status":1}`, false, true},
		{"非 JSON", `<html></html>`, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			u := newUpstream(t)
			u.api = func(w http.ResponseWriter, act string, params url.Values) { io.WriteString(w, tc.body) }
			p := newPlugin(u.srv.Client())
			paid, err := p.Query(context.Background(), testChannel(u.srv.URL), testOrder())
			if (err != nil) != tc.wantErr || (paid != nil) != tc.wantPaid {
				t.Fatalf("paid = %+v err = %v", paid, err)
			}
			if tc.wantPaid && (paid.APITradeNo != "U1" || paid.Amount != 1230 || paid.Buyer != "b1") {
				t.Errorf("paid = %+v", paid)
			}
			c := u.last()
			if c.Method != http.MethodGet || c.Query.Get("act") != "order" || c.Query.Get("out_trade_no") != "2026121110000000001" {
				t.Errorf("请求不正确: %+v", c)
			}
		})
	}
}

func refundReq(ch *channel.Channel) *channel.RefundRequest {
	o := testOrder()
	o.APITradeNo = "U2026121100000001"
	return &channel.RefundRequest{Channel: ch, Order: o, RefundNo: "R2026121110000000001", Amount: 500}
}

func TestRefund(t *testing.T) {
	cases := []struct {
		name    string
		body    string
		status  int
		want    channel.RefundStatus
		wantMsg string
		unknown bool
	}{
		{name: "成功", body: `{"code":0,"msg":"退款成功"}`, want: channel.StatusSuccess, wantMsg: "退款成功"},
		{name: "失败", body: `{"code":-1,"msg":"商户余额不足"}`, want: channel.StatusFailed, wantMsg: "商户余额不足"},
		{name: "已受理仍在处理", body: `{"code":0,"msg":"退款已受理，正在处理中，退款金额¥5.00"}`, want: channel.StatusProcessing, wantMsg: "退款已受理，正在处理中，退款金额¥5.00"},
		{name: "密钥错误→失败", body: `{"code":-3,"msg":"商户密钥错误"}`, want: channel.StatusFailed, wantMsg: "商户密钥错误"},
		{name: "未开启退款→失败", body: `{"code":"-4","msg":"未开启商户后台自助退款"}`, want: channel.StatusFailed, wantMsg: "未开启商户后台自助退款"},
		{name: "没有约定的返回码→未知", body: `{"code":1,"msg":"ok"}`, unknown: true},
		{name: "没有约定的失败码→未知", body: `{"code":-99,"msg":"系统繁忙"}`, unknown: true},
		{name: "失败码但说明是超时→未知", body: `{"code":-1,"msg":"请求上游超时"}`, unknown: true},
		{name: "非 JSON→未知", body: `<html>error</html>`, unknown: true},
		{name: "缺 code→未知", body: `{"error":"x"}`, unknown: true},
		{name: "5xx→未知", body: `{"code":0}`, status: http.StatusBadGateway, unknown: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			u := newUpstream(t)
			u.api = func(w http.ResponseWriter, act string, params url.Values) {
				if tc.status != 0 {
					w.WriteHeader(tc.status)
				}
				io.WriteString(w, tc.body)
			}
			p := newPlugin(u.srv.Client())
			res, err := p.Refund(context.Background(), refundReq(testChannel(u.srv.URL)))
			if tc.unknown {
				var ce *channel.Error
				if err == nil || errors.As(err, &ce) || res != nil {
					t.Fatalf("res = %+v err = %v", res, err)
				}
				return
			}
			if err != nil || res.Status != tc.want || res.Msg != tc.wantMsg {
				t.Fatalf("res = %+v err = %v", res, err)
			}
			c := u.last()
			want := map[string]string{"trade_no": "U2026121100000001", "money": "5.00", "refund_no": "R2026121110000000001", "out_refund_no": "R2026121110000000001"}
			for k, v := range want {
				if c.Form.Get(k) != v {
					t.Errorf("%s = %q, want %q", k, c.Form.Get(k), v)
				}
			}
			if c.Method != http.MethodPost || c.Query.Get("act") != "refund" || c.Query.Get("key") != "" {
				t.Errorf("退款应为 POST 且密钥不在 URL 中: %+v", c)
			}
		})
	}
	t.Run("无上游订单号时用平台订单号", func(t *testing.T) {
		u := newUpstream(t)
		u.api = func(w http.ResponseWriter, act string, params url.Values) { io.WriteString(w, `{"code":0}`) }
		p := newPlugin(u.srv.Client())
		req := refundReq(testChannel(u.srv.URL))
		req.Order.APITradeNo = ""
		if _, err := p.Refund(context.Background(), req); err != nil {
			t.Fatal(err)
		}
		if f := u.last().Form; f.Get("out_trade_no") != "2026121110000000001" || f.Get("trade_no") != "" {
			t.Errorf("form = %v", f)
		}
	})
}

func TestTimeoutDoesNotLeakKey(t *testing.T) {
	u := newUpstream(t)
	u.delay = 300 * time.Millisecond
	client := u.srv.Client()
	client.Timeout = 30 * time.Millisecond
	p := newPlugin(client)
	// 查单接口把密钥放在 URL 里：超时错误绝不能把 URL 带出来。
	_, err := p.Query(context.Background(), testChannel(u.srv.URL), testOrder())
	var ne *chutil.NetError
	if !errors.As(err, &ne) || !ne.Timeout() {
		t.Fatalf("err = %T %v", err, err)
	}
	if strings.Contains(err.Error(), testKey) || strings.Contains(err.Error(), "api.php") {
		t.Errorf("错误信息泄露了 URL: %v", err)
	}
	// 连接被拒绝的场景同样不能泄露。
	dead := httptest.NewTLSServer(http.NotFoundHandler())
	deadURL := dead.URL
	dead.Close()
	_, err = newPlugin(http.DefaultClient).Query(context.Background(), testChannel(deadURL), testOrder())
	if err == nil || strings.Contains(err.Error(), testKey) {
		t.Errorf("err = %v", err)
	}
	if res, err := p.Refund(context.Background(), refundReq(testChannel(u.srv.URL))); res != nil || !chutil.IsUnknownOutcome(err) {
		t.Fatalf("res = %+v err = %v", res, err)
	}
}

func TestInfoAndCapabilities(t *testing.T) {
	p := New(channel.Deps{})
	info := p.Info()
	if info.Name != "epay" || strings.Join(info.PayTypes, ",") != "alipay,wxpay,qqpay,bank" || len(info.Inputs) != 3 {
		t.Fatalf("info = %+v", info)
	}
	caps := channel.CapsOf(p)
	if !caps.Query || !caps.Refund || caps.Close || caps.Transfer || caps.Complaint {
		t.Errorf("caps = %+v", caps)
	}
}

func BenchmarkSignMD5(b *testing.B) {
	params := chutil.Flatten(notifyQuery(nil))
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		signMD5(params, testKey)
	}
}

func BenchmarkNotify(b *testing.B) {
	p := newPlugin(http.DefaultClient)
	ch := testChannel("https://up.example.com/")
	q := notifyQuery(nil)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := p.Notify(context.Background(), &channel.NotifyRequest{Channel: ch, Query: q}); err != nil {
			b.Fatal(err)
		}
	}
}
