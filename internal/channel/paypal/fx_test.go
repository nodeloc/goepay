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

// 订单已有下单时的报价：再次下单沿用它（请求金额与回报的报价都不变），不按通道当前的汇率重算。
// PayPal 以 PayPal-Request-Id 幂等，重复提交拿回的是原金额的订单；报价若被重算，就会与实际扣款金额对不上。
func TestSubmitReusesStoredFXQuote(t *testing.T) {
	s := newPPServer(t)
	s.reply("POST /v2/checkout/orders", http.StatusCreated, createdResp("payer-action"))
	p, _ := newPlugin(s.srv.Client())
	submit := func(ch *channel.Channel, fx *channel.FX) (*channel.PayResult, error) {
		o := testOrder()
		o.FX = fx
		return p.Submit(context.Background(), &channel.PayRequest{
			Channel: ch, Order: o, Method: channel.MethodWeb,
			ReturnURL: "https://pay.example.com/pay/return/" + testTradeNo,
		})
	}
	sentAmount := func() amountJSON {
		t.Helper()
		var body struct {
			PurchaseUnits []struct {
				Amount amountJSON `json:"amount"`
			} `json:"purchase_units"`
		}
		if err := json.Unmarshal(s.last().Body, &body); err != nil || len(body.PurchaseUnits) != 1 {
			t.Fatalf("请求体不符：%s", s.last().Body)
		}
		return body.PurchaseUnits[0].Amount
	}

	// 首次下单：汇率 7.2，报价 1.71 美元。
	first, err := submit(testChannel(s.srv.URL, "exchange_rate", "7.2"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := sentAmount(); got.Value != "1.71" || got.CurrencyCode != "USD" {
		t.Fatalf("首次下单金额 = %+v", got)
	}

	// 后台把汇率改成 6.5 后买家再次打开收银台：仍按 1.71 美元下单，回报的报价不变。
	again, err := submit(testChannel(s.srv.URL, "exchange_rate", "6.5"), first.FX)
	if err != nil {
		t.Fatal(err)
	}
	if got := sentAmount(); got.Value != "1.71" || got.CurrencyCode != "USD" {
		t.Fatalf("再次下单金额 = %+v，want 沿用首次的 1.71 USD（而不是按当前汇率换算的 1.89）", got)
	}
	if again.FX == nil || *again.FX != *first.FX {
		t.Fatalf("再次下单的报价 = %+v，want %+v", again.FX, first.FX)
	}

	// 没有报价的订单按当前汇率换算。
	fresh, err := submit(testChannel(s.srv.URL, "exchange_rate", "6.5"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := sentAmount(); got.Value != "1.89" || fresh.FX == nil || fresh.FX.Minor != 189 || fresh.FX.Rate != "6.5" {
		t.Fatalf("新订单金额 = %+v 报价 = %+v", got, fresh.FX)
	}

	// 下单后通道收款货币被改：原来的 PayPal 订单是旧货币的，拒绝再次下单。
	var ce *channel.Error
	if _, err := submit(testChannel(s.srv.URL, "currency", "EUR"), first.FX); !errors.As(err, &ce) {
		t.Fatalf("货币不一致应拒绝：%v", err)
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
