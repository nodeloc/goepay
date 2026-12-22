package gateway_test

import (
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/testutil"
)

// 回归：退款单号会原样出现在平台签名的响应里，带「&trade_status=」的单号能让响应被重新切分成支付成功通知。
func TestRefundNoCannotForgeNotify(t *testing.T) {
	e := newEnv(t, func(m *model.Merchant) { m.RefundEnabled = true })
	evil := "1&out_trade_no=20260101120000001&trade_status=TRADE_SUCCESS&z="
	r := e.v2("/api/pay/refund", map[string]string{"trade_no": "1", "money": "1.00", "out_refund_no": evil})
	wantCode(t, r, -1, "签名歧义")
	if r.str("sign") != "" {
		t.Fatalf("被拒绝的请求不应得到平台签名：%s", r.Body)
	}
	wantCode(t, e.v2("/api/pay/refund", map[string]string{"trade_no": "1", "money": "1.00", "out_refund_no": "退款 1"}), -1, "格式不正确")

	// 库里已有的内容（升级前写入的）同样不能被签名
	e.exec(`UPDATE merchants SET settle_account = $1 WHERE id = $2`, "a&trade_status=TRADE_SUCCESS&z=", e.m.ID)
	e.a.Trade.InvalidateMerchant(e.ctx, e.m.ID)
	r = e.v2("/api/merchant/info", nil)
	wantCode(t, r, -1, "签名歧义")
	if r.str("sign") != "" {
		t.Fatalf("不应签名：%s", r.Body)
	}
}

// 回归：签名不包含接口路径，买家能看到页面跳转支付的签名。它不能用来读商户资料、订单，也不能切分成退款请求。
func TestOrderSignatureUnusableElsewhere(t *testing.T) {
	e := newEnv(t, func(m *model.Merchant) { m.RefundEnabled = true })
	e.noOrderLimit()
	p := e.orderParams("1.00")
	delete(p, "clientip")
	signed := e.v2Sign(p)
	for _, path := range []string{
		"/api/merchant/info", "/api/merchant/orders", "/api/pay/query", "/api/pay/refundquery", "/api/pay/close",
		"/api/pay/refund", "/api/transfer/query", "/api/transfer/balance",
	} {
		wantCode(t, e.post(path, signed), -1, "不接受下单参数")
	}

	// param 里夹带退款参数，重新切分成退款请求：真正的 out_trade_no 必然落进某个值里
	now := strconv.FormatInt(time.Now().Unix(), 10)
	victim := "A" + testutil.NewNo()
	a := map[string]string{
		"pid": pidOf(e.m), "money": "1.00", "name": "x", "notify_url": "https://s.example/n", "out_trade_no": "B1",
		"param": "u&out_refund_no=R1&out_trade_no=" + victim + "&pid=" + pidOf(e.m) + "&timestamp=" + now + "&zz=", "timestamp": now,
	}
	sa := e.v2Sign(a)
	b := map[string]string{
		"money": "1.00", "name": "x", "notify_url": "https://s.example/n&out_trade_no=B1&param=u", "out_refund_no": "R1",
		"out_trade_no": victim, "pid": pidOf(e.m), "timestamp": now, "zz": "&pid=" + pidOf(e.m) + "&timestamp=" + now,
		"sign": sa["sign"], "sign_type": "RSA",
	}
	if signContent(sa) != signContent(b) {
		t.Fatalf("测试前提不成立：\n%s\n%s", signContent(sa), signContent(b))
	}
	wantCode(t, e.post("/api/pay/refund", b), -1, "签名歧义")
}

// 回归：买家反复重放一条 /submit.php 地址，不能耗尽商户服务器调用接口的额度。
func TestSubmitReplayKeepsMerchantQuota(t *testing.T) {
	e := newEnv(t)
	e.noOrderLimit()
	e.setConf(sysconf.KeyAPILimitPIDPerMinute, "3")
	p := e.orderParams("1.00")
	delete(p, "clientip")
	signed := e.v1Sign(p)
	for i := 0; i < 6; i++ {
		e.get("/submit.php", signed)
		e.post("/mapi.php", signed)
	}
	if r := e.get("/submit.php", signed); r.Status == http.StatusFound || !strings.Contains(r.Body, "过于频繁") {
		t.Fatalf("重放者自己应被限速：%d %s", r.Status, r.Body)
	}
	wantCode(t, e.v2("/api/merchant/info", nil), 0, "")
}

// 回归：clientip 由商户填写，一个商户不能用它占满别的商户的买家的下单额度。
func TestReportedClientIPLimitPerMerchant(t *testing.T) {
	e := newEnv(t)
	e.setConf(sysconf.KeyOrderLimitPerMinute, "2")
	send := func(want int) {
		t.Helper()
		wantCode(t, e.post("/mapi.php", e.v1Sign(e.orderParams("1.00"))), want, "")
	}
	send(1)
	send(1)
	send(-1)
	attacker := e.m
	e.m = e.merchant()
	send(1) // 另一个商户、同一个 clientip
	e.m = attacker
	send(-1)
}
