package stats

import (
	"context"
	"strconv"

	"github.com/nodeloc/goepay/internal/geoip"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/store"
)

// 本文件是统计的补充维度：地区、支付用户、代付、投诉。
//
//   - 地区统计读聚合表 stats_region_daily（与 stats_daily 同步增量更新），跨度上限同按日报表（MaxTrendDays）；
//   - 支付用户、代付、投诉直接聚合明细表，查询都带时间范围并命中索引，跨度分别不超过 MaxBuyerDays / MaxDetailDays。

// 各类统计允许的最大跨度（天，含首尾）。
const (
	MaxBuyerDays  = 31  // 支付用户统计：聚合订单明细
	MaxDetailDays = 366 // 代付、投诉统计：聚合代付单 / 投诉单明细（数据量远小于订单）
)

// checkSpan 校验闭区间 [from, to] 的合法性与跨度。
func checkSpan(from, to model.Date, maxDays int) error {
	if from.IsZero() || to.IsZero() {
		return model.BadRequest("请选择统计的起止日期")
	}
	if to.Before(from) {
		return model.BadRequest("结束日期不能早于开始日期")
	}
	if from.AddDays(maxDays - 1).Before(to) {
		return model.BadRequest("统计范围不能超过 %d 天", maxDays)
	}
	return nil
}

// daysRange 把闭区间业务日转成半开的时间范围。
func daysRange(from, to model.Date) store.TimeRange {
	return store.TimeRange{From: from.Time(), To: to.AddDays(1).Time()}
}

// ---------------------------------------------------------------- 地区

// RegionQuery 是地区统计的条件。MerchantID 为 0 表示全部商户。
type RegionQuery struct {
	From       model.Date
	To         model.Date
	MerchantID int64
}

// RegionRow 是一个省份（或「未知」）的统计。
type RegionRow struct {
	Province int16  `json:"province"` // GB/T 2260 两位代码，0 = 未知
	Name     string `json:"name"`     // 简称，如「广东」「未知」
	Share    string `json:"share"`    // 成交额占合计的百分比
	Metrics
	NetAmount money.Amount `json:"net_amount"` // 成交额 − 退款额
}

// RegionReport 是地区统计结果：只列出有数据的省份，按成交额降序。
type RegionReport struct {
	From  string      `json:"from"`
	To    string      `json:"to"`
	Total Metrics     `json:"total"`
	Rows  []RegionRow `json:"rows"`
}

// Region 按省份汇总交易（买家 IP 归属地，见 internal/geoip）。范围包含今天时会先回填今天的下单数（一分钟内最多一次）。
func (s *Service) Region(ctx context.Context, q RegionQuery) (*RegionReport, error) {
	if err := checkSpan(q.From, q.To, MaxTrendDays); err != nil {
		return nil, err
	}
	if today := s.today(); !today.Before(q.From) && !q.To.Before(today) {
		s.freshenToday(ctx, today)
	}
	groups, err := store.StatsRegionByProvince(ctx, s.d.Pool, store.StatsRegionFilter{From: q.From, To: q.To, MerchantID: q.MerchantID})
	if err != nil {
		return nil, err
	}
	// 校准后可能留下全为 0 的行（该省份当天的数据被更正掉了），不输出
	kept := groups[:0]
	for _, g := range groups {
		if g.OrderCount != 0 || g.PaidCount != 0 || g.RefundCount != 0 {
			kept = append(kept, g)
		}
	}
	groups = kept
	var sum store.StatsSums
	for _, g := range groups {
		sum.OrderCount += g.OrderCount
		sum.PaidCount += g.PaidCount
		sum.PaidAmount += g.PaidAmount
		sum.MerchantAmount += g.MerchantAmount
		sum.Profit += g.Profit
		sum.RefundCount += g.RefundCount
		sum.RefundAmount += g.RefundAmount
	}
	rep := &RegionReport{From: q.From.String(), To: q.To.String(), Total: metricsOf(sum), Rows: make([]RegionRow, 0, len(groups))}
	for _, g := range groups {
		rep.Rows = append(rep.Rows, RegionRow{
			Province: g.Province, Name: geoip.ProvinceName(g.Province), Metrics: metricsOf(g.StatsSums),
			Share: ratePercent(int64(g.PaidAmount), int64(sum.PaidAmount)), NetAmount: g.PaidAmount - g.RefundAmount,
		})
	}
	return rep, nil
}

// ---------------------------------------------------------------- 支付用户

// BuyerQuery 是支付用户统计的条件。
type BuyerQuery struct {
	From       model.Date
	To         model.Date
	MerchantID int64
	Buyer      string
	Sort       string // amount（默认）/ count / last
	Page       store.Page
	Export     bool // 导出：忽略分页，从头返回至多 MaxExportRows 行
}

// MaxExportRows 是分组统计导出的最大行数。
const MaxExportRows = 20000

// limitOffset 把分页参数换成 LIMIT / OFFSET；导出时从头取至多 MaxExportRows 行。
func limitOffset(p store.Page, export bool) (int, int) {
	if export {
		return MaxExportRows, 0
	}
	p = p.Normalize()
	return p.Size, (p.Page - 1) * p.Size
}

// Buyers 按支付账号汇总区间内的已支付订单（笔数、金额、涉及商户数、IP 数、最近支付时间、是否已拉黑），分页。
// 直接聚合订单明细，跨度不超过 MaxBuyerDays。
func (s *Service) Buyers(ctx context.Context, q BuyerQuery) ([]store.BuyerStat, int64, error) {
	if err := checkSpan(q.From, q.To, MaxBuyerDays); err != nil {
		return nil, 0, err
	}
	if len(q.Buyer) > 128 {
		return nil, 0, model.BadRequest("支付账号过长")
	}
	limit, offset := limitOffset(q.Page, q.Export)
	return store.BuyerStats(ctx, s.d.Pool, store.BuyerStatFilter{
		Paid: daysRange(q.From, q.To), MerchantID: q.MerchantID, Buyer: q.Buyer, Sort: q.Sort,
	}, limit, offset, s.d.Now())
}

// ---------------------------------------------------------------- 代付

// 代付统计维度（与 store.TransferDimXxx 相同）。
const (
	TransferDimAccount  = store.TransferDimAccount
	TransferDimChannel  = store.TransferDimChannel
	TransferDimMerchant = store.TransferDimMerchant
)

// TransferQuery 是代付统计的条件。
type TransferQuery struct {
	From       model.Date
	To         model.Date
	Dim        string // account（默认）/ channel / merchant
	MerchantID int64
	ChannelID  int64
	PayType    string
	Account    string
	Page       store.Page
	Export     bool // 导出：忽略分页，从头返回至多 MaxExportRows 行
}

// TransferItem 是代付统计的一行。
type TransferItem struct {
	store.TransferStatRow
	Label       string `json:"label"`        // 通道名 / 商户展示名；按账号分组时为户名
	SuccessRate string `json:"success_rate"` // 成功笔数 ÷ 总笔数（百分比字符串）
}

// TransferReport 是代付统计结果。
type TransferReport struct {
	Dim         string             `json:"dim"`
	From        string             `json:"from"`
	To          string             `json:"to"`
	Summary     store.TransferSums `json:"summary"`
	SuccessRate string             `json:"success_rate"`
	Items       []TransferItem     `json:"items"`
	Total       int64              `json:"total"` // 分组总数（分页用）
}

// Transfers 按收款账号 / 通道 / 商户汇总代付（按申请时间），按成功金额降序分页。跨度不超过 MaxDetailDays。
func (s *Service) Transfers(ctx context.Context, q TransferQuery) (*TransferReport, error) {
	if err := checkSpan(q.From, q.To, MaxDetailDays); err != nil {
		return nil, err
	}
	if q.Dim == "" {
		q.Dim = TransferDimAccount
	}
	if q.Dim != TransferDimAccount && q.Dim != TransferDimChannel && q.Dim != TransferDimMerchant {
		return nil, model.BadRequest("不支持的统计维度")
	}
	if len(q.Account) > 128 || len(q.PayType) > 16 {
		return nil, model.BadRequest("筛选条件过长")
	}
	f := store.TransferStatFilter{Created: daysRange(q.From, q.To), MerchantID: q.MerchantID, ChannelID: q.ChannelID, PayType: q.PayType, Account: q.Account}
	sum, err := store.TransferStatsTotal(ctx, s.d.Pool, f)
	if err != nil {
		return nil, err
	}
	limit, offset := limitOffset(q.Page, q.Export)
	rows, total, err := store.TransferStats(ctx, s.d.Pool, f, q.Dim, limit, offset)
	if err != nil {
		return nil, err
	}
	var mids []int64
	if q.Dim == TransferDimMerchant {
		for _, r := range rows {
			if r.Key != 0 {
				mids = append(mids, r.Key)
			}
		}
	}
	n, err := s.loadNames(ctx, mids)
	if err != nil {
		return nil, err
	}
	rep := &TransferReport{
		Dim: q.Dim, From: q.From.String(), To: q.To.String(), Summary: *sum, Total: total,
		SuccessRate: ratePercent(sum.SuccessCount, sum.Count), Items: make([]TransferItem, 0, len(rows)),
	}
	for _, r := range rows {
		it := TransferItem{TransferStatRow: r, SuccessRate: ratePercent(r.SuccessCount, r.Count)}
		switch q.Dim {
		case TransferDimChannel:
			it.Label = n.channel(r.Key)
		case TransferDimMerchant:
			if r.Key == 0 {
				it.Label = "平台发起"
			} else {
				it.Label = n.merchant(r.Key)
			}
		default:
			it.Label = r.Name
		}
		rep.Items = append(rep.Items, it)
	}
	return rep, nil
}

// ---------------------------------------------------------------- 投诉

// ComplaintQuery 是投诉统计的条件。
type ComplaintQuery struct {
	From       model.Date
	To         model.Date
	MerchantID int64
	ChannelID  int64
}

// ComplaintItem 是投诉统计按维度拆分的一行。
type ComplaintItem struct {
	ID    int64  `json:"id"`    // 通道 / 商户 ID；按类型时为 0
	Key   string `json:"key"`   // 日期 / ID 文本 / 类型原值
	Label string `json:"label"` // 展示名
	Share string `json:"share"` // 数量占合计的百分比
	store.ComplaintSums
}

// ComplaintReport 是投诉统计结果。
type ComplaintReport struct {
	From      string              `json:"from"`
	To        string              `json:"to"`
	Total     store.ComplaintSums `json:"total"`
	Days      []ComplaintItem     `json:"days"`      // 每天（缺数据的日期补 0，升序）
	Channels  []ComplaintItem     `json:"channels"`  // 各通道（数量降序）
	Merchants []ComplaintItem     `json:"merchants"` // 投诉最多的商户（前 MaxComplaintMerchants 名）
	Kinds     []ComplaintItem     `json:"kinds"`     // 各投诉类型（数量降序）
}

// MaxComplaintMerchants 是投诉统计里商户排行的最大行数。
const MaxComplaintMerchants = 20

// Complaints 按投诉时间汇总投诉的数量与金额：合计、每日、各通道、商户排行、各类型。跨度不超过 MaxDetailDays。
func (s *Service) Complaints(ctx context.Context, q ComplaintQuery) (*ComplaintReport, error) {
	if err := checkSpan(q.From, q.To, MaxDetailDays); err != nil {
		return nil, err
	}
	f := store.ComplaintStatFilter{Created: daysRange(q.From, q.To), MerchantID: q.MerchantID, ChannelID: q.ChannelID}
	pool := s.d.Pool
	total, err := store.ComplaintStatsTotal(ctx, pool, f)
	if err != nil {
		return nil, err
	}
	get := func(dim string, limit int) ([]store.ComplaintStatGroup, error) {
		return store.ComplaintStats(ctx, pool, f, dim, limit)
	}
	days, err := get(store.ComplaintDimDay, 0)
	if err != nil {
		return nil, err
	}
	chans, err := get(store.ComplaintDimChannel, 0)
	if err != nil {
		return nil, err
	}
	mers, err := get(store.ComplaintDimMerchant, MaxComplaintMerchants)
	if err != nil {
		return nil, err
	}
	kinds, err := get(store.ComplaintDimKind, 0)
	if err != nil {
		return nil, err
	}
	mids := make([]int64, 0, len(mers))
	for _, m := range mers {
		if m.Key != 0 {
			mids = append(mids, m.Key)
		}
	}
	n, err := s.loadNames(ctx, mids)
	if err != nil {
		return nil, err
	}
	share := func(c int64) string { return ratePercent(c, total.Count) }
	rep := &ComplaintReport{From: q.From.String(), To: q.To.String(), Total: *total,
		Days: []ComplaintItem{}, Channels: []ComplaintItem{}, Merchants: []ComplaintItem{}, Kinds: []ComplaintItem{}}

	byDay := make(map[string]store.ComplaintSums, len(days))
	for _, d := range days {
		byDay[d.Day.String()] = d.ComplaintSums
	}
	for d := q.From; !q.To.Before(d); d = d.AddDays(1) {
		k := d.String()
		rep.Days = append(rep.Days, ComplaintItem{Key: k, Label: k, Share: share(byDay[k].Count), ComplaintSums: byDay[k]})
	}
	for _, c := range chans {
		rep.Channels = append(rep.Channels, ComplaintItem{ID: c.Key, Key: strconv.FormatInt(c.Key, 10), Label: n.channel(c.Key), Share: share(c.Count), ComplaintSums: c.ComplaintSums})
	}
	for _, m := range mers {
		label := "未关联商户"
		if m.Key != 0 {
			label = n.merchant(m.Key)
		}
		rep.Merchants = append(rep.Merchants, ComplaintItem{ID: m.Key, Key: strconv.FormatInt(m.Key, 10), Label: label, Share: share(m.Count), ComplaintSums: m.ComplaintSums})
	}
	for _, k := range kinds {
		label := k.Kind
		if label == "" {
			label = "未分类"
		}
		rep.Kinds = append(rep.Kinds, ComplaintItem{Key: k.Kind, Label: label, Share: share(k.Count), ComplaintSums: k.ComplaintSums})
	}
	return rep, nil
}
