package gateway_test

import (
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/service/trade"
	"github.com/nodeloc/goepay/internal/testutil"
)

// paidOrder 走 V2 下单 + 上游通知，得到一笔已支付订单的平台订单号。
func (e *env) paidOrder(money string) string {
	e.t.Helper()
	p := e.orderParams(money)
	p["method"] = "web"
	r := e.v2("/api/pay/create", p)
	wantCode(e.t, r, 0, "")
	no := r.str("trade_no")
	o := e.order(no)
	if up := e.upstream(no, o.PayAmount); up.Body != "success" {
		e.t.Fatalf("上游通知失败：%s", up.Body)
	}
	return no
}

// 回归（安全审查 B1）：冻结中的订单不能通过商户接口退款（V1 的 /api.php?act=refund 与 V2 的 /api/pay/refund）。
// 冻结订单的退款不扣商户余额、也不检查余额，修复前商户可以借此让平台垫付退款；管理后台的退款不受影响。
func TestFrozenOrderRefundRejectedOnMerchantAPI(t *testing.T) {
	e := newEnv(t)
	no := e.paidOrder("10.00")
	if err := e.a.Trade.Freeze(e.ctx, no); err != nil {
		t.Fatal(err)
	}
	bal := e.balance(e.m.ID)

	wantCode(t, e.api(http.MethodPost, "refund", map[string]string{"trade_no": no, "money": "1.00"}), -1, "冻结")
	wantCode(t, e.v2("/api/pay/refund", map[string]string{"trade_no": no, "money": "1.00", "out_refund_no": "FZ-" + no}), -1, "冻结")
	if o := e.order(no); o.Refunded != 0 || o.Status != model.OrderFrozen || e.balance(e.m.ID) != bal {
		t.Fatalf("被拒绝的退款不应改变订单与余额：%+v", o)
	}
	if n := e.count(`SELECT count(*) FROM refunds WHERE trade_no = $1`, no); n != 0 {
		t.Fatalf("不应生成退款单：%d", n)
	}

	// 管理后台发起的退款照常受理
	rf, err := e.a.Trade.Refund(e.ctx, trade.RefundInput{TradeNo: no, Amount: 300, Source: model.RefundSourceAdmin, Operator: "admin"})
	if err != nil || rf.Status != model.RefundSuccess || rf.DeductAmount != 0 {
		t.Fatalf("管理后台应可退款冻结订单：%v %+v", err, rf)
	}
	// 解冻后商户接口恢复可用
	if err := e.a.Trade.Unfreeze(e.ctx, no); err != nil {
		t.Fatal(err)
	}
	wantCode(t, e.v2("/api/pay/refund", map[string]string{"trade_no": no, "money": "1.00", "out_refund_no": "FZ2-" + no}), 0, "退款成功")
	e.verifyLedger(e.m.ID)
}

// v2MD5 给参数加上 pid、timestamp 与 MD5 签名（V2 接口上显式使用 sign_type=MD5）。
func (e *env) v2MD5(p map[string]string) map[string]string {
	out := map[string]string{"timestamp": strconv.FormatInt(time.Now().Unix(), 10)}
	for k, v := range p {
		out[k] = v
	}
	return e.v1Sign(out)
}

// 回归（安全审查 B4）：V2 的资金接口（退款、代付）默认只接受 RSA 签名——MD5 密钥是到处配置的对称密钥，
// 修复前拿到它就能通过 V2 接口把商户余额代付出去。其它 V2 接口照旧接受 MD5；
// 打开 api_v2_funds_allow_md5 后恢复易支付的行为。
func TestV2FundsEndpointsRequireRSA(t *testing.T) {
	e := newEnv(t, func(m *model.Merchant) { m.TransferEnabled = true })
	e.setConf(sysconf.KeyTransferOpen, "1")
	no := e.paidOrder("10.00")
	e.give(e.m.ID, 10000)
	bal := e.balance(e.m.ID)

	refund := func(n string) map[string]string {
		return map[string]string{"trade_no": no, "money": "1.00", "out_refund_no": "B4" + n + "-" + no}
	}
	transfer := func(n string) map[string]string {
		return map[string]string{"type": "alipay", "account": "payee@example.com", "name": "张三", "money": "2.00", "out_biz_no": "B4" + n + testutil.NewNo()}
	}
	for path, p := range map[string]map[string]string{
		"/api/pay/refund":       refund("a"),
		"/api/transfer/submit":  transfer("a"),
		"/api/transfer/query":   {"out_biz_no": "nope"},
		"/api/transfer/balance": {},
	} {
		wantCode(t, e.post(path, e.v2MD5(p)), -3, "该接口只能使用RSA签名类型")
	}
	if e.balance(e.m.ID) != bal {
		t.Fatal("被拒绝的请求不应动账")
	}
	if n := e.count(`SELECT count(*) FROM refunds WHERE trade_no = $1`, no); n != 0 {
		t.Fatalf("不应生成退款单：%d", n)
	}
	// 接口级的规则：不存在的商户之外，不因商户不同而不同（签名对不对都是同一个响应）
	forged := map[string]string{"pid": pidOf(e.m), "timestamp": strconv.FormatInt(time.Now().Unix(), 10), "sign": strings.Repeat("0", 32), "sign_type": "MD5"}
	wantCode(t, e.post("/api/transfer/balance", forged), -3, "该接口只能使用RSA签名类型")

	// 其它 V2 接口不受影响：MD5 照旧可用
	wantCode(t, e.post("/api/pay/query", e.v2MD5(map[string]string{"trade_no": no})), 0, "")
	wantCode(t, e.post("/api/merchant/info", e.v2MD5(nil)), 0, "")
	// RSA 照常
	wantCode(t, e.v2("/api/pay/refund", refund("r")), 0, "退款成功")
	wantCode(t, e.v2("/api/transfer/balance", nil), 0, "")
	wantCode(t, e.v2("/api/transfer/submit", transfer("r")), 0, "转账成功")

	// 管理员放开后：MD5 也可以调用资金接口（易支付的行为）
	e.setConf(sysconf.KeyAPIV2FundsAllowMD5, "1")
	wantCode(t, e.post("/api/pay/refund", e.v2MD5(refund("m"))), 0, "退款成功")
	wantCode(t, e.post("/api/transfer/balance", e.v2MD5(nil)), 0, "")
	wantCode(t, e.post("/api/transfer/submit", e.v2MD5(transfer("m"))), 0, "转账成功")
	// 仅 RSA 的商户不受这个开关影响
	e.exec(`UPDATE merchants SET key_type = $1 WHERE id = $2`, model.KeyTypeRSAOnly, e.m.ID)
	e.a.Trade.InvalidateMerchant(e.ctx, e.m.ID)
	wantCode(t, e.post("/api/transfer/balance", e.v2MD5(nil)), -3, "只能使用RSA签名")
	e.verifyLedger(e.m.ID)
}

// 回归（安全审查 B7a）：「商户已被封禁」只在验签通过之后返回。修复前它在验签之前返回，
// 任何人都能凭商户号探测出哪些商户被封禁；现在签名不对时，被封禁的商户与正常商户的响应完全相同。
func TestBannedMerchantNotEnumerable(t *testing.T) {
	e := newEnv(t)
	banned := e.merchant(func(m *model.Merchant) { m.Status = model.MerchantBanned; _, m.PublicKey = merchantKey(t) })
	now := strconv.FormatInt(time.Now().Unix(), 10)

	type probe struct {
		name, method, path string
		params             func(pid string) map[string]string
	}
	order := e.orderParams("1.00")
	withPID := func(base map[string]string, extra map[string]string) func(string) map[string]string {
		return func(pid string) map[string]string {
			out := map[string]string{"pid": pid}
			for k, v := range base {
				out[k] = v
			}
			for k, v := range extra {
				out[k] = v
			}
			return out
		}
	}
	badMD5 := map[string]string{"sign": strings.Repeat("a", 32), "sign_type": "MD5"}
	probes := []probe{
		{"V1 下单，没有签名", http.MethodPost, "/mapi.php", withPID(order, nil)},
		{"V1 下单，MD5 签名错误", http.MethodPost, "/mapi.php", withPID(order, badMD5)},
		{"V1 页面跳转，MD5 签名错误", http.MethodGet, "/submit.php", withPID(order, badMD5)},
		{"V2 查询，没有签名", http.MethodPost, "/api/pay/query", withPID(map[string]string{"trade_no": "1", "timestamp": now}, nil)},
		{"V2 查询，RSA 签名错误", http.MethodPost, "/api/pay/query", withPID(map[string]string{"trade_no": "1", "timestamp": now, "sign": "bm90LWEtc2lnbmF0dXJl"}, nil)},
		{"V2 查询，MD5 签名错误", http.MethodPost, "/api/pay/query", withPID(map[string]string{"trade_no": "1", "timestamp": now}, badMD5)},
		{"V2 退款，RSA 签名错误", http.MethodPost, "/api/pay/refund", withPID(map[string]string{"trade_no": "1", "money": "1", "timestamp": now, "sign": "bm90LWEtc2lnbmF0dXJl"}, nil)},
		{"V2 代付余额，没有时间戳", http.MethodPost, "/api/transfer/balance", withPID(map[string]string{"sign": "x"}, nil)},
		{"V1 查询接口，密钥错误", http.MethodGet, "/api.php", withPID(map[string]string{"act": "query", "key": "wrong-key"}, nil)},
	}
	send := func(pr probe, pid string) resp {
		if pr.method == http.MethodGet {
			return e.get(pr.path, pr.params(pid))
		}
		return e.post(pr.path, pr.params(pid))
	}
	for _, pr := range probes {
		a, b := send(pr, pidOf(e.m)), send(pr, pidOf(banned))
		if a.Status != b.Status || a.Body != b.Body {
			t.Fatalf("%s：被封禁的商户与正常商户的响应应相同\n正常：%d %s\n封禁：%d %s", pr.name, a.Status, a.Body, b.Status, b.Body)
		}
		if strings.Contains(b.Body, "封禁") {
			t.Fatalf("%s：未通过验签的请求不应得知商户被封禁：%s", pr.name, b.Body)
		}
	}

	// 验签通过之后才告知封禁（商户自己能看到原因）
	p := e.orderParams("1.00")
	p["pid"] = pidOf(banned)
	p["sign"], p["sign_type"] = merchantMD5(p, testutil.TestAPIKey), "MD5"
	wantCode(t, e.post("/mapi.php", p), -1, "商户已被封禁")
	if r := e.get("/submit.php", p); !strings.Contains(r.Body, "商户已被封禁") {
		t.Fatalf("签名正确的页面跳转应提示封禁：%s", r.Body)
	}
	q := map[string]string{"pid": pidOf(banned), "trade_no": "1", "timestamp": now}
	q["sign"] = merchantRSASign(t, q, e.priv)
	wantCode(t, e.post("/api/pay/query", q), -1, "商户已被封禁")
	wantCode(t, e.get("/api.php", map[string]string{"act": "query", "pid": pidOf(banned), "key": testutil.TestAPIKey}), -1, "商户已被封禁")
	if n := e.count(`SELECT count(*) FROM orders WHERE merchant_id = $1`, banned.ID); n != 0 {
		t.Fatalf("被封禁的商户不应生成订单：%d", n)
	}
}

// 回归（安全审查 B8）：待签名串不转义，「值里带 &name=」与「多一个名为 name 的参数」是同一个串、同一个签名。
// 修复前买家可以把商户签好的下单请求重新切分成另一组参数（换掉 out_trade_no、notify_url 等）而签名照样通过。
// 现在下单接口拒绝值里带「&<协议参数名>=」或参数名带 & / = 的请求，重新切分前后的两种写法都进不来。
func TestOrderParamsRejectResplit(t *testing.T) {
	e := newEnv(t)
	e.noOrderLimit()

	// 具体的攻击：商户按买家填写的内容（商品名）签了一笔订单 A……
	a := e.orderParams("1.00")
	victim := "V" + testutil.NewNo()
	a["param"] = "P"
	a["name"] = "X&notify_url=" + e.ms.NotifyURL() + "&out_trade_no=" + victim + "&param=Z"
	signedA := e.v1Sign(a)
	// ……买家把同一个待签名串重新切分成订单 B：订单号换成了 victim，原来的参数被吞进 param
	b := map[string]string{
		"pid": signedA["pid"], "type": a["type"], "money": a["money"], "clientip": a["clientip"], "device": a["device"],
		"return_url": a["return_url"], "name": "X", "notify_url": e.ms.NotifyURL(), "out_trade_no": victim,
		"param": "Z&notify_url=" + a["notify_url"] + "&out_trade_no=" + a["out_trade_no"] + "&param=P",
		"sign":  signedA["sign"], "sign_type": "MD5",
	}
	if signContent(signedA) != signContent(b) {
		t.Fatalf("测试前提不成立：两组参数的待签名串应相同\n%s\n%s", signContent(signedA), signContent(b))
	}
	for name, p := range map[string]map[string]string{"原请求": signedA, "重新切分后的请求": b} {
		wantCode(t, e.post("/mapi.php", p), -1, "签名歧义")
		if r := e.get("/submit.php", p); r.Status != 200 || !strings.Contains(r.Body, "签名歧义") || r.Header.Get("Location") != "" {
			t.Fatalf("%s：/submit.php 应提示签名歧义：%d %s", name, r.Status, r.Body)
		}
	}
	if n := e.count(`SELECT count(*) FROM orders WHERE merchant_id = $1`, e.m.ID); n != 0 {
		t.Fatalf("被拒绝的请求不应生成订单：%d", n)
	}

	// V2 的两个下单入口同样检查（RSA 与 MD5 的待签名串是同一个规则）
	p := e.orderParams("1.00")
	p["method"] = "web"
	p["param"] = "uid=1&money=0.01"
	wantCode(t, e.v2("/api/pay/create", p), -1, "参数(param)的值中含有「&money=」")
	if r := e.post("/api/pay/submit", e.v2Sign(p)); !strings.Contains(r.Body, "签名歧义") || r.Header.Get("Location") != "" {
		t.Fatalf("/api/pay/submit 应提示签名歧义：%d %s", r.Status, r.Body)
	}
	// 通知里才出现的字段名也在名单内（name、param 会原样带进通知的待签名串）
	p = e.orderParams("1.00")
	p["name"] = "会员充值&trade_status=TRADE_SUCCESS"
	wantCode(t, e.post("/mapi.php", e.v1Sign(p)), -1, "签名歧义")
	// 参数名里带 & 或 =（被吞掉的参数也可以藏在参数名里）
	p = e.orderParams("1.00")
	p["x&out_trade_no"] = "1"
	wantCode(t, e.post("/mapi.php", e.v1Sign(p)), -1, "参数名不能包含")
	p = e.orderParams("1.00")
	p["a=b"] = "1"
	wantCode(t, e.post("/mapi.php", e.v1Sign(p)), -1, "参数名不能包含")

	// 不误伤：带自己查询串的回调地址、值里的普通 & 与 =、回调地址里的 &sign=
	p = e.orderParams("1.00")
	p["notify_url"] = e.ms.NotifyURL() + "?shop=3&order=77&sign=abc&from=pay"
	p["return_url"] = e.ms.ReturnURL() + "?a=b&c=d&token=x%3Dy"
	p["name"] = "A&B 套餐 = 1+1"
	p["param"] = "uid=1&sku=2&k=&=v&"
	r := e.post("/mapi.php", e.v1Sign(p))
	wantCode(t, r, 1, "")
	o := e.order(r.str("trade_no"))
	if o.NotifyURL != p["notify_url"] || o.Name != p["name"] || o.Param != p["param"] {
		t.Fatalf("合法的值应原样落库：%+v", o)
	}
	p = e.orderParams("1.00")
	p["method"] = "web"
	p["return_url"] = e.ms.ReturnURL() + "?a=b&c=d"
	wantCode(t, e.v2("/api/pay/create", p), 0, "")
}
