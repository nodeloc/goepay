package store_test

import (
	"errors"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
)

func TestComplaints(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)
	m := testutil.NewMerchant(t, pool)
	ch := testutil.NewChannel(t, pool)
	ch2 := testutil.NewChannel(t, pool)

	// 首次同步：还关联不到订单与商户
	c := &model.Complaint{ChannelID: ch.ID, ThirdID: "CP-1001", Kind: "交易投诉", Title: "未收到货", Content: "付款后未发货", Phone: "13800000000", Amount: 1000}
	created, err := store.ComplaintUpsert(ctx, pool, c)
	if err != nil || !created || c.ID == 0 || string(c.Detail) != "{}" || c.Status != model.ComplaintPending || c.CreatedAt.IsZero() {
		t.Fatalf("created=%v %+v %v", created, c, err)
	}
	firstID, firstUpdated := c.ID, c.UpdatedAt

	// 再次同步：状态与 detail 跟随上游，商户/订单补齐，标题等保持首次的值
	again := &model.Complaint{ChannelID: ch.ID, ThirdID: "CP-1001", MerchantID: m.ID, TradeNo: "T123", Title: "被改写的标题",
		Status: model.ComplaintProcessing, Detail: []byte(`{"images":["a.png"]}`)}
	created, err = store.ComplaintUpsert(ctx, pool, again)
	if err != nil || created || again.ID != firstID {
		t.Fatalf("应为更新而非新建：created=%v id=%d err=%v", created, again.ID, err)
	}
	if again.Status != model.ComplaintProcessing || again.MerchantID != m.ID || again.TradeNo != "T123" || again.Title != "未收到货" ||
		string(again.Detail) != `{"images": ["a.png"]}` || again.UpdatedAt.Before(firstUpdated) {
		t.Fatalf("%+v", again)
	}
	// 已关联的商户/订单不会被后续同步覆盖
	third := &model.Complaint{ChannelID: ch.ID, ThirdID: "CP-1001", MerchantID: 4242, TradeNo: "OTHER", Status: model.ComplaintDone}
	if created, _ := store.ComplaintUpsert(ctx, pool, third); created || third.MerchantID != m.ID || third.TradeNo != "T123" || third.Status != model.ComplaintDone {
		t.Fatalf("%+v", third)
	}
	// 不同通道下相同的上游单号是不同的投诉
	other := &model.Complaint{ChannelID: ch2.ID, ThirdID: "CP-1001", MerchantID: m.ID}
	if created, err := store.ComplaintUpsert(ctx, pool, other); err != nil || !created || other.ID == firstID {
		t.Fatalf("created=%v %v", created, err)
	}

	got, err := store.ComplaintGet(ctx, pool, firstID)
	if err != nil || got.Phone != "13800000000" || got.Amount != 1000 {
		t.Fatalf("%+v %v", got, err)
	}
	if g, err := store.ComplaintGetByThirdID(ctx, pool, ch2.ID, "CP-1001"); err != nil || g.ID != other.ID {
		t.Fatalf("%v", err)
	}
	if _, err := store.ComplaintGet(ctx, pool, 999999); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("%v", err)
	}
	if hit, _ := store.ComplaintSetStatus(ctx, pool, other.ID, model.ComplaintProcessing); !hit {
		t.Fatal("应命中")
	}
	if hit, _ := store.ComplaintSetStatus(ctx, pool, 999999, model.ComplaintDone); hit {
		t.Fatal("不存在的投诉不应命中")
	}

	// 列表与计数
	items, total, err := store.ComplaintList(ctx, pool, store.ComplaintFilter{MerchantID: m.ID}, store.Page{})
	if err != nil || total != 2 || items[0].ID != other.ID {
		t.Fatalf("按 id 倒序：%d %v", total, err)
	}
	_, total, _ = store.ComplaintList(ctx, pool, store.ComplaintFilter{Status: ptr(int16(model.ComplaintDone))}, store.Page{})
	if total != 1 {
		t.Fatalf("按状态：%d", total)
	}
	_, total, _ = store.ComplaintList(ctx, pool, store.ComplaintFilter{ChannelID: ch2.ID, ThirdID: "CP-1001"}, store.Page{})
	if total != 1 {
		t.Fatalf("按通道+上游单号：%d", total)
	}
	_, total, _ = store.ComplaintList(ctx, pool, store.ComplaintFilter{TradeNo: "T123", Created: store.TimeRange{From: time.Now().Add(-time.Minute)}}, store.Page{})
	if total != 1 {
		t.Fatalf("按订单+时间：%d", total)
	}
	if n, _ := store.ComplaintCountByStatus(ctx, pool, 0, model.ComplaintProcessing); n != 1 {
		t.Fatalf("处理中：%d", n)
	}
	if n, _ := store.ComplaintCountByStatus(ctx, pool, m.ID, model.ComplaintPending); n != 0 {
		t.Fatalf("待处理：%d", n)
	}
	open, _ := store.ComplaintsOpenSince(ctx, pool, time.Now().Add(-time.Hour), 0)
	if len(open) != 1 || open[0].ID != other.ID {
		t.Fatalf("未完成的投诉：%+v", open)
	}

	// 回复
	r1 := &model.ComplaintReply{ComplaintID: firstID, AuthorType: model.AuthorUser, Author: "买家", Content: "一直没有发货"}
	r2 := &model.ComplaintReply{ComplaintID: firstID, AuthorType: model.AuthorMerchant, Author: "商户", Content: "已补发", Images: []byte(`["https://img.example.com/1.png"]`)}
	for _, r := range []*model.ComplaintReply{r1, r2} {
		if err := store.ComplaintReplyInsert(ctx, pool, r); err != nil || r.ID == 0 {
			t.Fatalf("%+v %v", r, err)
		}
	}
	if string(r1.Images) != "[]" {
		t.Fatalf("空图片应写入 []：%s", r1.Images)
	}
	replies, _ := store.ComplaintRepliesList(ctx, pool, firstID)
	if len(replies) != 2 || replies[0].ID != r1.ID || replies[1].AuthorType != model.AuthorMerchant {
		t.Fatalf("%+v", replies)
	}
	if err := store.ComplaintReplyInsert(ctx, pool, &model.ComplaintReply{ComplaintID: 999999, Content: "x"}); !db.IsForeignKeyViolation(err) {
		t.Fatalf("不存在的投诉应外键冲突：%v", err)
	}
	// 删除投诉时回复级联删除
	if _, err := pool.Exec(ctx, `DELETE FROM complaints WHERE id = $1`, firstID); err != nil {
		t.Fatal(err)
	}
	if replies, _ := store.ComplaintRepliesList(ctx, pool, firstID); len(replies) != 0 {
		t.Fatal("回复应级联删除")
	}
}

func TestAnnouncements(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)

	a := &model.Announcement{Content: "系统将于今晚维护", Color: "#f00", Sort: 2, Status: model.StatusOn}
	b := &model.Announcement{Content: "新增微信支付通道", Sort: 1, Status: model.StatusOn}
	c := &model.Announcement{Content: "草稿", Sort: 0, Status: model.StatusOff}
	for _, x := range []*model.Announcement{a, b, c} {
		if err := store.AnnouncementInsert(ctx, pool, x); err != nil || x.ID == 0 || x.CreatedAt.IsZero() {
			t.Fatalf("%+v %v", x, err)
		}
	}
	all, _ := store.AnnouncementList(ctx, pool)
	if len(all) != 3 || all[0].ID != c.ID || all[2].ID != a.ID {
		t.Fatalf("按 sort 升序：%+v", all)
	}
	active, _ := store.AnnouncementListActive(ctx, pool)
	if len(active) != 2 || active[0].ID != b.ID {
		t.Fatalf("%+v", active)
	}
	if hit, err := store.AnnouncementUpdate(ctx, pool, c.ID, store.Fields{"status": model.StatusOn, "content": "正式发布"}); err != nil || !hit {
		t.Fatalf("hit=%v err=%v", hit, err)
	}
	if g, err := store.AnnouncementGet(ctx, pool, c.ID); err != nil || g.Content != "正式发布" || g.Status != model.StatusOn {
		t.Fatalf("%+v %v", g, err)
	}
	if _, err := store.AnnouncementUpdate(ctx, pool, c.ID, store.Fields{"id": 1}); err == nil {
		t.Fatal("主键不允许更新")
	}
	if hit, _ := store.AnnouncementDelete(ctx, pool, a.ID); !hit {
		t.Fatal("删除应命中")
	}
	if _, err := store.AnnouncementGet(ctx, pool, a.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("%v", err)
	}
}

func TestStatsDaily(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)
	d1 := model.Date{Year: 2025, Month: 3, Day: 10}
	d2 := d1.AddDays(1)
	const m1, m2, c1, c2 = int64(1001), int64(1002), int64(11), int64(12)
	ali, wx := testutil.PayTypeAlipay, testutil.PayTypeWxpay

	add := func(day model.Date, mid, cid int64, pt int, paid, mer, profit int64) {
		t.Helper()
		if err := store.StatsAddPaid(ctx, pool, day, mid, cid, pt, money.Amount(paid), money.Amount(mer), money.Amount(profit)); err != nil {
			t.Fatal(err)
		}
	}
	// d1：m1 在 c1 成交 3 笔（同一维度累加），在 c2/微信 成交 1 笔；m2 在 c1 成交 1 笔
	add(d1, m1, c1, ali, 1000, 990, 6)
	add(d1, m1, c1, ali, 2000, 1980, 12)
	add(d1, m1, c1, ali, 500, 495, 3)
	add(d1, m1, c2, wx, 300, 300, 0)
	add(d1, m2, c1, ali, 10000, 9900, 60)
	// d2：m1 在 c1 成交 1 笔
	add(d2, m1, c1, ali, 400, 396, 2)
	// 退款：已有行上累加；没有成交行的维度也能直接创建
	if err := store.StatsAddRefund(ctx, pool, d1, m1, c1, ali, 700); err != nil {
		t.Fatal(err)
	}
	_ = store.StatsAddRefund(ctx, pool, d1, m1, c1, ali, 300)
	_ = store.StatsAddRefund(ctx, pool, d2, m2, c1, ali, 50)
	// 回填创建订单数：覆盖写，不影响其它列
	_ = store.StatsSetOrderCount(ctx, pool, d1, m1, c1, ali, 9)
	_ = store.StatsSetOrderCount(ctx, pool, d1, m1, c1, ali, 5)
	_ = store.StatsSetOrderCount(ctx, pool, d1, m1, 0, ali, 2) // 未选通道的订单

	rows, err := store.StatsDailyList(ctx, pool, store.StatsFilter{From: d1, To: d1, MerchantID: m1, ChannelID: c1})
	if err != nil || len(rows) != 1 {
		t.Fatalf("%+v %v", rows, err)
	}
	r := rows[0]
	if r.Day != d1 || r.PaidCount != 3 || r.PaidAmount != 3500 || r.MerchantAmount != 3465 || r.Profit != 21 ||
		r.RefundCount != 2 || r.RefundAmount != 1000 || r.OrderCount != 5 {
		t.Fatalf("upsert 累加不符：%+v", r)
	}

	// 合计
	tot, err := store.StatsTotals(ctx, pool, store.StatsFilter{})
	if err != nil || tot.PaidCount != 6 || tot.PaidAmount != 14200 || tot.MerchantAmount != 14061 || tot.Profit != 83 ||
		tot.RefundCount != 3 || tot.RefundAmount != 1050 || tot.OrderCount != 7 {
		t.Fatalf("%+v %v", tot, err)
	}
	if tot, _ := store.StatsTotals(ctx, pool, store.StatsFilter{From: d1, To: d1, MerchantID: m1}); tot.PaidCount != 4 || tot.PaidAmount != 3800 {
		t.Fatalf("按商户+日期：%+v", tot)
	}
	if tot, _ := store.StatsTotals(ctx, pool, store.StatsFilter{PayTypeID: wx}); tot.PaidCount != 1 || tot.PaidAmount != 300 {
		t.Fatalf("按支付方式：%+v", tot)
	}
	if tot, _ := store.StatsTotals(ctx, pool, store.StatsFilter{From: d2.AddDays(1)}); tot.PaidCount != 0 || tot.PaidAmount != 0 || tot.RefundAmount != 0 {
		t.Fatalf("无数据应全为 0：%+v", tot)
	}

	// 按天
	days, err := store.StatsByDay(ctx, pool, store.StatsFilter{From: d1, To: d2})
	if err != nil || len(days) != 2 || days[0].Day != d1 || days[1].Day != d2 {
		t.Fatalf("%+v %v", days, err)
	}
	if days[0].PaidCount != 5 || days[0].PaidAmount != 13800 || days[0].RefundAmount != 1000 || days[1].PaidCount != 1 || days[1].RefundAmount != 50 {
		t.Fatalf("%+v", days)
	}
	if days, _ := store.StatsByDay(ctx, pool, store.StatsFilter{MerchantID: m2, From: d1, To: d1}); len(days) != 1 || days[0].PaidAmount != 10000 {
		t.Fatalf("%+v", days)
	}

	// 分组排行：按成交金额降序
	byMerchant, err := store.StatsGroupBy(ctx, pool, store.StatsFilter{From: d1, To: d2}, store.StatsDimMerchant, 10)
	if err != nil || len(byMerchant) != 2 || byMerchant[0].Key != m2 || byMerchant[0].PaidAmount != 10000 || byMerchant[1].Key != m1 || byMerchant[1].PaidAmount != 4200 {
		t.Fatalf("%+v %v", byMerchant, err)
	}
	byChannel, _ := store.StatsGroupBy(ctx, pool, store.StatsFilter{From: d1, To: d1}, store.StatsDimChannel, 0)
	if len(byChannel) != 3 || byChannel[0].Key != c1 || byChannel[0].PaidAmount != 13500 || byChannel[1].Key != c2 || byChannel[2].Key != 0 {
		t.Fatalf("%+v", byChannel)
	}
	byType, _ := store.StatsGroupBy(ctx, pool, store.StatsFilter{}, store.StatsDimPayType, 1)
	if len(byType) != 1 || byType[0].Key != int64(ali) {
		t.Fatalf("limit=1：%+v", byType)
	}
	// 维度白名单
	for _, bad := range []string{"", "day", "merchant_id; DROP TABLE stats_daily", "profit"} {
		if _, err := store.StatsGroupBy(ctx, pool, store.StatsFilter{}, bad, 10); err == nil {
			t.Errorf("维度 %q 应被拒绝", bad)
		}
	}
	if n, _ := pool.Exec(ctx, `SELECT 1 FROM stats_daily`); n.RowsAffected() == 0 {
		t.Fatal("表应仍然存在且有数据")
	}
}
