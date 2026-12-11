package merchant_test

import (
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
)

func TestMerchantStatsAPI(t *testing.T) {
	e := setup(t)
	ctx := testutil.Ctx(t)
	m, other := e.newMerchant(), e.newMerchant()
	ch := testutil.NewChannel(t, e.a.Pool)
	now := time.Now()
	today := model.DateOf(now)
	pay := func(mid int64, province int16, amount money.Amount, at time.Time) {
		o := testutil.NewOrder(t, e.a.Pool, mid, func(o *model.Order) {
			o.ChannelID, o.Province = ch.ID, province
			o.Amount, o.PayAmount, o.MerchantAmount, o.Profit = amount, amount, amount*9/10, amount/20
			o.CreatedAt, o.Status, o.PaidAt = at.Add(-time.Minute), model.OrderPaid, &at
		})
		if err := store.StatsAddPaidOrder(ctx, e.a.Pool, model.DateOf(at), o); err != nil {
			t.Fatal(err)
		}
	}
	pay(m.ID, 44, 1000, now)
	pay(m.ID, 31, 3000, now.Add(-48*time.Hour))
	pay(other.ID, 11, 9000, now) // 其它商户：不可见

	c := e.as(m)
	r := c.get("/stats/daily?from=" + today.AddDays(-6).String() + "&to=" + today.String()).ok()
	items := r.list("items")
	if len(items) != 7 || r.str("items.6.day") != today.String() || r.str("items.6.paid_amount") != "10.00" ||
		r.str("items.4.paid_amount") != "30.00" || r.str("total.paid_amount") != "40.00" || r.str("total.merchant_amount") != "36.00" {
		t.Fatalf("每日统计不符：%s", r.Raw)
	}
	if strings.Contains(string(r.Raw), "profit") {
		t.Fatalf("商户端不应输出平台利润：%s", r.Raw)
	}
	r = c.get("/stats/daily").ok() // 默认最近 30 天
	if len(r.list("items")) != 30 {
		t.Fatalf("默认应为 30 天：%s", r.Raw)
	}
	c.get("/stats/daily?from="+today.AddDays(-400).String()).fail(http.StatusBadRequest, 0)
	c.get("/stats/daily?from=2026-13-01").fail(http.StatusBadRequest, 0)
	r = c.get("/stats/daily?from=" + today.String() + "&merchant_id=" + strconv.FormatInt(other.ID, 10)).ok() // 忽略请求里的商户参数
	if r.str("total.paid_amount") != "10.00" {
		t.Fatalf("只能看到自己的数据：%s", r.Raw)
	}

	body := c.get("/stats/daily/export?from=" + today.String() + "&to=" + today.String())
	if body.Status != http.StatusOK || !strings.Contains(string(body.Raw), "合计") || !strings.Contains(string(body.Raw), "10.00") {
		t.Fatalf("导出不符：%d %s", body.Status, body.Raw)
	}
	if e.audits(m.ID, "merchant.stats.export") != 1 {
		t.Fatal("缺少导出审计")
	}

	r = c.get("/stats/region?from=" + today.AddDays(-6).String()).ok()
	if len(r.list("items")) != 2 || r.str("items.0.name") != "上海" || r.str("items.1.name") != "广东" || r.str("total.paid_amount") != "40.00" {
		t.Fatalf("地区统计不符：%s", r.Raw)
	}
	if strings.Contains(string(r.Raw), "北京") || strings.Contains(string(r.Raw), "profit") {
		t.Fatalf("不应看到其它商户的数据或平台利润：%s", r.Raw)
	}

	e.client().get("/stats/daily").fail(http.StatusUnauthorized, 0)
}
