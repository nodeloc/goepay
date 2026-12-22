package growth

import (
	"context"
	"errors"
	"math/bits"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/ledger"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
)

// 用户组购买规则（与原版的差异见 GroupQuote 的说明）：
//
//   - 购买：当前组不是买来的（默认组或后台指定的组）→ 买入新组，到期时间 = 现在 + 周期数 × 周期天数；
//     购买前所在的组记为「回落组」，到期后回到它（通常就是默认组）；
//   - 续费：购买当前所在且是买来的组 → 到期时间在原到期时间上顺延（已过期但尚未回落的从现在起算）；
//     当前组已是永久有效时不能续费；
//   - 更换（升级 / 降级）：已有买来的组时购买另一个组 → 新组从现在起算；原组剩余时长按
//     已付金额折算成剩余价值抵扣新组价格（向下取整、不超过新组总价、不找零，见 termValue），
//     系统设置「更换用户组时折抵剩余时长」关闭时剩余时长直接作废；回落组保持不变；
//   - 剩余价值：购买时等于新组总价，随时间线性减少到到期时为 0；续费时等于「续费前的剩余价值 + 本次总价」。
//     已付的时长不会因为之后调价而重新定价——否则可以先按低价囤很多周期、涨价后续费一个周期，再按新单价折抵全部剩余时长；
//   - 到期：后台任务把商户移回回落组（该组已被删除则回到默认组 0），写一条「到期回落」记录；
//     商户已被后台手动改到其它组时只清除到期记录，不再改组。
type (
	// GroupPlanView 是展示给商户的可购买用户组。
	GroupPlanView struct {
		GroupID      int64        `json:"group_id"`
		Name         string       `json:"name"`
		Price        money.Amount `json:"price"`
		DurationDays int          `json:"duration_days"` // 0 = 永久
		Sort         int          `json:"sort"`
		Description  string       `json:"description"`
		Rates        []GroupRate  `json:"rates"`       // 该组单独设置了费率的支付方式
		Current      bool         `json:"current"`     // 是否为商户当前所在的组
		Quote        *GroupQuote  `json:"quote"`       // 购买 1 个周期的报价；不可购买时为 null
		Unavailable  string       `json:"unavailable"` // 不可购买的原因（如「您已在该用户组」）
	}

	// GroupRate 是用户组对某支付方式单独设置的商户分成比例。
	GroupRate struct {
		PayType  string   `json:"pay_type"`
		ShowName string   `json:"show_name"`
		RateBP   money.BP `json:"rate_bp"`
	}

	// GroupCurrent 是商户当前的用户组状态。
	GroupCurrent struct {
		GroupID   int64      `json:"group_id"`
		Name      string     `json:"name"`
		Purchased bool       `json:"purchased"` // 当前组是否是买来的（有到期记录）
		ExpireAt  *time.Time `json:"expire_at"` // 买来的组的到期时间；null = 永久或不适用
	}

	// GroupOverview 是商户端「用户组」页的数据。
	GroupOverview struct {
		Open       bool            `json:"open"`
		MaxPeriods int             `json:"max_periods"`
		Current    GroupCurrent    `json:"current"`
		Plans      []GroupPlanView `json:"plans"`
	}

	// GroupQuote 是一次购买的报价。
	GroupQuote struct {
		Kind         int16        `json:"kind"` // model.GroupOrderBuy / Renew / Switch
		GroupID      int64        `json:"group_id"`
		Periods      int          `json:"periods"`
		UnitPrice    money.Amount `json:"unit_price"`
		DurationDays int          `json:"duration_days"`
		Total        money.Amount `json:"total"`  // 单价 × 周期数
		Credit       money.Amount `json:"credit"` // 原组剩余时长折抵
		Amount       money.Amount `json:"amount"` // 实付 = Total − Credit
		ExpireBefore *time.Time   `json:"expire_before"`
		ExpireAfter  *time.Time   `json:"expire_after"` // null = 永久
		fallback     int64
		startedAt    time.Time
		value        money.Amount // 购买后剩余时长所值的金额（写入到期记录）
	}
)

const oneDay = 24 * time.Hour

// mulDiv 计算 a × b ÷ c（向下取整），中间结果用 128 位，不会溢出。要求 a、b ≥ 0，c > 0，且结果能放进 int64。
func mulDiv(a, b, c int64) int64 {
	if a <= 0 || b <= 0 || c <= 0 {
		return 0
	}
	hi, lo := bits.Mul64(uint64(a), uint64(b))
	if hi >= uint64(c) {
		return 1<<63 - 1
	}
	q, _ := bits.Div64(hi, lo, uint64(c))
	if q > 1<<63-1 {
		return 1<<63 - 1
	}
	return int64(q)
}

// termValue 返回到期记录在 now 时剩余时长所值的金额（已过期为 0）。
// 有 PaidValue 时按它在 ValueAt ~ ExpireAt 之间线性减少；迁移 0019 之前的记录没有，按最近一次的单价折算。
// 永久有效（由后台改成永久）时价值不随时间减少，原样返回。
func termValue(t *model.GroupTerm, now time.Time) money.Amount {
	if t == nil {
		return 0
	}
	if t.PaidValue != nil && t.ValueAt != nil {
		if t.ExpireAt == nil {
			return *t.PaidValue
		}
		remain := int64(t.ExpireAt.Sub(now) / time.Second)
		span := int64(t.ExpireAt.Sub(*t.ValueAt) / time.Second)
		return money.Amount(mulDiv(int64(*t.PaidValue), min(remain, span), span))
	}
	if t.ExpireAt == nil || t.UnitDays <= 0 {
		return 0
	}
	return money.Amount(mulDiv(int64(t.UnitPrice), int64(t.ExpireAt.Sub(now)/time.Second), int64(t.UnitDays)*86400))
}

// quoteGroup 计算报价。m、term 应是同一时刻（最好是锁定后）读到的值。
func quoteGroup(m *model.Merchant, term *model.GroupTerm, plan *model.GroupPlan, periods int, now time.Time, creditOn bool, maxPeriods int) (*GroupQuote, error) {
	if plan == nil || !plan.Buyable {
		return nil, model.Rejected("该用户组暂不支持购买")
	}
	if periods < 1 || periods > maxPeriods {
		return nil, model.BadRequest("购买数量应在 1~%d 之间", maxPeriods)
	}
	if plan.DurationDays == 0 && periods != 1 {
		return nil, model.BadRequest("永久有效的用户组只需购买 1 次")
	}
	total := money.Amount(int64(plan.Price) * int64(periods))
	if total < 0 || total > money.MaxAmount {
		return nil, model.BadRequest("购买金额超出范围")
	}
	span := time.Duration(periods) * time.Duration(plan.DurationDays) * oneDay
	q := &GroupQuote{GroupID: plan.GroupID, Periods: periods, UnitPrice: plan.Price, DurationDays: plan.DurationDays, Total: total, Amount: total, value: total}

	// 到期记录只有在「它记录的组就是商户当前所在的组」时才有效（后台手动改组后作废）
	if term != nil && term.GroupID != m.GroupID {
		term = nil
	}
	if term != nil {
		q.ExpireBefore = term.ExpireAt
	}
	alive := term != nil && (term.ExpireAt == nil || term.ExpireAt.After(now))

	if plan.GroupID == m.GroupID {
		if term == nil {
			return nil, model.Rejected("您已在该用户组，无需购买")
		}
		if term.ExpireAt == nil {
			return nil, model.Rejected("当前用户组已是永久有效，无需续费")
		}
		q.Kind, q.fallback, q.startedAt = model.GroupOrderRenew, term.FallbackGroupID, term.StartedAt
		q.value = min(termValue(term, now)+total, money.MaxAmount)
		if plan.DurationDays > 0 {
			base := *term.ExpireAt
			if base.Before(now) {
				base = now
			}
			exp := base.Add(span)
			q.ExpireAfter = &exp
		}
		return q, nil
	}

	q.Kind, q.fallback, q.startedAt = model.GroupOrderBuy, m.GroupID, now
	if term != nil {
		// 当前组是买来的（即使刚过期还没回落）：回落组沿用最初的那个
		q.fallback = term.FallbackGroupID
	}
	if alive {
		q.Kind = model.GroupOrderSwitch
		if creditOn && term.ExpireAt != nil {
			q.Credit = min(termValue(term, now), total)
			q.Amount = total - q.Credit
		}
	}
	if plan.DurationDays > 0 {
		exp := now.Add(span)
		q.ExpireAfter = &exp
	}
	return q, nil
}

func (s *Service) groupBuyOpen(ctx context.Context) bool {
	return s.d.Conf.GetBool(ctx, sysconf.KeyGroupBuyOpen)
}

func (s *Service) groupMaxPeriods(ctx context.Context) int {
	n := int(s.d.Conf.GetInt(ctx, sysconf.KeyGroupBuyMaxPeriods))
	if n < 1 {
		n = 1
	}
	return n
}

// GroupOverview 返回商户当前的用户组与全部可购买的用户组（含各自购买 1 个周期的报价）。
func (s *Service) GroupOverview(ctx context.Context, merchantID int64) (*GroupOverview, error) {
	m, err := store.MerchantGet(ctx, s.d.Pool, merchantID)
	if err != nil {
		return nil, notFound(err, "商户不存在")
	}
	term, err := store.GroupTermGet(ctx, s.d.Pool, merchantID)
	if err != nil {
		return nil, err
	}
	if term != nil && term.GroupID != m.GroupID {
		term = nil
	}
	groups, err := store.GroupList(ctx, s.d.Pool)
	if err != nil {
		return nil, err
	}
	byID := make(map[int64]*model.MerchantGroup, len(groups))
	for i := range groups {
		byID[groups[i].ID] = &groups[i]
	}
	out := &GroupOverview{Open: s.groupBuyOpen(ctx), MaxPeriods: s.groupMaxPeriods(ctx), Plans: []GroupPlanView{}}
	out.Current = GroupCurrent{GroupID: m.GroupID, Purchased: term != nil}
	if g := byID[m.GroupID]; g != nil {
		out.Current.Name = g.Name
	}
	if term != nil {
		out.Current.ExpireAt = term.ExpireAt
	}
	if !out.Open {
		return out, nil
	}
	plans, err := store.GroupPlansAll(ctx, s.d.Pool)
	if err != nil {
		return nil, err
	}
	pts, err := store.PayTypeList(ctx, s.d.Pool, false)
	if err != nil {
		return nil, err
	}
	ptByID := make(map[int]model.PayType, len(pts))
	for _, p := range pts {
		ptByID[p.ID] = p
	}
	rules, err := store.GroupRulesAll(ctx, s.d.Pool)
	if err != nil {
		return nil, err
	}
	now, creditOn := s.now(), s.d.Conf.GetBool(ctx, sysconf.KeyGroupSwitchCredit)
	for i := range plans {
		p := &plans[i]
		g := byID[p.GroupID]
		if !p.Buyable || g == nil || p.GroupID == 0 {
			continue
		}
		v := GroupPlanView{
			GroupID: p.GroupID, Name: g.Name, Price: p.Price, DurationDays: p.DurationDays, Sort: p.Sort,
			Description: p.Description, Rates: []GroupRate{}, Current: p.GroupID == m.GroupID,
		}
		for _, ru := range rules {
			pt, ok := ptByID[ru.PayTypeID]
			if ru.GroupID != p.GroupID || ru.RateBP == nil || ru.Mode == model.RuleOff || !ok || pt.Status != model.StatusOn {
				continue
			}
			v.Rates = append(v.Rates, GroupRate{PayType: pt.Name, ShowName: pt.ShowName, RateBP: *ru.RateBP})
		}
		if q, err := quoteGroup(m, term, p, 1, now, creditOn, out.MaxPeriods); err == nil {
			v.Quote = q
		} else if be, ok := model.AsBizError(err); ok {
			v.Unavailable = be.Msg
		}
		out.Plans = append(out.Plans, v)
	}
	return out, nil
}

// QuoteGroup 返回商户购买某用户组 periods 个周期的报价（不落库）。
func (s *Service) QuoteGroup(ctx context.Context, merchantID, groupID int64, periods int) (*GroupQuote, error) {
	if !s.groupBuyOpen(ctx) {
		return nil, model.ErrFeatureClosed.WithMsg("用户组购买暂未开放")
	}
	m, err := store.MerchantGet(ctx, s.d.Pool, merchantID)
	if err != nil {
		return nil, notFound(err, "商户不存在")
	}
	term, err := store.GroupTermGet(ctx, s.d.Pool, merchantID)
	if err != nil {
		return nil, err
	}
	plan, _, err := s.buyablePlan(ctx, s.d.Pool, groupID)
	if err != nil {
		return nil, err
	}
	return quoteGroup(m, term, plan, periods, s.now(), s.d.Conf.GetBool(ctx, sysconf.KeyGroupSwitchCredit), s.groupMaxPeriods(ctx))
}

// buyablePlan 读取可购买的售卖配置与对应的商户组；不存在或不可购买都返回同一个 404。
func (s *Service) buyablePlan(ctx context.Context, q db.Querier, groupID int64) (*model.GroupPlan, *model.MerchantGroup, error) {
	if groupID <= 0 {
		return nil, nil, model.NotFound("用户组不存在或不可购买")
	}
	plan, err := store.GroupPlanGet(ctx, q, groupID)
	if err != nil {
		return nil, nil, err
	}
	if plan == nil || !plan.Buyable {
		return nil, nil, model.NotFound("用户组不存在或不可购买")
	}
	g, err := store.GroupGet(ctx, q, groupID)
	if err != nil {
		return nil, nil, notFound(err, "用户组不存在或不可购买")
	}
	return plan, g, nil
}

// GroupBuyInput 是购买 / 续费 / 更换用户组的入参。MerchantID 必须来自会话。
type GroupBuyInput struct {
	MerchantID int64
	GroupID    int64
	Periods    int
	RequestID  string // 幂等键
	IP         string
}

var errGroupReplay = errors.New("growth: duplicate group order request")

// BuyGroup 用余额购买、续费或更换用户组（规则见本文件开头）。调用方应先完成登录密码的二次验证。
//
// 单个事务内：锁商户行 → 按幂等键查重 → 锁到期记录 → 计算报价 → 写购买记录 → 扣余额 → 改组 → 写到期时间 →
// 登记邀请人的用户组购买返利（待入账）。提交后让交易路由缓存失效。
// 幂等：同一商户重复提交同一 request_id，目标组与周期数一致则返回第一次的购买记录，否则 409。
func (s *Service) BuyGroup(ctx context.Context, in GroupBuyInput) (o *model.GroupOrder, replayed bool, err error) {
	if !s.groupBuyOpen(ctx) {
		return nil, false, model.ErrFeatureClosed.WithMsg("用户组购买暂未开放")
	}
	if err := checkRequestID(in.RequestID); err != nil {
		return nil, false, err
	}
	replay := func(ex *model.GroupOrder) (*model.GroupOrder, bool, error) {
		if ex.GroupID != in.GroupID || ex.Periods != in.Periods {
			return nil, false, model.ErrRequestReplay
		}
		return ex, true, nil
	}
	if ex, err := store.GroupOrderGetByRequest(ctx, s.d.Pool, in.MerchantID, in.RequestID); err != nil {
		return nil, false, err
	} else if ex != nil {
		return replay(ex)
	}
	creditOn, maxPeriods := s.d.Conf.GetBool(ctx, sysconf.KeyGroupSwitchCredit), s.groupMaxPeriods(ctx)

	for attempt := 0; ; attempt++ {
		no := s.d.IDGen.BizNo(ctx)
		err = db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
			m, err := store.MerchantGetForUpdate(ctx, tx, in.MerchantID)
			if err != nil {
				return notFound(err, "商户不存在")
			}
			if ex, err := store.GroupOrderGetByRequest(ctx, tx, in.MerchantID, in.RequestID); err != nil {
				return err
			} else if ex != nil {
				return errGroupReplay
			}
			if m.Status != model.MerchantNormal {
				return model.Rejected("当前账号状态不允许购买用户组")
			}
			plan, g, err := s.buyablePlan(ctx, tx, in.GroupID)
			if err != nil {
				return err
			}
			term, err := store.GroupTermGetForUpdate(ctx, tx, in.MerchantID)
			if err != nil {
				return err
			}
			now := s.now()
			q, err := quoteGroup(m, term, plan, in.Periods, now, creditOn, maxPeriods)
			if err != nil {
				return err
			}
			if m.Balance < q.Amount {
				return model.ErrInsufficientBalance.WithMsg("余额不足（需要 %s 元）", q.Amount)
			}
			rec := &model.GroupOrder{
				OrderNo: no, MerchantID: m.ID, Kind: q.Kind, GroupID: plan.GroupID, GroupName: g.Name, FromGroupID: m.GroupID,
				Periods: q.Periods, UnitPrice: q.UnitPrice, DurationDays: q.DurationDays, Credit: q.Credit, Amount: q.Amount,
				ExpireBefore: q.ExpireBefore, ExpireAfter: q.ExpireAfter, RequestID: in.RequestID, CreatedAt: now,
			}
			if err := store.GroupOrderInsert(ctx, tx, rec); err != nil {
				if db.IsUniqueViolation(err) && db.ConstraintName(err) == "group_orders_request_uq" {
					return errGroupReplay
				}
				return err
			}
			if _, err := s.d.Ledger.Change(ctx, tx, ledger.ChangeInput{
				MerchantID: m.ID, Direction: model.DirExpense, Amount: q.Amount, BizType: model.BalGroupBuy,
				TradeNo: no, Remark: model.GroupOrderKindName(q.Kind) + "用户组「" + g.Name + "」",
			}); err != nil {
				return err
			}
			if m.GroupID != plan.GroupID {
				if _, err := store.MerchantSetGroup(ctx, tx, m.ID, plan.GroupID); err != nil {
					return err
				}
			}
			if err := store.GroupTermUpsert(ctx, tx, &model.GroupTerm{
				MerchantID: m.ID, GroupID: plan.GroupID, FallbackGroupID: q.fallback, UnitPrice: plan.Price,
				UnitDays: plan.DurationDays, StartedAt: q.startedAt, ExpireAt: q.ExpireAfter,
				PaidValue: &q.value, ValueAt: &now,
			}); err != nil {
				return err
			}
			if err := s.inviteGroupPaid(ctx, tx, m.ID, rec); err != nil {
				return err
			}
			o = rec
			return nil
		})
		if err == nil {
			break
		}
		if errors.Is(err, errGroupReplay) {
			ex, gerr := store.GroupOrderGetByRequest(ctx, s.d.Pool, in.MerchantID, in.RequestID)
			if gerr != nil {
				return nil, false, gerr
			}
			if ex == nil {
				return nil, false, model.Conflict("请求正在处理，请稍后查看购买记录")
			}
			return replay(ex)
		}
		if db.IsUniqueViolation(err) && attempt < 2 { // 单号撞号：重新取号
			continue
		}
		return nil, false, err
	}
	s.invalidate(ctx, in.MerchantID)
	s.audit(ctx, in.MerchantID, in.IP, ActionGroupBuy, o.OrderNo, map[string]any{
		"kind": o.Kind, "group_id": o.GroupID, "from_group_id": o.FromGroupID, "periods": o.Periods, "amount": o.Amount.String(),
	})
	s.settleRebateOfTrade(ctx, model.RebateGroup, o.OrderNo)
	return o, false, nil
}

// ExpireGroups 处理已到期的用户组：把商户移回回落组并写「到期回落」记录。返回处理的商户数。
// 幂等：每个商户在事务内锁商户行与到期记录后重新判断，续费或已处理过的直接跳过；可多实例并发执行。
func (s *Service) ExpireGroups(ctx context.Context, limit int) (int, error) {
	ids, err := store.GroupTermsDue(ctx, s.d.Pool, s.now(), limit)
	if err != nil {
		return 0, err
	}
	done := 0
	var firstErr error
	for _, id := range ids {
		changed, err := s.expireGroup(ctx, id)
		if err != nil {
			s.d.Logger.ErrorContext(ctx, "growth: 用户组到期处理失败", "merchant_id", id, "err", err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if changed {
			done++
		}
	}
	return done, firstErr
}

func (s *Service) expireGroup(ctx context.Context, merchantID int64) (bool, error) {
	var (
		handled bool
		moved   bool
		from    int64
		to      int64
	)
	no := s.d.IDGen.BizNo(ctx)
	err := db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
		m, err := store.MerchantGetForUpdate(ctx, tx, merchantID)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		term, err := store.GroupTermGetForUpdate(ctx, tx, merchantID)
		if err != nil {
			return err
		}
		now := s.now()
		if term == nil || term.ExpireAt == nil || term.ExpireAt.After(now) {
			return nil // 已被处理，或期间续费了
		}
		handled = true
		if _, err := store.GroupTermDelete(ctx, tx, merchantID); err != nil {
			return err
		}
		if m.GroupID != term.GroupID {
			return nil // 后台已手动改组：只清除过期记录
		}
		fallback := term.FallbackGroupID
		name := ""
		if g, err := store.GroupGet(ctx, tx, fallback); err == nil {
			name = g.Name
		} else if errors.Is(err, store.ErrNotFound) {
			fallback = 0
			if g0, err := store.GroupGet(ctx, tx, 0); err == nil {
				name = g0.Name
			}
		} else {
			return err
		}
		if _, err := store.MerchantSetGroup(ctx, tx, merchantID, fallback); err != nil {
			return err
		}
		moved, from, to = true, term.GroupID, fallback
		return store.GroupOrderInsert(ctx, tx, &model.GroupOrder{
			OrderNo: no, MerchantID: merchantID, Kind: model.GroupOrderExpire, GroupID: fallback, GroupName: name,
			FromGroupID: term.GroupID, ExpireBefore: term.ExpireAt, RequestID: "expire-" + no, CreatedAt: now,
		})
	})
	if err != nil {
		return false, err
	}
	if moved {
		s.invalidate(ctx, merchantID)
		s.auditSystem(ctx, ActionGroupExpire, idStr(merchantID), map[string]any{"from_group_id": from, "to_group_id": to})
	}
	return handled, nil
}

// ---------------------------------------------------------------- 后台

// GroupPlanInput 是后台设置用户组售卖配置的入参。
type GroupPlanInput struct {
	GroupID      int64
	Buyable      bool
	Price        money.Amount
	DurationDays int
	Sort         int
	Description  string
}

// SetGroupPlan 保存一个商户组的售卖配置。默认组（0）不能设为可购买。
func (s *Service) SetGroupPlan(ctx context.Context, in GroupPlanInput) (*model.GroupPlan, error) {
	if _, err := store.GroupGet(ctx, s.d.Pool, in.GroupID); err != nil {
		return nil, notFound(err, "商户组不存在")
	}
	if in.GroupID == 0 && in.Buyable {
		return nil, model.Rejected("默认用户组不能设为可购买")
	}
	if in.Price < 0 || in.Price > money.MaxAmount {
		return nil, model.BadRequest("价格不正确")
	}
	if in.DurationDays < 0 || in.DurationDays > 36500 {
		return nil, model.BadRequest("有效期（天）应在 0~36500 之间，0 表示永久")
	}
	desc, err := cleanMultiline("说明", in.Description, 2000)
	if err != nil {
		return nil, err
	}
	p := &model.GroupPlan{GroupID: in.GroupID, Buyable: in.Buyable, Price: in.Price, DurationDays: in.DurationDays, Sort: in.Sort, Description: desc}
	if err := store.GroupPlanUpsert(ctx, s.d.Pool, p); err != nil {
		return nil, err
	}
	return p, nil
}

// GroupPlanRow 是后台「用户组售卖」列表的一行：每个商户组一行，未配置的以默认值补齐。
type GroupPlanRow struct {
	GroupID      int64        `json:"group_id"`
	GroupName    string       `json:"group_name"`
	Configured   bool         `json:"configured"`
	Buyable      bool         `json:"buyable"`
	Price        money.Amount `json:"price"`
	DurationDays int          `json:"duration_days"`
	Sort         int          `json:"sort"`
	Description  string       `json:"description"`
	UpdatedAt    *time.Time   `json:"updated_at"`
}

// GroupPlanRows 返回全部商户组及其售卖配置。
func (s *Service) GroupPlanRows(ctx context.Context) ([]GroupPlanRow, error) {
	groups, err := store.GroupList(ctx, s.d.Pool)
	if err != nil {
		return nil, err
	}
	plans, err := store.GroupPlansAll(ctx, s.d.Pool)
	if err != nil {
		return nil, err
	}
	byID := make(map[int64]*model.GroupPlan, len(plans))
	for i := range plans {
		byID[plans[i].GroupID] = &plans[i]
	}
	out := make([]GroupPlanRow, 0, len(groups))
	for _, g := range groups {
		row := GroupPlanRow{GroupID: g.ID, GroupName: g.Name, DurationDays: 30}
		if p := byID[g.ID]; p != nil {
			at := p.UpdatedAt
			row.Configured, row.Buyable, row.Price, row.DurationDays = true, p.Buyable, p.Price, p.DurationDays
			row.Sort, row.Description, row.UpdatedAt = p.Sort, p.Description, &at
		}
		out = append(out, row)
	}
	return out, nil
}

// SetGroupTerm 由后台调整商户当前用户组的到期时间：expireAt 为 nil 表示改为永久；clear 为 true 表示清除到期记录
// （当前组变成「不是买来的」，不再到期）。商户当前组没有到期记录时，会以默认组为回落组新建一条。
//
// 折抵用的剩余价值只反映商户付过的钱：延长（赠送时长）或改为永久时价值不变，缩短时按剩余时长的比例减少。
func (s *Service) SetGroupTerm(ctx context.Context, merchantID int64, expireAt *time.Time, clear bool) (*model.GroupTerm, error) {
	var out *model.GroupTerm
	err := db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
		m, err := store.MerchantGetForUpdate(ctx, tx, merchantID)
		if err != nil {
			return notFound(err, "商户不存在")
		}
		term, err := store.GroupTermGetForUpdate(ctx, tx, merchantID)
		if err != nil {
			return err
		}
		if clear {
			_, err := store.GroupTermDelete(ctx, tx, merchantID)
			return err
		}
		if m.GroupID == 0 {
			return model.Rejected("默认用户组不需要设置到期时间")
		}
		if expireAt != nil && !expireAt.After(s.now()) {
			return model.BadRequest("到期时间必须晚于当前时间")
		}
		if term == nil || term.GroupID != m.GroupID {
			term = &model.GroupTerm{MerchantID: merchantID, GroupID: m.GroupID, FallbackGroupID: 0, StartedAt: s.now()}
		}
		now := s.now()
		value := termValue(term, now)
		if term.ExpireAt != nil && expireAt != nil && expireAt.Before(*term.ExpireAt) {
			value = money.Amount(mulDiv(int64(value), int64(expireAt.Sub(now)/time.Second), int64(term.ExpireAt.Sub(now)/time.Second)))
		}
		term.PaidValue, term.ValueAt = &value, &now
		term.ExpireAt = expireAt
		if err := store.GroupTermUpsert(ctx, tx, term); err != nil {
			return err
		}
		out = term
		return nil
	})
	return out, err
}

// GroupTermOf 返回商户当前有效的到期记录（记录的组与当前组不一致时视为没有）。
func (s *Service) GroupTermOf(ctx context.Context, m *model.Merchant) (*model.GroupTerm, error) {
	term, err := store.GroupTermGet(ctx, s.d.Pool, m.ID)
	if err != nil || term == nil || term.GroupID != m.GroupID {
		return nil, err
	}
	return term, nil
}
