package profitshare

import (
	"context"
	"errors"
	"time"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/store"
)

// JobStats 是一轮任务的处理结果。
type JobStats struct {
	Total  int // 本轮取到的条数
	Done   int // 有了结论（成功 / 失败 / 已解冻……）
	Failed int // 处理出错（数据库错误、通道不可用等），下一轮重试
}

// RunDue 发起到期的待分账单（任务 ps_submit）。
func (s *Service) RunDue(ctx context.Context, limit int) (JobStats, error) {
	var st JobStats
	nos, err := store.PSOrdersDue(ctx, s.d.Pool, s.now(), limit)
	if err != nil {
		return st, err
	}
	st.Total = len(nos)
	for _, no := range nos {
		if ctx.Err() != nil {
			return st, ctx.Err()
		}
		ps, err := s.Submit(ctx, no, false, "")
		switch {
		case err == nil && ps != nil && ps.Status != model.PSProcessing && ps.Status != model.PSPending:
			st.Done++
		case err != nil && isBizFailure(err):
			st.Done++ // 上游明确失败：分账单已置失败，等人工处理
		case err != nil:
			st.Failed++
			s.d.Logger.ErrorContext(ctx, "profitshare: 发起分账出错", "share_no", no, "err", err)
		}
	}
	return st, nil
}

// isBizFailure 判断错误是否只是「业务上的明确结论」（已记录在分账单上），而不是需要重试的系统错误。
func isBizFailure(err error) bool {
	_, ok := model.AsBizError(err)
	return ok
}

// RunQuery 查询处理中的分账单、同步处理中的回退单、重试待解冻的资金（任务 ps_query）。
// minAge：发起后至少过多久才查询；同一张单两次查询之间至少间隔 minAge。
func (s *Service) RunQuery(ctx context.Context, minAge time.Duration, limit int) (JobStats, error) {
	var st JobStats
	now := s.now()
	nos, err := store.PSOrdersProcessing(ctx, s.d.Pool, now.Add(-minAge), now.Add(-minAge), limit)
	if err != nil {
		return st, err
	}
	for _, no := range nos {
		if ctx.Err() != nil {
			return st, ctx.Err()
		}
		st.Total++
		ps, err := s.Query(ctx, no)
		switch {
		case err != nil:
			st.Failed++
			s.d.Logger.WarnContext(ctx, "profitshare: 查询分账出错", "share_no", no, "err", err)
		case ps.Status != model.PSProcessing:
			st.Done++
		}
	}
	rets, err := store.PSReturnsProcessing(ctx, s.d.Pool, now.Add(-minAge), limit)
	if err != nil {
		return st, err
	}
	for _, no := range rets {
		if ctx.Err() != nil {
			return st, ctx.Err()
		}
		st.Total++
		r, err := s.SyncReturn(ctx, no)
		switch {
		case err != nil:
			st.Failed++
			s.d.Logger.WarnContext(ctx, "profitshare: 同步分账回退出错", "return_no", no, "err", err)
		case r.Status != model.PSReturnProcessing:
			st.Done++
		}
	}
	fins, err := store.PSOrdersFinishPending(ctx, s.d.Pool, now.Add(-minAge), limit)
	if err != nil {
		return st, err
	}
	for _, no := range fins {
		if ctx.Err() != nil {
			return st, ctx.Err()
		}
		st.Total++
		ps, err := s.Finish(ctx, no, false)
		switch {
		case err != nil:
			st.Failed++
			s.d.Logger.WarnContext(ctx, "profitshare: 解冻剩余资金出错", "share_no", no, "err", err)
		case ps.FinishStatus != model.PSFinishPending:
			st.Done++
		}
	}
	return st, nil
}

// RunAlarm 对长时间没有结果的分账单与回退单记风控事件（任务 ps_alarm），每张单只告警一次。
func (s *Service) RunAlarm(ctx context.Context, limit int) (int, error) {
	now := s.now()
	before := now.Add(-s.alarmAfter(ctx))
	n := 0
	list, err := store.PSOrdersStuck(ctx, s.d.Pool, before, limit)
	if err != nil {
		return n, err
	}
	for _, ps := range list {
		hit, err := store.PSOrderMarkAlarmed(ctx, s.d.Pool, ps.ShareNo, now)
		if err != nil {
			return n, err
		}
		if !hit {
			continue
		}
		what := "分账" + model.PSStatusName(ps.Status)
		if ps.FinishStatus == model.PSFinishPending || ps.FinishStatus == model.PSFinishFailed {
			what = "剩余资金" + model.PSFinishStatusName(ps.FinishStatus)
		}
		s.riskRecord(ctx, ps.MerchantID, model.RiskPSStuck, "分账单 "+ps.ShareNo+"（订单 "+ps.TradeNo+"）长时间处于「"+what+"」，请人工处理")
		n++
	}
	rets, err := store.PSReturnsStuck(ctx, s.d.Pool, before, limit)
	if err != nil {
		return n, err
	}
	for _, r := range rets {
		if _, err := store.PSReturnUpdate(ctx, s.d.Pool, r.ReturnNo, store.Fields{"alarmed_at": now}); err != nil {
			return n, err
		}
		s.riskRecord(ctx, r.MerchantID, model.RiskPSStuck, "分账回退 "+r.ReturnNo+"（订单 "+r.TradeNo+"）长时间处理中，请人工处理")
		n++
	}
	return n, nil
}

// errNotFound 把 store.ErrNotFound 换成可展示的 404。
func errNotFound(err error, msg string) error {
	if errors.Is(err, store.ErrNotFound) {
		return model.NotFound("%s", msg)
	}
	return err
}
