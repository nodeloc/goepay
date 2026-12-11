package epay

import (
	"context"
	"errors"
	"net/url"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
	"github.com/nodeloc/goepay/internal/money"
)

// Query 主动查单（api.php?act=order）。未支付或订单不存在返回 (nil, nil)。
//
// 该接口用商户 ID + 密钥明文鉴权且只接受 GET，密钥会出现在请求 URL 里；
// 出站错误已统一去除 URL，日志里也不要自行拼接它。
func (p *Plugin) Query(ctx context.Context, ch *channel.Channel, o *channel.Order) (*channel.PaidInfo, error) {
	if o == nil {
		return nil, errors.New("epay: 订单为空")
	}
	c, err := p.loadConfig(ch)
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	q.Set("act", "order")
	q.Set("pid", c.pid)
	q.Set("key", c.key)
	q.Set("out_trade_no", o.TradeNo)
	_, r, err := p.request(ctx, c.apiURL+"api.php?"+q.Encode(), nil)
	if err != nil {
		if errors.Is(err, errNotJSON) {
			return nil, &chutil.NetError{Err: errors.New("上游返回数据解析失败")}
		}
		return nil, err
	}
	switch r.str("code") {
	case "1":
	case "-1": // 订单不存在：买家尚未在上游创建订单
		return nil, nil
	default:
		return nil, channel.NewError("", "上游查单失败："+chutil.FirstNonEmpty(r.str("msg"), "未知错误"))
	}
	if r.str("status") != "1" {
		return nil, nil
	}
	// 查单响应没有签名，只能依赖 TLS（loadConfig 已要求 https）；再逐项核对，
	// 缺少金额、金额或订单号与本单不符时一律不入账（返回错误，由人工或后续通知处理）。
	if out := r.str("out_trade_no"); out != "" && out != o.TradeNo {
		return nil, errors.New("epay: 上游查单返回的订单号与本单不一致")
	}
	s := r.str("money")
	if s == "" {
		return nil, errors.New("epay: 上游查单结果缺少金额，不予入账")
	}
	amt, err := money.Parse(s)
	if err != nil {
		return nil, errors.New("epay: 上游返回的金额格式不正确")
	}
	if amt <= 0 || (o.Amount > 0 && amt != o.Amount) {
		return nil, errors.New("epay: 上游查单金额与订单金额不一致，不予入账")
	}
	return &channel.PaidInfo{
		APITradeNo: r.str("trade_no"),
		Buyer:      r.str("buyer"),
		PaidAt:     chutil.ParseBeijing("2006-01-02 15:04:05", r.str("endtime")),
		Amount:     amt,
	}, nil
}
