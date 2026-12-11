package merchant

import (
	"encoding/csv"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/stats"
)

// 交易统计：每日交易统计与地区数据统计（docs/CONSOLE_API_MERCHANT.md 第 16 节）。
// 只读聚合表（stats_daily / stats_region_daily），数据范围固定为当前商户；不输出平台利润。

// mountStats 注册商户统计路由（在需要登录的分组内调用）。
func (h *handler) mountStats(r chi.Router) {
	r.Get("/stats/daily", h.statsDaily)
	r.With(h.limit("export", 6, time.Minute)).Get("/stats/daily/export", h.statsDailyExport)
	r.Get("/stats/region", h.statsRegion)
}

// merchantMetrics 是商户可见的统计指标（不含平台利润）。
type merchantMetrics struct {
	OrderCount     int64        `json:"order_count"`     // 创建订单数
	PaidCount      int64        `json:"paid_count"`      // 支付成功笔数
	SuccessRate    string       `json:"success_rate"`    // 成功率（百分比字符串）
	PaidAmount     money.Amount `json:"paid_amount"`     // 成交金额（买家实付）
	MerchantAmount money.Amount `json:"merchant_amount"` // 商户实收
	RefundCount    int64        `json:"refund_count"`    //
	RefundAmount   money.Amount `json:"refund_amount"`   //
	NetAmount      money.Amount `json:"net_amount"`      // 成交金额 − 退款金额
}

func toMerchantMetrics(m stats.Metrics) merchantMetrics {
	return merchantMetrics{
		OrderCount: m.OrderCount, PaidCount: m.PaidCount, SuccessRate: m.SuccessRate, PaidAmount: m.PaidAmount,
		MerchantAmount: m.MerchantAmount, RefundCount: m.RefundCount, RefundAmount: m.RefundAmount, NetAmount: m.PaidAmount - m.RefundAmount,
	}
}

// statsMaxDays 是商户统计的最大跨度（天）。
const statsMaxDays = 366

// statsRange 解析 from / to（YYYY-MM-DD，默认最近 30 天）并校验跨度。
func (h *handler) statsRange(r *http.Request) (from, to model.Date, err error) {
	parse := func(key string) (model.Date, error) {
		s := httpx.QueryString(r, key)
		if s == "" {
			return model.Date{}, nil
		}
		d, err := model.ParseDate(s)
		if err != nil {
			return model.Date{}, model.BadRequest("日期参数 %s 应为 YYYY-MM-DD", key)
		}
		return d, nil
	}
	if from, err = parse("from"); err != nil {
		return
	}
	if to, err = parse("to"); err != nil {
		return
	}
	today := model.DateOf(h.a.Now())
	if to.IsZero() {
		to = today
	}
	if from.IsZero() {
		from = to.AddDays(-29)
	}
	if to.Before(from) {
		return from, to, model.BadRequest("结束日期不能早于开始日期")
	}
	if from.AddDays(statsMaxDays - 1).Before(to) {
		return from, to, model.BadRequest("统计范围不能超过 %d 天", statsMaxDays)
	}
	return from, to, nil
}

type dailyRow struct {
	Day string `json:"day"`
	merchantMetrics
}

// daily 返回当前商户 [from, to] 每天的统计（缺数据的日期补 0，日期升序）与合计。
func (h *handler) daily(r *http.Request) (from, to model.Date, rows []dailyRow, total merchantMetrics, err error) {
	if from, to, err = h.statsRange(r); err != nil {
		return
	}
	rep, err := h.a.Stats.Report(r.Context(), stats.ReportQuery{From: from, To: to, Dim: stats.DimDay, MerchantID: current(r).ID})
	if err != nil {
		return
	}
	rows = make([]dailyRow, 0, len(rep.Rows))
	for _, row := range rep.Rows {
		rows = append(rows, dailyRow{Day: row.Key, merchantMetrics: toMerchantMetrics(row.Metrics)})
	}
	return from, to, rows, toMerchantMetrics(rep.Total), nil
}

// statsDaily GET /stats/daily?from=&to=：每日交易统计。
func (h *handler) statsDaily(w http.ResponseWriter, r *http.Request) {
	from, to, rows, total, err := h.daily(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{"from": from.String(), "to": to.String(), "total": total, "items": rows})
}

// statsDailyExport GET /stats/daily/export?from=&to=：导出每日交易统计（CSV，末行为合计）。
func (h *handler) statsDailyExport(w http.ResponseWriter, r *http.Request) {
	from, to, rows, total, err := h.daily(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	hd := w.Header()
	hd.Set("Content-Type", "text/csv; charset=utf-8")
	hd.Set("Content-Disposition", `attachment; filename="stats-daily-`+from.String()+`-`+to.String()+`.csv"`)
	hd.Set("Cache-Control", "no-store")
	hd.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte{0xEF, 0xBB, 0xBF})
	cw := csv.NewWriter(w)
	_ = cw.Write([]string{"日期", "下单数", "成功笔数", "成功率(%)", "成交金额", "商户实收", "退款笔数", "退款金额", "净成交额"})
	line := func(label string, m merchantMetrics) {
		_ = cw.Write([]string{label, strconv.FormatInt(m.OrderCount, 10), strconv.FormatInt(m.PaidCount, 10), m.SuccessRate,
			m.PaidAmount.String(), m.MerchantAmount.String(), strconv.FormatInt(m.RefundCount, 10), m.RefundAmount.String(), m.NetAmount.String()})
	}
	for _, row := range rows {
		line(row.Day, row.merchantMetrics)
	}
	line("合计", total)
	cw.Flush()
	h.a.Auth.Audit(r, "merchant.stats.export", "daily", map[string]any{"from": from.String(), "to": to.String()})
}

// statsRegion GET /stats/region?from=&to=：地区数据统计（买家 IP 归属地，按成交额降序，只列出有数据的省份）。
func (h *handler) statsRegion(w http.ResponseWriter, r *http.Request) {
	from, to, err := h.statsRange(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	rep, err := h.a.Stats.Region(r.Context(), stats.RegionQuery{From: from, To: to, MerchantID: current(r).ID})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	type regionRow struct {
		Province int16  `json:"province"`
		Name     string `json:"name"`
		Share    string `json:"share"`
		merchantMetrics
	}
	items := make([]regionRow, 0, len(rep.Rows))
	for _, row := range rep.Rows {
		items = append(items, regionRow{Province: row.Province, Name: row.Name, Share: row.Share, merchantMetrics: toMerchantMetrics(row.Metrics)})
	}
	httpx.OK(w, map[string]any{"from": rep.From, "to": rep.To, "total": toMerchantMetrics(rep.Total), "items": items})
}
