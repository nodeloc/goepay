package profitshare

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/ledger"
	"github.com/nodeloc/goepay/internal/store"
)

const upstreamTimeout = 40 * time.Second

// detach 让上游调用不随请求取消而中断（与交易核心的退款一致）。
func detach(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), upstreamTimeout)
}

// upstream 是一次上游调用需要的东西：订单、插件的分账能力、叠加了子通道参数的通道实例。
type upstream struct {
	order  *model.Order
	sharer channel.ProfitSharer
	ch     *channel.Channel
}

// upstreamOf 取订单所用的通道（与支付、退款同一份参数：经 Trade.ChannelForOrder 叠加子通道）。
func (s *Service) upstreamOf(ctx context.Context, tradeNo string) (*upstream, error) {
	o, err := store.OrderGet(ctx, s.d.Pool, tradeNo)
	if err != nil {
		return nil, err
	}
	_, p, ch, err := s.d.Trade.ChannelForOrder(ctx, o)
	if err != nil {
		return nil, err
	}
	sharer, ok := p.(channel.ProfitSharer)
	if !ok {
		return nil, model.Rejected("该订单的支付通道不支持分账")
	}
	return &upstream{order: o, sharer: sharer, ch: ch}, nil
}

// channelOrder 把订单转成插件可见的形状。与交易核心一致，TradeNo 是订单在上游的商户订单号
// （model.Order.UpstreamTradeNo，设置了「上游订单号前缀」时带前缀），不是平台订单号。
func channelOrder(o *model.Order) *channel.Order {
	co := &channel.Order{
		TradeNo: o.UpstreamTradeNo(), APITradeNo: o.APITradeNo, Name: o.Name, Amount: o.PayAmount,
		ClientIP: o.ClientIP, CreatedAt: o.CreatedAt,
	}
	if o.ExpireAt != nil {
		co.ExpireAt = *o.ExpireAt
	}
	return co
}

// receiverOf 解密明细里的接收方账号与姓名。
func (s *Service) receiverOf(it *model.PSOrderItem) (channel.PSReceiver, error) {
	acct, err := s.d.Secret.Open(it.Account)
	if err != nil {
		return channel.PSReceiver{}, fmt.Errorf("profitshare: 解密分账明细 %d 的账号失败：%w", it.ID, err)
	}
	name := ""
	if it.Name != "" {
		if name, err = s.d.Secret.Open(it.Name); err != nil {
			return channel.PSReceiver{}, fmt.Errorf("profitshare: 解密分账明细 %d 的姓名失败：%w", it.ID, err)
		}
	}
	return channel.PSReceiver{Type: it.AccountType, Account: acct, Name: name, Relation: it.Relation}, nil
}

// errText 把插件错误转成可保存的说明（不含密钥；未知错误只给通用文案，细节写日志）。
func errText(err error) string {
	var ce *channel.Error
	if errors.As(err, &ce) {
		if ce.Code != "" {
			return "[" + ce.Code + "]" + ce.Msg
		}
		return ce.Msg
	}
	return "上游无响应或结果未知，等待查询"
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

// ---------------------------------------------------------------- 发起

// Submit 向上游发起分账。
//
//   - 任务调用（manual=false）：只处理已到期的待分账单；
//   - 后台调用（manual=true）：待分账的立即发起（不等延迟）；失败待处理的重新发起（换一个请求号：
//     share_no + R<次数>，避免与上一次失败的请求混淆）。
//
// 先在事务内把分账单从「待分账 / 失败」原子地改成「处理中」，再调上游，因此同一张分账单不会被并发发起两次；
// 处理中的分账单只能经 Query 用同一个请求号收敛。
func (s *Service) Submit(ctx context.Context, shareNo string, manual bool, operator string) (*model.PSOrder, error) {
	var (
		ps    *model.PSOrder
		items []model.PSOrderItem
	)
	now := s.now()
	err := db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
		var err error
		if ps, err = store.PSOrderGetForUpdate(ctx, tx, shareNo); err != nil {
			return err
		}
		switch {
		case ps.Status == model.PSPending && (manual || !ps.DueAt.After(now)):
		case ps.Status == model.PSFailed && manual:
			ps.Attempt++
		case ps.Status == model.PSProcessing:
			return model.ErrPSProcessing.WithMsg("该分账单正在处理中，请使用「查询」获取结果")
		default:
			return model.Rejected("当前状态（%s）不能发起分账", model.PSStatusName(ps.Status))
		}
		o, err := store.OrderGet(ctx, tx, ps.TradeNo)
		if err != nil {
			return err
		}
		if o.Status == model.OrderFrozen {
			if !manual {
				// 订单被冻结（纠纷处理中）：推迟一小时再看
				_, err := store.PSOrderUpdate(ctx, tx, shareNo, store.Fields{"due_at": now.Add(time.Hour)})
				ps = nil
				return err
			}
			return model.Rejected("订单已冻结，解冻后才能分账")
		}
		if o.APITradeNo == "" {
			return model.Rejected("订单缺少上游交易号，无法分账")
		}
		all, err := store.PSOrderItems(ctx, tx, shareNo)
		if err != nil {
			return err
		}
		// 商户自建接收方：发起前再检查一次商户状态与结算门禁，不满足的这部分不再分出（预扣退回商户余额）
		if all, err = s.dropBlockedMerchantItems(ctx, tx, ps, o, all, now); err != nil {
			return err
		}
		if ps.Status == model.PSCancelled {
			ps = nil // 全部被去掉：分账单已取消，等待解冻任务处理
			return nil
		}
		for _, it := range all {
			if (it.Status == model.PSItemPending || it.Status == model.PSItemFailed) && it.Amount > 0 {
				if it.Status == model.PSItemFailed {
					if _, err := store.PSOrderItemUpdate(ctx, tx, it.ID, store.Fields{"status": model.PSItemPending, "err_msg": ""}); err != nil {
						return err
					}
					it.Status = model.PSItemPending
				}
				items = append(items, it)
			}
		}
		if len(items) == 0 {
			return model.Rejected("分账单没有待分账的金额")
		}
		f := store.Fields{"status": model.PSProcessing, "attempt": ps.Attempt, "submitted_at": now, "checked_at": nil, "err_msg": ""}
		if operator != "" {
			f["operator"] = operator
		}
		if _, err := store.PSOrderUpdate(ctx, tx, shareNo, f); err != nil {
			return err
		}
		ps.Status = model.PSProcessing
		return nil
	})
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, model.NotFound("分账单不存在")
		}
		return nil, err
	}
	if ps == nil {
		return store.PSOrderGet(ctx, s.d.Pool, shareNo)
	}

	up, err := s.upstreamOf(ctx, ps.TradeNo)
	if err != nil {
		// 通道参数读不出来等：请求没有发出，判失败（可修复后重试）
		s.d.Logger.ErrorContext(ctx, "profitshare: 取订单通道失败，分账未发起", "share_no", shareNo, "err", err)
		msg := "支付通道不可用"
		if be, ok := model.AsBizError(err); ok {
			msg = be.Msg
		}
		return s.apply(ctx, shareNo, ps.Attempt, nil, channel.NewError("", msg), false)
	}
	req := &channel.ProfitShareRequest{
		Channel: up.ch, Order: channelOrder(up.order), ShareNo: ps.RequestNo(), Finish: true,
	}
	desc := s.desc(ctx)
	for i := range items {
		r, err := s.receiverOf(&items[i])
		if err != nil {
			s.d.Logger.ErrorContext(ctx, "profitshare: 解密接收方失败，分账未发起", "share_no", shareNo, "err", err)
			return s.apply(ctx, shareNo, ps.Attempt, nil, channel.NewError("", "接收方账号无法解密（主密钥可能已更换）"), false)
		}
		req.Receivers = append(req.Receivers, channel.PSShare{Receiver: r, Amount: items[i].Amount, Desc: desc})
	}
	uctx, cancel := detach(ctx)
	defer cancel()
	res, uerr := up.sharer.ProfitShare(uctx, req)
	if uerr != nil && !isDefinite(uerr) {
		s.d.Logger.WarnContext(ctx, "profitshare: 分账结果未知，保持处理中", "share_no", shareNo, "err", uerr)
	}
	return s.apply(uctx, shareNo, ps.Attempt, res, uerr, false)
}

// isDefinite 判断插件错误是否表示「请求没有发出」（可以确定失败）。
func isDefinite(err error) bool {
	var ce *channel.Error
	return errors.As(err, &ce) && !chutil.IsUnknownOutcome(err)
}

// Query 向上游查询一张处理中的分账单并收敛其状态（任务与后台「查询」按钮用）。查询没有结论时保持处理中。
func (s *Service) Query(ctx context.Context, shareNo string) (*model.PSOrder, error) {
	ps, err := store.PSOrderGet(ctx, s.d.Pool, shareNo)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, model.NotFound("分账单不存在")
		}
		return nil, err
	}
	if ps.Status != model.PSProcessing {
		return ps, nil
	}
	items, err := store.PSOrderItems(ctx, s.d.Pool, shareNo)
	if err != nil {
		return nil, err
	}
	up, err := s.upstreamOf(ctx, ps.TradeNo)
	if err != nil {
		s.touch(ctx, shareNo, "查询失败：支付通道不可用")
		return nil, err
	}
	req := &channel.ProfitShareRequest{
		Channel: up.ch, Order: channelOrder(up.order), ShareNo: ps.RequestNo(), APIShareNo: ps.APIShareNo, Finish: true,
	}
	for i := range items {
		if items[i].Status != model.PSItemPending {
			continue
		}
		r, err := s.receiverOf(&items[i])
		if err != nil {
			return nil, err
		}
		req.Receivers = append(req.Receivers, channel.PSShare{Receiver: r, Amount: items[i].Amount})
	}
	uctx, cancel := detach(ctx)
	defer cancel()
	res, uerr := up.sharer.ProfitShareQuery(uctx, req)
	return s.apply(uctx, shareNo, ps.Attempt, res, uerr, true)
}

// touch 记录一次没有结论的查询（推后下一次查询）。
func (s *Service) touch(ctx context.Context, shareNo, msg string) {
	if _, err := store.PSOrderUpdate(ctx, s.d.Pool, shareNo, store.Fields{"checked_at": s.now(), "err_msg": truncate(msg, 200)}); err != nil {
		s.d.Logger.WarnContext(ctx, "profitshare: 记录查询时间失败", "share_no", shareNo, "err", err)
	}
}

// apply 根据上游结果收敛一张处理中的分账单。attempt 用于确认结果属于当前这一次发起；不匹配或状态已变化时什么都不做。
// fromQuery 为 true 表示来自查询接口：此时 *channel.Error 只说明「查询没发出去」，不能据此判失败。
func (s *Service) apply(ctx context.Context, shareNo string, attempt int, res *channel.ProfitShareResult, uerr error, fromQuery bool) (*model.PSOrder, error) {
	now := s.now()
	var outcome int16 // 0 未定 / PSSuccess / PSFailed
	failMsg := ""
	switch {
	case uerr == nil && res != nil && res.Status == channel.StatusSuccess:
		outcome = model.PSSuccess
	case uerr == nil && res != nil && res.Status == channel.StatusFailed:
		outcome, failMsg = model.PSFailed, chutilFirst(res.Msg, "上游拒绝分账")
	case uerr == nil && res != nil:
		// 处理中：记下上游单号
	case !fromQuery && isDefinite(uerr):
		outcome, failMsg = model.PSFailed, errText(uerr)
	default:
		// 结果未知（或查询没发出去）：保持处理中
	}
	err := db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
		ps, err := store.PSOrderGetForUpdate(ctx, tx, shareNo)
		if err != nil {
			return err
		}
		if ps.Status != model.PSProcessing || ps.Attempt != attempt {
			return nil
		}
		f := store.Fields{"checked_at": now}
		if res != nil && res.APIShareNo != "" {
			f["api_share_no"] = truncate(res.APIShareNo, 64)
		}
		switch outcome {
		case 0:
			if uerr != nil {
				f["err_msg"] = truncate(errText(uerr), 200)
			}
			_, err := store.PSOrderUpdate(ctx, tx, shareNo, f)
			return err
		case model.PSFailed:
			items, err := store.PSOrderItems(ctx, tx, shareNo)
			if err != nil {
				return err
			}
			for _, it := range items {
				if it.Status != model.PSItemPending {
					continue
				}
				msg := failMsg
				if r := resultFor(res, &it, s); r != nil && r.Msg != "" {
					msg = r.Msg
				}
				if _, err := store.PSOrderItemUpdate(ctx, tx, it.ID, store.Fields{"status": model.PSItemFailed, "err_msg": truncate(msg, 200)}); err != nil {
					return err
				}
			}
			// 资金仍冻结在上游、预扣的余额也先不退：等人工重试或取消
			f["status"] = model.PSFailed
			f["err_msg"] = truncate(failMsg, 200)
			_, err = store.PSOrderUpdate(ctx, tx, shareNo, f)
			return err
		}
		// 成功：逐个接收方记结果；上游没有返回明细的按整单成功处理
		items, err := store.PSOrderItems(ctx, tx, shareNo)
		if err != nil {
			return err
		}
		var (
			release, shared money.Amount
			msgs            []string
			// 本次成功分出的钱（记账用）：从商户余额预扣的部分、由平台承担的部分
			outReserved, outPlatform money.Amount
		)
		for _, it := range items {
			if it.Status == model.PSItemSuccess {
				shared += it.Amount
				continue
			}
			if it.Status != model.PSItemPending {
				continue
			}
			st := channel.StatusSuccess
			msg := ""
			if r := resultFor(res, &it, s); r != nil {
				st, msg = r.Status, r.Msg
			}
			if st == channel.StatusFailed {
				// 分账请求已带完结标记，失败的这部分随剩余资金解冻给分账方：预扣的余额退回
				release += it.Reserved
				msg = chutilFirst(msg, "该接收方分账失败")
				msgs = append(msgs, it.AccountMask+"："+msg)
				if _, err := store.PSOrderItemUpdate(ctx, tx, it.ID, store.Fields{"status": model.PSItemFailed, "reserved": 0, "err_msg": truncate(msg, 200)}); err != nil {
					return err
				}
				continue
			}
			shared += it.Amount
			if ps.ChannelMode != model.ChannelModeDirect {
				outReserved += it.Reserved
				outPlatform += it.Amount - it.Reserved
			}
			if _, err := store.PSOrderItemUpdate(ctx, tx, it.ID, store.Fields{"status": model.PSItemSuccess, "reserved": 0, "err_msg": ""}); err != nil {
				return err
			}
		}
		f["status"] = model.PSSuccess
		f["amount"] = shared
		f["reserved"] = 0
		f["finish_status"] = model.PSFinishNone
		f["finished_at"] = now
		f["err_msg"] = truncate(strings.Join(msgs, "；"), 200)
		if shared == 0 {
			// 上游整体成功但每个接收方都失败了：按失败处理，不会再有钱分出去
			f["status"] = model.PSFailed
			f["finished_at"] = nil
			f["err_msg"] = truncate(chutilFirst(strings.Join(msgs, "；"), "全部接收方分账失败"), 200)
		}
		if _, err := store.PSOrderUpdate(ctx, tx, shareNo, f); err != nil {
			return err
		}
		// 钱从平台代收通道分给接收方：借 分账待付（商户承担，预扣时挂账）/ 借 平台承担的分账 / 贷 通道待清算。
		// 商户直清通道的钱在商户自己的账户里，平台账本不记。
		if _, err := s.d.Ledger.Post(ctx, tx, ledger.Entry{
			BizType: model.JournalPSShared, BizNo: shareNo, MerchantID: ps.MerchantID, Memo: "分账成功 " + shareNo,
			Lines: []ledger.Line{
				ledger.Dr(model.AcctPSPayable, outReserved),
				ledger.Dr(model.AcctExpProfitShare, outPlatform),
				ledger.Cr(ledger.Clearing(ps.ChannelID), outReserved+outPlatform),
			},
		}); err != nil {
			return err
		}
		// 失败的接收方：借 分账待付 / 贷 商户可用余额（默认对方科目）
		_, err = s.d.Ledger.Change(ctx, tx, ledger.ChangeInput{
			MerchantID: ps.MerchantID, Direction: model.DirIncome, Amount: release,
			BizType: model.BalProfitShareReturn, TradeNo: ps.TradeNo, Remark: "分账失败退回 " + shareNo,
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	out, err := store.PSOrderGet(ctx, s.d.Pool, shareNo)
	if err != nil {
		return nil, err
	}
	if outcome == model.PSFailed && !fromQuery && out.Status == model.PSFailed {
		return out, model.ErrUpstream.WithMsg("分账失败：%s", out.ErrMsg)
	}
	return out, nil
}

// resultFor 在上游结果里找某个明细的接收方结果（按账号匹配）；没有时返回 nil。
func resultFor(res *channel.ProfitShareResult, it *model.PSOrderItem, s *Service) *channel.PSShareResult {
	if res == nil || len(res.Receivers) == 0 {
		return nil
	}
	r, err := s.receiverOf(it)
	if err != nil {
		return nil
	}
	for i := range res.Receivers {
		if res.Receivers[i].Account == r.Account {
			return &res.Receivers[i]
		}
	}
	return nil
}

func chutilFirst(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// ---------------------------------------------------------------- 取消与解冻

// dropBlockedMerchantItems 在发起分账的事务内（分账单已加锁）检查商户自建接收方的明细：商户状态、结算开关、
// 余额、系统门禁不满足时把这些明细取消并退回预扣（加锁顺序：分账单 → 商户）。全部明细都被取消时
// 分账单改为已取消（需要时等待解冻），ps.Status 随之更新。返回更新后的明细。
func (s *Service) dropBlockedMerchantItems(ctx context.Context, tx pgx.Tx, ps *model.PSOrder, o *model.Order, all []model.PSOrderItem, now time.Time) ([]model.PSOrderItem, error) {
	has := false
	for _, it := range all {
		if it.Owner == model.PSOwnerMerchant && (it.Status == model.PSItemPending || it.Status == model.PSItemFailed) && it.Amount > 0 {
			has = true
		}
	}
	if !has {
		return all, nil
	}
	m, err := store.MerchantGet(ctx, tx, ps.MerchantID)
	if err != nil {
		return nil, err
	}
	why := s.outflowBlocked(ctx, tx, m)
	if why == "" {
		return all, nil
	}
	msg := truncate("商户自建接收方不予分账："+why, 200)
	if err := s.forgiveOwedTx(ctx, tx, ps, all, func(it *model.PSOrderItem) bool {
		return it.Owner == model.PSOwnerMerchant && (it.Status == model.PSItemPending || it.Status == model.PSItemFailed)
	}, "商户自建接收方不予分账，退回分账欠付 "+ps.ShareNo); err != nil {
		return nil, err
	}
	var release, total, reserved money.Amount
	for i := range all {
		it := &all[i]
		if it.Owner == model.PSOwnerMerchant && (it.Status == model.PSItemPending || it.Status == model.PSItemFailed) {
			if _, err := store.PSOrderItemUpdate(ctx, tx, it.ID, store.Fields{
				"status": model.PSItemCancelled, "amount": 0, "reserved": 0, "err_msg": msg,
			}); err != nil {
				return nil, err
			}
			release += it.Reserved
			it.Status, it.Amount, it.Reserved = model.PSItemCancelled, 0, 0
		}
		if it.Status != model.PSItemCancelled {
			total += it.Amount
			reserved += it.Reserved
		}
	}
	f := store.Fields{"amount": total, "reserved": reserved}
	if total == 0 {
		finish := int16(model.PSFinishPending)
		if o.Refunded >= o.PayAmount || (ps.Status == model.PSFailed && ps.APIShareNo != "") {
			finish = model.PSFinishNone
		}
		f["status"], f["finish_status"], f["finished_at"], f["err_msg"] = model.PSCancelled, finish, now, msg
		ps.Status = model.PSCancelled
	}
	if _, err := store.PSOrderUpdate(ctx, tx, ps.ShareNo, f); err != nil {
		return nil, err
	}
	s.d.Logger.WarnContext(ctx, "profitshare: 商户自建接收方的分账已取消", "share_no", ps.ShareNo, "merchant_id", ps.MerchantID, "reason", why)
	_, err = s.d.Ledger.Change(ctx, tx, ledger.ChangeInput{
		MerchantID: ps.MerchantID, Direction: model.DirIncome, Amount: release,
		BizType: model.BalProfitShareReturn, TradeNo: ps.TradeNo, Remark: "商户自建接收方不予分账，退回预扣 " + ps.ShareNo,
	})
	return all, err
}

// Cancel 取消待分账 / 失败待处理的分账单：不再分账，退回预扣的商户余额，并解冻上游的冻结资金。
func (s *Service) Cancel(ctx context.Context, shareNo, operator string) (*model.PSOrder, error) {
	now := s.now()
	err := db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
		ps, err := store.PSOrderGetForUpdate(ctx, tx, shareNo)
		if err != nil {
			return err
		}
		if ps.Status != model.PSPending && ps.Status != model.PSFailed {
			return model.Rejected("只有待分账或分账失败的分账单可以取消（当前：%s）", model.PSStatusName(ps.Status))
		}
		o, err := store.OrderGet(ctx, tx, ps.TradeNo)
		if err != nil {
			return err
		}
		items, err := store.PSOrderItems(ctx, tx, shareNo)
		if err != nil {
			return err
		}
		var release money.Amount
		for _, it := range items {
			if it.Status == model.PSItemCancelled && it.ErrMsg == "" {
				// 已因退款调低为 0：同样标明不再分账，退款失败时不恢复
				if _, err := store.PSOrderItemUpdate(ctx, tx, it.ID, store.Fields{"err_msg": cancelledByAdmin}); err != nil {
					return err
				}
			}
			if it.Status != model.PSItemPending && it.Status != model.PSItemFailed {
				continue
			}
			release += it.Reserved
			if _, err := store.PSOrderItemUpdate(ctx, tx, it.ID, store.Fields{
				"status": model.PSItemCancelled, "reserved": 0, "err_msg": cancelledByAdmin,
			}); err != nil {
				return err
			}
		}
		// 取消后不欠任何接收方：处理中的退款之后失败也不再恢复，之前挂账的欠付一并退回
		if err := s.forgiveOwedTx(ctx, tx, ps, items, func(*model.PSOrderItem) bool { return true }, "取消分账，退回分账欠付 "+shareNo); err != nil {
			return err
		}
		finish := int16(model.PSFinishPending)
		switch {
		case o.Refunded >= o.PayAmount:
			finish = model.PSFinishNone // 钱已全部退给买家，没有需要解冻的
		case ps.Status == model.PSFailed && ps.APIShareNo != "":
			// 上游受理过带完结标记的分账请求（只是接收方失败）：剩余资金已随该请求解冻
			finish = model.PSFinishNone
		}
		if _, err := store.PSOrderUpdate(ctx, tx, shareNo, store.Fields{
			"status": model.PSCancelled, "reserved": 0, "finish_status": finish, "finished_at": now,
			"operator": operator, "err_msg": cancelledByAdmin,
		}); err != nil {
			return err
		}
		_, err = s.d.Ledger.Change(ctx, tx, ledger.ChangeInput{
			MerchantID: ps.MerchantID, Direction: model.DirIncome, Amount: release,
			BizType: model.BalProfitShareReturn, TradeNo: ps.TradeNo, Remark: "取消分账退回 " + shareNo,
		})
		return err
	})
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, model.NotFound("分账单不存在")
		}
		return nil, err
	}
	// 立即尝试解冻；失败了由任务重试
	if ps, err := s.Finish(ctx, shareNo, false); err == nil {
		return ps, nil
	}
	return store.PSOrderGet(ctx, s.d.Pool, shareNo)
}

// Finish 解冻分账单对应订单在上游的剩余冻结资金（完结分账）。只处理待解冻的；manual 为 true 时也重试解冻失败的。
// 上游明确拒绝时置「解冻失败」（需人工处理）；结果未知时保持待解冻，由任务重试（完结请求以 FinishNo 幂等）。
func (s *Service) Finish(ctx context.Context, shareNo string, manual bool) (*model.PSOrder, error) {
	ps, err := store.PSOrderGet(ctx, s.d.Pool, shareNo)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, model.NotFound("分账单不存在")
		}
		return nil, err
	}
	if ps.FinishStatus != model.PSFinishPending && !(manual && ps.FinishStatus == model.PSFinishFailed) {
		if manual {
			return nil, model.Rejected("该分账单没有需要解冻的资金（%s）", model.PSFinishStatusName(ps.FinishStatus))
		}
		return ps, nil
	}
	up, err := s.upstreamOf(ctx, ps.TradeNo)
	if err != nil {
		return nil, err
	}
	uctx, cancel := detach(ctx)
	defer cancel()
	uerr := up.sharer.ProfitShareFinish(uctx, up.ch, channelOrder(up.order), ps.FinishNo())
	f := store.Fields{"finish_attempts": ps.FinishAttempts + 1, "checked_at": s.now()}
	switch {
	case uerr == nil:
		f["finish_status"] = model.PSFinishDone
	case isDefinite(uerr):
		f["finish_status"] = model.PSFinishFailed
		f["err_msg"] = truncate("解冻失败："+errText(uerr), 200)
	default:
		s.d.Logger.WarnContext(ctx, "profitshare: 解冻结果未知，稍后重试", "share_no", shareNo, "err", uerr)
		f["err_msg"] = truncate("解冻结果未知，稍后重试", 200)
	}
	if _, err := store.PSOrderUpdate(uctx, s.d.Pool, shareNo, f); err != nil {
		return nil, err
	}
	out, err := store.PSOrderGet(uctx, s.d.Pool, shareNo)
	if err != nil {
		return nil, err
	}
	if uerr != nil && manual {
		if out.FinishStatus == model.PSFinishFailed {
			return out, model.ErrUpstream.WithMsg("%s", out.ErrMsg)
		}
		return out, model.ErrPSProcessing.WithMsg("上游无响应，稍后会自动重试解冻")
	}
	return out, nil
}
