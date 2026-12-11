package trade_test

import (
	"testing"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/trade"
	"github.com/nodeloc/goepay/internal/testutil"
)

func TestRouteDayLimitSwitchesChannel(t *testing.T) {
	// 通道 A 日限额 30.00；通道 B 不限。用「指定通道 A」的规则验证达到限额后报错，用「自动」验证会切到 B
	e := newEnv(t, func(c *model.Channel) { c.DayLimit = 3000 })
	a := e.ch
	only := newGroupWithRule(e, model.GroupPayRule{Mode: model.RuleChannel, ChannelID: &a.ID})
	e.useGroup(only)

	e.paid(2000) // 累计 20.00，未到限额
	e.paid(2000) // 判定时累计 20.00 < 30.00，仍可用；支付后累计 40.00
	if amt, n, err := e.a.Trade.ChannelDayUsage(e.ctx, a.ID); err != nil || amt != 4000 || n != 2 {
		t.Fatalf("通道日计数不正确：%s %d %v", amt, n, err)
	}
	_, err := e.a.Trade.CreateOrder(e.ctx, e.input(100))
	wantBiz(t, err, model.CodeNoChannel)

	// 换成自动规则并增加通道 B：自动切换
	b := e.channel()
	auto := newGroupWithRule(e, model.GroupPayRule{Mode: model.RuleAuto})
	e.useGroup(auto)
	for i := 0; i < 10; i++ {
		if o := e.order(100); o.ChannelID != b.ID {
			t.Fatalf("通道 A 达到日限额后应全部走通道 B，得到 %d", o.ChannelID)
		}
	}
	// 未支付的订单不占限额
	if amt, _, _ := e.a.Trade.ChannelDayUsage(e.ctx, b.ID); amt != 0 {
		t.Fatalf("未支付不应累加：%s", amt)
	}
}

func TestRouteDayMaxOrdersAndAmountRange(t *testing.T) {
	min, max := money.Amount(500), money.Amount(5000)
	e := newEnv(t, func(c *model.Channel) { c.DayMaxOrders = 1; c.PayMin, c.PayMax = &min, &max })

	// 金额区间
	_, err := e.a.Trade.CreateOrder(e.ctx, e.input(499))
	wantBiz(t, err, model.CodeNoChannel)
	_, err = e.a.Trade.CreateOrder(e.ctx, e.input(5001))
	wantBiz(t, err, model.CodeNoChannel)

	// 日笔数：支付成功 1 笔后停用
	e.paid(1000)
	_, err = e.a.Trade.CreateOrder(e.ctx, e.input(1000))
	wantBiz(t, err, model.CodeNoChannel)
}

func TestRouteRuleModes(t *testing.T) {
	e := newEnv(t)
	e.noRateLimit()
	a := e.ch
	b := e.channel(func(c *model.Channel) { c.RateBP = 9000 })

	// 没有规则 = 自动：两条通道都会被选到
	seen := map[int64]int{}
	for i := 0; i < 60; i++ {
		seen[e.order(100).ChannelID]++
	}
	if seen[a.ID] == 0 || seen[b.ID] == 0 {
		t.Fatalf("自动模式应在可用通道间随机：%v", seen)
	}

	// 指定通道
	e.useGroup(newGroupWithRule(e, model.GroupPayRule{Mode: model.RuleChannel, ChannelID: &b.ID}))
	for i := 0; i < 5; i++ {
		if o := e.order(100); o.ChannelID != b.ID || o.MerchantAmount != 90 {
			t.Fatalf("应走指定通道并按其费率计费：%+v", o)
		}
	}
	// 指定的通道被停用：报错而不是悄悄换通道
	e.exec(`UPDATE channels SET status = 0 WHERE id = $1`, b.ID)
	e.a.Trade.InvalidateChannels(e.ctx)
	_, err := e.a.Trade.CreateOrder(e.ctx, e.input(100))
	wantBiz(t, err, model.CodeNoChannel)

	// 关闭该支付方式
	e.useGroup(newGroupWithRule(e, model.GroupPayRule{Mode: model.RuleOff}))
	_, err = e.a.Trade.CreateOrder(e.ctx, e.input(100))
	wantBiz(t, err, model.CodeNoChannel)
	if types, _ := e.a.Trade.PayTypesFor(e.ctx, e.m.ID, 100, "pc"); len(types) != 0 {
		t.Fatalf("关闭后收银台不应列出该支付方式：%+v", types)
	}

	// 后台指定通道（内部场景）：不受组规则限制
	o, err := e.a.Trade.CreateOrder(e.ctx, e.input(100, func(in *trade.CreateOrderInput) {
		in.BizType, in.ChannelID = model.BizTest, a.ID
	}))
	if err != nil || o.ChannelID != a.ID {
		t.Fatalf("指定通道下单失败：%v", err)
	}
}

func TestRouteRollSequential(t *testing.T) {
	e := newEnv(t)
	e.noRateLimit()
	a, b, c := e.ch, e.channel(), e.channel()
	roll := testutil.NewRoll(t, e.a.Pool, []int64{a.ID, b.ID, c.ID})
	e.a.Trade.InvalidateRolls(e.ctx)
	e.useGroup(newGroupWithRule(e, model.GroupPayRule{Mode: model.RuleRoll, RollID: &roll.ID}))

	want := []int64{a.ID, b.ID, c.ID, a.ID, b.ID, c.ID, a.ID}
	for i, w := range want {
		if o := e.order(100); o.ChannelID != w {
			t.Fatalf("第 %d 笔应走通道 %d，得到 %d", i+1, w, o.ChannelID)
		}
	}
	// 停用 b：轮到它时顺延到下一条
	e.exec(`UPDATE channels SET status = 0 WHERE id = $1`, b.ID)
	e.a.Trade.InvalidateChannels(e.ctx)
	for i := 0; i < 6; i++ {
		if o := e.order(100); o.ChannelID == b.ID {
			t.Fatal("停用的通道不应再被选中")
		}
	}
	// 收银台列举支付方式不推进游标：恢复 b 后严格按 a → b → c 轮转
	e.exec(`UPDATE channels SET status = 1 WHERE id = $1`, b.ID)
	e.a.Trade.InvalidateChannels(e.ctx)
	order := []int64{a.ID, b.ID, c.ID}
	next := func(id int64) int64 {
		for i, v := range order {
			if v == id {
				return order[(i+1)%3]
			}
		}
		return 0
	}
	before := e.order(100).ChannelID
	for i := 0; i < 5; i++ {
		e.a.Trade.PayTypesFor(e.ctx, e.m.ID, 100, "pc")
	}
	if after := e.order(100).ChannelID; after != next(before) {
		t.Fatalf("列举支付方式不应推进轮询游标：%d 之后得到 %d", before, after)
	}
}

func TestRouteRollWeighted(t *testing.T) {
	e := newEnv(t)
	e.noRateLimit()
	a, b, z := e.ch, e.channel(), e.channel()
	roll := testutil.NewRoll(t, e.a.Pool, nil, func(r *model.ChannelRoll) {
		r.Kind = model.RollWeighted
		r.Items = []model.RollItem{{ChannelID: a.ID, Weight: 9}, {ChannelID: b.ID, Weight: 1}, {ChannelID: z.ID, Weight: 0}}
	})
	e.a.Trade.InvalidateRolls(e.ctx)
	e.useGroup(newGroupWithRule(e, model.GroupPayRule{Mode: model.RuleRoll, RollID: &roll.ID}))

	cnt := map[int64]int{}
	const n = 400
	for i := 0; i < n; i++ {
		cnt[e.order(100).ChannelID]++
	}
	if cnt[z.ID] != 0 {
		t.Fatalf("权重为 0 的通道不应被选中：%v", cnt)
	}
	// 期望 a ≈ 360、b ≈ 40；留出很宽的区间避免偶发失败（b 落在 [10, 90] 之外的概率极小）
	if cnt[b.ID] < 10 || cnt[b.ID] > 90 || cnt[a.ID]+cnt[b.ID] != n {
		t.Fatalf("权重 9:1 的分布不合理：%v", cnt)
	}
}

func TestRouteTimeWindowAndRecharge(t *testing.T) {
	e := newEnv(t)
	// 把通道的可用时段设成「当前小时的后两个小时」，此刻不可用
	h := int16(e.a.Now().In(model.Location).Hour())
	start, stop := (h+1)%24, (h+2)%24
	e.exec(`UPDATE channels SET time_start = $1, time_stop = $2 WHERE id = $3`, start, stop, e.ch.ID)
	e.a.Trade.InvalidateChannels(e.ctx)
	_, err := e.a.Trade.CreateOrder(e.ctx, e.input(100))
	wantBiz(t, err, model.CodeNoChannel)
	// 包含当前小时的跨夜时段可用
	e.exec(`UPDATE channels SET time_start = $1, time_stop = $2 WHERE id = $3`, (h+23)%24, (h+1)%24, e.ch.ID)
	e.a.Trade.InvalidateChannels(e.ctx)
	e.order(100)

	// 余额充值不能走商户直清通道
	e.exec(`UPDATE channels SET mode = 1 WHERE id = $1`, e.ch.ID)
	e.a.Trade.InvalidateChannels(e.ctx)
	_, err = e.a.Trade.CreateOrder(e.ctx, e.input(100, func(in *trade.CreateOrderInput) {
		in.BizType, in.OutTradeNo, in.NotifyURL = model.BizRecharge, "", ""
	}))
	wantBiz(t, err, model.CodeNoChannel)

	// 订单已选通道后通道被删除 / 插件不可用：Pay 给出明确错误
	o := e.order(100)
	e.exec(`UPDATE channels SET plugin = 'gone' WHERE id = $1`, e.ch.ID)
	e.a.Trade.InvalidateChannels(e.ctx)
	_, _, err = e.a.Trade.Pay(e.ctx, trade.PayInput{TradeNo: o.TradeNo, Method: channel.MethodWeb})
	wantBiz(t, err, model.CodeNoChannel)
}
