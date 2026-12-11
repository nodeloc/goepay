package epay

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/nodeloc/goepay/internal/channel"
)

// 回归（安全审查 H1）：V1 待签名串不转义 & 与 =。攻击者把订单 A 的 name 设成
// "foo&out_trade_no=<B>&..."，拿到上游对 A 的真实签名后重新切分参数，就能伪造 B 的支付成功通知。
func TestNotifyRejectsResplitSignature(t *testing.T) {
	victim := "2026121100000000002"
	injected := "foo&out_trade_no=" + victim + "&pid=" + testPID + "&trade_no=X1&trade_status=TRADE_SUCCESS&type=x"
	genuine := map[string]string{
		"pid": testPID, "trade_no": "UP123", "out_trade_no": "2026121100000000001", "type": "alipay",
		"name": injected, "money": "10.00", "trade_status": "TRADE_SUCCESS",
	}
	sig := signMD5(genuine, testKey)

	forged := url.Values{}
	forged.Set("money", "10.00")
	forged.Set("name", "foo")
	forged.Set("out_trade_no", victim)
	forged.Set("pid", testPID)
	forged.Set("trade_no", "X1")
	forged.Set("trade_status", "TRADE_SUCCESS")
	forged.Set("type", "x&out_trade_no=2026121100000000001&pid="+testPID+"&trade_no=UP123&trade_status=TRADE_SUCCESS&type=alipay")
	forged.Set("sign", sig)
	forged.Set("sign_type", "MD5")
	// 前提确认：不做字符检查时，这个签名确实能通过 MD5 校验。
	if !verifyMD5(map[string]string{
		"money": "10.00", "name": "foo", "out_trade_no": victim, "pid": testPID, "trade_no": "X1",
		"trade_status": "TRADE_SUCCESS", "type": forged.Get("type"), "sign": sig,
	}, testKey) {
		t.Fatal("复现前提不成立：重新切分后的签名应当能通过纯 MD5 校验")
	}

	p := newPlugin(http.DefaultClient)
	ch := testChannel("https://up.example.com/")
	for _, method := range []string{"GET", "POST"} {
		req := &channel.NotifyRequest{Channel: ch, Method: method, TradeNo: victim}
		if method == "GET" {
			req.Query = forged
		} else {
			req.Form = forged
		}
		res, err := p.Notify(context.Background(), req)
		if err == nil || res.Paid != nil || string(res.Ack.Body) != "fail" {
			t.Fatalf("%s 伪造通知被接受：res = %+v err = %v", method, res, err)
		}
		if _, err := p.Return(context.Background(), req); err == nil {
			t.Fatalf("%s 伪造同步跳转被接受", method)
		}
	}
	// 键里带 & / = 同样拒绝。
	q := notifyQuery(nil)
	q.Set("a=b", "1")
	if _, err := p.Notify(context.Background(), &channel.NotifyRequest{Channel: ch, Query: q}); err == nil {
		t.Fatal("键含 = 的通知应被拒绝")
	}
}

// 回归（安全审查 H1）：发给上游的 name 剔除 & 与 =，平台自己的订单数据不变。
func TestSubmitSanitizesName(t *testing.T) {
	p := newPlugin(http.DefaultClient)
	req := payReq(testChannel("https://up.example.com/"), channel.MethodJump, channel.DevicePC)
	req.Order.Name = "foo&out_trade_no=1&trade_status=TRADE_SUCCESS"
	res, err := p.Submit(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(res.URL)
	if err != nil {
		t.Fatal(err)
	}
	name := u.Query().Get("name")
	if strings.ContainsAny(name, "&=") || name != "foo out_trade_no 1 trade_status TRADE_SUCCESS" {
		t.Fatalf("name = %q", name)
	}
	if req.Order.Name != "foo&out_trade_no=1&trade_status=TRADE_SUCCESS" {
		t.Errorf("不应修改订单本身的 name：%q", req.Order.Name)
	}
	// 全部是非法字符时退回订单号。
	req.Order.Name = "&=&"
	res, _ = p.Submit(context.Background(), req)
	u, _ = url.Parse(res.URL)
	if got := u.Query().Get("name"); got != req.Order.TradeNo {
		t.Errorf("name = %q", got)
	}
}

// 回归（安全审查 H1 / L5）：生产环境要求上游地址为 https；非生产环境（AllowInsecureHTTP）放行 http。
func TestAPIURLRequiresHTTPS(t *testing.T) {
	ch := testChannel("http://up.example.com/")
	strict := newPlugin(http.DefaultClient)
	var ce *channel.Error
	if _, err := strict.Submit(context.Background(), payReq(ch, channel.MethodJump, channel.DevicePC)); !errors.As(err, &ce) || !strings.Contains(ce.Msg, "https") {
		t.Fatalf("http 下单: err = %v", err)
	}
	if _, err := strict.Query(context.Background(), ch, testOrder()); !errors.As(err, &ce) {
		t.Fatalf("http 查单: err = %v", err)
	}
	if res, err := strict.Notify(context.Background(), &channel.NotifyRequest{Channel: ch, Query: notifyQuery(nil)}); err == nil || res.Paid != nil {
		t.Fatalf("http 通道的通知: res = %+v err = %v", res, err)
	}
	loose := New(channel.Deps{HTTP: http.DefaultClient, AllowInsecureHTTP: true})
	if _, err := loose.Submit(context.Background(), payReq(ch, channel.MethodJump, channel.DevicePC)); err != nil {
		t.Fatalf("AllowInsecureHTTP 时应放行 http: %v", err)
	}
}
