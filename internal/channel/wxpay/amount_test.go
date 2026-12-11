package wxpay

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/nodeloc/goepay/internal/channel"
)

// 支付结果必须带人民币金额：网关按金额核对订单（Info.ReportsAmount），
// 缺金额、金额为 0、标价币种不是人民币，或应答里的订单号不是所查的订单时，一律不能当作支付成功。

func TestReportsAmountDeclared(t *testing.T) {
	if !newPlugin(http.DefaultClient).Info().ReportsAmount {
		t.Fatal("wxpay 的支付结果总是带金额，应声明 ReportsAmount")
	}
}

func TestNotifyRequiresCNYAmount(t *testing.T) {
	p := newPlugin(http.DefaultClient)
	with := func(k, v string) map[string]string {
		f := notifyFields()
		if v == "" {
			delete(f, k)
		} else {
			f[k] = v
		}
		return f
	}
	cases := []struct {
		name    string
		fields  map[string]string
		wantErr string
	}{
		{"缺金额", with("total_fee", ""), "金额"},
		{"金额为 0", with("total_fee", "0"), "金额"},
		{"金额为负", with("total_fee", "-1230"), "金额"},
		{"标价币种不是人民币", with("fee_type", "USD"), "币种"},
		{"标价币种为人民币", with("fee_type", "CNY"), ""},
		{"买家以外币支付、标价仍是人民币", with("cash_fee_type", "USD"), ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := p.Notify(context.Background(), &channel.NotifyRequest{
				Channel: testChannel(""), Method: "POST", Body: signedNotify(tc.fields, "MD5")})
			if tc.wantErr == "" {
				if err != nil || res.Paid == nil || res.Paid.Amount != 1230 {
					t.Fatalf("res = %+v err = %v", res, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v，want 含 %q", err, tc.wantErr)
			}
			if res == nil || res.Paid != nil {
				t.Fatalf("不能当作支付成功：%+v", res)
			}
		})
	}
}

func TestQueryRequiresCNYAmount(t *testing.T) {
	paid := func(kv ...string) map[string]string {
		m := map[string]string{"trade_state": "SUCCESS", "transaction_id": "T1", "openid": "o1", "total_fee": "1230",
			"out_trade_no": "2026121110000000001", "time_end": "20261211100005"}
		for i := 0; i+1 < len(kv); i += 2 {
			if kv[i+1] == "" {
				delete(m, kv[i])
			} else {
				m[kv[i]] = kv[i+1]
			}
		}
		return m
	}
	cases := []struct {
		name   string
		resp   map[string]string
		wantOK bool
	}{
		{"正常", paid(), true},
		{"标价币种为人民币", paid("fee_type", "CNY"), true},
		{"缺金额", paid("total_fee", ""), false},
		{"金额为 0", paid("total_fee", "0"), false},
		{"标价币种不是人民币", paid("fee_type", "USD"), false},
		{"应答是别的订单", paid("out_trade_no", "2026121110000000002"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newWxServer(t)
			s.on("/pay/orderquery", func(map[string]string) map[string]string { return tc.resp })
			p := newPlugin(s.srv.Client())
			got, err := p.Query(context.Background(), testChannel(s.srv.URL), testOrder())
			if tc.wantOK {
				if err != nil || got == nil || got.Amount != 1230 {
					t.Fatalf("paid = %+v err = %v", got, err)
				}
				return
			}
			if err == nil || got != nil {
				t.Fatalf("无法核对的结果不能当作已支付：paid = %+v err = %v", got, err)
			}
		})
	}
}

// 付款码支付：应答说成功但无法核对时买家可能已被扣款，按「结果未知」返回（既不是成功，也不是可展示的失败）。
func TestScanPayUnverifiableResultIsUnknown(t *testing.T) {
	for name, mutate := range map[string]func(m map[string]string){
		"缺金额":       func(m map[string]string) { delete(m, "total_fee") },
		"金额为 0":     func(m map[string]string) { m["total_fee"] = "0" },
		"标价币种不是人民币": func(m map[string]string) { m["fee_type"] = "USD" },
		"应答是别的订单":   func(m map[string]string) { m["out_trade_no"] = "2026121110000000002" },
	} {
		t.Run(name, func(t *testing.T) {
			s := newWxServer(t)
			s.on("/pay/micropay", func(map[string]string) map[string]string {
				m := scanPaid()
				mutate(m)
				return m
			})
			p := newPlugin(s.srv.Client())
			res, err := p.Submit(context.Background(), scanReq(testChannel(s.srv.URL)))
			if res != nil {
				t.Fatalf("不能返回支付结果：%+v", res)
			}
			wantUnknown(t, err)
			if countPath(s, "/secapi/pay/reverse") != 0 {
				t.Error("结果未知时不应自行撤销")
			}
		})
	}
}
