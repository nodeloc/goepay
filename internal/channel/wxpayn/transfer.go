package wxpayn

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
	"github.com/nodeloc/goepay/internal/money"
)

// 姓名校验的金额门槛（微信规则）：不足 0.3 元不允许传收款人姓名；达到 2000 元必须传。
const (
	transferNameMin      money.Amount = 30
	transferNameRequired money.Amount = 200000
)

// transferBill 是发起转账与查询转账共用的应答。
type transferBill struct {
	OutBillNo      string `json:"out_bill_no"`
	TransferBillNo string `json:"transfer_bill_no"`
	State          string `json:"state"`
	FailReason     string `json:"fail_reason"`
	PackageInfo    string `json:"package_info"`
	UpdateTime     string `json:"update_time"`
}

// 常见的转账失败原因；未收录的原样展示上游的原因码。
var transferFailReasons = map[string]string{
	"ACCOUNT_FROZEN":            "收款用户的账户被冻结",
	"REAL_NAME_CHECK_FAIL":      "收款用户未实名",
	"NAME_NOT_CORRECT":          "收款用户姓名校验不通过",
	"OPENID_INVALID":            "OpenID 格式错误或不属于通道的 AppID",
	"TRANSFER_QUOTA_EXCEED":     "超过收款用户的单笔收款额度",
	"DAY_RECEIVED_QUOTA_EXCEED": "超过收款用户的单日收款额度",
	"DAY_RECEIVED_COUNT_EXCEED": "超过收款用户的单日收款次数",
	"PAYEE_ACCOUNT_ABNORMAL":    "收款用户账户收款异常",
	"PAYER_ACCOUNT_ABNORMAL":    "商户账户付款受限",
	"TRANSFER_RISK":             "该笔转账存在风险，已被拦截",
	"OVERDUE_CLOSE":             "超过系统重试期，已自动关闭",
}

// result 把转账单状态映射为统一状态。
//
//	SUCCESS                                   → 成功
//	FAIL / CANCELLED                          → 失败
//	ACCEPTED / PROCESSING / WAIT_USER_CONFIRM
//	  / TRANSFERING / CANCELING               → 处理中
func (b *transferBill) result() (*channel.TransferResult, error) {
	res := &channel.TransferResult{APIOrderNo: b.TransferBillNo, Package: b.PackageInfo}
	switch b.State {
	case "SUCCESS":
		res.Status = channel.StatusSuccess
		if t, err := time.Parse(time.RFC3339, b.UpdateTime); err == nil {
			res.PaidAt = t
		}
	case "FAIL":
		res.Status = channel.StatusFailed
		res.Msg = "转账失败"
		if b.FailReason != "" {
			res.Msg = "[" + b.FailReason + "]" + chutil.FirstNonEmpty(transferFailReasons[b.FailReason], "转账失败")
		}
	case "CANCELLED":
		res.Status, res.Msg = channel.StatusFailed, "转账已撤销（收款用户超时未确认或商户主动撤销）"
	case "WAIT_USER_CONFIRM":
		res.Status, res.Msg = channel.StatusProcessing, "等待收款用户在微信内确认收款"
	case "ACCEPTED", "PROCESSING", "TRANSFERING", "CANCELING":
		res.Status = channel.StatusProcessing
	default:
		return nil, &chutil.NetError{Err: errors.New("微信支付返回了未知的转账状态")}
	}
	return res, nil
}

// sceneReport 解析通道参数里的转账场景报备信息：每行（或以 | 分隔）一项「信息类型=信息内容」。
func sceneReport(raw string) ([]map[string]string, error) {
	var out []map[string]string
	for _, line := range strings.FieldsFunc(raw, func(r rune) bool { return r == '\n' || r == '\r' || r == '|' }) {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		typ, content, ok := strings.Cut(line, "=")
		typ, content = strings.TrimSpace(typ), strings.TrimSpace(content)
		if !ok || typ == "" || content == "" {
			return nil, channel.NewError("", "转账场景报备信息格式不正确：每行应为「信息类型=信息内容」")
		}
		out = append(out, map[string]string{"info_type": typ, "info_content": content})
	}
	if len(out) == 0 {
		return nil, channel.NewError("", "未配置转账场景报备信息")
	}
	return out, nil
}

// Transfer 商家转账到零钱（POST /v3/fund-app/mch-transfer/transfer-bills，官方「发起转账」接口），
// 以 out_bill_no=BizNo 幂等：结果未知时必须用原单号、原参数重试。
//
// 与旧版「企业付款到零钱」最大的不同：**收款用户需要在微信内确认收款**。接口受理后转账单通常处于
// WAIT_USER_CONFIRM，此时返回「处理中」并在 TransferResult.Package 给出 package_info——调用方要把它交给
// 前端（公众号 / 小程序 JSAPI 的 requestMerchantTransfer）拉起确认页；用户确认后才会变为 SUCCESS，
// 逾期未确认微信会自动关单，查询得到 CANCELLED（映射为失败，资金退回商户）。
// 因此本通道的代付几乎不会同步返回成功，最终结果一律以 TransferQuery 为准。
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
	if req.Amount >= transferNameRequired && req.Name == "" {
		return nil, channel.NewError("", "单笔转账达到 2000 元时必须填写收款人姓名")
	}
	c, err := loadConfig(req.Channel)
	if err != nil {
		return nil, err
	}
	if c.sceneID == "" {
		return nil, channel.NewError("", "未配置转账场景ID")
	}
	report, err := sceneReport(c.sceneReport)
	if err != nil {
		return nil, err
	}
	body := map[string]any{
		"appid":                       c.appID,
		"out_bill_no":                 req.BizNo,
		"transfer_scene_id":           c.sceneID,
		"openid":                      req.Account,
		"transfer_amount":             fen(req.Amount),
		"transfer_remark":             chutil.FirstNonEmpty(truncateRunes(req.Remark, 32), "转账"),
		"transfer_scene_report_infos": report,
	}
	r := request{method: http.MethodPost, path: "/v3/fund-app/mch-transfer/transfer-bills", body: body}
	if req.Name != "" && req.Amount >= transferNameMin {
		// 收款人姓名属于敏感信息，须用平台公钥加密后传输。
		enc, serial, err := p.encryptField(ctx, c, req.Name)
		if err != nil {
			return nil, err
		}
		body["user_name"], r.serial = enc, serial
	}
	var out transferBill
	if err := p.call(ctx, c, r, &out); err != nil {
		if ae := definiteFailure(err); ae != nil {
			return &channel.TransferResult{Status: channel.StatusFailed, Msg: ae.Error()}, nil
		}
		return nil, err
	}
	return out.result()
}

// TransferQuery 按商户单号查询转账单。
//
// 上游返回「单号不存在」时**不能**当作失败（官方要求用原单号、原参数重试确认），这里返回处理中并附说明。
// 查询应答不含 package_info：等待确认期间若需要再次拉起确认页，应使用发起时返回的 Package。
func (p *Plugin) TransferQuery(ctx context.Context, req *channel.TransferRequest) (*channel.TransferResult, error) {
	if req == nil || req.BizNo == "" {
		return nil, channel.NewError("", "转账请求不完整")
	}
	c, err := loadConfig(req.Channel)
	if err != nil {
		return nil, err
	}
	var out transferBill
	err = p.call(ctx, c, request{
		method: http.MethodGet,
		path:   "/v3/fund-app/mch-transfer/transfer-bills/out-bill-no/" + url.PathEscape(req.BizNo),
	}, &out)
	if err != nil {
		var ae *apiError
		if errors.As(err, &ae) && ae.notFound() && !ae.unknownOutcome() {
			return &channel.TransferResult{Status: channel.StatusProcessing, NotFound: true,
				Msg: "微信查无此转账单，结果未知：请使用原单号重新发起或人工核实"}, nil
		}
		return nil, err
	}
	return out.result()
}

// Balance 微信支付没有面向普通商户的余额查询接口。
func (p *Plugin) Balance(ctx context.Context, ch *channel.Channel) (money.Amount, error) {
	return 0, channel.ErrNotSupported
}
