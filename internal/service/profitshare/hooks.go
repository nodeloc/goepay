package profitshare

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/ledger"
	"github.com/nodeloc/goepay/internal/store"
)

// orders.ext 里的键。extFlag 由交易核心读取（为 true 时下单要求上游冻结资金），extRule 是下单时的规则快照。
const (
	extFlag = "profit_sharing"
	extRule = "ps_rule"
)

// ruleSnapshot 是下单时命中的分账规则快照：之后改接收方的比例、承担方、启停都不影响已下的单。
// 接收方的账号、姓名创建后不可修改且只做软删除，入账时凭 ID 读取。
type ruleSnapshot struct {
	ChannelID    int64       `json:"channel_id"`
	SubChannelID int64       `json:"sub_channel_id"`
	Items        []ruleEntry `json:"items"`
}

type ruleEntry struct {
	ReceiverID int64    `json:"id"`
	RateBP     money.BP `json:"rate_bp"`
	Owner      int16    `json:"owner"`
	Bearer     int16    `json:"bearer"`
}

// shareAmount 按比例计算分账金额，向下取整到分（不会因为四舍五入多分出去）。
func shareAmount(base money.Amount, bp money.BP) money.Amount {
	if base <= 0 || bp <= 0 {
		return 0
	}
	return money.Amount(int64(base) * int64(bp) / int64(money.FullBP))
}

// ShareNoOf 返回订单对应的平台分账单号。
func ShareNoOf(tradeNo string) string { return "PS" + tradeNo }

// matches 判断接收方是否适用于该订单。
func matches(r *model.PSReceiver, o *model.Order, merchantOpen bool) bool {
	if r.Status != model.StatusOn || r.DeletedAt != nil || r.SubChannelID != o.SubChannelID {
		return false
	}
	if r.MerchantID != 0 && r.MerchantID != o.MerchantID {
		return false
	}
	if r.Owner == model.PSOwnerMerchant && (!merchantOpen || r.MerchantID != o.MerchantID) {
		return false
	}
	return o.PayAmount >= r.MinAmount
}

// Routed 是选路完成钩子（trade.RoutedHook）：通道开启了分账、插件支持分账、且有适用的接收方时，
// 给订单打上 profit_sharing 标记并写入规则快照。只读进程内缓存。
//
// 适用规则：同一通道、同一子通道（0 = 用平台参数收款），适用商户为 0 或本商户，订单实付不低于最低金额；
// 商户自行配置的接收方只在系统允许时生效。多个接收方同时适用时平台配置的在前、再按 ID，
// 累计比例超过上限（系统设置与上游限制取小）的接收方跳过并记日志——配置时已校验，这里只是兜底。
func (s *Service) Routed(ctx context.Context, o *model.Order, ch *model.Channel) map[string]any {
	if o == nil || ch == nil || !ch.ProfitSharing || o.BizType == model.BizRecharge || o.PayAmount <= 0 {
		return nil
	}
	p, ok := channel.Get(ch.Plugin)
	if !ok {
		return nil
	}
	if _, ok := p.(channel.ProfitSharer); !ok {
		return nil
	}
	list, err := s.receivers(ctx, ch.ID)
	if err != nil {
		// 读不到规则时不分账：钱不会少，只是这笔订单的接收方拿不到分账
		s.d.Logger.ErrorContext(ctx, "profitshare: 读取分账接收方失败，本单不分账", "trade_no", o.TradeNo, "err", err)
		return nil
	}
	if len(list) == 0 {
		return nil
	}
	merchantOpen := s.MerchantReceiversOpen(ctx)
	limit := s.MaxRate(ctx, ch.Plugin)
	snap := ruleSnapshot{ChannelID: ch.ID, SubChannelID: o.SubChannelID}
	var sum money.BP
	for _, owner := range []int16{model.PSOwnerPlatform, model.PSOwnerMerchant} {
		for i := range list {
			r := &list[i]
			if r.Owner != owner || !matches(r, o, merchantOpen) || shareAmount(o.PayAmount, r.RateBP) <= 0 {
				continue
			}
			if sum+r.RateBP > limit {
				s.d.Logger.WarnContext(ctx, "profitshare: 分账比例合计超过上限，跳过该接收方",
					"trade_no", o.TradeNo, "receiver_id", r.ID, "limit", limit.String())
				continue
			}
			sum += r.RateBP
			snap.Items = append(snap.Items, ruleEntry{ReceiverID: r.ID, RateBP: r.RateBP, Owner: r.Owner, Bearer: r.Bearer})
		}
	}
	if len(snap.Items) == 0 {
		return nil
	}
	return map[string]any{extFlag: true, extRule: snap}
}

// parseRule 读出订单的分账标记与规则快照。
func parseRule(raw json.RawMessage) (*ruleSnapshot, bool) {
	if len(raw) == 0 {
		return nil, false
	}
	var ext struct {
		Flag any           `json:"profit_sharing"`
		Rule *ruleSnapshot `json:"ps_rule"`
	}
	if json.Unmarshal(raw, &ext) != nil || ext.Rule == nil || len(ext.Rule.Items) == 0 {
		return nil, false
	}
	if b, ok := ext.Flag.(bool); !ok || !b {
		return nil, false
	}
	return ext.Rule, true
}

// reserves 判断该明细的金额是否要从商户余额预扣：平台代收通道且由商户承担。
func reserves(channelMode, bearer int16) bool {
	return channelMode != model.ChannelModeDirect && bearer == model.PSBearerMerchant
}

// PaidTx 是入账事务内钩子（trade.PaidTxHook）：按下单时的规则快照生成分账单（待分账），
// 平台代收通道里由商户承担的部分同时从商户余额预扣。同一订单只生成一张（ps_orders.trade_no 唯一）。
func (s *Service) PaidTx(ctx context.Context, tx pgx.Tx, o *model.Order) error {
	rule, ok := parseRule(o.Ext)
	if !ok {
		return nil
	}
	if rule.ChannelID != o.ChannelID || rule.SubChannelID != o.SubChannelID {
		// 下单后被后台改了通道：快照对新通道无效，不分账
		s.d.Logger.WarnContext(ctx, "profitshare: 订单的通道与分账快照不一致，不分账", "trade_no", o.TradeNo)
		return nil
	}
	ids := make([]int64, 0, len(rule.Items))
	for _, it := range rule.Items {
		ids = append(ids, it.ReceiverID)
	}
	rows, err := store.PSReceiversByIDs(ctx, tx, ids)
	if err != nil {
		return err
	}
	byID := make(map[int64]*model.PSReceiver, len(rows))
	for i := range rows {
		byID[rows[i].ID] = &rows[i]
	}
	paidAt := s.now()
	if o.PaidAt != nil {
		paidAt = *o.PaidAt
	}
	ps := &model.PSOrder{
		ShareNo: ShareNoOf(o.TradeNo), TradeNo: o.TradeNo, MerchantID: o.MerchantID, ChannelID: o.ChannelID,
		SubChannelID: o.SubChannelID, ChannelMode: o.ChannelMode, OrderAmount: o.PayAmount,
		Status: model.PSPending, DueAt: paidAt.Add(s.delay(ctx)), CreatedAt: paidAt,
	}
	// 商户自建的接收方等同于「把钱转出本商户」：商户状态、结算开关、系统门禁不满足时这些接收方不参与分账
	// （订单照常入账），预扣也不允许把余额扣成负数（见下）。商户行已被入账事务锁定。
	merchantOK := true
	var merchantBal money.Amount
	for _, it := range rule.Items {
		if it.Owner != model.PSOwnerMerchant {
			continue
		}
		m, err := store.MerchantGetForUpdate(ctx, tx, o.MerchantID)
		if err != nil {
			return err
		}
		merchantBal = m.Balance
		if why := s.outflowBlocked(ctx, tx, m); why != "" {
			merchantOK = false
			s.d.Logger.WarnContext(ctx, "profitshare: 商户自建接收方不参与本单分账", "trade_no", o.TradeNo, "reason", why)
		}
		break
	}
	var items []*model.PSOrderItem
	var merchantReserved money.Amount
	for _, it := range rule.Items {
		r := byID[it.ReceiverID]
		amount := shareAmount(o.PayAmount, it.RateBP)
		if r == nil || amount <= 0 || (it.Owner == model.PSOwnerMerchant && !merchantOK) {
			continue
		}
		item := &model.PSOrderItem{
			ShareNo: ps.ShareNo, ReceiverID: r.ID, Owner: it.Owner, Bearer: it.Bearer, AccountType: r.AccountType,
			Account: r.Account, AccountMask: r.AccountMask, Name: r.Name, Relation: r.Relation, RateBP: it.RateBP,
			Amount: amount, Status: model.PSItemPending,
		}
		if reserves(o.ChannelMode, it.Bearer) {
			item.Reserved = amount
		}
		if it.Owner == model.PSOwnerMerchant {
			merchantReserved += item.Reserved
		}
		ps.Amount += amount
		ps.Reserved += item.Reserved
		items = append(items, item)
	}
	if merchantReserved > 0 && merchantBal-ps.Reserved < 0 {
		// 商户自建接收方的预扣不能把余额扣成负数：整体去掉商户自建的部分（平台配置的照常预扣）
		s.d.Logger.WarnContext(ctx, "profitshare: 余额不足以预扣商户自建接收方的分账，本单不分给这些接收方", "trade_no", o.TradeNo)
		kept := items[:0]
		ps.Amount, ps.Reserved = 0, 0
		for _, it := range items {
			if it.Owner == model.PSOwnerMerchant {
				continue
			}
			ps.Amount += it.Amount
			ps.Reserved += it.Reserved
			kept = append(kept, it)
		}
		items = kept
	}
	if len(items) == 0 {
		return nil
	}
	inserted, err := store.PSOrderInsert(ctx, tx, ps)
	if err != nil || !inserted {
		return err
	}
	for _, it := range items {
		if err := store.PSOrderItemInsert(ctx, tx, it); err != nil {
			return err
		}
	}
	_, err = s.d.Ledger.Change(ctx, tx, ledger.ChangeInput{
		MerchantID: o.MerchantID, Direction: model.DirExpense, Amount: ps.Reserved,
		BizType: model.BalProfitShare, TradeNo: o.TradeNo, Remark: "分账预扣 " + ps.ShareNo,
		// 这笔钱刚随订单入账，正常情况下余额足够；即使不够（例如入账前已是负数）也不能因此让订单入账失败。
		// 只有平台配置的接收方会走到负数：商户自建的部分在上面已保证不会扣成负数。
		AllowNegative: true,
	})
	return err
}

// errRedispatch 表示分账单的状态在加锁后已经变化，需要按新状态重新处理。
var errRedispatch = errors.New("profitshare: status changed")

// 退款联动（三个钩子配合 trade.Refund，均在 trade 的前置校验——订单状态、可退金额、余额——通过之后才会执行）：
//
//   - RefundCredit（只读）：估算本次退款会退回商户余额的金额，供 trade 判断余额是否足够；
//   - RefundBefore（事务外，可访问上游）：处理中拒绝退款（ErrPSProcessing）；分账成功的按比例从各接收方回退，
//     回退成功才放行，回退处理中拒绝退款，回退失败时按系统设置拒绝退款（ErrPSReturnFail）或放行并记风控事件；
//   - RefundPrepareTx（事务 A 内，订单行已加锁）：待分账 / 失败待处理的按退款后的剩余金额等比调低
//     （退回多预扣的余额），全额退款时取消。与退款单、扣款同成同败，退款没生成就什么都不会改。
//
// 为什么「调低」放进事务 A、「回退」留在事务外：调低只改库，可以与退款原子提交；回退要调用上游，只能在事务外、
// 且必须在上游退款之前完成（钱分出去之后上游往往不允许退款）。回退之后事务 A 仍失败（并发导致）时，
// trade 调用 RefundBefore 返回的 undo 补偿：把本次回退中「按当前已退金额并不需要」的部分从商户余额冲回，
// 并记风控事件，由人工把这笔钱重新分给接收方——保证商户不会因为一笔没退成的退款多拿钱。

// RefundBefore 是退款前置钩子（trade.RefundBeforeHook），见上文。
func (s *Service) RefundBefore(ctx context.Context, o *model.Order, amount money.Amount) (func(context.Context), error) {
	ps, err := store.PSOrderGetByTradeNo(ctx, s.d.Pool, o.TradeNo)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	remain := remainAfter(o, amount)
	for attempt := 0; attempt < 3; attempt++ {
		switch ps.Status {
		case model.PSProcessing:
			return nil, model.ErrPSProcessing
		case model.PSSuccess:
			nos, err := s.returnSharesTracked(ctx, ps.ShareNo, remain, model.PSReturnByRefund, "")
			if errors.Is(err, errRedispatch) {
				break
			}
			var undo func(context.Context)
			if len(nos) > 0 {
				shareNo, mid := ps.ShareNo, ps.MerchantID
				undo = func(ctx context.Context) { s.undoRefundReturns(ctx, mid, shareNo, nos) }
			}
			if err != nil {
				// 回退没有全部成功、退款不会发起：已成功的那部分同样要按当前状态补偿
				if undo != nil {
					undo(ctx)
				}
				return nil, err
			}
			return undo, nil
		default: // 待分账 / 失败待处理在事务 A 内调低（RefundPrepareTx）；已取消 / 已回退不处理
			return nil, nil
		}
		if ps, err = store.PSOrderGet(ctx, s.d.Pool, ps.ShareNo); err != nil {
			return nil, err
		}
	}
	return nil, model.ErrPSProcessing
}

// remainAfter 返回本次退款（amount 为 0 表示剩余全部）之后订单还剩的金额。
func remainAfter(o *model.Order, amount money.Amount) money.Amount {
	if amount <= 0 {
		amount = o.Refundable()
	}
	return max(o.PayAmount-o.Refunded-amount, 0)
}

// RefundPrepareTx 是事务 A 内的退款准备钩子（trade.RefundPrepareTxHook，订单行已加锁）：
// 待分账 / 失败待处理的分账单按退款后的剩余金额等比调低并退回多预扣的余额；分账处理中拒绝退款。
// 加锁顺序：订单 → 分账单 → 商户（与退款成功事务、分账各操作的「分账单 → 商户」一致）。
func (s *Service) RefundPrepareTx(ctx context.Context, tx pgx.Tx, o *model.Order, amount money.Amount) error {
	ps, err := store.PSOrderGetByTradeNo(ctx, tx, o.TradeNo)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if ps, err = store.PSOrderGetForUpdate(ctx, tx, ps.ShareNo); err != nil {
		return err
	}
	switch ps.Status {
	case model.PSProcessing:
		return model.ErrPSProcessing
	case model.PSPending, model.PSFailed:
		_, err := s.reduceTx(ctx, tx, ps, max(o.PayAmount-o.Refunded-amount, 0), "退款调低分账")
		return err
	}
	return nil
}

// RefundCredit 是退款余额估算钩子（trade.RefundCreditHook，只读）：估算本次退款中分账联动会退回商户余额的金额——
// 待分账 / 失败待处理调低时退回的预扣，加上分账成功时由商户承担部分的回退。
func (s *Service) RefundCredit(ctx context.Context, o *model.Order, amount money.Amount) (money.Amount, error) {
	ps, err := store.PSOrderGetByTradeNo(ctx, s.d.Pool, o.TradeNo)
	if errors.Is(err, store.ErrNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	items, err := store.PSOrderItems(ctx, s.d.Pool, ps.ShareNo)
	if err != nil {
		return 0, err
	}
	remain := remainAfter(o, amount)
	var credit money.Amount
	for _, it := range items {
		keep := min(shareAmount(remain, it.RateBP), it.Amount)
		switch {
		case (ps.Status == model.PSPending || ps.Status == model.PSFailed) &&
			(it.Status == model.PSItemPending || it.Status == model.PSItemFailed) && it.Reserved > keep:
			credit += it.Reserved - keep
		case ps.Status == model.PSSuccess && it.Status == model.PSItemSuccess && reserves(ps.ChannelMode, it.Bearer):
			if need := it.Amount - it.Returned - it.InReturn - keep; need > 0 {
				credit += need
			}
		}
	}
	return credit, nil
}

// undoRefundReturns 是退款前置回退之后、退款没有生成时的补偿。对本次新建且已成功的回退单，
// 按订单当前的已退金额重新计算各接收方应保留的金额，超出「应回退」的部分视为多退：
// 由商户承担的（平台代收通道）从商户余额冲回（允许为负），并记风控事件提示人工把这笔钱重新分给接收方。
// 只在补偿时调用；错误只记日志。
func (s *Service) undoRefundReturns(ctx context.Context, merchantID int64, shareNo string, returnNos []string) {
	err := db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
		ps, err := store.PSOrderGetForUpdate(ctx, tx, shareNo)
		if err != nil {
			return err
		}
		o, err := store.OrderGet(ctx, tx, ps.TradeNo)
		if err != nil {
			return err
		}
		items, err := store.PSOrderItems(ctx, tx, shareNo)
		if err != nil {
			return err
		}
		byID := make(map[int64]*model.PSOrderItem, len(items))
		for i := range items {
			byID[items[i].ID] = &items[i]
		}
		remainNow := max(o.PayAmount-o.Refunded, 0)
		// 每个接收方「多退」的额度，按本次回退单逐张抵扣，避免把之前（后台手动等）的回退也算进来
		over := map[int64]money.Amount{}
		for id, it := range byID {
			justified := it.Amount - min(shareAmount(remainNow, it.RateBP), it.Amount)
			if d := it.Returned - justified; d > 0 {
				over[id] = d
			}
		}
		var debit, total money.Amount
		for _, no := range returnNos {
			r, err := store.PSReturnGet(ctx, tx, no)
			if err != nil {
				return err
			}
			if r.Status != model.PSReturnSuccess {
				continue
			}
			c := min(over[r.ItemID], r.Amount)
			if c <= 0 {
				continue
			}
			over[r.ItemID] -= c
			total += c
			if it := byID[r.ItemID]; it != nil && reserves(ps.ChannelMode, it.Bearer) {
				debit += c
			}
		}
		if total == 0 {
			return nil
		}
		// 账本：多退的钱仍欠接收方（待人工重新分账），记入 PS:PAYABLE；商户承担的部分借商户余额，
		// 平台承担的部分冲回当初回退时冲减的分账支出。直清通道的回退不经平台账，这里也不记。
		var lines []ledger.Line
		if ps.ChannelMode != model.ChannelModeDirect {
			lines = []ledger.Line{ledger.Cr(model.AcctPSPayable, total), ledger.Dr(model.AcctExpProfitShare, total-debit)}
		}
		if _, err := s.d.Ledger.Change(ctx, tx, ledger.ChangeInput{
			MerchantID: ps.MerchantID, Direction: model.DirExpense, Amount: debit,
			BizType: model.BalProfitShare, TradeNo: ps.TradeNo, Remark: "退款未完成，冲回分账回退 " + shareNo,
			AllowNegative: true, Lines: lines,
		}); err != nil {
			return err
		}
		s.riskRecord(ctx, ps.MerchantID, model.RiskPSReturnFail,
			"分账单 "+shareNo+" 为退款回退了 "+total.String()+" 元，但退款没有完成：已从商户余额冲回 "+debit.String()+
				" 元，请人工把这笔钱重新分给接收方")
		return nil
	})
	if err != nil {
		s.d.Logger.ErrorContext(ctx, "profitshare: 退款未完成时补偿分账回退失败，需人工处理", "share_no", shareNo, "err", err)
		s.riskRecord(ctx, merchantID, model.RiskPSReturnFail, "分账单 "+shareNo+" 退款未完成，补偿分账回退失败，需人工核对")
	}
}

// reduce 把待分账 / 失败待处理的分账单按剩余金额 remain 等比调低（只降不升），退回多预扣的商户余额；
// 全部调为 0 时取消分账单。状态已变化时返回 errRedispatch。
func (s *Service) reduce(ctx context.Context, shareNo string, remain money.Amount, why string) error {
	return db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
		ps, err := store.PSOrderGetForUpdate(ctx, tx, shareNo)
		if err != nil {
			return err
		}
		if ps.Status != model.PSPending && ps.Status != model.PSFailed {
			return errRedispatch
		}
		_, err = s.reduceTx(ctx, tx, ps, remain, why)
		return err
	})
}

// reduceTx 是 reduce 的事务内部分（分账单已加锁）。返回是否有变化。
func (s *Service) reduceTx(ctx context.Context, tx pgx.Tx, ps *model.PSOrder, remain money.Amount, why string) (bool, error) {
	items, err := store.PSOrderItems(ctx, tx, ps.ShareNo)
	if err != nil {
		return false, err
	}
	var (
		release, total, reserved money.Amount
		changed                  bool
	)
	for i := range items {
		it := &items[i]
		if it.Status != model.PSItemPending && it.Status != model.PSItemFailed {
			continue
		}
		target := min(shareAmount(remain, it.RateBP), it.Amount)
		if target < it.Amount {
			newReserved := it.Reserved
			if it.Reserved > 0 {
				newReserved = target
			}
			f := store.Fields{"amount": target, "reserved": newReserved}
			if target == 0 {
				f["status"] = model.PSItemCancelled
			}
			if _, err := store.PSOrderItemUpdate(ctx, tx, it.ID, f); err != nil {
				return false, err
			}
			release += it.Reserved - newReserved
			it.Amount, it.Reserved = target, newReserved
			changed = true
		}
		total += it.Amount
		reserved += it.Reserved
	}
	if !changed {
		return false, nil
	}
	f := store.Fields{"amount": total, "reserved": reserved}
	if total == 0 {
		now := s.now()
		f["status"] = model.PSCancelled
		f["finished_at"] = now
		f["err_msg"] = why + "：订单已全额退款，取消分账"
		f["finish_status"] = model.PSFinishNone
		if remain > 0 {
			// 还有没退的钱冻结在上游：需要解冻
			f["finish_status"] = model.PSFinishPending
			f["err_msg"] = why + "：分账金额已为 0，取消分账"
		}
	}
	if _, err := store.PSOrderUpdate(ctx, tx, ps.ShareNo, f); err != nil {
		return false, err
	}
	_, err = s.d.Ledger.Change(ctx, tx, ledger.ChangeInput{
		MerchantID: ps.MerchantID, Direction: model.DirIncome, Amount: release,
		BizType: model.BalProfitShareReturn, TradeNo: ps.TradeNo, Remark: why + " " + ps.ShareNo,
	})
	return true, err
}

// RefundTx 是退款成功事务内钩子（trade.RefundTxHook，订单行已加锁）：按退款后的剩余金额校正分账单——
// 尚未发起的再调低一次（兜底并发退款），已分出的金额仍超过应分金额时记风控事件（需人工回退）。
// 只在数据库出错时返回错误，不因分账原因阻止退款确认。
func (s *Service) RefundTx(ctx context.Context, tx pgx.Tx, o *model.Order, rf *model.Refund) error {
	ps, err := store.PSOrderGetByTradeNo(ctx, tx, o.TradeNo)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if ps, err = store.PSOrderGetForUpdate(ctx, tx, ps.ShareNo); err != nil {
		return err
	}
	remain := o.PayAmount - o.Refunded
	if remain < 0 {
		remain = 0
	}
	switch ps.Status {
	case model.PSPending, model.PSFailed:
		_, err := s.reduceTx(ctx, tx, ps, remain, "退款调低分账")
		return err
	case model.PSProcessing, model.PSSuccess:
		items, err := store.PSOrderItems(ctx, tx, ps.ShareNo)
		if err != nil {
			return err
		}
		var over money.Amount
		for _, it := range items {
			if it.Status != model.PSItemSuccess && !(ps.Status == model.PSProcessing && it.Status == model.PSItemPending) {
				continue
			}
			if d := it.Amount - it.Returned - it.InReturn - shareAmount(remain, it.RateBP); d > 0 {
				over += d
			}
		}
		if over > 0 {
			s.riskRecord(ctx, ps.MerchantID, model.RiskPSOverShare,
				"订单 "+o.TradeNo+" 退款 "+rf.RefundNo+" 成功后，已分出的金额比应分金额多 "+over.String()+" 元，请在分账单 "+ps.ShareNo+" 上手动回退")
		}
	}
	return nil
}
