package bepusdt

import (
	"context"
	"errors"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
	"github.com/nodeloc/goepay/internal/money"
)

// Query 主动查单。未支付、正在链上确认或上游没有这笔交易时返回 (nil, nil)。
//
// 按 Submit 保存的交易 ID（Order.APITradeNo）查询；没有它说明买家还没有走到上游，无单可查。
// 查单应答没有签名，只能依赖 TLS；因此再逐项核对订单号与金额，任何一项对不上都不入账。
func (p *Plugin) Query(ctx context.Context, ch *channel.Channel, o *channel.Order) (*channel.PaidInfo, error) {
	if o == nil || o.TradeNo == "" {
		return nil, errors.New("bepusdt: 订单为空")
	}
	c, err := p.loadConfig(ch)
	if err != nil {
		return nil, err
	}
	if o.APITradeNo == "" {
		return nil, nil
	}
	t, err := p.info(ctx, c, o.APITradeNo)
	if err != nil || t == nil {
		return nil, err
	}
	if string(t.OrderID) != o.TradeNo {
		return nil, errors.New("bepusdt: 上游查单返回的订单号与本单不一致")
	}
	if string(t.Status) != statusSuccess {
		return nil, nil
	}
	amount, err := money.Parse(string(t.Money))
	if err != nil {
		return nil, errors.New("bepusdt: 上游查单结果的金额缺失或格式不正确，不予入账")
	}
	if amount <= 0 || (o.Amount > 0 && amount != o.Amount) {
		return nil, errors.New("bepusdt: 上游查单金额与订单金额不一致，不予入账")
	}
	return &channel.PaidInfo{APITradeNo: string(t.TradeID), Amount: amount}, nil
}

// Close 取消上游还在等待支付的交易，让 BEpusdt 停止监控并释放占用的地址与金额。
//
// 上游没有这笔交易、已过期、已取消或确认失败都视为成功；已支付或正在链上确认时返回错误
// （网关随后会查单：已支付的直接补单入账，确认中的等待回调）。
func (p *Plugin) Close(ctx context.Context, ch *channel.Channel, o *channel.Order) error {
	if o == nil || o.TradeNo == "" {
		return errors.New("bepusdt: 订单为空")
	}
	c, err := p.loadConfig(ch)
	if err != nil {
		return err
	}
	if o.APITradeNo == "" {
		return nil
	}
	t, err := p.info(ctx, c, o.APITradeNo)
	if err != nil || t == nil {
		return err
	}
	if string(t.OrderID) != o.TradeNo {
		return errors.New("bepusdt: 上游交易对应的订单号与本单不一致")
	}
	switch string(t.Status) {
	case statusWaiting:
	case statusSuccess:
		return channel.NewError("", "订单已支付，不能关闭")
	case statusConfirming:
		return channel.NewError("", "已收到转账，正在等待链上确认，不能关闭")
	default: // 已过期 / 已取消 / 确认失败
		return nil
	}
	body, err := signedBody(map[string]any{"trade_id": o.APITradeNo}, c.token)
	if err != nil {
		return err
	}
	env, err := p.call(ctx, c, "/api/v1/order/cancel-transaction", body)
	if err != nil {
		return err
	}
	if !env.ok() {
		return channel.NewError("", "BEpusdt 取消交易失败："+chutil.FirstNonEmpty(env.Message, "未知错误"))
	}
	return nil
}
