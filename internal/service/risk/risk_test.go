package risk_test

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/risk"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
)

type env struct {
	t     *testing.T
	db    *pgxpool.Pool
	s     *risk.Service
	conf  *sysconf.Service
	clock *testutil.Clock
	mid   int64
}

func newEnv(t *testing.T) *env {
	t.Helper()
	pool := testutil.NewDB(t)
	c := testutil.NewRedis(t)
	box := testutil.NewSecret(t)
	clock := testutil.NewClock(time.Now())
	conf := sysconf.New(sysconf.Deps{Pool: pool, Cache: c, Secret: box, Now: clock.Now})
	s := risk.New(risk.Deps{Pool: pool, Cache: c, Secret: box, Conf: conf, Now: clock.Now})
	m := testutil.NewMerchant(t, pool)
	return &env{t: t, db: pool, s: s, conf: conf, clock: clock, mid: m.ID}
}

func (e *env) pool() *pgxpool.Pool { return e.db }

func (e *env) set(k, v string) {
	e.t.Helper()
	if err := e.conf.Set(testutil.Ctx(e.t), k, v); err != nil {
		e.t.Fatal(err)
	}
}

func isBiz(err error, status int) bool {
	be, ok := model.AsBizError(err)
	return ok && (be.HTTPStatus == status || be.Code == status)
}

func TestBlacklist(t *testing.T) {
	e := newEnv(t)
	ctx := testutil.Ctx(t)

	if e.s.IsBlacklisted(ctx, model.BlackIP, "192.0.2.1") {
		t.Fatal("空黑名单不应命中")
	}
	b, err := e.s.BlacklistAdd(ctx, risk.BlacklistInput{Kind: model.BlackIP, Content: " 192.0.2.1 ", Remark: "刷单"})
	if err != nil || b.ID == 0 || b.Content != "192.0.2.1" {
		t.Fatalf("加入黑名单：%v %+v", err, b)
	}
	// 新增后立即生效（缓存已失效）
	if !e.s.IsBlacklisted(ctx, model.BlackIP, "192.0.2.1") || e.s.IsBlacklisted(ctx, model.BlackBuyer, "192.0.2.1") {
		t.Fatal("黑名单按类型匹配")
	}
	if err := e.s.CheckIP(ctx, e.mid, "192.0.2.1"); !isBiz(err, model.CodeRiskBlocked) {
		t.Fatalf("黑名单 IP 应被拦截：%v", err)
	}
	if err := e.s.CheckIP(ctx, e.mid, "192.0.2.2"); err != nil {
		t.Fatalf("其它 IP 应放行：%v", err)
	}

	// 带过期时间：到期后不再命中（即使缓存里还有）
	exp := e.clock.Now().Add(time.Hour)
	if _, err := e.s.BlacklistAdd(ctx, risk.BlacklistInput{Kind: model.BlackBuyer, Content: "buyer-x", ExpireAt: &exp}); err != nil {
		t.Fatal(err)
	}
	if err := e.s.CheckBuyer(ctx, e.mid, "buyer-x"); !isBiz(err, model.CodeRiskBlocked) {
		t.Fatalf("未过期的买家应被拦截：%v", err)
	}
	e.clock.Advance(2 * time.Hour)
	if e.s.IsBlacklisted(ctx, model.BlackBuyer, "buyer-x") {
		t.Fatal("过期后不应命中")
	}

	// 入参校验
	for _, in := range []risk.BlacklistInput{
		{Kind: 9, Content: "x"},
		{Kind: model.BlackIP, Content: "not-an-ip"},
		{Kind: model.BlackBuyer, Content: "  "},
		{Kind: model.BlackBuyer, Content: "y", ExpireAt: func() *time.Time { p := e.clock.Now().Add(-time.Minute); return &p }()},
	} {
		if _, err := e.s.BlacklistAdd(ctx, in); !isBiz(err, 400) {
			t.Fatalf("应拒绝 %+v：%v", in, err)
		}
	}

	// 列表与移除
	list, total, err := e.s.BlacklistList(ctx, store.BlacklistFilter{}, store.Page{})
	if err != nil || total != 2 || len(list) != 2 {
		t.Fatalf("黑名单列表：%d %v", total, err)
	}
	if err := e.s.BlacklistRemove(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	if e.s.IsBlacklisted(ctx, model.BlackIP, "192.0.2.1") {
		t.Fatal("移除后应立即失效")
	}
	if err := e.s.BlacklistRemove(ctx, b.ID); !isBiz(err, 404) {
		t.Fatalf("重复移除应 404：%v", err)
	}
}

func TestKeywordAndDomain(t *testing.T) {
	e := newEnv(t)
	ctx := testutil.Ctx(t)

	if err := e.s.CheckKeyword(ctx, e.mid, "任何商品", ""); err != nil {
		t.Fatalf("未配置违禁词应放行：%v", err)
	}
	e.set(sysconf.KeyBlockedKeywords, "代刷,VPN")
	e.set(sysconf.KeyBlockedAlert, "该商品禁止出售，请联系客服")
	err := e.s.CheckKeyword(ctx, e.mid, "高速vpn月卡", "https://shop.example.com/n")
	be, ok := model.AsBizError(err)
	if !ok || be.Code != model.CodeRiskBlocked || be.Msg != "该商品禁止出售，请联系客服" {
		t.Fatalf("违禁词应拦截并返回配置的提示语：%v", err)
	}
	if err := e.s.CheckKeyword(ctx, e.mid, "正常商品", ""); err != nil {
		t.Fatal(err)
	}

	// 授权域名：关闭时放行
	if err := e.s.CheckDomain(ctx, e.mid, "shop.example.com"); err != nil {
		t.Fatal(err)
	}
	e.set(sysconf.KeyDomainCheck, "1")
	if err := e.s.CheckDomain(ctx, e.mid, "shop.example.com"); !isBiz(err, model.CodeRiskBlocked) {
		t.Fatalf("未授权的域名应拦截：%v", err)
	}
	add := func(domain string, status int16) {
		t.Helper()
		d := &model.MerchantDomain{MerchantID: e.mid, Domain: domain, Status: status}
		if err := store.DomainInsert(ctx, e.pool(), d); err != nil {
			t.Fatal(err)
		}
		e.s.Invalidate(ctx)
	}
	add("shop.example.com", model.DomainApproved)
	add("pending.example.com", model.DomainPending)
	add("*.wild.example.com", model.DomainApproved)
	for host, want := range map[string]bool{
		"shop.example.com":              true,
		"SHOP.example.com:8443":         true,
		"pending.example.com":           false,
		"a.wild.example.com":            true,
		"wild.example.com":              false,
		"other.example.com":             false,
		"evil-shop.example.com":         false,
		"shop.example.com.evil.example": false,
	} {
		ok, err := e.s.DomainAllowed(ctx, e.mid, host)
		if err != nil || ok != want {
			t.Fatalf("域名 %s：期望 %v，得到 %v（%v）", host, want, ok, err)
		}
	}
	// 其它商户的授权域名不通用
	other := testutil.NewMerchant(t, e.pool())
	if ok, _ := e.s.DomainAllowed(ctx, other.ID, "shop.example.com"); ok {
		t.Fatal("授权域名按商户隔离")
	}
}

func TestRateLimitAndEvents(t *testing.T) {
	e := newEnv(t)
	ctx := testutil.Ctx(t)
	e.set(sysconf.KeyOrderLimitPerMinute, "2")
	e.set(sysconf.KeyOrderLimitMerchantPerMinute, "0")

	for i := 0; i < 2; i++ {
		if err := e.s.CheckRate(ctx, e.mid, "198.51.100.1"); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.s.CheckRate(ctx, e.mid, "198.51.100.1"); !isBiz(err, 429) {
		t.Fatalf("同一 IP 超过上限应限速：%v", err)
	}
	if err := e.s.CheckRate(ctx, e.mid, "198.51.100.2"); err != nil {
		t.Fatalf("其它 IP 不受影响：%v", err)
	}

	// 按商户限速
	e.set(sysconf.KeyOrderLimitPerMinute, "0")
	e.set(sysconf.KeyOrderLimitMerchantPerMinute, "3")
	for i := 0; i < 3; i++ {
		if err := e.s.CheckRate(ctx, e.mid, "198.51.100.9"); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.s.CheckRate(ctx, e.mid, "198.51.100.10"); !isBiz(err, 429) {
		t.Fatalf("同一商户超过上限应限速：%v", err)
	}

	// 风控事件：同一事件一分钟内只记一次
	for i := 0; i < 5; i++ {
		e.s.Record(ctx, e.mid, model.RiskNotifyFail, "同一条内容", "")
	}
	e.s.Record(ctx, e.mid, model.RiskNotifyFail, "另一条内容", "")
	evs, total, err := e.s.EventList(ctx, store.RiskEventFilter{MerchantID: e.mid}, store.Page{})
	if err != nil {
		t.Fatal(err)
	}
	var notifyFail int
	for _, ev := range evs {
		if ev.Kind == model.RiskNotifyFail {
			notifyFail++
		}
	}
	if notifyFail != 2 || total < 3 { // 另有 2 条限速事件
		t.Fatalf("风控事件去重不正确：notify_fail=%d total=%d", notifyFail, total)
	}
}

func TestCheckOrder(t *testing.T) {
	e := newEnv(t)
	ctx := testutil.Ctx(t)
	e.set(sysconf.KeyBlockedKeywords, "违禁")
	in := risk.OrderCheck{MerchantID: e.mid, Name: "正常商品", ClientIP: "203.0.113.5", Domain: "shop.example.com"}
	if err := e.s.CheckOrder(ctx, in); err != nil {
		t.Fatal(err)
	}
	bad := in
	bad.Name = "违禁商品"
	if err := e.s.CheckOrder(ctx, bad); !isBiz(err, model.CodeRiskBlocked) {
		t.Fatalf("应被违禁词拦截：%v", err)
	}
}
