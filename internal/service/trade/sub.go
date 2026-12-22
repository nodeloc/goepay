package trade

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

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
//     （那会把退款、查单发到另一个收款主体上）；
//   - 平台代收通道下，会改变收款方的标识（channel.Input.SubPayee：子商户号、商户授权令牌等）同样不能由子通道覆盖：
//     钱会直接进商户账户，平台却又给商户记一遍余额。这样的子通道不参与选路，已选定它的订单也不能再发起支付
//     （checkSubPayee）；但已经下的单仍能取到参数，照常验签、查单、关单、退款；
//   - 凭证必须成套覆盖（channel.Info.SubMissingCredentials）：只换了其中几项的子通道不参与选路，也取不到参数，
//     补齐后恢复；没有填写的选填凭证不沿用平台通道的（channel.Info.MergeSub）；
//   - 平台代收的订单（支付成功后给商户记余额）只能使用「只覆盖标识类参数」的子通道（channel.Input.SubIdent）。覆盖了商户号、密钥、证书、验签公钥等凭证的子通道只有商户直清才能用：
//     它在平台代收通道下不参与选路（loadSubChannels），已经用了它的平台代收订单也不再能取到通道参数（overlaySub）。
//     否则有权编辑子通道的人可以挂上自己的密钥、伪造支付成功通知，凭空给商户记余额。subchannel 服务在保存时
//     已按同一规则拒绝，这里是针对库里已有数据（以及通道事后从直清改成代收）的第二道检查。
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
	cred []string // 子通道覆盖的凭证类参数名（见 channel.Info.SubCredentialKeys）；非空时只有商户直清才能使用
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
		c := rt.channels[sc.ChannelID]
		if sc.Source == model.SubSourceMerchant && (c == nil || c.Mode != model.ChannelModeDirect) {
			continue
		}
		// 平台代收通道下覆盖了凭证或收款方的、凭证不成套的子通道（无论谁添加的）不参与选路
		if c != nil {
			if reason, keys := s.subProblem(rt, c, sc); reason != "" {
				s.warnSub(ctx, sc, reason, keys)
				continue
			}
		}
		rt.subs[sc.ID] = sc
		k := subKey{sc.MerchantID, sc.ChannelID}
		rt.subsFor[k] = append(rt.subsFor[k], sc)
	}
	return nil
}

// 子通道不能用于收款的原因（写进告警日志）。
const (
	subBadCredential = "平台代收通道下的子通道覆盖了收款凭证，已停止使用；请在后台清除这些参数，或把通道改为商户直清"
	subBadPayee      = "平台代收通道下的子通道改变了收款方，款项会直接进商户账户而平台又给商户记余额，已停止用于新的支付；" +
		"请停用该子通道，或把它建在商户直清通道下"
	subBadIncomplete = "子通道只覆盖了一部分收款凭证，已停止使用；请在后台补齐缺少的参数"
)

// subProblem 判断子通道能否在通道当前的模式下用于新的支付；不能时返回原因与有关的参数名。
// 插件未注册或参数解不开时不判断：这样的子通道本来就用不了（channelWithSub / overlaySub 会报错）。
func (s *Service) subProblem(rt *routing, c *model.Channel, sc *model.SubChannel) (string, []string) {
	p, ok := channel.Get(c.Plugin)
	if !ok {
		return "", nil
	}
	over := map[string]string{}
	if s.d.Secret.OpenJSON(sc.Config, &over) != nil {
		return "", nil
	}
	info := p.Info()
	if c.Mode != model.ChannelModeDirect {
		if cred := info.SubCredentialKeys(over); len(cred) > 0 {
			return subBadCredential, cred
		}
	}
	base, err := s.buildChannel(rt, c)
	if err != nil {
		return "", nil
	}
	if c.Mode != model.ChannelModeDirect {
		if payee := info.SubPayeeKeys(base.Config, over); len(payee) > 0 {
			return subBadPayee, payee
		}
	}
	if missing := info.SubMissingCredentials(base.Config, over); len(missing) > 0 {
		return subBadIncomplete, inputKeys(missing)
	}
	return "", nil
}

func inputKeys(list []channel.Input) []string {
	out := make([]string, len(list))
	for i := range list {
		out[i] = list[i].Key
	}
	return out
}

// checkSubPayee 在发起支付前拦住「平台代收的订单使用了会改变收款方的子通道」：规则收紧之前已经选定子通道、
// 但还没有付款的订单。只用于发起支付，查单、验签、退款不受影响。
func (s *Service) checkSubPayee(ctx context.Context, o *model.Order, p channel.Plugin, ch *channel.Channel) error {
	if o.SubChannelID == 0 || o.ChannelMode == model.ChannelModeDirect {
		return nil
	}
	_, _, base, err := s.channelWithSub(ctx, o.ChannelID, 0, nil)
	if err != nil {
		return err
	}
	keys := p.Info().SubPayeeKeys(base.Config, ch.Config)
	if len(keys) == 0 {
		return nil
	}
	s.d.Logger.WarnContext(ctx, "trade: "+subBadPayee, "trade_no", o.TradeNo, "sub_channel_id", o.SubChannelID,
		"channel_id", o.ChannelID, "merchant_id", o.MerchantID, "keys", keys)
	return model.ErrNoChannel.WithMsg("订单使用的子通道已停止收款，请重新下单或联系平台处理")
}

// warnSub 记一条告警：子通道的参数不符合规则，已停止使用。
// 同一个子通道（按最后修改时间）在本进程内只告警一次，避免每次刷新路由快照都刷屏。
func (s *Service) warnSub(ctx context.Context, sc *model.SubChannel, reason string, keys []string) {
	if prev, loaded := s.subWarned.Swap(sc.ID, sc.UpdatedAt); loaded && prev.(time.Time).Equal(sc.UpdatedAt) {
		return
	}
	s.d.Logger.WarnContext(ctx, "trade: "+reason,
		"sub_channel_id", sc.ID, "channel_id", sc.ChannelID, "merchant_id", sc.MerchantID, "keys", keys)
}

// errCredentialSub 是平台代收订单用到了覆盖凭证的子通道时的错误。
var errCredentialSub = model.ErrNoChannel.WithMsg("订单使用的子通道在平台代收通道下覆盖了收款凭证，已停止使用，请联系平台处理")

// errIncompleteSub 是订单用到了凭证不成套的子通道时的错误。
var errIncompleteSub = model.ErrNoChannel.WithMsg("订单使用的子通道只填写了一部分收款凭证，已停止使用，请补齐后重试")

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
//
// direct 表示这次调用属于商户直清（订单下单时的通道模式；没有订单时取通道当前的模式）。不是直清时，
// 覆盖了凭证类参数的子通道一律拒绝（见文件头说明）。
func (s *Service) overlaySub(ctx context.Context, rt *routing, row *model.Channel, p channel.Plugin, base *channel.Channel, subID int64, direct bool) (*channel.Channel, error) {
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
				if !direct && len(b.cred) > 0 {
					s.warnSub(ctx, sc, subBadCredential, b.cred)
					return nil, errCredentialSub
				}
				return b.ch, nil
			}
		}
	}
	over := map[string]string{}
	if err := s.d.Secret.OpenJSON(sc.Config, &over); err != nil {
		return nil, fmt.Errorf("trade: 解密子通道 %d 的参数失败：%w", sc.ID, err)
	}
	cred := p.Info().SubCredentialKeys(over)
	if !direct && len(cred) > 0 {
		s.warnSub(ctx, sc, subBadCredential, cred)
		return nil, errCredentialSub
	}
	// 凭证不成套的子通道不能用于任何调用：用一方的公钥验签、用另一方的私钥退款，正是要防的情形
	if missing := p.Info().SubMissingCredentials(base.Config, over); len(missing) > 0 {
		s.warnSub(ctx, sc, subBadIncomplete, inputKeys(missing))
		return nil, errIncompleteSub
	}
	cp := *base
	cp.SubID = sc.ID
	// 只认插件此刻声明为可覆盖的键：即使库里存了别的键（插件升级后收回了声明）也不会生效
	cp.Config = p.Info().MergeSub(base.Config, over)
	if cached {
		rt.built.Store(key, &builtSub{sub: sc, base: base, ch: &cp, cred: cred})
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
// 用于没有订单的场景（如向上游登记分账接收方）；子通道能否覆盖凭证按通道当前的模式判断。
func (s *Service) ChannelWithSub(ctx context.Context, channelID, subChannelID int64) (*model.Channel, channel.Plugin, *channel.Channel, error) {
	return s.channelWithSub(ctx, channelID, subChannelID, nil)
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
		if ch, err = s.overlaySub(ctx, rt, row, p, ch, o.SubChannelID, o.ChannelMode == model.ChannelModeDirect); err != nil {
			if errors.Is(err, model.ErrNoChannel) {
				return nil, nil, store.ErrNotFound
			}
			return nil, nil, err
		}
	}
	return row, ch, nil
}
