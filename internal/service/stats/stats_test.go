package stats_test

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/stats"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
)

type env struct {
	t     *testing.T
	ctx   context.Context
	pool  *pgxpool.Pool
	mr    *miniredis.Miniredis
	clock *testutil.Clock
	svc   *stats.Service
}

// 固定在业务日中午，避免测试在零点附近抖动。
func noon() time.Time {
	d := model.DateOf(time.Now())
	return d.Time().Add(12 * time.Hour)
}

func setup(t *testing.T) *env {
	t.Helper()
	pool := testutil.NewDB(t)
	c, mr := testutil.NewMiniRedis(t)
	clock := testutil.NewClock(noon())
	return &env{
		t: t, ctx: testutil.Ctx(t), pool: pool, mr: mr, clock: clock,
		svc: stats.New(stats.Deps{Pool: pool, Cache: c, Now: clock.Now}),
	}
}

// paid 插入一笔在 at 支付成功的订单并累加统计（模拟支付成功事务的两步）。
func (e *env) paid(merchantID, channelID int64, payType int, amount money.Amount, at time.Time) *model.Order {
	e.t.Helper()
	o := testutil.NewOrder(e.t, e.pool, merchantID, func(o *model.Order) {
		o.ChannelID, o.PayTypeID = channelID, payType
		o.Amount, o.PayAmount, o.MerchantAmount, o.Profit = amount, amount, amount-amount/10, amount/20
		o.CreatedAt = at.Add(-time.Minute)
		o.Status, o.PaidAt = model.OrderPaid, &at
	})
	if err := store.StatsAddPaid(e.ctx, e.pool, model.DateOf(at), merchantID, channelID, payType, o.PayAmount, o.MerchantAmount, o.Profit); err != nil {
		e.t.Fatal(err)
	}
	return o
}

func (e *env) unpaid(merchantID, channelID int64, payType int, at time.Time) {
	e.t.Helper()
	testutil.NewOrder(e.t, e.pool, merchantID, func(o *model.Order) {
		o.ChannelID, o.PayTypeID, o.CreatedAt = channelID, payType, at
	})
}

func TestDashboard(t *testing.T) {
	e := setup(t)
	m1 := testutil.NewMerchant(t, e.pool)
	m2 := testutil.NewMerchant(t, e.pool)
	// 仅为统计准备余额数字（不走账本；本测试不校验流水）
	if _, err := e.pool.Exec(e.ctx, `UPDATE merchants SET balance = CASE id WHEN $1 THEN 5000 ELSE 2500 END`, m1.ID); err != nil {
		t.Fatal(err)
	}
	ch1 := testutil.NewChannel(t, e.pool)
	ch2 := testutil.NewChannel(t, e.pool, func(c *model.Channel) { c.PayTypeID = testutil.PayTypeWxpay })
	now := e.clock.Now()
	yesterday := now.Add(-24 * time.Hour)

	e.paid(m1.ID, ch1.ID, testutil.PayTypeAlipay, 3000, now.Add(-2*time.Hour))
	e.paid(m1.ID, ch1.ID, testutil.PayTypeAlipay, 1000, now.Add(-time.Hour))
	e.paid(m2.ID, ch2.ID, testutil.PayTypeWxpay, 1000, now.Add(-30*time.Minute))
	e.unpaid(m2.ID, ch2.ID, testutil.PayTypeWxpay, now.Add(-10*time.Minute))
	e.paid(m1.ID, ch1.ID, testutil.PayTypeAlipay, 2000, yesterday)
	testutil.NewSettlement(t, e.pool, m1.ID, 1200)

	d, err := e.svc.Dashboard(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if d.Today.PaidCount != 3 || d.Today.PaidAmount != 5000 || d.Today.OrderCount != 4 {
		t.Fatalf("今日指标不对：%+v", d.Today)
	}
	if d.Today.SuccessRate != "75.00" {
		t.Fatalf("今日成功率 = %s，期望 75.00", d.Today.SuccessRate)
	}
	if d.Today.Profit != 250 || d.Today.AvgAmount != 1667 {
		t.Fatalf("利润 / 客单价不对：%+v", d.Today)
	}
	if d.Yesterday.PaidCount != 1 || d.Yesterday.PaidAmount != 2000 {
		t.Fatalf("昨日指标不对：%+v", d.Yesterday)
	}
	if d.AmountChange != "+150.00" {
		t.Fatalf("成交额环比 = %q，期望 +150.00", d.AmountChange)
	}
	if d.MerchantCnt != 2 || d.BalanceTotal != 7500 {
		t.Fatalf("商户总览不对：%d %d", d.MerchantCnt, d.BalanceTotal)
	}
	if d.PendingSett.Count != 1 || d.PendingSett.Amount != 1200 || d.Todo.Settlements != 1 {
		t.Fatalf("待结算不对：%+v %+v", d.PendingSett, d.Todo)
	}
	if len(d.Trend.Days) != 7 || len(d.Trend.Total) != 7 {
		t.Fatalf("趋势应为 7 天：%d", len(d.Trend.Days))
	}
	if last := d.Trend.Total[6]; last.PaidAmount != 5000 || last.OrderCount != 4 || last.Day != model.DateOf(now).String() {
		t.Fatalf("趋势最后一天不对：%+v", last)
	}
	if prev := d.Trend.Total[5]; prev.PaidAmount != 2000 {
		t.Fatalf("趋势昨日不对：%+v", prev)
	}
	if d.Trend.Total[0].PaidAmount != 0 || d.Trend.Total[0].SuccessRate != "0.00" {
		t.Fatalf("缺数据的日期应补 0：%+v", d.Trend.Total[0])
	}
	if len(d.Trend.Series) != 2 {
		t.Fatalf("趋势应有 2 个支付方式系列：%d", len(d.Trend.Series))
	}
	if len(d.PayTypes) != 2 || d.PayTypes[0].Name != "alipay" || d.PayTypes[0].Share != "80.00" || d.PayTypes[1].Share != "20.00" {
		t.Fatalf("支付方式占比不对：%+v", d.PayTypes)
	}
	if len(d.Channels) != 2 || d.Channels[0].ID != ch1.ID || d.Channels[0].Label != ch1.Name {
		t.Fatalf("通道排行不对：%+v", d.Channels)
	}
	if len(d.Merchants) != 2 || d.Merchants[0].ID != m1.ID || d.Merchants[0].PaidAmount != 4000 {
		t.Fatalf("商户排行不对：%+v", d.Merchants)
	}
	if len(d.RecentOrders) != 5 || d.RecentOrders[0].Status != model.OrderUnpaid {
		t.Fatalf("最近订单不对：%d", len(d.RecentOrders))
	}

	// 30 秒内命中缓存；过期后看到新数据
	e.paid(m1.ID, ch1.ID, testutil.PayTypeAlipay, 500, now.Add(-time.Minute))
	d2, err := e.svc.Dashboard(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if d2.Today.PaidCount != 3 {
		t.Fatalf("缓存期内应返回旧结果：%d", d2.Today.PaidCount)
	}
	e.mr.FastForward(stats.CacheTTL + time.Second)
	d3, err := e.svc.Dashboard(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if d3.Today.PaidCount != 4 || d3.Today.PaidAmount != 5500 {
		t.Fatalf("缓存过期后应返回新结果：%+v", d3.Today)
	}

	b, err := e.svc.Badges(e.ctx)
	if err != nil || b.Settlements != 1 {
		t.Fatalf("角标不对：%+v %v", b, err)
	}
}

func TestMerchantStatsIsolated(t *testing.T) {
	e := setup(t)
	m1 := testutil.NewMerchant(t, e.pool)
	m2 := testutil.NewMerchant(t, e.pool)
	ch := testutil.NewChannel(t, e.pool)
	now := e.clock.Now()
	e.paid(m1.ID, ch.ID, testutil.PayTypeAlipay, 3000, now.Add(-time.Hour))
	e.paid(m2.ID, ch.ID, testutil.PayTypeAlipay, 900, now.Add(-time.Hour))
	e.unpaid(m1.ID, ch.ID, testutil.PayTypeAlipay, now.Add(-time.Minute))

	s1, err := e.svc.MerchantStats(e.ctx, m1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if s1.Today.PaidAmount != 3000 || s1.Today.OrderCount != 2 || s1.Today.SuccessRate != "50.00" {
		t.Fatalf("商户 1 今日不对：%+v", s1.Today)
	}
	if s1.Total.PaidAmount != 3000 || s1.Month.PaidAmount != 3000 || len(s1.Trend) != 7 {
		t.Fatalf("商户 1 汇总不对：%+v", s1)
	}
	s2, err := e.svc.MerchantStats(e.ctx, m2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if s2.Today.PaidAmount != 900 || s2.Today.OrderCount != 1 {
		t.Fatalf("商户 2 不应看到其它商户的数据：%+v", s2.Today)
	}
}

func TestReport(t *testing.T) {
	e := setup(t)
	m1 := testutil.NewMerchant(t, e.pool)
	m2 := testutil.NewMerchant(t, e.pool)
	ch1 := testutil.NewChannel(t, e.pool)
	ch2 := testutil.NewChannel(t, e.pool, func(c *model.Channel) { c.PayTypeID = testutil.PayTypeWxpay })
	now := e.clock.Now()
	today := model.DateOf(now)
	e.paid(m1.ID, ch1.ID, testutil.PayTypeAlipay, 3000, now.Add(-time.Hour))
	e.paid(m2.ID, ch2.ID, testutil.PayTypeWxpay, 1000, now.Add(-time.Hour))
	e.unpaid(m2.ID, ch2.ID, testutil.PayTypeWxpay, now.Add(-time.Minute))
	e.paid(m1.ID, ch1.ID, testutil.PayTypeAlipay, 2000, now.Add(-48*time.Hour))
	if err := store.StatsAddRefund(e.ctx, e.pool, today, m1.ID, ch1.ID, testutil.PayTypeAlipay, 500); err != nil {
		t.Fatal(err)
	}

	q := stats.ReportQuery{From: today.AddDays(-3), To: today}
	rep, err := e.svc.Report(e.ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Dim != stats.DimDay || len(rep.Rows) != 4 {
		t.Fatalf("按天报表应有 4 行：%+v", rep)
	}
	if rep.Total.PaidAmount != 6000 || rep.Total.PaidCount != 3 || rep.Total.RefundAmount != 500 {
		t.Fatalf("合计不对：%+v", rep.Total)
	}
	last := rep.Rows[3]
	// 今天的下单数在读报表时回填：3 笔下单、2 笔成功
	if last.Key != today.String() || last.PaidAmount != 4000 || last.OrderCount != 3 || last.SuccessRate != "66.67" || last.NetAmount != "35.00" {
		t.Fatalf("今天一行不对：%+v", last)
	}
	if rep.Rows[0].PaidAmount != 0 || rep.Rows[1].PaidAmount != 2000 || rep.Rows[2].PaidAmount != 0 {
		t.Fatalf("按天补 0 不对：%+v", rep.Rows)
	}

	q.Dim = stats.DimMerchant
	rep, err = e.svc.Report(e.ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Rows) != 2 || rep.Rows[0].ID != m1.ID || rep.Rows[0].PaidAmount != 5000 || rep.Rows[0].Share != "83.33" {
		t.Fatalf("按商户报表不对：%+v", rep.Rows)
	}
	q.Dim = stats.DimChannel
	if rep, err = e.svc.Report(e.ctx, q); err != nil || len(rep.Rows) != 2 || rep.Rows[0].Label != ch1.Name || rep.Rows[0].Name != "mock" {
		t.Fatalf("按通道报表不对：%+v %v", rep, err)
	}
	q.Dim = stats.DimPayType
	if rep, err = e.svc.Report(e.ctx, q); err != nil || len(rep.Rows) != 2 || rep.Rows[0].Name != "alipay" {
		t.Fatalf("按支付方式报表不对：%+v %v", rep, err)
	}
	// 过滤
	q.MerchantID = m2.ID
	if rep, err = e.svc.Report(e.ctx, q); err != nil || len(rep.Rows) != 1 || rep.Total.PaidAmount != 1000 {
		t.Fatalf("按商户过滤不对：%+v %v", rep, err)
	}

	// 参数校验
	for _, bad := range []stats.ReportQuery{
		{},
		{From: today, To: today.AddDays(-1)},
		{From: today, To: today, Dim: "nope"},
		{From: today.AddDays(-800), To: today},
	} {
		if _, err := e.svc.Report(e.ctx, bad); err == nil {
			t.Fatalf("非法查询应报错：%+v", bad)
		} else if be, ok := model.AsBizError(err); !ok || be.HTTPStatus != 400 {
			t.Fatalf("应为 400 业务错误：%v", err)
		}
	}

	ov, err := e.svc.Overview(e.ctx, stats.ReportQuery{From: today.AddDays(-1), To: today})
	if err != nil {
		t.Fatal(err)
	}
	if ov.Current.PaidAmount != 4000 || ov.Previous.PaidAmount != 2000 || ov.AmountChange != "+100.00" || ov.PrevFrom != today.AddDays(-3).String() {
		t.Fatalf("环比不对：%+v", ov)
	}
}

func TestRollup(t *testing.T) {
	e := setup(t)
	m := testutil.NewMerchant(t, e.pool)
	ch := testutil.NewChannel(t, e.pool)
	now := e.clock.Now()
	yesterday := now.Add(-24 * time.Hour)
	yday := model.DateOf(yesterday)
	today := model.DateOf(now)

	// 昨日：2 笔成功（其中一笔的统计累加「丢失」）、1 笔未支付、1 笔成功退款；另有一行多记的脏数据
	e.paid(m.ID, ch.ID, testutil.PayTypeAlipay, 3000, yesterday)
	o2 := testutil.NewOrder(t, e.pool, m.ID, func(o *model.Order) {
		o.ChannelID, o.Amount, o.PayAmount, o.MerchantAmount, o.Profit = ch.ID, 1000, 1000, 900, 50
		o.CreatedAt, o.Status, o.PaidAt = yesterday.Add(-time.Minute), model.OrderPaid, &yesterday
	})
	e.unpaid(m.ID, ch.ID, testutil.PayTypeAlipay, yesterday)
	testutil.NewRefund(t, e.pool, o2, 400, func(r *model.Refund) {
		r.Status, r.CreatedAt, r.FinishedAt = model.RefundSuccess, yesterday, &yesterday
	})
	if err := store.StatsAddPaid(e.ctx, e.pool, yday, m.ID, ch.ID, testutil.PayTypeWxpay, 7777, 7777, 0); err != nil {
		t.Fatal(err)
	}
	// 今日：1 笔成功、2 笔未支付
	e.paid(m.ID, ch.ID, testutil.PayTypeAlipay, 500, now.Add(-time.Hour))
	e.unpaid(m.ID, ch.ID, testutil.PayTypeAlipay, now.Add(-time.Minute))
	e.unpaid(m.ID, ch.ID, testutil.PayTypeAlipay, now.Add(-2*time.Minute))

	res, err := e.svc.Rollup(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Calibrated || res.CalibratedRows == 0 || res.OrderCountRows != 2 {
		t.Fatalf("首次 Rollup 应回填并校准：%+v", res)
	}
	ys, err := store.StatsTotals(e.ctx, e.pool, store.StatsFilter{From: yday, To: yday})
	if err != nil {
		t.Fatal(err)
	}
	if ys.PaidCount != 2 || ys.PaidAmount != 4000 || ys.MerchantAmount != 3600 || ys.Profit != 200 {
		t.Fatalf("昨日成交校准不对：%+v", ys)
	}
	if ys.RefundCount != 1 || ys.RefundAmount != 400 || ys.OrderCount != 3 {
		t.Fatalf("昨日退款 / 下单数不对：%+v", ys)
	}
	ts, err := store.StatsTotals(e.ctx, e.pool, store.StatsFilter{From: today, To: today})
	if err != nil {
		t.Fatal(err)
	}
	if ts.OrderCount != 3 || ts.PaidCount != 1 || ts.PaidAmount != 500 {
		t.Fatalf("今日统计不应被校准改动，下单数应回填：%+v", ts)
	}

	// 同一业务日内再次执行：不重复校准；下单数只增不减（未支付订单被清理后不回退）
	if _, err := e.pool.Exec(e.ctx, `DELETE FROM orders WHERE status = 0`); err != nil {
		t.Fatal(err)
	}
	res, err = e.svc.Rollup(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Calibrated {
		t.Fatalf("同一业务日不应重复校准：%+v", res)
	}
	ts, _ = store.StatsTotals(e.ctx, e.pool, store.StatsFilter{From: today, To: today})
	if ts.OrderCount != 3 {
		t.Fatalf("下单数不应回退：%d", ts.OrderCount)
	}

	// 手动重算幂等：数据一致时不改写任何行
	n, err := e.svc.Recalc(e.ctx, yday)
	if err != nil || n != 0 {
		t.Fatalf("再次重算应无改动：n=%d err=%v", n, err)
	}
	if _, err := e.svc.Recalc(e.ctx, today.AddDays(1)); err == nil {
		t.Fatal("重算未来日期应报错")
	}
}

func TestRollupGraceAfterMidnight(t *testing.T) {
	e := setup(t)
	today := model.DateOf(e.clock.Now())
	e.clock.Set(today.Time().Add(5 * time.Minute))
	res, err := e.svc.Rollup(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.Calibrated {
		t.Fatal("零点后的宽限期内不应校准昨日")
	}
	e.clock.Set(today.Time().Add(stats.CalibrateGrace + time.Minute))
	if res, err = e.svc.Rollup(e.ctx); err != nil || !res.Calibrated {
		t.Fatalf("宽限期后应校准：%+v %v", res, err)
	}
}

func TestChangePercent(t *testing.T) {
	cases := []struct {
		cur, prev int64
		want      string
	}{
		{108, 100, "+8.00"}, {979, 1000, "-2.10"}, {100, 0, ""}, {0, 100, "-100.00"}, {100, 100, "+0.00"}, {1, 3, "-66.67"},
	}
	for _, c := range cases {
		if got := stats.ChangePercent(c.cur, c.prev); got != c.want {
			t.Errorf("ChangePercent(%d, %d) = %q，期望 %q", c.cur, c.prev, got, c.want)
		}
	}
}

// 校准中途被取消（关停、超时）后，下一轮要重试，不能因为标记已写而永远跳过。
func TestRollupRetriesInterruptedCalibration(t *testing.T) {
	e := setup(t)
	ctx, cancel := context.WithCancel(e.ctx)
	stats.SetAfterSnapshot(e.svc, cancel)
	if _, err := e.svc.Rollup(ctx); err == nil {
		t.Fatal("校准中途取消应返回错误")
	}
	stats.SetAfterSnapshot(e.svc, nil)
	res, err := e.svc.Rollup(e.ctx)
	if err != nil || !res.Calibrated {
		t.Fatalf("下一轮应重新校准：%+v %v", res, err)
	}
	if res, err = e.svc.Rollup(e.ctx); err != nil || res.Calibrated {
		t.Fatalf("校准成功后不应重复：%+v %v", res, err)
	}
}
