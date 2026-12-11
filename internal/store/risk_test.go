package store_test

import (
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
)

func TestBlacklist(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)
	now := time.Now().Truncate(time.Millisecond)

	ip := &model.Blacklist{Kind: model.BlackIP, Content: "203.0.113.66", Remark: "刷单"}
	if err := store.BlacklistAdd(ctx, pool, ip); err != nil || ip.ID == 0 || ip.ExpireAt != nil {
		t.Fatalf("%+v %v", ip, err)
	}
	buyer := &model.Blacklist{Kind: model.BlackBuyer, Content: "bad_buyer@example.com", ExpireAt: ptr(now.Add(time.Hour))}
	_ = store.BlacklistAdd(ctx, pool, buyer)
	expired := &model.Blacklist{Kind: model.BlackIP, Content: "203.0.113.77", ExpireAt: ptr(now.Add(-time.Minute))}
	_ = store.BlacklistAdd(ctx, pool, expired)

	exists := func(kind int16, content string, at time.Time) bool {
		t.Helper()
		ok, err := store.BlacklistExists(ctx, pool, kind, content, at)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !exists(model.BlackIP, "203.0.113.66", now) {
		t.Fatal("永久黑名单应命中")
	}
	if exists(model.BlackBuyer, "203.0.113.66", now) {
		t.Fatal("类型不同不应命中")
	}
	if !exists(model.BlackBuyer, "bad_buyer@example.com", now) || exists(model.BlackBuyer, "bad_buyer@example.com", now.Add(2*time.Hour)) {
		t.Fatal("限时黑名单：有效期内命中、过期后不命中")
	}
	if exists(model.BlackIP, "203.0.113.77", now) {
		t.Fatal("已过期的不应命中")
	}
	if exists(model.BlackIP, "", now) {
		t.Fatal("空内容不应命中")
	}

	// 重复加入：覆盖备注与过期时间，不新增行
	again := &model.Blacklist{Kind: model.BlackIP, Content: "203.0.113.66", Remark: "改备注", ExpireAt: ptr(now.Add(time.Hour))}
	if err := store.BlacklistAdd(ctx, pool, again); err != nil || again.ID != ip.ID || again.Remark != "改备注" || again.ExpireAt == nil {
		t.Fatalf("%+v %v", again, err)
	}

	active, _ := store.BlacklistAllActive(ctx, pool, now)
	if len(active) != 2 {
		t.Fatalf("有效黑名单应为 2 条：%d", len(active))
	}
	items, total, err := store.BlacklistList(ctx, pool, store.BlacklistFilter{}, store.Page{})
	if err != nil || total != 3 || items[0].ID != expired.ID {
		t.Fatalf("%d %v", total, err)
	}
	_, total, _ = store.BlacklistList(ctx, pool, store.BlacklistFilter{Kind: ptr(int16(model.BlackIP))}, store.Page{})
	if total != 2 {
		t.Fatalf("按类型：%d", total)
	}
	_, total, _ = store.BlacklistList(ctx, pool, store.BlacklistFilter{Keyword: "bad_buyer"}, store.Page{})
	if total != 1 {
		t.Fatalf("关键字（下划线按字面量）：%d", total)
	}
	_, total, _ = store.BlacklistList(ctx, pool, store.BlacklistFilter{Keyword: "改备注"}, store.Page{})
	if total != 1 {
		t.Fatalf("关键字匹配备注：%d", total)
	}

	if n, err := store.BlacklistDeleteExpired(ctx, pool, now); err != nil || n != 1 {
		t.Fatalf("应清理 1 条过期记录：%d %v", n, err)
	}
	if hit, _ := store.BlacklistDelete(ctx, pool, buyer.ID); !hit {
		t.Fatal("删除应命中")
	}
	if hit, _ := store.BlacklistDelete(ctx, pool, buyer.ID); hit {
		t.Fatal("重复删除不应命中")
	}
	if exists(model.BlackBuyer, "bad_buyer@example.com", now) {
		t.Fatal("移出后不应命中")
	}
}

func TestRiskEvents(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)

	evs := []model.RiskEvent{
		{MerchantID: 1001, Kind: model.RiskKeyword, Content: "违禁词：xx", URL: "https://shop.example.com/a"},
		{MerchantID: 1001, Kind: model.RiskRateLimit, Content: "203.0.113.5"},
		{MerchantID: 1002, Kind: model.RiskKeyword, Content: strings.Repeat("长", 3000), CreatedAt: time.Now().Add(-48 * time.Hour)},
	}
	for i := range evs {
		if err := store.RiskEventInsert(ctx, pool, &evs[i]); err != nil || evs[i].ID == 0 || evs[i].CreatedAt.IsZero() {
			t.Fatalf("%+v %v", evs[i], err)
		}
	}
	if len([]rune(evs[2].Content)) != 1000 {
		t.Fatalf("内容应截断到 1000 字：%d", len([]rune(evs[2].Content)))
	}
	items, total, err := store.RiskEventList(ctx, pool, store.RiskEventFilter{}, store.Page{})
	if err != nil || total != 3 || items[2].ID != evs[2].ID {
		t.Fatalf("按时间倒序：%d %v", total, err)
	}
	_, total, _ = store.RiskEventList(ctx, pool, store.RiskEventFilter{MerchantID: 1001}, store.Page{})
	if total != 2 {
		t.Fatalf("按商户：%d", total)
	}
	_, total, _ = store.RiskEventList(ctx, pool, store.RiskEventFilter{Kind: model.RiskKeyword, Created: store.TimeRange{From: time.Now().Add(-time.Hour)}}, store.Page{})
	if total != 1 {
		t.Fatalf("按类型+时间：%d", total)
	}
	if n, err := store.RiskEventsDeleteBefore(ctx, pool, time.Now().Add(-24*time.Hour), 10); err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	// 分批：每批最多 limit 条
	if n, err := store.RiskEventsDeleteBefore(ctx, pool, time.Now().Add(time.Minute), 1); err != nil || n != 1 {
		t.Fatalf("每批最多 1 条：%d %v", n, err)
	}
}

func TestDomains(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)
	m1, m2 := testutil.NewMerchant(t, pool), testutil.NewMerchant(t, pool)

	d1 := &model.MerchantDomain{MerchantID: m1.ID, Domain: "shop.example.com"}
	if err := store.DomainInsert(ctx, pool, d1); err != nil || d1.ID == 0 || d1.Status != model.DomainPending {
		t.Fatalf("%+v %v", d1, err)
	}
	if err := store.DomainInsert(ctx, pool, &model.MerchantDomain{MerchantID: m1.ID, Domain: "shop.example.com"}); !db.IsUniqueViolation(err) {
		t.Fatalf("同商户重复域名：%v", err)
	}
	d2 := &model.MerchantDomain{MerchantID: m2.ID, Domain: "shop.example.com", Status: model.DomainApproved}
	_ = store.DomainInsert(ctx, pool, d2) // 不同商户可登记同一域名
	d3 := &model.MerchantDomain{MerchantID: m1.ID, Domain: "pay_test.example.org"}
	_ = store.DomainInsert(ctx, pool, d3)

	approved := func(mid int64, domain string) bool {
		t.Helper()
		ok, err := store.DomainApproved(ctx, pool, mid, domain)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if approved(m1.ID, "shop.example.com") {
		t.Fatal("待审核的域名不算授权")
	}
	if !approved(m2.ID, "shop.example.com") {
		t.Fatal("已通过的域名应算授权")
	}
	if approved(m1.ID, "") || approved(m1.ID, "other.example.com") {
		t.Fatal("空域名 / 未登记域名不算授权")
	}
	if hit, _ := store.DomainSetStatus(ctx, pool, d1.ID, model.DomainApproved); !hit {
		t.Fatal("审核应命中")
	}
	if !approved(m1.ID, "shop.example.com") {
		t.Fatal("审核通过后应算授权")
	}
	if g, err := store.DomainGet(ctx, pool, d1.ID); err != nil || g.Status != model.DomainApproved {
		t.Fatalf("%+v %v", g, err)
	}
	if l, _ := store.DomainsOfMerchant(ctx, pool, m1.ID); len(l) != 2 || l[0].ID != d1.ID {
		t.Fatalf("%+v", l)
	}

	items, total, err := store.DomainList(ctx, pool, store.DomainFilter{}, store.Page{})
	if err != nil || total != 3 || items[0].ID != d3.ID {
		t.Fatalf("%d %v", total, err)
	}
	_, total, _ = store.DomainList(ctx, pool, store.DomainFilter{Status: ptr(int16(model.DomainPending))}, store.Page{})
	if total != 1 {
		t.Fatalf("待审核：%d", total)
	}
	_, total, _ = store.DomainList(ctx, pool, store.DomainFilter{MerchantID: m1.ID, Keyword: "pay_test"}, store.Page{})
	if total != 1 {
		t.Fatalf("商户+关键字：%d", total)
	}
	_, total, _ = store.DomainList(ctx, pool, store.DomainFilter{Keyword: "EXAMPLE.COM"}, store.Page{})
	if total != 2 {
		t.Fatalf("关键字不区分大小写：%d", total)
	}

	// 商户只能删自己的域名；后台（merchantID=0）不限
	if hit, _ := store.DomainDelete(ctx, pool, d2.ID, m1.ID); hit {
		t.Fatal("不能删除别的商户的域名")
	}
	if hit, _ := store.DomainDelete(ctx, pool, d1.ID, m1.ID); !hit {
		t.Fatal("删除自己的域名应命中")
	}
	if hit, _ := store.DomainDelete(ctx, pool, d2.ID, 0); !hit {
		t.Fatal("后台删除应命中")
	}
	if _, err := store.DomainGet(ctx, pool, d2.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("%v", err)
	}
	// 删除商户时域名级联删除
	if _, err := pool.Exec(ctx, `DELETE FROM merchants WHERE id = $1`, m1.ID); err != nil {
		t.Fatal(err)
	}
	if l, _ := store.DomainsOfMerchant(ctx, pool, m1.ID); len(l) != 0 {
		t.Fatal("域名应随商户级联删除")
	}
}

func TestInviteCodes(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)

	c1, err := store.InviteInsert(ctx, pool, "INVITE-AAA")
	if err != nil || c1.ID == 0 || c1.Status != model.InviteUnused || c1.UsedBy != nil || c1.UsedAt != nil {
		t.Fatalf("%+v %v", c1, err)
	}
	if _, err := store.InviteInsert(ctx, pool, "INVITE-AAA"); !db.IsUniqueViolation(err) {
		t.Fatalf("邀请码重复：%v", err)
	}
	c2, _ := store.InviteInsert(ctx, pool, "INVITE-BBB")

	// 20 个并发注册抢同一个邀请码：恰好一个成功
	var wins atomic.Int32
	var winner atomic.Int64
	var wg sync.WaitGroup
	at := time.Now().Truncate(time.Millisecond)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(uid int64) {
			defer wg.Done()
			hit, err := store.InviteUse(ctx, pool, "INVITE-AAA", uid, at)
			if err != nil {
				t.Errorf("InviteUse: %v", err)
			}
			if hit {
				wins.Add(1)
				winner.Store(uid)
			}
		}(int64(2000 + i))
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("邀请码应恰好被核销一次：%d", wins.Load())
	}
	got, err := store.InviteGetByCode(ctx, pool, "INVITE-AAA")
	if err != nil || got.Status != model.InviteUsed || got.UsedBy == nil || *got.UsedBy != winner.Load() || got.UsedAt == nil || !got.UsedAt.Equal(at) {
		t.Fatalf("%+v %v", got, err)
	}
	if hit, _ := store.InviteUse(ctx, pool, "NO-SUCH-CODE", 1, at); hit {
		t.Fatal("不存在的邀请码不应命中")
	}
	if _, err := store.InviteGetByCode(ctx, pool, "NO-SUCH-CODE"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("%v", err)
	}

	items, total, err := store.InviteList(ctx, pool, nil, store.Page{})
	if err != nil || total != 2 || items[0].ID != c2.ID {
		t.Fatalf("%d %v", total, err)
	}
	items, total, _ = store.InviteList(ctx, pool, ptr(int16(model.InviteUnused)), store.Page{})
	if total != 1 || items[0].Code != "INVITE-BBB" {
		t.Fatalf("未使用：%d", total)
	}
	if hit, _ := store.InviteDelete(ctx, pool, c2.ID); !hit {
		t.Fatal("删除应命中")
	}
	if hit, _ := store.InviteDelete(ctx, pool, c2.ID); hit {
		t.Fatal("重复删除不应命中")
	}
}
