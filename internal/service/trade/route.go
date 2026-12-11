package trade

import (
	"context"
	"math/rand/v2"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/store"
)

// 选路规则（docs/architecture.md 4.1）：
//
//	商户组规则（关闭 / 自动 / 指定通道 / 轮询组）
//	→ 过滤不可用通道（状态、插件是否注册、金额区间、时段、日限额、日笔数）
//	→ 自动：在可用通道中随机；轮询组：顺序轮询或按权重随机。
//
// 商户组没有为该支付方式配置规则时按「自动」处理，费率取通道费率。
// 日限额 / 日笔数用 Redis 计数（key 带业务日，TTL 2 天），支付成功时累加；Redis 故障时视为未达上限。
// 限额是「软上限」：判定时累计值达到上限才停用，因此最后一笔可能略微超出。

const dayCounterTTL = 48 * time.Hour

func dayKey(kind string, channelID int64, day model.Date) string {
	return "ch:" + kind + ":" + strconv.FormatInt(channelID, 10) + ":" + day.String()
}

// routeResult 是一次选路的结果。
type routeResult struct {
	payType *model.PayType
	ch      *model.Channel
	rateBP  money.BP
	sub     *model.SubChannel // 选中的子通道（见 sub.go），nil = 不使用
}

// deviceClass 把买家设备归为 PC / 移动端两类（pay_types.device 的取值）。
func deviceClass(device string) int16 {
	if device == "" || device == string(channel.DevicePC) {
		return model.PayDevicePC
	}
	return model.PayDeviceMobile
}

// findPayType 按调用值与设备找已启用的支付方式；同名多条时优先设备精确匹配的。
func (rt *routing) findPayType(name, device string) *model.PayType {
	if name == "" {
		return nil
	}
	class := deviceClass(device)
	var best *model.PayType
	for i := range rt.payTypes {
		p := &rt.payTypes[i]
		if p.Name != name || p.Status != model.StatusOn {
			continue
		}
		if p.Device != model.PayDeviceAll && p.Device != class {
			continue
		}
		if best == nil || (best.Device == model.PayDeviceAll && p.Device == class) {
			best = p
		}
	}
	return best
}

// usable 判断通道此刻能否承接一笔金额为 amount 的订单。
func (s *Service) usable(ctx context.Context, c *model.Channel, payTypeID int, bizType int16, amount money.Amount, now time.Time) bool {
	if c == nil || c.Status != model.StatusOn || c.PayTypeID != payTypeID {
		return false
	}
	if _, ok := channel.Get(c.Plugin); !ok {
		return false
	}
	// 充值必须进平台账户：直清通道的钱直接到了商户自己的收款账户，不能再记余额
	if bizType == model.BizRecharge && c.Mode == model.ChannelModeDirect {
		return false
	}
	// amount == 0 表示金额未定（如收款码页在买家输入金额之前列出支付方式），此时不按金额区间过滤
	if amount > 0 {
		if c.PayMin != nil && *c.PayMin > 0 && amount < *c.PayMin {
			return false
		}
		if c.PayMax != nil && *c.PayMax > 0 && amount > *c.PayMax {
			return false
		}
	}
	if !inTimeWindow(c.TimeStart, c.TimeStop, now.In(model.Location).Hour()) {
		return false
	}
	if (c.DayLimit > 0 || c.DayMaxOrders > 0) && s.d.Cache != nil {
		day := model.DateOf(now)
		if c.DayLimit > 0 {
			used, err := s.d.Cache.Count(ctx, dayKey("amt", c.ID, day))
			if err != nil {
				s.d.Logger.Warn("trade: 读取通道日限额计数失败，按未达上限处理", "channel_id", c.ID, "err", err)
			} else if money.Amount(used) >= c.DayLimit {
				return false
			}
		}
		if c.DayMaxOrders > 0 {
			n, err := s.d.Cache.Count(ctx, dayKey("cnt", c.ID, day))
			if err != nil {
				s.d.Logger.Warn("trade: 读取通道日笔数计数失败，按未达上限处理", "channel_id", c.ID, "err", err)
			} else if n >= int64(c.DayMaxOrders) {
				return false
			}
		}
	}
	return true
}

// inTimeWindow 判断 hour 是否在通道的可用时段内。start/stop 为小时（0–23）；
// 任一为空或两者都为 0 表示不限；start <= stop 为当日区间 [start, stop]，否则为跨夜区间。
func inTimeWindow(start, stop *int16, hour int) bool {
	if start == nil || stop == nil || (*start == 0 && *stop == 0) {
		return true
	}
	a, b := int(*start), int(*stop)
	if a <= b {
		return hour >= a && hour <= b
	}
	return hour >= a || hour <= b
}

// route 为商户的一笔订单选出支付方式、通道与费率。dryRun 为 true 时不推进顺序轮询的游标（收银台列举可用支付方式用）。
func (s *Service) route(ctx context.Context, rt *routing, m *model.Merchant, payTypeName, device string,
	bizType int16, amount money.Amount, forcedChannelID int64, dryRun bool) (*routeResult, error) {
	now := s.now()

	// 后台 / 内部指定通道：不看商户组规则与限额，只要求通道存在且插件可用（便于启用前先测试）
	if forcedChannelID > 0 {
		c := rt.channels[forcedChannelID]
		if c == nil {
			return nil, model.ErrNoChannel.WithMsg("指定的支付通道不存在")
		}
		pt := rt.typeByID[c.PayTypeID]
		if pt == nil || (payTypeName != "" && pt.Name != payTypeName) {
			return nil, model.ErrNoChannel.WithMsg("指定的支付通道与支付方式不匹配")
		}
		if _, ok := channel.Get(c.Plugin); !ok {
			return nil, model.ErrNoChannel.WithMsg("支付通道插件未启用")
		}
		if bizType == model.BizRecharge && c.Mode == model.ChannelModeDirect {
			return nil, model.ErrNoChannel.WithMsg("商户直清通道不能用于余额充值")
		}
		res, err := checkRate(&routeResult{payType: pt, ch: c, rateBP: c.RateBP})
		if err != nil {
			return nil, err
		}
		return s.attachSub(rt, m, bizType, amount, true, res)
	}

	pt := rt.findPayType(payTypeName, device)
	if pt == nil {
		return nil, model.ErrNoChannel.WithMsg("支付方式(type)不存在或未开启")
	}
	rule := rt.rules[ruleKey{m.GroupID, pt.ID}]
	mode := int16(model.RuleAuto)
	if rule != nil {
		mode = rule.Mode
	}

	var picked *model.Channel
	switch mode {
	case model.RuleOff:
		return nil, model.ErrNoChannel.WithMsg("当前商户未开通该支付方式")
	case model.RuleChannel:
		if rule.ChannelID != nil {
			if c := rt.channels[*rule.ChannelID]; s.usable(ctx, c, pt.ID, bizType, amount, now) {
				picked = c
			}
		}
	case model.RuleRoll:
		if rule.RollID != nil {
			picked = s.pickFromRoll(ctx, rt, rt.rolls[*rule.RollID], pt.ID, bizType, amount, now, dryRun)
		}
	default:
		var avail []*model.Channel
		for _, c := range rt.byType[pt.ID] {
			if s.usable(ctx, c, pt.ID, bizType, amount, now) && !rt.subMissing(m, c, bizType, amount) {
				avail = append(avail, c)
			}
		}
		if len(avail) > 0 {
			picked = avail[rand.IntN(len(avail))]
		}
	}
	if picked == nil {
		return nil, model.ErrNoChannel
	}
	res := &routeResult{payType: pt, ch: picked, rateBP: picked.RateBP}
	if rule != nil && rule.RateBP != nil {
		res.rateBP = *rule.RateBP
	}
	if _, err := checkRate(res); err != nil {
		return nil, err
	}
	return s.attachSub(rt, m, bizType, amount, false, res)
}

func checkRate(r *routeResult) (*routeResult, error) {
	if r.rateBP <= 0 || r.rateBP > money.FullBP {
		return nil, model.ErrNoChannel.WithMsg("支付通道费率配置不正确，请联系平台处理")
	}
	return r, nil
}

// pickFromRoll 在轮询组里选一条可用通道：顺序轮询从游标位置起找第一条可用的；权重随机只在可用成员中抽取。
func (s *Service) pickFromRoll(ctx context.Context, rt *routing, roll *model.ChannelRoll, payTypeID int, bizType int16,
	amount money.Amount, now time.Time, dryRun bool) *model.Channel {
	if roll == nil || roll.Status != model.StatusOn || len(roll.Items) == 0 {
		return nil
	}
	n := len(roll.Items)
	if roll.Kind == model.RollWeighted {
		type cand struct {
			c *model.Channel
			w int
		}
		var (
			cands []cand
			total int
		)
		for _, it := range roll.Items {
			if it.Weight <= 0 {
				continue
			}
			if c := rt.channels[it.ChannelID]; s.usable(ctx, c, payTypeID, bizType, amount, now) {
				cands = append(cands, cand{c, it.Weight})
				total += it.Weight
			}
		}
		if total == 0 {
			return nil
		}
		x := rand.IntN(total)
		for _, cd := range cands {
			if x < cd.w {
				return cd.c
			}
			x -= cd.w
		}
		return cands[len(cands)-1].c
	}

	start := 0
	if !dryRun {
		start = int(s.nextRollIndex(ctx, roll.ID) % int64(n))
	}
	for i := 0; i < n; i++ {
		it := roll.Items[(start+i)%n]
		if c := rt.channels[it.ChannelID]; s.usable(ctx, c, payTypeID, bizType, amount, now) {
			return c
		}
	}
	return nil
}

// nextRollIndex 返回顺序轮询的下一个游标（从 0 起）。优先用 Redis 计数使多实例共享顺序；不可用时退回进程内计数。
func (s *Service) nextRollIndex(ctx context.Context, rollID int64) int64 {
	if s.d.Cache != nil {
		v, err := s.d.Cache.Incr(ctx, "roll:idx:"+strconv.FormatInt(rollID, 10), 1, 0)
		if err == nil {
			return v - 1
		}
		s.d.Logger.Warn("trade: 轮询游标计数失败，改用进程内计数", "roll_id", rollID, "err", err)
	}
	v, _ := s.rollSeq.LoadOrStore(rollID, new(atomic.Int64))
	return v.(*atomic.Int64).Add(1) - 1
}

// ---------------------------------------------------------------- 计费

// calcFees 按费率计算买家实付、商户应得与平台利润（docs/architecture.md 4.1 第 4 步）。
//
//	商户承担手续费：pay = amount，merchant = amount × rate
//	买家承担手续费：pay = amount ÷ rate，merchant = amount
//	profit = pay − merchant − pay × cost
func calcFees(amount money.Amount, rate, cost money.BP, feeMode int16) store.OrderRoute {
	var r store.OrderRoute
	if feeMode == model.FeeModeBuyer {
		r.PayAmount = amount.DivBP(rate)
		r.MerchantAmount = amount
	} else {
		r.PayAmount = amount
		r.MerchantAmount = amount.MulBP(rate)
	}
	r.Profit = r.PayAmount - r.MerchantAmount - r.PayAmount.MulBP(cost)
	r.RateBP = rate
	return r
}

// orderRoute 把选路结果与计费合成可写入订单的 OrderRoute。
func orderRoute(res *routeResult, amount money.Amount, feeMode int16) (store.OrderRoute, error) {
	r := calcFees(amount, res.rateBP, res.ch.CostBP, feeMode)
	r.PayTypeID = res.payType.ID
	r.ChannelID = res.ch.ID
	r.ChannelMode = res.ch.Mode
	if res.sub != nil {
		r.SubChannelID = res.sub.ID
	}
	if r.PayAmount <= 0 || r.PayAmount > money.MaxAmount {
		return r, model.BadRequest("金额不合法")
	}
	return r, nil
}

// ---------------------------------------------------------------- 日计数

// addDayCounters 在支付成功后累加通道的当日金额与笔数（失败只记日志）。
func (s *Service) addDayCounters(ctx context.Context, channelID int64, amount money.Amount, at time.Time) {
	if s.d.Cache == nil || channelID == 0 {
		return
	}
	day := model.DateOf(at)
	if _, err := s.d.Cache.Incr(ctx, dayKey("amt", channelID, day), int64(amount), dayCounterTTL); err != nil {
		s.d.Logger.Warn("trade: 累加通道日限额计数失败", "channel_id", channelID, "err", err)
	}
	if _, err := s.d.Cache.Incr(ctx, dayKey("cnt", channelID, day), 1, dayCounterTTL); err != nil {
		s.d.Logger.Warn("trade: 累加通道日笔数计数失败", "channel_id", channelID, "err", err)
	}
}

// ChannelDayUsage 返回通道今日已累计的支付金额与笔数（来自 Redis 计数，后台展示用）。
func (s *Service) ChannelDayUsage(ctx context.Context, channelID int64) (amount money.Amount, count int64, err error) {
	if s.d.Cache == nil {
		return 0, 0, nil
	}
	day := model.DateOf(s.now())
	a, err := s.d.Cache.Count(ctx, dayKey("amt", channelID, day))
	if err != nil {
		return 0, 0, err
	}
	n, err := s.d.Cache.Count(ctx, dayKey("cnt", channelID, day))
	if err != nil {
		return 0, 0, err
	}
	return money.Amount(a), n, nil
}
