package epay

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/nodeloc/goepay/internal/channel"
)

// 支付结果必须带金额：网关按金额核对订单（Info.ReportsAmount），缺金额或金额为 0 的通知不能当作支付成功。
// （查单的同类情形见 TestQuery。）

func TestReportsAmountDeclared(t *testing.T) {
	if !newPlugin(http.DefaultClient).Info().ReportsAmount {
		t.Fatal("epay 的支付结果总是带金额，应声明 ReportsAmount")
	}
}

func TestNotifyRequiresAmount(t *testing.T) {
	p := newPlugin(http.DefaultClient)
	for name, mutate := range map[string]func(m map[string]string){
		"缺金额":   func(m map[string]string) { delete(m, "money") },
		"金额为 0": func(m map[string]string) { m["money"] = "0.00" },
		"金额为负":  func(m map[string]string) { m["money"] = "-12.30" },
	} {
		t.Run(name, func(t *testing.T) {
			var q url.Values = notifyQuery(mutate)
			res, err := p.Notify(context.Background(), &channel.NotifyRequest{Channel: testChannel("https://up.example.com/"), Method: "GET", Query: q})
			if err == nil || !strings.Contains(err.Error(), "金额") {
				t.Fatalf("err = %v，want 金额错误", err)
			}
			if res == nil || res.Paid != nil || string(res.Ack.Body) != "fail" {
				t.Fatalf("不能当作支付成功：%+v", res)
			}
		})
	}
}
