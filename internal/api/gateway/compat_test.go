package gateway_test

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/testutil"
)

// 验签阶段的错误码与检查顺序（兼容易支付协议）。
func TestVerifyErrors(t *testing.T) {
	e := newEnv(t)
	now := strconv.FormatInt(time.Now().Unix(), 10)
	banned := e.merchant(func(m *model.Merchant) { m.Status = model.MerchantBanned; _, m.PublicKey = merchantKey(t) })
	noPub := e.merchant()
	rsaOnly := e.merchant(func(m *model.Merchant) { m.KeyType = model.KeyTypeRSAOnly; _, m.PublicKey = merchantKey(t) })

	// V2：GET 或没有 POST 参数
	wantCode(t, e.get("/api/pay/query", map[string]string{"pid": pidOf(e.m)}), -4, "未传入任何参数")
	wantCode(t, e.post("/api/pay/query", nil), -4, "未传入任何参数")
	// 商户
	wantCode(t, e.post("/api/pay/query", map[string]string{"trade_no": "1"}), -1, "商户ID不能为空")
	wantCode(t, e.post("/api/pay/query", map[string]string{"pid": "99999999", "trade_no": "1"}), -1, "商户不存在")
	wantCode(t, e.post("/api/pay/query", map[string]string{"pid": "abc", "trade_no": "1"}), -1, "商户不存在")
	// 封禁状态只在验签通过之后才返回（签名不对时与正常商户的响应相同，见 TestBannedMerchantNotEnumerable）
	bp := map[string]string{"pid": pidOf(banned), "trade_no": "1", "timestamp": now}
	bp["sign"] = merchantRSASign(t, bp, e.priv)
	wantCode(t, e.post("/api/pay/query", bp), -1, "商户已被封禁")
	// 签名
	wantCode(t, e.post("/api/pay/query", map[string]string{"pid": pidOf(e.m), "trade_no": "1", "sign": "x"}), -3, "时间戳(timestamp)字段不能为空")
	wantCode(t, e.post("/api/pay/query", map[string]string{"pid": pidOf(e.m), "trade_no": "1", "timestamp": "abc", "sign": "x"}), -3, "时间戳字段不正确")
	// 明显超出 ±300 秒的窗口：用 ±301 时，签名与请求跨过一个整秒就会落回窗口边界（相差恰好 300 秒）而被接受
	for _, skew := range []int64{-360, 360} {
		p := map[string]string{"pid": pidOf(e.m), "trade_no": "1", "timestamp": strconv.FormatInt(time.Now().Unix()+skew, 10)}
		p["sign"] = merchantRSASign(t, p, e.priv)
		wantCode(t, e.post("/api/pay/query", p), -3, "时间戳字段不正确")
	}
	wantCode(t, e.post("/api/pay/query", map[string]string{"pid": pidOf(e.m), "trade_no": "1", "timestamp": now}), -3, "缺少签名参数")
	wantCode(t, e.post("/api/pay/query", map[string]string{"pid": pidOf(e.m), "trade_no": "1", "timestamp": now, "sign": "bm90LWEtc2lnbmF0dXJl"}), -3, "RSA签名校验失败")
	wantCode(t, e.post("/api/pay/query", map[string]string{"pid": pidOf(e.m), "trade_no": "1", "timestamp": now, "sign": "x", "sign_type": "SHA1"}), -3, "不支持的签名类型")
	// 签名后被改了参数
	p := e.v2Sign(map[string]string{"trade_no": "1"})
	p["trade_no"] = "2"
	wantCode(t, e.post("/api/pay/query", p), -3, "RSA签名校验失败")
	// 商户没有登记公钥
	p = map[string]string{"pid": pidOf(noPub), "trade_no": "1", "timestamp": now}
	p["sign"] = merchantRSASign(t, p, e.priv)
	wantCode(t, e.post("/api/pay/query", p), -3, "商户公钥错误")
	// 签名正确但订单不存在：进入业务阶段
	wantCode(t, e.v2("/api/pay/query", map[string]string{"trade_no": "20990101000000000000"}), -1, "订单号不存在")
	wantCode(t, e.v2("/api/pay/query", nil), -1, "订单号不能为空")

	// V1：/mapi.php
	wantCode(t, e.get("/mapi.php", map[string]string{"pid": pidOf(e.m)}), -4, "未传入任何参数")
	wantCode(t, e.post("/mapi.php", nil), -4, "未传入任何参数")
	wantCode(t, e.post("/mapi.php", map[string]string{"type": "alipay"}), -1, "商户ID不能为空")
	wantCode(t, e.post("/mapi.php", map[string]string{"pid": pidOf(e.m), "type": "alipay"}), -3, "缺少签名参数")
	bad := e.v1Sign(e.orderParams("1.00"))
	bad["money"] = "0.01"
	wantCode(t, e.post("/mapi.php", bad), -3, "MD5签名校验失败")
	// 签名大小写不敏感（部分商户 SDK 输出大写）
	up := e.v1Sign(e.orderParams("1.00"))
	up["sign"] = strings.ToUpper(up["sign"])
	wantCode(t, e.post("/mapi.php", up), 1, "")

	// 仅 RSA 的商户：拒绝 MD5
	p = e.orderParams("1.00")
	p["pid"] = pidOf(rsaOnly)
	p["sign"] = merchantMD5(p, testutil.TestAPIKey)
	p["sign_type"] = "MD5"
	wantCode(t, e.post("/mapi.php", p), -3, "只能使用RSA签名")
	// V1 接口也接受 RSA 签名（sign_type=RSA），此时订单回调走 V2 签名
	p = e.orderParams("1.00")
	p["pid"], p["timestamp"] = pidOf(rsaOnly), now
	p["sign"] = merchantRSASign(t, p, e.priv)
	p["sign_type"] = "RSA"
	r := e.post("/mapi.php", p)
	wantCode(t, r, 1, "")
	if e.order(r.str("trade_no")).SignVersion != model.SignV2 {
		t.Fatal("用 RSA 验签的请求，订单回调应为 V2 签名")
	}
	// V2 接口显式用 MD5（sign_type=MD5）：允许（同样必须带时间戳），回调走 V1 签名
	p = e.orderParams("1.00")
	p["method"], p["timestamp"] = "jump", now
	r = e.post("/api/pay/create", e.v1Sign(p))
	wantCode(t, r, 0, "")
	e.verifyResp(r)
	if e.order(r.str("trade_no")).SignVersion != model.SignV1 {
		t.Fatal("用 MD5 验签的请求，订单回调应为 V1 签名")
	}
}

func TestNoRoute(t *testing.T) {
	e := newEnv(t)
	for _, path := range []string{"/api", "/api/", "/api/unknown", "/api/pay/unknown", "/api/pay/create/extra", "/api/transfer", "/api/merchant/info2"} {
		for _, r := range []resp{e.get(path, nil), e.post(path, map[string]string{"pid": "1"})} {
			if r.Status != 200 || r.code() != -4 || r.msg() != "No Route" {
				t.Fatalf("%s 应返回 No Route：%d %s", path, r.Status, r.Body)
			}
		}
	}
	if r := e.get("/api.php", map[string]string{"act": "nope"}); r.code() != -5 || r.msg() != "No Act!" {
		t.Fatalf("未知 act：%s", r.Body)
	}
	if r := e.get("/api.php", nil); r.code() != -5 {
		t.Fatalf("缺少 act：%s", r.Body)
	}
}

// 页面跳转支付：成功 302 到平台支付页，失败渲染提示页。
func TestSubmit(t *testing.T) {
	e := newEnv(t)
	base := func() map[string]string {
		p := e.orderParams("8.88")
		delete(p, "clientip")
		delete(p, "device")
		return p
	}

	// V1 GET，带支付方式
	p := base()
	r := e.get("/submit.php", e.v1Sign(p))
	loc := r.Header.Get("Location")
	if r.Status != http.StatusFound || !strings.HasPrefix(loc, "http://pay.test.example/pay/submit/") {
		t.Fatalf("应 302 到平台支付页：%d %q %s", r.Status, loc, r.Body)
	}
	o, err := e.a.Trade.FindOrder(e.ctx, e.m.ID, "", p["out_trade_no"])
	if err != nil {
		t.Fatal(err)
	}
	if want := e.a.Trade.PageURL(e.ctx, "submit", o.TradeNo); loc != want {
		t.Fatalf("跳转地址应为 %s，得到 %s", want, loc)
	}
	if o.Amount != 888 || o.Status != model.OrderUnpaid || o.ChannelID == 0 {
		t.Fatalf("订单应已建好并选定通道：%+v", o)
	}
	// 买家刷新 / 重复提交同一订单：复用，跳到同一地址
	if again := e.get("/submit.php", e.v1Sign(p)); again.Header.Get("Location") != loc {
		t.Fatalf("重复提交应复用订单：%q", again.Header.Get("Location"))
	}

	// V1 POST，不带支付方式：进收银台
	p = base()
	delete(p, "type")
	r = e.post("/submit.php", e.v1Sign(p))
	if r.Status != http.StatusFound {
		t.Fatalf("不带支付方式也应跳转（收银台）：%d %s", r.Status, r.Body)
	}
	if o, _ := e.a.Trade.FindOrder(e.ctx, e.m.ID, "", p["out_trade_no"]); o == nil || o.ChannelID != 0 {
		t.Fatalf("收银台订单此时不应选定通道：%+v", o)
	}

	// V2
	r = e.post("/api/pay/submit", e.v2Sign(base()))
	if r.Status != http.StatusFound || !strings.HasPrefix(r.Header.Get("Location"), "http://pay.test.example/pay/submit/") {
		t.Fatalf("V2 页面跳转支付：%d %s", r.Status, r.Body)
	}
	r = e.get("/api/pay/submit", e.v2Sign(base()))
	if r.Status != http.StatusFound {
		t.Fatalf("V2 页面跳转支付（GET）：%d %s", r.Status, r.Body)
	}

	// 错误：提示页（HTML），不是 JSON，也不跳转
	page := func(r resp, want string) {
		t.Helper()
		if r.Status != 200 || !strings.HasPrefix(r.Header.Get("Content-Type"), "text/html") || !strings.Contains(r.Body, want) || r.Header.Get("Location") != "" {
			t.Fatalf("应渲染含 %q 的提示页：%d %s", want, r.Status, r.Body)
		}
	}
	bad := e.v1Sign(base())
	bad["money"] = "0.01"
	page(e.get("/submit.php", bad), "MD5签名校验失败")
	p = base()
	delete(p, "return_url")
	page(e.get("/submit.php", e.v1Sign(p)), "回调地址(return_url)不能为空")
	p = base()
	p["money"] = "abc"
	page(e.get("/submit.php", e.v1Sign(p)), "金额不合法")
	p = base()
	p["type"] = "wxpay" // 没有可用通道
	page(e.get("/submit.php", e.v1Sign(p)), "")
	p = base()
	p["notify_url"] = "javascript:alert(1)"
	page(e.get("/submit.php", e.v1Sign(p)), "通知地址(notify_url)格式不正确")
	page(e.post("/api/pay/submit", map[string]string{"pid": pidOf(e.m), "money": "1"}), "时间戳")
	// 没有 pid：纯文本提示
	if r := e.get("/submit.php", nil); r.Status != 200 || !strings.Contains(r.Body, "你还未配置支付接口商户") {
		t.Fatalf("缺少 pid：%d %s", r.Status, r.Body)
	}
	// 提示页对内容做了 HTML 转义
	p = base()
	p["out_trade_no"] = "<script>alert(1)</script>"
	if r := e.get("/submit.php", e.v1Sign(p)); strings.Contains(r.Body, "<script>") {
		t.Fatalf("提示页不得原样输出脚本：%s", r.Body)
	}
}

// /mapi.php 的返回形态、参数校验与商户订单号重复的三种情况。
func TestMAPIVariants(t *testing.T) {
	e := newEnv(t)

	// device=jump：只返回平台支付页地址
	p := e.orderParams("5.00")
	p["device"] = "jump"
	r := e.post("/mapi.php", e.v1Sign(p))
	wantCode(t, r, 1, "")
	if want := e.a.Trade.PageURL(e.ctx, "submit", r.str("trade_no")); r.str("payurl") != want {
		t.Fatalf("device=jump 应返回平台支付页地址 %s：%s", want, r.Body)
	}
	// 手机浏览器：跳转地址
	p = e.orderParams("5.00")
	p["device"] = "mobile"
	r = e.post("/mapi.php", e.v1Sign(p))
	wantCode(t, r, 1, "")
	if !strings.HasPrefix(r.str("payurl"), "http") || r.str("qrcode") != "" {
		t.Fatalf("手机端应返回 payurl：%s", r.Body)
	}
	// JSON 请求体
	p = e.orderParams("5.00")
	body := map[string]any{}
	for k, v := range e.v1Sign(p) {
		body[k] = v
	}
	wantCode(t, e.postJSON("/mapi.php", body), 1, "")

	// 参数校验
	for _, c := range []struct {
		mod  func(map[string]string)
		want string
	}{
		{func(p map[string]string) { delete(p, "type") }, "支付方式(type)不能为空"},
		{func(p map[string]string) { delete(p, "out_trade_no") }, "订单号(out_trade_no)不能为空"},
		{func(p map[string]string) { delete(p, "notify_url") }, "通知地址(notify_url)不能为空"},
		{func(p map[string]string) { delete(p, "name") }, "商品名称(name)不能为空"},
		{func(p map[string]string) { delete(p, "money") }, "金额(money)不能为空"},
		{func(p map[string]string) { delete(p, "clientip") }, "用户IP地址(clientip)不能为空"},
		{func(p map[string]string) { p["clientip"] = "not-an-ip" }, "用户IP地址不合法"},
		{func(p map[string]string) { p["out_trade_no"] = "有中文" }, "订单号(out_trade_no)格式不正确"},
		{func(p map[string]string) { p["money"] = "0" }, "金额不合法"},
		{func(p map[string]string) { p["money"] = "-1" }, "金额不合法"},
		{func(p map[string]string) { p["money"] = "1.234" }, "金额不合法"},
		{func(p map[string]string) { p["notify_url"] = "ftp://merchant.example.com/x" }, "通知地址(notify_url)格式不正确"},
		{func(p map[string]string) { p["fee_mode"] = "9" }, "fee_mode"},
		{func(p map[string]string) { p["type"] = "nosuchpay" }, ""},
	} {
		p := e.orderParams("5.00")
		c.mod(p)
		wantCode(t, e.post("/mapi.php", e.v1Sign(p)), -1, c.want)
	}

	// 商户订单号重复
	p = e.orderParams("5.00")
	first := e.post("/mapi.php", e.v1Sign(p))
	wantCode(t, first, 1, "")
	// 1) 未支付、参数一致：复用同一笔
	second := e.post("/mapi.php", e.v1Sign(p))
	wantCode(t, second, 1, "")
	if second.str("trade_no") != first.str("trade_no") {
		t.Fatalf("参数一致的重复下单应复用订单：%s vs %s", second.Body, first.Body)
	}
	// 2) 金额不一致：拒绝
	diff := map[string]string{}
	for k, v := range p {
		diff[k] = v
	}
	diff["money"] = "6.00"
	if r := e.post("/mapi.php", e.v1Sign(diff)); r.code() != -1 {
		t.Fatalf("金额不一致的重复订单号应被拒绝：%s", r.Body)
	}
	// 3) 已支付：拒绝
	if up := e.upstream(first.str("trade_no"), 500); up.Body != "success" {
		t.Fatalf("上游通知：%q", up.Body)
	}
	if r := e.post("/mapi.php", e.v1Sign(p)); r.code() != -1 {
		t.Fatalf("已支付的订单号再次下单应被拒绝：%s", r.Body)
	}
	if n := e.count(`SELECT count(*) FROM orders WHERE merchant_id = $1 AND out_trade_no = $2`, e.m.ID, p["out_trade_no"]); n != 1 {
		t.Fatalf("同一商户订单号只应有 1 笔订单，得到 %d", n)
	}

	// 通道需要买家 openid（网页授权）才能下单：API 拿不到，退回平台支付页地址
	e.needOpenID()
	p = e.orderParams("5.00")
	p["device"] = "wechat"
	r = e.post("/mapi.php", e.v1Sign(p))
	wantCode(t, r, 1, "")
	if want := e.a.Trade.PageURL(e.ctx, "submit", r.str("trade_no")); r.str("payurl") != want {
		t.Fatalf("无法直接发起时应返回平台支付页地址 %s：%s", want, r.Body)
	}
}

func TestV2CreateVariants(t *testing.T) {
	e := newEnv(t)
	create := func(mod func(map[string]string)) resp {
		t.Helper()
		p := e.orderParams("6.00")
		p["method"] = "web"
		mod(p)
		return e.v2("/api/pay/create", p)
	}

	// method=jump
	r := create(func(p map[string]string) { p["method"] = "jump" })
	wantCode(t, r, 0, "")
	wantField(t, r, "pay_type", "jump")
	wantField(t, r, "pay_info", e.a.Trade.PageURL(e.ctx, "submit", r.str("trade_no")))
	if o := e.order(r.str("trade_no")); o.Status != model.OrderUnpaid {
		t.Fatal("method=jump 只建单")
	}

	// method=web 手机端：跳转
	r = create(func(p map[string]string) { p["device"] = "mobile" })
	wantCode(t, r, 0, "")
	wantField(t, r, "pay_type", "jump")

	// 上游返回表单 HTML（如支付宝电脑网站支付）：与易支付一样返回平台支付页地址，不返回 html
	e.exec(`UPDATE channels SET config = $1 WHERE id = $2`, `{"secret":"`+mockSecret+`","submit_result":"html"}`, e.ch.ID)
	e.a.Trade.InvalidateChannels(e.ctx)
	r = create(func(p map[string]string) { p["device"] = "pc" })
	wantCode(t, r, 0, "")
	wantField(t, r, "pay_type", "jump")
	wantField(t, r, "pay_info", e.a.Trade.PageURL(e.ctx, "submit", r.str("trade_no")))
	e.exec(`UPDATE channels SET config = $1 WHERE id = $2`, `{"secret":"`+mockSecret+`"}`, e.ch.ID)
	e.a.Trade.InvalidateChannels(e.ctx)

	// method=scan：付款码支付，不传 type 时按付款码前缀识别；同步支付成功并入账
	r = create(func(p map[string]string) {
		p["method"], p["auth_code"] = "scan", "281234567890123456"
		delete(p, "type")
	})
	wantCode(t, r, 0, "")
	wantField(t, r, "pay_type", "scan")
	var info map[string]any
	if err := json.Unmarshal([]byte(r.str("pay_info")), &info); err != nil {
		t.Fatalf("付款码支付的 pay_info 应为 JSON 字符串：%s", r.Body)
	}
	if info["trade_no"] != r.str("trade_no") || info["type"] != "alipay" || info["money"] != "6.00" || info["api_trade_no"] == "" {
		t.Fatalf("pay_info 内容不正确：%v", info)
	}
	if o := e.order(r.str("trade_no")); o.Status != model.OrderPaid || e.balance(e.m.ID) != 594 {
		t.Fatalf("付款码支付成功应立即入账 5.94：status=%d 余额=%s", o.Status, e.balance(e.m.ID))
	}
	// 上游明确失败：-2（通道错误）
	r = create(func(p map[string]string) { p["method"], p["auth_code"] = "scan", "fail-281234567890" })
	if r.code() != -2 {
		t.Fatalf("上游拒绝付款码应返回 -2：%s", r.Body)
	}

	// 参数校验
	wantCode(t, create(func(p map[string]string) { delete(p, "method") }), -1, "接口类型(method)不能为空")
	wantCode(t, create(func(p map[string]string) { p["method"] = "telepathy" }), -1, "接口类型(method)不正确")
	wantCode(t, create(func(p map[string]string) { p["method"] = "scan" }), -1, "auth_code")
	wantCode(t, create(func(p map[string]string) { p["method"], p["auth_code"] = "scan", "99xxxx"; delete(p, "type") }), -1, "未知的付款码类型")
	wantCode(t, create(func(p map[string]string) { p["method"] = "jsapi" }), -1, "sub_openid")
	wantCode(t, create(func(p map[string]string) { delete(p, "clientip") }), -1, "clientip")
	wantCode(t, create(func(p map[string]string) { delete(p, "type") }), -1, "支付方式(type)不能为空")

	// 关闭订单：未支付可关（幂等），已关闭的订单号不能再下单；已支付不可关
	p := e.orderParams("6.00")
	p["method"] = "web"
	r = e.v2("/api/pay/create", p)
	wantCode(t, r, 0, "")
	tradeNo := r.str("trade_no")
	for i := 0; i < 2; i++ {
		wantCode(t, e.v2("/api/pay/close", map[string]string{"trade_no": tradeNo}), 0, "订单关闭成功")
	}
	if !e.order(tradeNo).IsClosed() {
		t.Fatal("订单应已关闭")
	}
	if r := e.v2("/api/pay/create", p); r.code() != -1 {
		t.Fatalf("已关闭的订单号不能再次下单：%s", r.Body)
	}
	// 关闭后上游才通知到账（买家卡在关单前付了款）：钱已经收了，照常入账
	before := e.balance(e.m.ID)
	if up := e.upstream(tradeNo, 600); up.Body != "success" {
		t.Fatalf("关单后的到账通知：%q", up.Body)
	}
	if e.balance(e.m.ID) != before+594 || e.order(tradeNo).Status != model.OrderPaid {
		t.Fatalf("关单后到账的订单应入账：余额 %s", e.balance(e.m.ID))
	}
	if r := e.v2("/api/pay/close", map[string]string{"trade_no": tradeNo}); r.code() != -1 {
		t.Fatalf("已支付的订单不能关闭：%s", r.Body)
	}
	wantCode(t, e.v2("/api/pay/close", map[string]string{"trade_no": "20990101000000000000"}), -1, "订单号不存在")
	// 不能操作别的商户的订单
	other := newOtherMerchantOrder(t, e)
	wantCode(t, e.v2("/api/pay/query", map[string]string{"trade_no": other}), -1, "订单号不存在")
	wantCode(t, e.v2("/api/pay/close", map[string]string{"trade_no": other}), -1, "订单号不存在")
	wantCode(t, e.v2("/api/pay/refund", map[string]string{"trade_no": other, "money": "1.00", "out_refund_no": "X1"}), -1, "")

	// 通道需要买家 openid：method=web 退回平台支付页；method=jsapi 带了 sub_openid 则直接返回调起参数
	e.needOpenID()
	r = create(func(p map[string]string) { p["device"] = "wechat" })
	wantCode(t, r, 0, "")
	wantField(t, r, "pay_type", "jump")
	wantField(t, r, "pay_info", e.a.Trade.PageURL(e.ctx, "submit", r.str("trade_no")))
	r = create(func(p map[string]string) {
		p["method"], p["sub_openid"], p["device"] = "jsapi", "o-test-openid-0001", "wechat"
	})
	wantCode(t, r, 0, "")
	wantField(t, r, "pay_type", "jsapi")
	if !json.Valid([]byte(r.str("pay_info"))) {
		t.Fatalf("jsapi 的 pay_info 应为 JSON 字符串：%s", r.Body)
	}
}

// newOtherMerchantOrder 用另一个商户建一笔已支付订单，返回平台订单号。
func newOtherMerchantOrder(t *testing.T, e *env) string {
	t.Helper()
	om := e.merchant()
	p := e.orderParams("9.00")
	p["pid"] = pidOf(om)
	p["sign"] = merchantMD5(p, testutil.TestAPIKey)
	p["sign_type"] = "MD5"
	r := e.post("/mapi.php", p)
	wantCode(t, r, 1, "")
	if up := e.upstream(r.str("trade_no"), 900); up.Body != "success" {
		t.Fatalf("上游通知：%q", up.Body)
	}
	return r.str("trade_no")
}

// /api.php 的凭据校验与各 act。
func TestAPIPHP(t *testing.T) {
	e := newEnv(t)
	rsaOnly := e.merchant(func(m *model.Merchant) { m.KeyType = model.KeyTypeRSAOnly })
	noRefund := e.merchant(func(m *model.Merchant) { m.RefundEnabled = false })

	wantCode(t, e.get("/api.php", map[string]string{"act": "query", "pid": pidOf(e.m), "key": "wrong"}), -3, "商户密钥错误")
	wantCode(t, e.get("/api.php", map[string]string{"act": "query", "pid": pidOf(e.m)}), -3, "商户密钥错误")
	wantCode(t, e.get("/api.php", map[string]string{"act": "query", "pid": "99999999", "key": testutil.TestAPIKey}), -3, "商户ID不存在")
	wantCode(t, e.get("/api.php", map[string]string{"act": "query", "key": testutil.TestAPIKey}), -3, "商户ID不存在")
	wantCode(t, e.get("/api.php", map[string]string{"act": "query", "pid": pidOf(rsaOnly), "key": testutil.TestAPIKey}), -3, "仅RSA")
	// 错误应答里不得带出真实密钥
	if r := e.get("/api.php", map[string]string{"act": "query", "pid": pidOf(e.m), "key": "wrong"}); strings.Contains(r.Body, testutil.TestAPIKey) {
		t.Fatal("错误应答泄露了商户密钥")
	}

	// order
	wantCode(t, e.api(http.MethodGet, "order", nil), -4, "订单号不能为空")
	wantCode(t, e.api(http.MethodGet, "order", map[string]string{"trade_no": "20990101000000000000"}), -1, "订单号不存在")
	other := newOtherMerchantOrder(t, e)
	wantCode(t, e.api(http.MethodGet, "order", map[string]string{"trade_no": other}), -1, "订单号不存在")

	// orders：分页
	e.noOrderLimit()
	var nos []string
	for i := 0; i < 12; i++ {
		r := e.post("/mapi.php", e.v1Sign(e.orderParams("1.00")))
		wantCode(t, r, 1, "")
		nos = append(nos, r.str("trade_no"))
	}
	l := e.api(http.MethodGet, "orders", nil)
	if rows := l.list("data"); len(rows) != 10 || rows[0]["trade_no"] != nos[11] {
		t.Fatalf("默认返回最新的 10 条：%s", l.Body)
	}
	l = e.api(http.MethodGet, "orders", map[string]string{"limit": "5", "page": "3"})
	if rows := l.list("data"); len(rows) != 2 || rows[1]["trade_no"] != nos[0] {
		t.Fatalf("第 3 页应剩 2 条：%s", l.Body)
	}
	l = e.api(http.MethodGet, "orders", map[string]string{"limit": "1000"})
	if rows := l.list("data"); len(rows) != 12 {
		t.Fatalf("limit 上限 50：%d", len(rows))
	}
	row := l.list("data")[0]
	for _, k := range []string{"trade_no", "out_trade_no", "type", "pid", "addtime", "endtime", "name", "money", "param", "buyer", "status"} {
		if _, ok := row[k]; !ok {
			t.Fatalf("订单行缺少字段 %s：%v", k, row)
		}
	}

	// settle
	wantCode(t, e.api(http.MethodGet, "settle", nil), -1, "查询结算记录失败")
	testutil.NewSettlement(t, e.a.Pool, e.m.ID, 12345)
	s := e.api(http.MethodGet, "settle", nil)
	wantCode(t, s, 1, "查询结算记录成功")
	if rows := s.list("data"); len(rows) != 1 || rows[0]["money"] != "123.45" || rows[0]["realmoney"] != "123.45" {
		t.Fatalf("结算记录：%s", s.Body)
	}

	// refund
	wantCode(t, e.api(http.MethodGet, "refund", map[string]string{"trade_no": nos[0], "money": "1.00"}), -1, "POST")
	wantCode(t, e.api(http.MethodPost, "refund", map[string]string{"money": "1.00"}), -4, "订单号不能为空")
	wantCode(t, e.api(http.MethodPost, "refund", map[string]string{"trade_no": nos[0], "money": "abc"}), -1, "金额输入错误")
	wantCode(t, e.api(http.MethodPost, "refund", map[string]string{"trade_no": nos[0], "money": "1.00"}), -1, "") // 未支付
	wantCode(t, e.api(http.MethodPost, "refund", map[string]string{"trade_no": other, "money": "1.00"}), -1, "")  // 别人的订单
	wantCode(t, e.post("/api.php?act=refund", map[string]string{"pid": pidOf(noRefund), "key": testutil.TestAPIKey, "trade_no": nos[0], "money": "1.00"}), -2, "未开启订单退款")
	if e.balance(e.m.ID) != 0 {
		t.Fatalf("失败的退款不得动账：%s", e.balance(e.m.ID))
	}

	// 上游退款处理中：仍返回成功码并说明，之后由同步任务收敛
	e.exec(`UPDATE channels SET config = $1 WHERE id = $2`, `{"secret":"`+mockSecret+`","refund_result":"processing"}`, e.ch.ID)
	e.a.Trade.InvalidateChannels(e.ctx)
	e.upstream(nos[1], 100)
	r := e.api(http.MethodPost, "refund", map[string]string{"trade_no": nos[1], "money": "0.40"})
	wantCode(t, r, 0, "处理中")
	if bal := e.balance(e.m.ID); bal != 59 {
		t.Fatalf("处理中的退款已预扣：应为 0.99-0.40=0.59，得到 %s", bal)
	}
	v2 := e.v2("/api/pay/refund", map[string]string{"trade_no": nos[1], "money": "0.10", "out_refund_no": "RP-1"})
	wantCode(t, v2, 0, "处理中")
	rq := e.v2("/api/pay/refundquery", map[string]string{"out_refund_no": "RP-1"})
	wantCode(t, rq, 0, "退款处理中")
	wantField(t, rq, "status", "0")
	if _, err := e.a.Trade.RefundSync(e.ctx, v2.str("refund_no")); err != nil {
		t.Fatal(err)
	}
	rq = e.v2("/api/pay/refundquery", map[string]string{"out_refund_no": "RP-1"})
	wantField(t, rq, "status", "1")

	// 上游退款异常（资金已扣出、没退到买家）：平台内部转为异常待人工，对外一律按处理中返回
	e.exec(`UPDATE channels SET config = $1 WHERE id = $2`, `{"secret":"`+mockSecret+`","refund_result":"abnormal"}`, e.ch.ID)
	e.a.Trade.InvalidateChannels(e.ctx)
	wantCode(t, e.api(http.MethodPost, "refund", map[string]string{"trade_no": nos[1], "money": "0.10"}), 0, "处理中")
	v2 = e.v2("/api/pay/refund", map[string]string{"trade_no": nos[1], "money": "0.10", "out_refund_no": "RP-A"})
	wantCode(t, v2, 0, "处理中")
	rq = e.v2("/api/pay/refundquery", map[string]string{"out_refund_no": "RP-A"})
	wantCode(t, rq, 0, "退款处理中")
	wantField(t, rq, "status", "0")

	// 上游退款明确失败：-2，余额补回
	e.exec(`UPDATE channels SET config = $1 WHERE id = $2`, `{"secret":"`+mockSecret+`","refund_result":"fail"}`, e.ch.ID)
	e.a.Trade.InvalidateChannels(e.ctx)
	before := e.balance(e.m.ID)
	r = e.v2("/api/pay/refund", map[string]string{"trade_no": nos[1], "money": "0.10", "out_refund_no": "RP-2"})
	if r.code() != -2 || !strings.Contains(r.msg(), "退款失败") {
		t.Fatalf("上游退款失败应返回 -2：%s", r.Body)
	}
	if e.balance(e.m.ID) != before {
		t.Fatalf("退款失败后余额应补回：%s != %s", e.balance(e.m.ID), before)
	}
	// 用同一个退款单号重试已失败的退款：明确告知失败，不会悄悄再退
	r = e.v2("/api/pay/refund", map[string]string{"trade_no": nos[1], "money": "0.10", "out_refund_no": "RP-2"})
	wantCode(t, r, -1, "退款失败")
	rq = e.v2("/api/pay/refundquery", map[string]string{"out_refund_no": "RP-2"})
	wantCode(t, rq, 0, "退款失败")
	wantField(t, rq, "status", "0")
	e.verifyLedger(e.m.ID)
}

func TestMerchantInfoAndOrders(t *testing.T) {
	e := newEnv(t)
	e.noOrderLimit()
	var nos []string
	for i := 0; i < 3; i++ {
		r := e.post("/mapi.php", e.v1Sign(e.orderParams("20.00")))
		wantCode(t, r, 1, "")
		nos = append(nos, r.str("trade_no"))
	}
	e.upstream(nos[0], 2000)
	e.upstream(nos[1], 2000)

	info := e.v2("/api/merchant/info", nil)
	wantCode(t, info, 0, "")
	for k, v := range map[string]string{
		"pid": pidOf(e.m), "status": "1", "pay_status": "1", "settle_status": "1", "money": "39.60",
		"settle_type": "1", "settle_account": e.m.SettleAccount, "settle_name": "测试商户",
		"order_num": "3", "order_num_today": "2", "order_num_lastday": "0", "order_money_today": "40.00", "order_money_lastday": "0.00",
	} {
		wantField(t, info, k, v)
	}
	if strings.Contains(info.Body, testutil.TestAPIKey) {
		t.Fatal("商户信息不得返回密钥")
	}

	// 订单列表：含数组的响应，签名只覆盖标量字段
	l := e.v2("/api/merchant/orders", nil)
	wantCode(t, l, 0, "")
	if rows := l.list("data"); len(rows) != 3 || rows[0]["trade_no"] != nos[2] {
		t.Fatalf("订单列表：%s", l.Body)
	}
	l = e.v2("/api/merchant/orders", map[string]string{"status": "1", "limit": "1", "offset": "1"})
	if rows := l.list("data"); len(rows) != 1 || rows[0]["trade_no"] != nos[0] {
		t.Fatalf("按状态过滤 + 偏移：%s", l.Body)
	}
	l = e.v2("/api/merchant/orders", map[string]string{"status": "0"})
	if rows := l.list("data"); len(rows) != 1 || rows[0]["trade_no"] != nos[2] {
		t.Fatalf("未支付订单：%s", l.Body)
	}
	wantCode(t, e.v2("/api/merchant/orders", map[string]string{"status": "9"}), -1, "status")
}

// 限速：按 IP（未验签即生效）与按商户（验签通过后才计数）。
func TestRateLimit(t *testing.T) {
	e := newEnv(t)

	// 按商户：伪造的请求（验签不过）不消耗商户额度
	e.setConf(sysconf.KeyAPILimitPIDPerMinute, "2")
	for i := 0; i < 6; i++ {
		wantCode(t, e.post("/api/pay/query", map[string]string{"pid": pidOf(e.m), "trade_no": "1", "timestamp": "1", "sign": "x"}), -3, "")
	}
	for i := 0; i < 2; i++ {
		wantCode(t, e.v2("/api/merchant/info", nil), 0, "")
	}
	wantCode(t, e.v2("/api/merchant/info", nil), -1, "请求过于频繁")
	e.setConf(sysconf.KeyAPILimitPIDPerMinute, "0")
	wantCode(t, e.v2("/api/merchant/info", nil), 0, "")

	// 密钥接口：单独、更严格的按 IP 限速
	e.setConf(sysconf.KeyAPIKeyLimitIPPerMinute, "3")
	for i := 0; i < 3; i++ {
		wantCode(t, e.get("/api.php", map[string]string{"act": "query", "pid": pidOf(e.m), "key": "guess" + strconv.Itoa(i)}), -3, "")
	}
	r := e.get("/api.php", map[string]string{"act": "query", "pid": pidOf(e.m), "key": testutil.TestAPIKey})
	if r.Status != http.StatusTooManyRequests || r.code() != -1 || r.Header.Get("Retry-After") == "" {
		t.Fatalf("超出限速应返回 429：%d %s", r.Status, r.Body)
	}
	// 不影响其它接口
	wantCode(t, e.v2("/api/merchant/info", nil), 0, "")

	// 按 IP
	e.setConf(sysconf.KeyAPILimitIPPerMinute, "4")
	var limited int
	for i := 0; i < 8; i++ {
		if r := e.post("/mapi.php", map[string]string{"pid": "1"}); r.Status == http.StatusTooManyRequests {
			limited++
		}
	}
	if limited == 0 {
		t.Fatal("按 IP 限速未生效")
	}
	if r := e.get("/submit.php", map[string]string{"pid": "1"}); r.Status != http.StatusTooManyRequests || !strings.HasPrefix(r.Header.Get("Content-Type"), "text/html") {
		t.Fatalf("页面接口超限应返回 429 的提示页：%d %s", r.Status, r.Body)
	}
	// 上游通知不限速
	if r := e.postValues("/pay/notify/20990101000000000000", nil); r.Status == http.StatusTooManyRequests {
		t.Fatal("上游通知不应被限速")
	}
}

func TestTransferAPI(t *testing.T) {
	e := newEnv(t, func(m *model.Merchant) { m.TransferEnabled = true })
	plain := e.merchant(func(m *model.Merchant) { _, m.PublicKey = merchantKey(t) })

	// 管理员未开启
	wantCode(t, e.v2("/api/transfer/balance", nil), -1, "未开启代付")
	e.setConf(sysconf.KeyTransferOpen, "1")
	// 商户未开通
	p := map[string]string{"pid": pidOf(plain), "timestamp": strconv.FormatInt(time.Now().Unix(), 10)}
	p["sign"] = merchantRSASign(t, p, e.priv)
	wantCode(t, e.post("/api/transfer/balance", p), -1, "商户未开启代付")

	e.give(e.m.ID, 10000)
	b := e.v2("/api/transfer/balance", nil)
	wantCode(t, b, 0, "")
	wantField(t, b, "available_money", "100.00")
	if b.str("transfer_rate") == "" {
		t.Fatalf("应返回代付费率：%s", b.Body)
	}

	// 参数校验
	sub := func(mod func(map[string]string)) resp {
		t.Helper()
		p := map[string]string{"type": "alipay", "account": "payee@example.com", "name": "张三", "money": "20.00", "out_biz_no": "TB" + testutil.NewNo(), "remark": "货款"}
		mod(p)
		return e.v2("/api/transfer/submit", p)
	}
	wantCode(t, sub(func(p map[string]string) { delete(p, "type") }), -1, "type")
	wantCode(t, sub(func(p map[string]string) { delete(p, "account") }), -1, "account")
	wantCode(t, sub(func(p map[string]string) { delete(p, "money") }), -1, "money")
	wantCode(t, sub(func(p map[string]string) { p["type"] = "paypal" }), -1, "type参数错误")
	wantCode(t, sub(func(p map[string]string) { p["money"] = "abc" }), -1, "金额")
	wantCode(t, sub(func(p map[string]string) { p["out_biz_no"] = "有中文" }), -1, "交易号")
	if e.balance(e.m.ID) != 10000 {
		t.Fatal("参数校验失败不得动账")
	}

	// 成功
	var outBizNo string
	r := sub(func(p map[string]string) { outBizNo = p["out_biz_no"] })
	if r.code() != 0 && strings.Contains(r.msg(), model.ErrNotImplemented.Msg) {
		t.Skip("代付服务尚未实现")
	}
	wantCode(t, r, 0, "转账成功")
	for k, v := range map[string]string{"out_biz_no": outBizNo, "status": "1", "amount": "20.00", "remark": "货款"} {
		wantField(t, r, k, v)
	}
	bizNo := r.str("biz_no")
	if bizNo == "" || r.str("cost_money") == "" || r.str("paydate") == "" {
		t.Fatalf("代付成功应返回 biz_no / cost_money / paydate：%s", r.Body)
	}
	if bal := e.balance(e.m.ID); bal != 8000 {
		t.Fatalf("代付 20.00（免手续费）后余额应为 80.00，得到 %s", bal)
	}
	// 查询（两种单号）
	for _, by := range []map[string]string{{"biz_no": bizNo}, {"out_biz_no": outBizNo}} {
		q := e.v2("/api/transfer/query", by)
		wantCode(t, q, 0, "转账成功")
		wantField(t, q, "biz_no", bizNo)
		wantField(t, q, "status", "1")
		wantField(t, q, "amount", "20.00")
	}
	wantCode(t, e.v2("/api/transfer/query", nil), -1, "转账交易号不能为空")
	wantCode(t, e.v2("/api/transfer/query", map[string]string{"out_biz_no": "nope"}), -1, "")

	// 上游明确失败：返回失败，余额退回
	r = sub(func(p map[string]string) { p["account"] = "fail@example.com" })
	if r.code() != -1 && r.code() != -2 {
		t.Fatalf("上游失败的代付应返回失败码：%s", r.Body)
	}
	if bal := e.balance(e.m.ID); bal != 8000 {
		t.Fatalf("代付失败后余额应退回 80.00，得到 %s", bal)
	}
	// 余额不足
	r = sub(func(p map[string]string) { p["money"] = "90.00" })
	if r.code() >= 0 {
		t.Fatalf("余额不足应被拒绝：%s", r.Body)
	}
	b = e.v2("/api/transfer/balance", nil)
	wantField(t, b, "available_money", "80.00")
	e.verifyLedger(e.m.ID)
}
