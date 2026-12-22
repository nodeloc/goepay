package paypal

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
)

// jsonAck 生成对 Webhook 的应答。PayPal 只看状态码：2xx 表示已收到，其它状态码会触发重试。
func jsonAck(status int, msg string) channel.Ack {
	body := map[string]string{"status": "ok"}
	if status >= 300 {
		body = map[string]string{"status": "fail", "message": msg}
	}
	b, _ := json.Marshal(body)
	return channel.Ack{Status: status, ContentType: "application/json; charset=utf-8", Body: b}
}

// errBadSignature 表示 PayPal 明确答复「签名不成立」。
var errBadSignature = errors.New("paypal: Webhook 签名验证失败")

// verifyWebhook 调用 PayPal 的验签接口确认 Webhook 来自 PayPal 且未被改动。
//
// 验签接口要求 webhook_event 与收到的事件原文逐字节一致。encoding/json 在序列化时会压缩空白、
// 转义部分字符，因此这里不经过序列化，直接把原始请求体拼进请求报文。
// PayPal 会校验 cert_url 是否指向它自己的证书，插件不去访问这个地址。
func (p *Plugin) verifyWebhook(ctx context.Context, c *config, h http.Header, raw []byte) error {
	fields := map[string]string{
		"auth_algo":         h.Get("Paypal-Auth-Algo"),
		"cert_url":          h.Get("Paypal-Cert-Url"),
		"transmission_id":   h.Get("Paypal-Transmission-Id"),
		"transmission_sig":  h.Get("Paypal-Transmission-Sig"),
		"transmission_time": h.Get("Paypal-Transmission-Time"),
		"webhook_id":        c.webhookID,
	}
	head, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	payload := make([]byte, 0, len(head)+len(raw)+20)
	payload = append(payload, head[:len(head)-1]...)
	payload = append(payload, `,"webhook_event":`...)
	payload = append(payload, raw...)
	payload = append(payload, '}')

	var out struct {
		VerificationStatus string `json:"verification_status"`
	}
	if err := p.call(ctx, c, http.MethodPost, "/v1/notifications/verify-webhook-signature", "", payload, &out); err != nil {
		return err
	}
	if out.VerificationStatus != "SUCCESS" {
		return errBadSignature
	}
	return nil
}

// Notify 验证并解析 PayPal Webhook。
//
// 校验顺序：通道已配置 Webhook ID → 签名相关请求头齐全 → 报文是合法 JSON → 调用 PayPal 验签接口。
// 验签失败应答 400；暂时无法完成验签（上游超时、5xx）应答 503，PayPal 会稍后重试。
//
// 事件处理：
//
//	PAYMENT.CAPTURE.COMPLETED  扣款完成 → 支付成功
//	CHECKOUT.ORDER.APPROVED    买家已确认但尚未扣款 → 立即扣款（买家付款后没有跳回平台时靠它完成支付）
//	其它                        只应答
//
// 不校验 transmission_time 的新旧：PayPal 的重试可能持续数天，而重复投递同一事件只会得到同一个支付结果，
// 上层的支付成功处理是幂等的。
func (p *Plugin) Notify(ctx context.Context, req *channel.NotifyRequest) (*channel.NotifyResult, error) {
	fail := func(status int, msg string) (*channel.NotifyResult, error) {
		return &channel.NotifyResult{Ack: jsonAck(status, msg)}, errors.New("paypal: " + msg)
	}
	if req == nil || req.Channel == nil {
		return fail(http.StatusBadRequest, "通知请求不完整")
	}
	c, err := loadConfig(req.Channel)
	if err != nil {
		return &channel.NotifyResult{Ack: jsonAck(http.StatusInternalServerError, "配置错误")}, err
	}
	if c.webhookID == "" {
		return fail(http.StatusInternalServerError, "通道未配置 Webhook ID，无法验证通知")
	}
	for _, k := range []string{"Paypal-Transmission-Id", "Paypal-Transmission-Time", "Paypal-Transmission-Sig", "Paypal-Cert-Url", "Paypal-Auth-Algo"} {
		if req.Header.Get(k) == "" {
			return fail(http.StatusBadRequest, "缺少签名请求头")
		}
	}
	var ev struct {
		EventType string          `json:"event_type"`
		Resource  json.RawMessage `json:"resource"`
	}
	if !json.Valid(req.Body) || json.Unmarshal(req.Body, &ev) != nil || ev.EventType == "" {
		return fail(http.StatusBadRequest, "报文格式错误")
	}
	if err := p.verifyWebhook(ctx, c, req.Header, req.Body); err != nil {
		var ae *apiError
		switch {
		case errors.Is(err, errBadSignature), errors.As(err, &ae):
			return fail(http.StatusBadRequest, "签名验证失败")
		case chutil.IsUnknownOutcome(err):
			return &channel.NotifyResult{Ack: jsonAck(http.StatusServiceUnavailable, "暂时无法验证签名")}, err
		default:
			return &channel.NotifyResult{Ack: jsonAck(http.StatusInternalServerError, "无法验证签名")}, err
		}
	}

	res := &channel.NotifyResult{Ack: jsonAck(http.StatusOK, "")}
	switch ev.EventType {
	case "PAYMENT.CAPTURE.COMPLETED":
		var cp captureJSON
		if json.Unmarshal(ev.Resource, &cp) != nil {
			return fail(http.StatusBadRequest, "报文格式错误")
		}
		if cp.Status != "COMPLETED" {
			return res, nil
		}
		pay, err := c.paidFromCapture(&cp, "")
		if err != nil {
			return &channel.NotifyResult{Ack: jsonAck(http.StatusBadRequest, "扣款信息校验失败")}, err
		}
		if pay.tradeNo == "" {
			// 同一个 PayPal 账户上其它系统产生的扣款不带平台订单号，与本平台无关。
			p.deps.Logger.InfoContext(ctx, "paypal: 收到不带平台订单号的扣款通知，已忽略", "capture_id", cp.ID)
			return res, nil
		}
		res.TradeNo, res.Paid = pay.tradeNo, pay.info
		return res, nil

	case "CHECKOUT.ORDER.APPROVED":
		var o orderJSON
		if json.Unmarshal(ev.Resource, &o) != nil || !validID(o.ID) {
			return fail(http.StatusBadRequest, "报文格式错误")
		}
		res.TradeNo, _, _ = c.paidFromOrder(&o)
		order, err := p.captureOrder(ctx, c, o.ID)
		if err != nil {
			var ae *apiError
			if errors.As(err, &ae) {
				// 上游明确拒绝扣款（付款方式被拒、订单已失效等），重试通知也无济于事：应答成功，订单保持未支付。
				p.deps.Logger.WarnContext(ctx, "paypal: 买家确认后扣款被拒绝", "trade_no", res.TradeNo, "order_id", o.ID, "err", ae.Error())
				return res, nil
			}
			return &channel.NotifyResult{TradeNo: res.TradeNo, Ack: jsonAck(http.StatusServiceUnavailable, "扣款结果未知")}, err
		}
		tradeNo, pay, err := c.paidFromOrder(order)
		if err != nil {
			return &channel.NotifyResult{TradeNo: res.TradeNo, Ack: jsonAck(http.StatusBadRequest, "扣款信息校验失败")}, err
		}
		res.TradeNo = chutil.FirstNonEmpty(tradeNo, res.TradeNo)
		if pay != nil && res.TradeNo != "" {
			res.Paid = pay.info
		}
		return res, nil
	}
	return res, nil
}

// Return 处理买家从 PayPal 跳回平台：对回跳参数 token（即 PayPal 订单号）执行扣款。
//
// 回跳参数本身不带签名，也不可信；支付结果完全以扣款接口的应答为准：
//   - 扣款完成 → 支付成功，上游单号为扣款单号（退款时使用）；
//   - 扣款待定（如电子支票）→ 暂未支付，等 PAYMENT.CAPTURE.COMPLETED 通知；
//   - 买家没有确认付款（取消后也会跳回同一地址）→ 返回可展示的错误。
//
// 结果里的 TradeNo 取 PayPal 订单上记录的平台订单号，网关应以它为准而不是回跳 URL 里的订单号。
func (p *Plugin) Return(ctx context.Context, req *channel.NotifyRequest) (*channel.NotifyResult, error) {
	if req == nil || req.Channel == nil {
		return nil, errors.New("paypal: 回跳请求不完整")
	}
	token := req.Query.Get("token")
	if token == "" {
		token = req.Form.Get("token")
	}
	if !validID(token) {
		return nil, channel.NewError("", "PayPal返回参数错误")
	}
	// 扣款是真实的资金动作：回跳参数来自浏览器，必须与下单时保存的 PayPal 订单号一致才执行
	if req.APITradeNo != "" && token != req.APITradeNo {
		return nil, channel.NewError("", "PayPal订单信息校验失败")
	}
	c, err := loadConfig(req.Channel)
	if err != nil {
		return nil, err
	}
	order, err := p.captureOrder(ctx, c, token)
	if err != nil {
		return nil, asChannelError("PayPal支付未完成：", err)
	}
	tradeNo, pay, err := c.paidFromOrder(order)
	if err != nil {
		return nil, err
	}
	if tradeNo == "" {
		return nil, channel.NewError("", "PayPal订单信息校验失败")
	}
	res := &channel.NotifyResult{TradeNo: tradeNo}
	if pay != nil {
		res.Paid = pay.info
	}
	return res, nil
}
