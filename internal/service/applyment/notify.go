package applyment

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	ap "github.com/nodeloc/goepay/internal/applyment"
	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/store"
)

func textAck(status int, msg string) channel.Ack {
	return channel.Ack{Status: status, ContentType: "text/plain; charset=utf-8", Body: []byte(msg)}
}

// Notify 处理 /applyment/notify/{apply_channel_id} 收到的上游回调：交给插件验签解析，
// 把管控通知写入 mch_risks，把授权结果写回对应的申请。返回需要原样输出的应答。
func (s *Service) Notify(ctx context.Context, applyChannelID int64, req *channel.NotifyRequest) channel.Ack {
	ac, err := store.ApplyChannelGet(ctx, s.d.Pool, applyChannelID)
	if err != nil {
		return textAck(http.StatusNotFound, "not found")
	}
	p, ok := ap.Get(ac.Plugin)
	if !ok {
		return textAck(http.StatusNotFound, "not found")
	}
	n, ok := p.(ap.Notifier)
	if !ok {
		return textAck(http.StatusNotFound, "not found")
	}
	env, err := s.env(ctx, ac)
	if err != nil {
		return textAck(http.StatusInternalServerError, "fail")
	}
	var grant *stateGrant
	env.CheckState = func(state string) (string, bool) {
		if grant = s.takeState(ctx, state); grant == nil {
			return "", false
		}
		return grant.ApplyNo, true
	}
	req.Channel = env.Channel
	res, err := n.Notify(ctx, env, req)
	if err != nil {
		// 只记录原因，不记录报文（可能含敏感信息）
		s.d.Logger.WarnContext(ctx, "applyment: 回调处理失败", "apply_channel_id", ac.ID, "plugin", ac.Plugin, "err", err.Error())
		if res != nil {
			return res.Ack
		}
		return textAck(http.StatusBadRequest, "fail")
	}
	channel.MarkVerified(ctx) // 验签通过：不计入入口的「验签失败」限流
	for _, r := range res.Risks {
		if err := s.saveRisk(ctx, ac, r); err != nil {
			s.d.Logger.ErrorContext(ctx, "applyment: 保存管控记录失败", "apply_channel_id", ac.ID, "err", err.Error())
			return textAck(http.StatusInternalServerError, "fail") // 让上游重试
		}
	}
	if res.ApplyNo != "" && res.Update != nil {
		if err := s.applyCallback(ctx, ac, grant, res.ApplyNo, res.Update); err != nil {
			s.d.Logger.ErrorContext(ctx, "applyment: 回调更新申请失败", "apply_channel_id", ac.ID, "apply_no", res.ApplyNo, "err", err.Error())
			msg := "授权结果没有保存成功，请回到商户中心重新发起授权"
			if be, ok := model.AsBizError(err); ok {
				msg = be.Msg
			}
			if res.Reject != nil {
				return res.Reject(msg)
			}
			return textAck(http.StatusInternalServerError, "fail")
		}
	}
	return res.Ack
}

// 授权回调的审计动作名。
const (
	ActionAuthorized   = "applyment.authorized"
	ActionAuthRejected = "applyment.authorize_rejected"
)

// applyCallback 把授权回调的结果写回申请。申请必须属于同一进件渠道，grant 是本次核销的 state。
//
// 授权结果决定货款进谁的账户，所以在锁住申请的同一事务里再核对：归属没有变过、已完成的申请必须是明确发起的重新授权、
// 收款账号（SubMchID）确定之后不能换成另一个。成功与拒绝都写审计；审计写不进去时结果也不生效。
func (s *Service) applyCallback(ctx context.Context, ac *model.ApplyChannel, grant *stateGrant, applyNo string, res *ap.Result) error {
	a, err := store.ApplyMerchantGetByNo(ctx, s.d.Pool, applyNo)
	if err != nil {
		return err
	}
	if a.ApplyChannelID != ac.ID {
		return errors.New("申请不属于该进件渠道")
	}
	if grant == nil || grant.ApplyNo != applyNo {
		return errors.New("回调没有有效的授权标识")
	}
	audit := func(q db.Querier, cur *model.ApplyMerchant, action, reason string) error {
		d := map[string]any{"apply_no": cur.ApplyNo, "merchant_id": cur.MerchantID, "status": cur.Status, "reauthorize": grant.Reauth,
			"account_from": cur.SubMchID, "account_to": res.SubMchID, "issued_by_type": grant.ActorType, "issued_by": grant.ActorID}
		if reason != "" {
			d["reason"] = reason
		}
		raw, err := json.Marshal(d)
		if err != nil {
			return err
		}
		return store.AuditInsert(ctx, q, &model.AuditLog{ActorType: model.ActorSystem, Action: action,
			Target: strconv.FormatInt(cur.ID, 10), Detail: raw})
	}
	_, err = s.applyGuarded(ctx, a.ID, res, false, func(tx pgx.Tx, cur *model.ApplyMerchant) error {
		if err := callbackAllowed(cur, grant, res); err != nil {
			return err
		}
		return audit(tx, cur, ActionAuthorized, "")
	})
	if be, ok := model.AsBizError(err); ok {
		if aerr := audit(s.d.Pool, a, ActionAuthRejected, be.Msg); aerr != nil {
			s.d.Logger.ErrorContext(ctx, "applyment: 写入审计日志失败", "action", ActionAuthRejected, "apply_id", a.ID, "err", aerr.Error())
		}
	}
	return err
}

// callbackAllowed 判断授权结果能否写入申请。
func callbackAllowed(cur *model.ApplyMerchant, grant *stateGrant, res *ap.Result) error {
	if cur.MerchantID != grant.MerchantID {
		return model.Rejected("申请已转给其它商户，请重新获取授权链接")
	}
	switch cur.Status {
	case model.ApplyAuditing, model.ApplyToConfirm, model.ApplyToSign:
	case model.ApplyFinished:
		if !grant.Reauth {
			return model.Rejected("该申请已完成授权；需要更换授权时，请在详情页点击「重新授权」")
		}
	default:
		// 已冻结 / 已取消的申请需后台先改回待签约，再由商户重新获取链接
		return model.Rejected("申请当前状态不能授权，请联系平台")
	}
	if cur.SubMchID != "" && res.SubMchID != cur.SubMchID {
		return model.Rejected("本次授权的账号与原来的不一致，请使用原账号授权；确需更换收款账号请重新提交进件申请")
	}
	return nil
}

// saveRisk 写入一条管控记录：按子商户号匹配平台商户，原文加密保存。
func (s *Service) saveRisk(ctx context.Context, ac *model.ApplyChannel, r ap.Risk) error {
	rec := &model.MchRisk{
		ChannelID: ac.ID, SubMchID: truncate(r.SubMchID, 64), MchName: truncate(r.MchName, 150), ThirdID: truncate(r.ThirdID, 100),
		RiskType: truncate(r.RiskType, 100), RiskDesc: truncate(r.RiskDesc, 500), PunishType: truncate(r.PunishType, 255),
		PunishDesc: truncate(r.PunishDesc, 500), RecoverWay: truncate(r.RecoverWay, 200), RecoverURL: truncate(r.RecoverURL, 300),
		Status: model.MchRiskOpen,
	}
	if !strings.HasPrefix(rec.RecoverURL, "https://") && !strings.HasPrefix(rec.RecoverURL, "http://") {
		rec.RecoverURL = ""
	}
	if r.PunishAt != "" {
		if t, err := time.Parse(time.RFC3339, r.PunishAt); err == nil {
			rec.PunishAt = &t
		}
	}
	if r.SubMchID != "" {
		if a, err := store.ApplyMerchantBySubMchID(ctx, s.d.Pool, ac.ID, r.SubMchID); err == nil {
			rec.MerchantID = a.MerchantID
		}
	}
	if len(r.Raw) > 0 {
		raw := r.Raw
		if len(raw) > 64<<10 {
			raw = raw[:64<<10]
		}
		sealed, err := s.d.Secret.Seal(string(raw))
		if err != nil {
			return err
		}
		rec.Raw = sealed
	}
	_, _, err := store.MchRiskUpsert(ctx, s.d.Pool, rec)
	return err
}

// SetRiskStatus 修改管控记录的处理状态。
func (s *Service) SetRiskStatus(ctx context.Context, id int64, status int16) (*model.MchRisk, error) {
	if status != model.MchRiskOpen && status != model.MchRiskResolved {
		return nil, model.BadRequest("状态取值不正确")
	}
	ok, err := store.MchRiskSetStatus(ctx, s.d.Pool, id, status)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, model.NotFound("管控记录不存在")
	}
	return store.MchRiskGet(ctx, s.d.Pool, id)
}

// ---------------------------------------------------------------- 刷新任务

// RefreshStats 是一轮刷新的统计。
type RefreshStats struct {
	Total, Changed, Failed int
}

// RunRefresh 刷新处于审核中 / 待验证 / 待签约、或提交结果未知的申请（对应定时任务 applyment_refresh）。
// 刚提交（2 分钟内有更新）的跳过，避开仍在处理中的请求；同一张申请两次刷新至少间隔 interval。
func (s *Service) RunRefresh(ctx context.Context, interval time.Duration, limit int) (RefreshStats, error) {
	var st RefreshStats
	now := s.d.Now()
	rows, err := store.ApplyMerchantsDue(ctx, s.d.Pool, now.Add(-2*time.Minute), now.Add(-interval), limit)
	if err != nil {
		return st, err
	}
	for i := range rows {
		if ctx.Err() != nil {
			return st, ctx.Err()
		}
		st.Total++
		before := rows[i].Status
		row, err := s.query(ctx, &rows[i])
		_ = store.ApplyMerchantTouchRefresh(ctx, s.d.Pool, rows[i].ID, now)
		if err != nil {
			st.Failed++
			s.d.Logger.WarnContext(ctx, "applyment: 刷新进度失败", "apply_id", rows[i].ID, "err", err.Error())
			continue
		}
		if row.Status != before || row.Submitting != rows[i].Submitting {
			st.Changed++
		}
	}
	return st, nil
}
