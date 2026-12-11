package paypal

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/nodeloc/goepay/internal/channel"
)

// 外币收款：下单报告报价、扣款结果回报外币实收、部分退款使用网关按下单时报价折算的金额。

func TestSubmitReportsFXQuote(t *testing.T) {
	s := newPPServer(t)
	s.reply("POST /v2/checkout/orders", http.StatusCreated, createdResp("payer-action"))
	p, _ := newPlugin(s.srv.Client())
	res, err := p.Submit(context.Background(), &channel.PayRequest{
		Channel: testChannel(s.srv.URL, "exchange_rate", "7.2"), Order: testOrder(), Method: channel.MethodWeb,
		ReturnURL: "https://pay.example.com/pay/return/" + testTradeNo,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.FX == nil || *res.FX != (channel.FX{Currency: "usd", Minor: 171, Rate: "7.2"}) {
		t.Fatalf("FX = %+v", res.FX)
	}
}

func TestCaptureReportsForeignAmount(t *testing.T) {
	c, err := loadConfig(testChannel("", "exchange_rate", "7.2"))
	if err != nil {
		t.Fatal(err)
	}
	var cp captureJSON
	if err := json.Unmarshal([]byte(captureBody(testCaptureID, "COMPLETED", "1.71", "USD", testTradeNo)), &cp); err != nil {
		t.Fatal(err)
	}
	pay, err := c.paidFromCapture(&cp, "")
	if err != nil {
		t.Fatal(err)
	}
	if pay.info.Amount != 0 || pay.info.Currency != "usd" || pay.info.ForeignAmount != 171 {
		t.Fatalf("paid = %+v", pay.info)
	}
}

func TestRefundUsesOrderTimeFX(t *testing.T) {
	s := newPPServer(t)
	s.reply(refundPath, http.StatusCreated, refundBody("COMPLETED"))
	p, _ := newPlugin(s.srv.Client())

	// 下单时汇率 7.2（实收 1.71 美元），之后后台把汇率改成了 6.5：退款以网关折算好的外币金额为准。
	req := refundReq(testChannel(s.srv.URL, "exchange_rate", "6.5"))
	req.Order.FX = &channel.FX{Currency: "usd", Minor: 171, Rate: "7.2"}
	req.ForeignAmount = 70
	if _, err := p.Refund(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	var body struct {
		Amount amountJSON `json:"amount"`
	}
	if err := json.Unmarshal(s.last().Body, &body); err != nil {
		t.Fatal(err)
	}
	if body.Amount.Value != "0.70" || body.Amount.CurrencyCode != "USD" {
		t.Fatalf("amount = %+v, want 0.70 USD（而不是按当前汇率换算的 0.77）", body.Amount)
	}

	// 下单后通道收款货币被改：拒绝自动退款
	req = refundReq(testChannel(s.srv.URL, "currency", "EUR"))
	req.Order.FX = &channel.FX{Currency: "usd", Minor: 171}
	req.ForeignAmount = 70
	var ce *channel.Error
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
