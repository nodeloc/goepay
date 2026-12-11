package wxpayn

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
)

// maxShareReceivers 是单次分账请求允许的接收方数量上限（微信规则）。
const maxShareReceivers = 50

// receiverType 把统一的接收方类型映射为微信的取值。
func receiverType(r channel.PSReceiver) (string, error) {
	if r.Account == "" {
		return "", channel.NewError("", "分账接收方账号不能为空")
	}
	switch r.Type {
	case channel.PSMerchant:
		return "MERCHANT_ID", nil
	case channel.PSPersonalOpenID:
		return "PERSONAL_OPENID", nil
	}
	return "", channel.NewError("", "微信通道的分账接收方只能是商户号或个人 openid")
}

// 分账失败原因的中文说明；未收录的原样展示原因码。
var shareFailReasons = map[string]string{
	"ACCOUNT_ABNORMAL":                "分账接收账户异常",
	"NO_RELATION":                     "分账关系已解除",
	"RECEIVER_HIGH_RISK":              "高风险接收方",
	"RECEIVER_REAL_NAME_NOT_VERIFIED": "接收方未实名",
	"NO_AUTH":                         "分账权限已解除",
	"RECEIVER_RECEIPT_LIMIT":          "接收方已达收款限额",
	"PAYER_ACCOUNT_ABNORMAL":          "分出方账户异常",
	"INVALID_REQUEST":                 "描述参数设置失败",
}

// AddReceiver 添加分账接收方（/v3/profitsharing/receivers/add）。重复添加微信按成功处理。
// 接收方为商户号时 Name 必须是商户全称；为个人时 Name 可选，填写后微信会校验实名。姓名用平台公钥加密传输。
func (p *Plugin) AddReceiver(ctx context.Context, ch *channel.Channel, r channel.PSReceiver) error {
	typ, err := receiverType(r)
	if err != nil {
		return err
	}
	if typ == "MERCHANT_ID" && r.Name == "" {
		return channel.NewError("", "添加商户类型的分账接收方必须填写商户全称")
	}
	c, err := loadTradeConfig(ch)
	if err != nil {
		return err
	}
	body := c.withSub(map[string]any{
		"appid":         c.appID,
		"type":          typ,
		"account":       r.Account,
		"relation_type": chutil.FirstNonEmpty(strings.ToUpper(strings.TrimSpace(r.Relation)), "PARTNER"),
	})
	req := request{method: http.MethodPost, path: "/v3/profitsharing/receivers/add", body: body}
	if r.Name != "" {
		enc, serial, err := p.encryptField(ctx, c, r.Name)
		if err != nil {
			return err
		}
		body["name"], req.serial = enc, serial
	}
	return asChannelError("添加分账接收方失败：", p.call(ctx, c, req, nil))
}

// DeleteReceiver 删除分账接收方（/v3/profitsharing/receivers/delete）。
func (p *Plugin) DeleteReceiver(ctx context.Context, ch *channel.Channel, r channel.PSReceiver) error {
	typ, err := receiverType(r)
	if err != nil {
		return err
	}
	c, err := loadTradeConfig(ch)
	if err != nil {
		return err
	}
	body := c.withSub(map[string]any{"appid": c.appID, "type": typ, "account": r.Account})
	err = p.call(ctx, c, request{method: http.MethodPost, path: "/v3/profitsharing/receivers/delete", body: body}, nil)
	return asChannelError("删除分账接收方失败：", err)
}

// shareOrder 是请求分账与查询分账共用的应答。
type shareOrder struct {
	OrderID   string `json:"order_id"`
	State     string `json:"state"`
	Receivers []struct {
		Type       string `json:"type"`
		Account    string `json:"account"`
		Amount     int64  `json:"amount"`
		Result     string `json:"result"`
		FailReason string `json:"fail_reason"`
	} `json:"receivers"`
}

// result 汇总分账结果。解冻给分账方自己的那一行（账号等于本商户号；服务商模式下是子商户号）不计入。
func (o *shareOrder) result(mchID string) *channel.ProfitShareResult {
	res := &channel.ProfitShareResult{APIShareNo: o.OrderID}
	pending, failed := 0, 0
	for _, r := range o.Receivers {
		if r.Type == "MERCHANT_ID" && r.Account == mchID {
			continue
		}
		item := channel.PSShareResult{Account: r.Account}
		if amt, err := parseFen(r.Amount); err == nil {
			item.Amount = amt
		}
		switch r.Result {
		case "SUCCESS":
			item.Status = channel.StatusSuccess
		case "CLOSED":
			item.Status = channel.StatusFailed
			item.Msg = "分账失败"
			if r.FailReason != "" {
				item.Msg = "[" + r.FailReason + "]" + chutil.FirstNonEmpty(shareFailReasons[r.FailReason], "分账失败")
			}
			failed++
			res.Msg = chutil.FirstNonEmpty(res.Msg, item.Msg)
		default: // PENDING
			item.Status = channel.StatusProcessing
			pending++
		}
		res.Receivers = append(res.Receivers, item)
	}
	switch {
	case o.State != "FINISHED" || pending > 0:
		res.Status = channel.StatusProcessing
	case failed > 0 && failed == len(res.Receivers):
		res.Status = channel.StatusFailed
	default:
		res.Status = channel.StatusSuccess
	}
	return res
}

// ProfitShare 请求分账（/v3/profitsharing/orders），以 out_order_no=ShareNo 幂等。
// Finish 为 true 时带 unfreeze_unsplit，分账完成后剩余资金解冻给商户，该订单不能再分账。
//
// 分账是异步的：受理后通常为 PROCESSING，最终结果由 ProfitShareQuery 确认。
func (p *Plugin) ProfitShare(ctx context.Context, req *channel.ProfitShareRequest) (*channel.ProfitShareResult, error) {
	if req == nil || req.Order == nil || req.ShareNo == "" {
		return nil, channel.NewError("", "分账请求不完整")
	}
	if req.Order.APITradeNo == "" {
		return nil, channel.NewError("", "分账需要微信订单号")
	}
	if n := len(req.Receivers); n == 0 || n > maxShareReceivers {
		return nil, channel.NewError("", "分账接收方数量应为 1~50 个")
	}
	c, err := loadTradeConfig(req.Channel)
	if err != nil {
		return nil, err
	}
	r := request{method: http.MethodPost, path: "/v3/profitsharing/orders"}
	receivers := make([]map[string]any, 0, len(req.Receivers))
	for _, s := range req.Receivers {
		typ, err := receiverType(s.Receiver)
		if err != nil {
			return nil, err
		}
		if s.Amount <= 0 {
			return nil, channel.NewError("", "分账金额必须大于 0")
		}
		item := map[string]any{
			"type":        typ,
			"account":     s.Receiver.Account,
			"amount":      fen(s.Amount),
			"description": chutil.FirstNonEmpty(truncateRunes(s.Desc, 80), "订单分账"),
		}
		if typ == "PERSONAL_OPENID" && s.Receiver.Name != "" {
			// 个人接收方可附带姓名，微信会核对实名。
			enc, serial, err := p.encryptField(ctx, c, s.Receiver.Name)
			if err != nil {
				return nil, err
			}
			item["name"], r.serial = enc, serial
		}
		receivers = append(receivers, item)
	}
	r.body = c.withSub(map[string]any{
		"appid":            c.appID,
		"transaction_id":   req.Order.APITradeNo,
		"out_order_no":     req.ShareNo,
		"receivers":        receivers,
		"unfreeze_unsplit": req.Finish,
	})
	var out shareOrder
	if err := p.call(ctx, c, r, &out); err != nil {
		if ae := definiteFailure(err); ae != nil {
			return &channel.ProfitShareResult{Status: channel.StatusFailed, Msg: ae.Error()}, nil
		}
		return nil, err
	}
	return out.result(c.payeeMchID()), nil
}

// ProfitShareQuery 查询分账结果（/v3/profitsharing/orders/{out_order_no}）。
//
// 上游返回「分账单不存在」时不能当作失败（请求可能尚未落单），返回处理中并附说明，
// 调用方可用原 ShareNo、原参数再次调用 ProfitShare 确认。
func (p *Plugin) ProfitShareQuery(ctx context.Context, req *channel.ProfitShareRequest) (*channel.ProfitShareResult, error) {
	if req == nil || req.Order == nil || req.ShareNo == "" {
		return nil, channel.NewError("", "分账请求不完整")
	}
	if req.Order.APITradeNo == "" {
		return nil, channel.NewError("", "分账需要微信订单号")
	}
	c, err := loadTradeConfig(req.Channel)
	if err != nil {
		return nil, err
	}
	var out shareOrder
	err = p.call(ctx, c, request{
		method: http.MethodGet,
		path:   "/v3/profitsharing/orders/" + url.PathEscape(req.ShareNo),
		query:  c.subQuery(url.Values{"transaction_id": {req.Order.APITradeNo}}),
	}, &out)
	if err != nil {
		var ae *apiError
		if errors.As(err, &ae) && ae.notFound() {
			return &channel.ProfitShareResult{Status: channel.StatusProcessing,
				Msg: "微信查无此分账单，结果未知：请使用原单号重新发起或人工核实"}, nil
		}
		return nil, err
	}
	return out.result(c.payeeMchID()), nil
}

// ProfitShareReturn 分账回退（/v3/profitsharing/return-orders），以 out_return_no=ReturnNo 幂等。
// 只能从商户类型的接收方回退；分给个人的资金微信不支持回退。
// 处理中时用相同参数再次调用即可取得最新状态。
func (p *Plugin) ProfitShareReturn(ctx context.Context, req *channel.ProfitShareReturnRequest) (*channel.ProfitShareResult, error) {
	if req == nil || req.ReturnNo == "" || (req.ShareNo == "" && req.APIShareNo == "") {
		return nil, channel.NewError("", "分账回退请求不完整")
	}
	if req.Receiver.Type != channel.PSMerchant || req.Receiver.Account == "" {
		return nil, channel.NewError("", "微信只支持从商户类型的分账接收方回退，分给个人的资金无法回退")
	}
	if req.Amount <= 0 {
		return nil, channel.NewError("", "回退金额必须大于 0")
	}
	c, err := loadTradeConfig(req.Channel)
	if err != nil {
		return nil, err
	}
	body := c.withSub(map[string]any{
		"out_return_no": req.ReturnNo,
		"return_mchid":  req.Receiver.Account,
		"amount":        fen(req.Amount),
		"description":   chutil.FirstNonEmpty(truncateRunes(req.Desc, 80), "分账回退"),
	})
	if req.ShareNo != "" {
		body["out_order_no"] = req.ShareNo
	} else {
		body["order_id"] = req.APIShareNo
	}
	var out struct {
		ReturnID   string `json:"return_id"`
		Result     string `json:"result"`
		FailReason string `json:"fail_reason"`
	}
	if err := p.call(ctx, c, request{method: http.MethodPost, path: "/v3/profitsharing/return-orders", body: body}, &out); err != nil {
		if ae := definiteFailure(err); ae != nil {
			return &channel.ProfitShareResult{Status: channel.StatusFailed, Msg: ae.Error()}, nil
		}
		return nil, err
	}
	res := &channel.ProfitShareResult{APIShareNo: out.ReturnID}
	switch out.Result {
	case "SUCCESS":
		res.Status = channel.StatusSuccess
	case "PROCESSING":
		res.Status = channel.StatusProcessing
	case "FAILED":
		res.Status = channel.StatusFailed
		res.Msg = chutil.FirstNonEmpty(out.FailReason, "分账回退失败")
	default:
		return nil, &chutil.NetError{Err: errors.New("微信支付返回了未知的分账回退状态")}
	}
	return res, nil
}

// ProfitShareFinish 解冻剩余资金（/v3/profitsharing/orders/unfreeze），以 out_order_no=shareNo 幂等。
// 订单的冻结资金全部解冻给商户，之后不能再分账。
// 上游明确拒绝返回 *channel.Error；其它错误表示结果未知，可用相同 shareNo 重试。
func (p *Plugin) ProfitShareFinish(ctx context.Context, ch *channel.Channel, o *channel.Order, shareNo string) error {
	if o == nil || o.APITradeNo == "" || shareNo == "" {
		return channel.NewError("", "完结分账请求不完整")
	}
	c, err := loadTradeConfig(ch)
	if err != nil {
		return err
	}
	body := c.withSub(map[string]any{
		"transaction_id": o.APITradeNo,
		"out_order_no":   shareNo,
		"description":    "解冻全部剩余资金",
	})
	err = p.call(ctx, c, request{method: http.MethodPost, path: "/v3/profitsharing/orders/unfreeze", body: body}, nil)
	if ae := definiteFailure(err); ae != nil {
		return channel.NewError(ae.Code, "解冻剩余资金失败："+ae.Msg)
	}
	return err
}
