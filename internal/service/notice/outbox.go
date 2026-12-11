package notice

import (
	"context"
	"encoding/json"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/localcache"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/store"
)

// 事件登记（outbox）。

// subs 是「哪些主体订阅了哪些事件」的进程内快照，供入账事务内的钩子判断是否需要登记事件，
// 避免在支付热路径上为没有订阅的商户写表。过期（30 秒）后在后台刷新，刷新完成前继续用旧值——
// 读取从不在入账事务内另取数据库连接（见 localcache）；server / worker 启动时由 Warm 预热。
// 本进程修改订阅后立即重新加载；其它进程（如 worker）修改订阅后，最长 30 秒生效。
type subMap = map[subKey]map[string]string // 已启用且选了接收地址的订阅 → 参数

type subKey struct {
	merchantID int64
	event      string
}

const subTTL = 30 * time.Second

func (s *Service) newSubSnapshot() *localcache.Snapshot[subMap] {
	return localcache.New(localcache.Options{Name: "notice_subs", TTL: subTTL, Logger: s.d.Logger}, s.loadSubs)
}

// Warm 同步加载订阅快照（server / worker 启动时调用）。
func (s *Service) Warm(ctx context.Context) error { return s.subs.Reload(ctx) }

// invalidateSubs 本进程改了订阅：立即重新加载（失败时快照标记为失效，后续读取在后台重试）。
func (s *Service) invalidateSubs(ctx context.Context) { _ = s.subs.Reload(ctx) }

// subscribed 返回主体对事件的有效订阅参数；没有订阅返回 nil。快照不可用时返回 nil（只影响通知，不影响业务）。
func (s *Service) subscribed(ctx context.Context, merchantID int64, event string) map[string]string {
	m, _ := s.subs.Get(ctx)
	return m[subKey{merchantID, event}]
}

func (s *Service) loadSubs(ctx context.Context) (subMap, error) {
	all := make([]string, 0, len(events))
	for _, e := range events {
		all = append(all, e.Key)
	}
	list, err := store.NoticeSubscriptionsActive(ctx, s.d.Pool, all...)
	if err != nil {
		return nil, err
	}
	m := make(subMap, len(list))
	for _, sub := range list {
		m[subKey{sub.MerchantID, sub.Event}] = parseParams(sub.Params)
	}
	return m, nil
}

// emit 登记一个事件（幂等）。payload 为模板变量。
func emit(ctx context.Context, q db.Querier, event string, merchantID int64, dedupeKey string, payload map[string]string) (bool, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return false, err
	}
	return store.NoticeEventInsert(ctx, q, event, merchantID, dedupeKey, raw)
}

// Emit 登记一个事件（供其它服务直接调用；dedupeKey 相同的事件只登记一次）。未开启通知时什么也不做。
func (s *Service) Emit(ctx context.Context, event string, merchantID int64, dedupeKey string, payload map[string]string) error {
	if Event(event) == nil {
		return errEventUnknown
	}
	if !s.Open(ctx) {
		return nil
	}
	_, err := emit(ctx, s.d.Pool, event, merchantID, dedupeKey, payload)
	return err
}

// PaidTx 是入账事务内的钩子（trade.OnPaidTx）：商户订阅了「订单支付成功」、或平台订阅了「大额订单」且金额达到门槛时，
// 在同一事务内登记事件，保证「入账成功 ⇔ 事件存在」。
//
// 绝不影响入账：插入放在 SAVEPOINT 里，失败只回滚这一步并记日志，钩子总是返回 nil。
// 是否订阅读进程内快照（见 subs），不在事务内额外查询。
func (s *Service) PaidTx(ctx context.Context, tx pgx.Tx, o *model.Order) error {
	if o == nil || !s.Open(ctx) {
		return nil
	}
	type ev struct {
		event string
		mid   int64
		key   string
	}
	var list []ev
	if p := s.subscribed(ctx, o.MerchantID, EventOrderPaid); p != nil && o.Amount >= paramAmount(p, ParamMinAmount) {
		list = append(list, ev{EventOrderPaid, o.MerchantID, "paid:" + o.TradeNo})
	}
	if p := s.subscribed(ctx, 0, EventAdminBigOrder); p != nil {
		if min := paramAmount(p, ParamMinAmount); min > 0 && o.Amount >= min {
			list = append(list, ev{EventAdminBigOrder, 0, "bigorder:" + o.TradeNo})
		}
	}
	if len(list) == 0 {
		return nil
	}
	at := s.now()
	if o.PaidAt != nil {
		at = *o.PaidAt
	}
	payload := map[string]string{
		"trade_no": o.TradeNo, "out_trade_no": o.OutTradeNo, "name": o.Name, "amount": o.Amount.String(),
		"pay_amount": o.PayAmount.String(), "pay_type_id": strconv.Itoa(o.PayTypeID),
		"channel_id": idStr(o.ChannelID), "order_merchant_id": idStr(o.MerchantID), "time": fmtTime(at),
	}
	sp, err := tx.Begin(ctx)
	if err != nil {
		s.d.Logger.WarnContext(ctx, "notice: 创建保存点失败，跳过支付通知", "trade_no", o.TradeNo, "err", err)
		return nil
	}
	for _, e := range list {
		if _, err := emit(ctx, sp, e.event, e.mid, e.key, payload); err != nil {
			_ = sp.Rollback(ctx)
			s.d.Logger.WarnContext(ctx, "notice: 登记支付通知失败（不影响入账）", "trade_no", o.TradeNo, "err", err)
			return nil
		}
	}
	if err := sp.Commit(ctx); err != nil {
		s.d.Logger.WarnContext(ctx, "notice: 提交保存点失败（不影响入账）", "trade_no", o.TradeNo, "err", err)
	}
	return nil
}

func fmtTime(t time.Time) string { return t.In(model.Location).Format("2006-01-02 15:04:05") }
