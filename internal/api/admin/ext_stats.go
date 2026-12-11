package admin

import (
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/stats"
)

// 统计补充：地区、支付用户、代付、投诉（文档见 docs/CONSOLE_API_ADMIN.md 第 4 节「统计补充」）。
//
// 权限：全部要求 dashboard.view；暴露明细标识的统计再要求对应模块的查看权限——
// 支付用户统计（买家账号）要求 order.view，代付统计（收款账号与户名）要求 transfer.view。

const actStatsExport = "stats.export"

// mountStatsExt 注册统计补充路由。
func (h *handler) mountStatsExt(r chi.Router) {
	perm := h.a.Auth.RequireAdmin
	export := h.limit("export", 10, time.Minute)

	r.Group(func(r chi.Router) {
		r.Use(perm(model.PermDashboardView))
		r.Get("/stats/region", h.statsRegion)
		r.With(export).Get("/stats/region/export", h.statsRegionExport)
		r.Get("/stats/complaints", h.statsComplaints)
	})
	r.Group(func(r chi.Router) {
		r.Use(perm(model.PermDashboardView, model.PermOrderView))
		r.Get("/stats/buyers", h.statsBuyers)
		r.With(export).Get("/stats/buyers/export", h.statsBuyersExport)
	})
	r.Group(func(r chi.Router) {
		r.Use(perm(model.PermDashboardView, model.PermTransferView))
		r.Get("/stats/transfers", h.statsTransfers)
		r.With(export).Get("/stats/transfers/export", h.statsTransfersExport)
	})
}

// statsDays 解析 from / to（YYYY-MM-DD）；都没给时取最近 defDays 天（含今天），只给一端时另一端按 defDays 补齐。
func (h *handler) statsDays(r *http.Request, defDays int) (from, to model.Date, err error) {
	if from, err = queryDate(r, "from"); err != nil {
		return
	}
	if to, err = queryDate(r, "to"); err != nil {
		return
	}
	switch {
	case from.IsZero() && to.IsZero():
		to = model.DateOf(h.a.Now())
		from = to.AddDays(-(defDays - 1))
	case from.IsZero():
		from = to.AddDays(-(defDays - 1))
	case to.IsZero():
		to = from.AddDays(defDays - 1)
		if today := model.DateOf(h.a.Now()); today.Before(to) {
			to = today
		}
		if to.Before(from) {
			to = from
		}
	}
	return
}

// ---------------------------------------------------------------- 地区

func (h *handler) regionQuery(r *http.Request) (stats.RegionQuery, error) {
	from, to, err := h.statsDays(r, 7)
	return stats.RegionQuery{From: from, To: to, MerchantID: httpx.QueryInt64(r, "merchant_id", 0)}, err
}

// GET /stats/region?from=&to=&merchant_id=
func (h *handler) statsRegion(w http.ResponseWriter, r *http.Request) {
	q, err := h.regionQuery(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	rep, err := h.a.Stats.Region(r.Context(), q)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, rep)
}

// GET /stats/region/export
func (h *handler) statsRegionExport(w http.ResponseWriter, r *http.Request) {
	q, err := h.regionQuery(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	rep, err := h.a.Stats.Region(r.Context(), q)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actStatsExport, "region", map[string]any{"from": rep.From, "to": rep.To, "merchant_id": q.MerchantID})
	c := newCSV(w, exportName("stats-region", h.a.Now()), []string{
		"省份", "代码", "下单数", "成功笔数", "成功率(%)", "成交金额", "商户实收", "平台利润", "退款笔数", "退款金额", "净成交额", "占比(%)",
	})
	line := func(name, code string, m stats.Metrics, share string) {
		_ = c.row(name, code, strconv.FormatInt(m.OrderCount, 10), strconv.FormatInt(m.PaidCount, 10), m.SuccessRate,
			m.PaidAmount.String(), m.MerchantAmount.String(), m.Profit.String(), strconv.FormatInt(m.RefundCount, 10),
			m.RefundAmount.String(), (m.PaidAmount - m.RefundAmount).String(), share)
	}
	for _, row := range rep.Rows {
		line(row.Name, strconv.Itoa(int(row.Province)), row.Metrics, row.Share)
	}
	line("合计", "", rep.Total, "100.00")
	c.flush()
}

// ---------------------------------------------------------------- 支付用户

func (h *handler) buyerQuery(r *http.Request) (stats.BuyerQuery, error) {
	from, to, err := h.statsDays(r, 7)
	return stats.BuyerQuery{
		From: from, To: to, MerchantID: httpx.QueryInt64(r, "merchant_id", 0),
		Buyer: httpx.QueryString(r, "buyer"), Sort: httpx.QueryString(r, "sort"), Page: httpx.ParsePage(r),
	}, err
}

// GET /stats/buyers?from=&to=&merchant_id=&buyer=&sort=amount|count|last&page=&page_size=
func (h *handler) statsBuyers(w http.ResponseWriter, r *http.Request) {
	q, err := h.buyerQuery(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	items, total, err := h.a.Stats.Buyers(r.Context(), q)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	pagedWith(w, items, total, q.Page, map[string]any{"range": map[string]string{"from": q.From.String(), "to": q.To.String()}})
}

// GET /stats/buyers/export：参数同列表（不分页），最多导出 stats.MaxExportRows 行。
func (h *handler) statsBuyersExport(w http.ResponseWriter, r *http.Request) {
	q, err := h.buyerQuery(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	q.Export = true
	items, _, err := h.a.Stats.Buyers(r.Context(), q)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actStatsExport, "buyers", map[string]any{"from": q.From.String(), "to": q.To.String(), "merchant_id": q.MerchantID})
	c := newCSV(w, exportName("stats-buyers", h.a.Now()), []string{"支付账号", "支付笔数", "支付金额", "商户数", "IP 数", "最近支付时间", "黑名单"})
	for _, it := range items {
		bl := "否"
		if it.Blacklisted {
			bl = "是"
		}
		_ = c.row(it.Buyer, strconv.FormatInt(it.PaidCount, 10), it.PaidAmount.String(), strconv.FormatInt(it.MerchantCount, 10),
			strconv.FormatInt(it.IPCount, 10), csvTime(it.LastPaidAt), bl)
	}
	c.flush()
}

// ---------------------------------------------------------------- 代付

func (h *handler) transferStatQuery(r *http.Request) (stats.TransferQuery, error) {
	from, to, err := h.statsDays(r, 30)
	return stats.TransferQuery{
		From: from, To: to, Dim: httpx.QueryString(r, "dim"),
		MerchantID: httpx.QueryInt64(r, "merchant_id", 0), ChannelID: httpx.QueryInt64(r, "channel_id", 0),
		PayType: httpx.QueryString(r, "pay_type"), Account: httpx.QueryString(r, "account"), Page: httpx.ParsePage(r),
	}, err
}

// GET /stats/transfers?dim=account|channel|merchant&from=&to=&merchant_id=&channel_id=&pay_type=&account=&page=&page_size=
func (h *handler) statsTransfers(w http.ResponseWriter, r *http.Request) {
	q, err := h.transferStatQuery(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	rep, err := h.a.Stats.Transfers(r.Context(), q)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	pagedWith(w, rep.Items, rep.Total, q.Page, map[string]any{
		"dim": rep.Dim, "summary": rep.Summary, "success_rate": rep.SuccessRate,
		"range": map[string]string{"from": rep.From, "to": rep.To},
	})
}

// GET /stats/transfers/export：参数同列表（不分页）。
func (h *handler) statsTransfersExport(w http.ResponseWriter, r *http.Request) {
	q, err := h.transferStatQuery(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	q.Export = true
	rep, err := h.a.Stats.Transfers(r.Context(), q)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actStatsExport, "transfers", map[string]any{"dim": rep.Dim, "from": rep.From, "to": rep.To, "merchant_id": q.MerchantID})
	var head []string
	switch rep.Dim {
	case stats.TransferDimAccount:
		head = []string{"收款方式", "收款账号", "户名"}
	case stats.TransferDimChannel:
		head = []string{"通道 ID", "通道"}
	default:
		head = []string{"商户号", "商户"}
	}
	c := newCSV(w, exportName("stats-transfers-"+rep.Dim, h.a.Now()), append(head,
		"总笔数", "申请金额", "成功笔数", "成功金额", "成功扣款(含手续费)", "成功率(%)", "处理中笔数", "处理中金额", "失败笔数", "失败金额", "商户数", "最近申请时间"))
	for _, it := range rep.Items {
		var lead []string
		switch rep.Dim {
		case stats.TransferDimAccount:
			lead = []string{it.PayType, it.Account, it.Name}
		default:
			lead = []string{idStr(it.Key), it.Label}
		}
		_ = c.row(append(lead,
			strconv.FormatInt(it.Count, 10), it.Amount.String(), strconv.FormatInt(it.SuccessCount, 10), it.SuccessAmount.String(),
			it.SuccessCost.String(), it.SuccessRate, strconv.FormatInt(it.ProcessingCount, 10), it.ProcessingAmount.String(),
			strconv.FormatInt(it.FailedCount, 10), it.FailedAmount.String(), strconv.FormatInt(it.MerchantCount, 10), csvTimePtr(it.LastCreatedAt))...)
	}
	c.flush()
}

// ---------------------------------------------------------------- 投诉

// GET /stats/complaints?from=&to=&merchant_id=&channel_id=
func (h *handler) statsComplaints(w http.ResponseWriter, r *http.Request) {
	from, to, err := h.statsDays(r, 30)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	rep, err := h.a.Stats.Complaints(r.Context(), stats.ComplaintQuery{
		From: from, To: to, MerchantID: httpx.QueryInt64(r, "merchant_id", 0), ChannelID: httpx.QueryInt64(r, "channel_id", 0),
	})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, rep)
}
