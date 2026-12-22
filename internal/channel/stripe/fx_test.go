package stripe

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/nodeloc/goepay/internal/channel"
)

// 外币收款：下单报告报价、通知 / 查单回报外币实收、部分退款使用网关按下单时报价折算的金额。

func TestSubmitReportsFXQuote(t *testing.T) {
	f := newFakeStripe(t)
	f.reply("POST /v1/checkout/sessions", 200,
		sessionJSON("cs_test_fx", "open", "unpaid", 171, "usd", `"url":"https://checkout.example.com/c/pay/cs_test_fx"`))
	p := newPlugin(f.srv.Client())
	res, err := p.Submit(context.Background(), payRequest(testChannel(f.srv.URL, "bank", "currency", "USD", "exchange_rate", "7.2")))
	if err != nil {
		t.Fatal(err)
	}
	// 12.30 ÷ 7.2 = 1.708… → 171 美分
	if res.FX == nil || *res.FX != (channel.FX{Currency: "usd", Minor: 171, Rate: "7.2"}) {
		t.Fatalf("FX = %+v", res.FX)
	}
}

// 网关先取报价并保存，再提交：提交的金额必须与保存的报价一致，不受其间汇率调整的影响。
func TestSubmitUsesStoredQuote(t *testing.T) {
	f := newFakeStripe(t)
	f.reply("POST /v1/checkout/sessions", 200,
		sessionJSON("cs_test_fx", "open", "unpaid", 171, "usd", `"url":"https://checkout.example.com/c/pay/cs_test_fx"`))
	p := newPlugin(f.srv.Client())
	req := payRequest(testChannel(f.srv.URL, "bank", "currency", "USD", "exchange_rate", "7.2"))
	fx, err := p.Quote(req.Channel, req.Order)
	if err != nil || *fx != (channel.FX{Currency: "usd", Minor: 171, Rate: "7.2"}) {
		t.Fatalf("Quote = %+v %v", fx, err)
	}
	req.Order.FX = fx
	req.Channel.Config["exchange_rate"] = "6.5"
	res, err := p.Submit(context.Background(), req)
	if err != nil || *res.FX != *fx {
		t.Fatalf("res = %+v err = %v", res, err)
	}
	if got := f.last().Form.Get("line_items[0][price_data][unit_amount]"); got != "171" {
		t.Fatalf("unit_amount = %s", got)
	}
}

func TestNotifyReportsForeignAmount(t *testing.T) {
	p := newPlugin(http.DefaultClient)
	body := eventJSON("checkout.session.completed", sessionJSON("cs_test_1", "complete", "paid", 171, "usd", `"payment_intent":"pi_test_9"`))
	res, err := p.Notify(context.Background(), notifyRequest(testChannel("", "stripe", "currency", "usd", "exchange_rate", "7.2"), body))
	if err != nil || res.Paid == nil {
		t.Fatalf("res = %+v err = %v", res, err)
	}
	if res.Paid.Amount != 0 || res.Paid.Currency != "usd" || res.Paid.ForeignAmount != 171 {
		t.Fatalf("paid = %+v", res.Paid)
	}
}

func TestQueryReportsForeignAmount(t *testing.T) {
	f := newFakeStripe(t)
	f.reply("GET /v1/payment_intents/pi_test_9", 200,
		`{"id":"pi_test_9","status":"succeeded","amount":171,"amount_received":171,"currency":"usd","metadata":{"trade_no":"`+testTradeNo+`"}}`)
	p := newPlugin(f.srv.Client())
	o := testOrder()
	o.APITradeNo = "pi_test_9"
	paid, err := p.Query(context.Background(), testChannel(f.srv.URL, "stripe", "currency", "usd", "exchange_rate", "7.2"), o)
	if err != nil || paid == nil || paid.Currency != "usd" || paid.ForeignAmount != 171 || paid.Amount != 0 {
		t.Fatalf("paid = %+v err = %v", paid, err)
	}
}

func TestRefundUsesOrderTimeFX(t *testing.T) {
	f := newFakeStripe(t)
	f.reply("POST /v1/refunds", 200, refundJSON("re_test_1", "succeeded", "R2026121110000000001", ""))
	p := newPlugin(f.srv.Client())

	// 下单时汇率 7.2（实收 171 美分），之后后台把汇率改成了 6.5：部分退款以网关折算好的外币金额为准。
	ch := testChannel(f.srv.URL, "alipay", "currency", "usd", "exchange_rate", "6.5")
	req := refundReq(ch)
	req.Order.FX = &channel.FX{Currency: "usd", Minor: 171, Rate: "7.2"}
	req.ForeignAmount = 70
	if _, err := p.Refund(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if got := f.last().Form.Get("amount"); got != "70" {
		t.Fatalf("amount = %s, want 70（而不是按当前汇率换算的 77）", got)
	}

	// 超过实收的外币金额：请求不发出
	n := len(f.paths())
	req.ForeignAmount = 172
	_, err := p.Refund(context.Background(), req)
	var ce *channel.Error
	if !errors.As(err, &ce) || len(f.paths()) != n {
		t.Fatalf("err = %v", err)
	}

	// 下单后通道结算货币被改：拒绝自动退款
	req = refundReq(testChannel(f.srv.URL, "alipay", "currency", "eur", "exchange_rate", "7.8"))
	req.Order.FX = &channel.FX{Currency: "usd", Minor: 171}
	req.ForeignAmount = 70
	if _, err := p.Refund(context.Background(), req); !errors.As(err, &ce) {
		t.Fatalf("货币不一致应拒绝：%v", err)
	}
}

func TestInfoDeclaresAmountAndWebhook(t *testing.T) {
	info := New(channel.Deps{}).Info()
	if !info.ReportsAmount || !info.WebhookByChannel {
		t.Fatalf("info = %+v", info)
	}
}

// 按通道的 Webhook 入口不带订单号：插件必须从事件里取出订单号；与订单无关的事件只应答。
func TestNotifyWithoutPathTradeNo(t *testing.T) {
	p := newPlugin(http.DefaultClient)
	ch := testChannel("", "stripe")
	body := eventJSON("checkout.session.completed", sessionJSON("cs_test_1", "complete", "paid", 1230, "cny", `"payment_intent":"pi_test_9"`))
	res, err := p.Notify(context.Background(), notifyRequest(ch, body)) // TradeNo 为空
	if err != nil || res.TradeNo != testTradeNo || res.Paid == nil {
		t.Fatalf("res = %+v err = %v", res, err)
	}
	other := `{"id":"evt_2","object":"event","type":"customer.created","created":1,"data":{"object":{"id":"cus_1"}}}`
	res, err = p.Notify(context.Background(), notifyRequest(ch, other))
	if err != nil || res.TradeNo != "" || res.Paid != nil || res.Ack.Status != http.StatusOK {
		t.Fatalf("res = %+v err = %v", res, err)
	}
}
