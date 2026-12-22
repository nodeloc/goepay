package growth_test

import (
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/growth"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
)

func (e *env) group(name string, price money.Amount, days int) *model.MerchantGroup {
	e.t.Helper()
	g := testutil.NewGroup(e.t, e.a.Pool, func(g *model.MerchantGroup) { g.Name = name })
	if _, err := e.g.SetGroupPlan(e.ctx, growth.GroupPlanInput{GroupID: g.ID, Buyable: true, Price: price, DurationDays: days, Description: name + "说明"}); err != nil {
		e.t.Fatal(err)
	}
	return g
}

func TestGroupBuyRenewSwitchExpire(t *testing.T) {
	e := newEnv(t)
	e.conf(map[string]string{sysconf.KeyGroupBuyOpen: "1", sysconf.KeyGroupSwitchCredit: "1"})
	clock := testutil.NewClock(time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC))
	g := e.withClock(clock)
	silver := e.group("白银", 3000, 30)
	gold := e.group("黄金", 9000, 30)
	m := e.merchant()
	e.give(m.ID, 100000)

	// 购买 2 个周期
	o, replayed, err := g.BuyGroup(e.ctx, growth.GroupBuyInput{MerchantID: m.ID, GroupID: silver.ID, Periods: 2, RequestID: rid("g")})
	if err != nil || replayed {
		t.Fatalf("购买：%v", err)
	}
	if o.Kind != model.GroupOrderBuy || o.Amount != 6000 || o.FromGroupID != 0 {
		t.Fatalf("购买记录不对：%+v", o)
	}
	wantExp := clock.Now().Add(60 * 24 * time.Hour)
	if o.ExpireAfter == nil || !o.ExpireAfter.Equal(wantExp) {
		t.Fatalf("到期时间 %v，期望 %v", o.ExpireAfter, wantExp)
	}
	if mm := e.get(m.ID); mm.GroupID != silver.ID || mm.Balance != 100000-6000 {
		t.Fatalf("改组或扣款不对：group=%d balance=%s", mm.GroupID, mm.Balance)
	}
	if recs := e.records(m.ID, model.BalGroupBuy); len(recs) != 1 || recs[0].TradeNo != o.OrderNo {
		t.Fatalf("购买流水：%+v", recs)
	}

	// 续费 1 个周期：在原到期时间上顺延
	clock.Advance(10 * 24 * time.Hour)
	o2, _, err := g.BuyGroup(e.ctx, growth.GroupBuyInput{MerchantID: m.ID, GroupID: silver.ID, Periods: 1, RequestID: rid("g")})
	if err != nil {
		t.Fatal(err)
	}
	if o2.Kind != model.GroupOrderRenew || !o2.ExpireAfter.Equal(wantExp.Add(30*24*time.Hour)) {
		t.Fatalf("续费：%+v", o2)
	}

	// 更换到黄金：剩余 80 天 × 30 元 / 30 天 = 80 元折抵，新组 90 元，实付 10 元
	q, err := g.QuoteGroup(e.ctx, m.ID, gold.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if q.Kind != model.GroupOrderSwitch || q.Credit != 8000 || q.Amount != 1000 {
		t.Fatalf("更换报价：%+v", q)
	}
	o3, _, err := g.BuyGroup(e.ctx, growth.GroupBuyInput{MerchantID: m.ID, GroupID: gold.ID, Periods: 1, RequestID: rid("g")})
	if err != nil || o3.Amount != 1000 || o3.FromGroupID != silver.ID {
		t.Fatalf("更换：%v %+v", err, o3)
	}
	term, err := store.GroupTermGet(e.ctx, e.a.Pool, m.ID)
	if err != nil || term.FallbackGroupID != 0 || term.GroupID != gold.ID {
		t.Fatalf("到期记录：%+v %v", term, err)
	}
	e.verify(m.ID)

	// 到期前不回落
	if n, err := g.ExpireGroups(e.ctx, 100); err != nil || n != 0 {
		t.Fatalf("未到期：n=%d err=%v", n, err)
	}
	// 到期回落到默认组，第二次执行不再处理
	clock.Advance(31 * 24 * time.Hour)
	if n, err := g.ExpireGroups(e.ctx, 100); err != nil || n != 1 {
		t.Fatalf("到期处理：n=%d err=%v", n, err)
	}
	if n, err := g.ExpireGroups(e.ctx, 100); err != nil || n != 0 {
		t.Fatalf("重复处理：n=%d err=%v", n, err)
	}
	if mm := e.get(m.ID); mm.GroupID != 0 {
		t.Fatalf("应回落到默认组，实际 %d", mm.GroupID)
	}
	list, total, err := store.GroupOrderList(e.ctx, e.a.Pool, store.GroupOrderFilter{MerchantID: m.ID}, store.Page{})
	if err != nil || total != 4 || list[0].Kind != model.GroupOrderExpire {
		t.Fatalf("购买记录：total=%d %v", total, err)
	}
}

func TestGroupExpireAfterManualChange(t *testing.T) {
	e := newEnv(t)
	e.conf(map[string]string{sysconf.KeyGroupBuyOpen: "1"})
	clock := testutil.NewClock(time.Now())
	g := e.withClock(clock)
	silver := e.group("白银", 100, 1)
	other := testutil.NewGroup(t, e.a.Pool)
	m := e.merchant()
	e.give(m.ID, 1000)
	if _, _, err := g.BuyGroup(e.ctx, growth.GroupBuyInput{MerchantID: m.ID, GroupID: silver.ID, Periods: 1, RequestID: rid("g")}); err != nil {
		t.Fatal(err)
	}
	// 后台手动改到其它组：到期时只清除记录，不改组
	if _, err := store.MerchantSetGroup(e.ctx, e.a.Pool, m.ID, other.ID); err != nil {
		t.Fatal(err)
	}
	clock.Advance(48 * time.Hour)
	if _, err := g.ExpireGroups(e.ctx, 100); err != nil {
		t.Fatal(err)
	}
	if mm := e.get(m.ID); mm.GroupID != other.ID {
		t.Fatalf("手动指定的组不应被改动，实际 %d", mm.GroupID)
	}
	if term, _ := store.GroupTermGet(e.ctx, e.a.Pool, m.ID); term != nil {
		t.Fatalf("到期记录应被清除：%+v", term)
	}
}

func TestGroupBuyRules(t *testing.T) {
	e := newEnv(t)
	silver := e.group("白银", 3000, 30)
	forever := e.group("永久", 5000, 0)
	hidden := testutil.NewGroup(t, e.a.Pool)
	m := e.merchant()
	e.give(m.ID, 4000)
	buy := func(gid int64, periods int) error {
		_, _, err := e.g.BuyGroup(e.ctx, growth.GroupBuyInput{MerchantID: m.ID, GroupID: gid, Periods: periods, RequestID: rid("g")})
		return err
	}
	wantBiz(t, buy(silver.ID, 1), model.CodeFeatureClosed)
	e.conf(map[string]string{sysconf.KeyGroupBuyOpen: "1", sysconf.KeyGroupBuyMaxPeriods: "3"})
	wantStatus(t, buy(hidden.ID, 1), 404) // 未设置售卖
	wantStatus(t, buy(0, 1), 404)         // 默认组
	wantStatus(t, buy(silver.ID, 4), 400) // 超过最大周期数
	wantStatus(t, buy(forever.ID, 2), 400)
	wantBiz(t, buy(forever.ID, 1), model.CodeInsufficientBalance)
	if err := buy(silver.ID, 1); err != nil {
		t.Fatal(err)
	}
	e.give(m.ID, 10000)
	if err := buy(forever.ID, 1); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, buy(forever.ID, 1), 422) // 已是永久有效
	if _, err := e.g.SetGroupPlan(e.ctx, growth.GroupPlanInput{GroupID: 0, Buyable: true}); err == nil {
		t.Fatal("默认组不能设为可购买")
	}

	ov, err := e.g.GroupOverview(e.ctx, m.ID)
	if err != nil || ov.Current.GroupID != forever.ID || !ov.Current.Purchased || ov.Current.ExpireAt != nil {
		t.Fatalf("概览：%+v %v", ov, err)
	}
	if len(ov.Plans) != 2 {
		t.Fatalf("可购买的组应有 2 个，实际 %d", len(ov.Plans))
	}
	e.verify(m.ID)
}

func TestGroupBuyIdempotent(t *testing.T) {
	e := newEnv(t)
	e.conf(map[string]string{sysconf.KeyGroupBuyOpen: "1"})
	silver := e.group("白银", 1000, 30)
	m := e.merchant()
	e.give(m.ID, 100000)
	key := rid("same")
	errs := parallel(10, func(int) error {
		_, _, err := e.g.BuyGroup(bg(), growth.GroupBuyInput{MerchantID: m.ID, GroupID: silver.ID, Periods: 1, RequestID: key})
		return err
	})
	for _, err := range errs {
		if err != nil {
			if be, ok := model.AsBizError(err); !ok || be.HTTPStatus != 409 {
				t.Fatalf("意外错误：%v", err)
			}
		}
	}
	if got := e.balance(m.ID); got != 100000-1000 {
		t.Fatalf("只应扣一次，余额 %s", got)
	}
	_, _, err := e.g.BuyGroup(e.ctx, growth.GroupBuyInput{MerchantID: m.ID, GroupID: silver.ID, Periods: 2, RequestID: key})
	wantBiz(t, err, model.CodeRequestReplay)

	// 不同请求编号的并发续费：串行执行，到期时间累加
	errs = parallel(5, func(int) error {
		_, _, err := e.g.BuyGroup(bg(), growth.GroupBuyInput{MerchantID: m.ID, GroupID: silver.ID, Periods: 1, RequestID: rid("r")})
		return err
	})
	if okCount(errs) != 5 {
		t.Fatalf("并发续费：%v", errs)
	}
	if got := e.balance(m.ID); got != 100000-6000 {
		t.Fatalf("余额 %s", got)
	}
	e.verify(m.ID)
}

// 修复前失败：续费把记录的单价改成新价，之前低价买的时长也按新价折抵——
// 10 元买 12 个周期、涨到 100 元后续费 1 个周期，能折抵 1300 元（实付只有 220 元）。
func TestGroupRenewKeepsPaidValue(t *testing.T) {
	e := newEnv(t)
	e.conf(map[string]string{sysconf.KeyGroupBuyOpen: "1", sysconf.KeyGroupSwitchCredit: "1"})
	clock := testutil.NewClock(time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC))
	g := e.withClock(clock)
	silver := e.group("白银", 1000, 30)
	gold := e.group("黄金", 200000, 30)
	m := e.merchant()
	e.give(m.ID, 1000000)
	buy := func(gid int64, n int) *model.GroupOrder {
		t.Helper()
		o, _, err := g.BuyGroup(e.ctx, growth.GroupBuyInput{MerchantID: m.ID, GroupID: gid, Periods: n, RequestID: rid("g")})
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	credit := func() money.Amount {
		t.Helper()
		q, err := g.QuoteGroup(e.ctx, m.ID, gold.ID, 1)
		if err != nil {
			t.Fatal(err)
		}
		return q.Credit
	}
	buy(silver.ID, 12)
	if c := credit(); c != 12000 {
		t.Fatalf("刚买时折抵应等于实付：%s", c)
	}
	if _, err := g.SetGroupPlan(e.ctx, growth.GroupPlanInput{GroupID: silver.ID, Buyable: true, Price: 10000, DurationDays: 30}); err != nil {
		t.Fatal(err)
	}
	buy(silver.ID, 1)
	if c := credit(); c != 22000 {
		t.Fatalf("续费后折抵应为实付合计 220.00，实际 %s", c)
	}
	// 时间过半，价值减半
	clock.Advance(195 * 24 * time.Hour)
	if c := credit(); c != 11000 {
		t.Fatalf("过半后折抵 %s", c)
	}

	// 后台延长：赠送的时长不值钱；缩短：按比例减少；改永久再改回：不增不减
	at := func(days int) *time.Time { x := clock.Now().Add(time.Duration(days) * 24 * time.Hour); return &x }
	for _, c := range []struct {
		exp  *time.Time
		want money.Amount
	}{{at(390), 11000}, {at(195), 5500}, {nil, 0}, {at(195), 5500}} {
		if _, err := g.SetGroupTerm(e.ctx, m.ID, c.exp, false); err != nil {
			t.Fatal(err)
		}
		if got := credit(); got != c.want {
			t.Fatalf("到期改为 %v 后折抵 %s，期望 %s", c.exp, got, c.want)
		}
	}

	before := e.get(m.ID).Balance
	if o := buy(gold.ID, 1); o.Credit != 5500 || o.Amount != 194500 || e.get(m.ID).Balance != before-194500 {
		t.Fatalf("更换：%+v", o)
	}
	e.verify(m.ID)
}

// 迁移之前的到期记录没有 paid_value：折抵仍按原单价计算，续费后转为记录价值。
func TestGroupLegacyTermValue(t *testing.T) {
	e := newEnv(t)
	e.conf(map[string]string{sysconf.KeyGroupBuyOpen: "1", sysconf.KeyGroupSwitchCredit: "1"})
	clock := testutil.NewClock(time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC))
	g := e.withClock(clock)
	silver := e.group("白银", 10000, 30)
	gold := e.group("黄金", 200000, 30)
	m := e.merchant()
	e.give(m.ID, 1000000)
	if _, err := store.MerchantSetGroup(e.ctx, e.a.Pool, m.ID, silver.ID); err != nil {
		t.Fatal(err)
	}
	exp := clock.Now().Add(360 * 24 * time.Hour)
	if err := store.GroupTermUpsert(e.ctx, e.a.Pool, &model.GroupTerm{MerchantID: m.ID, GroupID: silver.ID,
		UnitPrice: 1000, UnitDays: 30, StartedAt: clock.Now(), ExpireAt: &exp}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []money.Amount{12000, 22000} {
		q, err := g.QuoteGroup(e.ctx, m.ID, gold.ID, 1)
		if err != nil || q.Credit != want {
			t.Fatalf("折抵 %+v %v，期望 %s", q, err, want)
		}
		if want == 12000 {
			if _, _, err := g.BuyGroup(e.ctx, growth.GroupBuyInput{MerchantID: m.ID, GroupID: silver.ID, Periods: 1, RequestID: rid("g")}); err != nil {
				t.Fatal(err)
			}
		}
	}
	e.verify(m.ID)
}
