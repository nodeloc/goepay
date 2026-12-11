package admin

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/ledger"
	"github.com/nodeloc/goepay/internal/store"
)

// 财务 / 总账（复式账本）：科目余额表、记账凭证、对账、日结。见 docs/CONSOLE_API_ADMIN.md「总账」。

const (
	actLedgerReconcile = "ledger.reconcile"
	actLedgerRollup    = "ledger.rollup"
	actLedgerExport    = "ledger.export"

	maxLedgerExportEntries = 50000
	maxLedgerRangeDays     = 366 // 凭证列表 / 导出的日期跨度上限
)

// mountLedger 注册总账路由：查看与导出要 ledger.view；手动对账、重新日结另需 system.config。
func (h *handler) mountLedger(r chi.Router) {
	perm := h.a.Auth.RequireAdmin
	exportLimit := h.limit("export", 10, time.Minute)
	r.Group(func(r chi.Router) {
		r.Use(perm(model.PermLedgerView))
		r.Get("/ledger/accounts", h.ledgerTrial)
		r.With(exportLimit).Get("/ledger/accounts/export", h.ledgerTrialExport)
		r.Get("/ledger/entries", h.ledgerEntries)
		r.With(exportLimit).Get("/ledger/entries/export", h.ledgerEntriesExport)
		r.Get("/ledger/entries/{key}", h.ledgerEntry)
		r.Get("/ledger/checks", h.ledgerChecks)
	})
	r.Group(func(r chi.Router) {
		r.Use(perm(model.PermLedgerView, model.PermSystemConfig))
		r.With(h.limit("ledger-reconcile", 6, time.Minute)).Post("/ledger/checks", h.ledgerReconcile)
		r.With(h.limit("ledger-rollup", 6, time.Minute)).Post("/ledger/rollup", h.ledgerRollup)
	})
}

// trialRange 解析科目余额表的日期区间：默认本月 1 日到今天。
func (h *handler) trialRange(r *http.Request) (from, to model.Date, err error) {
	if from, err = queryDate(r, "from"); err != nil {
		return
	}
	if to, err = queryDate(r, "to"); err != nil {
		return
	}
	today := model.DateOf(h.a.Now())
	if from.IsZero() && to.IsZero() {
		from, to = model.Date{Year: today.Year, Month: today.Month, Day: 1}, today
	}
	if !from.IsZero() && !to.IsZero() && to.Before(from) {
		err = model.BadRequest("结束日期不能早于开始日期")
	}
	return
}

func (h *handler) channelNames(ctx context.Context) (map[int64]string, error) {
	chs, err := store.ChannelsAll(ctx, h.a.Pool)
	if err != nil {
		return nil, err
	}
	out := make(map[int64]string, len(chs))
	for _, c := range chs {
		out[c.ID] = c.Name
	}
	return out, nil
}

func (h *handler) trial(r *http.Request) (*ledger.TrialBalance, error) {
	from, to, err := h.trialRange(r)
	if err != nil {
		return nil, err
	}
	names, err := h.channelNames(r.Context())
	if err != nil {
		return nil, err
	}
	return h.a.Ledger.Trial(r.Context(), from, to, httpx.QueryInt64(r, "merchant_id", 0), names)
}

// GET /ledger/accounts?from&to&merchant_id —— 科目余额表（试算平衡）
func (h *handler) ledgerTrial(w http.ResponseWriter, r *http.Request) {
	tb, err := h.trial(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, tb)
}

// GET /ledger/accounts/export —— 科目余额表 CSV
func (h *handler) ledgerTrialExport(w http.ResponseWriter, r *http.Request) {
	tb, err := h.trial(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actLedgerExport, "accounts", map[string]any{"from": tb.From.String(), "to": tb.To.String(), "merchant_id": tb.MerchantID})
	c := newCSV(w, exportName("ledger-accounts", h.a.Now()), []string{
		"科目代码", "科目名称", "类型", "科目数", "期初借方", "期初贷方", "本期借方", "本期贷方", "期末借方", "期末贷方",
	})
	rows := append(append([]ledger.TrialRow(nil), tb.Rows...), tb.Total)
	for _, t := range rows {
		if err := c.row(t.Code, t.Name, t.TypeName, idStr(int64(t.Accounts)), t.OpenDebit.String(), t.OpenCredit.String(),
			t.PeriodDebit.String(), t.PeriodCredit.String(), t.CloseDebit.String(), t.CloseCredit.String()); err != nil {
			break
		}
	}
	c.flush()
}

// entryFilter 解析凭证列表的过滤条件；不给业务单号时默认最近 7 天，日期跨度不超过 366 天。
func (h *handler) entryFilter(r *http.Request) (ledger.EntryFilter, error) {
	f := ledger.EntryFilter{
		BizType: httpx.QueryString(r, "biz_type"), BizNo: httpx.QueryString(r, "biz_no"),
		MerchantID: httpx.QueryInt64(r, "merchant_id", 0), Account: httpx.QueryString(r, "account"),
	}
	var err error
	if f.From, err = queryDate(r, "from"); err != nil {
		return f, err
	}
	if f.To, err = queryDate(r, "to"); err != nil {
		return f, err
	}
	if len(f.BizNo) > 64 || len(f.BizType) > 32 || len(f.Account) > 64 {
		return f, model.BadRequest("查询参数过长")
	}
	if f.BizNo != "" {
		return f, nil // 按业务单号查：命中索引，不限日期
	}
	today := model.DateOf(h.a.Now())
	if f.From.IsZero() && f.To.IsZero() {
		f.From, f.To = today.AddDays(-6), today
	}
	if f.To.IsZero() {
		f.To = today
	}
	if f.From.IsZero() {
		f.From = f.To.AddDays(-(maxLedgerRangeDays - 1))
	}
	if f.To.Before(f.From) {
		return f, model.BadRequest("结束日期不能早于开始日期")
	}
	if f.From.AddDays(maxLedgerRangeDays).Before(f.To) || f.From.AddDays(maxLedgerRangeDays) == f.To {
		return f, model.BadRequest("日期跨度不能超过 %d 天", maxLedgerRangeDays)
	}
	return f, nil
}

// GET /ledger/entries?from&to&biz_type&biz_no&merchant_id&account —— 记账凭证列表
func (h *handler) ledgerEntries(w http.ResponseWriter, r *http.Request) {
	f, err := h.entryFilter(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	p := httpx.ParsePage(r)
	list, total, err := h.a.Ledger.Entries(r.Context(), f, p)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	pagedWith(w, list, total, p, map[string]any{"from": f.From, "to": f.To})
}

// GET /ledger/entries/{key} —— 凭证详情（key 为凭证 id 或凭证号）
func (h *handler) ledgerEntry(w http.ResponseWriter, r *http.Request) {
	key, err := pathNo(r, "key")
	if err != nil {
		httpx.Fail(w, r, model.NotFound("凭证不存在"))
		return
	}
	d, err := h.a.Ledger.Entry(r.Context(), key)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, d)
}

// GET /ledger/entries/export —— 凭证 CSV（每行一条分录）
func (h *handler) ledgerEntriesExport(w http.ResponseWriter, r *http.Request) {
	f, err := h.entryFilter(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actLedgerExport, "entries", map[string]any{
		"from": f.From.String(), "to": f.To.String(), "biz_type": f.BizType, "biz_no": f.BizNo,
		"merchant_id": f.MerchantID, "account": f.Account, "max_entries": maxLedgerExportEntries,
	})
	c := newCSV(w, exportName("ledger-entries", h.a.Now()), []string{
		"凭证号", "业务日", "业务类型", "业务单号", "商户号", "摘要", "科目代码", "科目名称", "借方", "贷方", "记账时间",
	})
	err = h.a.Ledger.EachEntry(r.Context(), f, maxLedgerExportEntries, func(e *model.JournalEntry, lines []store.JournalLineView) error {
		mid := ""
		if e.MerchantID != 0 {
			mid = idStr(e.MerchantID)
		}
		for _, l := range lines {
			if err := c.row(e.EntryNo, e.Day.String(), model.JournalBizName(e.BizType), e.BizNo, mid, e.Memo,
				l.AccountCode, l.AccountName, l.Debit.String(), l.Credit.String(), csvTime(e.CreatedAt)); err != nil {
				return err
			}
		}
		return nil
	})
	c.flush()
	if err != nil && !errors.Is(err, context.Canceled) {
		h.a.Logger.ErrorContext(r.Context(), "admin: 导出记账凭证中断", "err", err)
	}
}

// GET /ledger/checks —— 对账记录（最新在前），附带最近的日结
func (h *handler) ledgerChecks(w http.ResponseWriter, r *http.Request) {
	p := httpx.ParsePage(r)
	list, total, err := h.a.Ledger.Checks(r.Context(), p)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	rollups, err := h.a.Ledger.Rollups(r.Context(), 7)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	pagedWith(w, list, total, p, map[string]any{"rollups": rollups})
}

// POST /ledger/checks —— 立即对账（同步执行，返回对账结果）
func (h *handler) ledgerReconcile(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Minute)
	defer cancel()
	c, err := h.a.Ledger.Reconcile(ctx, "admin", me(r).Name)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actLedgerReconcile, idStr(c.ID), map[string]any{"ok": c.OK, "problems": ledger.ProblemCount(c)})
	httpx.OK(w, c)
}

// POST /ledger/rollup {from, to} —— 重新日结一段已结束的业务日（必须从已日结到的那天之后连续）
func (h *handler) ledgerRollup(w http.ResponseWriter, r *http.Request) {
	var in struct {
		From model.Date `json:"from"`
		To   model.Date `json:"to"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if in.From.IsZero() || in.To.IsZero() {
		httpx.Fail(w, r, model.BadRequest("请选择日期范围"))
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Minute)
	defer cancel()
	res, err := h.a.Ledger.RollupRange(ctx, in.From, in.To)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actLedgerRollup, "", map[string]any{"from": in.From.String(), "to": in.To.String(), "days": res.Days})
	httpx.OK(w, res)
}
