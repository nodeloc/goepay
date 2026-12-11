package sysconf

import (
	"context"

	"github.com/nodeloc/goepay/internal/model"
)

// 上游通道相关的配置项。

// KeyUpstreamTradeNoPrefix 是「上游订单号前缀」：发给上游通道的商户订单号 = 前缀 + 平台订单号。
//
// 平台订单号的格式（yyyyMMddHHmmss + 5 位数字）与其它易支付系统相同。同一个上游商户号 / 应用如果还被另一套系统
// （迁移期间并行运行的旧系统、另一套 GoePay）使用，两边的商户订单号就在同一个命名空间里：对方系统里一笔已付款的订单
// 可能与本平台一笔从未提交给上游的订单同号，主动查单会把它当成自己的订单入账。设置前缀后本平台的订单号自成一个命名空间。
//
// 前缀在下单时写进订单（orders.upstream_no），之后修改或清空都不影响已有订单；只有超级管理员可以修改。
const KeyUpstreamTradeNoPrefix = "upstream_trade_no_prefix"

func init() {
	Register(
		Def{Key: KeyUpstreamTradeNoPrefix, Group: GroupOrder, Title: "上游订单号前缀", Type: TypeString, SuperOnly: true,
			Check: func(v string) error {
				if !model.ValidUpstreamPrefix(v) {
					return model.BadRequest("「上游订单号前缀」只能是字母开头的 1 到 %d 位字母或数字", model.MaxUpstreamPrefixLen)
				}
				return nil
			},
			Note: "发给上游通道（支付宝、微信、易支付上游等）的商户订单号 = 前缀 + 平台订单号；留空则直接使用平台订单号。" +
				"字母开头、最多 8 位字母或数字，例如 GP。上游商户号不应与其它系统共用；确实需要并行运行时（例如从旧系统迁移期间）必须设置，" +
				"两套 GoePay 共用同一上游账户时须使用不同的前缀。只对之后新建的订单生效，已有订单沿用下单时的单号；" +
				"商户接口、商户回调与后台展示的订单号不变"},
	)
}

// UpstreamTradeNoPrefix 返回当前生效的上游订单号前缀；未设置时为空串。
// 库里的值不合法（只可能是绕过设置页直接改库）时 ok 为 false，调用方应当拒绝继续而不是悄悄退回无前缀。
func (s *Service) UpstreamTradeNoPrefix(ctx context.Context) (prefix string, ok bool) {
	p := s.GetString(ctx, KeyUpstreamTradeNoPrefix)
	if p == "" {
		return "", true
	}
	if !model.ValidUpstreamPrefix(p) {
		return "", false
	}
	return p, true
}
