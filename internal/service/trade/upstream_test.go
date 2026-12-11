package trade_test

import (
	"context"
	"net/http"
	"sync"
	"testing"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/mock"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/service/trade"
	"github.com/nodeloc/goepay/internal/store"
)

// sharedPlugin 模拟一个「与别的系统共用」的上游账户：上游按商户订单号记账，谁下的单它并不知道。
//
//   - payAt(no, amount) 表示上游有一笔商户订单号为 no 的已支付交易（可能是本平台的，也可能是另一套系统的）；
//   - Query 只按商户订单号回答，金额取上游记录的金额；
//   - 记录每个接口收到的商户订单号，测试据此确认本平台发出去的是哪个单号。
//
// 通知沿用 mock 的签名通知（参数里的 trade_no 即上游的商户订单号）。
type sharedPlugin struct {
	*mock.Plugin
	mu        sync.Mutex
	paidAt    map[string]money.Amount
	submitted []string
	queried   []string
	closed    []string
	refunded  []string
}

func (p *sharedPlugin) Info() channel.Info {
	i := p.Plugin.Info()
	i.Name = "mock_shared"
	return i
}

func (p *sharedPlugin) pay(no string, amount money.Amount) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.paidAt[no] = amount
}

func (p *sharedPlugin) note(list *[]string, no string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	*list = append(*list, no)
}

func (p *sharedPlugin) saw(list *[]string, no string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, v := range *list {
		if v == no {
			return true
		}
	}
	return false
}

func (p *sharedPlugin) Submit(ctx context.Context, req *channel.PayRequest) (*channel.PayResult, error) {
	p.note(&p.submitted, req.Order.TradeNo)
	if req.Method == channel.MethodScan {
		p.mu.Lock()
		amt, ok := p.paidAt[req.Order.TradeNo]
		p.mu.Unlock()
		if !ok {
			return nil, channel.NewError("", "付款码支付失败")
		}
		return &channel.PayResult{Type: channel.ResultScan, Paid: &channel.PaidInfo{APITradeNo: "UP" + req.Order.TradeNo, Amount: amt}}, nil
	}
	return p.Plugin.Submit(ctx, req)
}

func (p *sharedPlugin) Query(_ context.Context, _ *channel.Channel, o *channel.Order) (*channel.PaidInfo, error) {
	p.note(&p.queried, o.TradeNo)
	p.mu.Lock()
	amt, ok := p.paidAt[o.TradeNo]
	p.mu.Unlock()
	if !ok {
		return nil, nil
	}
	return &channel.PaidInfo{APITradeNo: "UP" + o.TradeNo, Buyer: "shared_buyer", Amount: amt}, nil
}

func (p *sharedPlugin) Close(_ context.Context, _ *channel.Channel, o *channel.Order) error {
	p.note(&p.closed, o.TradeNo)
	return nil
}

func (p *sharedPlugin) Refund(ctx context.Context, req *channel.RefundRequest) (*channel.RefundResult, error) {
	p.note(&p.refunded, req.Order.TradeNo)
	return p.Plugin.Refund(ctx, req)
}

var (
	sharedOnce sync.Once
	theShared  *sharedPlugin
)

func newSharedEnv(t *testing.T) *env {
	registerTestPlugins()
	sharedOnce.Do(func() {
		theShared = &sharedPlugin{Plugin: mock.New(channel.Deps{}), paidAt: map[string]money.Amount{}}
		channel.Register(theShared)
	})
	return newPluginEnv(t, "mock_shared", "")
}

const testPrefix = "GP"

// mockNotify 以 mock 的签名通知（商户订单号为 upstreamNo）回调订单 o 的通知地址。
func (e *env) mockNotify(o *model.Order, upstreamNo string, amount money.Amount) channel.Ack {
	e.t.Helper()
	form := mock.SignNotify(mockSecret, upstreamNo, amount, "MOCK"+upstreamNo, "mock_buyer")
	return e.a.Trade.HandleUpstreamNotify(e.ctx, trade.UpstreamNotify{
		TradeNo: o.TradeNo, Method: http.MethodPost, Form: form, Body: []byte(form.Encode()), ClientIP: "203.0.113.20",
	})
}

// 复现审计发现的问题并证明修复：设置前缀后，上游账户上「商户订单号 = 本平台订单号」的已支付交易
// （另一套系统的订单）不会被查单、定时查单、通知、付款码任何一条路径记到本平台的订单上。
func TestUpstreamPrefixIsolatesSharedAccount(t *testing.T) {
	e := newSharedEnv(t)
	e.setConf(sysconf.KeyUpstreamTradeNoPrefix, testPrefix)

	o := e.order(1000)
	want := testPrefix + o.TradeNo
	if o.UpstreamNo != want || o.UpstreamTradeNo() != want {
		t.Fatalf("下单时应记下上游订单号 %q，得到 %q", want, o.UpstreamNo)
	}
	if got := e.getOrder(o.TradeNo); got.UpstreamNo != want {
		t.Fatalf("库里的 upstream_no = %q", got.UpstreamNo)
	}

	// 攻击：另一套系统里有一笔与本单同号（不带前缀）、金额相同的已支付交易
	theShared.pay(o.TradeNo, o.PayAmount)

	// 1) 下单：发给上游的是带前缀的单号；通知地址、买家页面地址仍用平台订单号
	if _, res, err := e.a.Trade.Pay(e.ctx, trade.PayInput{TradeNo: o.TradeNo, Device: channel.DevicePC}); err != nil || res == nil {
		t.Fatalf("Pay: %v", err)
	}
	if !theShared.saw(&theShared.submitted, want) || theShared.saw(&theShared.submitted, o.TradeNo) {
		t.Fatalf("下单应使用带前缀的单号：%v", theShared.submitted)
	}

	// 2) 主动查单（后台补单 / 同步跳转落地页走的都是 SyncUpstream）：查的是带前缀的单号，查不到，不入账
	got, err := e.a.Trade.SyncUpstream(e.ctx, o.TradeNo)
	if err != nil || got.Status != model.OrderUnpaid {
		t.Fatalf("另一套系统的同号订单不能让本单入账：%v %+v", err, got)
	}
	if !theShared.saw(&theShared.queried, want) || theShared.saw(&theShared.queried, o.TradeNo) {
		t.Fatalf("查单应使用带前缀的单号：%v", theShared.queried)
	}

	// 3) 定时查单任务
	if _, err := e.a.Trade.QueryUnpaid(e.ctx); err != nil {
		t.Fatal(err)
	}
	if e.getOrder(o.TradeNo).Status != model.OrderUnpaid {
		t.Fatal("定时查单不能把另一套系统的同号订单记到本单上")
	}

	// 4) 上游通知：签名正确、但商户订单号是不带前缀的那一笔——拒绝
	if ack := e.mockNotify(o, o.TradeNo, o.PayAmount); string(ack.Body) != "fail" {
		t.Fatalf("不带前缀的通知应被拒绝：%+v", ack)
	}
	if e.getOrder(o.TradeNo).Status != model.OrderUnpaid || e.balance() != 0 {
		t.Fatal("不带前缀的通知不能入账")
	}

	// 5) 付款码：上游只有不带前缀的那笔，按带前缀的单号付款失败
	scan := e.order(1000)
	theShared.pay(scan.TradeNo, scan.PayAmount)
	if _, _, err := e.a.Trade.Pay(e.ctx, trade.PayInput{TradeNo: scan.TradeNo, Method: channel.MethodScan, AuthCode: "134500000000000000"}); err == nil {
		t.Fatal("付款码支付应失败")
	}
	if e.getOrder(scan.TradeNo).Status != model.OrderUnpaid {
		t.Fatal("付款码路径不能入账")
	}

	// 6) 关单也用带前缀的单号
	closing := e.order(1000)
	if _, _, err := e.a.Trade.Pay(e.ctx, trade.PayInput{TradeNo: closing.TradeNo, Device: channel.DevicePC}); err != nil {
		t.Fatal(err)
	}
	if err := e.a.Trade.Close(e.ctx, 0, closing.TradeNo); err != nil {
		t.Fatal(err)
	}
	if !theShared.saw(&theShared.closed, testPrefix+closing.TradeNo) || theShared.saw(&theShared.closed, closing.TradeNo) {
		t.Fatalf("关单应使用带前缀的单号：%v", theShared.closed)
	}

	// 7) 买家真的在本平台这笔订单上付了款：带前缀的通知入账，商户回调与订单号都还是平台订单号
	if ack := e.mockNotify(o, want, o.PayAmount); string(ack.Body) != "success" {
		t.Fatalf("带前缀的通知应入账：%+v", ack)
	}
	paid := e.getOrder(o.TradeNo)
	if paid.Status != model.OrderPaid || e.balance() != paid.MerchantAmount {
		t.Fatalf("应入账一次：status=%d balance=%s", paid.Status, e.balance())
	}
	params, err := e.a.Trade.NotifyParams(e.ctx, paid)
	if err != nil || params.Get("trade_no") != o.TradeNo || params.Get("out_trade_no") != o.OutTradeNo {
		t.Fatalf("商户回调里的订单号不应带前缀：%v %v", params, err)
	}

	// 8) 退款：交给插件的仍是带前缀的单号
	rf, err := e.a.Trade.Refund(e.ctx, trade.RefundInput{TradeNo: o.TradeNo, Source: model.RefundSourceAdmin, Operator: "t"})
	if err != nil || rf.Status != model.RefundSuccess {
		t.Fatalf("Refund: %v %+v", err, rf)
	}
	if !theShared.saw(&theShared.refunded, want) || theShared.saw(&theShared.refunded, o.TradeNo) {
		t.Fatalf("退款应使用带前缀的单号：%v", theShared.refunded)
	}
	e.verifyLedger()

	// 9) 带前缀的查单结果照常入账
	q := e.order(700)
	theShared.pay(testPrefix+q.TradeNo, q.PayAmount)
	if got, err := e.a.Trade.SyncUpstream(e.ctx, q.TradeNo); err != nil || got.Status != model.OrderPaid {
		t.Fatalf("带前缀的查单结果应入账：%v %+v", err, got)
	}
}

// 前缀只在下单时取一次：设置前缀之前的订单继续用平台订单号，设置之后再改 / 清空也不影响已有订单。
func TestUpstreamPrefixFixedPerOrder(t *testing.T) {
	e := newSharedEnv(t)

	// 升级前 / 未设置前缀时的订单：upstream_no 为空，沿用平台订单号
	legacy := e.order(1000)
	if legacy.UpstreamNo != "" || legacy.UpstreamTradeNo() != legacy.TradeNo {
		t.Fatalf("未设置前缀时不应记录上游订单号：%q", legacy.UpstreamNo)
	}
	legacy2 := e.order(800)

	e.setConf(sysconf.KeyUpstreamTradeNoPrefix, testPrefix)

	// 旧订单：下单、查单、通知、退款都还是不带前缀的单号
	if _, _, err := e.a.Trade.Pay(e.ctx, trade.PayInput{TradeNo: legacy.TradeNo, Device: channel.DevicePC}); err != nil {
		t.Fatal(err)
	}
	if !theShared.saw(&theShared.submitted, legacy.TradeNo) || theShared.saw(&theShared.submitted, testPrefix+legacy.TradeNo) {
		t.Fatalf("旧订单应继续使用平台订单号：%v", theShared.submitted)
	}
	theShared.pay(legacy.TradeNo, legacy.PayAmount)
	if got, err := e.a.Trade.SyncUpstream(e.ctx, legacy.TradeNo); err != nil || got.Status != model.OrderPaid {
		t.Fatalf("旧订单查单应照常入账：%v %+v", err, got)
	}
	if rf, err := e.a.Trade.Refund(e.ctx, trade.RefundInput{TradeNo: legacy.TradeNo, Source: model.RefundSourceAdmin, Operator: "t"}); err != nil || rf.Status != model.RefundSuccess {
		t.Fatalf("旧订单退款：%v %+v", err, rf)
	}
	if !theShared.saw(&theShared.refunded, legacy.TradeNo) {
		t.Fatalf("旧订单退款应使用平台订单号：%v", theShared.refunded)
	}
	// 旧订单的通知：不带前缀的入账，带上当前前缀的反而对不上
	if ack := e.mockNotify(legacy2, testPrefix+legacy2.TradeNo, legacy2.PayAmount); string(ack.Body) != "fail" {
		t.Fatalf("旧订单不应接受带前缀的通知：%+v", ack)
	}
	if ack := e.mockNotify(legacy2, legacy2.TradeNo, legacy2.PayAmount); string(ack.Body) != "success" {
		t.Fatalf("旧订单的通知应照常入账：%+v", ack)
	}

	// 新订单带当前前缀；之后改前缀、清空前缀都不影响它
	a := e.order(1000)
	e.setConf(sysconf.KeyUpstreamTradeNoPrefix, "N2")
	b := e.order(1000)
	if err := e.a.Conf.Clear(e.ctx, sysconf.KeyUpstreamTradeNoPrefix); err != nil {
		t.Fatal(err)
	}
	c := e.order(1000)
	if a.UpstreamNo != testPrefix+a.TradeNo || b.UpstreamNo != "N2"+b.TradeNo || c.UpstreamNo != "" {
		t.Fatalf("上游订单号应取下单当时的前缀：%q %q %q", a.UpstreamNo, b.UpstreamNo, c.UpstreamNo)
	}
	theShared.pay(testPrefix+a.TradeNo, a.PayAmount)
	if got, err := e.a.Trade.SyncUpstream(e.ctx, a.TradeNo); err != nil || got.Status != model.OrderPaid {
		t.Fatalf("改掉前缀之后，旧前缀的订单仍按自己的单号查单：%v %+v", err, got)
	}
	if !theShared.saw(&theShared.queried, testPrefix+a.TradeNo) {
		t.Fatalf("%v", theShared.queried)
	}

	// 重复提交同一商户订单号复用原订单，上游订单号不变
	e.setConf(sysconf.KeyUpstreamTradeNoPrefix, "ZZ")
	in := e.input(500)
	first, err := e.a.Trade.CreateOrder(e.ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	e.setConf(sysconf.KeyUpstreamTradeNoPrefix, "YY")
	again, err := e.a.Trade.CreateOrder(e.ctx, in)
	if err != nil || again.TradeNo != first.TradeNo || again.UpstreamNo != "ZZ"+first.TradeNo {
		t.Fatalf("复用的订单应保持原来的上游订单号：%v %+v", err, again)
	}
	e.verifyLedger()
}

// 库里的前缀不合法（绕过设置页直接改库）：拒绝下单，而不是悄悄退回无前缀。
func TestUpstreamPrefixInvalidStoredValue(t *testing.T) {
	e := newSharedEnv(t)
	if err := store.SysConfigSet(e.ctx, e.a.Pool, sysconf.KeyUpstreamTradeNoPrefix, "9-bad prefix", false); err != nil {
		t.Fatal(err)
	}
	e.a.Conf.Invalidate(e.ctx)
	if _, err := e.a.Trade.CreateOrder(e.ctx, e.input(100)); err == nil {
		t.Fatal("前缀不合法时应拒绝下单")
	}
}

// 按通道登记的 Webhook（Stripe / PayPal 这类）：报文里是下单时写入的商户订单号，带前缀的要能找回订单；
// 另一套系统的同号（不带前缀）事件找不到订单，只应答、不入账。
func TestChannelNotifyResolvesPrefixedNumber(t *testing.T) {
	e := newPluginEnv(t, "mock_hook", "")
	hdr := http.Header{}
	hdr.Set("X-Mock-Secret", mockSecret)
	notify := func(no string) channel.Ack {
		return e.a.Trade.HandleChannelNotify(e.ctx, e.ch.ID, trade.UpstreamNotify{
			Method: "POST", Header: hdr, Body: []byte(`{"trade_no":"` + no + `","paid":true,"amount":"1.00"}`), ClientIP: "203.0.113.1"})
	}

	legacy := e.order(100) // 未设置前缀时的订单
	e.setConf(sysconf.KeyUpstreamTradeNoPrefix, testPrefix)
	o := e.order(100)

	// 不带前缀的事件：对不上带前缀的订单
	if ack := notify(o.TradeNo); ack.Status != http.StatusOK {
		t.Fatalf("%+v", ack)
	}
	if e.getOrder(o.TradeNo).Status != model.OrderUnpaid {
		t.Fatal("不带前缀的 Webhook 不能让带前缀的订单入账")
	}
	// 前缀不对
	if ack := notify("XX" + o.TradeNo); ack.Status != http.StatusOK || e.getOrder(o.TradeNo).Status != model.OrderUnpaid {
		t.Fatalf("前缀不对的 Webhook 不能入账：%+v", ack)
	}
	// 带前缀：入账
	if ack := notify(testPrefix + o.TradeNo); ack.Status != http.StatusOK {
		t.Fatalf("%+v", ack)
	}
	if got := e.getOrder(o.TradeNo); got.Status != model.OrderPaid || got.APITradeNo != "HOOK"+testPrefix+o.TradeNo {
		t.Fatalf("带前缀的 Webhook 应入账：%+v", got)
	}
	// 旧订单：不带前缀的照常入账；给旧订单硬加前缀对不上
	if ack := notify(testPrefix + legacy.TradeNo); ack.Status != http.StatusOK || e.getOrder(legacy.TradeNo).Status != model.OrderUnpaid {
		t.Fatalf("旧订单不应接受带前缀的 Webhook：%+v", ack)
	}
	if ack := notify(legacy.TradeNo); ack.Status != http.StatusOK || e.getOrder(legacy.TradeNo).Status != model.OrderPaid {
		t.Fatalf("旧订单的 Webhook 应照常入账：%+v", ack)
	}
	e.verifyLedger()
}

// OrderByUpstreamNo：带前缀的订单只能用完整的上游订单号找到。
func TestOrderByUpstreamNo(t *testing.T) {
	e := newEnv(t)
	legacy := e.order(100)
	e.setConf(sysconf.KeyUpstreamTradeNoPrefix, "A1b2C3d4") // 最长 8 位，含数字
	o := e.order(100)

	find := func(no string) string {
		got, err := e.a.Trade.OrderByUpstreamNo(e.ctx, no)
		if err != nil {
			return ""
		}
		return got.TradeNo
	}
	if find("A1b2C3d4"+o.TradeNo) != o.TradeNo {
		t.Fatal("应按完整的上游订单号找到订单")
	}
	if find(legacy.TradeNo) != legacy.TradeNo {
		t.Fatal("没有前缀的订单按平台订单号找到")
	}
	for _, no := range []string{
		o.TradeNo,                   // 带前缀的订单不能用平台订单号找到
		"A1b2C3d" + o.TradeNo,       // 前缀少一位
		"a1b2c3d4" + o.TradeNo,      // 大小写不同
		"A1b2C3d4" + legacy.TradeNo, // 给没有前缀的订单加前缀
		"X" + legacy.TradeNo,        //
		"", "A1b2C3d4", "2000010100000000000",
	} {
		if got := find(no); got != "" {
			t.Errorf("%q 不应找到订单 %s", no, got)
		}
	}
}
