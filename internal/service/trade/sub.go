package trade

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/store"
)

// 子通道：商户挂在某个平台通道下的自有参数（自己的商户号、密钥、收款账号等）。
//
//   - 已启用的子通道随路由快照一起载入（TTL 与失效广播沿用 cache.go 的机制，见 InvalidateSubChannels）；
//   - 选路先按原有规则选出平台通道，再在「该商户挂在这条通道下」的子通道里按金额区间过滤、按权重随机选一个，
//     记到 orders.sub_channel_id；商户在该通道下没有可用子通道时不使用子通道（通道设置了「必须使用子通道」则不可用）；
//   - 之后这笔订单每一次调用插件（发起支付、查单、关单、退款、通知验签、分账）都经 channelFor，
//     由 overlaySub 把子通道里非空的覆盖项叠加到通道参数上；只叠加插件声明为可覆盖（channel.Input.Sub）的键；
//   - 订单用过的子通道之后被停用 / 删除：已停用的仍能读到参数；已删除的直接报错，绝不退回平台通道自身的参数
//     （那会把退款、查单发到另一个收款主体上）。
//
// 没有任何子通道、通道也没有开启「必须使用子通道」时，本文件的逻辑都是空操作，选路与调用结果与原先完全一致。

// extSubChannel 是 orders.ext 里记录「商户下单时指定的子通道」的键（收银台稍后选路时用）。
const extSubChannel = "sub_channel"

type subKey struct {
	merchantID int64
	channelID  int64
}

// subBuiltKey 是 routing.built 里叠加后通道实例的键。
type subBuiltKey struct {
	channelID int64
	subID     int64
}

type builtSub struct {
	sub  *model.SubChannel
	base *channel.Channel
	ch   *channel.Channel
}

// loadSubChannels 把已启用的子通道载入路由快照。
func (s *Service) loadSubChannels(ctx context.Context, rt *routing) error {
	subs, err := store.SubChannelsEnabled(ctx, s.d.Pool)
	if err != nil {
		return err
	}
	rt.subs = make(map[int64]*model.SubChannel, len(subs))
	rt.subsFor = make(map[subKey][]*model.SubChannel, len(subs))
	for i := range subs {
		sc := &subs[i]
		// 商户自助添加的子通道只在商户直清通道下生效：平台代收通道的款项必须进平台账户。
		// （通道事后被改成平台代收时，这些子通道不再参与新订单；已下的订单仍能按 ID 读到参数。）
		if c := rt.channels[sc.ChannelID]; sc.Source == model.SubSourceMerchant && (c == nil || c.Mode != model.ChannelModeDirect) {
			continue
		}
		rt.subs[sc.ID] = sc
		k := subKey{sc.MerchantID, sc.ChannelID}
		rt.subsFor[k] = append(rt.subsFor[k], sc)
	}
	return nil
}

// InvalidateSubChannels 使子通道缓存失效（新增、修改、审核、启停、删除子通道之后调用）。
func (s *Service) InvalidateSubChannels(ctx context.Context) {
	s.invalidateRouting(ctx, invSubChannels)
}

// subInRange 判断金额是否落在子通道的金额区间内；amount 为 0 表示金额未定，不过滤。
func subInRange(sc *model.SubChannel, amount money.Amount) bool {
	if amount <= 0 {
		return true
	}
	if sc.PayMin != nil && *sc.PayMin > 0 && amount < *sc.PayMin {
		return false
	}
	if sc.PayMax != nil && *sc.PayMax > 0 && amount > *sc.PayMax {
		return false
	}
	return true
}

// pickSub 在候选子通道中按金额区间过滤后按权重随机选一个；权重为 0 的不参与自动选择。没有可选的返回 nil。
func pickSub(list []*model.SubChannel, amount money.Amount) *model.SubChannel {
	var (
		cands []*model.SubChannel
		total int
	)
	for _, sc := range list {
		if sc.Weight <= 0 || !subInRange(sc, amount) {
			continue
		}
		cands = append(cands, sc)
		total += sc.Weight
	}
	switch len(cands) {
	case 0:
		return nil
	case 1:
		return cands[0]
	}
	x := rand.IntN(total)
	for _, sc := range cands {
		if x < sc.Weight {
			return sc
		}
		x -= sc.Weight
	}
	return cands[len(cands)-1]
}

// attachSub 在平台通道选定之后为商户挑选子通道（route 的收尾步骤）。forced 表示通道是后台 / 内部指定的。
//
// 余额充值的钱必须进平台账户，不使用子通道。通道开启了「必须使用子通道」而商户没有可用子通道时，
// 该通道对这笔订单不可用（后台指定通道做测试时除外）。
func (s *Service) attachSub(rt *routing, m *model.Merchant, bizType int16, amount money.Amount, forced bool, r *routeResult) (*routeResult, error) {
	if len(rt.subsFor) == 0 && !r.ch.SubRequired {
		return r, nil
	}
	if bizType != model.BizRecharge {
		if sc := pickSub(rt.subsFor[subKey{m.ID, r.ch.ID}], amount); sc != nil {
			r.sub = sc
			return r, nil
		}
	}
	if r.ch.SubRequired && !forced {
		return nil, model.ErrNoChannel.WithMsg("当前支付通道需要先配置子通道，请联系平台处理")
	}
	return r, nil
}

// subMissing 判断通道开启了「必须使用子通道」而这笔订单选不出子通道（自动选路时据此把它排除在候选之外，
// 避免随机选中后整笔下单失败）。未开启该开关的通道恒为 false。
func (rt *routing) subMissing(m *model.Merchant, c *model.Channel, bizType int16, amount money.Amount) bool {
	if c == nil || !c.SubRequired {
		return false
	}
	if bizType == model.BizRecharge {
		return true
	}
	for _, sc := range rt.subsFor[subKey{m.ID, c.ID}] {
		if sc.Weight > 0 && subInRange(sc, amount) {
			return false
		}
	}
	return true
}

// routeToSub 按商户下单时指定的子通道选路（商户 API 的 channel_id 参数）。
//
// 子通道必须属于该商户且已启用；它所属的平台通道必须与支付方式匹配、此刻可用，并且没有被商户组规则排除：
// 规则为「关闭」时拒绝，为「指定通道」时必须就是这条通道，为「轮询组」时必须是组内成员。费率仍取组规则 / 通道费率。
func (s *Service) routeToSub(ctx context.Context, rt *routing, m *model.Merchant, payTypeName, device string,
	bizType int16, amount money.Amount, subID int64) (*routeResult, error) {
	sc := rt.subs[subID]
	if sc == nil || sc.MerchantID != m.ID {
		return nil, model.ErrNoChannel.WithMsg("指定的子通道(channel_id)不存在或未启用")
	}
	if bizType == model.BizRecharge {
		return nil, model.ErrNoChannel.WithMsg("余额充值不能使用子通道")
	}
	c := rt.channels[sc.ChannelID]
	pt := rt.findPayType(payTypeName, device)
	if pt == nil {
		return nil, model.ErrNoChannel.WithMsg("支付方式(type)不存在或未开启")
	}
	if c == nil || c.PayTypeID != pt.ID {
		return nil, model.ErrNoChannel.WithMsg("指定的子通道(channel_id)与支付方式不匹配")
	}
	rule := rt.rules[ruleKey{m.GroupID, pt.ID}]
	if rule != nil {
		allowed := true
		switch rule.Mode {
		case model.RuleOff:
			return nil, model.ErrNoChannel.WithMsg("当前商户未开通该支付方式")
		case model.RuleChannel:
			allowed = rule.ChannelID != nil && *rule.ChannelID == c.ID
		case model.RuleRoll:
			allowed = false
			if rule.RollID != nil {
				if roll := rt.rolls[*rule.RollID]; roll != nil && roll.Status == model.StatusOn {
					for _, it := range roll.Items {
						if it.ChannelID == c.ID {
							allowed = true
							break
						}
					}
				}
			}
		}
		if !allowed {
			return nil, model.ErrNoChannel.WithMsg("指定的子通道(channel_id)所属通道未对当前商户开放")
		}
	}
	if !s.usable(ctx, c, pt.ID, bizType, amount, s.now(), nil) {
		return nil, model.ErrNoChannel
	}
	if !subInRange(sc, amount) {
		return nil, model.ErrNoChannel.WithMsg("订单金额不在指定子通道(channel_id)的限额范围内")
	}
	res := &routeResult{payType: pt, ch: c, rateBP: c.RateBP, sub: sc}
	if rule != nil && rule.RateBP != nil {
		res.rateBP = *rule.RateBP
	}
	return checkRate(res)
}

// overlaySub 把子通道的覆盖项叠加到通道参数上，返回新的通道实例（不修改 base）。
func (s *Service) overlaySub(ctx context.Context, rt *routing, row *model.Channel, p channel.Plugin, base *channel.Channel, subID int64) (*channel.Channel, error) {
	sc := rt.subs[subID]
	cached := sc != nil
	if sc == nil {
		// 不在快照里：下单之后被停用了，或者刚刚新增 / 已被删除
		var err error
		if sc, err = store.SubChannelGet(ctx, s.d.Pool, subID); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil, model.ErrNoChannel.WithMsg("订单使用的子通道已不存在")
			}
			return nil, err
		}
	}
	if sc.ChannelID != row.ID {
		return nil, model.ErrNoChannel.WithMsg("订单使用的子通道与支付通道不匹配")
	}
	key := subBuiltKey{row.ID, subID}
	if cached {
		if v, ok := rt.built.Load(key); ok {
			if b := v.(*builtSub); b.sub == sc && b.base == base {
				return b.ch, nil
			}
		}
	}
	over := map[string]string{}
	if err := s.d.Secret.OpenJSON(sc.Config, &over); err != nil {
		return nil, fmt.Errorf("trade: 解密子通道 %d 的参数失败：%w", sc.ID, err)
	}
	cp := *base
	cp.SubID = sc.ID
	cp.Config = make(map[string]string, len(base.Config)+len(over))
	for k, v := range base.Config {
		cp.Config[k] = v
	}
	// 只认插件此刻声明为可覆盖的键：即使库里存了别的键（插件升级后收回了声明）也不会生效
	for _, in := range p.Info().Inputs {
		if !in.Sub {
			continue
		}
		if v := over[in.Key]; v != "" {
			cp.Config[in.Key] = v
		}
	}
	if cached {
		rt.built.Store(key, &builtSub{sub: sc, base: base, ch: &cp})
	}
	return &cp, nil
}

// ChannelForOrder 返回订单所用通道的行、插件实例与解密后的通道参数（已叠加订单所用子通道的覆盖项）。
// 与交易核心内部发起支付 / 退款时用的是同一份参数；分账等扩展功能调用上游时必须经由它取通道。
func (s *Service) ChannelForOrder(ctx context.Context, o *model.Order) (*model.Channel, channel.Plugin, *channel.Channel, error) {
	if o == nil {
		return nil, nil, nil, model.NotFound("订单不存在")
	}
	return s.channelFor(ctx, o)
}

// ChannelWithSub 与 ChannelForOrder 相同，但直接按（通道，子通道）取；subChannelID 为 0 表示不使用子通道。
// 用于没有订单的场景（如向上游登记分账接收方）。
func (s *Service) ChannelWithSub(ctx context.Context, channelID, subChannelID int64) (*model.Channel, channel.Plugin, *channel.Channel, error) {
	return s.channelWithSub(ctx, channelID, subChannelID)
}

// OrderChannel 返回订单所用通道的行与解密后的通道参数（已叠加子通道覆盖项），供买家页面做同步跳转验签、
// 模拟支付等用途。与 ChannelForOrder 的区别：不要求插件已注册（调用方自己按 row.Plugin 判断），
// 订单尚未选路、通道或子通道已不存在时统一返回 store.ErrNotFound。
func (s *Service) OrderChannel(ctx context.Context, o *model.Order) (*model.Channel, *channel.Channel, error) {
	if o == nil || o.ChannelID <= 0 {
		return nil, nil, store.ErrNotFound
	}
	row, rt, err := s.channelRow(ctx, o.ChannelID)
	if err != nil {
		if errors.Is(err, model.ErrNoChannel) {
			return nil, nil, store.ErrNotFound
		}
		return nil, nil, err
	}
	ch, err := s.buildChannel(rt, row)
	if err != nil {
		return nil, nil, err
	}
	if o.SubChannelID != 0 {
		p, ok := channel.Get(row.Plugin)
		if !ok {
			return nil, nil, store.ErrNotFound
		}
		if ch, err = s.overlaySub(ctx, rt, row, p, ch, o.SubChannelID); err != nil {
			if errors.Is(err, model.ErrNoChannel) {
				return nil, nil, store.ErrNotFound
			}
			return nil, nil, err
		}
	}
	return row, ch, nil
}
