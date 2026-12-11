package wxpaysp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/nodeloc/goepay/internal/applyment"
	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
	"github.com/nodeloc/goepay/internal/channel/wxpayn"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/secret"
)

// 申请单状态（applyment_state）。
const (
	stateEditing   = "APPLYMENT_STATE_EDITTING"
	stateAuditing  = "APPLYMENT_STATE_AUDITING"
	stateRejected  = "APPLYMENT_STATE_REJECTED"
	stateToConfirm = "APPLYMENT_STATE_TO_BE_CONFIRMED"
	stateToSign    = "APPLYMENT_STATE_TO_BE_SIGNED"
	stateSigning   = "APPLYMENT_STATE_SIGNING"
	stateFinished  = "APPLYMENT_STATE_FINISHED"
	stateCanceled  = "APPLYMENT_STATE_CANCELED"
)

type auditItem struct {
	Field        string `json:"field"`
	FieldName    string `json:"field_name"`
	RejectReason string `json:"reject_reason"`
}

type queryResp struct {
	BusinessCode       string          `json:"business_code"`
	ApplymentID        json.Number     `json:"applyment_id"`
	SubMchID           string          `json:"sub_mchid"`
	SignURL            string          `json:"sign_url"`
	State              string          `json:"applyment_state"`
	StateMsg           string          `json:"applyment_state_msg"`
	AuditDetail        []auditItem     `json:"audit_detail"`
	LegalValidationURL string          `json:"legal_validation_url"`
	AccountValidation  *accountValidIn `json:"account_validation"`
	SignState          string          `json:"sign_state"`
}

// accountValidIn 是汇款验证信息：申请人需从自己的结算账户向微信支付指定账户汇入一笔小额款项。
type accountValidIn struct {
	AccountName       string      `json:"account_name"` // 加密
	AccountNo         string      `json:"account_no"`   // 加密
	PayAmount         json.Number `json:"pay_amount"`   // 分
	DestAccountNumber string      `json:"destination_account_number"`
	DestAccountName   string      `json:"destination_account_name"`
	DestAccountBank   string      `json:"destination_account_bank"`
	City              string      `json:"city"`
	Remark            string      `json:"remark"`
	Deadline          string      `json:"deadline"`
}

// Query 按业务申请编号查询申请单状态。
func (p *Plugin) Query(ctx context.Context, req *applyment.QueryRequest) (*applyment.Result, error) {
	if req == nil || req.App == nil || req.App.ApplyNo == "" {
		return nil, channel.NewError("", "进件申请不完整")
	}
	api, err := p.api(req.Env)
	if err != nil {
		return nil, err
	}
	var out queryResp
	path := pathApplyment + "business_code/" + url.PathEscape(req.App.ApplyNo)
	if err := api.Call(ctx, http.MethodGet, path, nil, nil, "", &out); err != nil {
		if wxpayn.IsNotFound(err) {
			return &applyment.Result{NotFound: true}, nil
		}
		if code, msg, ok := wxpayn.IsDefinite(err); ok {
			return nil, channel.NewError(code, "查询失败："+msg)
		}
		return nil, err
	}
	return p.toResult(api, &out)
}

func (p *Plugin) toResult(api *wxpayn.API, out *queryResp) (*applyment.Result, error) {
	r := &applyment.Result{ThirdID: out.ApplymentID.String(), SubMchID: out.SubMchID, SignURL: out.SignURL,
		Ext: map[string]any{"state": out.State, "state_msg": out.StateMsg}}
	if out.SignState != "" {
		r.Ext["sign_state"] = out.SignState
	}
	if len(out.AuditDetail) > 0 {
		r.Ext["audit_detail"] = out.AuditDetail
	}
	r.Ext["sign_url"] = out.SignURL
	r.Ext["legal_validation_url"] = out.LegalValidationURL
	if av := out.AccountValidation; av != nil {
		// 付款户名、账号是申请人自己的结算账户：解密后只保留掩码
		name, _ := api.Decrypt(av.AccountName)
		no, _ := api.Decrypt(av.AccountNo)
		r.Ext["account_validation"] = map[string]any{
			"account_name": secret.Mask(name, 1), "account_no": secret.Mask(no, 4),
			"pay_amount": fenText(av.PayAmount), "destination_account_number": av.DestAccountNumber,
			"destination_account_name": av.DestAccountName, "destination_account_bank": av.DestAccountBank,
			"city": av.City, "remark": av.Remark, "deadline": av.Deadline,
		}
	}
	switch out.State {
	case stateEditing, stateAuditing:
		r.Status = 1
	case stateRejected:
		r.Status = 5
		reasons := make([]string, 0, len(out.AuditDetail))
		for _, a := range out.AuditDetail {
			if a.RejectReason != "" {
				reasons = append(reasons, strings.TrimSpace(chooseNonEmpty(a.FieldName, a.Field)+"："+a.RejectReason))
			}
		}
		r.Reason = chooseNonEmpty(strings.Join(reasons, "；"), out.StateMsg)
	case stateToConfirm:
		r.Status = 2
	case stateToSign, stateSigning:
		r.Status = 3
	case stateFinished:
		if out.SubMchID == "" {
			return nil, &chutil.NetError{Err: errors.New("微信支付返回已完成但缺少特约商户号")}
		}
		r.Status = 4
		r.SubConfig = map[string]string{"sub_mchid": out.SubMchID}
	case stateCanceled:
		r.Status = 6
		r.Reason = chooseNonEmpty(out.StateMsg, "申请单已作废")
	default:
		return nil, &chutil.NetError{Err: errors.New("微信支付返回未知的申请单状态：" + out.State)}
	}
	return r, nil
}

// fenText 把以分为单位的整数转成元字符串。
func fenText(n json.Number) string {
	v, err := n.Int64()
	if err != nil || v < 0 || money.Amount(v) > money.MaxAmount {
		return ""
	}
	return money.Amount(v).String()
}
