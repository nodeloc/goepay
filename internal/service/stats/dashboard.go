package stats

import (
	"context"
	"strconv"
	"time"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/store"
)

// DayMetrics 是某一天的指标。
type DayMetrics struct {
	Day string `json:"day"` // 2006-01-02
	Metrics
}

// TrendSeries 是趋势图中一个支付方式的系列，各切片与 Trend.Days 等长。
type TrendSeries struct {
	PayTypeID  int64          `json:"pay_type_id"`
	Name       string         `json:"name"`      // 调用值，如 alipay
	ShowName   string         `json:"show_name"` // 展示名，如 支付宝
	PaidAmount []money.Amount `json:"paid_amount"`
	PaidCount  []int64        `json:"paid_count"`
	Profit     []money.Amount `json:"profit"`
}

// Trend 是按日的交易趋势：合计 + 按支付方式分系列。缺数据的日期补 0。
type Trend struct {
	Days   []string      `json:"days"`
	Total  []DayMetrics  `json:"total"`
	Series []TrendSeries `json:"series"`
}

// MaxTrendDays 是趋势 / 按日报表允许的最大天数。
const MaxTrendDays = 366

func clampDays(days int) int {
	if days < 1 {
		return 7
	}
	if days > MaxTrendDays {
		return MaxTrendDays
	}
	return days
}

// Trend 返回最近 days 天（含今天）的全站趋势，结果缓存 30 秒。
func (s *Service) Trend(ctx context.Context, days int) (*Trend, error) {
	days = clampDays(days)
	to := s.today()
	from := to.AddDays(-(days - 1))
	return cached(ctx, s, "trend:"+from.String()+":"+to.String(), func() (*Trend, error) {
		return s.TrendRange(ctx, store.StatsFilter{From: from, To: to})
	})
}

// TrendRange 返回 [f.From, f.To] 内的趋势（不缓存）；可按商户 / 通道过滤。From、To 必须给出且跨度不超过 MaxTrendDays。
func (s *Service) TrendRange(ctx context.Context, f store.StatsFilter) (*Trend, error) {
	days, err := listDays(f.From, f.To)
	if err != nil {
		return nil, err
	}
	idx := make(map[string]int, len(days))
	t := &Trend{Days: days, Total: make([]DayMetrics, len(days)), Series: []TrendSeries{}}
	for i, d := range days {
		idx[d] = i
		t.Total[i] = DayMetrics{Day: d}
	}
	rows, err := store.StatsByDayAndDim(ctx, s.d.Pool, f, store.StatsDimPayType)
	if err != nil {
		return nil, err
	}
	n, err := s.loadNames(ctx, nil)
	if err != nil {
		return nil, err
	}
	pos := map[int64]int{}
	for _, r := range rows {
		i, ok := idx[r.Day.String()]
		if !ok {
			continue
		}
		tm := &t.Total[i].Metrics
		tm.OrderCount += r.OrderCount
		tm.PaidCount += r.PaidCount
		tm.PaidAmount += r.PaidAmount
		tm.MerchantAmount += r.MerchantAmount
		tm.Profit += r.Profit
		tm.RefundCount += r.RefundCount
		tm.RefundAmount += r.RefundAmount
		if r.PaidCount == 0 && r.PaidAmount == 0 {
			continue // 只有下单没有成交的支付方式不单独成系列
		}
		p, ok := pos[r.Key]
		if !ok {
			name, show := n.payType(r.Key)
			t.Series = append(t.Series, TrendSeries{
				PayTypeID: r.Key, Name: name, ShowName: show,
				PaidAmount: make([]money.Amount, len(days)), PaidCount: make([]int64, len(days)), Profit: make([]money.Amount, len(days)),
			})
			p = len(t.Series) - 1
			pos[r.Key] = p
		}
		t.Series[p].PaidAmount[i] += r.PaidAmount
		t.Series[p].PaidCount[i] += r.PaidCount
		t.Series[p].Profit[i] += r.Profit
	}
	for i := range t.Total {
		t.Total[i].finish()
	}
	return t, nil
}

// listDays 返回 [from, to] 内的全部日期文本。
func listDays(from, to model.Date) ([]string, error) {
	if from.IsZero() || to.IsZero() {
		return nil, model.BadRequest("请选择统计的起止日期")
	}
	if to.Before(from) {
		return nil, model.BadRequest("结束日期不能早于开始日期")
	}
	var out []string
	for d := from; !to.Before(d); d = d.AddDays(1) {
		if len(out) >= MaxTrendDays {
			return nil, model.BadRequest("统计范围不能超过 %d 天", MaxTrendDays)
		}
		out = append(out, d.String())
	}
	return out, nil
}

// ShareItem 是按某个维度（支付方式 / 通道 / 商户）拆分的一项。
type ShareItem struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`  // 支付方式调用值 / 通道插件名；商户为空
	Label string `json:"label"` // 展示名
	Share string `json:"share"` // 成交额占比（百分比字符串）
	Metrics
}

// Breakdown 按维度（store.StatsDimPayType / StatsDimChannel / StatsDimMerchant）拆分统计，按成交额降序取前 limit 项（<=0 不限）。
func (s *Service) Breakdown(ctx context.Context, f store.StatsFilter, dim string, limit int) ([]ShareItem, error) {
	if today := s.today(); (f.From.IsZero() || !today.Before(f.From)) && (f.To.IsZero() || !f.To.Before(today)) {
		s.freshenToday(ctx, today) // 范围含今天：先回填今天的下单数（一分钟内最多一次）
	}
	groups, err := store.StatsGroupBy(ctx, s.d.Pool, f, dim, limit)
	if err != nil {
		return nil, err
	}
	var mids []int64
	if dim == store.StatsDimMerchant {
		for _, g := range groups {
			mids = append(mids, g.Key)
		}
	}
	n, err := s.loadNames(ctx, mids)
	if err != nil {
		return nil, err
	}
	total, err := store.StatsTotals(ctx, s.d.Pool, f)
	if err != nil {
		return nil, err
	}
	out := make([]ShareItem, 0, len(groups))
	for _, g := range groups {
		it := ShareItem{ID: g.Key, Metrics: metricsOf(g.StatsSums), Share: ratePercent(int64(g.PaidAmount), int64(total.PaidAmount))}
		switch dim {
		case store.StatsDimPayType:
			it.Name, it.Label = n.payType(g.Key)
		case store.StatsDimChannel:
			it.Label = n.channel(g.Key)
			if c, ok := n.channels[g.Key]; ok {
				it.Name = c.Plugin
			}
		default:
			it.Label = n.merchant(g.Key)
		}
		out = append(out, it)
	}
	return out, nil
}

// RecentOrder 是仪表盘「最近订单」的一行。
type RecentOrder struct {
	TradeNo      string       `json:"trade_no"`
	OutTradeNo   string       `json:"out_trade_no"`
	MerchantID   int64        `json:"merchant_id"`
	MerchantName string       `json:"merchant_name"`
	Name         string       `json:"name"`
	Amount       money.Amount `json:"amount"`
	PayAmount    money.Amount `json:"pay_amount"`
	PayTypeID    int          `json:"pay_type_id"`
	PayTypeName  string       `json:"pay_type_name"`
	PayTypeShow  string       `json:"pay_type_show_name"`
	ChannelID    int64        `json:"channel_id"`
	Status       int16        `json:"status"`
	Closed       bool         `json:"closed"`
	CreatedAt    time.Time    `json:"created_at"`
	PaidAt       *time.Time   `json:"paid_at"`
}

// Dashboard 是后台仪表盘的全部数据。
type Dashboard struct {
	Today        Metrics              `json:"today"`
	Yesterday    Metrics              `json:"yesterday"`
	AmountChange string               `json:"amount_change"` // 今日成交额相对昨日全天的变化，如 "+8.20"；昨日为 0 时为空
	RateChange   string               `json:"rate_change"`   // 今日成功率相对昨日的变化（百分点），如 "-2.10"
	MerchantCnt  int64                `json:"merchant_count"`
	BalanceTotal money.Amount         `json:"balance_total"`  // 商户余额总额
	PendingSett  store.SettlementSums `json:"pending_settle"` // 待结算
	SettledToday store.SettlementSums `json:"settled_today"`  // 今日已完成的结算
	Todo         store.PendingCounts  `json:"todo"`           // 待办数量
	Trend        *Trend               `json:"trend"`          // 近 7 日
	PayTypes     []ShareItem          `json:"pay_types"`      // 今日各支付方式占比
	Channels     []ShareItem          `json:"channels"`       // 今日通道排行（前 10）
	Merchants    []ShareItem          `json:"merchants"`      // 今日商户排行（前 10）
	RecentOrders []RecentOrder        `json:"recent_orders"`  // 最近 8 笔订单
	OrderStatus  map[string]int64     `json:"order_status"`   // 今日订单：paid / unpaid
	GeneratedAt  time.Time            `json:"generated_at"`
}

// Dashboard 返回仪表盘数据，结果缓存 30 秒。
func (s *Service) Dashboard(ctx context.Context) (*Dashboard, error) {
	return cached(ctx, s, "dashboard:"+s.today().String(), func() (*Dashboard, error) { return s.buildDashboard(ctx) })
}

func (s *Service) buildDashboard(ctx context.Context) (*Dashboard, error) {
	pool := s.d.Pool
	today := s.today()
	yesterday := today.AddDays(-1)
	d := &Dashboard{GeneratedAt: s.d.Now()}

	tt, err := store.StatsTotals(ctx, pool, store.StatsFilter{From: today, To: today})
	if err != nil {
		return nil, err
	}
	yt, err := store.StatsTotals(ctx, pool, store.StatsFilter{From: yesterday, To: yesterday})
	if err != nil {
		return nil, err
	}
	// 今日下单数用实时查询（聚合表的 order_count 由 Rollup 周期性回填，有延迟）
	osum, err := store.OrderSum(ctx, pool, store.OrderFilter{Created: dayRange(today)})
	if err != nil {
		return nil, err
	}
	tt.OrderCount = osum.Count
	d.Today, d.Yesterday = metricsOf(*tt), metricsOf(*yt)
	d.AmountChange = ChangePercent(int64(d.Today.PaidAmount), int64(d.Yesterday.PaidAmount))
	d.RateChange = pointDiff(d.Today, d.Yesterday)
	d.OrderStatus = map[string]int64{"paid": d.Today.PaidCount, "unpaid": d.Today.OrderCount - d.Today.PaidCount}

	ms, err := store.MerchantSummary(ctx, pool)
	if err != nil {
		return nil, err
	}
	d.MerchantCnt, d.BalanceTotal = ms.Count, ms.BalanceTotal

	ps, err := store.SettlementSumByStatus(ctx, pool, 0, model.SettlePending)
	if err != nil {
		return nil, err
	}
	d.PendingSett = *ps
	st, err := store.SettlementSumFinished(ctx, pool, dayRange(today))
	if err != nil {
		return nil, err
	}
	d.SettledToday = *st
	todo, err := store.PendingCountsGet(ctx, pool)
	if err != nil {
		return nil, err
	}
	d.Todo = *todo

	if d.Trend, err = s.TrendRange(ctx, store.StatsFilter{From: today.AddDays(-6), To: today}); err != nil {
		return nil, err
	}
	// 趋势里的「今天」同样用实时下单数
	if n := len(d.Trend.Total); n > 0 {
		d.Trend.Total[n-1].OrderCount = osum.Count
		d.Trend.Total[n-1].finish()
	}
	todayF := store.StatsFilter{From: today, To: today}
	if d.PayTypes, err = s.Breakdown(ctx, todayF, store.StatsDimPayType, 0); err != nil {
		return nil, err
	}
	if d.Channels, err = s.Breakdown(ctx, todayF, store.StatsDimChannel, 10); err != nil {
		return nil, err
	}
	if d.Merchants, err = s.Breakdown(ctx, todayF, store.StatsDimMerchant, 10); err != nil {
		return nil, err
	}
	if d.RecentOrders, err = s.RecentOrders(ctx, 0, 8); err != nil {
		return nil, err
	}
	return d, nil
}

// pointDiff 返回两个成功率之差（百分点，带符号）；任一方没有订单时返回空串。
func pointDiff(cur, prev Metrics) string {
	if cur.OrderCount == 0 || prev.OrderCount == 0 {
		return ""
	}
	a := (cur.PaidCount*10000 + cur.OrderCount/2) / cur.OrderCount
	b := (prev.PaidCount*10000 + prev.OrderCount/2) / prev.OrderCount
	diff := a - b
	sign := "+"
	if diff < 0 {
		sign, diff = "-", -diff
	}
	return sign + strconv.FormatInt(diff/100, 10) + "." + pad2(diff%100)
}

// RecentOrders 返回最近 7 天内最新的 limit 笔订单（merchantID 为 0 表示全站）。
func (s *Service) RecentOrders(ctx context.Context, merchantID int64, limit int) ([]RecentOrder, error) {
	if limit <= 0 || limit > 50 {
		limit = 8
	}
	orders, err := store.OrdersRecent(ctx, s.d.Pool, merchantID, s.d.Now().AddDate(0, 0, -7), limit)
	if err != nil {
		return nil, err
	}
	ids := make([]int64, 0, len(orders))
	seen := map[int64]bool{}
	for _, o := range orders {
		if !seen[o.MerchantID] {
			seen[o.MerchantID] = true
			ids = append(ids, o.MerchantID)
		}
	}
	n, err := s.loadNames(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]RecentOrder, 0, len(orders))
	for i := range orders {
		o := &orders[i]
		name, show := n.payType(int64(o.PayTypeID))
		out = append(out, RecentOrder{
			TradeNo: o.TradeNo, OutTradeNo: o.OutTradeNo, MerchantID: o.MerchantID, MerchantName: n.merchant(o.MerchantID),
			Name: o.Name, Amount: o.Amount, PayAmount: o.PayAmount, PayTypeID: o.PayTypeID, PayTypeName: name, PayTypeShow: show,
			ChannelID: o.ChannelID, Status: o.Status, Closed: o.IsClosed(), CreatedAt: o.CreatedAt, PaidAt: o.PaidAt,
		})
	}
	return out, nil
}

// Badges 返回各模块的待处理数量（侧栏角标），结果缓存 30 秒。
func (s *Service) Badges(ctx context.Context) (*store.PendingCounts, error) {
	return cached(ctx, s, "badges", func() (*store.PendingCounts, error) { return store.PendingCountsGet(ctx, s.d.Pool) })
}

// MerchantStats 是单个商户的交易概览（后台商户详情与商户中心首页共用）。
type MerchantStats struct {
	Today     Metrics      `json:"today"`
	Yesterday Metrics      `json:"yesterday"`
	Month     Metrics      `json:"month"`      // 本月（自然月）
	LastMonth Metrics      `json:"last_month"` // 上月整月
	Total     Metrics      `json:"total"`      // 累计
	Trend     []DayMetrics `json:"trend"`      // 近 7 日
}

// MerchantStats 返回某商户的交易概览，结果缓存 30 秒。调用方负责确认商户存在与访问权限。
func (s *Service) MerchantStats(ctx context.Context, merchantID int64) (*MerchantStats, error) {
	today := s.today()
	return cached(ctx, s, "merchant:"+strconv.FormatInt(merchantID, 10)+":"+today.String(), func() (*MerchantStats, error) {
		pool := s.d.Pool
		sum := func(from, to model.Date) (Metrics, error) {
			t, err := store.StatsTotals(ctx, pool, store.StatsFilter{From: from, To: to, MerchantID: merchantID})
			if err != nil {
				return Metrics{}, err
			}
			return metricsOf(*t), nil
		}
		out := &MerchantStats{}
		osum, err := store.OrderSum(ctx, pool, store.OrderFilter{MerchantID: merchantID, Created: dayRange(today)})
		if err != nil {
			return nil, err
		}
		tt, err := store.StatsTotals(ctx, pool, store.StatsFilter{From: today, To: today, MerchantID: merchantID})
		if err != nil {
			return nil, err
		}
		tt.OrderCount = osum.Count
		out.Today = metricsOf(*tt)
		if out.Yesterday, err = sum(today.AddDays(-1), today.AddDays(-1)); err != nil {
			return nil, err
		}
		monthStart := model.Date{Year: today.Year, Month: today.Month, Day: 1}
		if out.Month, err = sum(monthStart, today); err != nil {
			return nil, err
		}
		lastEnd := monthStart.AddDays(-1)
		if out.LastMonth, err = sum(model.Date{Year: lastEnd.Year, Month: lastEnd.Month, Day: 1}, lastEnd); err != nil {
			return nil, err
		}
		if out.Total, err = sum(model.Date{}, model.Date{}); err != nil {
			return nil, err
		}
		tr, err := s.TrendRange(ctx, store.StatsFilter{From: today.AddDays(-6), To: today, MerchantID: merchantID})
		if err != nil {
			return nil, err
		}
		out.Trend = tr.Total
		if n := len(out.Trend); n > 0 {
			out.Trend[n-1].OrderCount = osum.Count
			out.Trend[n-1].finish()
		}
		return out, nil
	})
}
