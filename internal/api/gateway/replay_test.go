package gateway_test

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/service/sysconf"
)

// TestV2WriteReplayReturnsFirstResponse：V2 写接口（下单 / 关单 / 退款）在时间窗内收到同一签名时
// 不再执行业务，原样返回首次的响应（便于商户 SDK 原样重试）；同一签名拿到别的写接口上用按签名错误拒绝。
// 同样的业务参数重新签名（新的 timestamp）仍按原有幂等语义处理。查询类接口不受影响。
//
// 回归（安全审查 M-2）：修复前重复签名返回 -3「签名已被使用」，SDK 的原样重试会被当作失败。
func TestV2WriteReplayReturnsFirstResponse(t *testing.T) {
	e := newEnv(t)

	// 下单：同一份已签名参数第二次提交返回首次的响应（同一订单号、同一平台签名），不会生成第二笔订单
	p := e.orderParams("6.00")
	p["method"] = "web"
	signed := e.v2Sign(p)
	r := e.post("/api/pay/create", signed)
	wantCode(t, r, 0, "")
	tradeNo := r.str("trade_no")
	again := e.post("/api/pay/create", signed)
	if again.Body != r.Body || again.Header.Get("X-GoePay-Replayed") != "1" {
		t.Fatalf("重复签名应原样返回首次的响应：\n%s\n%s", r.Body, again.Body)
	}
	if n := e.count(`SELECT count(*) FROM orders WHERE merchant_id = $1 AND out_trade_no = $2`, e.m.ID, p["out_trade_no"]); n != 1 {
		t.Fatalf("重放不应生成新订单：%d", n)
	}
	// 下单签名拿到别的接口上：不接受下单参数
	wantCode(t, e.post("/api/pay/close", signed), -1, "不接受下单参数")
	// 其它写接口的签名互相挪用：按签名错误拒绝
	other := e.v2Sign(map[string]string{"trade_no": "1"})
	wantCode(t, e.post("/api/pay/close", other), -1, "")
	wantCode(t, e.post("/api/pay/refund", other), -3, "签名已被使用")

	// 查询不做重放拦截：同一签名可以重复查询
	q := e.v2Sign(map[string]string{"trade_no": tradeNo})
	wantCode(t, e.post("/api/pay/query", q), 0, "")
	wantCode(t, e.post("/api/pay/query", q), 0, "")

	// 关单：重放返回首次结果；重新签名后幂等成功
	c := e.v2Sign(map[string]string{"trade_no": tradeNo})
	wantCode(t, e.post("/api/pay/close", c), 0, "订单关闭成功")
	wantCode(t, e.post("/api/pay/close", c), 0, "订单关闭成功")
	wantCode(t, e.v2("/api/pay/close", map[string]string{"trade_no": tradeNo}), 0, "订单关闭成功")

	// 业务失败的响应同样缓存：重放得到同样的失败，而不是重新执行
	bad := e.v2Sign(map[string]string{"trade_no": "20990101000000000000"})
	first := e.post("/api/pay/close", bad)
	wantCode(t, first, -1, "")
	if second := e.post("/api/pay/close", bad); second.Body != first.Body {
		t.Fatalf("失败响应也应原样返回：%s / %s", first.Body, second.Body)
	}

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
	firstRefund := e.post("/api/pay/refund", rf)
	wantCode(t, firstRefund, 0, "退款成功")
	afterFirst := e.balance(e.m.ID)
	if afterFirst == before {
		t.Fatal("首次退款应扣减余额")
	}
	if replay := e.post("/api/pay/refund", rf); replay.Body != firstRefund.Body {
		t.Fatalf("退款重放应返回首次的响应：%s", replay.Body)
	}
	wantCode(t, e.v2("/api/pay/refund", map[string]string{"trade_no": paid, "money": "1.00", "out_refund_no": "RPL-" + paid}), 0, "退款成功")
	if got := e.balance(e.m.ID); got != afterFirst {
		t.Fatalf("重放与幂等重试都不应再扣余额：%s != %s", got, afterFirst)
	}
}

// 回归（安全审查 M-2）：V2 接口不论签名类型都必须带 timestamp 且在允许的时差内——修复前用 MD5 签名的 V2 请求
// 不校验 timestamp，截获的请求在防重放记录过期后可以无限重放。V1 接口（MD5）保持易支付的行为，不要求 timestamp。
func TestV2RequiresTimestampForMD5(t *testing.T) {
	e := newEnv(t)
	p := e.orderParams("3.00")
	p["method"] = "web"

	// V2 + MD5，没有 timestamp
	wantCode(t, e.post("/api/pay/create", e.v1Sign(p)), -3, "时间戳")
	wantCode(t, e.post("/api/pay/query", e.v1Sign(map[string]string{"out_trade_no": p["out_trade_no"]})), -3, "时间戳")
	// V2 + MD5，timestamp 过期
	old := map[string]string{"timestamp": strconv.FormatInt(time.Now().Add(-time.Hour).Unix(), 10)}
	for k, v := range p {
		old[k] = v
	}
	wantCode(t, e.post("/api/pay/create", e.v1Sign(old)), -3, "时间戳")
	// V2 + MD5，带上当前 timestamp：通过
	ok := map[string]string{"timestamp": strconv.FormatInt(time.Now().Unix(), 10)}
	for k, v := range p {
		ok[k] = v
	}
	wantCode(t, e.post("/api/pay/create", e.v1Sign(ok)), 0, "")

	// V1（mapi.php）MD5 不带 timestamp：照旧可用
	wantCode(t, e.post("/mapi.php", e.v1Sign(e.orderParams("3.00"))), 1, "")
}

// 回归（安全审查 M-2）：V2 的退款与代付接口强制商户单号（out_refund_no / out_biz_no），
// 修复前可以为空，网络超时后的重试会退 / 付两次。
func TestV2RefundAndTransferRequireMerchantNo(t *testing.T) {
	e := newEnv(t)
	po := e.orderParams("10.00")
	po["method"] = "web"
	pr := e.v2("/api/pay/create", po)
	wantCode(t, pr, 0, "")
	paid := pr.str("trade_no")
	if up := e.upstream(paid, 1000); up.Body != "success" {
		t.Fatalf("上游通知失败：%s", up.Body)
	}
	before := e.balance(e.m.ID)
	wantCode(t, e.v2("/api/pay/refund", map[string]string{"trade_no": paid, "money": "1.00"}), -1, "out_refund_no")
	if e.balance(e.m.ID) != before {
		t.Fatal("缺少商户退款单号时不应退款")
	}

	e.exec(`UPDATE merchants SET transfer_enabled = true WHERE id = $1`, e.m.ID)
	e.a.Trade.InvalidateMerchant(e.ctx, e.m.ID)
	e.setConf(sysconf.KeyTransferOpen, "1")
	wantCode(t, e.v2("/api/transfer/submit", map[string]string{"type": "alipay", "account": "payee@example.com", "name": "张三", "money": "1.00"}), -1, "out_biz_no")
	if e.balance(e.m.ID) != before {
		t.Fatal("缺少商户代付单号时不应代付")
	}
}

// 回归（安全审查 B5）：V2 写接口的防重放按「签名覆盖的内容」登记，而不是按请求里 sign 的原文。
// 修复前把同一个签名换一种等价写法（MD5 改大小写，RSA 的 base64 加首尾空白、把 + 写成空格）就是一个新的缓存键，
// 截获的请求在时间窗内可以被反复执行。
func TestV2ReplayIgnoresSignatureEncoding(t *testing.T) {
	e := newEnv(t)
	now := strconv.FormatInt(time.Now().Unix(), 10)
	replayed := func(first, again resp, what string) {
		t.Helper()
		if again.Body != first.Body || again.Header.Get("X-GoePay-Replayed") != "1" {
			t.Fatalf("%s：应原样返回首次的响应而不是重新执行\n首次：%s\n重放：%d %s", what, first.Body, again.Status, again.Body)
		}
	}
	with := func(p map[string]string, sig string) map[string]string {
		out := make(map[string]string, len(p))
		for k, v := range p {
			out[k] = v
		}
		out["sign"] = sig
		return out
	}

	// MD5：签名的大小写
	p := e.orderParams("6.00")
	p["method"], p["timestamp"] = "web", now
	md5Signed := e.v1Sign(p)
	first := e.post("/api/pay/create", md5Signed)
	wantCode(t, first, 0, "")
	upper := strings.ToUpper(md5Signed["sign"])
	if upper == md5Signed["sign"] {
		t.Fatal("测试前提不成立：MD5 签名里没有字母")
	}
	replayed(first, e.post("/api/pay/create", with(md5Signed, upper)), "MD5 大写签名")
	mixed := []byte(md5Signed["sign"])
	for i, c := range mixed {
		if c >= 'a' && c <= 'f' {
			mixed[i] = c - 'a' + 'A'
			break
		}
	}
	replayed(first, e.post("/api/pay/create", with(md5Signed, string(mixed))), "MD5 大小写混写签名")
	// sign_type 的大小写、省略与否也不产生新的键（内容相同即同一次请求）
	lower := with(md5Signed, upper)
	lower["sign_type"] = "md5"
	replayed(first, e.post("/api/pay/create", lower), "sign_type 小写")
	// 换了写法的签名拿到别的写接口上：仍拒绝
	wantCode(t, e.post("/api/pay/close", with(md5Signed, upper)), -1, "不接受下单参数")
	if n := e.count(`SELECT count(*) FROM orders WHERE merchant_id = $1 AND out_trade_no = $2`, e.m.ID, p["out_trade_no"]); n != 1 {
		t.Fatalf("重放不应生成新订单：%d", n)
	}

	// RSA：base64 的等价写法
	paid := e.paidOrder("10.00")
	before := e.balance(e.m.ID)
	var rf map[string]string
	for i := 0; ; i++ {
		// 取一个 base64 里带 + 的签名，才能覆盖「+ 写成空格」这种写法
		rf = e.v2Sign(map[string]string{"trade_no": paid, "money": "1.00", "out_refund_no": "ENC" + strconv.Itoa(i) + "-" + paid})
		if strings.Contains(rf["sign"], "+") {
			break
		}
		if i > 200 {
			t.Fatal("没有得到带 + 的签名")
		}
	}
	firstRefund := e.post("/api/pay/refund", rf)
	wantCode(t, firstRefund, 0, "退款成功")
	after := e.balance(e.m.ID)
	if after == before {
		t.Fatal("首次退款应扣减余额")
	}
	for what, sig := range map[string]string{
		"末尾换行":   rf["sign"] + "\n",
		"首尾空白":   " \t" + rf["sign"] + "\r\n",
		"+ 写成空格": strings.ReplaceAll(rf["sign"], "+", " "),
	} {
		replayed(firstRefund, e.post("/api/pay/refund", with(rf, sig)), "RSA 签名"+what)
	}
	wantCode(t, e.post("/api/pay/close", with(rf, rf["sign"]+"\n")), -3, "签名已被使用")
	if got := e.balance(e.m.ID); got != after {
		t.Fatalf("重放不应再扣余额：%s != %s", got, after)
	}
	if n := e.count(`SELECT count(*) FROM refunds WHERE trade_no = $1`, paid); n != 1 {
		t.Fatalf("重放不应生成新的退款单：%d", n)
	}

	// 内容不同（新的 timestamp 重新签名）是一次新的请求：照常执行，由商户单号保证幂等
	wantCode(t, e.v2("/api/pay/refund", map[string]string{"trade_no": paid, "money": "1.00", "out_refund_no": rf["out_refund_no"]}), 0, "退款成功")
	if got := e.balance(e.m.ID); got != after {
		t.Fatalf("同一退款单号重试不应再扣余额：%s != %s", got, after)
	}
}
