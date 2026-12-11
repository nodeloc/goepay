package alipay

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
		t.Fatal("alipay 的支付结果总是带金额，应声明 ReportsAmount")
	}
}

func TestNotifyRequiresAmount(t *testing.T) {
	testKeys(t)
	p := newPlugin(http.DefaultClient)
	for name, mutate := range map[string]func(f map[string]string){
		"缺金额":   func(f map[string]string) { delete(f, "total_amount") },
		"金额为 0": func(f map[string]string) { f["total_amount"] = "0.00" },
		"金额为负":  func(f map[string]string) { f["total_amount"] = "-12.30" },
	} {
		t.Run(name, func(t *testing.T) {
			f := notifyFields()
			mutate(f)
			res, err := p.Notify(context.Background(), &channel.NotifyRequest{Channel: keyChannel(""), Method: "POST", Form: signedNotify(f)})
			if err == nil || !strings.Contains(err.Error(), "金额") {
				t.Fatalf("err = %v，want 金额错误", err)
			}
			if res == nil || res.Paid != nil || string(res.Ack.Body) != "fail" {
				t.Fatalf("不能当作支付成功：%+v", res)
			}
		})
	}
}

const queryPaidTpl = `{"code":"10000","msg":"Success","trade_no":"T1","out_trade_no":"2026121110000000001","buyer_user_id":"2088","total_amount":"12.30","trade_status":"TRADE_SUCCESS","send_pay_date":"2026-12-11 10:00:05"EXTRA}`

func TestQueryRequiresCNYAmount(t *testing.T) {
	cases := []struct {
		name   string
		node   string
		wantOK bool
	}{
		{"正常", strings.Replace(queryPaidTpl, "EXTRA", "", 1), true},
		{"标价币种为人民币", strings.Replace(queryPaidTpl, "EXTRA", `,"trans_currency":"CNY"`, 1), true},
		{"结算币种不影响标价", strings.Replace(queryPaidTpl, "EXTRA", `,"settle_currency":"USD","pay_currency":"USD"`, 1), true},
		{"缺金额", `{"code":"10000","msg":"Success","trade_no":"T1","out_trade_no":"2026121110000000001","trade_status":"TRADE_SUCCESS"}`, false},
		{"金额为 0", strings.Replace(strings.Replace(queryPaidTpl, "EXTRA", "", 1), `"12.30"`, `"0.00"`, 1), false},
		{"标价币种不是人民币", strings.Replace(queryPaidTpl, "EXTRA", `,"trans_currency":"USD"`, 1), false},
		{"应答是别的订单", strings.Replace(strings.Replace(queryPaidTpl, "EXTRA", "", 1), `"out_trade_no":"2026121110000000001"`, `"out_trade_no":"2026121110000000002"`, 1), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := newGateway(t)
			g.on("alipay.trade.query", func(gwCall) string { return tc.node })
			p := newPlugin(g.srv.Client())
			paid, err := p.Query(context.Background(), keyChannel(g.srv.URL), testOrder())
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

// 付款码支付：应答说成功但无法核对时买家可能已被扣款，按「结果未知」返回（既不是成功，也不是可展示的失败）。
func TestScanPayUnverifiableResultIsUnknown(t *testing.T) {
	for name, node := range map[string]string{
		"缺金额":       strings.Replace(scanPaidNode, `"total_amount":"12.30",`, "", 1),
		"金额为 0":     strings.Replace(scanPaidNode, `"total_amount":"12.30"`, `"total_amount":"0.00"`, 1),
		"标价币种不是人民币": strings.Replace(scanPaidNode, `"total_amount":"12.30"`, `"total_amount":"12.30","trans_currency":"USD"`, 1),
		"应答是别的订单":   strings.Replace(scanPaidNode, `"out_trade_no":"2026121110000000001"`, `"out_trade_no":"2026121110000000002"`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			if node == scanPaidNode {
				t.Fatal("测试数据未生效")
			}
			g := newGateway(t)
			g.on("alipay.trade.pay", func(gwCall) string { return node })
			p := newPlugin(g.srv.Client())
			res, err := p.Submit(context.Background(), scanReq(keyChannel(g.srv.URL)))
			if res != nil {
				t.Fatalf("不能返回支付结果：%+v", res)
			}
			wantPayUnknown(t, err)
			if countMethod(g, "alipay.trade.cancel") != 0 {
				t.Error("结果未知时不应自行撤销")
			}
		})
	}
}
