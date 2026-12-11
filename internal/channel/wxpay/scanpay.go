package wxpay

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
)

// scanPay 付款码支付（被扫，micropay）。按官方「付款码支付」流程处理结果未知的情形：
//
//   - micropay 成功 → 已支付；
//   - 明确的业务失败（付款码无效、余额不足等）→ 直接返回失败，不查单、不撤销；
//   - USERPAYING（需要输入密码）、SYSTEMERROR / BANKERROR 等「支付结果未知」的错误码，或请求已发出而应答丢失 →
//     轮询查单：SUCCESS 即已支付；USERPAYING / NOTPAY 以及查单本身出错（含 ORDERNOTEXIST）继续轮询；
//     其它终态（CLOSED / REVOKED / PAYERROR 等）、查单总时长到上限或原请求被取消 → 撤销订单；
//   - 撤销成功 → 返回失败（*channel.Error，买家不会被扣款）；撤销失败或未配置 API 证书 →
//     返回包装了 channel.ErrPayUnknown 的错误，网关保持订单未支付，等待异步通知或查单确定结果。
//
// 参考：https://pay.weixin.qq.com/wiki/doc/api/micropay.php?chapter=5_4 （业务流程）、
// chapter=9_10&index=1（提交付款码支付的错误码）、chapter=9_11&index=3（撤销订单，需双向证书，recall=Y 需再次撤销）。
func (p *Plugin) scanPay(ctx context.Context, c *config, req *channel.PayRequest) (*channel.PayResult, error) {
	if req.AuthCode == "" {
		return nil, channel.NewError("", "缺少付款码")
	}
	o := req.Order
	// 提交付款码与查单共用一个总时长上限；到时或原请求被取消就转入撤销。
	pctx, cancel := context.WithTimeout(ctx, p.scanTimeout)
	defer cancel()

	params := c.trade("")
	params["body"] = body(o)
	params["out_trade_no"] = o.TradeNo
	params["total_fee"] = fen(o.Amount)
	params["spbill_create_ip"] = clientIP(o)
	params["auth_code"] = req.AuthCode
	if req.ProfitSharing {
		params["profit_sharing"] = "Y"
	}
	data, err := p.call(pctx, c, "/pay/micropay", params, callOpt{})
	if err == nil {
		return scanResult(data, o.TradeNo)
	}
	var wait time.Duration // SYSTEMERROR 与应答丢失：官方要求立即查单
	var ae *apiError
	if errors.As(err, &ae) {
		switch {
		case ae.Code == "USERPAYING":
			wait = p.scanFirstWait
		case ae.unknownOutcome():
		default:
			// 明确的失败：return_code=FAIL（请求未受理）或付款码无效、余额不足等业务错误。
			return nil, asChannelError("", err)
		}
	}
	// 其余错误（网络超时、应答丢失、应答验签失败）：请求可能已被受理，结果未知，同样查单。

	paid, state := p.pollScan(pctx, c, o.TradeNo, wait)
	if paid != nil {
		return scanResult(paid, o.TradeNo)
	}
	return nil, p.scanReverse(ctx, c, o.TradeNo, scanFailReason(state))
}

// scanResult 把付款码支付成功的应答转成结果。应答无法核对（缺金额、币种或订单号不对，见 paidFrom）时
// 买家可能已经被扣款，不能当作失败：按「结果未知」返回，网关保持订单未支付，由异步通知或查单确定。
func scanResult(data map[string]string, outTradeNo string) (*channel.PayResult, error) {
	paid, err := paidFrom(data, outTradeNo)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", channel.ErrPayUnknown, err)
	}
	return &channel.PayResult{Type: channel.ResultScan, Paid: paid}, nil
}

// pollScan 轮询查单。已支付时返回查单结果；否则返回遇到的非成功终态（state 为空表示到时仍没有结论）。
func (p *Plugin) pollScan(ctx context.Context, c *config, tradeNo string, wait time.Duration) (paid map[string]string, state string) {
	for i := 0; i < p.scanAttempts; i++ {
		if p.sleep(ctx, wait) != nil {
			return nil, ""
		}
		wait = p.scanInterval
		q := c.trade("")
		q["out_trade_no"] = tradeNo
		data, err := p.call(ctx, c, "/pay/orderquery", q, callOpt{})
		if err != nil {
			// 查单出错（网络、系统错误，或下单请求尚未落库时的 ORDERNOTEXIST）不代表支付失败：继续轮询。
			continue
		}
		switch s := data["trade_state"]; s {
		case "SUCCESS":
			return data, s
		case "USERPAYING", "NOTPAY":
			// 买家仍在支付。
		default:
			return nil, s
		}
	}
	return nil, ""
}

func scanFailReason(state string) string {
	switch state {
	case "":
		return "支付超时"
	case "PAYERROR":
		return "支付失败"
	case "CLOSED":
		return "订单已关闭"
	case "REVOKED":
		return "订单已撤销"
	}
	return "支付未完成（" + state + "）"
}

// scanReverse 撤销付款码订单：买家未付款则关单，已付款则原路退回。撤销不受原请求取消的影响。
// 撤销成功返回可展示的 *channel.Error；没有成功（含未配置 API 证书）返回包装了 channel.ErrPayUnknown 的错误。
func (p *Plugin) scanReverse(ctx context.Context, c *config, tradeNo, reason string) error {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), p.reverseTimeout)
	defer cancel()
	var err error
	for i := 0; i < p.reverseAttempts; i++ {
		if i > 0 && p.sleep(rctx, p.reverseInterval) != nil {
			break
		}
		r := c.trade("")
		r["out_trade_no"] = tradeNo
		var data map[string]string
		data, err = p.call(rctx, c, "/secapi/pay/reverse", r, callOpt{cert: true})
		if err == nil {
			if data["recall"] != "Y" {
				return channel.NewError("", "微信支付失败！"+reason+"，订单已撤销")
			}
			err = errors.New("撤销应答要求再次撤销（recall=Y）")
			continue
		}
		if !reverseRetryable(err) {
			break
		}
	}
	p.deps.Logger.WarnContext(ctx, "wxpay: 付款码支付结果未知且撤销未成功，订单保持未支付，等待通知或查单",
		"trade_no", tradeNo, "err", err.Error())
	return fmt.Errorf("%w: 微信付款码支付结果未知且撤销未成功，请稍后查询订单", channel.ErrPayUnknown)
}

// reverseRetryable 判断撤销失败后是否值得重试：应答要求再次撤销（recall=Y）、系统错误、用户仍在支付或网络错误。
// 未配置证书、撤销期已过（REVERSE_EXPIRE）、参数或权限错误等重试无益。
func reverseRetryable(err error) bool {
	var ae *apiError
	if errors.As(err, &ae) {
		return ae.Data["recall"] == "Y" || ae.unknownOutcome() || ae.Code == "USERPAYING"
	}
	return chutil.IsUnknownOutcome(err)
}
