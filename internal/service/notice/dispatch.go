package notice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/safego"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
)

// 分发与投递。

const (
	dispatchBatch = 200
	deliverBatch  = 100
	deliverLease  = 2 * time.Minute
	deliverPar    = 8
	sendTimeout   = 10 * time.Second
)

// retryDelays 是失败后的重试间隔；用完即放弃（共尝试 len+1 次，约 4 小时内）。
var retryDelays = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour, 3 * time.Hour}

// MaxAttempts 是一条投递最多尝试的次数。
var MaxAttempts = len(retryDelays) + 1

// DispatchStats 是一轮分发的结果。
type DispatchStats struct {
	Events     int `json:"events"`
	Deliveries int `json:"deliveries"`
}

// Dispatch 把待分发事件按订阅展开为投递任务。在一个事务内锁定事件（SKIP LOCKED，多实例可并发）、写入投递任务、
// 标记已分发——要么全部完成，要么下一轮重来；投递任务有唯一约束，不会重复。
func (s *Service) Dispatch(ctx context.Context) (DispatchStats, error) {
	var st DispatchStats
	if !s.Open(ctx) {
		return st, nil
	}
	for range 10 {
		var n, d int
		err := db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
			list, err := store.NoticeEventsLockPending(ctx, tx, dispatchBatch)
			if err != nil {
				return err
			}
			n = len(list)
			if n == 0 {
				return nil
			}
			tc, err := s.loadTemplates(ctx, tx)
			if err != nil {
				return err
			}
			for i := range list {
				k, err := s.dispatchOne(ctx, tx, &list[i], tc)
				if err != nil {
					return fmt.Errorf("事件 %d：%w", list[i].ID, err)
				}
				d += k
				if _, err := store.NoticeEventMarkDispatched(ctx, tx, list[i].ID, s.now()); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return st, err
		}
		st.Events += n
		st.Deliveries += d
		if n < dispatchBatch {
			break
		}
	}
	return st, nil
}

// dispatchOne 为一个事件生成投递任务，返回生成的条数。
func (s *Service) dispatchOne(ctx context.Context, tx pgx.Tx, ev *model.NoticeEvent, tc templateCache) (int, error) {
	def := Event(ev.Event)
	if def == nil {
		return 0, nil
	}
	sub, err := store.NoticeSubscriptionGet(ctx, tx, ev.MerchantID, ev.Event)
	if errors.Is(err, store.ErrNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if !sub.Enabled || len(sub.ReceiverIDs) == 0 {
		return 0, nil
	}
	vars := map[string]string{}
	_ = json.Unmarshal(ev.Payload, &vars)
	ok, err := s.accept(ctx, tx, ev, def, parseParams(sub.Params), vars)
	if err != nil || !ok {
		return 0, err
	}
	s.enrich(ctx, tx, ev, vars)
	mid := ev.MerchantID
	if v := vars["order_merchant_id"]; mid == 0 && v != "" {
		mid, _ = strconv.ParseInt(v, 10, 64)
	}
	s.commonVarsInto(ctx, vars, def, mid, ev.CreatedAt)
	allowed := allowedVars(def)
	tplTitle, tplContent := tc.of(def)
	title, content := render(tplTitle, allowed, vars), render(tplContent, allowed, vars)
	// 钉钉 / 企业微信按 Markdown 发送：变量取值先转义，防止借商品名称等可控内容注入链接、标题
	mdTitle, mdContent := renderMarkdown(tplTitle, allowed, vars), renderMarkdown(tplContent, allowed, vars)
	data := map[string]string{}
	for k := range allowed {
		if v, ok := vars[k]; ok {
			data[k] = v
		}
	}
	payload, _ := json.Marshal(data)

	merchantKinds := map[string]bool{}
	if ev.MerchantID > 0 {
		for _, k := range s.MerchantKinds(ctx) {
			merchantKinds[k.Kind] = true
		}
	}
	n := 0
	for _, rid := range sub.ReceiverIDs {
		r, err := store.NoticeReceiverGetOwned(ctx, tx, ev.MerchantID, rid)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return n, err
		}
		if r.Status != model.StatusOn || (ev.MerchantID > 0 && !merchantKinds[r.Kind]) {
			continue
		}
		d := &model.NoticeDelivery{
			EventID: ev.ID, Event: ev.Event, MerchantID: ev.MerchantID, ReceiverID: r.ID, Kind: r.Kind,
			Title: title, Content: content, Payload: payload, NextAt: s.now(),
		}
		if markdownKind(r.Kind) {
			d.Title, d.Content = mdTitle, mdContent
		}
		ok, err := store.NoticeDeliveryInsert(ctx, tx, d)
		if err != nil {
			return n, err
		}
		if ok {
			n++
		}
	}
	return n, nil
}

// accept 按订阅参数判断事件是否需要通知。
func (s *Service) accept(ctx context.Context, tx pgx.Tx, ev *model.NoticeEvent, def *EventDef, params, vars map[string]string) (bool, error) {
	switch def.Key {
	case EventOrderPaid, EventAdminBigOrder:
		amt := paramAmount(map[string]string{"a": vars["amount"]}, "a")
		min := paramAmount(params, ParamMinAmount)
		if def.Key == EventAdminBigOrder && min <= 0 {
			return false, nil
		}
		return amt >= min, nil
	case EventLogin:
		if params[ParamNewIPOnly] == "0" {
			return true, nil
		}
		auditID, _ := strconv.ParseInt(vars["audit_id"], 10, 64)
		ip := vars["ip"]
		if auditID <= 0 || ip == "" || ip == "-" {
			return true, nil
		}
		seen, err := store.NoticeLoginIPSeen(ctx, tx, ev.MerchantID, ip, auditID, ev.CreatedAt.Add(-loginIPWindow))
		return !seen, err
	}
	return true, nil
}

// enrich 补充入账钩子里没有查询的展示字段（支付方式、通道名称）。
func (s *Service) enrich(ctx context.Context, tx pgx.Tx, ev *model.NoticeEvent, vars map[string]string) {
	if ev.Event != EventOrderPaid && ev.Event != EventAdminBigOrder {
		return
	}
	if id, err := strconv.Atoi(vars["pay_type_id"]); err == nil && id > 0 {
		if pt, err := store.PayTypeGet(ctx, tx, id); err == nil {
			vars["pay_type"] = pt.ShowName
		}
	}
	if vars["pay_type"] == "" {
		vars["pay_type"] = "-"
	}
	if ev.Event == EventAdminBigOrder {
		vars["channel"] = "-"
		if id, err := strconv.ParseInt(vars["channel_id"], 10, 64); err == nil && id > 0 {
			if ch, err := store.ChannelGet(ctx, tx, id); err == nil {
				vars["channel"] = ch.Name
			}
		}
	}
}

// ---------------------------------------------------------------- 投递

// DeliverStats 是一轮投递的结果。
type DeliverStats struct {
	Sent      int `json:"sent"`
	Retried   int `json:"retried"`
	Abandoned int `json:"abandoned"`
}

// Deliver 领取到期的投递任务并发送。每条任务在单独的 goroutine 中执行（并发上限 8），失败按退避重试。
func (s *Service) Deliver(ctx context.Context) (DeliverStats, error) {
	var st DeliverStats
	if !s.Open(ctx) {
		return st, nil
	}
	list, err := store.NoticeDeliveriesClaimDue(ctx, s.d.Pool, s.now(), deliverBatch, deliverLease)
	if err != nil || len(list) == 0 {
		return st, err
	}
	var mu sync.Mutex
	sem := make(chan struct{}, deliverPar)
	var wg sync.WaitGroup
	for i := range list {
		wg.Add(1)
		sem <- struct{}{}
		go func(d *model.NoticeDelivery) {
			defer func() { <-sem; wg.Done() }()
			var res int
			if err := safego.Do(func() error { res = s.deliverOne(ctx, d); return nil }); err != nil {
				// 没能写回结果：租约到期后重新领取
				s.d.Logger.ErrorContext(ctx, "notice: 投递时发生 panic，已恢复", "id", d.ID, "err", err)
			}
			mu.Lock()
			switch res {
			case 1:
				st.Sent++
			case 2:
				st.Retried++
			case 3:
				st.Abandoned++
			}
			mu.Unlock()
		}(&list[i])
	}
	wg.Wait()
	return st, nil
}

// deliverOne 发送一条投递任务：1 成功、2 安排重试、3 放弃、0 写库失败（租约到期后重新领取）。
func (s *Service) deliverOne(ctx context.Context, d *model.NoticeDelivery) int {
	wctx := context.WithoutCancel(ctx)
	r, err := store.NoticeReceiverGetOwned(ctx, s.d.Pool, d.MerchantID, d.ReceiverID)
	if err != nil || r.Status != model.StatusOn {
		reason := "接收地址已删除或已停用"
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return 0
		}
		if _, err := store.NoticeDeliveryAbandon(wctx, s.d.Pool, d.ID, s.now(), reason); err != nil {
			return 0
		}
		return 3
	}
	cfg, err := s.openConfig(r)
	var sendErr error
	if err != nil {
		sendErr = failf("接收地址配置无法解密")
	} else {
		var data map[string]string
		_ = json.Unmarshal(d.Payload, &data)
		sctx, cancel := context.WithTimeout(ctx, sendTimeout)
		sendErr = safego.Do(func() error {
			return s.deliver(sctx, d.Kind, cfg, Message{
				Event: d.Event, EventTitle: eventTitle(d.Event), Title: d.Title, Content: d.Content,
				MerchantID: d.MerchantID, DeliveryID: d.ID, Data: data, At: s.now(),
			})
		})
		cancel()
		if safego.IsPanic(sendErr) {
			s.d.Logger.ErrorContext(ctx, "notice: 投递时发生 panic，已恢复", "id", d.ID, "kind", d.Kind, "err", sendErr)
			sendErr = failf("系统内部错误")
		}
	}
	now := s.now()
	if sendErr == nil {
		_ = store.NoticeReceiverTouch(wctx, s.d.Pool, r.ID, now, "")
		if _, err := store.NoticeDeliverySuccess(wctx, s.d.Pool, d.ID, now); err != nil {
			s.d.Logger.WarnContext(ctx, "notice: 记录投递成功失败", "id", d.ID, "err", err)
			return 0
		}
		return 1
	}
	msg := errText(sendErr)
	_ = store.NoticeReceiverTouch(wctx, s.d.Pool, r.ID, now, msg)
	if d.Attempts+1 >= MaxAttempts {
		if _, err := store.NoticeDeliveryAbandon(wctx, s.d.Pool, d.ID, now, msg); err != nil {
			return 0
		}
		return 3
	}
	if _, err := store.NoticeDeliveryRetry(wctx, s.d.Pool, d.ID, now, msg, now.Add(retryDelays[d.Attempts])); err != nil {
		return 0
	}
	return 2
}

func eventTitle(key string) string {
	if def := Event(key); def != nil {
		return def.Title
	}
	return key
}

// ---------------------------------------------------------------- 清理

// Cleanup 删除超过保留天数（notice_keep_days）的已分发事件与已结束投递记录，返回删除行数。
func (s *Service) Cleanup(ctx context.Context) (int64, error) {
	before := s.KeepBefore(ctx)
	a, err := store.NoticeEventsDeleteBefore(ctx, s.d.Pool, before)
	if err != nil {
		return a, err
	}
	b, err := store.NoticeDeliveriesDeleteBefore(ctx, s.d.Pool, before)
	return a + b, err
}

// KeepBefore 返回按保留天数计算的清理时间点（短信记录清理同样使用）。
func (s *Service) KeepBefore(ctx context.Context) time.Time {
	days := s.d.Conf.GetInt(ctx, sysconf.KeyNoticeKeepDays)
	if days < 7 {
		days = 7
	}
	return s.now().Add(-time.Duration(days) * 24 * time.Hour)
}
