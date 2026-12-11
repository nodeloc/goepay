package stripe

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
)

// signatureTolerance 是 Webhook 时间戳与本机时间允许的最大偏差，用来限制重放窗口。
const signatureTolerance = 5 * time.Minute

func jsonAck(status int, body string) channel.Ack {
	return channel.Ack{Status: status, ContentType: "application/json; charset=utf-8", Body: []byte(body)}
}

// verifySignature 校验 Stripe-Signature 头。
//
// 头的格式为 t=<秒级时间戳>,v1=<十六进制签名>[,v1=…][,v0=…]；待签名内容是「时间戳 + "." + 原始请求体」，
// 算法为 HMAC-SHA256，密钥是 Webhook 端点的签名密钥。密钥轮换期间会同时带多个 v1，任意一个匹配即通过。
// 签名以常数时间比较；时间戳偏差超过 5 分钟的请求即使签名正确也拒绝。
func verifySignature(secret, header string, body []byte, now time.Time) error {
	var (
		ts   string
		sigs [][]byte
	)
	for _, part := range strings.Split(header, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		switch k {
		case "t":
			ts = v
		case "v1":
			if sig, err := hex.DecodeString(v); err == nil && len(sig) > 0 {
				sigs = append(sigs, sig)
			}
		}
	}
	sec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil || sec <= 0 {
		return errors.New("签名头缺少时间戳")
	}
	if len(sigs) == 0 {
		return errors.New("签名头缺少 v1 签名")
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(ts))
	mac.Write([]byte{'.'})
	mac.Write(body)
	want := mac.Sum(nil)
	matched := false
	for _, sig := range sigs {
		if hmac.Equal(sig, want) {
			matched = true
		}
	}
	if !matched {
		return errors.New("签名校验失败")
	}
	if d := now.Sub(time.Unix(sec, 0)); d > signatureTolerance || d < -signatureTolerance {
		return errors.New("时间戳超出允许的 5 分钟偏差")
	}
	return nil
}

// event 是 Webhook 事件中本插件用到的字段。
type event struct {
	Type    string `json:"type"`
	Created int64  `json:"created"`
	Data    struct {
		Object json.RawMessage `json:"object"`
	} `json:"data"`
}

// Notify 验签并解析 Stripe Webhook。
//
// 处理的事件：
//
//	checkout.session.completed               payment_status=paid 时为支付成功；unpaid 表示异步支付方式尚未到账，只应答
//	checkout.session.async_payment_succeeded 异步支付方式到账，支付成功
//	其它（async_payment_failed、expired 等）  只应答，不产生支付结果
//
// 应答 2xx 表示已收到；验签失败返回 400，Stripe 会按退避策略重试。
// 同一个 Stripe 账户的其它业务也可能触发这些事件：不是 payment 模式或不带平台订单号的会话直接忽略。
func (p *Plugin) Notify(ctx context.Context, req *channel.NotifyRequest) (*channel.NotifyResult, error) {
	fail := func(msg string) (*channel.NotifyResult, error) {
		return &channel.NotifyResult{Ack: jsonAck(http.StatusBadRequest, `{"error":"rejected"}`)}, errors.New("stripe: " + msg)
	}
	if req == nil || req.Channel == nil {
		return fail("通知请求不完整")
	}
	c, err := loadConfig(req.Channel, false)
	if err != nil {
		return &channel.NotifyResult{Ack: jsonAck(http.StatusBadRequest, `{"error":"rejected"}`)}, err
	}
	if c.webhookSecret == "" {
		return fail("通道未配置 Webhook 签名密钥，无法验证通知")
	}
	if len(req.Body) == 0 {
		return fail("通知内容为空")
	}
	if err := verifySignature(c.webhookSecret, req.Header.Get("Stripe-Signature"), req.Body, p.deps.Now()); err != nil {
		return fail(err.Error())
	}
	var ev event
	if err := json.Unmarshal(req.Body, &ev); err != nil || ev.Type == "" {
		return fail("通知不是合法的事件报文")
	}
	res := &channel.NotifyResult{Ack: jsonAck(http.StatusOK, `{"received":true}`)}
	if !strings.HasPrefix(ev.Type, "checkout.session.") {
		return res, nil
	}
	var s session
	if err := json.Unmarshal(ev.Data.Object, &s); err != nil {
		return fail("通知中的会话数据解析失败")
	}
	if s.Mode != "payment" || s.tradeNo() == "" {
		return res, nil
	}
	res.TradeNo = s.tradeNo()
	switch ev.Type {
	case "checkout.session.completed":
		if s.PaymentStatus != "paid" {
			return res, nil
		}
	case "checkout.session.async_payment_succeeded":
	default:
		return res, nil
	}
	paid, err := paidFromSession(c, &s)
	if err != nil {
		fr, _ := fail("通知的货币与通道配置的结算货币不一致")
		fr.TradeNo = res.TradeNo
		return fr, err
	}
	if ev.Created > 0 {
		paid.PaidAt = time.Unix(ev.Created, 0)
	}
	res.Paid = paid
	return res, nil
}
