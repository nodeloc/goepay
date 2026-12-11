package admin_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/ledger"
	"github.com/nodeloc/goepay/internal/testutil"
)

// 财务 / 总账：科目余额表、记账凭证、对账、日结的权限与基本行为。
func TestLedgerRoutes(t *testing.T) {
	e := setup(t)
	m := testutil.NewMerchant(t, e.a.Pool)
	rec, err := e.a.Ledger.ChangeAuto(e.ctx, ledger.ChangeInput{
		MerchantID: m.ID, Direction: model.DirIncome, Amount: 10000, BizType: model.BalAdjust, TradeNo: "ADJ-LEDGER-1", Remark: "测试加款",
	})
	if err != nil {
		t.Fatal(err)
	}

	other := e.as(e.newAdmin(model.PermOrderView))
	other.get("/ledger/accounts").fail(http.StatusForbidden, 0)
	other.get("/ledger/entries").fail(http.StatusForbidden, 0)

	va := e.newAdmin(model.PermLedgerView)
	v := e.as(va)
	tb := v.get("/ledger/accounts").ok()
	if !tb.boolean("balanced") || tb.str("total.close_debit") != tb.str("total.close_credit") {
		t.Fatalf("科目余额表应平衡：%s", tb.Raw)
	}
	found := false
	for i := range tb.list("rows") {
		if tb.str("rows."+id(int64(i))+".code") == "M:*:AVAIL" {
			found = tb.str("rows."+id(int64(i))+".close_credit") == "100.00"
		}
	}
	if !found {
		t.Fatalf("应有商户可用余额汇总行，期末贷方 100.00：%s", tb.Raw)
	}
	one := v.get("/ledger/accounts?merchant_id=" + id(m.ID)).ok()
	if len(one.list("rows")) != 1 || one.str("rows.0.code") != "M:"+id(m.ID)+":AVAIL" {
		t.Fatalf("单商户科目余额表：%s", one.Raw)
	}
	v.get("/ledger/accounts?from=2026-02-01&to=2026-01-01").fail(http.StatusBadRequest, 0)

	list := v.get("/ledger/entries?merchant_id=" + id(m.ID)).ok()
	if list.num("total") != 1 || list.str("items.0.biz_no") != "ADJ-LEDGER-1" || list.str("items.0.biz_name") == "" {
		t.Fatalf("凭证列表：%s", list.Raw)
	}
	no := list.str("items.0.entry_no")
	if !strings.HasPrefix(no, "J") || int64(list.num("items.0.id")) != *rec.EntryID {
		t.Fatalf("凭证号 / ID 不符：%s", list.Raw)
	}
	if byNo := v.get("/ledger/entries?biz_no=ADJ-LEDGER-1").ok(); byNo.num("total") != 1 {
		t.Fatalf("按业务单号查：%s", byNo.Raw)
	}
	d := v.get("/ledger/entries/" + no).ok()
	if len(d.list("lines")) != 2 || d.str("amount") != "100.00" {
		t.Fatalf("凭证详情：%s", d.Raw)
	}
	v.get("/ledger/entries/" + id(*rec.EntryID)).ok()
	v.get("/ledger/entries/J000000000").fail(http.StatusNotFound, 0)
	v.get("/ledger/entries?from=2024-01-01&to=2026-01-01").fail(http.StatusBadRequest, 0)

	if body := v.get("/ledger/entries/export?biz_no=ADJ-LEDGER-1").csv(); !strings.Contains(body, no) || !strings.Contains(body, "EXP:ADJUST") {
		t.Fatalf("凭证导出：%s", body)
	}
	if body := v.get("/ledger/accounts/export").csv(); !strings.Contains(body, "M:*:AVAIL") {
		t.Fatalf("科目余额表导出：%s", body)
	}
	if len(e.audits(va.ID, "ledger.export")) != 2 {
		t.Fatal("导出应写审计")
	}

	// 对账与日结要 system.config
	v.post("/ledger/checks", nil).fail(http.StatusForbidden, 0)
	oa := e.newAdmin(model.PermLedgerView, model.PermSystemConfig)
	op := e.as(oa)
	c := op.post("/ledger/checks", nil).ok()
	if !c.boolean("ok") || c.str("operator") != oa.Username || c.str("trigger") != "admin" {
		t.Fatalf("手动对账：%s", c.Raw)
	}
	if len(e.audits(oa.ID, "ledger.reconcile")) != 1 {
		t.Fatal("手动对账应写审计")
	}
	checks := v.get("/ledger/checks").ok()
	if checks.num("total") != 1 || checks.at("rollups") == nil {
		t.Fatalf("对账记录：%s", checks.Raw)
	}
	today := model.DateOf(e.a.Now()).String()
	op.post("/ledger/rollup", map[string]any{"from": today, "to": today}).fail(http.StatusBadRequest, 0)
	op.post("/ledger/rollup", map[string]any{}).fail(http.StatusBadRequest, 0)
	testutil.AssertLedger(t, e.a.Pool)
}
