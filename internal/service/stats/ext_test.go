package stats_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/stats"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
)

// paidIn 插入一笔省份为 province、在 at 支付成功的订单，并按支付成功事务的方式累加两张聚合表。
func (e *env) paidIn(merchantID, channelID int64, province int16, amount money.Amount, at time.Time, opts ...func(*model.Order)) *model.Order {
	e.t.Helper()
	o := testutil.NewOrder(e.t, e.pool, merchantID, func(o *model.Order) {
		o.ChannelID, o.Province = channelID, province
		o.Amount, o.PayAmount, o.MerchantAmount, o.Profit = amount, amount, amount-amount/10, amount/20
		o.CreatedAt = at.Add(-time.Minute)
		o.Status, o.PaidAt = model.OrderPaid, &at
		for _, fn := range opts {
			fn(o)
		}
	})
	if err := store.StatsAddPaidOrder(e.ctx, e.pool, model.DateOf(at), o); err != nil {
		e.t.Fatal(err)
	}
	return o
}

// refundOK 为订单记一笔在 at 成功的退款并累加两张聚合表。
func (e *env) refundOK(o *model.Order, amount money.Amount, at time.Time) {
	e.t.Helper()
	testutil.NewRefund(e.t, e.pool, o, amount, func(r *model.Refund) {
		r.Status, r.FinishedAt, r.CreatedAt = model.RefundSuccess, &at, at
	})
	if err := store.StatsAddRefundOrder(e.ctx, e.pool, model.DateOf(at), o, amount); err != nil {
		e.t.Fatal(err)
	}
}

func TestRegionReport(t *testing.T) {
	e := setup(t)
	m1 := testutil.NewMerchant(t, e.pool)
	m2 := testutil.NewMerchant(t, e.pool)
	ch := testutil.NewChannel(t, e.pool)
	now := e.clock.Now()
	today := model.DateOf(now)

	gd := e.paidIn(m1.ID, ch.ID, 44, 3000, now.Add(-2*time.Hour))
	e.paidIn(m1.ID, ch.ID, 44, 1000, now.Add(-time.Hour))
	e.paidIn(m1.ID, ch.ID, 81, 1000, now.Add(-time.Hour))
	e.paidIn(m2.ID, ch.ID, 0, 5000, now.Add(-time.Hour))
	e.paidIn(m1.ID, ch.ID, 11, 700, now.Add(-48*time.Hour)) // 前天
	e.unpaid(m1.ID, ch.ID, testutil.PayTypeAlipay, now.Add(-10*time.Minute))
	e.refundOK(gd, 500, now.Add(-30*time.Minute))

	rep, err := e.svc.Region(e.ctx, stats.RegionQuery{From: today, To: today})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Total.PaidCount != 4 || rep.Total.PaidAmount != 10000 || rep.Total.RefundAmount != 500 {
		t.Fatalf("地区合计不对：%+v", rep.Total)
	}
	if len(rep.Rows) != 3 || rep.Rows[0].Province != 0 || rep.Rows[0].Name != "未知" || rep.Rows[1].Province != 44 || rep.Rows[1].Name != "广东" {
		t.Fatalf("地区排序不对：%+v", rep.Rows)
	}
	gdRow := rep.Rows[1]
	if gdRow.PaidCount != 2 || gdRow.PaidAmount != 4000 || gdRow.RefundCount != 1 || gdRow.RefundAmount != 500 || gdRow.NetAmount != 3500 || gdRow.Share != "40.00" {
		t.Fatalf("广东行不对：%+v", gdRow)
	}
	// 下单数在范围含今天时实时回填：m1 今天有 3 笔支付订单 + 1 笔未支付（省份为默认 0）
	if rep.Total.OrderCount != 5 {
		t.Fatalf("今日下单数应为 5，实际 %d", rep.Total.OrderCount)
	}

	// 按商户过滤
	rep, err = e.svc.Region(e.ctx, stats.RegionQuery{From: today.AddDays(-2), To: today, MerchantID: m1.ID})
	if err != nil {
		t.Fatal(err)
	}
	// 今天那笔未支付订单的省份是 0：「未知」只有下单数
	if rep.Total.PaidAmount != 5700 || len(rep.Rows) != 4 || rep.Rows[0].Province != 44 || rep.Rows[2].Province != 11 ||
		rep.Rows[3].Province != 0 || rep.Rows[3].OrderCount != 1 || rep.Rows[3].PaidCount != 0 {
		t.Fatalf("按商户过滤不对：%+v", rep.Rows)
	}

	// 地区合计与交易统计一致
	tr, err := store.StatsTotals(e.ctx, e.pool, store.StatsFilter{From: today.AddDays(-2), To: today})
	if err != nil {
		t.Fatal(err)
	}
	rep, _ = e.svc.Region(e.ctx, stats.RegionQuery{From: today.AddDays(-2), To: today})
	if tr.PaidAmount != rep.Total.PaidAmount || tr.RefundAmount != rep.Total.RefundAmount || tr.PaidCount != rep.Total.PaidCount {
		t.Fatalf("地区合计与 stats_daily 不一致：%+v vs %+v", rep.Total, tr)
	}

	// 跨度与参数校验
	if _, err := e.svc.Region(e.ctx, stats.RegionQuery{From: today.AddDays(-400), To: today}); err == nil {
		t.Fatal("超过 366 天应被拒绝")
	}
	if _, err := e.svc.Region(e.ctx, stats.RegionQuery{From: today, To: today.AddDays(-1)}); err == nil {
		t.Fatal("结束早于开始应被拒绝")
	}
	if _, err := e.svc.Region(e.ctx, stats.RegionQuery{}); err == nil {
		t.Fatal("缺少日期应被拒绝")
	}
}

func TestRegionRecalc(t *testing.T) {
	e := setup(t)
	m := testutil.NewMerchant(t, e.pool)
	ch := testutil.NewChannel(t, e.pool)
	now := e.clock.Now()
	yesterday := model.DateOf(now).AddDays(-1)
	at := yesterday.Time().Add(10 * time.Hour)
	o := e.paidIn(m.ID, ch.ID, 33, 2000, at)
	e.refundOK(o, 300, at.Add(time.Hour))
	// 制造偏差：多出一笔并不存在的成交、少记退款
	if _, err := e.pool.Exec(e.ctx, `UPDATE stats_region_daily SET paid_count = paid_count + 1, paid_amount = paid_amount + 999, refund_amount = 0 WHERE day = $1`, yesterday); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(e.ctx, `INSERT INTO stats_region_daily (day, merchant_id, province, paid_count, paid_amount) VALUES ($1, $2, 50, 1, 100)`, yesterday, m.ID); err != nil {
		t.Fatal(err)
	}
	rows, err := e.svc.Recalc(e.ctx, yesterday)
	if err != nil {
		t.Fatal(err)
	}
	if rows != 2 {
		t.Fatalf("应改写 2 行地区统计，实际 %d", rows)
	}
	rep, err := e.svc.Region(e.ctx, stats.RegionQuery{From: yesterday, To: yesterday})
	if err != nil {
		t.Fatal(err)
	}
	var zj *stats.RegionRow
	for i := range rep.Rows {
		if rep.Rows[i].Province == 33 {
			zj = &rep.Rows[i]
		}
	}
	if zj == nil || zj.PaidCount != 1 || zj.PaidAmount != 2000 || zj.RefundAmount != 300 || rep.Total.PaidAmount != 2000 {
		t.Fatalf("校准后不对：%+v", rep.Rows)
	}
	// 再次重算：已一致
	if rows, err := e.svc.Recalc(e.ctx, yesterday); err != nil || rows != 0 {
		t.Fatalf("一致时应改写 0 行：%d %v", rows, err)
	}
}

func TestBuyerStats(t *testing.T) {
	e := setup(t)
	m1 := testutil.NewMerchant(t, e.pool)
	m2 := testutil.NewMerchant(t, e.pool)
	ch := testutil.NewChannel(t, e.pool)
	now := e.clock.Now()
	today := model.DateOf(now)
	withBuyer := func(buyer, ip string) func(*model.Order) {
		return func(o *model.Order) { o.Buyer, o.ClientIP = buyer, ip }
	}
	e.paidIn(m1.ID, ch.ID, 0, 1000, now.Add(-3*time.Hour), withBuyer("buyer-a@example.com", "203.0.113.1"))
	e.paidIn(m2.ID, ch.ID, 0, 2000, now.Add(-2*time.Hour), withBuyer("buyer-a@example.com", "203.0.113.2"))
	e.paidIn(m1.ID, ch.ID, 0, 500, now.Add(-time.Hour), withBuyer("buyer-a@example.com", "203.0.113.1"))
	e.paidIn(m1.ID, ch.ID, 0, 9000, now.Add(-time.Hour), withBuyer("buyer-b@example.com", "203.0.113.9"))
	e.paidIn(m1.ID, ch.ID, 0, 100, now.Add(-time.Hour)) // 没有买家标识：不计入
	e.paidIn(m1.ID, ch.ID, 0, 800, now.Add(-40*24*time.Hour), withBuyer("buyer-c@example.com", "203.0.113.3"))
	testutil.NewOrder(t, e.pool, m1.ID, withBuyer("buyer-d@example.com", "203.0.113.4")) // 未支付：不计入
	exp := now.Add(time.Hour)
	if err := store.BlacklistAdd(e.ctx, e.pool, &model.Blacklist{Kind: model.BlackBuyer, Content: "buyer-b@example.com", ExpireAt: &exp}); err != nil {
		t.Fatal(err)
	}

	q := stats.BuyerQuery{From: today.AddDays(-6), To: today}
	items, total, err := e.svc.Buyers(e.ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 || len(items) != 2 {
		t.Fatalf("应有 2 个支付账号：%d %+v", total, items)
	}
	b, a := items[0], items[1]
	if b.Buyer != "buyer-b@example.com" || !b.Blacklisted || b.PaidAmount != 9000 {
		t.Fatalf("按金额排序第一应为 buyer-b 且已拉黑：%+v", b)
	}
	if a.PaidCount != 3 || a.PaidAmount != 3500 || a.MerchantCount != 2 || a.IPCount != 2 || a.Blacklisted {
		t.Fatalf("buyer-a 汇总不对：%+v", a)
	}
	if !a.LastPaidAt.Equal(now.Add(-time.Hour)) {
		t.Fatalf("最近支付时间不对：%v", a.LastPaidAt)
	}

	q.Sort = "count"
	if items, _, _ = e.svc.Buyers(e.ctx, q); items[0].Buyer != "buyer-a@example.com" {
		t.Fatalf("按笔数排序第一应为 buyer-a：%+v", items)
	}
	q.Sort, q.MerchantID = "", m2.ID
	if items, total, _ = e.svc.Buyers(e.ctx, q); total != 1 || items[0].PaidAmount != 2000 {
		t.Fatalf("按商户过滤不对：%+v", items)
	}
	q.MerchantID, q.Buyer = 0, "buyer-b@example.com"
	if items, total, _ = e.svc.Buyers(e.ctx, q); total != 1 || items[0].Buyer != "buyer-b@example.com" {
		t.Fatalf("按账号过滤不对：%+v", items)
	}
	// 分页：越过末页时仍返回总数
	q.Buyer, q.Page = "", store.Page{Page: 3, Size: 1}
	if items, total, err = e.svc.Buyers(e.ctx, q); err != nil || total != 2 || len(items) != 0 {
		t.Fatalf("越过末页：%d %d %v", total, len(items), err)
	}
	q.Page = store.Page{Page: 2, Size: 1}
	if items, total, _ = e.svc.Buyers(e.ctx, q); total != 2 || len(items) != 1 || items[0].Buyer != "buyer-a@example.com" {
		t.Fatalf("第 2 页不对：%+v", items)
	}
	// 导出：忽略分页
	q.Export = true
	if items, _, _ = e.svc.Buyers(e.ctx, q); len(items) != 2 {
		t.Fatalf("导出应返回全部：%d", len(items))
	}

	if _, _, err := e.svc.Buyers(e.ctx, stats.BuyerQuery{From: today.AddDays(-31), To: today}); err == nil {
		t.Fatal("超过 31 天应被拒绝")
	}
	if _, _, err := e.svc.Buyers(e.ctx, stats.BuyerQuery{From: today.AddDays(-30), To: today}); err != nil {
		t.Fatalf("31 天应被接受：%v", err)
	}
}

func TestTransferStats(t *testing.T) {
	e := setup(t)
	m1 := testutil.NewMerchant(t, e.pool)
	m2 := testutil.NewMerchant(t, e.pool)
	ch1 := testutil.NewChannel(t, e.pool)
	ch2 := testutil.NewChannel(t, e.pool)
	now := e.clock.Now()
	today := model.DateOf(now)
	tf := func(mid, cid int64, account string, amount money.Amount, status int16, at time.Time) {
		testutil.NewTransfer(t, e.pool, mid, cid, amount, func(x *model.Transfer) {
			x.Account, x.Status, x.CreatedAt, x.CostAmount = account, status, at, amount+100
			if status == model.TransferSuccess {
				x.PaidAt = &at
			}
		})
	}
	tf(m1.ID, ch1.ID, "payee-1@example.com", 10000, model.TransferSuccess, now.Add(-3*time.Hour))
	tf(m1.ID, ch1.ID, "payee-1@example.com", 5000, model.TransferFailed, now.Add(-2*time.Hour))
	tf(m2.ID, ch2.ID, "payee-1@example.com", 3000, model.TransferSuccess, now.Add(-time.Hour))
	tf(m2.ID, ch2.ID, "payee-2@example.com", 20000, model.TransferProcessing, now.Add(-time.Hour))
	tf(0, ch1.ID, "payee-3@example.com", 700, model.TransferSuccess, now.Add(-time.Hour))
	tf(m1.ID, ch1.ID, "payee-1@example.com", 999, model.TransferSuccess, now.Add(-90*24*time.Hour)) // 范围外

	q := stats.TransferQuery{From: today.AddDays(-29), To: today}
	rep, err := e.svc.Transfers(e.ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	s := rep.Summary
	if s.Count != 5 || s.Amount != 38700 || s.SuccessCount != 3 || s.SuccessAmount != 13700 || s.SuccessCost != 14000 ||
		s.ProcessingCount != 1 || s.ProcessingAmount != 20000 || s.FailedCount != 1 || s.FailedAmount != 5000 || rep.SuccessRate != "60.00" {
		t.Fatalf("代付合计不对：%+v %s", s, rep.SuccessRate)
	}
	if rep.Dim != stats.TransferDimAccount || rep.Total != 3 || len(rep.Items) != 3 {
		t.Fatalf("按账号分组不对：%+v", rep)
	}
	p1 := rep.Items[0]
	if p1.Account != "payee-1@example.com" || p1.Count != 3 || p1.SuccessAmount != 13000 || p1.MerchantCount != 2 || p1.SuccessRate != "66.67" || p1.Label != "测试收款人" {
		t.Fatalf("payee-1 汇总不对：%+v", p1)
	}

	q.Dim = stats.TransferDimChannel
	if rep, err = e.svc.Transfers(e.ctx, q); err != nil || rep.Total != 2 || rep.Items[0].Key != ch1.ID || rep.Items[0].Label != ch1.Name || rep.Items[0].SuccessAmount != 10700 {
		t.Fatalf("按通道分组不对：%+v %v", rep, err)
	}
	q.Dim = stats.TransferDimMerchant
	if rep, err = e.svc.Transfers(e.ctx, q); err != nil || rep.Total != 3 {
		t.Fatalf("按商户分组不对：%+v %v", rep, err)
	}
	var platform bool
	for _, it := range rep.Items {
		if it.Key == 0 && it.Label == "平台发起" {
			platform = true
		}
	}
	if !platform {
		t.Fatalf("平台发起的代付应单独成行：%+v", rep.Items)
	}
	q.Dim, q.MerchantID = stats.TransferDimAccount, m2.ID
	if rep, err = e.svc.Transfers(e.ctx, q); err != nil || rep.Total != 2 || rep.Summary.Amount != 23000 {
		t.Fatalf("按商户过滤不对：%+v %v", rep, err)
	}
	q.MerchantID, q.Account = 0, "payee-2@example.com"
	if rep, err = e.svc.Transfers(e.ctx, q); err != nil || rep.Total != 1 || rep.Items[0].ProcessingCount != 1 {
		t.Fatalf("按账号过滤不对：%+v %v", rep, err)
	}
	if _, err := e.svc.Transfers(e.ctx, stats.TransferQuery{From: today, To: today, Dim: "bogus"}); err == nil {
		t.Fatal("非法维度应被拒绝")
	}
	if _, err := e.svc.Transfers(e.ctx, stats.TransferQuery{From: today.AddDays(-366), To: today}); err == nil {
		t.Fatal("超过 366 天应被拒绝")
	}
}

func TestComplaintStats(t *testing.T) {
	e := setup(t)
	m := testutil.NewMerchant(t, e.pool)
	ch1 := testutil.NewChannel(t, e.pool)
	ch2 := testutil.NewChannel(t, e.pool)
	now := e.clock.Now()
	today := model.DateOf(now)
	add := func(cid, mid int64, kind string, amount money.Amount, status int16, at time.Time) {
		c := &model.Complaint{ChannelID: cid, MerchantID: mid, ThirdID: "CP" + testutil.NewNo(), Kind: kind, Amount: amount, Status: status, CreatedAt: at}
		if _, err := store.ComplaintUpsert(e.ctx, e.pool, c); err != nil {
			t.Fatal(err)
		}
	}
	add(ch1.ID, m.ID, "交易纠纷", 1000, model.ComplaintPending, now.Add(-time.Hour))
	add(ch2.ID, m.ID, "交易纠纷", 2000, model.ComplaintDone, now.Add(-25*time.Hour))
	add(ch2.ID, m.ID, "服务质量", 500, model.ComplaintProcessing, now.Add(-time.Hour))
	add(ch2.ID, 0, "", 300, model.ComplaintPending, now.Add(-time.Hour))
	add(ch2.ID, m.ID, "其他", 100, model.ComplaintPending, now.Add(-60*24*time.Hour)) // 范围外

	rep, err := e.svc.Complaints(e.ctx, stats.ComplaintQuery{From: today.AddDays(-6), To: today})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Total.Count != 4 || rep.Total.Amount != 3800 || rep.Total.PendingCount != 2 || rep.Total.ProcessingCount != 1 || rep.Total.DoneCount != 1 {
		t.Fatalf("投诉合计不对：%+v", rep.Total)
	}
	if len(rep.Days) != 7 || rep.Days[6].Count != 3 || rep.Days[5].Count != 1 || rep.Days[0].Count != 0 {
		t.Fatalf("每日数量不对：%+v", rep.Days)
	}
	if len(rep.Channels) != 2 || rep.Channels[0].ID != ch2.ID || rep.Channels[0].Count != 3 || rep.Channels[0].Label != ch2.Name || rep.Channels[0].Share != "75.00" {
		t.Fatalf("各通道不对：%+v", rep.Channels)
	}
	if len(rep.Merchants) != 2 || rep.Merchants[0].ID != m.ID || rep.Merchants[0].Count != 3 || rep.Merchants[1].Label != "未关联商户" {
		t.Fatalf("商户排行不对：%+v", rep.Merchants)
	}
	if len(rep.Kinds) != 3 || rep.Kinds[0].Key != "交易纠纷" || rep.Kinds[0].Count != 2 {
		t.Fatalf("各类型不对：%+v", rep.Kinds)
	}
	var unclassified bool
	for _, k := range rep.Kinds {
		if k.Key == "" && k.Label == "未分类" {
			unclassified = true
		}
	}
	if !unclassified {
		t.Fatalf("空类型应显示为未分类：%+v", rep.Kinds)
	}
	rep, err = e.svc.Complaints(e.ctx, stats.ComplaintQuery{From: today.AddDays(-6), To: today, ChannelID: ch1.ID})
	if err != nil || rep.Total.Count != 1 || len(rep.Channels) != 1 {
		t.Fatalf("按通道过滤不对：%+v %v", rep, err)
	}
}

// 并发入账与重算同时进行：不死锁，结束后两张聚合表都与订单事实一致。
func TestRegionConcurrentPaidAndRecalc(t *testing.T) {
	e := setup(t)
	m := testutil.NewMerchant(t, e.pool)
	ch := testutil.NewChannel(t, e.pool)
	now := e.clock.Now()
	today := model.DateOf(now)
	const n = 24
	orders := make([]*model.Order, n)
	for i := range orders {
		at := now.Add(-time.Duration(i+1) * time.Minute)
		orders[i] = testutil.NewOrder(t, e.pool, m.ID, func(o *model.Order) {
			o.ChannelID, o.Province = ch.ID, int16([]int{11, 44, 0}[i%3])
			o.CreatedAt = at.Add(-time.Minute)
		})
	}
	paidAt := now.Add(-30 * time.Second)
	var wg sync.WaitGroup
	errs := make(chan error, n+4)
	for i := range orders {
		wg.Add(1)
		go func(o *model.Order) {
			defer wg.Done()
			// 与支付成功事务相同：同一事务内先改订单状态、再累加统计
			errs <- db.InTx(e.ctx, e.pool, func(tx pgx.Tx) error {
				p, hit, err := store.OrderMarkPaid(e.ctx, tx, o.TradeNo, "", "", paidAt)
				if err != nil || !hit {
					return fmt.Errorf("置为已支付失败：%v %v", hit, err)
				}
				return store.StatsAddPaidOrder(e.ctx, tx, today, p)
			})
		}(orders[i])
	}
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := e.svc.Recalc(e.ctx, today)
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	rep, err := e.svc.Region(e.ctx, stats.RegionQuery{From: today, To: today})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Total.PaidCount != n || rep.Total.PaidAmount != n*1000 || len(rep.Rows) != 3 {
		t.Fatalf("并发后地区统计不对：%+v", rep)
	}
	tot, err := store.StatsTotals(e.ctx, e.pool, store.StatsFilter{From: today, To: today})
	if err != nil || tot.PaidCount != n || tot.PaidAmount != n*1000 {
		t.Fatalf("并发后 stats_daily 不对：%+v %v", tot, err)
	}
}

// payInTx 与支付成功事务相同：同一事务内把订单置为已支付并累加两张统计表。
func (e *env) payInTx(tx pgx.Tx, o *model.Order, day model.Date, at time.Time) error {
	p, hit, err := store.OrderMarkPaid(e.ctx, tx, o.TradeNo, "", "", at)
	if err != nil || !hit {
		return fmt.Errorf("置为已支付失败：%v %v", hit, err)
	}
	return store.StatsAddPaidOrder(e.ctx, tx, day, p)
}

// assertStatsMatchFacts 断言某天两张统计表的成交合计与订单事实一致。
func (e *env) assertStatsMatchFacts(day model.Date, merchantID int64, wantCount int64, wantAmount money.Amount) {
	e.t.Helper()
	tot, err := store.StatsTotals(e.ctx, e.pool, store.StatsFilter{From: day, To: day, MerchantID: merchantID})
	if err != nil || tot.PaidCount != wantCount || tot.PaidAmount != wantAmount {
		e.t.Fatalf("商户 %d 的 stats_daily 应为 %d 笔 %s：%+v %v", merchantID, wantCount, wantAmount, tot, err)
	}
	rep, err := e.svc.Region(e.ctx, stats.RegionQuery{From: day, To: day, MerchantID: merchantID})
	if err != nil || rep.Total.PaidCount != wantCount || rep.Total.PaidAmount != wantAmount {
		e.t.Fatalf("商户 %d 的地区统计应为 %d 笔 %s：%+v %v", merchantID, wantCount, wantAmount, rep, err)
	}
}

// 校准不加表锁：有入账事务正在进行（持有统计行的写锁、尚未提交）时，校准照常完成而不是排队等待；
// 入账提交后两边都正确。修复前校准先 LOCK TABLE stats_daily，会等这个入账事务结束（或 5 秒后锁超时失败）。
func TestRecalcDoesNotWaitForInflightPayments(t *testing.T) {
	e := setup(t)
	m1 := testutil.NewMerchant(t, e.pool)
	m2 := testutil.NewMerchant(t, e.pool)
	ch := testutil.NewChannel(t, e.pool)
	now := e.clock.Now()
	today := model.DateOf(now)
	// m2 有一笔成交，聚合表被改出偏差
	e.paidIn(m2.ID, ch.ID, 44, 2000, now.Add(-time.Hour))
	if _, err := e.pool.Exec(e.ctx, `UPDATE stats_daily SET paid_amount = paid_amount + 999 WHERE merchant_id = $1`, m2.ID); err != nil {
		t.Fatal(err)
	}
	// m1 的一笔入账进行中：已改订单、已累加统计，但还没提交。
	// 订单是昨天创建的（今天的下单数回填不涉及这一行；回填是普通的单行 upsert，遇到进行中的入账只做行级等待）
	o := testutil.NewOrder(t, e.pool, m1.ID, func(o *model.Order) {
		o.ChannelID, o.Province, o.CreatedAt = ch.ID, 11, today.Time().Add(-10*time.Minute)
	})
	tx, err := e.pool.Begin(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(e.ctx)
	if err := e.payInTx(tx, o, today, now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}

	rctx, cancel := context.WithTimeout(e.ctx, 3*time.Second)
	defer cancel()
	start := time.Now()
	rows, err := e.svc.Recalc(rctx, today)
	if err != nil {
		t.Fatalf("校准不应等待进行中的入账事务：%v（用时 %v）", err, time.Since(start))
	}
	if rows != 1 {
		t.Fatalf("只有 m2 的 stats_daily 一行有偏差，实际改写 %d 行", rows)
	}
	if err := tx.Commit(e.ctx); err != nil {
		t.Fatal(err)
	}
	e.assertStatsMatchFacts(today, m1.ID, 1, 1000)
	e.assertStatsMatchFacts(today, m2.ID, 1, 2000)
}

// 校准与入账交错：快照算完差额之后、合并之前，同一统计行上又提交了多笔入账（含新的省份行）。
// 差额以增量方式合并，结果与订单事实一致，既不丢掉快照之后的入账，也不重复计入。
func TestRecalcInterleavedWithPayments(t *testing.T) {
	e := setup(t)
	m := testutil.NewMerchant(t, e.pool)
	ch := testutil.NewChannel(t, e.pool)
	now := e.clock.Now()
	today := model.DateOf(now)
	e.paidIn(m.ID, ch.ID, 44, 1000, now.Add(-2*time.Hour))
	// 制造偏差：stats_daily 多记一笔，地区统计少记金额
	if _, err := e.pool.Exec(e.ctx, `UPDATE stats_daily SET paid_count = paid_count + 1, paid_amount = paid_amount + 500 WHERE merchant_id = $1`, m.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.Exec(e.ctx, `UPDATE stats_region_daily SET paid_amount = paid_amount - 300 WHERE merchant_id = $1`, m.ID); err != nil {
		t.Fatal(err)
	}
	var pending []*model.Order
	for i, prov := range []int16{44, 44, 31} {
		pending = append(pending, testutil.NewOrder(t, e.pool, m.ID, func(o *model.Order) {
			o.ChannelID, o.Province, o.CreatedAt = ch.ID, prov, now.Add(-time.Duration(10+i)*time.Minute)
		}))
	}
	hookRan := false
	stats.SetAfterSnapshot(e.svc, func() {
		hookRan = true
		for _, o := range pending {
			if err := db.InTx(e.ctx, e.pool, func(tx pgx.Tx) error { return e.payInTx(tx, o, today, now.Add(-time.Minute)) }); err != nil {
				t.Errorf("快照之后的入账应能立即提交：%v", err)
			}
		}
	})
	rows, err := e.svc.Recalc(e.ctx, today)
	if err != nil || !hookRan {
		t.Fatalf("校准失败：%v hook=%v", err, hookRan)
	}
	if rows != 2 {
		t.Fatalf("两张表各一行有偏差，实际改写 %d 行", rows)
	}
	e.assertStatsMatchFacts(today, m.ID, 4, 4000)
	// 再校准一次：已一致
	stats.SetAfterSnapshot(e.svc, nil)
	if rows, err := e.svc.Recalc(e.ctx, today); err != nil || rows != 0 {
		t.Fatalf("一致时应改写 0 行：%d %v", rows, err)
	}
}
