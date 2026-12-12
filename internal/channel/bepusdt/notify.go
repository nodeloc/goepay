package bepusdt

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/money"
)

func ack(status int, body string) channel.Ack {
	return channel.Ack{Status: status, ContentType: "text/plain; charset=utf-8", Body: []byte(body)}
}

// str 读取报文里的字符串字段；不是字符串时返回空串。
func str(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

// num 读取报文里的数字字段原文；不是数字时返回空串。
func num(m map[string]any, key string) string {
	n, _ := m[key].(json.Number)
	return n.String()
}

// Notify 验签并解析 BEpusdt 的回调。
//
// 回调是一段 JSON（POST）：trade_id、order_id、amount（法币金额，数字）、actual_amount（加密货币数量）、
// token（收款地址）、block_transaction_id（链上交易哈希）、status、signature。除支付成功（status=2）外，
// BEpusdt 还会在等待支付期间每分钟推送一次 status=1，并在超时后推送 status=3：这些通知验签通过后只应答、不入账。
//
// 应答：HTTP 200 表示已收到（BEpusdt 只看状态码，文档约定正文为 ok）；验签失败返回 400，
// 让它把这次回调记为失败并按自己的退避策略重试，同时在它的后台留下可见的失败记录。
func (p *Plugin) Notify(ctx context.Context, req *channel.NotifyRequest) (*channel.NotifyResult, error) {
	res, err := p.parse(ctx, req)
	if err != nil {
		return &channel.NotifyResult{Ack: ack(http.StatusBadRequest, "fail")}, err
	}
	res.Ack = ack(http.StatusOK, "ok")
	return res, nil
}

func (p *Plugin) parse(ctx context.Context, req *channel.NotifyRequest) (*channel.NotifyResult, error) {
	if req == nil || req.Channel == nil {
		return nil, errors.New("bepusdt: 通知请求不完整")
	}
	c, err := p.loadConfig(req.Channel)
	if err != nil {
		return nil, err
	}
	m, err := decodeObject(req.Body)
	if err != nil {
		return nil, err
	}
	// 待签名串不做转义：值里出现 & 会让同一个签名对应另一种参数切分。正常回调的各字段
	// （订单号、地址、哈希）都不含它，出现即拒绝。
	for k, v := range m {
		s, _ := v.(string)
		if strings.Contains(s, "&") || strings.ContainsAny(k, "&=") {
			return nil, errors.New("bepusdt: 通知参数含非法字符")
		}
	}
	if !verify(m, c.token) {
		return nil, errors.New("bepusdt: 签名校验失败")
	}
	orderID := str(m, "order_id")
	if orderID == "" {
		return nil, errors.New("bepusdt: 通知缺少商户订单号")
	}
	res := &channel.NotifyResult{TradeNo: orderID}
	if num(m, "status") != statusSuccess {
		return res, nil
	}
	// 金额必须存在且为正数：网关按它核对订单金额，缺失或为 0 的通知不能当作支付成功。
	// 取 JSON 里的数字原文解析（两位小数以内），不经过浮点数。
	amount, err := money.Parse(num(m, "amount"))
	if err != nil || amount <= 0 {
		return nil, errors.New("bepusdt: 通知的金额缺失或格式不正确")
	}
	tradeID := str(m, "trade_id")
	if tradeID == "" {
		return nil, errors.New("bepusdt: 通知缺少交易 ID")
	}
	// 实付的加密货币数量与链上交易哈希没有对应的订单字段，记进日志供对账。
	p.deps.Logger.InfoContext(ctx, "bepusdt: 收到支付成功通知",
		"trade_no", orderID, "trade_id", tradeID, "trade_type", c.tradeType,
		"actual_amount", chainAmount(m), "address", str(m, "token"), "tx", str(m, "block_transaction_id"))
	res.Paid = &channel.PaidInfo{APITradeNo: tradeID, Amount: amount}
	return res, nil
}

// chainAmount 取回调里的加密货币数量：协议文档写的是数字，实际发出的是字符串，两种都接受。
func chainAmount(m map[string]any) string {
	if s := str(m, "actual_amount"); s != "" {
		return s
	}
	return num(m, "actual_amount")
}
