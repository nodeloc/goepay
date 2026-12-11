package notice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/store"
)

// 事件采集：后台任务按游标 / 时间窗扫描其它模块的表，把新近的状态变化登记为事件。只读这些表，不改它们的主流程。
//
//   - 结算结果、退款结果、实名审核结果：按完成时间扫描（游标 + 5 分钟回看，防止晚提交的事务漏采），
//     NOT EXISTS 去重，幂等键保证重复采集不产生重复事件；
//   - 代付结果：代付单没有「完成时间」，按创建时间扫描最近 3 天内已有结果的单子；
//   - 新投诉、登录、域名审核、待审核事项：按自增主键游标扫描（首次运行时把游标置为当前最大值，不补发历史）；
//   - 余额预警：扫描订阅了该事件的商户余额，跌破阈值时登记一次，回到阈值以上后重新生效；
//   - 通道连续失败：检查已启用通道最近 N 笔订单（不含 10 分钟内的新订单）是否全部未成功，同一通道 6 小时提醒一次。
//
// 首次运行时记录启动时间，时间窗类的扫描不早于该时间，避免上线时把历史数据一次性推送出去。

const (
	collectBatch    = 200
	collectLookback = 5 * time.Minute
	transferWindow  = 3 * 24 * time.Hour
	loginIPWindow   = 90 * 24 * time.Hour
	channelQuiet    = 10 * time.Minute
	channelRepeat   = 6 * time.Hour
)

// CollectStats 是一轮采集的结果。
type CollectStats struct {
	Events int `json:"events"`
}

// Collect 执行一轮事件采集。某一类采集失败不影响其它类，错误合并返回。
func (s *Service) Collect(ctx context.Context) (CollectStats, error) {
	var st CollectStats
	if !s.Open(ctx) {
		return st, nil
	}
	start, err := s.startTime(ctx)
	if err != nil {
		return st, err
	}
	var errs []error
	for _, c := range []struct {
		name string
		fn   func(context.Context, time.Time) (int, error)
	}{
		{"settle", s.collectSettlements},
		{"refund", s.collectRefunds},
		{"transfer", s.collectTransfers},
		{"realname", s.collectRealname},
		{"complaint", s.collectComplaints},
		{"audit", s.collectAudit},
		{"pending", s.collectPending},
		{"balance", s.collectBalances},
		{"channel", s.collectChannels},
	} {
		n, err := c.fn(ctx, start)
		st.Events += n
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", c.name, err))
		}
	}
	return st, errors.Join(errs...)
}

// ---------------------------------------------------------------- 游标

func (s *Service) startTime(ctx context.Context) (time.Time, error) {
	now := s.now()
	if _, err := store.NoticeStateSetNX(ctx, s.d.Pool, "collect:start", now.UTC().Format(time.RFC3339Nano)); err != nil {
		return time.Time{}, err
	}
	v, _, err := store.NoticeStateGet(ctx, s.d.Pool, "collect:start")
	if err != nil {
		return time.Time{}, err
	}
	t, err := time.Parse(time.RFC3339Nano, v)
	if err != nil {
		return now, nil
	}
	return t, nil
}

func (s *Service) timeCursor(ctx context.Context, key string, floor time.Time) (time.Time, error) {
	v, ok, err := store.NoticeStateGet(ctx, s.d.Pool, "cur:"+key)
	if err != nil {
		return floor, err
	}
	if ok {
		if t, err := time.Parse(time.RFC3339Nano, v); err == nil {
			if t = t.Add(-collectLookback); t.After(floor) {
				return t, nil
			}
		}
	}
	return floor, nil
}

func (s *Service) setTimeCursor(ctx context.Context, key string, t time.Time) error {
	return store.NoticeStateSet(ctx, s.d.Pool, "cur:"+key, t.UTC().Format(time.RFC3339Nano))
}

// idCursor 返回自增主键游标与当前最大值；首次运行时游标等于当前最大值（不补发历史）。
func (s *Service) idCursor(ctx context.Context, key, table string) (from, to int64, err error) {
	to, err = store.NoticeMaxID(ctx, s.d.Pool, table)
	if err != nil {
		return 0, 0, err
	}
	v, ok, err := store.NoticeStateGet(ctx, s.d.Pool, "id:"+key)
	if err != nil {
		return 0, 0, err
	}
	if !ok {
		return to, to, store.NoticeStateSet(ctx, s.d.Pool, "id:"+key, idStr(to))
	}
	from, _ = strconv.ParseInt(v, 10, 64)
	if from > to { // 表被清空或重建
		from = to
	}
	return from, to, nil
}

func (s *Service) setIDCursor(ctx context.Context, key string, id int64) error {
	return store.NoticeStateSet(ctx, s.d.Pool, "id:"+key, idStr(id))
}

func (s *Service) put(ctx context.Context, event string, merchantID int64, key string, payload map[string]string) (int, error) {
	ok, err := emit(ctx, s.d.Pool, event, merchantID, key, payload)
	if ok {
		return 1, err
	}
	return 0, err
}

// ---------------------------------------------------------------- 结算 / 退款 / 代付 / 实名

func (s *Service) collectSettlements(ctx context.Context, start time.Time) (int, error) {
	since, err := s.timeCursor(ctx, "settle", start)
	if err != nil {
		return 0, err
	}
	n := 0
	for range 5 {
		list, err := store.NoticeScanSettlements(ctx, s.d.Pool, since, collectBatch)
		if err != nil {
			return n, err
		}
		for _, st := range list {
			status := "已完成"
			if st.Status == model.SettleRejected {
				status = "被驳回"
			}
			at := s.now()
			if st.FinishedAt != nil {
				at = *st.FinishedAt
			}
			k, err := s.put(ctx, EventSettleResult, st.MerchantID, "settle:"+idStr(st.ID)+":"+strconv.Itoa(int(st.Status)), map[string]string{
				"settle_id": idStr(st.ID), "amount": st.Amount.String(), "fee": st.Fee.String(), "real_amount": st.RealAmount.String(),
				"account": maskAccount(st.Account), "status": status, "result": orDash(st.Result), "time": fmtTime(at),
			})
			if err != nil {
				return n, err
			}
			n += k
			since = at
		}
		if len(list) > 0 {
			if err := s.setTimeCursor(ctx, "settle", since); err != nil {
				return n, err
			}
		}
		if len(list) < collectBatch {
			break
		}
	}
	return n, nil
}

func (s *Service) collectRefunds(ctx context.Context, start time.Time) (int, error) {
	since, err := s.timeCursor(ctx, "refund", start)
	if err != nil {
		return 0, err
	}
	n := 0
	for range 5 {
		list, err := store.NoticeScanRefunds(ctx, s.d.Pool, since, collectBatch)
		if err != nil {
			return n, err
		}
		for _, rf := range list {
			status, reason := "成功", "-"
			if rf.Status == model.RefundFailed {
				status, reason = "失败", orDash(rf.ErrMsg)
			}
			at := s.now()
			if rf.FinishedAt != nil {
				at = *rf.FinishedAt
			}
			k, err := s.put(ctx, EventRefundResult, rf.MerchantID, "refund:"+rf.RefundNo, map[string]string{
				"refund_no": rf.RefundNo, "trade_no": rf.TradeNo, "out_trade_no": rf.OutTradeNo, "name": rf.OrderName,
				"amount": rf.Amount.String(), "status": status, "reason": reason, "time": fmtTime(at),
			})
			if err != nil {
				return n, err
			}
			n += k
			since = at
		}
		if len(list) > 0 {
			if err := s.setTimeCursor(ctx, "refund", since); err != nil {
				return n, err
			}
		}
		if len(list) < collectBatch {
			break
		}
	}
	return n, nil
}

func (s *Service) collectTransfers(ctx context.Context, start time.Time) (int, error) {
	since := s.now().Add(-transferWindow)
	if start.After(since) {
		since = start
	}
	n := 0
	for range 5 {
		list, err := store.NoticeScanTransfers(ctx, s.d.Pool, since, collectBatch)
		if err != nil {
			return n, err
		}
		for _, t := range list {
			status := "成功"
			if t.Status == model.TransferFailed {
				status = "失败"
			}
			at := s.now()
			if t.PaidAt != nil {
				at = *t.PaidAt
			}
			k, err := s.put(ctx, EventTransferResult, t.MerchantID, "transfer:"+t.BizNo, map[string]string{
				"biz_no": t.BizNo, "out_biz_no": orDash(t.OutBizNo), "amount": t.Amount.String(), "account": maskAccount(t.Account),
				"name": maskName(t.Name), "status": status, "result": orDash(t.Result), "time": fmtTime(at),
			})
			if err != nil {
				return n, err
			}
			n += k
		}
		if len(list) < collectBatch {
			break
		}
	}
	return n, nil
}

func (s *Service) collectRealname(ctx context.Context, start time.Time) (int, error) {
	since, err := s.timeCursor(ctx, "realname", start)
	if err != nil {
		return 0, err
	}
	list, err := store.NoticeScanRealname(ctx, s.d.Pool, since, collectBatch)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, a := range list {
		status, reason := "通过", "-"
		if a.Status == model.RealnameRejected {
			status, reason = "未通过", orDash(a.Reason)
		}
		at := s.now()
		if a.ReviewedAt != nil {
			at = *a.ReviewedAt
		}
		k, err := s.put(ctx, EventRealnameReview, a.MerchantID, "realname:"+idStr(a.ID)+":"+strconv.Itoa(int(a.Status)), map[string]string{
			"status": status, "reason": reason, "time": fmtTime(at),
		})
		if err != nil {
			return n, err
		}
		n += k
		since = at
	}
	if len(list) > 0 {
		return n, s.setTimeCursor(ctx, "realname", since)
	}
	return n, nil
}

// ---------------------------------------------------------------- 投诉 / 审计（登录、域名审核）

func (s *Service) collectComplaints(ctx context.Context, _ time.Time) (int, error) {
	from, to, err := s.idCursor(ctx, "complaint", "complaints")
	if err != nil || from >= to {
		return 0, err
	}
	list, err := store.NoticeScanComplaints(ctx, s.d.Pool, from, to, collectBatch)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, c := range list {
		payload := map[string]string{
			"complaint_id": idStr(c.ID), "trade_no": orDash(c.TradeNo), "title": orDash(c.Title), "kind": orDash(c.Kind),
			"amount": c.Amount.String(), "time": fmtTime(c.CreatedAt), "order_merchant_id": idStr(c.MerchantID),
		}
		if c.MerchantID > 0 {
			k, err := s.put(ctx, EventComplaintNew, c.MerchantID, "complaint:"+idStr(c.ID), payload)
			if err != nil {
				return n, err
			}
			n += k
		}
		k, err := s.put(ctx, EventAdminComplaint, 0, "admin_complaint:"+idStr(c.ID), payload)
		if err != nil {
			return n, err
		}
		n += k
		from = c.ID
	}
	if len(list) < collectBatch {
		from = to
	}
	return n, s.setIDCursor(ctx, "complaint", from)
}

// 审计动作：商户登录（auth.ActionLogin）、后台审核域名（admin 包的 domain.review）。
const (
	auditLogin        = "login"
	auditDomainReview = "domain.review"
)

func (s *Service) collectAudit(ctx context.Context, _ time.Time) (int, error) {
	from, to, err := s.idCursor(ctx, "audit", "audit_logs")
	if err != nil || from >= to {
		return 0, err
	}
	n := 0
	for range 5 {
		list, err := store.NoticeScanAudit(ctx, s.d.Pool, from, to, []string{auditLogin, auditDomainReview}, collectBatch)
		if err != nil {
			return n, err
		}
		for _, a := range list {
			k, err := s.auditEvent(ctx, &a)
			if err != nil {
				return n, err
			}
			n += k
			from = a.ID
		}
		if len(list) < collectBatch {
			from = to
			break
		}
	}
	return n, s.setIDCursor(ctx, "audit", from)
}

func (s *Service) auditEvent(ctx context.Context, a *model.AuditLog) (int, error) {
	switch a.Action {
	case auditLogin:
		if a.ActorType != model.ActorMerchant || a.ActorID <= 0 {
			return 0, nil
		}
		// 登录量大：只为订阅了登录提醒的商户登记事件；「仅新 IP」在分发时判断
		if s.subscribed(ctx, a.ActorID, EventLogin) == nil {
			return 0, nil
		}
		var d struct {
			Method string `json:"method"`
		}
		_ = json.Unmarshal(a.Detail, &d)
		return s.put(ctx, EventLogin, a.ActorID, "login:"+idStr(a.ID), map[string]string{
			"ip": orDash(a.IP), "method": loginMethodName(d.Method), "account": maskAccount(a.Target),
			"time": fmtTime(a.CreatedAt), "audit_id": idStr(a.ID),
		})
	case auditDomainReview:
		if a.ActorType != model.ActorAdmin {
			return 0, nil
		}
		var d struct {
			MerchantID int64  `json:"merchant_id"`
			Domain     string `json:"domain"`
			Status     int16  `json:"status"`
		}
		if json.Unmarshal(a.Detail, &d) != nil || d.MerchantID <= 0 {
			return 0, nil
		}
		status := ""
		switch d.Status {
		case model.DomainApproved:
			status = "通过"
		case model.DomainRejected:
			status = "未通过"
		default:
			return 0, nil
		}
		return s.put(ctx, EventDomainReview, d.MerchantID, "domain:"+idStr(a.ID), map[string]string{
			"domain": d.Domain, "status": status, "time": fmtTime(a.CreatedAt),
		})
	}
	return 0, nil
}

func loginMethodName(m string) string {
	switch m {
	case "password", "":
		return "账号密码"
	case "key":
		return "商户密钥"
	case "sms":
		return "短信验证码"
	case "wechat":
		return "微信"
	case "alipay":
		return "支付宝"
	case "impersonate":
		return "管理员代登录"
	}
	return m
}

// ---------------------------------------------------------------- 待审核事项（平台）

func (s *Service) collectPending(ctx context.Context, _ time.Time) (int, error) {
	type src struct {
		key, table string
		count      func(from, to int64) (int, error)
	}
	srcs := []src{
		{"pending_merchant", "merchants", func(from, to int64) (int, error) {
			l, err := store.NoticeScanPendingMerchants(ctx, s.d.Pool, from, to, 1000)
			return len(l), err
		}},
		{"pending_domain", "merchant_domains", func(from, to int64) (int, error) {
			l, err := store.NoticeScanPendingDomains(ctx, s.d.Pool, from, to, 1000)
			return len(l), err
		}},
		{"pending_settle", "settlements", func(from, to int64) (int, error) {
			l, err := store.NoticeScanSettleApplies(ctx, s.d.Pool, from, to, 1000)
			return len(l), err
		}},
		{"pending_realname", "realname_applications", func(from, to int64) (int, error) {
			l, err := store.NoticeScanPendingRealname(ctx, s.d.Pool, from, to, 1000)
			return len(l), err
		}},
	}
	counts := make([]int, len(srcs))
	tos := make([]int64, len(srcs))
	total := 0
	for i, c := range srcs {
		from, to, err := s.idCursor(ctx, c.key, c.table)
		if err != nil {
			return 0, err
		}
		tos[i] = to
		if from < to {
			if counts[i], err = c.count(from, to); err != nil {
				return 0, err
			}
			total += counts[i]
		}
	}
	n := 0
	if total > 0 && s.subscribed(ctx, 0, EventAdminPending) != nil {
		key := "pending:" + idStr(tos[0]) + ":" + idStr(tos[1]) + ":" + idStr(tos[2]) + ":" + idStr(tos[3])
		k, err := s.put(ctx, EventAdminPending, 0, key, map[string]string{
			"merchants": strconv.Itoa(counts[0]), "domains": strconv.Itoa(counts[1]), "settles": strconv.Itoa(counts[2]),
			"realnames": strconv.Itoa(counts[3]), "total": strconv.Itoa(total), "time": fmtTime(s.now()),
		})
		if err != nil {
			return 0, err
		}
		n = k
	}
	for i, c := range srcs {
		if err := s.setIDCursor(ctx, c.key, tos[i]); err != nil {
			return n, err
		}
	}
	return n, nil
}

// ---------------------------------------------------------------- 余额预警

func (s *Service) collectBalances(ctx context.Context, _ time.Time) (int, error) {
	rows, err := store.NoticeScanBalances(ctx, s.d.Pool, EventBalanceLow)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, r := range rows {
		threshold := paramAmount(parseParams(r.Params), ParamThreshold)
		if threshold <= 0 {
			continue
		}
		key := "bal:" + idStr(r.MerchantID)
		if r.Balance >= threshold {
			if _, err := store.NoticeStateDelete(ctx, s.d.Pool, key); err != nil {
				return n, err
			}
			continue
		}
		armed, err := store.NoticeStateSetNX(ctx, s.d.Pool, key, r.Balance.String())
		if err != nil {
			return n, err
		}
		if !armed {
			continue // 已提醒过，等余额回到阈值以上再重新生效
		}
		now := s.now()
		k, err := s.put(ctx, EventBalanceLow, r.MerchantID, "balance:"+idStr(r.MerchantID)+":"+strconv.FormatInt(now.UnixNano(), 10), map[string]string{
			"balance": r.Balance.String(), "threshold": threshold.String(), "time": fmtTime(now),
		})
		if err != nil {
			return n, err
		}
		n += k
	}
	return n, nil
}

// ---------------------------------------------------------------- 通道连续失败（平台）

func (s *Service) collectChannels(ctx context.Context, _ time.Time) (int, error) {
	p := s.subscribed(ctx, 0, EventAdminChannelFail)
	if p == nil {
		return 0, nil
	}
	count, _ := strconv.Atoi(p[ParamCount])
	if count < 5 {
		count = 20
	}
	chans, err := store.NoticeActiveChannels(ctx, s.d.Pool)
	if err != nil {
		return 0, err
	}
	now := s.now()
	n := 0
	for _, ch := range chans {
		sts, err := store.NoticeChannelRecentStatuses(ctx, s.d.Pool, ch.ID, now.Add(-24*time.Hour), now.Add(-channelQuiet), count)
		if err != nil {
			return n, err
		}
		if len(sts) < count || anyPaid(sts) {
			continue
		}
		key := "chfail:" + idStr(ch.ID)
		if v, ok, err := store.NoticeStateGet(ctx, s.d.Pool, key); err != nil {
			return n, err
		} else if ok {
			if last, err := time.Parse(time.RFC3339, v); err == nil && now.Sub(last) < channelRepeat {
				continue
			}
		}
		if err := store.NoticeStateSet(ctx, s.d.Pool, key, now.UTC().Format(time.RFC3339)); err != nil {
			return n, err
		}
		k, err := s.put(ctx, EventAdminChannelFail, 0, key+":"+strconv.FormatInt(now.Unix(), 10), map[string]string{
			"channel_id": idStr(ch.ID), "channel": ch.Name, "count": strconv.Itoa(count), "time": fmtTime(now),
		})
		if err != nil {
			return n, err
		}
		n += k
	}
	return n, nil
}

func anyPaid(sts []int16) bool {
	for _, st := range sts {
		if st != model.OrderUnpaid {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------- 小工具

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// maskAccount 遮挡收款账号 / 登录账号：保留前 3 位与后 4 位（邮箱保留域名）。
func maskAccount(s string) string {
	r := []rune(s)
	switch {
	case len(r) == 0:
		return "-"
	case len(r) <= 4:
		return "****"
	case len(r) <= 8:
		return string(r[:1]) + "****" + string(r[len(r)-2:])
	}
	return string(r[:3]) + "****" + string(r[len(r)-4:])
}

// maskName 遮挡姓名：只保留最后一个字。
func maskName(s string) string {
	r := []rune(s)
	if len(r) <= 1 {
		return orDash(s)
	}
	return "*" + string(r[len(r)-1:])
}
