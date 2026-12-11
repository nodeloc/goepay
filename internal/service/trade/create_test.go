package trade_test

import (
	"strings"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/service/trade"
	"github.com/nodeloc/goepay/internal/store"
)

func TestCreateOrderBasics(t *testing.T) {
	e := newEnv(t)
	o := e.order(1234, func(in *trade.CreateOrderInput) { in.Param = "p=1&q=2" })
	if len(o.TradeNo) != 19 || o.Status != model.OrderUnpaid || o.ChannelID != e.ch.ID || o.PayTypeID == 0 {
		t.Fatalf("订单不正确：%+v", o)
	}
	if o.PayAmount != 1234 || o.MerchantAmount != 1234 || o.ExpireAt == nil || o.Domain != "merchant.example.com" {
		t.Fatalf("金额 / 过期时间 / 域名不正确：%+v", o)
	}
	if got := e.getOrder(o.TradeNo); got.Param != "p=1&q=2" || got.ClientIP != "203.0.113.10" {
		t.Fatalf("落库内容不正确：%+v", got)
	}

	// 商品名超过 127 字节：按 UTF-8 边界截断
	long := e.order(100, func(in *trade.CreateOrderInput) { in.Name = strings.Repeat("商品", 40) })
	if len(long.Name) > 127 || !strings.HasPrefix(long.Name, "商品") || len(long.Name)%3 != 0 {
		t.Fatalf("商品名截断不正确：%d 字节", len(long.Name))
	}
}

func TestCreateOrderDuplicateOutTradeNo(t *testing.T) {
	e := newEnv(t)
	in := e.input(1000)
	first, err := e.a.Trade.CreateOrder(e.ctx, in)
	if err != nil {
		t.Fatal(err)
	}

	// ① 未支付且金额一致：返回原订单
	again, err := e.a.Trade.CreateOrder(e.ctx, in)
	if err != nil || again.TradeNo != first.TradeNo {
		t.Fatalf("重复提交应返回原订单：%v %+v", err, again)
	}

	// ② 金额不一致：409
	diff := in
	diff.Amount = 2000
	_, err = e.a.Trade.CreateOrder(e.ctx, diff)
	wantBiz(t, err, 409)

	// ③ 已支付：ErrOrderPaid
	if _, err := e.a.Trade.MarkPaid(e.ctx, first.TradeNo, channel.PaidInfo{APITradeNo: "A", Amount: 1000}); err != nil {
		t.Fatal(err)
	}
	_, err = e.a.Trade.CreateOrder(e.ctx, in)
	wantBiz(t, err, model.CodeOrderPaid)

	// 其它商户可以使用相同的商户订单号
	other := e.input(1000)
	other.OutTradeNo = in.OutTradeNo
	m2 := newMerchant(e)
	other.MerchantID = m2
	if _, err := e.a.Trade.CreateOrder(e.ctx, other); err != nil {
		t.Fatalf("不同商户的订单号互不影响：%v", err)
	}

	n, err := store.OrderCountByMerchant(e.ctx, e.a.Pool, e.m.ID)
	if err != nil || n != 1 {
		t.Fatalf("同一商户订单号只应有一笔订单：%d %v", n, err)
	}
}

func TestCreateOrderDuplicateEdgeCases(t *testing.T) {
	e := newEnv(t)
	e.channel(func(c *model.Channel) { c.PayTypeID = 2 }) // 微信通道

	// 参数有变化：409
	in := e.input(1000)
	if _, err := e.a.Trade.CreateOrder(e.ctx, in); err != nil {
		t.Fatal(err)
	}
	changed := in
	changed.NotifyURL = "https://evil.example.com/notify"
	_, err := e.a.Trade.CreateOrder(e.ctx, changed)
	wantBiz(t, err, 409)

	// 已选定支付方式后换支付方式：409（订单可能已提交给原通道）
	sw := in
	sw.PayType = "wxpay"
	_, err = e.a.Trade.CreateOrder(e.ctx, sw)
	wantBiz(t, err, 409)

	// 收银台订单（未选支付方式）再次带支付方式提交：补上选路
	cash := e.input(1000, func(in *trade.CreateOrderInput) { in.PayType = "" })
	c1, err := e.a.Trade.CreateOrder(e.ctx, cash)
	if err != nil || c1.PayTypeID != 0 || c1.ChannelID != 0 || c1.PayAmount != 0 {
		t.Fatalf("收银台订单不应选路：%v %+v", err, c1)
	}
	cash.PayType = "wxpay"
	c2, err := e.a.Trade.CreateOrder(e.ctx, cash)
	if err != nil || c2.TradeNo != c1.TradeNo || c2.PayTypeID != 2 || c2.PayAmount != 1000 {
		t.Fatalf("应复用原订单并完成选路：%v %+v", err, c2)
	}

	// 已关闭：需要换单号
	cl := e.input(1000)
	o, _ := e.a.Trade.CreateOrder(e.ctx, cl)
	if err := e.a.Trade.Close(e.ctx, 0, o.TradeNo); err != nil {
		t.Fatal(err)
	}
	_, err = e.a.Trade.CreateOrder(e.ctx, cl)
	wantBiz(t, err, model.CodeOrderClosed)

	// 并发提交同一订单号：只生成一笔
	conc := e.input(1000)
	res := make(chan string, 20)
	for i := 0; i < 20; i++ {
		go func() {
			o, err := e.a.Trade.CreateOrder(e.ctx, conc)
			if err != nil {
				res <- "ERR:" + err.Error()
				return
			}
			res <- o.TradeNo
		}()
	}
	seen := map[string]bool{}
	for i := 0; i < 20; i++ {
		v := <-res
		if strings.HasPrefix(v, "ERR:") && !strings.Contains(v, "正在创建中") {
			t.Fatalf("并发下单出错：%s", v)
		}
		if !strings.HasPrefix(v, "ERR:") {
			seen[v] = true
		}
	}
	if len(seen) != 1 {
		t.Fatalf("并发提交同一商户订单号应只有一个平台订单号，得到 %d 个", len(seen))
	}
}

func TestCreateOrderValidation(t *testing.T) {
	e := newEnv(t)
	bad := func(name string, fn func(*trade.CreateOrderInput)) {
		t.Helper()
		_, err := e.a.Trade.CreateOrder(e.ctx, e.input(1000, fn))
		if _, ok := model.AsBizError(err); !ok {
			t.Fatalf("%s：应被拒绝，得到 %v", name, err)
		}
	}
	bad("金额为 0", func(in *trade.CreateOrderInput) { in.Amount = 0 })
	bad("缺商户订单号", func(in *trade.CreateOrderInput) { in.OutTradeNo = "" })
	bad("缺商品名", func(in *trade.CreateOrderInput) { in.Name = " " })
	bad("notify_url 不是 http", func(in *trade.CreateOrderInput) { in.NotifyURL = "ftp://merchant.example.com/n" })
	bad("return_url 是 javascript", func(in *trade.CreateOrderInput) { in.ReturnURL = "javascript:alert(1)" })
	bad("缺 notify_url", func(in *trade.CreateOrderInput) { in.NotifyURL = "" })
	bad("支付方式不存在", func(in *trade.CreateOrderInput) { in.PayType = "nopay" })
	bad("商户不存在", func(in *trade.CreateOrderInput) { in.MerchantID = 99999999 })

	// 全站金额范围
	e.setConf(sysconf.KeyPayMinAmount, "1.00")
	e.setConf(sysconf.KeyPayMaxAmount, "500.00")
	bad("低于全站下限", func(in *trade.CreateOrderInput) { in.Amount = 99 })
	bad("高于全站上限", func(in *trade.CreateOrderInput) { in.Amount = 50001 })
	e.order(100)
	e.order(50000)

	// 商户金额范围
	e.exec(`UPDATE merchants SET pay_min = 1000, pay_max = 2000 WHERE id = $1`, e.m.ID)
	e.a.Trade.InvalidateMerchant(e.ctx, e.m.ID)
	bad("低于商户下限", func(in *trade.CreateOrderInput) { in.Amount = 999 })
	bad("高于商户上限", func(in *trade.CreateOrderInput) { in.Amount = 2001 })
	e.order(1500)
}

func TestCreateOrderMerchantStatusAndCacheInvalidation(t *testing.T) {
	e := newEnv(t)
	e.order(100) // 商户进入缓存

	e.exec(`UPDATE merchants SET pay_status = 0 WHERE id = $1`, e.m.ID)
	// 未通知失效：30 秒内仍用缓存
	e.order(100)
	e.a.Trade.InvalidateMerchant(e.ctx, e.m.ID)
	_, err := e.a.Trade.CreateOrder(e.ctx, e.input(100))
	if be := wantBiz(t, err, 422); !strings.Contains(be.Msg, "收款") {
		t.Fatalf("关闭收款后应拒绝下单：%s", be.Msg)
	}
	// 充值不受收款开关影响
	if _, err := e.a.Trade.CreateOrder(e.ctx, e.input(100, func(in *trade.CreateOrderInput) {
		in.BizType, in.OutTradeNo, in.NotifyURL = model.BizRecharge, "", ""
	})); err != nil {
		t.Fatalf("充值不应受收款开关影响：%v", err)
	}

	e.exec(`UPDATE merchants SET pay_status = 1, status = 0 WHERE id = $1`, e.m.ID)
	e.a.Trade.InvalidateMerchant(e.ctx, e.m.ID)
	_, err = e.a.Trade.CreateOrder(e.ctx, e.input(100))
	if be := wantBiz(t, err, 422); !strings.Contains(be.Msg, "封禁") {
		t.Fatalf("封禁商户应拒绝下单：%s", be.Msg)
	}

	e.exec(`UPDATE merchants SET status = 2 WHERE id = $1`, e.m.ID)
	e.a.Trade.InvalidateMerchant(e.ctx, e.m.ID)
	_, err = e.a.Trade.CreateOrder(e.ctx, e.input(100))
	if be := wantBiz(t, err, 422); !strings.Contains(be.Msg, "审核") {
		t.Fatalf("待审核商户应拒绝下单：%s", be.Msg)
	}
}

func TestCreateOrderRisk(t *testing.T) {
	e := newEnv(t)

	// 违禁词
	e.setConf(sysconf.KeyBlockedKeywords, "违禁品,BadWord")
	_, err := e.a.Trade.CreateOrder(e.ctx, e.input(100, func(in *trade.CreateOrderInput) { in.Name = "出售badword一件" }))
	wantBiz(t, err, model.CodeRiskBlocked)
	e.setConf(sysconf.KeyBlockedKeywords, "")

	// 买家 IP 黑名单
	if _, err := e.a.Risk.BlacklistAdd(e.ctx, riskInput(model.BlackIP, "198.51.100.7")); err != nil {
		t.Fatal(err)
	}
	_, err = e.a.Trade.CreateOrder(e.ctx, e.input(100, func(in *trade.CreateOrderInput) { in.ClientIP = "198.51.100.7" }))
	wantBiz(t, err, model.CodeRiskBlocked)
	e.order(100)

	// 授权域名
	e.setConf(sysconf.KeyDomainCheck, "1")
	_, err = e.a.Trade.CreateOrder(e.ctx, e.input(100))
	wantBiz(t, err, model.CodeRiskBlocked)
	e.exec(`INSERT INTO merchant_domains (merchant_id, domain, status) VALUES ($1, 'merchant.example.com', 1)`, e.m.ID)
	e.a.Risk.Invalidate(e.ctx)
	e.order(100)
	e.setConf(sysconf.KeyDomainCheck, "0")

	// 下单限速（按买家 IP，每分钟 3 笔）
	e.setConf(sysconf.KeyOrderLimitPerMinute, "3")
	ip := func(in *trade.CreateOrderInput) { in.ClientIP = "203.0.113.99" }
	for i := 0; i < 3; i++ {
		e.order(100, ip)
	}
	_, err = e.a.Trade.CreateOrder(e.ctx, e.input(100, ip))
	wantBiz(t, err, 429)
	e.order(100) // 其它 IP 不受影响

	evs, total, err := store.RiskEventList(e.ctx, e.a.Pool, store.RiskEventFilter{MerchantID: e.m.ID}, store.Page{})
	if err != nil || total < 4 {
		t.Fatalf("每类拦截都应记风控事件：%d %v %+v", total, err, evs)
	}
}

func TestPayFlow(t *testing.T) {
	e := newEnv(t)

	// 电脑网页：二维码
	o := e.order(1000)
	_, res, err := e.a.Trade.Pay(e.ctx, trade.PayInput{TradeNo: o.TradeNo, Method: channel.MethodWeb, Device: channel.DevicePC})
	if err != nil || res.Type != channel.ResultQRCode || !strings.HasSuffix(res.QRCode, "pay/mock/"+o.TradeNo) {
		t.Fatalf("PC 应返回二维码：%v %+v", err, res)
	}
	// 手机：跳转
	_, res, err = e.a.Trade.Pay(e.ctx, trade.PayInput{TradeNo: o.TradeNo, Device: channel.DeviceMobile})
	if err != nil || res.Type != channel.ResultJump {
		t.Fatalf("手机应返回跳转：%v %+v", err, res)
	}
	// 付款码：立即支付成功并已入账
	s := e.order(800)
	paid, res, err := e.a.Trade.Pay(e.ctx, trade.PayInput{TradeNo: s.TradeNo, Method: channel.MethodScan, AuthCode: "280000000000000000"})
	if err != nil || res.Type != channel.ResultScan || paid.Status != model.OrderPaid {
		t.Fatalf("付款码应直接支付成功：%v %+v", err, paid)
	}
	if e.balance() != 800 {
		t.Fatalf("付款码支付应已入账：%s", e.balance())
	}
	// 已支付的订单不能再支付
	_, _, err = e.a.Trade.Pay(e.ctx, trade.PayInput{TradeNo: s.TradeNo})
	wantBiz(t, err, model.CodeOrderPaid)
	// 付款码失败：上游业务错误
	f := e.order(800)
	_, _, err = e.a.Trade.Pay(e.ctx, trade.PayInput{TradeNo: f.TradeNo, Method: channel.MethodScan, AuthCode: "fail-code"})
	wantBiz(t, err, model.CodeUpstream)

	// 收银台：先建单，支付时才选支付方式
	c := e.order(600, func(in *trade.CreateOrderInput) { in.PayType = "" })
	_, _, err = e.a.Trade.Pay(e.ctx, trade.PayInput{TradeNo: c.TradeNo})
	wantBiz(t, err, 400)
	routed, res, err := e.a.Trade.Pay(e.ctx, trade.PayInput{TradeNo: c.TradeNo, PayType: "alipay", Device: channel.DevicePC})
	if err != nil || res.Type != channel.ResultQRCode || routed.ChannelID != e.ch.ID || routed.PayAmount != 600 {
		t.Fatalf("收银台选择支付方式后应完成选路：%v %+v", err, routed)
	}
	if got := e.getOrder(c.TradeNo); got.ChannelID != e.ch.ID || got.PayTypeID == 0 {
		t.Fatalf("选路结果应已落库：%+v", got)
	}

	// 超时的订单不能再支付
	x := e.order(100)
	e.exec(`UPDATE orders SET expire_at = $1 WHERE trade_no = $2`, time.Now().Add(-time.Minute), x.TradeNo)
	_, _, err = e.a.Trade.Pay(e.ctx, trade.PayInput{TradeNo: x.TradeNo})
	wantBiz(t, err, model.CodeOrderExpired)
}

func TestPayNeedOpenIDPassthrough(t *testing.T) {
	e := newEnv(t)
	e.exec(`UPDATE channels SET config = $1 WHERE id = $2`, `{"secret":"`+mockSecret+`","need_openid":"1"}`, e.ch.ID)
	e.a.Trade.InvalidateChannels(e.ctx)
	o := e.order(100)
	_, _, err := e.a.Trade.Pay(e.ctx, trade.PayInput{TradeNo: o.TradeNo, Device: channel.DeviceWechat})
	if err != channel.ErrNeedOpenID {
		t.Fatalf("应原样返回 ErrNeedOpenID，得到 %v", err)
	}
	_, res, err := e.a.Trade.Pay(e.ctx, trade.PayInput{TradeNo: o.TradeNo, Device: channel.DeviceWechat, SubOpenID: "openid-1"})
	if err != nil || res.Type != channel.ResultJSAPI {
		t.Fatalf("带 openid 应返回 JSAPI 参数：%v %+v", err, res)
	}
	// 不支持的接口类型原样返回 ErrNotSupported
	_, _, err = e.a.Trade.Pay(e.ctx, trade.PayInput{TradeNo: o.TradeNo, Method: "unknown"})
	if err != channel.ErrNotSupported {
		t.Fatalf("应原样返回 ErrNotSupported，得到 %v", err)
	}
}

func TestSyncUpstreamAndPayTypesFor(t *testing.T) {
	e := newEnv(t)
	o := e.order(700)
	cur, err := e.a.Trade.SyncUpstream(e.ctx, o.TradeNo)
	if err != nil || cur.Status != model.OrderUnpaid {
		t.Fatalf("上游未支付时订单保持未支付：%v %+v", err, cur)
	}
	e.exec(`UPDATE channels SET config = $1 WHERE id = $2`, `{"secret":"`+mockSecret+`","query_paid":"1"}`, e.ch.ID)
	e.a.Trade.InvalidateChannels(e.ctx)
	cur, err = e.a.Trade.SyncUpstream(e.ctx, o.TradeNo)
	if err != nil || cur.Status != model.OrderPaid || e.balance() != 700 {
		t.Fatalf("上游已支付时应补单入账：%v %+v", err, cur)
	}

	// 收银台可选支付方式：只有支付宝有可用通道
	types, err := e.a.Trade.PayTypesFor(e.ctx, e.m.ID, 1000, "pc")
	if err != nil || len(types) != 1 || types[0].Name != "alipay" {
		t.Fatalf("可选支付方式应只有支付宝：%v %+v", err, types)
	}
	e.channel(func(c *model.Channel) { c.PayTypeID = 2 })
	types, _ = e.a.Trade.PayTypesFor(e.ctx, e.m.ID, 1000, "mobile")
	if len(types) != 2 {
		t.Fatalf("新增微信通道后应有两种支付方式：%+v", types)
	}
}
