package wxpay

import (
	"context"
	"errors"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
	"github.com/nodeloc/goepay/internal/money"
)

const transferTimeLayout = "2006-01-02 15:04:05"

// transferRejectCodes 是企业付款接口明确表示「没有付款」的错误码（官方文档「企业付款到零钱」的错误码表）。
//
// 判为失败会把钱退回商户余额，而官方说明 result_code=FAIL 时仍可能「业务结果未明确」，所以只认表里的这些码。
// 有意不包含：SYSTEMERROR、SEND_FAILED、PAYMENT_IN_PROCESS（官方要求查单确认）；FREQ_LIMIT（本次没有处理，
// 说明不了同一单号之前的请求）；FATAL_ERROR（同一单号参数不一致，说明之前已经受理过一次）；以及没有错误码的失败。
var transferRejectCodes = map[string]bool{
	"NO_AUTH": true, "AMOUNT_LIMIT": true, "PARAM_ERROR": true, "OPENID_ERROR": true, "NOTENOUGH": true,
	"NAME_MISMATCH": true, "SIGN_ERROR": true, "XML_ERROR": true, "MONEY_LIMIT": true, "CA_ERROR": true,
	"V2_ACCOUNT_SIMPLE_BAN": true, "PARAM_IS_NOT_UTF8": true, "SENDNUM_LIMIT": true,
	"RECV_ACCOUNT_NOT_ALLOWED": true, "PAY_CHANNEL_NOT_ALLOWED": true, "SEND_MONEY_LIMIT": true,
	"RECEIVED_MONEY_LIMIT": true, "EXCEED_PAYEE_ACCOUNT_LIMIT": true, "PAYER_ACCOUNT_ABNORMAL": true,
	"PAYEE_ACCOUNT_ABNORMAL": true,
}

// Transfer 企业付款到零钱（mmpaymkttransfers/promotion/transfers，需要 API 证书），
// 以 partner_trade_no=BizNo 幂等：结果未知时必须用原单号、原参数重试。
func (p *Plugin) Transfer(ctx context.Context, req *channel.TransferRequest) (*channel.TransferResult, error) {
	if req == nil || req.BizNo == "" || req.Account == "" {
		return nil, channel.NewError("", "转账请求不完整")
	}
	if req.Type != "wxpay" && req.Type != "" {
		return nil, channel.NewError("", "微信通道只支持付款到微信零钱")
	}
	if req.Amount <= 0 {
		return nil, channel.NewError("", "转账金额必须大于 0")
	}
	c, err := loadConfig(req.Channel)
	if err != nil {
		return nil, err
	}
	params := map[string]string{
		"mch_appid":        c.appID,
		"mchid":            c.mchID,
		"partner_trade_no": req.BizNo,
		"openid":           req.Account,
		"check_name":       "NO_CHECK",
		"amount":           fen(req.Amount),
		"desc":             chutil.FirstNonEmpty(chutil.TruncateBytes(req.Remark, 100), "转账"),
	}
	if req.Name != "" {
		params["check_name"] = "FORCE_CHECK"
		params["re_user_name"] = req.Name
	}
	data, err := p.call(ctx, c, "/mmpaymkttransfers/promotion/transfers", params, callOpt{cert: true, unsigned: true, bare: true})
	if err != nil {
		var ae *apiError
		if errors.As(err, &ae) && transferRejectCodes[chutil.FirstNonEmpty(ae.Code, ae.Data["err_code"])] {
			return &channel.TransferResult{Status: channel.StatusFailed, Msg: ae.Error()}, nil
		}
		return nil, err
	}
	return &channel.TransferResult{
		Status:     channel.StatusSuccess,
		APIOrderNo: data["payment_no"],
		PaidAt:     chutil.ParseBeijing(transferTimeLayout, data["payment_time"]),
	}, nil
}

// TransferQuery 查询企业付款（mmpaymkttransfers/gettransferinfo，需要 API 证书）。
//
// 上游返回「单号不存在」时**不能**当作失败（官方要求用原单号、原参数重试确认），这里返回处理中并附说明。
func (p *Plugin) TransferQuery(ctx context.Context, req *channel.TransferRequest) (*channel.TransferResult, error) {
	if req == nil || req.BizNo == "" {
		return nil, channel.NewError("", "转账请求不完整")
	}
	c, err := loadConfig(req.Channel)
	if err != nil {
		return nil, err
	}
	params := c.base("")
	params["partner_trade_no"] = req.BizNo
	data, err := p.call(ctx, c, "/mmpaymkttransfers/gettransferinfo", params, callOpt{cert: true, unsigned: true, bare: true})
	if err != nil {
		var ae *apiError
		if errors.As(err, &ae) && ae.Code == "NOT_FOUND" {
			return &channel.TransferResult{Status: channel.StatusProcessing, NotFound: true,
				Msg: "微信查无此付款单，结果未知：请使用原单号重新发起或人工核实"}, nil
		}
		return nil, err
	}
	res := &channel.TransferResult{
		APIOrderNo: data["detail_id"],
		PaidAt:     chutil.ParseBeijing(transferTimeLayout, data["payment_time"]),
	}
	switch data["status"] {
	case "SUCCESS":
		res.Status = channel.StatusSuccess
	case "FAILED":
		res.Status, res.Msg = channel.StatusFailed, chutil.FirstNonEmpty(data["reason"], "付款失败")
	case "PROCESSING":
		res.Status = channel.StatusProcessing
	default:
		return nil, &chutil.NetError{Err: errors.New("微信支付返回了未知的付款状态")}
	}
	return res, nil
}

// Balance 微信支付 V2 没有余额查询接口。
func (p *Plugin) Balance(ctx context.Context, ch *channel.Channel) (money.Amount, error) {
	return 0, channel.ErrNotSupported
}
