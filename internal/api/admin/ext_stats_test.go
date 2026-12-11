package admin_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
)

func TestStatsExtRoutes(t *testing.T) {
	e := setup(t)
	ctx := testutil.Ctx(t)
	m := testutil.NewMerchant(t, e.a.Pool)
	ch := testutil.NewChannel(t, e.a.Pool)
	now := time.Now()
	today := model.DateOf(now).String()

	o := testutil.NewOrder(t, e.a.Pool, m.ID, func(o *model.Order) {
		o.ChannelID, o.Province, o.Buyer = ch.ID, 44, "buyer-x@example.com"
		o.Status, o.PaidAt = model.OrderPaid, &now
	})
	if err := store.StatsAddPaidOrder(ctx, e.a.Pool, model.DateOf(now), o); err != nil {
		t.Fatal(err)
	}
	testutil.NewTransfer(t, e.a.Pool, m.ID, ch.ID, 5000, func(x *model.Transfer) { x.Account = "payee-x@example.com" })
	if _, err := store.ComplaintUpsert(ctx, e.a.Pool, &model.Complaint{ChannelID: ch.ID, MerchantID: m.ID, ThirdID: "CP-STATS", Kind: "交易纠纷", Amount: 100}); err != nil {
		t.Fatal(err)
	}

	// 只有 dashboard.view：地区、投诉可看；支付用户与代付统计还需要对应模块的查看权限
	dash := e.newAdmin(model.PermDashboardView)
	c := e.as(dash)
	r := c.get("/stats/region?from=" + today + "&to=" + today).ok()
	if rows := r.list("rows"); len(rows) != 1 || r.num("rows.0.province") != 44 || r.str("rows.0.name") != "广东" || r.str("total.paid_amount") != "10.00" {
		t.Fatalf("地区统计不符：%s", r.Raw)
	}
	r = c.get("/stats/complaints").ok()
	if r.num("total.count") != 1 || len(r.list("days")) != 30 || r.str("kinds.0.label") != "交易纠纷" {
		t.Fatalf("投诉统计不符：%s", r.Raw)
	}
	c.get("/stats/buyers").fail(http.StatusForbidden, 0)
	c.get("/stats/transfers").fail(http.StatusForbidden, 0)
	e.as(e.newAdmin(model.PermOrderView)).get("/stats/buyers").fail(http.StatusForbidden, 0)
	e.as(e.newAdmin(model.PermOrderView)).get("/stats/region").fail(http.StatusForbidden, 0)

	body := c.get("/stats/region/export?from=" + today + "&to=" + today).csv()
	if !strings.Contains(body, "广东,44,") || !strings.Contains(body, "合计") {
		t.Fatalf("地区导出不符：%s", body)
	}
	if len(e.audits(dash.ID, "stats.export")) != 1 {
		t.Fatal("缺少导出审计")
	}

	buyerAdmin := e.newAdmin(model.PermDashboardView, model.PermOrderView)
	b := e.as(buyerAdmin)
	r = b.get("/stats/buyers?sort=count").ok()
	if r.num("total") != 1 || r.str("items.0.buyer") != "buyer-x@example.com" || r.num("items.0.paid_count") != 1 || r.boolean("items.0.blacklisted") {
		t.Fatalf("支付用户统计不符：%s", r.Raw)
	}
	if body := b.get("/stats/buyers/export").csv(); !strings.Contains(body, "buyer-x@example.com") {
		t.Fatalf("支付用户导出不符：%s", body)
	}
	// 跨度超过 31 天
	from := model.DateOf(now).AddDays(-31).String()
	b.get("/stats/buyers?from="+from+"&to="+today).fail(http.StatusBadRequest, 0)
	b.get("/stats/buyers?from=bad").fail(http.StatusBadRequest, 0)

	tr := e.as(e.newAdmin(model.PermDashboardView, model.PermTransferView))
	r = tr.get("/stats/transfers").ok()
	if r.str("dim") != "account" || r.num("total") != 1 || r.str("items.0.account") != "payee-x@example.com" || r.num("summary.processing_count") != 1 {
		t.Fatalf("代付统计不符：%s", r.Raw)
	}
	r = tr.get("/stats/transfers?dim=merchant").ok()
	if r.num("items.0.key") != float64(m.ID) {
		t.Fatalf("按商户的代付统计不符：%s", r.Raw)
	}
	tr.get("/stats/transfers?dim=bogus").fail(http.StatusBadRequest, 0)
	if body := tr.get("/stats/transfers/export?dim=channel").csv(); !strings.Contains(body, ch.Name) {
		t.Fatalf("代付统计导出不符：%s", body)
	}
}
