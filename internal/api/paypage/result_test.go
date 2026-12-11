package paypage_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/nodeloc/goepay/internal/api/paypage"
	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/trade"
	"github.com/nodeloc/goepay/internal/testutil"
)

// fakeTrade 只替换 Pay，其余沿用真实的交易核心：用来逐一覆盖通道可能返回的各种结果。
type fakeTrade struct {
	*trade.Service
	res *channel.PayResult
	err error
	in  trade.PayInput
}

func (f *fakeTrade) Pay(ctx context.Context, in trade.PayInput) (*model.Order, *channel.PayResult, error) {
	f.in = in
	return nil, f.res, f.err
}

func TestPayResultBranches(t *testing.T) {
	e := newEnv(t, paypage.Options{})
	ft := &fakeTrade{Service: e.a.Trade}
	e.mount(paypage.Options{Trade: ft})

	alipay := testutil.NewOrder(t, e.a.Pool, e.m.ID)
	wxpay := testutil.NewOrder(t, e.a.Pool, e.m.ID, func(o *model.Order) { o.PayTypeID = testutil.PayTypeWxpay })
	bank := testutil.NewOrder(t, e.a.Pool, e.m.ID, func(o *model.Order) { o.PayTypeID = 4 })

	const xss = `</script><script>alert(1)</script>`
	cases := []struct {
		name     string
		order    *model.Order
		res      *channel.PayResult
		err      error
		status   int
		location string
		has      []string
		hasNot   []string
		csp      string // CSP 中应包含的片段
	}{
		{name: "jump 到 https 地址", res: &channel.PayResult{Type: channel.ResultJump, URL: "https://cashier.example.com/pay?id=1&x=2"},
			status: http.StatusFound, location: "https://cashier.example.com/pay?id=1&x=2"},
		{name: "jump 到 App 协议交给页面拉起", res: &channel.PayResult{Type: channel.ResultJump, URL: "weixin://dl/business/?t=abc"},
			status: http.StatusOK, has: []string{`href="weixin://dl/business/?t=abc"`, `"page":"scheme"`, `"openUrl":"weixin://dl/business/?t=abc"`}},
		{name: "jump 到 javascript: 被拒绝", res: &channel.PayResult{Type: channel.ResultJump, URL: "javascript:alert(1)"},
			status: http.StatusBadGateway, hasNot: []string{"javascript:alert"}},
		{name: "jump 到相对地址被拒绝", res: &channel.PayResult{Type: channel.ResultJump, URL: "//evil.example.com/x"},
			status: http.StatusBadGateway, hasNot: []string{"evil.example.com"}},

		{name: "html 表单", res: &channel.PayResult{Type: channel.ResultHTML,
			HTML: `<form id="paysubmit" action="https://gateway.example.com/pay.do" method="POST"><input type="hidden" name="biz" value="a&amp;b"/><button type="submit">继续支付</button></form><script>document.getElementById("paysubmit").submit();</script>`},
			status: http.StatusOK, csp: "form-action 'self' https:;",
			has:    []string{`<form id="paysubmit" action="https://gateway.example.com/pay.do"`, `value="a&amp;b"`, "继续支付", `"page":"form"`},
			hasNot: []string{`getElementById("paysubmit")`}},
		{name: "html 里没有表单", res: &channel.PayResult{Type: channel.ResultHTML, HTML: `<script>location.href="https://evil.example.com"</script>`},
			status: http.StatusBadGateway, hasNot: []string{"evil.example.com"}},

		{name: "qrcode", res: &channel.PayResult{Type: channel.ResultQRCode, QRCode: "https://qr.example.com/bax0123456789"},
			status: http.StatusOK, csp: "form-action 'self';", has: []string{"<svg ", `"page":"qrcode"`, "支付宝"}, hasNot: []string{"qr.example.com"}},
		{name: "qrcode 内容为空", res: &channel.PayResult{Type: channel.ResultQRCode}, status: http.StatusBadGateway},

		{name: "微信 JSAPI 参数安全注入", order: wxpay, res: &channel.PayResult{Type: channel.ResultJSAPI, Data: map[string]string{
			"appId": "wx0000000000000001", "timeStamp": "1767225600", "nonceStr": "n0nce", "package": "prepay_id=wx" + xss, "signType": "RSA", "paySign": "c2ln",
		}}, status: http.StatusOK,
			has:    []string{`"page":"jsapi"`, `"kind":"wechat"`, `"appId":"wx0000000000000001"`, `</script>`, "立即支付"},
			hasNot: []string{xss}},
		{name: "支付宝 JSAPI", res: &channel.PayResult{Type: channel.ResultJSAPI, Data: "2026010122001400000000000001"},
			status: http.StatusOK, has: []string{`"kind":"alipay"`, `"tradeNO":"2026010122001400000000000001"`}},
		{name: "其它支付方式不支持 JSAPI", order: bank, res: &channel.PayResult{Type: channel.ResultJSAPI, Data: map[string]string{"a": "b"}},
			status: http.StatusUnprocessableEntity},

		{name: "urlscheme", res: &channel.PayResult{Type: channel.ResultURLScheme, URL: "alipays://platformapi/startapp?appId=20000067&url=https%3A%2F%2Fqr.example.com%2Fx"},
			status: http.StatusOK, has: []string{`href="alipays://platformapi/startapp?appId=20000067&amp;url=https%3A%2F%2Fqr.example.com%2Fx"`, "我已完成支付"}},
		{name: "urlscheme 协议不在白名单", res: &channel.PayResult{Type: channel.ResultURLScheme, URL: "javascript:alert(document.cookie)"},
			status: http.StatusBadGateway, hasNot: []string{"document.cookie"}},
		{name: "urlscheme 是 data:", res: &channel.PayResult{Type: channel.ResultURLScheme, URL: "data:text/html,<script>alert(1)</script>"},
			status: http.StatusBadGateway, hasNot: []string{"data:text/html"}},

		{name: "app", res: &channel.PayResult{Type: channel.ResultApp, Data: map[string]string{"orderString": "secret-order-string"}},
			status: http.StatusOK, has: []string{"请在 APP 内完成支付"}, hasNot: []string{"secret-order-string"}},
		{name: "scan", res: &channel.PayResult{Type: channel.ResultScan}, status: http.StatusFound, location: "RESULT"},
		{name: "未知类型", res: &channel.PayResult{Type: "hologram"}, status: http.StatusBadGateway},
		{name: "空结果", status: http.StatusInternalServerError},

		{name: "环境不支持", err: channel.ErrNotSupported, status: http.StatusUnprocessableEntity, has: []string{"当前环境不支持该支付方式"}},
		{name: "电脑上被要求 openid", err: channel.ErrNeedOpenID, status: http.StatusUnprocessableEntity, has: []string{"请在微信内打开"}},
		{name: "业务错误原样提示", err: model.BadRequest(`单笔金额超过限额 <b>`), status: http.StatusBadRequest,
			has: []string{"单笔金额超过限额 &lt;b&gt;"}, hasNot: []string{"限额 <b>"}},
		{name: "通道错误", err: channel.NewError("UP001", "上游系统繁忙"), status: http.StatusUnprocessableEntity, has: []string{"无法发起支付", "上游系统繁忙"}, hasNot: []string{"UP001"}},
		{name: "内部错误不外泄", err: errors.New("pgx: connect to postgres://goepay:hunter2@db.internal:5432 failed"),
			status: http.StatusInternalServerError, hasNot: []string{"hunter2", "db.internal", "pgx"}},
		{name: "并发下已支付", err: model.ErrOrderPaid, status: http.StatusFound, location: "RESULT"},
		{name: "并发下已关闭", err: model.ErrOrderClosed, status: http.StatusGone},
		{name: "并发下已超时", err: model.ErrOrderExpired, status: http.StatusGone},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			o := c.order
			if o == nil {
				o = alipay
			}
			ft.res, ft.err = c.res, c.err
			rec := e.get(e.path(trade.PageSubmit, o.TradeNo))
			wantStatus(t, rec, c.status)
			if ft.in.TradeNo != o.TradeNo || ft.in.Method != channel.MethodWeb || ft.in.Device != channel.DevicePC || ft.in.PayType != "" {
				t.Errorf("传给 trade.Pay 的参数不正确：%+v", ft.in)
			}
			if c.location != "" {
				want := c.location
				if want == "RESULT" {
					want = e.path(trade.PageResult, o.TradeNo)
				}
				if got := rec.Header().Get("Location"); got != want {
					t.Errorf("Location = %q，期望 %q", got, want)
				}
			}
			if rec.Code != http.StatusFound {
				csp := wantStrictCSP(t, rec)
				if c.csp != "" && !strings.Contains(csp, c.csp) {
					t.Errorf("CSP 应包含 %q：%s", c.csp, csp)
				}
				if c.csp == "" && !strings.Contains(csp, "form-action 'self';") {
					t.Errorf("除表单页外不应放宽 form-action：%s", csp)
				}
			}
			wantContains(t, rec, c.has...)
			wantNotContains(t, rec, c.hasNot...)
			// 任何页面都不应出现商户与通道的内部信息
			wantNotContains(t, rec, testutil.TestAPIKey, mockSecret, o.NotifyURL)
		})
	}
}

// 设备判定结果要传给交易核心。
func TestSubmitPassesDevice(t *testing.T) {
	e := newEnv(t, paypage.Options{})
	ft := &fakeTrade{Service: e.a.Trade, res: &channel.PayResult{Type: channel.ResultQRCode, QRCode: "https://qr.example.com/x"}}
	e.mount(paypage.Options{Trade: ft})
	o := testutil.NewOrder(t, e.a.Pool, e.m.ID)
	for ua, want := range map[string]channel.Device{
		uaPC: channel.DevicePC, uaMobile: channel.DeviceMobile, uaWechat: channel.DeviceWechat, uaAlipay: channel.DeviceAlipay,
	} {
		wantStatus(t, e.get(e.path(trade.PageSubmit, o.TradeNo), withUA(ua)), http.StatusOK)
		if ft.in.Device != want {
			t.Errorf("UA %q：传给 trade.Pay 的设备 = %q，期望 %q", ua[:40], ft.in.Device, want)
		}
		if ft.in.SubOpenID != "" {
			t.Error("没有授权过时不应带 openid")
		}
	}
}

// 发起支付按 IP 限速（每次进入都会请求上游）。
func TestSubmitRateLimit(t *testing.T) {
	e := newEnv(t, paypage.Options{})
	ft := &fakeTrade{Service: e.a.Trade, res: &channel.PayResult{Type: channel.ResultQRCode, QRCode: "https://qr.example.com/x"}}
	e.mount(paypage.Options{Trade: ft})
	o := testutil.NewOrder(t, e.a.Pool, e.m.ID)
	limited := false
	for i := 0; i < 60; i++ {
		rec := e.get(e.path(trade.PageSubmit, o.TradeNo))
		if rec.Code == http.StatusTooManyRequests {
			limited = true
			wantContains(t, rec, "操作过于频繁")
			if i < 20 {
				t.Fatalf("第 %d 次就被限速，阈值过低", i+1)
			}
			break
		}
		wantStatus(t, rec, http.StatusOK)
	}
	if !limited {
		t.Fatal("连续 60 次发起支付应触发限速")
	}
}

// 回归（安全审查 D7）：限速按来源计——IPv6 按 /64 聚合。修复前按完整地址计数，
// 同一 /64 里每次换一个地址就永远不会被限速。
func TestSubmitRateLimitIPv6Prefix(t *testing.T) {
	e := newEnv(t, paypage.Options{})
	ft := &fakeTrade{Service: e.a.Trade, res: &channel.PayResult{Type: channel.ResultQRCode, QRCode: "https://qr.example.com/x"}}
	e.mount(paypage.Options{Trade: ft})
	o := testutil.NewOrder(t, e.a.Pool, e.m.ID)
	from := func(addr string) reqOpt { return func(r *http.Request) { r.RemoteAddr = "[" + addr + "]:40000" } }
	limited := false
	for i := 0; i < 60; i++ {
		rec := e.get(e.path(trade.PageSubmit, o.TradeNo), from(fmt.Sprintf("2001:db8:1:2::%x", i+1)))
		if rec.Code == http.StatusTooManyRequests {
			limited = true
			break
		}
		wantStatus(t, rec, http.StatusOK)
	}
	if !limited {
		t.Fatal("同一 /64 内轮换地址连续发起支付应触发限速")
	}
	// 另一个 /64 不受影响
	wantStatus(t, e.get(e.path(trade.PageSubmit, o.TradeNo), from("2001:db8:1:3::1")), http.StatusOK)
}
