package trade

import (
	"context"
	"sync"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/fanout"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/safego"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
)

// 本文件是后台任务（worker）调用的批量入口：任务本身只管调度，业务规则留在 service。

// QueryStats 是一轮主动查单 / 退款查询的结果统计。
type QueryStats struct {
	Checked int // 实际向上游查询的笔数
	Settled int // 得到终态的笔数（查单：已补单；退款：成功或失败）
	Failed  int // 查询出错的笔数
	Skipped int // 退款：因所属通道连续出错或任务超时，本轮没有查询的笔数
}

// orderQueryState 是主动查单在进程内的状态：各档的轮转游标，以及 Redis 不可用时的「最近查过」本地兜底标记。
type orderQueryState struct {
	mu      sync.Mutex
	cursors map[string]orderCursor
	recent  map[string]time.Time // 订单号 → 标记到期时间
}

type orderCursor struct {
	at time.Time
	no string
}

// queryTier 是主动查单的一个取数档：未关闭的按创建时间分新、旧两档，已关闭的按关闭时间一档。
// 每档各自轮转（游标接着上一轮继续，到末尾后从头开始），保证窗口内的每笔订单都能轮到，不会只查最老的那一批。
type queryTier struct {
	name     string
	closed   bool
	from, to time.Time
}

const (
	queryNewTier   = 10 * time.Minute // 创建不足 10 分钟的订单单独一档（最可能刚付款）
	queryMinAge    = 30 * time.Second // 刚创建的订单先不查
	queryScanRatio = 20               // 每档每轮最多扫描「配额 × 该倍数」行，其余留给下一轮
)

// QueryUnpaid 对最近 N 分钟（系统设置「主动查单窗口」）内创建、仍未支付的订单，以及最近 M 分钟（「已关闭订单回看」）
// 内关闭的未支付订单向上游查单，已支付的补单（已关闭订单照常入账并记风控事件，见 MarkPaid）。
//
// 取数：只取支持查单的通道上的订单（在 SQL 里按通道过滤）；分「新订单 / 较早订单 / 最近关闭」三档按游标轮转，
// 每轮最多处理「主动查单每轮上限」条，配额先在各档间平分，用不完的再按档顺序补给其它档。
// 刚创建不足 30 秒的订单不查；同一订单两次查询至少间隔「同一订单查单间隔」秒（Redis 标记，Redis 不可用时用进程内标记）。
// 查询按「主动查单并发数」并发向上游发起。
func (s *Service) QueryUnpaid(ctx context.Context) (QueryStats, error) {
	var st QueryStats
	if s.d.Conf == nil {
		return st, nil
	}
	mins := s.d.Conf.GetInt(ctx, sysconf.KeyOrderQueryMinutes)
	closedMins := s.d.Conf.GetInt(ctx, sysconf.KeyOrderQueryClosedMinutes)
	if mins <= 0 && closedMins <= 0 {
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
	workers := int(s.d.Conf.GetInt(ctx, sysconf.KeyOrderQueryConcurrency))
	if workers <= 0 {
		workers = 4
	}
	ids, err := s.queryableChannelIDs(ctx)
	if err != nil || len(ids) == 0 {
		return st, err
	}

	now := s.now()
	var tiers []queryTier
	if mins > 0 {
		since, until := now.Add(-time.Duration(mins)*time.Minute), now.Add(-queryMinAge)
		if split := now.Add(-queryNewTier); split.After(since) {
			tiers = append(tiers, queryTier{name: "new", from: split, to: until}, queryTier{name: "old", from: since, to: split})
		} else {
			tiers = append(tiers, queryTier{name: "new", from: since, to: until})
		}
	}
	if closedMins > 0 {
		tiers = append(tiers, queryTier{name: "closed", closed: true, from: now.Add(-time.Duration(closedMins) * time.Minute), to: now.Add(time.Second)})
	}
	s.oq.prune(now)

	// 第一遍各档平分配额，第二遍把剩余配额按档顺序补给还有订单的档
	var picked []string
	share := (batch + len(tiers) - 1) / len(tiers)
	for pass := 0; pass < 2 && len(picked) < batch; pass++ {
		for _, t := range tiers {
			quota := min(share, batch-len(picked))
			if pass == 1 {
				quota = batch - len(picked)
			}
			if quota <= 0 {
				break
			}
			got, err := s.pickForQuery(ctx, t, ids, quota, gap, now)
			if err != nil {
				return st, err
			}
			picked = append(picked, got...)
		}
	}

	var (
		mu  sync.Mutex
		wg  sync.WaitGroup
		sem = make(chan struct{}, workers)
	)
	for _, no := range picked {
		if ctx.Err() != nil {
			break
		}
		sem <- struct{}{}
		wg.Add(1)
		go func(no string) {
			defer func() { <-sem; wg.Done() }()
			// 插件解析上游应答、入账钩子里的 panic 只算这一笔查单失败，不能带走整个进程
			var cur *model.Order
			err := safego.Do(func() (e error) {
				cur, e = s.SyncUpstream(ctx, no)
				return e
			})
			mu.Lock()
			defer mu.Unlock()
			st.Checked++
			switch {
			case err != nil:
				st.Failed++
				s.d.Logger.WarnContext(ctx, "trade: 主动查单失败", "trade_no", no, "err", err)
			case cur != nil && cur.Status != model.OrderUnpaid:
				st.Settled++
			}
		}(no)
	}
	wg.Wait()
	return st, nil
}

// pickForQuery 从一个档里按游标轮转挑出最多 quota 笔本轮要查的订单（跳过最小间隔内查过的），并推进该档的游标。
func (s *Service) pickForQuery(ctx context.Context, t queryTier, ids []int64, quota int, gap time.Duration, now time.Time) ([]string, error) {
	cur := s.oq.cursor(t.name)
	var (
		out     []string
		seen    = map[string]bool{}
		scanned int
		wrapped bool
	)
	for len(out) < quota && scanned < quota*queryScanRatio {
		limit := min(max((quota-len(out))*2, 20), 500)
		fromStart := cur == orderCursor{}
		rows, err := store.OrdersToQuery(ctx, s.d.Pool, store.OrderQueryScan{
			ChannelIDs: ids, Closed: t.closed, From: t.from, To: t.to, AfterAt: cur.at, AfterNo: cur.no, Limit: limit,
		})
		if err != nil {
			return out, err
		}
		done := false
		for i := range rows {
			o := &rows[i]
			if seen[o.TradeNo] { // 已转完一整圈
				done = true
				break
			}
			seen[o.TradeNo] = true
			scanned++
			cur = orderCursor{at: o.CreatedAt, no: o.TradeNo}
			if t.closed && o.ClosedAt != nil {
				cur.at = *o.ClosedAt
			}
			if s.markQueried(ctx, o.TradeNo, gap, now) {
				out = append(out, o.TradeNo)
				if len(out) >= quota {
					break
				}
			}
		}
		if done {
			break
		}
		if len(rows) < limit && len(out) < quota {
			// 到了本档末尾：从头再转一圈（每轮最多一次）
			if wrapped || fromStart {
				cur = orderCursor{}
				break
			}
			wrapped, cur = true, orderCursor{}
		}
	}
	s.oq.setCursor(t.name, cur)
	return out, nil
}

// markQueried 检查并标记「最近查过」：返回 true 表示 gap 内没查过（本次可以查）。
// 优先用 Redis（多实例共享）；Redis 未配置或出错时退回进程内标记，避免同一订单在每一轮都被查。
func (s *Service) markQueried(ctx context.Context, tradeNo string, gap time.Duration, now time.Time) bool {
	if s.d.Cache != nil {
		ok, err := s.d.Cache.SetNX(ctx, "oq:"+tradeNo, "1", gap)
		if err == nil {
			return ok
		}
	}
	s.oq.mu.Lock()
	defer s.oq.mu.Unlock()
	if until, ok := s.oq.recent[tradeNo]; ok && now.Before(until) {
		return false
	}
	if s.oq.recent == nil {
		s.oq.recent = map[string]time.Time{}
	}
	s.oq.recent[tradeNo] = now.Add(gap)
	return true
}

// queryableChannelIDs 返回插件支持主动查单的通道（含已关闭的通道：其上的存量订单仍可查单）。
func (s *Service) queryableChannelIDs(ctx context.Context) ([]int64, error) {
	rt, err := s.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	var ids []int64
	for id, c := range rt.channels {
		if p, ok := channel.Get(c.Plugin); ok {
			if _, ok := p.(channel.Querier); ok {
				ids = append(ids, id)
			}
		}
	}
	return ids, nil
}

func (q *orderQueryState) cursor(name string) orderCursor {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.cursors[name]
}

func (q *orderQueryState) setCursor(name string, c orderCursor) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.cursors == nil {
		q.cursors = map[string]orderCursor{}
	}
	q.cursors[name] = c
}

// prune 清掉已过期的本地「最近查过」标记。
func (q *orderQueryState) prune(now time.Time) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for no, until := range q.recent {
		if !now.Before(until) {
			delete(q.recent, no)
		}
	}
}

// SyncRefunds 收敛创建超过 minAge、仍在处理中的退款（refund_query 任务用），每轮最多 limit 笔。
//
// 各通道轮流取、按最久没查过的优先，不同通道并发、同一通道串行；某个通道连续出错时本轮跳过它剩下的退款
// （见 store.RefundsProcessing 与 fanout 包），所以一个卡住的通道不会让其它通道的退款得不到查询。
func (s *Service) SyncRefunds(ctx context.Context, minAge time.Duration, limit int) (QueryStats, error) {
	var (
		st QueryStats
		mu sync.Mutex
	)
	list, err := store.RefundsProcessing(ctx, s.d.Pool, s.now().Add(-minAge), limit)
	if err != nil {
		return st, err
	}
	st.Skipped = fanout.ByKey(ctx, list, func(p *store.PendingRef) int64 { return p.ChannelID }, func(ctx context.Context, p *store.PendingRef) (err error) {
		settled, done := false, false
		defer func() {
			mu.Lock()
			defer mu.Unlock()
			st.Checked++
			if err != nil || !done { // !done：panic
				st.Failed++
			}
			if settled {
				st.Settled++
			}
		}()
		if err = store.RefundTouchChecked(ctx, s.d.Pool, p.No, s.now()); err != nil {
			return err
		}
		rf, uerr, err := s.refundSync(ctx, p.No)
		if err == nil {
			err = uerr
		}
		if err != nil {
			s.d.Logger.WarnContext(ctx, "trade: 退款查询失败", "refund_no", p.No, "channel_id", p.ChannelID, "err", err)
		}
		settled = rf != nil && rf.Status != model.RefundProcessing
		done = true
		return err
	})
	return st, nil
}
