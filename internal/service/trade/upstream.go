package trade

import (
	"context"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
)

// 上游订单号：一笔订单在上游通道那边的商户订单号（out_trade_no）。
//
// 平台订单号（trade_no）的格式与其它易支付系统相同。同一个上游商户号 / 应用若还被另一套系统使用，
// 「上游有一笔商户订单号为 X、金额相同、已支付的交易」并不能说明那是本平台的订单 X——它可能是对方系统的订单。
// 攻击者可以在本平台创建一批不提交给上游的订单，让其中一个订单号与对方系统的一笔订单相同，在对方系统付款，
// 再等本平台的主动查单（定时任务、同步跳转落地页、后台补单）把这笔钱也记到本平台的商户名下。
//
// 因此本平台发给上游的商户订单号可以带一个前缀（系统配置 upstream_trade_no_prefix），自成一个命名空间：
//
//   - 定值：下单时取当时的前缀，把 前缀 + trade_no 写进 orders.upstream_no，之后不再变化。修改或清空前缀只影响
//     之后新建的订单；upstream_no 为空的订单（升级前的、未设置前缀时下的）沿用 trade_no。统一经
//     model.Order.UpstreamTradeNo 读取；
//   - 出：交易核心经 channelOrder、分账经 profitshare.channelOrder 把订单交给插件，两处都把上游订单号放进
//     channel.Order.TradeNo——下单、付款码及其撤销、查单、关单、退款、退款查询、分账都由此带上前缀，插件不需要改动；
//   - 入：插件从上游通知 / 同步跳转 / 查单结果里取出的商户订单号必须等于订单的上游订单号（HandleUpstreamNotify、
//     paypage 的同步跳转、各插件查单时的比对）；只有报文里的单号可用时（HandleChannelNotify、投诉同步）用
//     OrderByUpstreamNo 反查。对方系统的订单不带本平台的前缀，对不上任何一笔带前缀的订单；
//   - 对外不变：商户接口、商户回调、买家页面地址、上游通知地址（/pay/notify/{trade_no}）仍然使用 trade_no。

// upstreamPrefix 返回新订单要用的上游订单号前缀；未设置时为空串。
// 库里的值不合法（只可能是绕过设置页直接改库）时拒绝下单：悄悄退回无前缀会让这项保护在无人察觉的情况下失效。
func (s *Service) upstreamPrefix(ctx context.Context) (string, error) {
	if s.d.Conf == nil {
		return "", nil
	}
	p, ok := s.d.Conf.UpstreamTradeNoPrefix(ctx)
	if !ok {
		s.d.Logger.ErrorContext(ctx, "trade: 系统配置「上游订单号前缀」不合法，已拒绝下单；请在后台系统设置中更正",
			"key", sysconf.KeyUpstreamTradeNoPrefix)
		return "", model.Internal("系统配置有误，暂时无法下单，请联系平台处理")
	}
	return p, nil
}

// OrderByUpstreamNo 按上游带回来的商户订单号找订单（Webhook 报文、投诉、mock 买家页等只有这个单号可用的场景）。
// 找不到返回 store.ErrNotFound。带前缀的订单不能用不带前缀的单号找到，反之亦然。
func (s *Service) OrderByUpstreamNo(ctx context.Context, upstreamNo string) (*model.Order, error) {
	if upstreamNo == "" || len(upstreamNo) > 64 {
		return nil, store.ErrNotFound
	}
	o, err := store.OrderGetByUpstreamNo(ctx, s.d.Pool, upstreamNo)
	if err != nil {
		return nil, err
	}
	if o.UpstreamTradeNo() != upstreamNo { // 查询条件已经保证，这里只是防御
		return nil, store.ErrNotFound
	}
	return o, nil
}
