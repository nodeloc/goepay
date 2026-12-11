package growth

import (
	"context"
	"crypto/rand"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/ledger"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
)

// 邀请返利的规则：
//
//   - 邀请关系：merchants.parent_id（一级）。注册时通过邀请链接里的推广码（ref）或归属于某商户的一次性邀请码建立，
//     此后只有后台能调整；不能自己邀请自己，后台调整时沿邀请链向上检查，拒绝成环；
//   - 订单返利：被邀请商户的 API / 收款码订单入账时，在入账事务内写一条「待入账」返利（订单号唯一 → 不重不漏）：
//     返利 = 基数 × 比例，基数可选平台利润 / 平台手续费 / 订单金额；可限制单笔不超过平台利润、
//     限制有效期（从建立关系起算）与每个被邀请商户的累计上限；
//   - 入账：返利先挂账「待入账」，过了入账延迟（invite_settle_days，至少 1 天，默认 7 天）才由后台任务记入邀请人余额；
//     记账事务的加锁顺序是「邀请人商户行 → 返利行」，入账 / 退款事务里从不锁邀请人，避免跨商户死锁；
//   - 退款冲回：订单每成功退款一笔，按「累计退款 ÷ 订单实付」的比例计算应冲回金额（全额退款时全部冲回）；
//     返利尚未入账的直接少记（全部冲回则取消）；已入账的由后台任务从邀请人余额扣回——只扣到余额为 0 为止，
//     扣不到的部分留在返利行上作为欠款（见 clawRebate），记风控事件，邀请人余额转正后继续扣；
//   - 用户组购买返利：被邀请商户用余额购买用户组时，按实付金额 × 比例返利，走同一套待入账流程（不涉及退款）。
//
// 为什么必须有入账延迟：返利一旦进了邀请人余额就可以结算提走，而订单之后仍可以退款。延迟为 0 时，邀请人与
// 被邀请人串通（或是同一个人的两个账号）即可「下单 → 返利即时入账并提走 → 退款」反复套取返利，冲回只能把
// 一个用完即弃的账号扣成负数。入账延迟把这个时间窗关掉：延迟期内的退款直接冲减待入账的返利，不涉及任何人的余额。

// InviteRules 是当前生效的返利规则（展示给商户与后台）。
type InviteRules struct {
	Open        bool         `json:"open"`
	RateBP      money.BP     `json:"rate_bp"`
	Base        string       `json:"base"` // profit / fee / amount
	CapProfit   bool         `json:"cap_profit"`
	ValidDays   int          `json:"valid_days"`    // 0 = 长期
	CapAmount   money.Amount `json:"cap_amount"`    // 0 = 不封顶
	SettleDays  int          `json:"settle_days"`   // 入账延迟（天），至少 sysconf.InviteSettleMinDays
	GroupRateBP money.BP     `json:"group_rate_bp"` // 用户组购买返利比例
}

// InviteRules 读取返利规则。入账延迟不小于 sysconf.InviteSettleMinDays：升级前保存的 0（即时入账）按最小值处理，
// 管理员配置的更长的延迟原样生效。
func (s *Service) InviteRules(ctx context.Context) InviteRules {
	c := s.d.Conf
	return InviteRules{
		Open:        c.GetBool(ctx, sysconf.KeyInviteOpen),
		RateBP:      c.GetBP(ctx, sysconf.KeyInviteRateBP),
		Base:        c.GetString(ctx, sysconf.KeyInviteBase),
		CapProfit:   c.GetBool(ctx, sysconf.KeyInviteCapProfit),
		ValidDays:   int(c.GetInt(ctx, sysconf.KeyInviteValidDays)),
		CapAmount:   c.GetAmount(ctx, sysconf.KeyInviteCapAmount),
		SettleDays:  int(max(c.GetInt(ctx, sysconf.KeyInviteSettleDays), sysconf.InviteSettleMinDays)),
		GroupRateBP: c.GetBP(ctx, sysconf.KeyInviteGroupRateBP),
	}
}

// ---------------------------------------------------------------- 推广码与邀请码

const codeAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789" // 32 个字符，去掉易混淆的 0/O/1/I

// randomCode 生成 n 位随机码（字母表长度 32，无取模偏差）。
func randomCode(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	for i, b := range buf {
		buf[i] = codeAlphabet[int(b)&31]
	}
	return string(buf), nil
}

// ReferralCode 返回商户的长期推广码，没有则生成。
func (s *Service) ReferralCode(ctx context.Context, merchantID int64) (string, error) {
	for attempt := 0; attempt < 5; attempt++ {
		rc, err := store.ReferralCodeGet(ctx, s.d.Pool, merchantID)
		if err != nil {
			return "", err
		}
		if rc != nil {
			return rc.Code, nil
		}
		code, err := randomCode(8)
		if err != nil {
			return "", err
		}
		if _, err := store.ReferralCodeInsert(ctx, s.d.Pool, merchantID, code); err != nil && !db.IsUniqueViolation(err) {
			return "", err
		}
	}
	return "", errors.New("growth: 生成推广码失败")
}

// InviteOverview 是商户端「邀请返利」页的数据。
type InviteOverview struct {
	Rules        InviteRules  `json:"rules"`
	Code         string       `json:"code"`           // 推广码
	Link         string       `json:"link"`           // 邀请链接
	InviteeCount int64        `json:"invitee_count"`  // 已邀请的商户数
	Pending      money.Amount `json:"rebate_pending"` // 待入账返利
	Settled      money.Amount `json:"rebate_settled"` // 已入账返利
	CodeRequired bool         `json:"code_required"`  // 注册是否需要邀请码
	CodeQuota    int          `json:"code_quota"`     // 可同时持有的未使用邀请码数量，0 = 不能自行生成
	CodeUnused   int64        `json:"code_unused"`    // 名下未使用的邀请码数量
}

// InviteOverview 返回商户的推广码、邀请链接、规则与统计。
func (s *Service) InviteOverview(ctx context.Context, merchantID int64) (*InviteOverview, error) {
	code, err := s.ReferralCode(ctx, merchantID)
	if err != nil {
		return nil, err
	}
	out := &InviteOverview{
		Rules: s.InviteRules(ctx), Code: code, Link: s.siteURL(ctx) + "merchant/register?ref=" + code,
		CodeRequired: s.d.Conf.GetBool(ctx, sysconf.KeyRegInviteRequired),
		CodeQuota:    int(s.d.Conf.GetInt(ctx, sysconf.KeyInviteCodeQuota)),
	}
	if out.InviteeCount, err = store.MerchantChildCount(ctx, s.d.Pool, merchantID); err != nil {
		return nil, err
	}
	sums, err := store.InviteRebateSum(ctx, s.d.Pool, store.InviteRebateFilter{InviterID: merchantID})
	if err != nil {
		return nil, err
	}
	out.Pending, out.Settled = sums.Pending, sums.Settled
	if out.CodeUnused, err = store.InviteUnusedCountByOwner(ctx, s.d.Pool, merchantID); err != nil {
		return nil, err
	}
	return out, nil
}

// CreateInviteCode 为商户生成一个归属于自己的一次性注册邀请码（受「商户可持有的邀请码数量」限制）。
func (s *Service) CreateInviteCode(ctx context.Context, merchantID int64, ip string) (*model.InviteCode, error) {
	quota := s.d.Conf.GetInt(ctx, sysconf.KeyInviteCodeQuota)
	if quota <= 0 {
		return nil, model.ErrFeatureClosed.WithMsg("暂不支持自行生成邀请码，请联系平台")
	}
	var out *model.InviteCode
	err := db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
		// 锁商户行，让同一商户的并发生成串行，配额才准确
		if _, err := store.MerchantGetForUpdate(ctx, tx, merchantID); err != nil {
			return notFound(err, "商户不存在")
		}
		n, err := store.InviteUnusedCountByOwner(ctx, tx, merchantID)
		if err != nil {
			return err
		}
		if n >= quota {
			return model.ErrLimitExceeded.WithMsg("最多同时持有 %d 个未使用的邀请码", quota)
		}
		code, err := randomCode(12)
		if err != nil {
			return err
		}
		out, err = store.InviteInsertOwned(ctx, tx, code, merchantID)
		return err
	})
	if err != nil {
		if db.IsUniqueViolation(err) {
			return nil, model.Conflict("生成邀请码失败，请重试")
		}
		return nil, err
	}
	s.audit(ctx, merchantID, ip, ActionInviteCodeNew, idStr(out.ID), nil)
	return out, nil
}

// InviteCodes 分页返回商户名下的邀请码。
func (s *Service) InviteCodes(ctx context.Context, merchantID int64, p store.Page) ([]model.InviteCode, int64, error) {
	return store.InviteListByOwner(ctx, s.d.Pool, merchantID, p)
}

// DeleteInviteCode 删除商户名下一个未使用的邀请码；不属于自己或已使用的与不存在一样返回 404。
func (s *Service) DeleteInviteCode(ctx context.Context, merchantID, id int64, ip string) error {
	ok, err := store.InviteDeleteOwned(ctx, s.d.Pool, id, merchantID)
	if err != nil {
		return err
	}
	if !ok {
		return model.NotFound("邀请码不存在或已被使用")
	}
	s.audit(ctx, merchantID, ip, ActionInviteCodeDrop, idStr(id), nil)
	return nil
}

// ---------------------------------------------------------------- 建立关系

// bindWindow 是注册后允许建立邀请关系的时间窗口（OnRegistered 紧跟在注册成功之后调用，正常远小于它）。
const bindWindow = time.Hour

// OnRegistered 在商户注册成功后调用：按注册时使用的一次性邀请码（归属于某商户的）或邀请链接里的推广码建立邀请关系，
// 并让新商户立即受功能门禁约束。邀请码的归属优先于推广码。任何失败只记日志，不影响注册结果。
func (s *Service) OnRegistered(ctx context.Context, merchantID int64, inviteCode, ref string) {
	defer s.reconcileAfter(ctx, merchantID)
	inviter, source, err := s.resolveInviter(ctx, merchantID, strings.TrimSpace(inviteCode), strings.TrimSpace(ref))
	if err != nil {
		s.d.Logger.WarnContext(ctx, "growth: 解析邀请人失败", "merchant_id", merchantID, "err", err)
		return
	}
	if inviter == 0 {
		return
	}
	bound := false
	err = db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
		m, err := store.MerchantGetForUpdate(ctx, tx, merchantID)
		if err != nil {
			return err
		}
		if m.ParentID != 0 || s.now().Sub(m.CreatedAt) > bindWindow {
			return nil
		}
		if _, err := store.MerchantSetParent(ctx, tx, merchantID, inviter, true); err != nil {
			return err
		}
		bound = true
		return store.InviteRelationSet(ctx, tx, &model.InviteRelation{
			InviteeID: merchantID, InviterID: inviter, Source: source, BoundAt: s.now(),
		})
	})
	if err != nil {
		s.d.Logger.WarnContext(ctx, "growth: 建立邀请关系失败", "merchant_id", merchantID, "inviter_id", inviter, "err", err)
		return
	}
	if bound {
		s.audit(ctx, merchantID, "", ActionInviteBind, idStr(merchantID), map[string]any{"inviter_id": inviter, "source": source})
	}
}

func (s *Service) resolveInviter(ctx context.Context, merchantID int64, inviteCode, ref string) (int64, int16, error) {
	var inviter int64
	var source int16
	if inviteCode != "" && len(inviteCode) <= 64 {
		ic, err := store.InviteGetByCode(ctx, s.d.Pool, inviteCode)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return 0, 0, err
		}
		// 只认「确实被这个新商户核销」的邀请码，防止拿别人的码冒认关系
		if err == nil && ic.OwnerID != 0 && ic.UsedBy != nil && *ic.UsedBy == merchantID {
			inviter, source = ic.OwnerID, model.InviteSourceCode
		}
	}
	if inviter == 0 && ref != "" && len(ref) <= 32 {
		rc, err := store.ReferralCodeGetByCode(ctx, s.d.Pool, strings.ToUpper(ref))
		if err != nil {
			return 0, 0, err
		}
		if rc != nil {
			inviter, source = rc.MerchantID, model.InviteSourceLink
		}
	}
	if inviter == 0 || inviter == merchantID {
		return 0, 0, nil
	}
	im, err := store.MerchantGet(ctx, s.d.Pool, inviter)
	if errors.Is(err, store.ErrNotFound) || (err == nil && im.Status == model.MerchantBanned) {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, err
	}
	return inviter, source, nil
}

// maxInviteDepth 是沿邀请链向上检查成环时的最大层数。
const maxInviteDepth = 64

// SetInviter 由后台调整商户的邀请人（inviterID 为 0 表示解除）。拒绝自邀与成环。
// 邀请人发生变化时，有效期从现在重新起算，累计返利清零；已产生的返利不受影响。
func (s *Service) SetInviter(ctx context.Context, inviteeID, inviterID int64) error {
	if inviterID < 0 {
		return model.BadRequest("邀请人不正确")
	}
	if inviterID == inviteeID {
		return model.Rejected("商户不能邀请自己")
	}
	return db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
		// 后台调整关系很少发生：用事务级咨询锁把它们串行化，成环检查才不会被并发的另一笔调整绕过
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('goepay:invite:relations:' || current_schema(), 0))`); err != nil {
			return err
		}
		m, err := store.MerchantGetForUpdate(ctx, tx, inviteeID)
		if err != nil {
			return notFound(err, "商户不存在")
		}
		if inviterID == 0 {
			if _, err := store.MerchantSetParent(ctx, tx, inviteeID, 0, false); err != nil {
				return err
			}
			return store.InviteRelationDelete(ctx, tx, inviteeID)
		}
		if _, err := store.MerchantGet(ctx, tx, inviterID); err != nil {
			return notFound(err, "邀请人不存在")
		}
		cur := inviterID
		for depth := 0; cur != 0; depth++ {
			if cur == inviteeID {
				return model.Rejected("该商户是邀请人的上级，不能形成循环邀请")
			}
			if depth >= maxInviteDepth {
				return model.Rejected("邀请链过长，无法确认是否成环")
			}
			p, err := store.MerchantParentGet(ctx, tx, cur)
			if errors.Is(err, store.ErrNotFound) {
				break
			}
			if err != nil {
				return err
			}
			cur = p.ParentID
		}
		if m.ParentID == inviterID {
			return nil
		}
		if _, err := store.MerchantSetParent(ctx, tx, inviteeID, inviterID, false); err != nil {
			return err
		}
		return store.InviteRelationSet(ctx, tx, &model.InviteRelation{
			InviteeID: inviteeID, InviterID: inviterID, Source: model.InviteSourceAdmin, BoundAt: s.now(),
		})
	})
}

// ---------------------------------------------------------------- 返利的产生

// rebateBase 返回订单的返利基数。
func rebateBase(base string, o *model.Order) money.Amount {
	switch base {
	case sysconf.InviteBaseFee:
		return o.PayAmount - o.MerchantAmount
	case sysconf.InviteBaseAmount:
		return o.Amount
	default:
		return o.Profit
	}
}

// inviteOrderPaid 在入账事务内为被邀请商户的订单登记返利（待入账）。
func (s *Service) inviteOrderPaid(ctx context.Context, tx pgx.Tx, o *model.Order) error {
	rules := s.InviteRules(ctx)
	if !rules.Open || rules.RateBP <= 0 || (o.BizType != model.BizAPI && o.BizType != model.BizQRCode) {
		return nil
	}
	base := rebateBase(rules.Base, o)
	if base <= 0 {
		return nil
	}
	amount := base.MulBP(rules.RateBP)
	if rules.CapProfit {
		amount = min(amount, o.Profit)
	}
	if amount <= 0 {
		return nil
	}
	if o.ChannelMode == model.ChannelModeDirect {
		// 商户直清：货款进了商户自己的账户，平台的服务费是在入账事务里从余额扣的（允许扣成负数）。
		// 余额被扣成负数说明服务费并没有真正收到——此时不产生返利，否则邀请人与被邀请人串通即可
		// 用直清子通道「自己付给自己」凭空套取返利。商户行已被入账事务锁定。
		m, err := store.MerchantGetForUpdate(ctx, tx, o.MerchantID)
		if err != nil {
			return err
		}
		if m.Balance < 0 {
			return nil
		}
	}
	return s.addRebate(ctx, tx, rules, o.MerchantID, &model.InviteRebate{
		Kind: model.RebateOrder, TradeNo: o.TradeNo, OrderAmount: o.PayAmount, BaseAmount: base,
		RateBP: rules.RateBP, Amount: amount,
	})
}

// inviteGroupPaid 在用户组购买事务内为邀请人登记返利（待入账）。调用方已锁定购买者的商户行。
func (s *Service) inviteGroupPaid(ctx context.Context, tx pgx.Tx, merchantID int64, o *model.GroupOrder) error {
	rules := s.InviteRules(ctx)
	if !rules.Open || rules.GroupRateBP <= 0 || o.Amount <= 0 {
		return nil
	}
	amount := o.Amount.MulBP(rules.GroupRateBP)
	if amount <= 0 {
		return nil
	}
	return s.addRebate(ctx, tx, rules, merchantID, &model.InviteRebate{
		Kind: model.RebateGroup, TradeNo: o.OrderNo, OrderAmount: o.Amount, BaseAmount: o.Amount,
		RateBP: rules.GroupRateBP, Amount: amount,
	})
}

// addRebate 检查邀请关系、有效期与累计上限后写入一条待入账返利。只触碰被邀请商户自己的行。
func (s *Service) addRebate(ctx context.Context, tx pgx.Tx, rules InviteRules, inviteeID int64, r *model.InviteRebate) error {
	mp, err := store.MerchantParentGet(ctx, tx, inviteeID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if mp.ParentID == 0 || mp.ParentID == inviteeID {
		return nil
	}
	now := s.now()
	rel, err := store.InviteRelationGetForUpdate(ctx, tx, inviteeID)
	if err != nil {
		return err
	}
	if rel == nil {
		// 历史数据（导入的邀请关系）没有附加信息：补一行，有效期从注册时间起算
		if err := store.InviteRelationEnsure(ctx, tx, &model.InviteRelation{
			InviteeID: inviteeID, InviterID: mp.ParentID, Source: model.InviteSourceLegacy, BoundAt: mp.CreatedAt,
		}); err != nil {
			return err
		}
		if rel, err = store.InviteRelationGetForUpdate(ctx, tx, inviteeID); err != nil || rel == nil {
			return err
		}
	}
	if rel.InviterID != mp.ParentID {
		// 邀请人被绕过本服务改动过：以 merchants.parent_id 为准重建附加信息
		rel = &model.InviteRelation{InviteeID: inviteeID, InviterID: mp.ParentID, Source: model.InviteSourceAdmin, BoundAt: now}
		if err := store.InviteRelationSet(ctx, tx, rel); err != nil {
			return err
		}
	}
	if rules.ValidDays > 0 && now.After(rel.BoundAt.Add(time.Duration(rules.ValidDays)*oneDay)) {
		return nil
	}
	if rules.CapAmount > 0 {
		left := rules.CapAmount - rel.RebateTotal
		if left <= 0 {
			return nil
		}
		r.Amount = min(r.Amount, left)
	}
	r.InviterID, r.InviteeID, r.Status, r.CreatedAt = mp.ParentID, inviteeID, model.RebatePending, now
	r.SettleAt = now.Add(time.Duration(rules.SettleDays) * oneDay)
	inserted, err := store.InviteRebateInsert(ctx, tx, r)
	if err != nil || !inserted {
		return err // 同一单号已登记过：不重复
	}
	return store.InviteRelationAddTotal(ctx, tx, inviteeID, r.Amount)
}

// inviteOrderRefund 在退款成功事务内按比例冲回该订单的返利。
func (s *Service) inviteOrderRefund(ctx context.Context, tx pgx.Tx, o *model.Order, rf *model.Refund) error {
	// 不加锁的预判：绝大多数订单没有返利
	var has bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM invite_rebates WHERE kind = $1 AND trade_no = $2)`,
		model.RebateOrder, o.TradeNo).Scan(&has); err != nil {
		return err
	}
	if !has {
		return nil
	}
	// 加锁顺序与入账一致：被邀请商户行 → 返利行 → 关系行
	if _, err := store.MerchantGetForUpdate(ctx, tx, o.MerchantID); err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	rb, err := store.InviteRebateGetByTradeForUpdate(ctx, tx, model.RebateOrder, o.TradeNo)
	if err != nil || rb == nil || rb.Status == model.RebateCanceled {
		return err
	}
	refunded := min(rb.RefundedBase+rf.Amount, rb.OrderAmount)
	target := rb.Amount
	if refunded < rb.OrderAmount {
		target = money.Amount(mulDiv(int64(rb.Amount), int64(refunded), int64(rb.OrderAmount)))
	}
	delta := max(target-rb.Reversed, 0)
	if err := store.InviteRebateAddReversal(ctx, tx, rb.ID, refunded-rb.RefundedBase, delta); err != nil {
		return err
	}
	if delta == 0 {
		return nil
	}
	return store.InviteRelationAddTotal(ctx, tx, rb.InviteeID, -delta)
}

// ---------------------------------------------------------------- 入账与扣回

// RebateStats 是一轮返利入账任务的结果。
type RebateStats struct {
	Settled int // 入账（或因净额为 0 而取消）的返利数
	Clawed  int // 冲回金额已从邀请人余额全部扣回的返利数
	Owed    int // 邀请人余额不足、冲回金额没能全部扣回（留作欠款）的返利数
	Failed  int
}

// SettleRebates 把到期的待入账返利记入邀请人余额，并把已入账返利上新产生的冲回金额从邀请人余额扣回。
// 幂等、可多实例并发：每条返利在事务内锁定后按状态闸门处理，只会记账一次。
func (s *Service) SettleRebates(ctx context.Context, limit int) (*RebateStats, error) {
	st := &RebateStats{}
	due, err := store.InviteRebateDueIDs(ctx, s.d.Pool, s.now(), limit)
	if err != nil {
		return st, err
	}
	for _, id := range due {
		done, err := s.settleRebate(ctx, id)
		if err != nil {
			st.Failed++
			s.d.Logger.ErrorContext(ctx, "growth: 返利入账失败", "rebate_id", id, "err", err)
			continue
		}
		if done {
			st.Settled++
		}
	}
	claw, err := store.InviteRebateClawIDs(ctx, s.d.Pool, limit)
	if err != nil {
		return st, err
	}
	for _, id := range claw {
		res, err := s.clawRebate(ctx, id)
		if err != nil {
			st.Failed++
			s.d.Logger.ErrorContext(ctx, "growth: 返利冲回失败", "rebate_id", id, "err", err)
			continue
		}
		switch res {
		case clawDone:
			st.Clawed++
		case clawOwed:
			st.Owed++
		}
	}
	return st, nil
}

// settleRebateOfTrade 尝试立刻入账某个业务单号的返利（到期才会真的记账）。失败只记日志，后台任务会兜底。
// 入账延迟现在至少 1 天（见 InviteRules），刚登记的返利不会到期，这里实际上不再记账；保留它是为了让
// 挂接点（PaidAfter、用户组购买）不必改动。
func (s *Service) settleRebateOfTrade(ctx context.Context, kind int16, tradeNo string) {
	rules := s.InviteRules(ctx)
	if !rules.Open || rules.SettleDays > 0 {
		return
	}
	var id int64
	err := s.d.Pool.QueryRow(ctx, `SELECT id FROM invite_rebates WHERE kind = $1 AND trade_no = $2 AND status = 0`, kind, tradeNo).Scan(&id)
	if err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			s.d.Logger.WarnContext(ctx, "growth: 查询待入账返利失败", "trade_no", tradeNo, "err", err)
		}
		return
	}
	if _, err := s.settleRebate(ctx, id); err != nil {
		s.d.Logger.WarnContext(ctx, "growth: 返利即时入账失败，稍后由任务重试", "rebate_id", id, "err", err)
	}
}

// rebateDeferDelay 是被邀请商户余额为负时返利入账的推迟时长。
const rebateDeferDelay = time.Hour

// settleRebate 入账一条返利。加锁顺序：邀请人商户行 → 返利行。
// 被邀请商户余额为负时不入账，把入账时间推迟 rebateDeferDelay（见安全说明：防止直清订单欠费套返利）。
func (s *Service) settleRebate(ctx context.Context, id int64) (bool, error) {
	peek, err := store.InviteRebateGet(ctx, s.d.Pool, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	done := false
	err = db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
		_, merr := store.MerchantGetForUpdate(ctx, tx, peek.InviterID)
		if merr != nil && !errors.Is(merr, store.ErrNotFound) {
			return merr
		}
		rb, err := store.InviteRebateGetForUpdate(ctx, tx, id)
		if err != nil {
			return err
		}
		now := s.now()
		if rb.Status != model.RebatePending || rb.SettleAt.After(now) || rb.InviterID != peek.InviterID {
			return nil
		}
		net := rb.Net()
		if net > 0 && merr == nil {
			// 被邀请商户余额为负（欠平台服务费等）时暂缓入账，推迟后再看；不锁被邀请商户行，避免与入账事务交叉加锁
			invitee, err := store.MerchantGet(ctx, tx, rb.InviteeID)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return err
			}
			if invitee != nil && invitee.Balance < 0 {
				_, err := store.InviteRebateDefer(ctx, tx, id, now.Add(rebateDeferDelay))
				return err
			}
		}
		if net <= 0 || merr != nil {
			remark := "入账前已全部冲回"
			if merr != nil {
				remark = "邀请人不存在"
			}
			_, err := store.InviteRebateMarkCanceled(ctx, tx, id, remark)
			done = err == nil
			return err
		}
		remark := "邀请返利：商户 " + idStr(rb.InviteeID) + " 的订单"
		if rb.Kind == model.RebateGroup {
			remark = "邀请返利：商户 " + idStr(rb.InviteeID) + " 购买用户组"
		}
		if _, err := s.d.Ledger.Change(ctx, tx, ledger.ChangeInput{
			MerchantID: rb.InviterID, Direction: model.DirIncome, Amount: net, BizType: model.BalInviteRebate,
			TradeNo: rb.TradeNo, Remark: remark,
		}); err != nil {
			return err
		}
		hit, err := store.InviteRebateMarkSettled(ctx, tx, id, now)
		if err != nil {
			return err
		}
		if !hit {
			return errors.New("growth: 返利状态在锁定期间被改动")
		}
		done = true
		return nil
	})
	return done && err == nil, err
}

// clawRebate 的处理结果。
const (
	clawNone = iota // 没有需要扣回的金额（已被并发的另一轮处理）
	clawDone        // 冲回金额已全部扣回
	clawOwed        // 邀请人余额不足，只扣回了一部分（或完全没扣到），其余留作欠款
)

// clawRebate 把一条已入账返利上尚未扣回的冲回金额从邀请人余额扣回。加锁顺序：邀请人商户行 → 返利行。
//
// 只扣邀请人余额够扣的部分，不把余额扣成负数：
//   - 扣到的部分照常记一条「邀请返利冲回」支出流水，reversed_applied 相应增加；
//   - 扣不到的部分不记账，留在返利行上（reversed − reversed_applied，model.InviteRebate.Debt），并把 debt_at
//     记为首次发现的时间、记一条风控事件（rebate_debt）供平台处理（联系邀请人、从保证金抵扣或调账核销）；
//     之后邀请人余额一旦转正（新的返利入账、订单收入、充值），下一轮任务继续扣，扣清后清空 debt_at。
//
// 为什么不直接扣成负数：负余额只是账面上的一个数，对一个不再使用的账号没有任何约束力，却会让「商户余额合计」
// 把一笔大概率收不回的钱算成平台的应收，也让这笔损失淹没在普通的负余额里没人处理。按实际扣到的金额记账，
// 余额账与复式账本始终只反映真实发生的资金变动；欠款单独挂在返利行上，有明确的条目、金额和告警。
// 这笔欠款本身应当很少出现：返利要过了入账延迟才进余额（见本文件开头的说明）。
func (s *Service) clawRebate(ctx context.Context, id int64) (int, error) {
	peek, err := store.InviteRebateGet(ctx, s.d.Pool, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return clawNone, nil
		}
		return clawNone, err
	}
	var (
		res      = clawNone
		taken    money.Amount
		short    money.Amount
		newDebt  bool
		rebateOf *model.InviteRebate
	)
	err = db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
		res, taken, short, newDebt = clawNone, 0, 0, false
		var balance money.Amount
		inviter, err := store.MerchantGetForUpdate(ctx, tx, peek.InviterID)
		switch {
		case err == nil:
			balance = inviter.Balance
		case errors.Is(err, store.ErrNotFound):
			// 邀请人已不存在：没有余额可扣，全部留作欠款
		default:
			return err
		}
		rb, err := store.InviteRebateGetForUpdate(ctx, tx, id)
		if err != nil {
			return err
		}
		owed := rb.Debt()
		if owed <= 0 || rb.InviterID != peek.InviterID {
			return nil
		}
		taken = min(owed, max(balance, 0))
		short = owed - taken
		if taken > 0 {
			if _, err := s.d.Ledger.Change(ctx, tx, ledger.ChangeInput{
				MerchantID: rb.InviterID, Direction: model.DirExpense, Amount: taken, BizType: model.BalInviteReverse,
				TradeNo: rb.TradeNo, Remark: "邀请返利冲回：商户 " + idStr(rb.InviteeID) + " 的订单退款",
			}); err != nil {
				return err
			}
		}
		hit, err := store.InviteRebateApplyClaw(ctx, tx, id, taken, s.now())
		if err != nil {
			return err
		}
		if !hit {
			return errors.New("growth: 返利冲回状态在锁定期间被改动")
		}
		rebateOf, newDebt = rb, short > 0 && rb.DebtAt == nil
		if short > 0 {
			res = clawOwed
		} else {
			res = clawDone
		}
		return nil
	})
	if err != nil {
		return clawNone, err
	}
	if newDebt {
		s.rebateDebtAlert(ctx, rebateOf, taken, short)
	}
	return res, nil
}

// rebateDebtAlert 在一条返利首次出现扣不回的冲回欠款时告警：写日志并记风控事件（后台「风控记录」可见）。
func (s *Service) rebateDebtAlert(ctx context.Context, rb *model.InviteRebate, taken, short money.Amount) {
	msg := "邀请返利冲回欠款：邀请人 " + idStr(rb.InviterID) + " 的返利（被邀请商户 " + idStr(rb.InviteeID) + "，订单 " + rb.TradeNo +
		"）在入账后订单发生退款，应冲回的金额中已扣回 " + taken.String() + " 元，仍有 " + short.String() +
		" 元因邀请人余额不足未能扣回。邀请人余额转正后系统会继续扣回；请核实是否存在串通套取返利，必要时从保证金抵扣或调账处理"
	s.d.Logger.WarnContext(ctx, "growth: 邀请返利冲回欠款", "rebate_id", rb.ID, "inviter_id", rb.InviterID,
		"invitee_id", rb.InviteeID, "trade_no", rb.TradeNo, "taken", taken.String(), "short", short.String())
	if s.d.Risk != nil {
		s.d.Risk.Record(context.WithoutCancel(ctx), rb.InviterID, model.RiskRebateDebt, msg, "")
	}
}

// RebateDebt 返回已入账返利上尚未扣回的冲回欠款合计与条数（inviterID 为 0 表示全站）。
func (s *Service) RebateDebt(ctx context.Context, inviterID int64) (money.Amount, int64, error) {
	return store.InviteRebateDebtSum(ctx, s.d.Pool, inviterID)
}

// CancelRebate 由后台取消一条待入账的返利（已入账的不能取消，应通过调账处理）。原因必填。
func (s *Service) CancelRebate(ctx context.Context, id int64, reason string) (*model.InviteRebate, error) {
	reason, err := cleanText("原因", reason, maxReasonLen)
	if err != nil {
		return nil, err
	}
	if reason == "" {
		return nil, model.BadRequest("请填写原因")
	}
	peek, err := store.InviteRebateGet(ctx, s.d.Pool, id)
	if err != nil {
		return nil, notFound(err, "返利记录不存在")
	}
	err = db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
		// 与退款冲回相同的加锁顺序：被邀请商户行 → 返利行 → 关系行
		if _, err := store.MerchantGetForUpdate(ctx, tx, peek.InviteeID); err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		rb, err := store.InviteRebateGetForUpdate(ctx, tx, id)
		if err != nil {
			return err
		}
		if rb.Status != model.RebatePending {
			return model.Conflict("返利当前状态为「%s」，不能取消", model.RebateStatusName(rb.Status))
		}
		if _, err := store.InviteRebateMarkCanceled(ctx, tx, id, "后台取消："+reason); err != nil {
			return err
		}
		return store.InviteRelationAddTotal(ctx, tx, rb.InviteeID, -rb.Net())
	})
	if err != nil {
		return nil, err
	}
	return store.InviteRebateGet(ctx, s.d.Pool, id)
}
