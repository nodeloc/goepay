package trade_test

import (
	"crypto/md5"
	"encoding/hex"
	"net/url"
	"sort"
	"strings"
	"testing"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/trade"
	"github.com/nodeloc/goepay/internal/sign"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
)

func TestFreezeUnfreeze(t *testing.T) {
	e := newEnv(t, func(c *model.Channel) { c.RateBP = 9800 })
	o := e.paid(10000) // 商户实收 98.00

	if err := e.a.Trade.Freeze(e.ctx, o.TradeNo); err != nil {
		t.Fatal(err)
	}
	if e.getOrder(o.TradeNo).Status != model.OrderFrozen || e.balance() != 0 {
		t.Fatalf("冻结应扣回商户金额：%s", e.balance())
	}
	wantBiz(t, e.a.Trade.Freeze(e.ctx, o.TradeNo), 422) // 不能重复冻结
	if err := e.a.Trade.Unfreeze(e.ctx, o.TradeNo); err != nil {
		t.Fatal(err)
	}
	if e.getOrder(o.TradeNo).Status != model.OrderPaid || e.balance() != 9800 {
		t.Fatalf("解冻应退回金额：%s", e.balance())
	}
	wantBiz(t, e.a.Trade.Unfreeze(e.ctx, o.TradeNo), 422)

	// 冻结期间部分退款：不扣余额，订单保持冻结；解冻只退回 实收 − 已退
	if err := e.a.Trade.Freeze(e.ctx, o.TradeNo); err != nil {
		t.Fatal(err)
	}
	rf, err := e.refund(o.TradeNo, 3000, "", byAdmin)
	if err != nil || rf.DeductAmount != 0 || e.getOrder(o.TradeNo).Status != model.OrderFrozen || e.balance() != 0 {
		t.Fatalf("冻结订单退款不扣余额：%v %+v", err, rf)
	}
	if err := e.a.Trade.Unfreeze(e.ctx, o.TradeNo); err != nil {
		t.Fatal(err)
	}
	if cur := e.getOrder(o.TradeNo); cur.Status != model.OrderRefunded || e.balance() != 6800 {
		t.Fatalf("解冻后应为已退款，退回 68.00：%+v 余额 %s", cur, e.balance())
	}

	// 冻结期间全额退款：订单终结为已退款，不能再解冻
	o2 := e.paid(10000)
	bal := e.balance()
	if err := e.a.Trade.Freeze(e.ctx, o2.TradeNo); err != nil {
		t.Fatal(err)
	}
	if _, err := e.refund(o2.TradeNo, 0, "", byAdmin); err != nil {
		t.Fatal(err)
	}
	if cur := e.getOrder(o2.TradeNo); cur.Status != model.OrderRefunded || e.balance() != bal-9800 {
		t.Fatalf("冻结订单全额退款后应终结：%+v", cur)
	}
	wantBiz(t, e.a.Trade.Unfreeze(e.ctx, o2.TradeNo), 422)

	// 未支付的订单不能冻结
	wantBiz(t, e.a.Trade.Freeze(e.ctx, e.order(100).TradeNo), 422)
	wantBiz(t, e.a.Trade.Freeze(e.ctx, "2020010100000000001"), 404)
	e.verifyLedger()
}

func TestCloseAndExpire(t *testing.T) {
	e := newEnv(t)
	o := e.order(100)
	wantBiz(t, e.a.Trade.Close(e.ctx, newMerchant(e), o.TradeNo), 404) // 不是自己的订单
	if err := e.a.Trade.Close(e.ctx, e.m.ID, o.TradeNo); err != nil {
		t.Fatal(err)
	}
	if err := e.a.Trade.Close(e.ctx, e.m.ID, o.TradeNo); err != nil {
		t.Fatalf("重复关闭应视为成功：%v", err)
	}
	wantBiz(t, e.a.Trade.Close(e.ctx, e.m.ID, e.paid(100).TradeNo), 422)

	// 超时关闭
	x, y := e.order(100), e.order(100)
	e.exec(`UPDATE orders SET expire_at = now() - interval '1 minute' WHERE trade_no = $1`, x.TradeNo)
	n, err := e.a.Trade.CloseExpired(e.ctx, 100)
	if err != nil || n != 1 {
		t.Fatalf("应关闭 1 笔超时订单：%d %v", n, err)
	}
	if !e.getOrder(x.TradeNo).IsClosed() || e.getOrder(y.TradeNo).IsClosed() {
		t.Fatal("只应关闭超时的订单")
	}
}

func TestNotifyParamsSignatures(t *testing.T) {
	e := newEnv(t)

	// V1：商户密钥 MD5
	o := e.paid(1050, func(in *trade.CreateOrderInput) { in.Param = "k=v&x=1" })
	v, err := e.a.Trade.NotifyParams(e.ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	if v.Get("sign_type") != "MD5" || v.Get("trade_status") != "TRADE_SUCCESS" || v.Get("money") != "10.50" ||
		v.Get("pid") != itoa(e.m.ID) || v.Get("type") != "alipay" || v.Get("param") != "k=v&x=1" ||
		v.Get("trade_no") != o.TradeNo || v.Get("out_trade_no") != o.OutTradeNo || v.Get("name") != "测试商品" {
		t.Fatalf("V1 回调字段不正确：%v", v)
	}
	if v.Has("timestamp") || v.Has("api_trade_no") || v.Has("buyer") {
		t.Fatalf("V1 回调不应包含 V2 字段：%v", v)
	}
	if got := merchantMD5(v, testutil.TestAPIKey); got != v.Get("sign") {
		t.Fatalf("商户侧按协议计算的 MD5 签名不一致：%s vs %s", got, v.Get("sign"))
	}
	// 没有 param 时不带该字段
	o0 := e.paid(100)
	v0, _ := e.a.Trade.NotifyParams(e.ctx, o0)
	if v0.Has("param") {
		t.Fatal("param 为空时不应出现在回调里")
	}

	// V2：平台 RSA 私钥
	o2 := e.paid(200, func(in *trade.CreateOrderInput) { in.SignVersion = model.SignV2 })
	v2, err := e.a.Trade.NotifyParams(e.ctx, o2)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"pid", "trade_no", "out_trade_no", "api_trade_no", "type", "trade_status", "addtime", "endtime", "name", "money", "buyer", "timestamp", "sign"} {
		if v2.Get(k) == "" {
			t.Fatalf("V2 回调缺少字段 %s：%v", k, v2)
		}
	}
	pub, err := sign.ParsePublicKey(e.a.Conf.PlatformPublicKey(e.ctx))
	if err != nil {
		t.Fatal(err)
	}
	if v2.Get("sign_type") != "RSA" || !sign.VerifyRSA(sign.FromValues(v2), pub, v2.Get("sign")) {
		t.Fatalf("V2 回调签名验证失败：%v", v2)
	}

	// 未支付的订单不能生成回调参数（trade_status 固定为成功）
	_, err = e.a.Trade.NotifyParams(e.ctx, e.order(100))
	wantBiz(t, err, 422)

	// 同步跳转地址：已支付带签名参数；未支付只给原地址；return_url 已有查询串时用 & 连接
	u, err := e.a.Trade.MerchantReturnURL(e.ctx, o)
	if err != nil || !strings.HasPrefix(u, "https://merchant.example.com/return?") || !strings.Contains(u, "sign=") {
		t.Fatalf("同步跳转地址：%v %s", err, u)
	}
	un := e.order(100, func(in *trade.CreateOrderInput) { in.ReturnURL = "https://merchant.example.com/r?a=1" })
	if u, _ := e.a.Trade.MerchantReturnURL(e.ctx, un); u != "https://merchant.example.com/r?a=1" {
		t.Fatalf("未支付订单应返回原始 return_url：%s", u)
	}
	pd, _ := e.a.Trade.MarkPaid(e.ctx, un.TradeNo, paidInfo(100))
	if u, _ := e.a.Trade.MerchantReturnURL(e.ctx, pd); !strings.HasPrefix(u, "https://merchant.example.com/r?a=1&") {
		t.Fatalf("已有查询串时应用 & 连接：%s", u)
	}
	parsed, _ := url.Parse(u)
	if got := merchantMD5(parsed.Query(), testutil.TestAPIKey); got != parsed.Query().Get("sign") {
		t.Fatal("同步跳转参数的签名不正确")
	}
}

func TestRenotify(t *testing.T) {
	e := newEnv(t)
	o := e.paid(100)
	task, _ := store.NotifyTaskGetByTradeNo(e.ctx, e.a.Pool, o.TradeNo)
	if _, err := store.NotifyTaskAbandon(e.ctx, e.a.Pool, task.ID, task.NextAt, e.a.Now(), 500, "x"); err != nil {
		t.Fatal(err)
	}
	if err := e.a.Trade.Renotify(e.ctx, o.TradeNo); err != nil {
		t.Fatal(err)
	}
	if task, _ = store.NotifyTaskGetByTradeNo(e.ctx, e.a.Pool, o.TradeNo); task.Status != model.NotifyPending {
		t.Fatalf("重发后任务应回到待投递：%+v", task)
	}
	wantBiz(t, e.a.Trade.Renotify(e.ctx, e.order(100).TradeNo), 422) // 未支付
	wantBiz(t, e.a.Trade.Renotify(e.ctx, "2020010100000000001"), 404)
}

func TestPageTokens(t *testing.T) {
	e := newEnv(t)
	tok := e.a.Trade.PageToken("2025010112000012345")
	if !e.a.Trade.VerifyPageToken("2025010112000012345", tok) || e.a.Trade.VerifyPageToken("2025010112000012346", tok) {
		t.Fatal("页面令牌校验不正确")
	}
	u := e.a.Trade.PageURL(e.ctx, trade.PageSubmit, "2025010112000012345")
	if u != "http://pay.test.example/pay/submit/2025010112000012345/"+tok {
		t.Fatalf("页面地址形状变了：%s", u)
	}
	if got := e.a.Trade.UpstreamNotifyURL(e.ctx, "T1"); got != "http://pay.test.example/pay/notify/T1" {
		t.Fatalf("上游通知地址形状变了：%s", got)
	}
}

// merchantMD5 是「商户侧」按协议文档独立实现的 MD5 签名（不依赖平台的 sign 包）：
// 去掉 sign、sign_type 与空值，按参数名升序拼成 a=b&c=d，末尾直接拼接商户密钥后取 MD5 小写。
func merchantMD5(v url.Values, key string) string {
	keys := make([]string, 0, len(v))
	for k := range v {
		if k == "sign" || k == "sign_type" || v.Get(k) == "" {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+v.Get(k))
	}
	sum := md5.Sum([]byte(strings.Join(parts, "&") + key))
	return hex.EncodeToString(sum[:])
}
