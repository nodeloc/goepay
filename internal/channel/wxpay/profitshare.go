package wxpay

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
	"github.com/nodeloc/goepay/internal/money"
)

// 分账系列接口（APIv2）的共同点：签名必须用 HMAC-SHA256；涉及资金划转的接口（请求分账、回退、完结）
// 还需要双向 TLS（API 证书）。接收方与分账明细以 JSON 字符串的形式放在 XML 字段里。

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
}

func failText(reason, def string) string {
	if reason == "" {
		return def
	}
	return "[" + reason + "]" + chutil.FirstNonEmpty(shareFailReasons[reason], def)
}

// marshalJSON 序列化嵌在 XML 字段里的 JSON：不转义中文与 HTML 字符。
func marshalJSON(v any) (string, error) {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimRight(b.String(), "\n"), nil
}

// receiverCall 调用添加 / 删除接收方接口。
func (p *Plugin) receiverCall(ctx context.Context, ch *channel.Channel, path, prefix string, receiver map[string]string) error {
	c, err := loadConfig(ch)
	if err != nil {
		return err
	}
	js, err := marshalJSON(receiver)
	if err != nil {
		return err
	}
	params := c.trade("")
	params["receiver"] = js
	_, err = p.call(ctx, c, path, params, callOpt{hmac: true})
	return asChannelError(prefix, err)
}

// AddReceiver 添加分账接收方（/pay/profitsharingaddreceiver）。重复添加微信按成功处理。
// 接收方为商户号时 Name 必须是商户全称；为个人时 Name 可选，填写后微信会校验实名。
func (p *Plugin) AddReceiver(ctx context.Context, ch *channel.Channel, r channel.PSReceiver) error {
	typ, err := receiverType(r)
	if err != nil {
		return err
	}
	if typ == "MERCHANT_ID" && r.Name == "" {
		return channel.NewError("", "添加商户类型的分账接收方必须填写商户全称")
	}
	receiver := map[string]string{
		"type":          typ,
		"account":       r.Account,
		"relation_type": chutil.FirstNonEmpty(strings.ToUpper(strings.TrimSpace(r.Relation)), "PARTNER"),
	}
	if r.Name != "" {
		receiver["name"] = r.Name
	}
	return p.receiverCall(ctx, ch, "/pay/profitsharingaddreceiver", "添加分账接收方失败：", receiver)
}

// DeleteReceiver 删除分账接收方（/pay/profitsharingremovereceiver）。
func (p *Plugin) DeleteReceiver(ctx context.Context, ch *channel.Channel, r channel.PSReceiver) error {
	typ, err := receiverType(r)
	if err != nil {
		return err
	}
	return p.receiverCall(ctx, ch, "/pay/profitsharingremovereceiver", "删除分账接收方失败：",
		map[string]string{"type": typ, "account": r.Account})
}

// ProfitShare 请求分账，以 out_order_no=ShareNo 幂等。
//
//	Finish=true  → 单次分账（/secapi/pay/profitsharing）：分完后剩余资金自动解冻给商户，订单不能再分账；
//	Finish=false → 多次分账（/secapi/pay/multiprofitsharing）：可继续分账，最后需调用 ProfitShareFinish 解冻。
//
// 同步应答只表示受理，返回处理中；最终结果由 ProfitShareQuery 确认。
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
	receivers := make([]map[string]any, 0, len(req.Receivers))
	for _, s := range req.Receivers {
		typ, err := receiverType(s.Receiver)
		if err != nil {
			return nil, err
		}
		if s.Amount <= 0 {
			return nil, channel.NewError("", "分账金额必须大于 0")
		}
		receivers = append(receivers, map[string]any{
			"type":        typ,
			"account":     s.Receiver.Account,
			"amount":      int64(s.Amount),
			"description": chutil.FirstNonEmpty(chutil.TruncateBytes(s.Desc, 80), "订单分账"),
		})
	}
	c, err := loadConfig(req.Channel)
	if err != nil {
		return nil, err
	}
	js, err := marshalJSON(receivers)
	if err != nil {
		return nil, err
	}
	params := c.trade("")
	params["transaction_id"] = req.Order.APITradeNo
	params["out_order_no"] = req.ShareNo
	params["receivers"] = js
	path := "/secapi/pay/multiprofitsharing"
	if req.Finish {
		path = "/secapi/pay/profitsharing"
	}
	data, err := p.call(ctx, c, path, params, callOpt{cert: true, hmac: true})
	if err != nil {
		var ae *apiError
		if errors.As(err, &ae) && !ae.unknownOutcome() {
			return &channel.ProfitShareResult{Status: channel.StatusFailed, Msg: ae.Error()}, nil
		}
		return nil, err
	}
	return &channel.ProfitShareResult{Status: channel.StatusProcessing, APIShareNo: data["order_id"]}, nil
}

// ProfitShareQuery 查询分账结果（/pay/profitsharingquery）。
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
	c, err := loadConfig(req.Channel)
	if err != nil {
		return nil, err
	}
	// 该接口不接受 appid 参数。
	params := map[string]string{
		"mch_id":         c.mchID,
		"transaction_id": req.Order.APITradeNo,
		"out_order_no":   req.ShareNo,
	}
	if c.sp() {
		params["sub_mch_id"] = c.subMchID
	}
	data, err := p.call(ctx, c, "/pay/profitsharingquery", params, callOpt{hmac: true})
	if err != nil {
		var ae *apiError
		if errors.As(err, &ae) {
			switch ae.Code {
			case "ORDER_NOT_EXIST", "ORDERNOTEXIST", "RESOURCE_NOT_EXISTS", "NOT_FOUND":
				return &channel.ProfitShareResult{Status: channel.StatusProcessing,
					Msg: "微信查无此分账单，结果未知：请使用原单号重新发起或人工核实"}, nil
			}
		}
		return nil, err
	}
	return shareResult(c.payeeMchID(), data)
}

// shareResult 汇总分账查询结果。
//
//	分账单状态  ACCEPTED / PROCESSING → 处理中；CLOSED → 失败；FINISHED → 看各接收方
//	接收方结果  SUCCESS → 成功；CLOSED / RETURNED（已转回分账方）→ 失败；PENDING / ADJUST（待调账）→ 处理中
//
// 解冻给分账方自己的那一行（账号等于本商户号）不计入。
func shareResult(mchID string, data map[string]string) (*channel.ProfitShareResult, error) {
	res := &channel.ProfitShareResult{APIShareNo: data["order_id"]}
	var receivers []struct {
		Type       string `json:"type"`
		Account    string `json:"account"`
		Amount     int64  `json:"amount"`
		Result     string `json:"result"`
		FailReason string `json:"fail_reason"`
	}
	if raw := data["receivers"]; raw != "" {
		if err := json.Unmarshal([]byte(raw), &receivers); err != nil {
			return nil, &chutil.NetError{Err: errors.New("微信支付返回的分账明细解析失败")}
		}
	}
	pending, failed := 0, 0
	for _, r := range receivers {
		if r.Type == "MERCHANT_ID" && r.Account == mchID {
			continue
		}
		item := channel.PSShareResult{Account: r.Account}
		if r.Amount >= 0 && money.Amount(r.Amount) <= money.MaxAmount {
			item.Amount = money.Amount(r.Amount)
		}
		switch r.Result {
		case "SUCCESS":
			item.Status = channel.StatusSuccess
		case "CLOSED":
			item.Status, item.Msg = channel.StatusFailed, failText(r.FailReason, "分账失败")
		case "RETURNED":
			item.Status, item.Msg = channel.StatusFailed, failText(r.FailReason, "分账失败，资金已转回分账方")
		default: // PENDING、ADJUST
			item.Status = channel.StatusProcessing
		}
		switch item.Status {
		case channel.StatusFailed:
			failed++
			res.Msg = chutil.FirstNonEmpty(res.Msg, item.Msg)
		case channel.StatusProcessing:
			pending++
		}
		res.Receivers = append(res.Receivers, item)
	}
	switch data["status"] {
	case "CLOSED":
		res.Status = channel.StatusFailed
		res.Msg = chutil.FirstNonEmpty(res.Msg, failText(data["close_reason"], "分账单已关闭"))
	case "FINISHED":
		switch {
		case pending > 0:
			res.Status = channel.StatusProcessing
		case failed > 0 && failed == len(res.Receivers):
			res.Status = channel.StatusFailed
		default:
			res.Status = channel.StatusSuccess
		}
	case "ACCEPTED", "PROCESSING":
		res.Status = channel.StatusProcessing
	default:
		return nil, &chutil.NetError{Err: errors.New("微信支付返回了未知的分账单状态")}
	}
	return res, nil
}

// ProfitShareReturn 分账回退（/secapi/pay/profitsharingreturn），以 out_return_no=ReturnNo 幂等。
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
	c, err := loadConfig(req.Channel)
	if err != nil {
		return nil, err
	}
	params := c.trade("")
	if req.ShareNo != "" {
		params["out_order_no"] = req.ShareNo
	} else {
		params["order_id"] = req.APIShareNo
	}
	params["out_return_no"] = req.ReturnNo
	params["return_account_type"] = "MERCHANT_ID"
	params["return_account"] = req.Receiver.Account
	params["return_amount"] = fen(req.Amount)
	params["description"] = chutil.FirstNonEmpty(chutil.TruncateBytes(req.Desc, 80), "分账回退")
	data, err := p.call(ctx, c, "/secapi/pay/profitsharingreturn", params, callOpt{cert: true, hmac: true})
	if err != nil {
		var ae *apiError
		if errors.As(err, &ae) && !ae.unknownOutcome() {
			return &channel.ProfitShareResult{Status: channel.StatusFailed, Msg: ae.Error()}, nil
		}
		return nil, err
	}
	res := &channel.ProfitShareResult{APIShareNo: data["return_no"]}
	switch data["result"] {
	case "SUCCESS":
		res.Status = channel.StatusSuccess
	case "PROCESSING":
		res.Status = channel.StatusProcessing
	case "FAILED", "FAIL":
		res.Status, res.Msg = channel.StatusFailed, failText(data["fail_reason"], "分账回退失败")
	default:
		return nil, &chutil.NetError{Err: errors.New("微信支付返回了未知的分账回退状态")}
	}
	return res, nil
}

// ProfitShareFinish 完结分账（/secapi/pay/profitsharingfinish），以 out_order_no=shareNo 幂等：
// 订单的剩余冻结资金解冻给商户，之后不能再分账。
// 上游明确拒绝返回 *channel.Error；其它错误表示结果未知，可用相同 shareNo 重试。
func (p *Plugin) ProfitShareFinish(ctx context.Context, ch *channel.Channel, o *channel.Order, shareNo string) error {
	if o == nil || o.APITradeNo == "" || shareNo == "" {
		return channel.NewError("", "完结分账请求不完整")
	}
	c, err := loadConfig(ch)
	if err != nil {
		return err
	}
	params := c.trade("")
	params["transaction_id"] = o.APITradeNo
	params["out_order_no"] = shareNo
	params["description"] = "分账已完成"
	_, err = p.call(ctx, c, "/secapi/pay/profitsharingfinish", params, callOpt{cert: true, hmac: true})
	var ae *apiError
	if errors.As(err, &ae) && !ae.unknownOutcome() {
		return channel.NewError(ae.Code, "完结分账失败："+ae.Msg)
	}
	return err
}
