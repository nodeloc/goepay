package alipay

import (
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/nodeloc/goepay/internal/channel"
)

// 服务商模式（第三方应用代商户调用）：配置了 app_auth_token 时，每个请求的公共参数里都带上它且参与签名。
const testAuthToken = "202612BBexampleAuthToken0000000000000001"

func TestAppAuthTokenOnEveryRequest(t *testing.T) {
	g := newGateway(t)
	g.on("alipay.trade.query", func(gwCall) string {
		return `{"code":"10000","msg":"Success","trade_status":"WAIT_BUYER_PAY"}`
	})
	g.on("alipay.trade.close", func(gwCall) string { return `{"code":"10000","msg":"Success"}` })
	g.on("alipay.trade.refund", func(gwCall) string {
		return `{"code":"10000","msg":"Success","trade_no":"T1","out_trade_no":"2026121110000000001","refund_fee":"5.00","fund_change":"Y"}`
	})
	g.on("alipay.trade.precreate", func(gwCall) string {
		return `{"code":"10000","msg":"Success","out_trade_no":"2026121110000000001","qr_code":"https://qr.alipay.example.com/x"}`
	})
	p := newPlugin(g.srv.Client())
	ctx := context.Background()

	ch := keyChannel(g.srv.URL, "3")
	ch.Config["app_auth_token"] = testAuthToken
	if _, err := p.Submit(ctx, &channel.PayRequest{Channel: ch, Order: testOrder(), Method: channel.MethodWeb,
		Device: channel.DevicePC, NotifyURL: "https://pay.example.com/n"}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Query(ctx, ch, testOrder()); err != nil {
		t.Fatal(err)
	}
	if err := p.Close(ctx, ch, testOrder()); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Refund(ctx, &channel.RefundRequest{Channel: ch, Order: testOrder(), RefundNo: "R1", Amount: 500}); err != nil {
		t.Fatal(err)
	}
	g.mu.Lock()
	calls := append([]gwCall(nil), g.calls...)
	g.mu.Unlock()
	if len(calls) != 4 {
		t.Fatalf("calls = %v", g.methods())
	}
	for _, c := range calls {
		// 网关已独立验证了签名：app_auth_token 在签名覆盖范围内。
		if c.Form.Get("app_auth_token") != testAuthToken || c.Form.Get("app_id") != "2021000000000001" {
			t.Errorf("%s: app_auth_token = %q", c.Method, c.Form.Get("app_auth_token"))
		}
	}

	// 没有配置时不带该参数（请求与原来一致）。
	if _, err := p.Query(ctx, keyChannel(g.srv.URL), testOrder()); err != nil {
		t.Fatal(err)
	}
	if _, ok := g.last().Form["app_auth_token"]; ok {
		t.Error("未配置时不应带 app_auth_token")
	}
}

// 不经过网关的下单（APP 订单串、电脑网站支付表单）同样带上授权令牌，并且在签名范围内。
func TestAppAuthTokenInClientParams(t *testing.T) {
	g := newGateway(t)
	p := newPlugin(g.srv.Client())
	ch := keyChannel(g.srv.URL, "6", "1")
	ch.Config["app_auth_token"] = testAuthToken

	res, err := p.Submit(context.Background(), &channel.PayRequest{Channel: ch, Order: testOrder(), Method: channel.MethodApp,
		NotifyURL: "https://pay.example.com/n"})
	if err != nil {
		t.Fatal(err)
	}
	q, err := url.ParseQuery(res.Data.(string))
	if err != nil {
		t.Fatal(err)
	}
	if q.Get("app_auth_token") != testAuthToken {
		t.Errorf("APP 订单串缺少 app_auth_token: %v", q)
	}
	if err := rsa2Verify(&appKey.PublicKey, []byte(signContent(q)), q.Get("sign")); err != nil {
		t.Errorf("订单串签名无效: %v", err)
	}

	res, err = p.Submit(context.Background(), &channel.PayRequest{Channel: ch, Order: testOrder(), Method: channel.MethodWeb,
		Device: channel.DevicePC, NotifyURL: "https://pay.example.com/n"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Type != channel.ResultHTML || !strings.Contains(res.HTML, `name="app_auth_token" value="`+testAuthToken+`"`) {
		t.Errorf("电脑网站支付表单缺少 app_auth_token: %+v", res)
	}
	if len(g.methods()) != 0 {
		t.Error("不应请求上游")
	}
}

// 通知校验规则不变：第三方应用代调用时通知里的 app_id 仍是第三方应用的 APPID。
func TestAppAuthTokenNotify(t *testing.T) {
	ch := keyChannel("https://openapi.example.com/gateway.do")
	ch.Config["app_auth_token"] = testAuthToken
	form := signedNotify(map[string]string{
		"app_id": "2021000000000001", "auth_app_id": "2021000000000777", "out_trade_no": "2026121110000000001",
		"trade_no": "T1", "trade_status": "TRADE_SUCCESS", "total_amount": "12.30",
	})
	res, err := newPlugin(nil).Notify(context.Background(), &channel.NotifyRequest{Channel: ch, Form: form})
	if err != nil || res.Paid == nil || res.Paid.Amount != 1230 {
		t.Fatalf("res = %+v err = %v", res, err)
	}
}

func TestAppAuthTokenInput(t *testing.T) {
	for _, in := range New(channel.Deps{}).Info().Inputs {
		if in.Key == "app_auth_token" {
			if !in.Sub || !in.Secret || in.Required {
				t.Errorf("app_auth_token = %+v", in)
			}
			return
		}
	}
	t.Error("缺少 app_auth_token 参数")
}
