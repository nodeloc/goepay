package trade

import (
	"context"
	"strconv"
	"strings"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/sysconf"
)

// 买家侧页面的 URL 约定（由 internal/api/paypage 提供页面，trade 负责生成链接）：
//
//	{site}pay/{action}/{trade_no}/{token}
//
// 平台订单号由时间戳加序列构成，可被枚举；token 是 HMAC 截断值，没有它就打不开支付页、
// 查不到支付状态，也拿不到带商户签名的同步跳转地址。上游异步通知地址（pay/notify）不带 token，
// 其真实性由通道插件验签保证。
const (
	PageSubmit = "submit" // 买家入口：未选支付方式时展示收银台，否则按设备发起支付
	PageStatus = "status" // 支付状态轮询（JSON）
	PageReturn = "return" // 上游同步跳转落地页
	PageResult = "result" // 支付结果页
	PageMock   = "mock"   // mock 通道的模拟支付页
	PageOAuth  = "oauth"  // 公众号网页授权回调
)

const (
	macPurposePage    = "paypage"
	macPurposePayCode = "paycode"
	pageTokenLen      = 20 // 80 bit
)

// PageToken 返回订单的买家页面令牌。
func (s *Service) PageToken(tradeNo string) string {
	return s.d.Secret.MAC(macPurposePage, tradeNo)[:pageTokenLen]
}

// VerifyPageToken 校验买家页面令牌（常数时间）。
func (s *Service) VerifyPageToken(tradeNo, token string) bool {
	return len(token) == pageTokenLen && s.d.Secret.VerifyMAC(macPurposePage, tradeNo, token)
}

// PageURL 生成买家页面的绝对地址。
func (s *Service) PageURL(ctx context.Context, action, tradeNo string) string {
	return s.siteURL(ctx) + "pay/" + action + "/" + tradeNo + "/" + s.PageToken(tradeNo)
}

// UpstreamNotifyURL 是登记给上游通道的异步通知地址。
func (s *Service) UpstreamNotifyURL(ctx context.Context, tradeNo string) string {
	return s.siteURL(ctx) + "pay/notify/" + tradeNo
}

// PayCodeToken 返回商户收款码令牌。
func (s *Service) PayCodeToken(merchantID int64) string {
	return s.d.Secret.MAC(macPurposePayCode, strconv.FormatInt(merchantID, 10))[:pageTokenLen]
}

// VerifyPayCodeToken 校验商户收款码令牌。
func (s *Service) VerifyPayCodeToken(merchantID int64, token string) bool {
	return len(token) == pageTokenLen &&
		s.d.Secret.VerifyMAC(macPurposePayCode, strconv.FormatInt(merchantID, 10), token)
}

// PayCodeURL 生成商户收款码页面地址：{site}paypage/{merchant_id}/{token}。
func (s *Service) PayCodeURL(ctx context.Context, merchantID int64) string {
	return s.siteURL(ctx) + "paypage/" + strconv.FormatInt(merchantID, 10) + "/" + s.PayCodeToken(merchantID)
}

// MerchantReturnURL 生成跳回商户 return_url 的地址（带签名的回调参数）；订单没有 return_url 时返回空串。
//
// 只有已支付过的商户 API 订单才附带回调参数；未支付的订单、以及充值 / 收款码 / 测试等内部订单返回原始 return_url。
func (s *Service) MerchantReturnURL(ctx context.Context, o *model.Order) (string, error) {
	if o == nil || o.ReturnURL == "" {
		return "", nil
	}
	if o.BizType != model.BizAPI || o.Status == model.OrderUnpaid {
		return o.ReturnURL, nil
	}
	if o.Intercepted() {
		// 被拦截并退款的订单：不能给买家签名的支付成功参数（拿去请求 notify_url 就能骗商户发货），由平台结果页收尾
		return "", nil
	}
	params, err := s.NotifyParams(ctx, o)
	if err != nil {
		return "", err
	}
	return appendQuery(o.ReturnURL, params), nil
}

// PayTypesFor 返回某商户在给定金额与设备下可选的支付方式（收银台用），已按 sort 排序。
// 判定与下单选路一致（商户组规则、通道状态、金额区间、时段、日限额），但不推进轮询游标。
func (s *Service) PayTypesFor(ctx context.Context, merchantID int64, amountCents int64, device string) ([]model.PayType, error) {
	m, err := s.merchant(ctx, merchantID)
	if err != nil {
		return nil, err
	}
	rt, err := s.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	out := []model.PayType{}
	seen := map[string]bool{}
	for i := range rt.payTypes {
		name := rt.payTypes[i].Name
		if seen[name] {
			continue
		}
		pt := rt.findPayType(name, device)
		if pt == nil {
			continue
		}
		seen[name] = true
		if _, err := s.route(ctx, rt, m, name, device, model.BizAPI, money.Amount(amountCents), 0, true); err != nil {
			continue
		}
		out = append(out, *pt)
	}
	return out, nil
}

func (s *Service) siteURL(ctx context.Context) string {
	v := ""
	if s.d.Conf != nil {
		v = s.d.Conf.GetString(ctx, sysconf.KeySiteURL)
	}
	if v == "" && s.d.Cfg != nil {
		v = s.d.Cfg.SiteURL
	}
	if v != "" && !strings.HasSuffix(v, "/") {
		v += "/"
	}
	return v
}
