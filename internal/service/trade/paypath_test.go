package trade_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
	"github.com/nodeloc/goepay/internal/channel/mock"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/trade"
	"github.com/nodeloc/goepay/internal/testutil"
)

// ---------------------------------------------------------------- 测试用插件（在 mock 基础上改写个别行为）

// closeFailPlugin：上游关单总是失败（模拟买家恰好在关单前付了款）。
type closeFailPlugin struct{ *mock.Plugin }

func (p closeFailPlugin) Info() channel.Info {
	i := p.Plugin.Info()
	i.Name = "mock_closefail"
	return i
}

func (p closeFailPlugin) Close(context.Context, *channel.Channel, *channel.Order) error {
	return channel.NewError("ORDERPAID", "订单已支付")
}

// hookPlugin：上游只能登记固定的 Webhook 地址（WebhookByChannel）。
// 通知报文是 {"trade_no":"…","paid":true,"amount":"1.00"}，请求头 X-Mock-Secret 必须等于通道的 secret。
type hookPlugin struct{ *mock.Plugin }

func (p hookPlugin) Info() channel.Info {
	i := p.Plugin.Info()
	i.Name, i.WebhookByChannel = "mock_hook", true
	return i
}

func (p hookPlugin) Notify(_ context.Context, req *channel.NotifyRequest) (*channel.NotifyResult, error) {
	fail := &channel.NotifyResult{Ack: channel.Ack{Status: http.StatusBadRequest, Body: []byte("bad")}}
	if req.Header.Get("X-Mock-Secret") != chutil.Cfg(req.Channel, "secret") {
		return fail, errors.New("bad signature")
	}
	var ev struct {
		TradeNo string `json:"trade_no"`
		Paid    bool   `json:"paid"`
		Amount  string `json:"amount"`
	}
	if json.Unmarshal(req.Body, &ev) != nil {
		return fail, errors.New("bad body")
	}
	res := &channel.NotifyResult{TradeNo: ev.TradeNo, Ack: channel.Ack{Status: http.StatusOK, Body: []byte("ok")}}
	if ev.Paid {
		amt, _ := money.Parse(ev.Amount)
		res.Paid = &channel.PaidInfo{APITradeNo: "HOOK" + ev.TradeNo, Amount: amt}
	}
	return res, nil
}

// fxPlugin：以美元收款（汇率 7.2），下单报告外币报价，声明总能给出实付金额；
// 查单回报 config.query_minor（外币）；记录收到的退款外币金额。付款码支付返回结果未知。
type fxPlugin struct {
	*mock.Plugin
	mu      sync.Mutex
	refunds map[string]int64
}

func (p *fxPlugin) Info() channel.Info {
	i := p.Plugin.Info()
	i.Name, i.ReportsAmount = "mock_fx", true
	return i
}

func (p *fxPlugin) Submit(ctx context.Context, req *channel.PayRequest) (*channel.PayResult, error) {
	if req.Method == channel.MethodScan {
		return nil, fmt.Errorf("%w: 测试", channel.ErrPayUnknown)
	}
	res, err := p.Plugin.Submit(ctx, req)
	if err != nil {
		return nil, err
	}
	minor, err := chutil.Rate(720_000_000).ToForeign(req.Order.Amount, 2)
	if err != nil {
		return nil, err
	}
	res.FX = &channel.FX{Currency: "USD", Minor: minor, Rate: "7.2"}
	return res, nil
}

func (p *fxPlugin) Query(_ context.Context, ch *channel.Channel, o *channel.Order) (*channel.PaidInfo, error) {
	var minor int64
	if _, err := fmt.Sscan(chutil.Cfg(ch, "query_minor"), &minor); err != nil || minor == 0 {
		return nil, nil
	}
	return &channel.PaidInfo{APITradeNo: "FX" + o.TradeNo, Currency: chutil.FirstNonEmpty(chutil.Cfg(ch, "query_cur"), "usd"), ForeignAmount: minor}, nil
}

func (p *fxPlugin) Refund(ctx context.Context, req *channel.RefundRequest) (*channel.RefundResult, error) {
	p.mu.Lock()
	p.refunds[req.RefundNo] = req.ForeignAmount
	p.mu.Unlock()
	return p.Plugin.Refund(ctx, req)
}

func (p *fxPlugin) refundOf(no string) int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.refunds[no]
}

var (
	testPluginsOnce sync.Once
	theFX           *fxPlugin
)

func registerTestPlugins() {
	registerMock()
	testPluginsOnce.Do(func() {
		base := mock.New(channel.Deps{})
		channel.Register(closeFailPlugin{base})
		channel.Register(hookPlugin{base})
		theFX = &fxPlugin{Plugin: base, refunds: map[string]int64{}}
		channel.Register(theFX)
	})
}

// newPluginEnv 建一个只有指定插件通道（支付宝）的环境。
func newPluginEnv(t *testing.T, plugin string, extraCfg string) *env {
	registerTestPlugins()
	return newEnv(t, func(c *model.Channel) {
		c.Plugin = plugin
		c.Config = `{"secret":"` + mockSecret + `"` + extraCfg + `}`
	})
}

// ---------------------------------------------------------------- 1. 收银台并发选支付方式

// 修复前：第二个请求（读到的是选路前的订单）会覆盖第一个请求已写入的通道，
// 而第一个请求已经向原通道下单——买家按它付款后，通知按新通道验签失败、无法入账。
func TestCashierStaleRouteDoesNotOverwrite(t *testing.T) {
	e := newEnv(t)
	wx := e.channel(func(c *model.Channel) { c.PayTypeID = testutil.PayTypeWxpay })
	o := e.order(600, func(in *trade.CreateOrderInput) { in.PayType = "" })
	stale := e.getOrder(o.TradeNo)

	first, res, err := e.a.Trade.PayOrder(e.ctx, stale, trade.PayInput{PayType: "wxpay", Device: channel.DevicePC})
	if err != nil || res == nil || first.ChannelID != wx.ID {
		t.Fatalf("第一个请求：%v %+v", err, first)
	}

	// 另一个并发请求在第一个写入前读到了订单，选的是支付宝：不能覆盖，明确报错让收银台刷新
	_, _, err = e.a.Trade.PayOrder(e.ctx, stale, trade.PayInput{PayType: "alipay", Device: channel.DevicePC})
	wantBiz(t, err, http.StatusConflict)
	if got := e.getOrder(o.TradeNo); got.ChannelID != wx.ID || got.PayTypeID != testutil.PayTypeWxpay {
		t.Fatalf("已选定的通道被覆盖：%+v", got)
	}

	// 同一支付方式：沿用已选定的通道
	again, res, err := e.a.Trade.PayOrder(e.ctx, stale, trade.PayInput{PayType: "wxpay", Device: channel.DevicePC})
	if err != nil || res == nil || again.ChannelID != wx.ID {
		t.Fatalf("同一支付方式应沿用已选定的通道：%v %+v", err, again)
	}
}

func TestCashierConcurrentPayTypes(t *testing.T) {
	e := newEnv(t)
	e.channel(func(c *model.Channel) { c.PayTypeID = testutil.PayTypeWxpay })
	for round := 0; round < 5; round++ {
		o := e.order(600, func(in *trade.CreateOrderInput) { in.PayType = "" })
		stale := e.getOrder(o.TradeNo)
		var (
			wg   sync.WaitGroup
			mu   sync.Mutex
			used []int64
		)
		for i := 0; i < 8; i++ {
			pt := "alipay"
			if i%2 == 1 {
				pt = "wxpay"
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				got, _, err := e.a.Trade.PayOrder(e.ctx, stale, trade.PayInput{PayType: pt, Device: channel.DevicePC})
				if err != nil {
					if be, ok := model.AsBizError(err); !ok || be.HTTPStatus != http.StatusConflict {
						t.Errorf("意外的错误：%v", err)
					}
					return
				}
				mu.Lock()
				used = append(used, got.ChannelID)
				mu.Unlock()
			}()
		}
		wg.Wait()
		final := e.getOrder(o.TradeNo).ChannelID
		if len(used) == 0 {
			t.Fatal("至少应有一个请求成功")
		}
		for _, id := range used {
			if id != final {
				t.Fatalf("成功发起支付的通道 %d 与订单最终记录的通道 %d 不一致", id, final)
			}
		}
	}
}

// ---------------------------------------------------------------- 2. 上游关单失败后查单

func TestCloseUpstreamFailureSyncsOrder(t *testing.T) {
	e := newPluginEnv(t, "mock_closefail", `,"query_paid":"1"`)
	o := e.order(500)
	err := e.a.Trade.Close(e.ctx, e.m.ID, o.TradeNo)
	wantBiz(t, err, http.StatusUnprocessableEntity)
	if cur := e.getOrder(o.TradeNo); cur.Status != model.OrderPaid || cur.ClosedAt != nil || e.balance() != 500 {
		t.Fatalf("关单失败后查单确认已支付，应补单入账：%+v balance=%s", cur, e.balance())
	}

	// 上游查单仍未支付：照常关闭
	e2 := newPluginEnv(t, "mock_closefail", "")
	o2 := e2.order(500)
	if err := e2.a.Trade.Close(e2.ctx, e2.m.ID, o2.TradeNo); err != nil {
		t.Fatal(err)
	}
	if cur := e2.getOrder(o2.TradeNo); cur.Status != model.OrderUnpaid || cur.ClosedAt == nil {
		t.Fatalf("%+v", cur)
	}
}

// ---------------------------------------------------------------- 4. 按通道的 Webhook 入口

func TestChannelNotify(t *testing.T) {
	e := newPluginEnv(t, "mock_hook", "")
	o := e.order(100)
	hdr := http.Header{}
	hdr.Set("X-Mock-Secret", mockSecret)
	notify := func(channelID int64, h http.Header, body string) channel.Ack {
		return e.a.Trade.HandleChannelNotify(e.ctx, channelID, trade.UpstreamNotify{Method: "POST", Header: h, Body: []byte(body), ClientIP: "203.0.113.1"})
	}

	// 验签失败
	if ack := notify(e.ch.ID, http.Header{}, `{"trade_no":"`+o.TradeNo+`","paid":true,"amount":"1.00"}`); ack.Status != http.StatusBadRequest {
		t.Fatalf("验签失败应返回插件的失败应答：%+v", ack)
	}
	// 与订单无关的事件 / 订单不存在：2xx
	if ack := notify(e.ch.ID, hdr, `{"trade_no":""}`); ack.Status != http.StatusOK {
		t.Fatalf("%+v", ack)
	}
	if ack := notify(e.ch.ID, hdr, `{"trade_no":"20000101000000000000","paid":true,"amount":"1.00"}`); ack.Status != http.StatusOK {
		t.Fatalf("%+v", ack)
	}
	// 通道不存在 / 插件不支持按通道入口：404
	if ack := notify(999999, hdr, `{}`); ack.Status != http.StatusNotFound {
		t.Fatalf("%+v", ack)
	}
	plain := e.channel() // 普通 mock 通道
	if ack := notify(plain.ID, hdr, `{}`); ack.Status != http.StatusNotFound {
		t.Fatalf("%+v", ack)
	}

	// 订单属于其它通道（同一上游账户的另一个端点）：只应答，不入账
	other := e.channel(func(c *model.Channel) { c.Plugin = "mock_hook"; c.Status = model.StatusOff })
	if ack := notify(other.ID, hdr, `{"trade_no":"`+o.TradeNo+`","paid":true,"amount":"1.00"}`); ack.Status != http.StatusOK {
		t.Fatalf("%+v", ack)
	}
	if e.getOrder(o.TradeNo).Status != model.OrderUnpaid {
		t.Fatal("其它通道的 Webhook 不能让订单入账")
	}

	// 金额不一致：拒绝
	if ack := notify(e.ch.ID, hdr, `{"trade_no":"`+o.TradeNo+`","paid":true,"amount":"0.01"}`); string(ack.Body) != "fail" {
		t.Fatalf("%+v", ack)
	}
	// 正常入账
	if ack := notify(e.ch.ID, hdr, `{"trade_no":"`+o.TradeNo+`","paid":true,"amount":"1.00"}`); ack.Status != http.StatusOK || string(ack.Body) != "ok" {
		t.Fatalf("%+v", ack)
	}
	if cur := e.getOrder(o.TradeNo); cur.Status != model.OrderPaid || cur.APITradeNo != "HOOK"+o.TradeNo {
		t.Fatalf("%+v", cur)
	}
	if got := e.a.Trade.ChannelNotifyURL(e.ctx, e.ch.ID); !strings.HasSuffix(got, fmt.Sprintf("pay/notify/ch/%d", e.ch.ID)) {
		t.Fatalf("ChannelNotifyURL = %s", got)
	}
}

// ---------------------------------------------------------------- 5. 外币金额核对与退款折算

func TestFXQuoteSavedAndChecked(t *testing.T) {
	e := newPluginEnv(t, "mock_fx", "")
	o := e.order(1230)
	cur, _, err := e.a.Trade.Pay(e.ctx, trade.PayInput{TradeNo: o.TradeNo, Device: channel.DevicePC})
	if err != nil {
		t.Fatal(err)
	}
	var ext struct {
		FX channel.FX `json:"fx"`
	}
	if err := json.Unmarshal(e.getOrder(o.TradeNo).Ext, &ext); err != nil || ext.FX != (channel.FX{Currency: "usd", Minor: 171, Rate: "7.2"}) {
		t.Fatalf("ext = %s err = %v (returned %s)", e.getOrder(o.TradeNo).Ext, err, cur.Ext)
	}

	// 修复前：金额为 0 时跳过比对，任何外币金额都会入账
	_, err = e.a.Trade.MarkPaid(e.ctx, o.TradeNo, channel.PaidInfo{APITradeNo: "X1", Currency: "usd", ForeignAmount: 1})
	wantBiz(t, err, http.StatusUnprocessableEntity)
	_, err = e.a.Trade.MarkPaid(e.ctx, o.TradeNo, channel.PaidInfo{APITradeNo: "X1", Currency: "eur", ForeignAmount: 171})
	wantBiz(t, err, http.StatusUnprocessableEntity)
	// 声明了总能给出金额的插件：没有金额视为不一致
	_, err = e.a.Trade.MarkPaid(e.ctx, o.TradeNo, channel.PaidInfo{APITradeNo: "X1"})
	wantBiz(t, err, http.StatusUnprocessableEntity)
	if e.getOrder(o.TradeNo).Status != model.OrderUnpaid {
		t.Fatal("金额不一致不应入账")
	}
	paid, err := e.a.Trade.MarkPaid(e.ctx, o.TradeNo, channel.PaidInfo{APITradeNo: "X1", Currency: "USD", ForeignAmount: 171})
	if err != nil || paid.Status != model.OrderPaid {
		t.Fatalf("%v %+v", err, paid)
	}
}

func TestFXQueryMismatchRejected(t *testing.T) {
	e := newPluginEnv(t, "mock_fx", `,"query_minor":"170"`)
	o := e.order(1230)
	if _, _, err := e.a.Trade.Pay(e.ctx, trade.PayInput{TradeNo: o.TradeNo, Device: channel.DevicePC}); err != nil {
		t.Fatal(err)
	}
	_, err := e.a.Trade.SyncUpstream(e.ctx, o.TradeNo)
	wantBiz(t, err, http.StatusUnprocessableEntity)
	if e.getOrder(o.TradeNo).Status != model.OrderUnpaid {
		t.Fatal("查单外币金额不一致不应入账")
	}
}

func TestFXRefundAllocation(t *testing.T) {
	e := newPluginEnv(t, "mock_fx", "")
	o := e.order(1000) // 10.00 元 ÷ 7.2 = 1.388… → 139 美分
	if _, _, err := e.a.Trade.Pay(e.ctx, trade.PayInput{TradeNo: o.TradeNo, Device: channel.DevicePC}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.a.Trade.MarkPaid(e.ctx, o.TradeNo, channel.PaidInfo{APITradeNo: "X1", Currency: "usd", ForeignAmount: 139}); err != nil {
		t.Fatal(err)
	}
	// 三笔 3.33 / 3.33 / 3.34：按下单比例累计折算，最后一笔取剩余，合计正好 139
	var total int64
	for i, amt := range []money.Amount{333, 333, 334} {
		rf, err := e.refund(o.TradeNo, amt, fmt.Sprintf("FXR-%d", i))
		if err != nil || rf.Status != model.RefundSuccess {
			t.Fatalf("退款 %d：%v %+v", i, err, rf)
		}
		n := theFX.refundOf(rf.RefundNo)
		if n <= 0 {
			t.Fatalf("退款 %d 没有收到外币金额", i)
		}
		total += n
		// 同一退款单号重试（RefundSync 已有终态时不会再调上游；这里直接检查记录）
		var ext struct {
			R map[string]int64 `json:"fx_refunds"`
		}
		_ = json.Unmarshal(e.getOrder(o.TradeNo).Ext, &ext)
		if ext.R[rf.RefundNo] != n {
			t.Fatalf("退款 %d 的外币金额应记在订单上：%v", i, ext.R)
		}
	}
	if total != 139 {
		t.Fatalf("各笔外币退款之和 = %d，应等于实收 139", total)
	}
	if theFX.refundOf("FXR-0") != 0 { // 记录按平台退款单号，不是商户退款单号
		t.Fatal("unexpected")
	}
}

// ---------------------------------------------------------------- 3. 付款码结果未知

func TestPayUnknownKeepsOrderUnpaid(t *testing.T) {
	e := newPluginEnv(t, "mock_fx", "")
	o := e.order(800)
	_, _, err := e.a.Trade.Pay(e.ctx, trade.PayInput{TradeNo: o.TradeNo, Method: channel.MethodScan, AuthCode: "280000000000000000"})
	be := wantBiz(t, err, model.CodeUpstream)
	if !strings.Contains(be.Msg, "结果未知") {
		t.Fatalf("msg = %s", be.Msg)
	}
	if e.getOrder(o.TradeNo).Status != model.OrderUnpaid {
		t.Fatal("结果未知时订单应保持未支付")
	}
}
