package trade_test

import (
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
	"github.com/nodeloc/goepay/internal/testutil/apptest"
)

// unpaidOn 直接插入一笔指定通道上、在 age 之前创建的未支付订单。
func (e *env) unpaidOn(ch *model.Channel, age time.Duration, opts ...func(*model.Order)) *model.Order {
	e.t.Helper()
	return testutil.NewOrder(e.t, e.a.Pool, e.m.ID, append([]func(*model.Order){func(o *model.Order) {
		o.ChannelID, o.CreatedAt = ch.ID, time.Now().Add(-age)
	}}, opts...)...)
}

// 不支持查单的通道在 SQL 里就被排除：窗口里堆积再多这类订单，也不会挤掉可以查单的订单。
// 修复前每轮只取最老的「上限 × 4」笔再在内存里过滤，这里一笔都查不到。
func TestQueryUnpaidFiltersChannelsInSQL(t *testing.T) {
	e := newEnv(t)
	e.setConf(sysconf.KeyOrderQueryBatch, "2")
	noQuery := e.channel(func(c *model.Channel) { c.Plugin = "no_such_plugin" })
	for i := 0; i < 12; i++ {
		e.unpaidOn(noQuery, 5*time.Minute)
	}
	e.unpaidOn(e.ch, 2*time.Minute)
	st, err := e.a.Trade.QueryUnpaid(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.Checked != 1 {
		t.Fatalf("应查到可查单通道上的那一笔：%+v", st)
	}
}

// 窗口里较早的订单都在最小间隔内查过时，游标轮转会越过它们，查到后面还没查过的订单。
// 修复前只取最老的一批，这批都刚查过就整轮空转。
func TestQueryUnpaidRotatesPastRecentlyQueried(t *testing.T) {
	e := newEnv(t)
	e.setConf(sysconf.KeyOrderQueryBatch, "2")
	for i := 0; i < 10; i++ {
		o := e.unpaidOn(e.ch, 5*time.Minute)
		if _, err := e.a.Cache.SetNX(e.ctx, "oq:"+o.TradeNo, "1", time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	target := e.unpaidOn(e.ch, time.Minute)
	st, err := e.a.Trade.QueryUnpaid(e.ctx)
	if err != nil || st.Checked != 1 {
		t.Fatalf("应越过刚查过的订单查到后面的那一笔：%+v %v", st, err)
	}
	if ok, _ := e.a.Cache.SetNX(e.ctx, "oq:"+target.TradeNo, "1", time.Minute); ok {
		t.Fatal("被查的应是还没查过的那一笔")
	}
	// 每轮至多「每轮上限」笔
	for i := 0; i < 5; i++ {
		e.unpaidOn(e.ch, 3*time.Minute)
	}
	if st, _ := e.a.Trade.QueryUnpaid(e.ctx); st.Checked != 2 {
		t.Fatalf("每轮最多查 2 笔：%+v", st)
	}
	if st, _ := e.a.Trade.QueryUnpaid(e.ctx); st.Checked != 2 {
		t.Fatalf("下一轮接着查剩下的：%+v", st)
	}
	if st, _ := e.a.Trade.QueryUnpaid(e.ctx); st.Checked != 1 {
		t.Fatalf("最后一轮查剩下的 1 笔：%+v", st)
	}
}

// 最近关闭的未支付订单也会查单：买家在关单前一刻付款、上游通知丢失时，查到已支付照常入账并记风控事件。
// 修复前查单只看未关闭的订单，这笔钱只能等人工补单。
func TestQueryUnpaidRecentlyClosedOrders(t *testing.T) {
	e := newEnv(t, func(c *model.Channel) { c.Config = `{"secret":"` + mockSecret + `","query_paid":"1"}` })
	recent := e.order(500)
	old := e.order(500)
	if _, err := e.a.Pool.Exec(e.ctx, `UPDATE orders SET created_at = now() - interval '40 minutes', closed_at = now() - interval '5 minutes' WHERE trade_no = $1`, recent.TradeNo); err != nil {
		t.Fatal(err)
	}
	if _, err := e.a.Pool.Exec(e.ctx, `UPDATE orders SET created_at = now() - interval '3 hours', closed_at = now() - interval '2 hours' WHERE trade_no = $1`, old.TradeNo); err != nil {
		t.Fatal(err)
	}
	st, err := e.a.Trade.QueryUnpaid(e.ctx)
	if err != nil || st.Checked != 1 || st.Settled != 1 {
		t.Fatalf("应查到并补单最近关闭的那一笔：%+v %v", st, err)
	}
	if o := e.getOrder(recent.TradeNo); o.Status != model.OrderPaid || o.ClosedAt != nil {
		t.Fatalf("关单后支付的订单应照常入账并重新打开：%+v", o)
	}
	if o := e.getOrder(old.TradeNo); o.Status != model.OrderUnpaid {
		t.Fatalf("关闭很久的订单不应查单：%+v", o)
	}
	if e.balance() != 500 {
		t.Fatalf("应入账一次：%s", e.balance())
	}
	evs, _, err := store.RiskEventList(e.ctx, e.a.Pool, store.RiskEventFilter{Kind: model.RiskClosedPaid}, store.Page{})
	if err != nil || len(evs) != 1 {
		t.Fatalf("应记一条「关闭后支付」风控事件：%d %v", len(evs), err)
	}
	// 回看设为 0：不再查已关闭订单
	e.setConf(sysconf.KeyOrderQueryClosedMinutes, "0")
	again := e.order(500)
	if _, err := e.a.Pool.Exec(e.ctx, `UPDATE orders SET created_at = now() - interval '40 minutes', closed_at = now() - interval '5 minutes' WHERE trade_no = $1`, again.TradeNo); err != nil {
		t.Fatal(err)
	}
	if st, _ := e.a.Trade.QueryUnpaid(e.ctx); st.Checked != 0 {
		t.Fatalf("关闭回看为 0 时不查已关闭订单：%+v", st)
	}
}

// Redis 不可用时，同一订单的查单间隔由进程内标记兜底，不会每轮都向上游查一遍。
// 修复前 Redis 出错就不做任何限制。
func TestQueryUnpaidLocalGapWithoutRedis(t *testing.T) {
	registerMock()
	a, mr := apptest.NewWithRedis(t)
	e := &env{t: t, a: a, ctx: testutil.Ctx(t)}
	e.m = testutil.NewMerchant(t, a.Pool)
	e.ch = e.channel()
	e.unpaidOn(e.ch, 2*time.Minute)
	if _, err := e.a.Trade.QueryUnpaid(e.ctx); err != nil { // 预热配置与路由缓存
		t.Fatal(err)
	}
	e.unpaidOn(e.ch, 2*time.Minute)
	mr.SetError("模拟 Redis 故障")
	defer mr.SetError("")
	st, err := e.a.Trade.QueryUnpaid(e.ctx)
	if err != nil || st.Checked != 2 {
		t.Fatalf("Redis 故障时照常查单：%+v %v", st, err)
	}
	if st, _ := e.a.Trade.QueryUnpaid(e.ctx); st.Checked != 0 {
		t.Fatalf("最小间隔内不应重复查单（本地兜底）：%+v", st)
	}
}
