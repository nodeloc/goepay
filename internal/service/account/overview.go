package account

import (
	"context"
	"fmt"
	"time"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/store"
)

// overviewTTL 是概览数据按商户缓存的时长。
const overviewTTL = 30 * time.Second

// PeriodSummary 是一段时间的收款汇总。
type PeriodSummary struct {
	OrderCount     int64        `json:"order_count"`     // 创建订单数
	PaidCount      int64        `json:"paid_count"`      // 成交笔数
	PaidAmount     money.Amount `json:"paid_amount"`     // 成交金额（买家实付）
	MerchantAmount money.Amount `json:"merchant_amount"` // 商户实收
	RefundCount    int64        `json:"refund_count"`
	RefundAmount   money.Amount `json:"refund_amount"`
	SuccessRate    string       `json:"success_rate"` // 成功率百分比字符串，如 "85.71"；没有订单时为 "0.00"
}

// TrendPoint 是趋势图上的一天。
type TrendPoint struct {
	Day model.Date `json:"day"`
	PeriodSummary
}

// PayTypeShare 是某支付方式在统计区间内的成交占比。
type PayTypeShare struct {
	PayTypeID  int          `json:"pay_type_id"`
	Name       string       `json:"name"`
	ShowName   string       `json:"show_name"`
	PaidCount  int64        `json:"paid_count"`
	PaidAmount money.Amount `json:"paid_amount"`
	Percent    string       `json:"percent"` // 按成交金额计算的占比，百分比字符串
}

// Todo 是待处理事项的计数。
type Todo struct {
	ComplaintsPending int64        `json:"complaints_pending"`    // 待处理投诉
	SettlePending     int64        `json:"settle_pending_count"`  // 待打款的结算单
	SettlePendingAmt  money.Amount `json:"settle_pending_amount"` //
	DomainsPending    int64        `json:"domains_pending"`       // 审核中的授权域名
	NotifyAbandoned   int64        `json:"notify_abandoned"`      // 近 7 天回调失败并已放弃的订单
}

// Overview 是商户概览页的数据（不含余额——余额由调用方实时读取，不走缓存）。
type Overview struct {
	Today         PeriodSummary        `json:"today"`
	Yesterday     PeriodSummary        `json:"yesterday"`
	Last7Days     PeriodSummary        `json:"last_7_days"`
	Trend         []TrendPoint         `json:"trend"`         // 最近 N 天（含今天），按日期升序，缺失的日期补 0
	PayTypes      []PayTypeShare       `json:"pay_types"`     // 趋势区间内各支付方式占比，按金额降序
	RecentOrders  []model.Order        `json:"recent_orders"` // 最近 8 笔订单（调用方需转成对外 DTO）
	Announcements []model.Announcement `json:"announcements"`
	Todo          Todo                 `json:"todo"`
	GeneratedAt   time.Time            `json:"generated_at"`
}

func percent(part, total int64) string {
	if total <= 0 || part <= 0 {
		return "0.00"
	}
	v := (part*10000 + total/2) / total
	if v > 10000 {
		v = 10000
	}
	return fmt.Sprintf("%d.%02d", v/100, v%100)
}

func (p *PeriodSummary) add(s store.StatsSums) {
	p.OrderCount += s.OrderCount
	p.PaidCount += s.PaidCount
	p.PaidAmount += s.PaidAmount
	p.MerchantAmount += s.MerchantAmount
	p.RefundCount += s.RefundCount
	p.RefundAmount += s.RefundAmount
}

func (p *PeriodSummary) finish() {
	// 历史日期的 order_count 由定时任务回填，尚未回填时不应小于成交笔数
	if p.OrderCount < p.PaidCount {
		p.OrderCount = p.PaidCount
	}
	p.SuccessRate = percent(p.PaidCount, p.OrderCount)
}

// Overview 返回商户概览。days 是趋势图天数（7 或 30，其它值按 7）。
// 只读 stats_daily 聚合表，外加「今日创建订单数」「最近订单」等少量命中索引的当日查询；结果按商户缓存 30 秒。
func (s *Service) Overview(ctx context.Context, merchantID int64, days int) (*Overview, error) {
	if days != 30 {
		days = 7
	}
	key := fmt.Sprintf("mov:%d:%d", merchantID, days)
	var cached Overview
	if ok, err := s.d.Cache.GetJSON(ctx, key, &cached); err == nil && ok {
		return &cached, nil
	}

	now := s.d.Now()
	today := model.DateOf(now)
	from := today.AddDays(-(days - 1))
	pool := s.d.Pool

	rows, err := store.StatsByDay(ctx, pool, store.StatsFilter{From: from, To: today, MerchantID: merchantID})
	if err != nil {
		return nil, err
	}
	byDay := map[model.Date]store.StatsSums{}
	for _, r := range rows {
		byDay[r.Day] = r.StatsSums
	}
	// 今日创建订单数：stats_daily.order_count 由定时任务回填，当天的值可能滞后，这里实时数一次（命中 orders_merchant_created_idx）
	todaySum, err := store.OrderSum(ctx, pool, store.OrderFilter{
		MerchantID: merchantID, Created: store.TimeRange{From: today.Time(), To: today.AddDays(1).Time()},
	})
	if err != nil {
		return nil, err
	}

	ov := &Overview{GeneratedAt: now}
	last7From := today.AddDays(-6)
	for i := 0; i < days; i++ {
		d := from.AddDays(i)
		sums := byDay[d]
		if d == today && todaySum.Count > sums.OrderCount {
			sums.OrderCount = todaySum.Count
		}
		tp := TrendPoint{Day: d}
		tp.add(sums)
		tp.finish()
		ov.Trend = append(ov.Trend, tp)
		if !d.Before(last7From) {
			ov.Last7Days.add(sums)
		}
		switch d {
		case today:
			ov.Today = tp.PeriodSummary
		case today.AddDays(-1):
			ov.Yesterday = tp.PeriodSummary
		}
	}
	ov.Last7Days.finish()

	// 支付方式占比
	groups, err := store.StatsGroupBy(ctx, pool, store.StatsFilter{From: from, To: today, MerchantID: merchantID}, store.StatsDimPayType, 0)
	if err != nil {
		return nil, err
	}
	types, err := store.PayTypeList(ctx, pool, false)
	if err != nil {
		return nil, err
	}
	typeOf := map[int]model.PayType{}
	for _, t := range types {
		typeOf[t.ID] = t
	}
	var total int64
	for _, g := range groups {
		total += int64(g.PaidAmount)
	}
	ov.PayTypes = []PayTypeShare{}
	for _, g := range groups {
		if g.PaidCount == 0 && g.PaidAmount == 0 {
			continue
		}
		t := typeOf[int(g.Key)]
		ov.PayTypes = append(ov.PayTypes, PayTypeShare{
			PayTypeID: int(g.Key), Name: t.Name, ShowName: t.ShowName,
			PaidCount: g.PaidCount, PaidAmount: g.PaidAmount, Percent: percent(int64(g.PaidAmount), total),
		})
	}

	// 最近订单（限定近 30 天，命中 orders_merchant_created_idx）
	recent, _, err := store.OrderList(ctx, pool, store.OrderFilter{
		MerchantID: merchantID, Created: store.TimeRange{From: now.AddDate(0, 0, -30)},
	}, store.Page{Page: 1, Size: 8})
	if err != nil {
		return nil, err
	}
	ov.RecentOrders = recent

	if ov.Announcements, err = store.AnnouncementListActive(ctx, pool); err != nil {
		return nil, err
	}

	// 待处理事项
	if ov.Todo.ComplaintsPending, err = store.ComplaintCountByStatus(ctx, pool, merchantID, model.ComplaintPending); err != nil {
		return nil, err
	}
	ss, err := store.SettlementSumByStatus(ctx, pool, merchantID, model.SettlePending)
	if err != nil {
		return nil, err
	}
	ov.Todo.SettlePending, ov.Todo.SettlePendingAmt = ss.Count, ss.RealAmount
	pending := int16(model.DomainPending)
	if _, ov.Todo.DomainsPending, err = store.DomainList(ctx, pool, store.DomainFilter{MerchantID: merchantID, Status: &pending}, store.Page{Page: 1, Size: 1}); err != nil {
		return nil, err
	}
	abandoned := int16(model.NotifyAbandoned)
	if _, ov.Todo.NotifyAbandoned, err = store.NotifyTaskList(ctx, pool, store.NotifyTaskFilter{
		MerchantID: merchantID, Status: &abandoned, Created: store.TimeRange{From: now.AddDate(0, 0, -7)},
	}, store.Page{Page: 1, Size: 1}); err != nil {
		return nil, err
	}

	if err := s.d.Cache.SetJSON(ctx, key, ov, overviewTTL); err != nil {
		s.d.Logger.WarnContext(ctx, "account: 写入概览缓存失败", "merchant_id", merchantID, "err", err)
	}
	return ov, nil
}
