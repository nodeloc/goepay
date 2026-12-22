package trade_test

import (
	"testing"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/mock"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/trade"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
)

const subSecret = "sub-channel-notify-secret-0123456789abcdef"

// sub 直接写入一个子通道（参数加密存储）并使路由缓存失效。
func (e *env) sub(channelID, merchantID int64, cfg map[string]string, opts ...func(*model.SubChannel)) *model.SubChannel {
	e.t.Helper()
	sealed, err := e.a.Secret.SealJSON(cfg)
	if err != nil {
		e.t.Fatalf("SealJSON: %v", err)
	}
	sc := &model.SubChannel{
		ChannelID: channelID, MerchantID: merchantID, Name: "子通道" + itoa(testutil.Seq()),
		Status: model.SubChannelOn, Weight: 1, Config: sealed, Source: model.SubSourceAdmin,
	}
	for _, o := range opts {
		o(sc)
	}
	if err := store.SubChannelInsert(e.ctx, e.a.Pool, sc); err != nil {
		e.t.Fatalf("SubChannelInsert: %v", err)
	}
	e.a.Trade.InvalidateSubChannels(e.ctx)
	return sc
}

func amt(v money.Amount) *money.Amount { return &v }

// directMode 把测试通道设为商户直清（子通道覆盖凭证类参数只在这种通道下允许）。
func directMode(c *model.Channel) { c.Mode = model.ChannelModeDirect }

func TestSubChannelAbsentKeepsBehavior(t *testing.T) {
	e := newEnv(t)
	o := e.order(1000)
	if o.SubChannelID != 0 || o.ChannelID != e.ch.ID {
		t.Fatalf("没有子通道时不应选子通道：%+v", o)
	}
	_, _, ch, err := e.a.Trade.ChannelForOrder(e.ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	if ch.SubID != 0 || ch.Config["secret"] != mockSecret {
		t.Fatalf("应使用平台通道参数：sub=%d secret=%q", ch.SubID, ch.Config["secret"])
	}
	// 别的商户的子通道不影响本商户
	e.sub(e.ch.ID, newMerchant(e), map[string]string{"refund_result": "success"})
	if o := e.order(1000); o.SubChannelID != 0 {
		t.Fatalf("其它商户的子通道不应被选中：%d", o.SubChannelID)
	}
}

func TestSubChannelOverlayOnlySubKeys(t *testing.T) {
	// 覆盖通知密钥这类凭证只有商户直清通道的子通道才允许
	e := newEnv(t, directMode)
	sc := e.sub(e.ch.ID, e.m.ID, map[string]string{
		"secret": subSecret, "refund_result": "fail",
		"submit_result": "error", // 插件未声明为可覆盖：即使库里有也不得生效
	})
	o := e.order(1000)
	if o.SubChannelID != sc.ID {
		t.Fatalf("订单应记录子通道 %d，得到 %d", sc.ID, o.SubChannelID)
	}
	if got := e.getOrder(o.TradeNo); got.SubChannelID != sc.ID {
		t.Fatalf("库里订单的 sub_channel_id = %d", got.SubChannelID)
	}
	_, _, ch, err := e.a.Trade.ChannelForOrder(e.ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	if ch.SubID != sc.ID || ch.Config["secret"] != subSecret || ch.Config["refund_result"] != "fail" {
		t.Fatalf("覆盖项未叠加：%+v", ch)
	}
	if v, ok := ch.Config["submit_result"]; ok && v != "" {
		t.Fatalf("不可覆盖的键被叠加了：submit_result=%q", v)
	}
	// 叠加不能改动平台通道自身的实例
	_, _, base, err := e.a.Trade.ChannelWithSub(e.ctx, e.ch.ID, 0)
	if err != nil || base.Config["secret"] != mockSecret || base.SubID != 0 {
		t.Fatalf("平台通道参数被污染：%+v %v", base, err)
	}
	// 买家页用的 OrderChannel 与交易核心一致
	_, pc, err := e.a.Trade.OrderChannel(e.ctx, o)
	if err != nil || pc.Config["secret"] != subSecret {
		t.Fatalf("OrderChannel 未叠加子通道：%+v %v", pc, err)
	}
}

func TestSubChannelRefundUsesOverlay(t *testing.T) {
	e := newEnv(t, func(c *model.Channel) {
		c.Config = `{"secret":"` + mockSecret + `","refund_result":"success"}`
	})
	other := testutil.NewMerchant(t, e.a.Pool)
	e.sub(e.ch.ID, e.m.ID, map[string]string{"refund_result": "fail"})

	o := e.paid(1000)
	if o.SubChannelID == 0 {
		t.Fatal("应选中子通道")
	}
	rf, err := e.a.Trade.Refund(e.ctx, trade.RefundInput{TradeNo: o.TradeNo, Source: model.RefundSourceAdmin, Operator: "t"})
	wantBiz(t, err, 0)
	if rf == nil || rf.Status != model.RefundFailed {
		t.Fatalf("子通道把退款结果覆盖成失败，退款应失败：%+v", rf)
	}
	e.verifyLedger()

	// 同一通道、没有子通道的商户：用平台参数，退款成功
	e.m = other
	o2 := e.paid(1000)
	if o2.SubChannelID != 0 {
		t.Fatal("该商户没有子通道")
	}
	rf2, err := e.a.Trade.Refund(e.ctx, trade.RefundInput{TradeNo: o2.TradeNo, Source: model.RefundSourceAdmin, Operator: "t"})
	if err != nil || rf2.Status != model.RefundSuccess {
		t.Fatalf("平台参数退款应成功：%+v %v", rf2, err)
	}
}

func TestSubChannelRefundQueryUsesOverlay(t *testing.T) {
	// 平台：退款直接成功、查询结果为失败；子通道：退款处理中。
	// 查询若误用平台参数会得到「成功」，用叠加后的参数则走 refund_query_result=fail
	e := newEnv(t, func(c *model.Channel) {
		c.Config = `{"secret":"` + mockSecret + `","refund_result":"success","refund_query_result":"fail"}`
	})
	e.sub(e.ch.ID, e.m.ID, map[string]string{"refund_result": "processing"})
	o := e.paid(1000)
	rf, err := e.a.Trade.Refund(e.ctx, trade.RefundInput{TradeNo: o.TradeNo, Source: model.RefundSourceAdmin, Operator: "t"})
	if err != nil || rf.Status != model.RefundProcessing {
		t.Fatalf("子通道退款应处理中：%+v %v", rf, err)
	}
	got, _ := e.a.Trade.RefundSync(e.ctx, rf.RefundNo)
	if got == nil || got.Status != model.RefundFailed {
		t.Fatalf("退款查询应使用叠加后的参数（期望失败）：%+v", got)
	}
	e.verifyLedger()
}

func TestSubChannelNotifyVerifiesWithOverlay(t *testing.T) {
	e := newEnv(t, directMode)
	e.sub(e.ch.ID, e.m.ID, map[string]string{"secret": subSecret})
	o := e.order(1000)

	notify := func(secret string) channel.Ack {
		form := mock.SignNotify(secret, o.TradeNo, o.PayAmount, "API"+o.TradeNo, "buyer@example.com")
		return e.a.Trade.HandleUpstreamNotify(e.ctx, trade.UpstreamNotify{TradeNo: o.TradeNo, Method: "POST", Form: form, ClientIP: "192.0.2.1"})
	}
	if ack := notify(mockSecret); string(ack.Body) == "success" {
		t.Fatal("用平台密钥签的通知不应通过子通道订单的验签")
	}
	if got := e.getOrder(o.TradeNo); got.Status != model.OrderUnpaid {
		t.Fatal("验签失败不应入账")
	}
	if ack := notify(subSecret); string(ack.Body) != "success" {
		t.Fatalf("子通道密钥签的通知应通过：%s", ack.Body)
	}
	if got := e.getOrder(o.TradeNo); got.Status != model.OrderPaid {
		t.Fatal("应已入账")
	}
}

func TestSubChannelDisabledOrDeletedAfterOrder(t *testing.T) {
	e := newEnv(t, func(c *model.Channel) {
		c.Config = `{"secret":"` + mockSecret + `","refund_result":"fail"}`
	})
	sc := e.sub(e.ch.ID, e.m.ID, map[string]string{"refund_result": "success"})
	o := e.paid(1000)
	if o.SubChannelID != sc.ID {
		t.Fatal("应选中子通道")
	}
	// 停用后：新订单不再使用；旧订单仍按子通道参数退款（平台参数会失败）
	if _, err := store.SubChannelUpdate(e.ctx, e.a.Pool, sc.ID, store.Fields{"status": model.SubChannelOff}); err != nil {
		t.Fatal(err)
	}
	e.a.Trade.InvalidateSubChannels(e.ctx)
	if n := e.order(1000); n.SubChannelID != 0 {
		t.Fatal("停用的子通道不应参与选路")
	}
	rf, err := e.a.Trade.Refund(e.ctx, trade.RefundInput{TradeNo: o.TradeNo, Amount: 300, Source: model.RefundSourceAdmin, Operator: "t"})
	if err != nil || rf.Status != model.RefundSuccess {
		t.Fatalf("已停用子通道的旧订单应仍用子通道参数退款：%+v %v", rf, err)
	}

	// 删除后：报错，绝不退回平台参数
	if _, err := store.SubChannelDelete(e.ctx, e.a.Pool, sc.ID); err != nil {
		t.Fatal(err)
	}
	e.a.Trade.InvalidateSubChannels(e.ctx)
	if _, _, _, err := e.a.Trade.ChannelForOrder(e.ctx, o); err == nil {
		t.Fatal("子通道已删除时应报错")
	}
	_, err = e.a.Trade.Refund(e.ctx, trade.RefundInput{TradeNo: o.TradeNo, Amount: 300, Source: model.RefundSourceAdmin, Operator: "t"})
	wantBiz(t, err, model.CodeNoChannel)
	if got := e.getOrder(o.TradeNo); got.Refunded != 300 {
		t.Fatalf("删除子通道后的退款不应发生：refunded=%s", got.Refunded)
	}
	e.verifyLedger()
}

func TestSubChannelSelection(t *testing.T) {
	e := newEnv(t)
	e.noRateLimit()
	small := e.sub(e.ch.ID, e.m.ID, map[string]string{"refund_result": "success"}, func(s *model.SubChannel) { s.PayMax = amt(1000) })
	big := e.sub(e.ch.ID, e.m.ID, map[string]string{"refund_result": "success"}, func(s *model.SubChannel) { s.PayMin = amt(1001) })
	e.sub(e.ch.ID, e.m.ID, map[string]string{"refund_result": "success"}, func(s *model.SubChannel) { s.Weight = 0 })
	e.sub(e.ch.ID, e.m.ID, map[string]string{"refund_result": "success"}, func(s *model.SubChannel) { s.Status = model.SubChannelOff })
	e.sub(e.ch.ID, e.m.ID, map[string]string{"refund_result": "success"}, func(s *model.SubChannel) { s.Status = model.SubChannelPending })
	for i := 0; i < 20; i++ {
		if o := e.order(500); o.SubChannelID != small.ID {
			t.Fatalf("5.00 元应走金额区间内的子通道 %d，得到 %d", small.ID, o.SubChannelID)
		}
		if o := e.order(2000); o.SubChannelID != big.ID {
			t.Fatalf("20.00 元应走子通道 %d，得到 %d", big.ID, o.SubChannelID)
		}
	}
}

func TestSubChannelWeightedRandom(t *testing.T) {
	e := newEnv(t)
	e.noRateLimit()
	a := e.sub(e.ch.ID, e.m.ID, map[string]string{"refund_result": "success"}, func(s *model.SubChannel) { s.Weight = 1 })
	b := e.sub(e.ch.ID, e.m.ID, map[string]string{"refund_result": "success"}, func(s *model.SubChannel) { s.Weight = 3 })
	seen := map[int64]int{}
	for i := 0; i < 120; i++ {
		seen[e.order(100).SubChannelID]++
	}
	if seen[a.ID] == 0 || seen[b.ID] == 0 || seen[a.ID]+seen[b.ID] != 120 {
		t.Fatalf("按权重随机应两个都能选到：%v", seen)
	}
	if seen[b.ID] < seen[a.ID] {
		t.Fatalf("权重 3 的子通道应多于权重 1 的：%v", seen)
	}
}

func TestSubChannelMerchantSourceOnlyOnDirect(t *testing.T) {
	e := newEnv(t)
	self := func(s *model.SubChannel) { s.Source = model.SubSourceMerchant }
	e.sub(e.ch.ID, e.m.ID, map[string]string{"secret": subSecret}, self)
	if o := e.order(1000); o.SubChannelID != 0 {
		t.Fatal("商户自助添加的子通道在平台代收通道下不应生效")
	}

	direct := e.channel(func(c *model.Channel) { c.Mode = model.ChannelModeDirect })
	sc := e.sub(direct.ID, e.m.ID, map[string]string{"secret": subSecret}, self)
	o := e.order(1000, func(in *trade.CreateOrderInput) { in.ChannelID = direct.ID })
	if o.SubChannelID != sc.ID {
		t.Fatalf("直清通道下商户自助子通道应生效：%d", o.SubChannelID)
	}
}

func TestSubChannelRequired(t *testing.T) {
	e := newEnv(t)
	yes := true
	if _, err := store.ChannelSetFeatures(e.ctx, e.a.Pool, e.ch.ID, nil, &yes, nil); err != nil {
		t.Fatal(err)
	}
	e.a.Trade.InvalidateChannels(e.ctx)
	_, err := e.a.Trade.CreateOrder(e.ctx, e.input(1000))
	wantBiz(t, err, model.CodeNoChannel)

	// 自动选路时把「必须子通道而没有」的通道排除，改走其它通道
	plain := e.channel()
	for i := 0; i < 10; i++ {
		if o := e.order(1000); o.ChannelID != plain.ID {
			t.Fatalf("应排除必须使用子通道的通道：%d", o.ChannelID)
		}
	}
	sc := e.sub(e.ch.ID, e.m.ID, map[string]string{"refund_result": "success"})
	got := map[int64]bool{}
	for i := 0; i < 30; i++ {
		o := e.order(1000)
		got[o.ChannelID] = true
		if o.ChannelID == e.ch.ID && o.SubChannelID != sc.ID {
			t.Fatal("必须子通道的通道应带上子通道")
		}
	}
	if !got[e.ch.ID] {
		t.Fatal("有了子通道后该通道应重新参与选路")
	}

	// 充值不用子通道：必须子通道的通道对充值不可用
	for i := 0; i < 10; i++ {
		o := e.order(1000, func(in *trade.CreateOrderInput) {
			in.BizType, in.OutTradeNo, in.NotifyURL = model.BizRecharge, "", ""
		})
		if o.ChannelID != plain.ID || o.SubChannelID != 0 {
			t.Fatalf("充值不应使用子通道：%+v", o)
		}
	}
}

func TestSubChannelNotUsedForRecharge(t *testing.T) {
	e := newEnv(t)
	e.sub(e.ch.ID, e.m.ID, map[string]string{"refund_result": "success"})
	o := e.order(1000, func(in *trade.CreateOrderInput) {
		in.BizType, in.OutTradeNo, in.NotifyURL = model.BizRecharge, "", ""
	})
	if o.SubChannelID != 0 {
		t.Fatal("余额充值的钱必须进平台账户，不使用子通道")
	}
}

func TestSubChannelSpecifiedByMerchant(t *testing.T) {
	e := newEnv(t)
	auto := e.sub(e.ch.ID, e.m.ID, map[string]string{"refund_result": "success"})
	manual := e.sub(e.ch.ID, e.m.ID, map[string]string{"refund_result": "success"}, func(s *model.SubChannel) { s.Weight = 0 })
	for i := 0; i < 5; i++ {
		if o := e.order(1000); o.SubChannelID != auto.ID {
			t.Fatal("权重 0 的子通道不参与自动选择")
		}
	}
	o := e.order(1000, func(in *trade.CreateOrderInput) { in.SubChannelID = manual.ID })
	if o.SubChannelID != manual.ID || o.ChannelID != e.ch.ID {
		t.Fatalf("指定子通道应生效：%+v", o)
	}

	// 别的商户的子通道
	otherSub := e.sub(e.ch.ID, newMerchant(e), map[string]string{"refund_result": "success"})
	_, err := e.a.Trade.CreateOrder(e.ctx, e.input(1000, func(in *trade.CreateOrderInput) { in.SubChannelID = otherSub.ID }))
	wantBiz(t, err, model.CodeNoChannel)

	// 与支付方式不匹配（子通道挂在微信通道下，订单是支付宝）
	wx := e.channel(func(c *model.Channel) { c.PayTypeID = testutil.PayTypeWxpay })
	wxSub := e.sub(wx.ID, e.m.ID, map[string]string{"refund_result": "success"})
	_, err = e.a.Trade.CreateOrder(e.ctx, e.input(1000, func(in *trade.CreateOrderInput) { in.SubChannelID = wxSub.ID }))
	wantBiz(t, err, model.CodeNoChannel)

	// 停用的子通道不能指定
	if _, err := store.SubChannelUpdate(e.ctx, e.a.Pool, manual.ID, store.Fields{"status": model.SubChannelOff}); err != nil {
		t.Fatal(err)
	}
	e.a.Trade.InvalidateSubChannels(e.ctx)
	_, err = e.a.Trade.CreateOrder(e.ctx, e.input(1000, func(in *trade.CreateOrderInput) { in.SubChannelID = manual.ID }))
	wantBiz(t, err, model.CodeNoChannel)

	// 收银台下单（不带支付方式）时记下指定的子通道，买家选择支付方式时按它选路
	wxSub2 := e.sub(wx.ID, e.m.ID, map[string]string{"refund_result": "success"}, func(s *model.SubChannel) { s.Weight = 0 })
	c := e.order(1000, func(in *trade.CreateOrderInput) { in.PayType = ""; in.SubChannelID = wxSub2.ID })
	if c.ChannelID != 0 {
		t.Fatal("收银台订单尚未选路")
	}
	paidO, _, err := e.a.Trade.PayOrder(e.ctx, c, trade.PayInput{TradeNo: c.TradeNo, PayType: "wxpay", Method: channel.MethodWeb, Device: channel.DevicePC})
	if err != nil {
		t.Fatalf("PayOrder: %v", err)
	}
	if paidO.SubChannelID != wxSub2.ID || paidO.ChannelID != wx.ID {
		t.Fatalf("收银台选路应使用下单时指定的子通道：%+v", paidO)
	}
}

func TestSubChannelCacheInvalidation(t *testing.T) {
	e := newEnv(t)
	if o := e.order(1000); o.SubChannelID != 0 {
		t.Fatal("尚无子通道")
	}
	sealed, _ := e.a.Secret.SealJSON(map[string]string{"refund_result": "success"})
	sc := &model.SubChannel{ChannelID: e.ch.ID, MerchantID: e.m.ID, Name: "缓存测试", Status: model.SubChannelOn, Weight: 1, Config: sealed}
	if err := store.SubChannelInsert(e.ctx, e.a.Pool, sc); err != nil {
		t.Fatal(err)
	}
	if o := e.order(1000); o.SubChannelID != 0 {
		t.Fatal("未失效前仍使用缓存快照")
	}
	e.a.Trade.InvalidateSubChannels(e.ctx)
	if o := e.order(1000); o.SubChannelID != sc.ID {
		t.Fatalf("失效后应选中新子通道：%d", o.SubChannelID)
	}
}

// ---------------------------------------------------------------- 平台代收通道下的子通道不能覆盖凭证

// 攻击场景：有权编辑子通道的人给平台代收通道挂一个带自己通知密钥的子通道，再用这把密钥伪造支付成功通知。
// 这样的子通道（即使已经在库里）不参与选路；订单走平台通道自身的参数，伪造的通知验签失败、不入账。
func TestSubChannelCredentialOverrideIgnoredOnPlatformChannel(t *testing.T) {
	e := newEnv(t) // 平台代收
	const attacker = "attacker-controlled-notify-secret-0123456789"
	bad := e.sub(e.ch.ID, e.m.ID, map[string]string{"secret": attacker, "refund_result": "success"})

	o := e.order(1000)
	if o.SubChannelID != 0 {
		t.Fatalf("覆盖了凭证的子通道不应在平台代收通道下被选中：%d", o.SubChannelID)
	}
	_, _, ch, err := e.a.Trade.ChannelForOrder(e.ctx, o)
	if err != nil || ch.Config["secret"] != mockSecret {
		t.Fatalf("订单应使用平台通道自己的密钥：%v", err)
	}
	notify := func(o *model.Order, secret string) channel.Ack {
		form := mock.SignNotify(secret, o.TradeNo, o.PayAmount, "API"+o.TradeNo, "buyer@example.com")
		return e.a.Trade.HandleUpstreamNotify(e.ctx, trade.UpstreamNotify{TradeNo: o.TradeNo, Method: "POST", Form: form, ClientIP: "192.0.2.1"})
	}
	if ack := notify(o, attacker); string(ack.Body) == "success" {
		t.Fatal("用子通道里的密钥伪造的通知不应通过验签")
	}
	if e.getOrder(o.TradeNo).Status != model.OrderUnpaid || e.balance() != 0 {
		t.Fatal("伪造的通知不能入账")
	}

	// 商户用 channel_id 直接指定它也不行
	_, err = e.a.Trade.CreateOrder(e.ctx, e.input(1000, func(in *trade.CreateOrderInput) { in.SubChannelID = bad.ID }))
	wantBiz(t, err, model.CodeNoChannel)

	// 通道开启「必须使用子通道」时，它不算可用的子通道
	yes := true
	if _, err := store.ChannelSetFeatures(e.ctx, e.a.Pool, e.ch.ID, nil, &yes, nil); err != nil {
		t.Fatal(err)
	}
	e.a.Trade.InvalidateChannels(e.ctx)
	_, err = e.a.Trade.CreateOrder(e.ctx, e.input(1000))
	wantBiz(t, err, model.CodeNoChannel)

	// 没有订单的场景（如登记分账接收方）同样取不到它的参数
	if _, _, _, err := e.a.Trade.ChannelWithSub(e.ctx, e.ch.ID, bad.ID); err == nil {
		t.Fatal("平台代收通道下覆盖了凭证的子通道不应能取到通道参数")
	}
}

// 已经用了这种子通道的平台代收订单（规则收紧之前下的单，或子通道事后被改成带凭证的）：
// 取不到通道参数，用子通道密钥签的通知不入账，查单 / 退款也不会用它的凭证发出去。
func TestSubChannelCredentialOverrideBlocksExistingPlatformOrders(t *testing.T) {
	e := newEnv(t)
	const attacker = "attacker-controlled-notify-secret-0123456789"
	sc := e.sub(e.ch.ID, e.m.ID, map[string]string{"refund_result": "fail"})
	o := e.order(1000)
	if o.SubChannelID != sc.ID {
		t.Fatal("只覆盖标识的子通道应被选中")
	}
	// 子通道被改成带凭证的（直接改库，模拟规则收紧之前保存的数据）
	sealed, err := e.a.Secret.SealJSON(map[string]string{"refund_result": "fail", "secret": attacker})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.SubChannelUpdate(e.ctx, e.a.Pool, sc.ID, store.Fields{"config": sealed}); err != nil {
		t.Fatal(err)
	}
	e.a.Trade.InvalidateSubChannels(e.ctx)

	if _, _, _, err := e.a.Trade.ChannelForOrder(e.ctx, o); err == nil {
		t.Fatal("平台代收订单不应再取到覆盖了凭证的子通道参数")
	} else {
		wantBiz(t, err, model.CodeNoChannel)
	}
	if _, _, err := e.a.Trade.OrderChannel(e.ctx, o); err == nil {
		t.Fatal("买家页面也不应取到")
	}
	for _, secret := range []string{attacker, mockSecret} {
		form := mock.SignNotify(secret, o.TradeNo, o.PayAmount, "API"+o.TradeNo, "buyer@example.com")
		ack := e.a.Trade.HandleUpstreamNotify(e.ctx, trade.UpstreamNotify{TradeNo: o.TradeNo, Method: "POST", Form: form, ClientIP: "192.0.2.1"})
		if string(ack.Body) == "success" {
			t.Fatal("这笔订单的通知不应入账")
		}
	}
	if _, err := e.a.Trade.SyncUpstream(e.ctx, o.TradeNo); err == nil {
		t.Fatal("查单应报错")
	}
	if e.getOrder(o.TradeNo).Status != model.OrderUnpaid || e.balance() != 0 {
		t.Fatal("不应入账")
	}

	// 清掉凭证之后恢复可用
	sealed, _ = e.a.Secret.SealJSON(map[string]string{"refund_result": "fail"})
	if _, err := store.SubChannelUpdate(e.ctx, e.a.Pool, sc.ID, store.Fields{"config": sealed}); err != nil {
		t.Fatal(err)
	}
	e.a.Trade.InvalidateSubChannels(e.ctx)
	if _, _, ch, err := e.a.Trade.ChannelForOrder(e.ctx, o); err != nil || ch.Config["refund_result"] != "fail" || ch.Config["secret"] != mockSecret {
		t.Fatalf("清掉凭证后应恢复：%v", err)
	}
}

// 按订单下单时的通道模式判断：直清时下的单在通道改成平台代收之后仍能用原来的子通道参数（它入账时不给商户记余额）；
// 通道改成代收之后的新订单不再使用带凭证的子通道。反过来，代收时下的单不会因为通道后来改成直清而放行。
func TestSubChannelCredentialRuleFollowsOrderMode(t *testing.T) {
	e := newEnv(t, directMode)
	sc := e.sub(e.ch.ID, e.m.ID, map[string]string{"secret": subSecret})
	old := e.order(1000)
	if old.SubChannelID != sc.ID || old.ChannelMode != model.ChannelModeDirect {
		t.Fatalf("直清通道下带凭证的子通道应生效：%+v", old)
	}

	setMode := func(mode int16) {
		t.Helper()
		e.exec(`UPDATE channels SET mode = $2 WHERE id = $1`, e.ch.ID, mode)
		e.a.Trade.InvalidateChannels(e.ctx)
	}
	setMode(model.ChannelModePlatform)
	if o := e.order(1000); o.SubChannelID != 0 || o.ChannelMode != model.ChannelModePlatform {
		t.Fatalf("通道改成平台代收后，新订单不应使用带凭证的子通道：%+v", o)
	}
	if _, _, ch, err := e.a.Trade.ChannelForOrder(e.ctx, old); err != nil || ch.Config["secret"] != subSecret {
		t.Fatalf("直清时下的订单应仍能用子通道参数：%v", err)
	}

	// 代收订单被（直接改库）挂到带凭证的子通道上，随后通道改回直清：仍然拒绝
	platform := e.order(1000)
	e.exec(`UPDATE orders SET sub_channel_id = $2 WHERE trade_no = $1`, platform.TradeNo, sc.ID)
	setMode(model.ChannelModeDirect)
	if _, _, _, err := e.a.Trade.ChannelForOrder(e.ctx, e.getOrder(platform.TradeNo)); err == nil {
		t.Fatal("平台代收时下的订单不应因为通道改成直清而用上带凭证的子通道")
	}
	if _, _, ch, err := e.a.Trade.ChannelForOrder(e.ctx, old); err != nil || ch.Config["secret"] != subSecret {
		t.Fatalf("直清订单不受影响：%v", err)
	}
	// 叠加结果已被直清订单缓存之后，代收订单同样取不到
	if _, _, _, err := e.a.Trade.ChannelForOrder(e.ctx, e.getOrder(platform.TradeNo)); err == nil {
		t.Fatal("缓存命中时也必须拒绝平台代收订单")
	}
}
