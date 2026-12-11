package gateway_test

import (
	"testing"
)

// TestV2WriteReplayRejected：V2 写接口（下单 / 关单 / 退款）在时间窗内拒绝重复使用的签名；
// 同样的业务参数重新签名（新的 timestamp）仍按原有幂等语义处理。查询类接口不受影响。
func TestV2WriteReplayRejected(t *testing.T) {
	e := newEnv(t)

	// 下单：同一份已签名参数第二次提交被拒绝，不会生成第二笔订单
	p := e.orderParams("6.00")
	p["method"] = "web"
	signed := e.v2Sign(p)
	r := e.post("/api/pay/create", signed)
	wantCode(t, r, 0, "")
	tradeNo := r.str("trade_no")
	wantCode(t, e.post("/api/pay/create", signed), -3, "签名已被使用")

	// 查询不做重放拦截：同一签名可以重复查询
	q := e.v2Sign(map[string]string{"trade_no": tradeNo})
	wantCode(t, e.post("/api/pay/query", q), 0, "")
	wantCode(t, e.post("/api/pay/query", q), 0, "")

	// 关单：重放被拒绝；重新签名后幂等成功
	c := e.v2Sign(map[string]string{"trade_no": tradeNo})
	wantCode(t, e.post("/api/pay/close", c), 0, "订单关闭成功")
	wantCode(t, e.post("/api/pay/close", c), -3, "签名已被使用")
	wantCode(t, e.v2("/api/pay/close", map[string]string{"trade_no": tradeNo}), 0, "订单关闭成功")

	// 退款：已支付订单，重放同一签名不会二次退款；新签名 + 同一 out_refund_no 仍幂等
	po := e.orderParams("10.00")
	po["method"] = "web"
	pr := e.v2("/api/pay/create", po)
	wantCode(t, pr, 0, "")
	paid := pr.str("trade_no")
	if up := e.upstream(paid, 1000); up.Body != "success" {
		t.Fatalf("上游通知失败：%s", up.Body)
	}
	before := e.balance(e.m.ID)
	rf := e.v2Sign(map[string]string{"trade_no": paid, "money": "1.00", "out_refund_no": "RPL-" + paid})
	wantCode(t, e.post("/api/pay/refund", rf), 0, "退款成功")
	afterFirst := e.balance(e.m.ID)
	if afterFirst == before {
		t.Fatal("首次退款应扣减余额")
	}
	wantCode(t, e.post("/api/pay/refund", rf), -3, "签名已被使用")
	wantCode(t, e.v2("/api/pay/refund", map[string]string{"trade_no": paid, "money": "1.00", "out_refund_no": "RPL-" + paid}), 0, "退款成功")
	if got := e.balance(e.m.ID); got != afterFirst {
		t.Fatalf("重放与幂等重试都不应再扣余额：%s != %s", got, afterFirst)
	}
}
