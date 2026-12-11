package stats

import (
	"context"
	"strconv"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/store"
)

// 报表维度。
const (
	DimDay      = "day"
	DimMerchant = "merchant"
	DimChannel  = "channel"
	DimPayType  = "pay_type"
)

// ReportQuery 是报表查询条件。From / To 为闭区间业务日，必须给出。
type ReportQuery struct {
	From       model.Date
	To         model.Date
	Dim        string // DimXxx，默认按天
	MerchantID int64
	ChannelID  int64
	PayTypeID  int
	Limit      int // 非按天维度时的最大行数（按成交额降序），<=0 取 MaxReportRows
}

// MaxReportRows 是分组报表返回的最大行数。
const MaxReportRows = 1000

// ReportRow 是报表的一行。
type ReportRow struct {
	Key   string `json:"key"`   // 按天为日期，其余为维度 ID 的文本
	ID    int64  `json:"id"`    // 维度 ID（按天时为 0）
	Name  string `json:"name"`  // 支付方式调用值 / 通道插件名
	Label string `json:"label"` // 展示名（按天时为日期）
	Share string `json:"share"` // 成交额占合计的百分比
	Metrics
	NetAmount string `json:"net_amount"` // 成交额 - 退款额（元）
}

// Report 是报表结果。
type Report struct {
	Dim   string      `json:"dim"`
	From  string      `json:"from"`
	To    string      `json:"to"`
	Total Metrics     `json:"total"`
	Rows  []ReportRow `json:"rows"`
}

// Filter 把查询条件转成聚合表的过滤条件。
func (q *ReportQuery) Filter() store.StatsFilter {
	return store.StatsFilter{From: q.From, To: q.To, MerchantID: q.MerchantID, ChannelID: q.ChannelID, PayTypeID: q.PayTypeID}
}

// Report 按天 / 商户 / 通道 / 支付方式汇总交易。按天时缺数据的日期补 0 并按日期升序；其余维度按成交额降序。
// 范围包含今天时会先把今天的下单数回填到聚合表（一分钟内最多一次），保证成功率的分母是新的。
func (s *Service) Report(ctx context.Context, q ReportQuery) (*Report, error) {
	if q.From.IsZero() || q.To.IsZero() {
		return nil, model.BadRequest("请选择统计的起止日期")
	}
	if q.To.Before(q.From) {
		return nil, model.BadRequest("结束日期不能早于开始日期")
	}
	if q.Dim == "" {
		q.Dim = DimDay
	}
	today := s.today()
	if !today.Before(q.From) && !q.To.Before(today) {
		s.freshenToday(ctx, today)
	}
	f := q.Filter()
	total, err := store.StatsTotals(ctx, s.d.Pool, f)
	if err != nil {
		return nil, err
	}
	rep := &Report{Dim: q.Dim, From: q.From.String(), To: q.To.String(), Total: metricsOf(*total), Rows: []ReportRow{}}

	row := func(m Metrics) ReportRow {
		return ReportRow{Metrics: m, Share: ratePercent(int64(m.PaidAmount), int64(total.PaidAmount)), NetAmount: (m.PaidAmount - m.RefundAmount).String()}
	}
	switch q.Dim {
	case DimDay:
		days, err := listDays(q.From, q.To)
		if err != nil {
			return nil, err
		}
		got, err := store.StatsByDay(ctx, s.d.Pool, f)
		if err != nil {
			return nil, err
		}
		byDay := make(map[string]store.StatsSums, len(got))
		for _, g := range got {
			byDay[g.Day.String()] = g.StatsSums
		}
		for _, d := range days {
			r := row(metricsOf(byDay[d]))
			r.Key, r.Label = d, d
			rep.Rows = append(rep.Rows, r)
		}
	case DimMerchant, DimChannel, DimPayType:
		dim := map[string]string{DimMerchant: store.StatsDimMerchant, DimChannel: store.StatsDimChannel, DimPayType: store.StatsDimPayType}[q.Dim]
		limit := q.Limit
		if limit <= 0 || limit > MaxReportRows {
			limit = MaxReportRows
		}
		items, err := s.Breakdown(ctx, f, dim, limit)
		if err != nil {
			return nil, err
		}
		for _, it := range items {
			r := row(it.Metrics)
			r.ID, r.Key, r.Name, r.Label = it.ID, strconv.FormatInt(it.ID, 10), it.Name, it.Label
			rep.Rows = append(rep.Rows, r)
		}
	default:
		return nil, model.BadRequest("不支持的统计维度")
	}
	return rep, nil
}

// Overview 是某个时间段的指标及其与上一个等长时间段的对比。
type Overview struct {
	From         string  `json:"from"`
	To           string  `json:"to"`
	PrevFrom     string  `json:"prev_from"`
	PrevTo       string  `json:"prev_to"`
	Current      Metrics `json:"current"`
	Previous     Metrics `json:"previous"`
	AmountChange string  `json:"amount_change"` // 成交额环比，如 "+8.20"；上期为 0 时为空
	CountChange  string  `json:"count_change"`  // 成功笔数环比
	ProfitChange string  `json:"profit_change"` // 利润环比
	RateChange   string  `json:"rate_change"`   // 成功率变化（百分点）
}

// Overview 返回 [from, to] 的指标以及与紧邻的上一个等长时间段的对比；可按商户 / 通道 / 支付方式过滤。
func (s *Service) Overview(ctx context.Context, q ReportQuery) (*Overview, error) {
	days, err := listDays(q.From, q.To)
	if err != nil {
		return nil, err
	}
	prevTo := q.From.AddDays(-1)
	prevFrom := prevTo.AddDays(-(len(days) - 1))
	f := q.Filter()
	cur, err := store.StatsTotals(ctx, s.d.Pool, f)
	if err != nil {
		return nil, err
	}
	f.From, f.To = prevFrom, prevTo
	prev, err := store.StatsTotals(ctx, s.d.Pool, f)
	if err != nil {
		return nil, err
	}
	o := &Overview{
		From: q.From.String(), To: q.To.String(), PrevFrom: prevFrom.String(), PrevTo: prevTo.String(),
		Current: metricsOf(*cur), Previous: metricsOf(*prev),
	}
	o.AmountChange = ChangePercent(int64(o.Current.PaidAmount), int64(o.Previous.PaidAmount))
	o.CountChange = ChangePercent(o.Current.PaidCount, o.Previous.PaidCount)
	o.ProfitChange = ChangePercent(int64(o.Current.Profit), int64(o.Previous.Profit))
	o.RateChange = pointDiff(o.Current, o.Previous)
	return o, nil
}
