package trade

import (
	"context"
	"time"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
)

// 本文件是后台任务（worker）调用的批量入口：任务本身只管调度，业务规则留在 service。

// QueryStats 是一轮主动查单 / 退款查询的结果统计。
type QueryStats struct {
	Checked int // 实际向上游查询的笔数
	Settled int // 得到终态的笔数（查单：已补单；退款：成功或失败）
	Failed  int // 查询出错的笔数
}

// QueryUnpaid 对最近 N 分钟（系统设置「主动查单窗口」）内创建、仍未支付的订单向上游查单，已支付的补单。
//
// 限制频率与数量：每轮最多处理「主动查单每轮上限」条；只查支持查单的通道；
// 刚创建不足 30 秒的订单不查；同一订单两次查询至少间隔「主动查单最小间隔」秒（Redis 标记，Redis 不可用时不限）。
func (s *Service) QueryUnpaid(ctx context.Context) (QueryStats, error) {
	var st QueryStats
	if s.d.Conf == nil {
		return st, nil
	}
	mins := s.d.Conf.GetInt(ctx, sysconf.KeyOrderQueryMinutes)
	if mins <= 0 {
		return st, nil
	}
	batch := int(s.d.Conf.GetInt(ctx, sysconf.KeyOrderQueryBatch))
	if batch <= 0 {
		batch = 50
	}
	gap := time.Duration(s.d.Conf.GetInt(ctx, sysconf.KeyOrderQueryIntervalSeconds)) * time.Second
	if gap <= 0 {
		gap = 2 * time.Minute
	}
	now := s.now()
	// 多取一些：其中不支持查单的、刚查过的会被跳过
	orders, err := store.OrdersUnpaidSince(ctx, s.d.Pool, now.Add(-time.Duration(mins)*time.Minute), now.Add(-30*time.Second), batch*4)
	if err != nil {
		return st, err
	}
	for i := range orders {
		if ctx.Err() != nil || st.Checked >= batch {
			break
		}
		o := &orders[i]
		if !s.SupportsQuery(ctx, o.ChannelID) {
			continue
		}
		if s.d.Cache != nil {
			if ok, err := s.d.Cache.SetNX(ctx, "oq:"+o.TradeNo, "1", gap); err == nil && !ok {
				continue
			}
		}
		st.Checked++
		cur, err := s.SyncUpstream(ctx, o.TradeNo)
		switch {
		case err != nil:
			st.Failed++
			s.d.Logger.WarnContext(ctx, "trade: 主动查单失败", "trade_no", o.TradeNo, "err", err)
		case cur != nil && cur.Status != model.OrderUnpaid:
			st.Settled++
		}
	}
	return st, nil
}

// SyncRefunds 收敛创建超过 minAge、仍在处理中的退款（refund_query 任务用），每轮最多 limit 笔。
func (s *Service) SyncRefunds(ctx context.Context, minAge time.Duration, limit int) (QueryStats, error) {
	var st QueryStats
	list, err := store.RefundsProcessing(ctx, s.d.Pool, s.now().Add(-minAge), limit)
	if err != nil {
		return st, err
	}
	for i := range list {
		if ctx.Err() != nil {
			break
		}
		st.Checked++
		rf, err := s.RefundSync(ctx, list[i].RefundNo)
		switch {
		case err != nil:
			st.Failed++
			s.d.Logger.WarnContext(ctx, "trade: 退款查询失败", "refund_no", list[i].RefundNo, "err", err)
		case rf != nil && rf.Status != model.RefundProcessing:
			st.Settled++
		}
	}
	return st, nil
}
