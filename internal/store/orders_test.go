package store_test

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
)

func TestOrderInsertAndGet(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)
	m := testutil.NewMerchant(t, pool)

	o := testutil.NewOrder(t, pool, m.ID, func(o *model.Order) {
		o.OutTradeNo = "ORDER-001"
		o.Param = "k=v&x=1"
		o.Name = "VIP 会员 100%"
	})
	if o.CreatedAt.IsZero() || string(o.Ext) != "{}" || o.Status != model.OrderUnpaid || o.PaidAt != nil || o.ClosedAt != nil || o.ExpireAt != nil {
		t.Fatalf("回填不完整：%+v", o)
	}
	if o.TradeDate != model.DateOf(o.CreatedAt) {
		t.Fatalf("trade_date 应为创建时间的业务日：%s vs %s", o.TradeDate, model.DateOf(o.CreatedAt))
	}
	if len(o.TradeNo) != 19 {
		t.Fatalf("造数单号应为 19 位：%q", o.TradeNo)
	}
	got, err := store.OrderGet(ctx, pool, o.TradeNo)
	if err != nil || got.OutTradeNo != "ORDER-001" || got.Param != "k=v&x=1" || got.Amount != 1000 || got.RateBP != money.FullBP {
		t.Fatalf("%+v %v", got, err)
	}
	if g, err := store.OrderGetByOutTradeNo(ctx, pool, m.ID, "ORDER-001"); err != nil || g.TradeNo != o.TradeNo {
		t.Fatalf("%v", err)
	}
	if _, err := store.OrderGetByOutTradeNo(ctx, pool, m.ID+1, "ORDER-001"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("其它商户不应查到：%v", err)
	}
	if _, err := store.OrderGet(ctx, pool, "nope"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("%v", err)
	}

	// 跨日边界：UTC 2024-12-31 16:00:00 = 北京时间 2025-01-01 00:00:00，trade_date 不受会话时区影响
	edge := testutil.NewOrder(t, pool, m.ID, func(o *model.Order) {
		o.CreatedAt = time.Date(2024, 12, 31, 16, 0, 0, 0, time.UTC)
		o.ExpireAt = ptr(time.Date(2024, 12, 31, 16, 30, 0, 0, time.UTC))
	})
	if edge.TradeDate.String() != "2025-01-01" || !edge.CreatedAt.Equal(time.Date(2024, 12, 31, 16, 0, 0, 0, time.UTC)) || edge.ExpireAt == nil {
		t.Fatalf("%s %v", edge.TradeDate, edge.CreatedAt)
	}
	// 显式指定 trade_date 时原样保留
	explicit := testutil.NewOrder(t, pool, m.ID, func(o *model.Order) { o.TradeDate = model.Date{Year: 2020, Month: 2, Day: 29} })
	if explicit.TradeDate.String() != "2020-02-29" {
		t.Fatalf("%s", explicit.TradeDate)
	}

	// 唯一约束：同商户同 out_trade_no；trade_no 主键
	dup := testutil.NewNo()
	err = store.OrderInsert(ctx, pool, &model.Order{TradeNo: dup, OutTradeNo: "ORDER-001", MerchantID: m.ID, Name: "x", Amount: 1})
	if !db.IsUniqueViolation(err) || db.ConstraintName(err) != "orders_merchant_out_uq" {
		t.Fatalf("应违反 orders_merchant_out_uq：%v (%s)", err, db.ConstraintName(err))
	}
	err = store.OrderInsert(ctx, pool, &model.Order{TradeNo: o.TradeNo, OutTradeNo: "OTHER", MerchantID: m.ID, Name: "x", Amount: 1})
	if !db.IsUniqueViolation(err) || db.ConstraintName(err) != "orders_pkey" {
		t.Fatalf("应违反主键：%v (%s)", err, db.ConstraintName(err))
	}
	// 不同商户可以用相同的 out_trade_no
	other := testutil.NewMerchant(t, pool)
	testutil.NewOrder(t, pool, other.ID, func(o *model.Order) { o.OutTradeNo = "ORDER-001" })
	// 金额必须为正
	err = store.OrderInsert(ctx, pool, &model.Order{TradeNo: testutil.NewNo(), OutTradeNo: "ZERO", MerchantID: m.ID, Name: "x", Amount: 0})
	if !db.IsCheckViolation(err) {
		t.Fatalf("金额 0 应违反 CHECK：%v", err)
	}
}

func TestOrderMarkPaidOnlyOnce(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)
	m := testutil.NewMerchant(t, pool)
	o := testutil.NewOrder(t, pool, m.ID)
	paidAt := time.Now().Truncate(time.Millisecond)

	// 16 个并发回调竞争同一订单：恰好一个命中
	var wins atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			got, hit, err := store.OrderMarkPaid(ctx, pool, o.TradeNo, fmt.Sprintf("API%02d", i), "buyer@example.com", paidAt)
			if err != nil {
				t.Errorf("MarkPaid: %v", err)
				return
			}
			if hit {
				wins.Add(1)
				if got == nil || got.Status != model.OrderPaid || got.PaidAt == nil || !got.PaidAt.Equal(paidAt) || got.Buyer != "buyer@example.com" {
					t.Errorf("命中时应返回更新后的订单：%+v", got)
				}
			} else if got != nil {
				t.Errorf("未命中时订单应为 nil")
			}
		}(i)
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("应恰好命中一次，实际 %d", wins.Load())
	}
	got, _ := store.OrderGet(ctx, pool, o.TradeNo)
	if got.Status != model.OrderPaid || got.APITradeNo == "" {
		t.Fatalf("%+v", got)
	}
	if g, err := store.OrderGetByAPITradeNo(ctx, pool, got.APITradeNo); err != nil || g.TradeNo != o.TradeNo {
		t.Fatalf("按上游单号：%v", err)
	}
	if _, err := store.OrderGetByAPITradeNo(ctx, pool, ""); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("空上游单号不应命中未支付订单：%v", err)
	}
	// 不存在的订单
	if g, hit, err := store.OrderMarkPaid(ctx, pool, "nope", "", "", paidAt); g != nil || hit || err != nil {
		t.Fatalf("%+v %v %v", g, hit, err)
	}
	// 空的上游单号 / 买家不覆盖已有值
	o2 := testutil.NewOrder(t, pool, m.ID, func(o *model.Order) { o.APITradeNo = "PRESET"; o.Buyer = "preset-buyer" })
	g2, hit, _ := store.OrderMarkPaid(ctx, pool, o2.TradeNo, "", "", paidAt)
	if !hit || g2.APITradeNo != "PRESET" || g2.Buyer != "preset-buyer" {
		t.Fatalf("%+v", g2)
	}
	// 已关闭但仍未支付的订单也能被置为已支付（上游晚到的成功通知）
	o3 := testutil.NewOrder(t, pool, m.ID)
	if hit, _ := store.OrderClose(ctx, pool, o3.TradeNo, time.Now()); !hit {
		t.Fatal("关闭应命中")
	}
	if g3, hit, _ := store.OrderMarkPaid(ctx, pool, o3.TradeNo, "LATE", "", paidAt); !hit || g3.ClosedAt == nil || g3.Status != model.OrderPaid {
		t.Fatalf("%+v %v", g3, hit)
	}
}

func TestOrderRefundedNeverExceedsPayAmount(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)
	m := testutil.NewMerchant(t, pool)

	unpaid := testutil.NewOrder(t, pool, m.ID)
	if hit, _ := store.OrderAddRefunded(ctx, pool, unpaid.TradeNo, 100, model.OrderRefunded); hit {
		t.Fatal("未支付订单不能退款")
	}

	o := testutil.NewPaidOrder(t, pool, m.ID) // pay_amount = 1000
	// 20 个并发各退 100：恰好 10 个成功，累计不超过 1000
	var ok atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			hit, err := store.OrderAddRefunded(ctx, pool, o.TradeNo, 100, model.OrderRefunded)
			if err != nil {
				t.Errorf("AddRefunded: %v", err)
			}
			if hit {
				ok.Add(1)
			}
		}()
	}
	wg.Wait()
	got, _ := store.OrderGet(ctx, pool, o.TradeNo)
	if ok.Load() != 10 || got.Refunded != 1000 || got.Status != model.OrderRefunded || got.Refundable() != 0 {
		t.Fatalf("成功 %d 次，refunded=%d status=%d", ok.Load(), got.Refunded, got.Status)
	}
	for _, delta := range []money.Amount{1, 0, -100} {
		if hit, _ := store.OrderAddRefunded(ctx, pool, o.TradeNo, delta, model.OrderRefunded); hit {
			t.Errorf("delta=%d 不应命中", delta)
		}
	}
	// 补偿回滚
	if hit, _ := store.OrderSubRefunded(ctx, pool, o.TradeNo, 1001, model.OrderRefunded); hit {
		t.Fatal("回滚金额超过已退金额不应命中")
	}
	if hit, _ := store.OrderSubRefunded(ctx, pool, o.TradeNo, 0, model.OrderPaid); hit {
		t.Fatal("delta=0 不应命中")
	}
	if hit, err := store.OrderSubRefunded(ctx, pool, o.TradeNo, 400, model.OrderRefunded); err != nil || !hit {
		t.Fatalf("hit=%v err=%v", hit, err)
	}
	if hit, _ := store.OrderSubRefunded(ctx, pool, o.TradeNo, 600, model.OrderPaid); !hit {
		t.Fatal("回滚剩余金额应命中")
	}
	got, _ = store.OrderGet(ctx, pool, o.TradeNo)
	if got.Refunded != 0 || got.Status != model.OrderPaid {
		t.Fatalf("refunded=%d status=%d", got.Refunded, got.Status)
	}
	// 冻结的订单仍可记退款（状态由调用方决定）
	if hit, _ := store.OrderSetStatus(ctx, pool, o.TradeNo, model.OrderPaid, model.OrderFrozen); !hit {
		t.Fatal("冻结应命中")
	}
	if hit, _ := store.OrderSetStatus(ctx, pool, o.TradeNo, model.OrderPaid, model.OrderFrozen); hit {
		t.Fatal("原状态不符不应命中")
	}
	if hit, _ := store.OrderAddRefunded(ctx, pool, o.TradeNo, 1000, model.OrderRefunded); !hit {
		t.Fatal("冻结订单全额退款应命中")
	}
}

func TestOrderSetChannelCloseAndUpdate(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)
	m := testutil.NewMerchant(t, pool)
	ch := testutil.NewChannel(t, pool, func(c *model.Channel) { c.PayTypeID = testutil.PayTypeWxpay; c.Mode = model.ChannelModeDirect })

	o := testutil.NewOrder(t, pool, m.ID, func(o *model.Order) { o.PayTypeID = 0 })
	route := store.OrderRoute{PayTypeID: testutil.PayTypeWxpay, ChannelID: ch.ID, PayAmount: 1006, MerchantAmount: 1000, Profit: 2, RateBP: 9940, ChannelMode: model.ChannelModeDirect}
	if hit, err := store.OrderSetChannel(ctx, pool, o.TradeNo, store.RouteExpect{PayTypeID: 0, ChannelID: o.ChannelID}, route); err != nil || !hit {
		t.Fatalf("hit=%v err=%v", hit, err)
	}
	got, _ := store.OrderGet(ctx, pool, o.TradeNo)
	if got.PayTypeID != testutil.PayTypeWxpay || got.ChannelID != ch.ID || got.PayAmount != 1006 || got.MerchantAmount != 1000 ||
		got.Profit != 2 || got.RateBP != 9940 || got.ChannelMode != model.ChannelModeDirect || got.Amount != 1000 {
		t.Fatalf("%+v", got)
	}

	// 通用更新：仅白名单列
	exp := time.Now().Add(30 * time.Minute).Truncate(time.Millisecond)
	if hit, err := store.OrderUpdate(ctx, pool, o.TradeNo, store.Fields{"api_trade_no": "UP1", "buyer": "b", "ext": `{"openid":"o1"}`, "expire_at": exp, "device": "wechat"}); err != nil || !hit {
		t.Fatalf("hit=%v err=%v", hit, err)
	}
	got, _ = store.OrderGet(ctx, pool, o.TradeNo)
	if got.APITradeNo != "UP1" || got.Buyer != "b" || string(got.Ext) != `{"openid": "o1"}` || !got.ExpireAt.Equal(exp) || got.Device != "wechat" {
		t.Fatalf("%+v", got)
	}
	for _, bad := range []store.Fields{{"status": 1}, {"amount": 1}, {"pay_amount": 1}, {"refunded": 1}, {"merchant_id": 1}, {"merchant_amount": 1}, {"paid_at": time.Now()}, {"trade_no": "x"}} {
		if _, err := store.OrderUpdate(ctx, pool, o.TradeNo, bad); err == nil {
			t.Errorf("%v 应被拒绝", bad)
		}
	}

	// 关闭：只命中一次；已支付订单不可关闭、不可改路由
	at := time.Now().Truncate(time.Millisecond)
	if hit, _ := store.OrderClose(ctx, pool, o.TradeNo, at); !hit {
		t.Fatal("关闭应命中")
	}
	if hit, _ := store.OrderClose(ctx, pool, o.TradeNo, at.Add(time.Second)); hit {
		t.Fatal("重复关闭不应命中")
	}
	got, _ = store.OrderGet(ctx, pool, o.TradeNo)
	if !got.IsClosed() || !got.ClosedAt.Equal(at) || got.Status != model.OrderUnpaid {
		t.Fatalf("%+v", got)
	}
	paid := testutil.NewPaidOrder(t, pool, m.ID)
	if hit, _ := store.OrderClose(ctx, pool, paid.TradeNo, at); hit {
		t.Fatal("已支付订单不可关闭")
	}
	if hit, _ := store.OrderSetChannel(ctx, pool, paid.TradeNo, store.RouteExpect{PayTypeID: paid.PayTypeID, ChannelID: paid.ChannelID}, route); hit {
		t.Fatal("已支付订单不可改路由")
	}
}

func TestOrdersExpireUnpaidAndCleanup(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)
	m := testutil.NewMerchant(t, pool)
	ch := testutil.NewChannel(t, pool)
	now := time.Now().Truncate(time.Millisecond)
	ago := func(d time.Duration) func(*model.Order) {
		return func(o *model.Order) { o.CreatedAt = now.Add(-d); o.ChannelID = ch.ID }
	}

	oldNoExpire := testutil.NewOrder(t, pool, m.ID, ago(45*time.Minute))                                                              // 无 expire_at，超过 30 分钟 → 关
	freshNoExpire := testutil.NewOrder(t, pool, m.ID, ago(10*time.Minute))                                                            // 无 expire_at，未超时 → 留
	expired := testutil.NewOrder(t, pool, m.ID, ago(6*time.Minute), func(o *model.Order) { o.ExpireAt = ptr(now.Add(-time.Minute)) }) // expire_at 已到 → 关
	longLived := testutil.NewOrder(t, pool, m.ID, ago(2*time.Hour), func(o *model.Order) { o.ExpireAt = ptr(now.Add(time.Hour)) })    // 创建很久但 expire_at 未到 → 留
	oldPaid := testutil.NewPaidOrder(t, pool, m.ID, ago(3*time.Hour))                                                                 // 已支付 → 不动
	noChannel := testutil.NewOrder(t, pool, m.ID, func(o *model.Order) { o.CreatedAt = now.Add(-5 * time.Minute) })                   // 收银台未选通道

	// 补单候选：未支付、未关闭、在给定通道上、在时间窗内（按创建时间升序）
	otherCh := testutil.NewChannel(t, pool)
	testutil.NewOrder(t, pool, m.ID, func(o *model.Order) { o.CreatedAt, o.ChannelID = now.Add(-20*time.Minute), otherCh.ID }) // 不支持查单的通道
	scan := store.OrderQueryScan{ChannelIDs: []int64{ch.ID}, From: now.Add(-time.Hour), To: now}
	cands, err := store.OrdersToQuery(ctx, pool, scan)
	if err != nil {
		t.Fatal(err)
	}
	if len(cands) != 3 || cands[0].TradeNo != oldNoExpire.TradeNo || cands[1].TradeNo != freshNoExpire.TradeNo || cands[2].TradeNo != expired.TradeNo {
		t.Fatalf("补单候选应为窗口内 3 笔指定通道上的未支付订单（按创建时间升序）：%d", len(cands))
	}
	// 游标：从上一批最后一行之后继续
	scan.Limit = 1
	first, _ := store.OrdersToQuery(ctx, pool, scan)
	scan.AfterAt, scan.AfterNo = first[0].CreatedAt, first[0].TradeNo
	second, _ := store.OrdersToQuery(ctx, pool, scan)
	if len(first) != 1 || len(second) != 1 || first[0].TradeNo != oldNoExpire.TradeNo || second[0].TradeNo != freshNoExpire.TradeNo {
		t.Fatalf("游标翻页不对：%v %v", first, second)
	}
	if c, _ := store.OrdersToQuery(ctx, pool, store.OrderQueryScan{From: now.Add(-time.Hour), To: now}); len(c) != 0 {
		t.Fatal("没有可查单的通道时不应返回订单")
	}

	// 分批关闭：每批 1 条，循环直到取空
	closed := map[string]bool{}
	for i := 0; i < 10; i++ {
		batch, err := store.OrdersExpireBatch(ctx, pool, now, now.Add(-30*time.Minute), 1)
		if err != nil {
			t.Fatal(err)
		}
		if len(batch) == 0 {
			break
		}
		if len(batch) > 1 {
			t.Fatalf("limit=1 却返回 %d 条", len(batch))
		}
		closed[batch[0]] = true
	}
	if len(closed) != 2 || !closed[oldNoExpire.TradeNo] || !closed[expired.TradeNo] {
		t.Fatalf("应只关闭 2 笔超时订单：%v", closed)
	}
	for _, o := range []*model.Order{freshNoExpire, longLived, oldPaid, noChannel} {
		if g, _ := store.OrderGet(ctx, pool, o.TradeNo); g.ClosedAt != nil {
			t.Errorf("%s 不应被关闭", o.TradeNo)
		}
	}
	if g, _ := store.OrderGet(ctx, pool, expired.TradeNo); g.ClosedAt == nil || !g.ClosedAt.Equal(now) || g.Status != model.OrderUnpaid {
		t.Fatalf("%+v", g)
	}
	// 最近关闭的未支付订单也是补单候选（按关闭时间）
	closedCands, err := store.OrdersToQuery(ctx, pool, store.OrderQueryScan{ChannelIDs: []int64{ch.ID}, Closed: true, From: now.Add(-30 * time.Minute), To: now.Add(time.Second)})
	if err != nil || len(closedCands) != 2 {
		t.Fatalf("最近关闭的 2 笔订单应是候选：%d %v", len(closedCands), err)
	}
	if c, _ := store.OrdersToQuery(ctx, pool, store.OrderQueryScan{ChannelIDs: []int64{ch.ID}, Closed: true, From: now.Add(time.Second), To: now.Add(time.Hour)}); len(c) != 0 {
		t.Fatal("关闭时间不在范围内的不应返回")
	}

	// 并发关闭不重复：再造 30 笔超时订单，4 个 worker 同时跑
	for i := 0; i < 30; i++ {
		testutil.NewOrder(t, pool, m.ID, ago(time.Hour))
	}
	var total atomic.Int32
	var mu sync.Mutex
	seen := map[string]int{}
	var wg sync.WaitGroup
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				batch, err := store.OrdersExpireBatch(ctx, pool, now, now.Add(-30*time.Minute), 7)
				if err != nil {
					t.Errorf("ExpireBatch: %v", err)
					return
				}
				if len(batch) == 0 {
					return
				}
				total.Add(int32(len(batch)))
				mu.Lock()
				for _, no := range batch {
					seen[no]++
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if total.Load() != 30 || len(seen) != 30 {
		t.Fatalf("30 笔订单应各被关闭一次：total=%d distinct=%d", total.Load(), len(seen))
	}

	// cleanup：只删「未支付、无退款、无回调任务」的旧订单
	withTask := testutil.NewOrder(t, pool, m.ID, ago(48*time.Hour))
	if ok, err := store.NotifyTaskInsert(ctx, pool, withTask.TradeNo, m.ID, time.Time{}); err != nil || !ok {
		t.Fatalf("%v %v", ok, err)
	}
	n1, err := store.OrdersDeleteUnpaidBefore(ctx, pool, now.Add(-40*time.Minute), 10)
	if err != nil {
		t.Fatal(err)
	}
	n2, _ := store.OrdersDeleteUnpaidBefore(ctx, pool, now.Add(-40*time.Minute), 0)
	// 早于 40 分钟的未支付订单：oldNoExpire、longLived、30 笔并发造的（withTask 有回调任务，保留）
	if n1 != 10 || n1+n2 != 32 {
		t.Fatalf("应分两批共删除 32 笔：%d + %d", n1, n2)
	}
	for _, keep := range []*model.Order{oldPaid, withTask, freshNoExpire, expired} {
		if _, err := store.OrderGet(ctx, pool, keep.TradeNo); err != nil {
			t.Errorf("%s 不应被清理：%v", keep.TradeNo, err)
		}
	}
	if _, err := store.OrderGet(ctx, pool, oldNoExpire.TradeNo); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("旧的未支付订单应被清理：%v", err)
	}
}

func TestOrderListSumEachAndDayCount(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)
	m1, m2 := testutil.NewMerchant(t, pool), testutil.NewMerchant(t, pool)
	ch := testutil.NewChannel(t, pool)
	base := time.Date(2025, 3, 10, 4, 0, 0, 0, time.UTC) // 北京时间 2025-03-10 12:00
	at := func(min int, extra ...func(*model.Order)) func(*model.Order) {
		return func(o *model.Order) {
			o.CreatedAt = base.Add(time.Duration(min) * time.Minute)
			for _, e := range extra {
				e(o)
			}
		}
	}

	a := testutil.NewOrder(t, pool, m1.ID, at(0, func(o *model.Order) { o.Amount = 500; o.PayAmount = 500; o.Name = "年费_会员" }))
	b := testutil.NewPaidOrder(t, pool, m1.ID, at(1, func(o *model.Order) {
		o.ChannelID = ch.ID
		o.Amount = 3000
		o.PayAmount = 3000
		o.MerchantAmount = 2970
	}))
	c := testutil.NewPaidOrder(t, pool, m1.ID, at(2, func(o *model.Order) {
		o.ChannelID = ch.ID
		o.PayTypeID = testutil.PayTypeWxpay
		o.BizType = model.BizRecharge
	}))
	d := testutil.NewOrder(t, pool, m2.ID, at(3, func(o *model.Order) { o.Name = "年费X会员" }))
	e := testutil.NewOrder(t, pool, m2.ID, func(o *model.Order) { o.CreatedAt = base.Add(24 * time.Hour) }) // 次日
	_, _ = store.OrderClose(ctx, pool, d.TradeNo, base.Add(time.Hour))
	_, _ = store.OrderAddRefunded(ctx, pool, b.TradeNo, 1000, model.OrderRefunded)

	day := store.TimeRange{From: base.Add(-time.Hour), To: base.Add(time.Hour)}

	items, total, err := store.OrderList(ctx, pool, store.OrderFilter{}, store.Page{})
	if err != nil || total != 5 || len(items) != 5 || items[0].TradeNo != e.TradeNo || items[4].TradeNo != a.TradeNo {
		t.Fatalf("默认按创建时间倒序：total=%d err=%v", total, err)
	}
	items, total, _ = store.OrderList(ctx, pool, store.OrderFilter{Created: day}, store.Page{})
	if total != 4 || items[0].TradeNo != d.TradeNo {
		t.Fatalf("时间范围：%d", total)
	}
	// 分页
	items, total, _ = store.OrderList(ctx, pool, store.OrderFilter{Created: day, Sort: "created_at"}, store.Page{Page: 2, Size: 3})
	if total != 4 || len(items) != 1 || items[0].TradeNo != d.TradeNo {
		t.Fatalf("分页：total=%d len=%d", total, len(items))
	}
	if items, total, _ = store.OrderList(ctx, pool, store.OrderFilter{Created: day}, store.Page{Page: 9, Size: 3}); total != 4 || len(items) != 0 {
		t.Fatalf("越界页：total=%d len=%d", total, len(items))
	}
	// 排序白名单
	items, _, _ = store.OrderList(ctx, pool, store.OrderFilter{Created: day, Sort: "-amount"}, store.Page{})
	if items[0].TradeNo != b.TradeNo {
		t.Fatalf("-amount：%s", items[0].TradeNo)
	}
	items, _, _ = store.OrderList(ctx, pool, store.OrderFilter{Created: day, Sort: "amount"}, store.Page{})
	if items[0].TradeNo != a.TradeNo {
		t.Fatalf("amount：%s", items[0].TradeNo)
	}
	items, _, err = store.OrderList(ctx, pool, store.OrderFilter{Created: day, Sort: "merchant_id; DELETE FROM orders"}, store.Page{})
	if err != nil || items[0].TradeNo != d.TradeNo {
		t.Fatalf("非法排序键应回落默认排序：%v", err)
	}

	count := func(f store.OrderFilter) int64 {
		t.Helper()
		_, n, err := store.OrderList(ctx, pool, f, store.Page{})
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	checks := []struct {
		name string
		f    store.OrderFilter
		want int64
	}{
		{"按商户", store.OrderFilter{MerchantID: m1.ID}, 3},
		{"按通道", store.OrderFilter{ChannelID: ch.ID}, 2},
		{"按支付方式", store.OrderFilter{PayTypeID: testutil.PayTypeWxpay}, 1},
		{"已退款", store.OrderFilter{Status: ptr(int16(model.OrderRefunded))}, 1},
		{"未支付", store.OrderFilter{Status: ptr(int16(model.OrderUnpaid))}, 3},
		{"未支付且未关闭", store.OrderFilter{Status: ptr(int16(model.OrderUnpaid)), Closed: ptr(false)}, 2},
		{"已关闭", store.OrderFilter{Closed: ptr(true)}, 1},
		{"充值订单", store.OrderFilter{BizType: ptr(int16(model.BizRecharge))}, 1},
		{"API 订单", store.OrderFilter{BizType: ptr(int16(model.BizAPI))}, 4},
		{"平台单号", store.OrderFilter{TradeNo: c.TradeNo}, 1},
		{"商户单号", store.OrderFilter{MerchantID: m1.ID, OutTradeNo: a.OutTradeNo}, 1},
		{"商户单号但商户不符", store.OrderFilter{MerchantID: m2.ID, OutTradeNo: a.OutTradeNo}, 0},
		{"上游单号", store.OrderFilter{APITradeNo: "API" + b.TradeNo}, 1},
		{"买家", store.OrderFilter{Buyer: "buyer@example.com"}, 2},
		{"商品名：下划线按字面量", store.OrderFilter{Name: "年费_会员"}, 1},
		{"商品名：模糊", store.OrderFilter{Name: "会员"}, 2},
		{"商品名：注入串只是关键字", store.OrderFilter{Name: "' OR 1=1 --"}, 0},
		{"支付时间", store.OrderFilter{Paid: store.TimeRange{From: time.Now().Add(-time.Minute)}}, 2},
		{"支付时间（未来）", store.OrderFilter{Paid: store.TimeRange{From: time.Now().Add(time.Hour)}}, 0},
		{"组合", store.OrderFilter{MerchantID: m1.ID, ChannelID: ch.ID, Status: ptr(int16(model.OrderPaid)), Created: day}, 1},
	}
	for _, c := range checks {
		if got := count(c.f); got != c.want {
			t.Errorf("%s：got %d want %d", c.name, got, c.want)
		}
	}

	// 合计
	sum, err := store.OrderSum(ctx, pool, store.OrderFilter{MerchantID: m1.ID, Created: day})
	if err != nil || sum.Count != 3 || sum.Amount != 4500 || sum.PayAmount != 4500 || sum.MerchantAmount != 4970 || sum.Refunded != 1000 {
		t.Fatalf("%+v %v", sum, err)
	}
	if sum, _ := store.OrderSum(ctx, pool, store.OrderFilter{MerchantID: 424242}); sum.Count != 0 || sum.Amount != 0 {
		t.Fatalf("无数据应为 0：%+v", sum)
	}

	// 流式遍历：顺序与列表一致、可限量、可中止
	var nos []string
	if err := store.OrderEach(ctx, pool, store.OrderFilter{Created: day}, 0, func(o *model.Order) error { nos = append(nos, o.TradeNo); return nil }); err != nil {
		t.Fatal(err)
	}
	if len(nos) != 4 || nos[0] != d.TradeNo || nos[3] != a.TradeNo {
		t.Fatalf("%v", nos)
	}
	n := 0
	_ = store.OrderEach(ctx, pool, store.OrderFilter{}, 2, func(*model.Order) error { n++; return nil })
	if n != 2 {
		t.Fatalf("max=2 却遍历了 %d 条", n)
	}
	stop := errors.New("stop")
	if err := store.OrderEach(ctx, pool, store.OrderFilter{}, 0, func(*model.Order) error { return stop }); !errors.Is(err, stop) {
		t.Fatalf("fn 的错误应原样返回：%v", err)
	}
	// 中止后连接可正常复用
	if _, err := store.OrderGet(ctx, pool, a.TradeNo); err != nil {
		t.Fatal(err)
	}

	// 按业务日统计创建订单数
	counts, err := store.OrderCountByDay(ctx, pool, model.Date{Year: 2025, Month: 3, Day: 10})
	if err != nil {
		t.Fatal(err)
	}
	type key struct {
		m, c int64
		p    int
	}
	gotCounts := map[key]int{}
	for _, r := range counts {
		gotCounts[key{r.MerchantID, r.ChannelID, r.PayTypeID}] = r.Count
	}
	want := map[key]int{
		{m1.ID, 0, testutil.PayTypeAlipay}:     1,
		{m1.ID, ch.ID, testutil.PayTypeAlipay}: 1,
		{m1.ID, ch.ID, testutil.PayTypeWxpay}:  1,
		{m2.ID, 0, testutil.PayTypeAlipay}:     1,
	}
	if len(gotCounts) != len(want) {
		t.Fatalf("%+v", counts)
	}
	for k, v := range want {
		if gotCounts[k] != v {
			t.Errorf("%+v：got %d want %d", k, gotCounts[k], v)
		}
	}
	if next, _ := store.OrderCountByDay(ctx, pool, model.Date{Year: 2025, Month: 3, Day: 11}); len(next) != 1 || next[0].Count != 1 {
		t.Fatalf("次日：%+v", next)
	}
	if none, _ := store.OrderCountByDay(ctx, pool, model.Date{Year: 2025, Month: 3, Day: 9}); len(none) != 0 {
		t.Fatalf("前一日应无数据：%+v", none)
	}
}

func TestOrderGetForUpdateBlocks(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)
	m := testutil.NewMerchant(t, pool)
	o := testutil.NewPaidOrder(t, pool, m.ID)

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := store.OrderGetForUpdate(ctx, tx, o.TradeNo); err != nil {
		t.Fatal(err)
	}
	done := make(chan bool, 1)
	go func() {
		hit, _ := store.OrderAddRefunded(ctx, pool, o.TradeNo, 100, model.OrderRefunded)
		done <- hit
	}()
	select {
	case <-done:
		t.Fatal("行锁未生效：并发更新没有等待")
	case <-time.After(200 * time.Millisecond):
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if hit := <-done; !hit {
		t.Fatal("锁释放后更新应成功")
	}
}
