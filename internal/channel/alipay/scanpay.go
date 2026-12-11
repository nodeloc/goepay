package alipay

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
)

// scanPay 付款码支付（当面付条码支付，alipay.trade.pay）。按官方条码支付的结果处理要求：
//
//   - 10000 → 已支付；
//   - 明确的业务失败（付款码无效、余额不足等 40004）→ 直接返回失败，不查单、不撤销；
//   - 10003（等待买家付款，如输入密码）、20000 / ACQ.SYSTEM_ERROR 等结果未知，或请求已发出而应答丢失 →
//     轮询 alipay.trade.query：TRADE_SUCCESS / TRADE_FINISHED 即已支付；WAIT_BUYER_PAY 以及查单本身出错
//     （含 ACQ.TRADE_NOT_EXIST）继续轮询；TRADE_CLOSED 等其它状态、查单总时长到上限或原请求被取消 → 撤销；
//   - alipay.trade.cancel 成功（未付款则关闭，已付款则退款）→ 返回失败（*channel.Error）；
//     撤销失败 → 返回包装了 channel.ErrPayUnknown 的错误，网关保持订单未支付，等待异步通知或查单确定结果。
func (p *Plugin) scanPay(ctx context.Context, c *config, req *channel.PayRequest) (*channel.PayResult, error) {
	if req.AuthCode == "" {
		return nil, channel.NewError("", "缺少付款码")
	}
	o := req.Order
	biz := map[string]any{
		"out_trade_no": o.TradeNo,
		"total_amount": o.Amount.String(),
		"subject":      subject(o),
		"auth_code":    req.AuthCode,
		"scene":        "bar_code",
	}
	if c.sellerID != "" {
		biz["seller_id"] = c.sellerID
	}
	if o.ClientIP != "" {
		biz["business_params"] = map[string]string{"mc_create_trade_ip": o.ClientIP}
	}
	freezeForShare(biz, req)

	// 提交付款码与查单共用一个总时长上限；到时或原请求被取消就转入撤销。
	pctx, cancel := context.WithTimeout(ctx, p.scanTimeout)
	defer cancel()
	resp, err := p.execute(pctx, c, "alipay.trade.pay", biz, map[string]string{"notify_url": req.NotifyURL})
	if err == nil {
		return scanResult(resp, "gmt_payment", o.TradeNo)
	}
	var wait time.Duration // 结果未知：立即查单
	var ae *apiError
	if errors.As(err, &ae) {
		switch {
		case ae.Code == "10003":
			wait = p.scanFirstWait
		case ae.unknownOutcome():
		default:
			return nil, asChannelError("", err)
		}
	}
	// 其余错误（网络超时、应答丢失、应答验签失败）：请求可能已被受理，结果未知，同样查单。

	paid, status := p.pollScan(pctx, c, o.TradeNo, wait)
	if paid != nil {
		return scanResult(paid, "send_pay_date", o.TradeNo)
	}
	return nil, p.scanCancel(ctx, c, o.TradeNo, scanFailReason(status))
}

// scanResult 把付款码支付成功的应答转成结果。应答无法核对（缺金额、币种或订单号不对，见 paidFromTrade）时
// 买家可能已经被扣款，不能当作失败：按「结果未知」返回，网关保持订单未支付，由异步通知或查单确定。
func scanResult(resp response, timeField, outTradeNo string) (*channel.PayResult, error) {
	paid, err := paidFromTrade(resp, timeField, outTradeNo)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", channel.ErrPayUnknown, err)
	}
	return &channel.PayResult{Type: channel.ResultScan, Paid: paid}, nil
}

// pollScan 轮询查单。已支付时返回查单结果；否则返回遇到的其它交易状态（为空表示到时仍没有结论）。
func (p *Plugin) pollScan(ctx context.Context, c *config, tradeNo string, wait time.Duration) (paid response, status string) {
	for i := 0; i < p.scanAttempts; i++ {
		if p.sleep(ctx, wait) != nil {
			return nil, ""
		}
		wait = p.scanInterval
		q, err := p.execute(ctx, c, "alipay.trade.query", map[string]any{"out_trade_no": tradeNo}, nil)
		if err != nil {
			// 查单出错（网络、系统异常，或交易尚未创建时的 ACQ.TRADE_NOT_EXIST）不代表支付失败：继续轮询。
			continue
		}
		switch s := q.str("trade_status"); s {
		case "TRADE_SUCCESS", "TRADE_FINISHED":
			return q, s
		case "WAIT_BUYER_PAY":
		default:
			return nil, s
		}
	}
	return nil, ""
}

func scanFailReason(status string) string {
	switch status {
	case "":
		return "支付超时"
	case "TRADE_CLOSED":
		return "交易已关闭"
	}
	return "支付未完成（" + status + "）"
}

// scanCancel 撤销付款码交易（alipay.trade.cancel）：买家未付款则关闭交易，已付款则原路退款。不受原请求取消的影响。
// 应答 retry_flag=Y、系统异常或网络错误时按次数重试。撤销成功返回可展示的 *channel.Error；
// 没有成功返回包装了 channel.ErrPayUnknown 的错误。
func (p *Plugin) scanCancel(ctx context.Context, c *config, tradeNo, reason string) error {
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), p.cancelTimeout)
	defer cancel()
	var err error
	for i := 0; i < p.cancelAttempts; i++ {
		if i > 0 && p.sleep(cctx, p.cancelInterval) != nil {
			break
		}
		var resp response
		resp, err = p.execute(cctx, c, "alipay.trade.cancel", map[string]any{"out_trade_no": tradeNo}, nil)
		if err == nil {
			if resp.str("retry_flag") != "Y" {
				// action：close 关闭交易（买家未付款）、refund 已付款并退款，都表示买家最终没有被扣款。
				return channel.NewError("", "支付宝支付失败！"+reason+"，交易已撤销")
			}
			err = errors.New("撤销应答要求重试（retry_flag=Y）")
			continue
		}
		var ae *apiError
		if errors.As(err, &ae) {
			if ae.RetryFlag != "Y" && !ae.unknownOutcome() {
				break // 明确不能撤销（如超过撤销时间范围），重试无益
			}
		} else if !chutil.IsUnknownOutcome(err) {
			break
		}
	}
	p.deps.Logger.WarnContext(ctx, "alipay: 付款码支付结果未知且撤销未成功，订单保持未支付，等待通知或查单",
		"trade_no", tradeNo, "err", err.Error())
	return fmt.Errorf("%w: 支付宝付款码支付结果未知且撤销未成功，请稍后查询订单", channel.ErrPayUnknown)
}
