package wxpaysp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/nodeloc/goepay/internal/applyment"
	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/wxpayn"
)

const pathViolation = "/v3/merchant-risk-manage/violation-notifications"

// violation 是商户违规通知解密后的内容。
type violation struct {
	SubMchID          string `json:"sub_mchid"`
	CompanyName       string `json:"company_name"`
	RecordID          string `json:"record_id"`
	PunishPlan        string `json:"punish_plan"`
	PunishTime        string `json:"punish_time"`
	PunishDescription string `json:"punish_description"`
	RiskType          string `json:"risk_type"`
	RiskDescription   string `json:"risk_description"`
}

// Notify 处理微信支付推送的商户违规通知（event_type 以 VIOLATION. 开头）：验签 → 解密 → 转成管控记录。
// 其它类型的事件验签通过后直接应答成功，不做处理。
func (p *Plugin) Notify(ctx context.Context, env *applyment.Env, req *channel.NotifyRequest) (*applyment.NotifyResult, error) {
	fail := func(status int, msg string, err error) (*applyment.NotifyResult, error) {
		return &applyment.NotifyResult{Ack: wxpayn.NotifyAck(status, msg)}, err
	}
	if req == nil || req.Method != http.MethodPost {
		return fail(http.StatusMethodNotAllowed, "不支持的请求", errors.New("wxpaysp: 只接受 POST 回调"))
	}
	api, err := p.api(env)
	if err != nil {
		return fail(http.StatusInternalServerError, "配置错误", err)
	}
	ev, err := api.ParseNotify(ctx, req.Header, req.Body)
	if err != nil {
		return fail(http.StatusUnauthorized, "验签失败", errors.New("wxpaysp: "+err.Error()))
	}
	res := &applyment.NotifyResult{Ack: wxpayn.NotifyAck(http.StatusOK, "成功")}
	if !strings.HasPrefix(ev.EventType, "VIOLATION.") {
		return res, nil
	}
	var v violation
	if err := json.Unmarshal(ev.Plain, &v); err != nil {
		return fail(http.StatusBadRequest, "通知内容格式错误", errors.New("wxpaysp: 违规通知内容格式错误"))
	}
	risk := applyment.Risk{
		ThirdID: chooseNonEmpty(v.RecordID, ev.ID), SubMchID: v.SubMchID, MchName: v.CompanyName,
		RiskType: v.RiskType, RiskDesc: v.RiskDescription, PunishType: v.PunishPlan, PunishDesc: v.PunishDescription,
		Raw: ev.Plain,
	}
	if t, err := time.Parse(time.RFC3339, v.PunishTime); err == nil {
		risk.PunishAt = t.Format(time.RFC3339)
	}
	if risk.ThirdID == "" {
		return fail(http.StatusBadRequest, "缺少通知ID", errors.New("wxpaysp: 违规通知缺少 record_id"))
	}
	res.Risks = []applyment.Risk{risk}
	return res, nil
}

// ChannelActions 返回渠道级操作。
func (p *Plugin) ChannelActions() []applyment.ChannelAction {
	return []applyment.ChannelAction{{Key: "violation_notify", Label: "登记违规通知地址",
		Confirm: "将把本进件渠道的回调地址登记为服务商的商户违规通知地址（会覆盖已登记的地址），是否继续？"}}
}

// RunChannelAction 执行渠道级操作：登记（或更新）商户违规通知回调地址。
func (p *Plugin) RunChannelAction(ctx context.Context, env *applyment.Env, key string) (string, error) {
	if key != "violation_notify" {
		return "", channel.NewError("", "不支持的操作")
	}
	if !strings.HasPrefix(env.NotifyURL, "https://") {
		return "", channel.NewError("", "微信支付要求回调地址为 https，请先在系统设置中把站点地址设为 https")
	}
	api, err := p.api(env)
	if err != nil {
		return "", err
	}
	var cur struct {
		NotifyURL string `json:"notify_url"`
	}
	method := http.MethodPost
	if err := api.Call(ctx, http.MethodGet, pathViolation, nil, nil, "", &cur); err == nil && cur.NotifyURL != "" {
		if cur.NotifyURL == env.NotifyURL {
			return "违规通知地址已是当前地址，无需修改", nil
		}
		method = http.MethodPut
	} else if err != nil && !wxpayn.IsNotFound(err) {
		return "", dictErr(err)
	}
	if err := api.Call(ctx, method, pathViolation, nil, map[string]string{"notify_url": env.NotifyURL}, "", nil); err != nil {
		return "", dictErr(err)
	}
	return "已登记违规通知地址：" + env.NotifyURL, nil
}
