package alipay

import (
	"context"
	"errors"
	"strings"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
	"github.com/nodeloc/goepay/internal/money"
)

// errNeedCert 是密钥模式下调用资金类接口的提示。
func errNeedCert() error {
	return channel.NewError("", "支付宝转账接口要求使用证书模式：请把通道的接口加签方式改为「RSA2证书」并填写三个证书")
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// payeeType 推断收款账号类型：2088 开头纯数字为 user_id；邮箱或手机号为登录号；其余视为 open_id。
func payeeType(account string) string {
	switch {
	case isUserID(account):
		return "ALIPAY_USER_ID"
	case strings.Contains(account, "@"), isDigits(account):
		return "ALIPAY_LOGON_ID"
	default:
		return "ALIPAY_OPEN_ID"
	}
}

// transferProduct 返回代付方式对应的产品码。
func transferProduct(typ string) (string, error) {
	switch typ {
	case "alipay", "":
		return "TRANS_ACCOUNT_NO_PWD", nil
	case "bank":
		return "TRANS_BANKCARD_NO_PWD", nil
	}
	return "", channel.NewError("", "支付宝通道不支持该代付方式")
}

// transferConfig 加载配置并确认处于证书模式。
func transferConfig(ch *channel.Channel) (*config, error) {
	if chutil.Cfg(ch, "sign_type") != "1" {
		return nil, errNeedCert()
	}
	return loadConfig(ch, true)
}

// transferStatus 把支付宝转账单据状态映射为统一状态。
//
// 判为失败会把钱退回商户余额，所以只认官方列出的失败状态：FAIL（失败）、CLOSED（超时关闭）、REFUND（银行卡退票）。
// 没有见过的状态返回结果未知，保持处理中等待查询或人工核实。
func transferStatus(s string) (channel.RefundStatus, error) {
	switch s {
	case "SUCCESS":
		return channel.StatusSuccess, nil
	case "DEALING", "WAIT_PAY", "":
		return channel.StatusProcessing, nil
	case "FAIL", "CLOSED", "REFUND":
		return channel.StatusFailed, nil
	}
	return channel.StatusProcessing, &chutil.NetError{Err: errors.New("支付宝返回了未知的转账状态：" + chutil.TruncateBytes(s, 40))}
}

// transferRejected 判断转账接口的错误是否说明「这笔转账确定没有执行」：必须是网关的明确拒绝码，并带有具体的业务错误码。
// 系统异常、处理中、以及「同一单号参数不一致」（说明之前的请求可能已经受理）都不算。
func transferRejected(e *apiError) bool {
	switch e.Code {
	case "20001", "40001", "40002", "40003", "40004", "40006":
	default:
		return false
	}
	if e.SubCode == "" || e.unknownOutcome() {
		return false
	}
	for _, w := range []string{"SYSTEM_ERROR", "SYSTEM_BUSY", "PROCESSING", "DEALING", "TIMEOUT", "INCONSISTENCY", "UNKNOW"} {
		if strings.Contains(strings.ToUpper(e.SubCode), w) {
			return false
		}
	}
	return true
}

// Transfer 单笔转账到支付宝账户 / 银行卡（alipay.fund.trans.uni.transfer），以 out_biz_no=BizNo 幂等。
func (p *Plugin) Transfer(ctx context.Context, req *channel.TransferRequest) (*channel.TransferResult, error) {
	if req == nil || req.BizNo == "" || req.Account == "" {
		return nil, channel.NewError("", "转账请求不完整")
	}
	if req.Amount <= 0 {
		return nil, channel.NewError("", "转账金额必须大于 0")
	}
	product, err := transferProduct(req.Type)
	if err != nil {
		return nil, err
	}
	c, err := transferConfig(req.Channel)
	if err != nil {
		return nil, err
	}
	payee := map[string]any{"identity": req.Account}
	if req.Type == "bank" {
		if req.Name == "" {
			return nil, channel.NewError("", "转账到银行卡必须填写收款人姓名")
		}
		payee["identity_type"] = "BANKCARD_ACCOUNT"
		payee["name"] = req.Name
		payee["bankcard_ext_info"] = map[string]string{"account_type": "2"} // 对私
	} else {
		payee["identity_type"] = payeeType(req.Account)
		if req.Name != "" {
			payee["name"] = req.Name
		}
	}
	biz := map[string]any{
		"out_biz_no":   req.BizNo,
		"trans_amount": req.Amount.String(),
		"product_code": product,
		"biz_scene":    "DIRECT_TRANSFER",
		"order_title":  chutil.FirstNonEmpty(req.Remark, "转账"),
		"payee_info":   payee,
	}
	if req.Remark != "" {
		biz["remark"] = req.Remark
	}
	resp, err := p.execute(ctx, c, "alipay.fund.trans.uni.transfer", biz, nil)
	if err != nil {
		var ae *apiError
		if errors.As(err, &ae) && transferRejected(ae) {
			return &channel.TransferResult{Status: channel.StatusFailed, Msg: ae.Error()}, nil
		}
		return nil, err
	}
	status, err := transferStatus(resp.str("status"))
	if err != nil {
		return nil, err
	}
	return &channel.TransferResult{
		Status:     status,
		APIOrderNo: chutil.FirstNonEmpty(resp.str("pay_fund_order_id"), resp.str("order_id")),
		PaidAt:     chutil.ParseBeijing(timeLayout, resp.str("trans_date")),
	}, nil
}

// TransferQuery 查询转账（alipay.fund.trans.common.query，按 out_biz_no）。
//
// 上游返回「单据不存在」时**不能**当作失败（官方要求用原单号重试确认），这里返回处理中并附说明。
func (p *Plugin) TransferQuery(ctx context.Context, req *channel.TransferRequest) (*channel.TransferResult, error) {
	if req == nil || req.BizNo == "" {
		return nil, channel.NewError("", "转账请求不完整")
	}
	product, err := transferProduct(req.Type)
	if err != nil {
		return nil, err
	}
	c, err := transferConfig(req.Channel)
	if err != nil {
		return nil, err
	}
	resp, err := p.execute(ctx, c, "alipay.fund.trans.common.query", map[string]any{
		"out_biz_no":   req.BizNo,
		"product_code": product,
		"biz_scene":    "DIRECT_TRANSFER",
	}, nil)
	if err != nil {
		var ae *apiError
		if errors.As(err, &ae) && strings.HasSuffix(ae.SubCode, "ORDER_NOT_EXIST") {
			return &channel.TransferResult{Status: channel.StatusProcessing, NotFound: true,
				Msg: "支付宝查无此转账单，结果未知：请使用原单号重新发起或人工核实"}, nil
		}
		return nil, err
	}
	status, err := transferStatus(resp.str("status"))
	if err != nil {
		return nil, err
	}
	res := &channel.TransferResult{
		Status:     status,
		APIOrderNo: chutil.FirstNonEmpty(resp.str("pay_fund_order_id"), resp.str("order_id")),
		PaidAt:     chutil.ParseBeijing(timeLayout, resp.str("pay_date")),
	}
	if reason := resp.str("fail_reason"); reason != "" {
		res.Msg = reason
		if code := resp.str("error_code"); code != "" {
			res.Msg = "[" + code + "]" + reason
		}
	}
	return res, nil
}

// Balance 查询商户支付宝账户可用余额（alipay.fund.account.query）。
func (p *Plugin) Balance(ctx context.Context, ch *channel.Channel) (money.Amount, error) {
	c, err := transferConfig(ch)
	if err != nil {
		return 0, err
	}
	if c.sellerID == "" {
		return 0, channel.NewError("", "查询余额需要在通道参数中填写「卖家支付宝用户ID」")
	}
	resp, err := p.execute(ctx, c, "alipay.fund.account.query", map[string]any{
		"alipay_user_id": c.sellerID,
		"account_type":   "ACCTRANS_ACCOUNT",
	}, nil)
	if err != nil {
		return 0, asChannelError("支付宝余额查询失败：", err)
	}
	amt, err := money.Parse(resp.str("available_amount"))
	if err != nil {
		return 0, errors.New("alipay: 上游返回的余额格式不正确")
	}
	return amt, nil
}
