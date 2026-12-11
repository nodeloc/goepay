package wxpayn

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

// 支付结果必须带人民币金额：网关按金额核对订单（Info.ReportsAmount），
// 缺金额、金额为 0 或标价币种（amount.currency）不是人民币时，一律不能当作支付成功。

func TestReportsAmountDeclared(t *testing.T) {
	if !newPlugin(http.DefaultClient).Info().ReportsAmount {
		t.Fatal("wxpayn 的支付结果总是带金额，应声明 ReportsAmount")
	}
}

func amountCases() []struct {
	name   string
	amount any // nil 表示去掉 amount
	wantOK bool
} {
	return []struct {
		name   string
		amount any
		wantOK bool
	}{
		{"正常", map[string]any{"total": 1230, "payer_total": 1230, "currency": "CNY", "payer_currency": "CNY"}, true},
		{"买家以外币支付、标价仍是人民币", map[string]any{"total": 1230, "payer_total": 171, "currency": "CNY", "payer_currency": "USD"}, true},
		{"未给标价币种（按人民币）", map[string]any{"total": 1230}, true},
		{"缺金额", nil, false},
		{"金额为 0", map[string]any{"total": 0, "currency": "CNY"}, false},
		{"金额对象为空", map[string]any{}, false},
		{"标价币种不是人民币", map[string]any{"total": 1230, "currency": "USD"}, false},
	}
}

func withAmount(amount any) map[string]any {
	m := paidTransaction()
	if amount == nil {
		delete(m, "amount")
	} else {
		m["amount"] = amount
	}
	return m
}

func TestNotifyRequiresCNYAmount(t *testing.T) {
	p := newPlugin(http.DefaultClient)
	for _, tc := range amountCases() {
		t.Run(tc.name, func(t *testing.T) {
			ch := pubKeyChannel(t, "https://wxpay.example.com")
			req := signedNotify(t, ch, withAmount(tc.amount), notifyOpt{key: pubModeKey, serial: testPubKeyID})
			res, err := p.Notify(context.Background(), req)
			if tc.wantOK {
				if err != nil || res.Paid == nil || res.Paid.Amount != 1230 {
					t.Fatalf("res = %+v err = %v", res, err)
				}
				return
			}
			if err == nil || !(strings.Contains(err.Error(), "金额") || strings.Contains(err.Error(), "币种")) {
				t.Fatalf("err = %v，want 金额 / 币种错误", err)
			}
			if res == nil || res.Paid != nil || !strings.Contains(string(res.Ack.Body), `"FAIL"`) {
				t.Fatalf("不能当作支付成功：%+v", res)
			}
		})
	}
}

func TestQueryRequiresCNYAmount(t *testing.T) {
	for _, tc := range amountCases() {
		t.Run(tc.name, func(t *testing.T) {
			s := newPubKeyServer(t)
			s.on("GET /v3/pay/transactions/out-trade-no/2026121110000000001", func(wxCall) (int, any) { return 200, withAmount(tc.amount) })
			p := newPlugin(s.srv.Client())
			paid, err := p.Query(context.Background(), pubKeyChannel(t, s.srv.URL), testOrder())
			if tc.wantOK {
				if err != nil || paid == nil || paid.Amount != 1230 {
					t.Fatalf("paid = %+v err = %v", paid, err)
				}
				return
			}
			if err == nil || paid != nil {
				t.Fatalf("无法核对的结果不能当作已支付：paid = %+v err = %v", paid, err)
			}
		})
	}
}
