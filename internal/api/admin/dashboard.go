package admin

import (
	"net/http"
	"strconv"

	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/stats"
)

const actStatsRecalc = "stats.recalc"

// GET /dashboard
func (h *handler) dashboard(w http.ResponseWriter, r *http.Request) {
	d, err := h.a.Stats.Dashboard(r.Context())
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, d)
}

// GET /dashboard/trend?days=7
func (h *handler) dashboardTrend(w http.ResponseWriter, r *http.Request) {
	t, err := h.a.Stats.Trend(r.Context(), httpx.QueryInt(r, "days", 7))
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, t)
}

// GET /badges
// 侧栏角标：各模块待处理数量。任何已登录管理员可读；没有对应查看权限的项置 0。
func (h *handler) badges(w http.ResponseWriter, r *http.Request) {
	b, err := h.a.Stats.Badges(r.Context())
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	out := *b
	s := me(r)
	if !s.HasPerms(model.PermComplaintView) {
		out.Complaints = 0
	}
	if !s.HasPerms(model.PermMerchantView) {
		out.Merchants, out.Domains = 0, 0
	}
	if !s.HasPerms(model.PermSettleView) {
		out.Settlements = 0
	}
	if !s.HasPerms(model.PermTransferView) {
		out.Transfers = 0
	}
	if !s.HasPerms(model.PermOrderView) {
		out.Refunds = 0
	}
	httpx.OK(w, out)
}

// reportQuery 解析报表查询参数；未给日期时默认最近 7 天。
func (h *handler) reportQuery(r *http.Request) (stats.ReportQuery, error) {
	from, err := queryDate(r, "from")
	if err != nil {
		return stats.ReportQuery{}, err
	}
	to, err := queryDate(r, "to")
	if err != nil {
		return stats.ReportQuery{}, err
	}
	today := model.DateOf(h.a.Now())
	if to.IsZero() {
		to = today
	}
	if from.IsZero() {
		from = to.AddDays(-6)
	}
	return stats.ReportQuery{
		From: from, To: to, Dim: httpx.QueryString(r, "dim"),
		MerchantID: httpx.QueryInt64(r, "merchant_id", 0), ChannelID: httpx.QueryInt64(r, "channel_id", 0),
		PayTypeID: httpx.QueryInt(r, "pay_type_id", 0), Limit: httpx.QueryInt(r, "limit", 0),
	}, nil
}

// GET /stats/report?dim=day|merchant|channel|pay_type&from=&to=&merchant_id=&channel_id=&pay_type_id=
func (h *handler) statsReport(w http.ResponseWriter, r *http.Request) {
	q, err := h.reportQuery(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	rep, err := h.a.Stats.Report(r.Context(), q)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, rep)
}

// GET /stats/overview
func (h *handler) statsOverview(w http.ResponseWriter, r *http.Request) {
	q, err := h.reportQuery(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	ov, err := h.a.Stats.Overview(r.Context(), q)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, ov)
}

// GET /stats/trend?from=&to=&merchant_id=&channel_id=
// 任意时间段的趋势（合计 + 按支付方式分系列），用于交易统计页的图表。
func (h *handler) statsTrend(w http.ResponseWriter, r *http.Request) {
	q, err := h.reportQuery(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	t, err := h.a.Stats.TrendRange(r.Context(), q.Filter())
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, t)
}

// GET /stats/report/export
func (h *handler) statsExport(w http.ResponseWriter, r *http.Request) {
	q, err := h.reportQuery(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	rep, err := h.a.Stats.Report(r.Context(), q)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	first := map[string]string{stats.DimDay: "日期", stats.DimMerchant: "商户", stats.DimChannel: "通道", stats.DimPayType: "支付方式"}[rep.Dim]
	c := newCSV(w, exportName("stats-"+rep.Dim, h.a.Now()), []string{
		first, "ID", "下单数", "成功笔数", "成功率(%)", "成交金额", "商户实收", "平台利润", "退款笔数", "退款金额", "净成交额", "占比(%)",
	})
	line := func(label, id string, m stats.Metrics, net, share string) {
		_ = c.row(label, id, strconv.FormatInt(m.OrderCount, 10), strconv.FormatInt(m.PaidCount, 10), m.SuccessRate,
			m.PaidAmount.String(), m.MerchantAmount.String(), m.Profit.String(),
			strconv.FormatInt(m.RefundCount, 10), m.RefundAmount.String(), net, share)
	}
	for _, row := range rep.Rows {
		id := ""
		if row.ID != 0 {
			id = idStr(row.ID)
		}
		line(row.Label, id, row.Metrics, row.NetAmount, row.Share)
	}
	line("合计", "", rep.Total, (rep.Total.PaidAmount - rep.Total.RefundAmount).String(), "100.00")
	c.flush()
}

// POST /stats/recalc {day}
// 用订单 / 退款事实重算某天的统计（聚合出现偏差时的修复手段）。
func (h *handler) statsRecalc(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Day model.Date `json:"day"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	rows, err := h.a.Stats.Recalc(r.Context(), in.Day)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actStatsRecalc, in.Day.String(), map[string]any{"rows": rows})
	httpx.OK(w, map[string]any{"day": in.Day, "rows": rows})
}
