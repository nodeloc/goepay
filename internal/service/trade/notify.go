package trade

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/sign"
)

// TimeLayout 是商户接口里时间字段的格式（业务时区）。
const TimeLayout = "2006-01-02 15:04:05"

// FormatTime 把时刻格式化为商户接口使用的 "YYYY-MM-DD HH:MM:SS"（业务时区）。
func FormatTime(t time.Time) string { return t.In(model.Location).Format(TimeLayout) }

// NotifyParams 生成发给商户的回调参数（含 sign / sign_type）；异步通知与同步跳转共用。
// 签名方式跟随订单的 SignVersion：V1 用商户 MD5 密钥，V2 用平台 RSA 私钥。
//
// 字段（兼容易支付「支付结果通知」）：
//
//	V1：pid, trade_no, out_trade_no, type, name, money, trade_status, param(非空才有), sign, sign_type=MD5
//	V2：在 V1 基础上增加 api_trade_no, buyer, addtime, endtime(均为非空才有), timestamp, sign_type=RSA
//
// money 为订单金额（两位小数的元）。只有已支付过的订单才能生成（trade_status 固定为 TRADE_SUCCESS）。
func (s *Service) NotifyParams(ctx context.Context, o *model.Order) (url.Values, error) {
	if o == nil {
		return nil, model.NotFound("订单不存在")
	}
	if o.Status == model.OrderUnpaid {
		return nil, model.Rejected("订单尚未支付")
	}
	p := map[string]string{
		"pid":          strconv.FormatInt(o.MerchantID, 10),
		"trade_no":     o.TradeNo,
		"out_trade_no": o.OutTradeNo,
		"type":         s.PayTypeName(ctx, o.PayTypeID),
		"name":         o.Name,
		"money":        o.Amount.String(),
		"trade_status": "TRADE_SUCCESS",
	}
	if o.Param != "" {
		p["param"] = o.Param
	}

	if o.SignVersion == model.SignV2 {
		if o.APITradeNo != "" {
			p["api_trade_no"] = o.APITradeNo
		}
		if o.Buyer != "" {
			p["buyer"] = o.Buyer
		}
		p["addtime"] = FormatTime(o.CreatedAt)
		if o.PaidAt != nil {
			p["endtime"] = FormatTime(*o.PaidAt)
		}
		p["timestamp"] = strconv.FormatInt(s.now().Unix(), 10)
		if s.d.Conf == nil {
			return nil, errors.New("trade: 未注入系统配置，无法取得平台私钥")
		}
		priv, err := s.d.Conf.PlatformPrivateKey(ctx)
		if err != nil {
			return nil, err
		}
		sig, err := sign.RSA(p, priv)
		if err != nil {
			return nil, err
		}
		p["sign"] = sig
		p["sign_type"] = sign.TypeRSA
	} else {
		cred, err := s.MerchantCred(ctx, o.MerchantID)
		if err != nil {
			return nil, err
		}
		if cred.APIKey == "" {
			return nil, model.Rejected("商户未设置接口密钥，无法生成回调签名")
		}
		p["sign"] = sign.MD5(p, cred.APIKey)
		p["sign_type"] = sign.TypeMD5
	}

	v := make(url.Values, len(p))
	for k, val := range p {
		v.Set(k, val)
	}
	return v, nil
}

// NotifyURL 生成投递给商户的完整异步通知地址：notify_url 后拼接回调参数（GET）。订单没有 notify_url 时返回空串。
func (s *Service) NotifyURL(ctx context.Context, o *model.Order) (string, error) {
	if o == nil || o.NotifyURL == "" {
		return "", nil
	}
	params, err := s.NotifyParams(ctx, o)
	if err != nil {
		return "", err
	}
	return appendQuery(o.NotifyURL, params), nil
}

// appendQuery 把参数拼到地址后面：地址已带查询串用 &，否则用 ?（片段保持在最后）。
func appendQuery(raw string, params url.Values) string {
	frag := ""
	if i := strings.IndexByte(raw, '#'); i >= 0 {
		raw, frag = raw[:i], raw[i:]
	}
	sep := "?"
	if strings.Contains(raw, "?") {
		sep = "&"
		if strings.HasSuffix(raw, "?") || strings.HasSuffix(raw, "&") {
			sep = ""
		}
	}
	return raw + sep + params.Encode() + frag
}
