package trade

import (
	"context"
	"strings"
	"unicode/utf8"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/store"
)

// maxRefundReason 是保存（并发给上游）的退款原因的最大字符数。
const maxRefundReason = 500

// refundReason 整理退款原因：保存下来的与发给上游的必须是同一份，重发退款时才能与首次请求完全一致。
func refundReason(s string) string {
	s = strings.TrimSpace(strings.ReplaceAll(strings.ToValidUTF8(s, ""), "\x00", ""))
	if utf8.RuneCountInString(s) > maxRefundReason {
		s = string([]rune(s)[:maxRefundReason])
	}
	return s
}

// checkUpstreamTradeUnique 在原路退款之前确认：订单记录的上游单号没有同时记在另一笔已支付的订单上。
//
// 一笔上游交易只能对应一笔订单。多数上游按上游单号退款，如果有人设法让自己的订单记下了别人那笔交易的单号
// （例如伪造通知），对自己的订单发起退款就会退掉别人的交易。出现重复时无法自动判断哪一笔是真的，两边都拒绝、转人工。
func (s *Service) checkUpstreamTradeUnique(ctx context.Context, o *model.Order, p channel.Plugin, ch *channel.Channel) error {
	others, err := store.OrdersPaidByAPITradeNo(ctx, s.d.Pool, o.APITradeNo, o.TradeNo, 100)
	if err != nil {
		return err
	}
	for i := range others {
		same, err := s.sameUpstreamAccount(ctx, o, p, ch, &others[i])
		if err != nil {
			return err
		}
		if same {
			s.d.Logger.WarnContext(ctx, "trade: 两笔订单记录了同一个上游单号，已拒绝原路退款，请到上游核实",
				"trade_no", o.TradeNo, "other_trade_no", others[i].TradeNo, "merchant_id", o.MerchantID, "other_merchant_id", others[i].MerchantID)
			return model.Rejected("该订单的上游单号与另一笔订单重复，为避免退错款已停止自动退款，请联系平台核实")
		}
	}
	return nil
}

// sameUpstreamAccount 判断两笔上游单号相同的订单是否指向同一笔上游交易（见 channel.Info.GlobalTradeNo）。
func (s *Service) sameUpstreamAccount(ctx context.Context, o *model.Order, p channel.Plugin, ch *channel.Channel, other *model.Order) (bool, error) {
	if o.ChannelID == other.ChannelID && o.SubChannelID == other.SubChannelID {
		return true, nil
	}
	row, _, err := s.channelRow(ctx, other.ChannelID)
	if err != nil {
		if _, ok := model.AsBizError(err); ok {
			return false, nil // 通道已不存在：无从比较
		}
		return false, err
	}
	op, ok := channel.Get(row.Plugin)
	if !ok {
		return false, nil
	}
	info := p.Info()
	if info.GlobalTradeNo && op.Info().GlobalTradeNo {
		return true, nil
	}
	if op.Info().Name != info.Name {
		return false, nil
	}
	_, _, och, err := s.channelFor(ctx, other)
	if err != nil {
		if _, ok := model.AsBizError(err); ok {
			return true, nil // 同一种插件但参数已不可用：分辨不了，按重复处理
		}
		return false, err
	}
	compared := false
	for _, in := range info.Inputs {
		if !in.Required || in.Secret {
			continue
		}
		compared = true
		if strings.TrimSpace(ch.Config[in.Key]) != strings.TrimSpace(och.Config[in.Key]) {
			return false, nil
		}
	}
	return compared || o.ChannelID == other.ChannelID, nil
}
