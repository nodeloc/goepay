package trade

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/cache"
	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/ledger"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
)

const (
	outRefundNoConstraint = "refunds_merchant_out_uq"
	maxOutRefundNoLen     = 64
	upstreamRefundTimeout = 40 * time.Second

	// 同一订单退款的串行锁：覆盖「前置校验 → 前置钩子（可能调用上游分账回退）→ 事务 A」，不含上游退款调用。
	refundLockTTL  = 3 * time.Minute
	refundLockWait = 30 * time.Second
)

// errRefundDuplicate 让事务 A 回滚：(merchant_id, out_refund_no) 已存在，改为返回已有退款单。
var errRefundDuplicate = errors.New("trade: duplicate out_refund_no")

// Refund 发起退款。以 (merchant_id, out_refund_no) 幂等：重复请求返回已有退款单。
//
// 步骤（docs/architecture.md 4.4）：
//
//	事务 A：锁订单 → 校验 → 扣商户余额 → 插入 refunds(处理中) → 累加 orders.refunded
//	调上游 Refunder.Refund（不随请求取消而中断）
//	事务 B：成功 → 置成功、写统计；明确失败 → 补偿（退回余额、回滚 refunded、置失败）；
//	        超时 / 结果未知 → 保持处理中，由 refund_query 任务调用 RefundSync 收敛。
//
// 返回值：
//   - (退款单, nil)：退款成功，或仍在处理中（看 Status）；
//   - (退款单, *BizError)：上游明确拒绝，已补偿，退款单状态为失败；
//   - (nil, error)：未生成退款单（校验不通过等）。
//
// 扣减商户余额的规则（兼容易支付）：
//   - 冻结中的订单、商户直清通道的订单：不扣余额；
//   - 「全额退款扣款方式」= 扣买家实付金额：每笔扣退款金额；
//   - 「全额退款扣款方式」= 扣商户实收金额：每笔扣退款金额，但同一订单累计不超过商户实收金额
//     （因此全额退款恰好扣回商户实收，手续费部分由平台承担）。
//
// 商户直清通道的订单全额退款后，按上述配置为「扣商户实收金额」时退回下单时收取的服务费。
func (s *Service) Refund(ctx context.Context, in RefundInput) (*model.Refund, error) {
	in.OutRefundNo = strings.TrimSpace(in.OutRefundNo)
	if in.Amount < 0 {
		return nil, model.BadRequest("金额输入错误")
	}
	if len(in.OutRefundNo) > maxOutRefundNoLen {
		return nil, model.BadRequest("商户退款单号(out_refund_no)过长")
	}
	o, err := s.FindOrder(ctx, in.MerchantID, in.TradeNo, in.OutTradeNo)
	if err != nil {
		return nil, err
	}

	// 幂等的快速路径（最终由唯一约束兜底）
	if in.OutRefundNo != "" {
		ex, err := store.RefundGetByOutRefundNo(ctx, s.d.Pool, o.MerchantID, in.OutRefundNo)
		switch {
		case err == nil:
			return s.existingRefund(ex, o.TradeNo, in.Amount)
		case !errors.Is(err, store.ErrNotFound):
			return nil, err
		}
	}

	if err := refundableStatus(o); err != nil {
		return nil, err
	}
	if o.APITradeNo == "" {
		return nil, model.Rejected("接口订单号不存在，无法退款")
	}
	_, plugin, ch, err := s.channelFor(ctx, o)
	if err != nil {
		return nil, err
	}
	refunder, ok := plugin.(channel.Refunder)
	if !ok {
		return nil, model.Rejected("当前支付通道不支持API退款")
	}
	feeType := int64(0)
	if s.d.Conf != nil {
		feeType = s.d.Conf.GetInt(ctx, sysconf.KeyRefundFeeType)
	}
	allowNegative := in.Source == model.RefundSourceAdmin || in.Source == model.RefundSourceSystem

	// 有前置钩子时，同一订单的退款串行执行（多进程共用 Redis 锁）：前置钩子做过的动作（如分账回退）
	// 与随后事务 A 的结果一一对应，不会被同一订单的并发退款打乱。
	if s.hasRefundBefore() && s.d.Cache != nil {
		l, err := s.d.Cache.LockWait(ctx, "trade:refund:"+o.TradeNo, refundLockTTL, refundLockWait)
		if err != nil {
			if errors.Is(err, cache.ErrLockNotAcquired) {
				return nil, model.Conflict("该订单有退款正在处理，请稍后再试")
			}
			return nil, err
		}
		defer func() {
			uctx, cancel := detach(ctx, 2*time.Second)
			defer cancel()
			_ = l.Unlock(uctx)
		}()
		// 排队期间同一退款单号的请求可能已经完成：再走一次幂等路径，避免重复触发前置钩子。
		if in.OutRefundNo != "" {
			ex, err := store.RefundGetByOutRefundNo(ctx, s.d.Pool, o.MerchantID, in.OutRefundNo)
			switch {
			case err == nil:
				return s.existingRefund(ex, o.TradeNo, in.Amount)
			case !errors.Is(err, store.ErrNotFound):
				return nil, err
			}
		}
	}
	// 用最新的订单数据做前置校验（与事务 A 内的校验一致）：不通过直接返回，不触发任何前置钩子。
	if o, err = store.OrderGet(ctx, s.d.Pool, o.TradeNo); err != nil {
		return nil, err
	}
	if err := s.precheckRefund(ctx, o, in.Amount, feeType, allowNegative); err != nil {
		return nil, err
	}

	// 扩展的退款前置步骤（如先回退已分账的资金）；不通过则不发起退款
	undo, err := s.runRefundBefore(ctx, o, in.Amount)
	if err != nil {
		return nil, err
	}
	// 前置钩子成功而事务 A 没有生成退款单（并发导致）时，撤销钩子做过的动作。
	compensate := func(cause error) {
		if undo == nil {
			return
		}
		s.d.Logger.WarnContext(ctx, "trade: 退款前置钩子已执行但退款未生成，执行补偿", "trade_no", o.TradeNo, "err", cause)
		uctx, cancel := detach(ctx, upstreamRefundTimeout)
		defer cancel()
		undo(uctx)
	}

	// ---- 事务 A
	var rf *model.Refund
	for attempt := 0; ; attempt++ {
		refundNo := s.d.IDGen.RefundNo(ctx)
		outRefundNo := in.OutRefundNo
		if outRefundNo == "" {
			outRefundNo = refundNo
		}
		err = db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
			lo, err := store.OrderGetForUpdate(ctx, tx, o.TradeNo)
			if err != nil {
				return err
			}
			if err := refundableStatus(lo); err != nil {
				return err
			}
			remain := lo.Refundable()
			if remain <= 0 {
				return model.Rejected("该订单已全额退款")
			}
			amount := in.Amount
			if amount == 0 {
				amount = remain
			}
			if amount > remain {
				return model.Rejected("退款金额超过订单可退金额（剩余可退 %s 元）", remain)
			}
			// 扩展的事务内准备（如调低尚未发起的分账、退回多预扣的余额），与扣款同成同败
			if err := s.runRefundPrepareTx(ctx, tx, lo, amount); err != nil {
				return err
			}

			deduct, err := s.refundDeduct(ctx, tx, lo, amount, feeType)
			if err != nil {
				return err
			}
			r := &model.Refund{
				RefundNo: refundNo, OutRefundNo: outRefundNo, TradeNo: lo.TradeNo, MerchantID: lo.MerchantID,
				Amount: amount, DeductAmount: deduct, Status: model.RefundProcessing,
				Source: in.Source, Operator: in.Operator, CreatedAt: s.now(),
			}
			if err := store.RefundInsert(ctx, tx, r); err != nil {
				if db.IsUniqueViolation(err) && db.ConstraintName(err) == outRefundNoConstraint {
					return errRefundDuplicate
				}
				return err
			}
			if _, err := s.d.Ledger.Change(ctx, tx, ledger.ChangeInput{
				MerchantID: lo.MerchantID, Direction: model.DirExpense, Amount: deduct,
				BizType: model.BalRefund, TradeNo: lo.TradeNo, Remark: "订单退款 " + refundNo, AllowNegative: allowNegative,
				BizNo: refundNo, Lines: refundLines(lo, amount, deduct),
			}); err != nil {
				if errors.Is(err, model.ErrInsufficientBalance) {
					return model.ErrInsufficientBalance.WithMsg("商户余额不足，请先充值")
				}
				return err
			}
			newStatus := int16(model.OrderRefunded)
			if lo.Status == model.OrderFrozen {
				newStatus = model.OrderFrozen
			}
			hit, err := store.OrderAddRefunded(ctx, tx, lo.TradeNo, amount, newStatus)
			if err != nil {
				return err
			}
			if !hit {
				return model.Rejected("退款金额超过订单可退金额")
			}
			rf, o = r, lo
			return nil
		})
		if err == nil {
			break
		}
		if errors.Is(err, errRefundDuplicate) {
			compensate(err)
			ex, gerr := store.RefundGetByOutRefundNo(ctx, s.d.Pool, o.MerchantID, in.OutRefundNo)
			if gerr != nil {
				return nil, gerr
			}
			return s.existingRefund(ex, o.TradeNo, in.Amount)
		}
		if db.IsUniqueViolation(err) && attempt < 2 { // 平台退款单号撞号：重新取号
			continue
		}
		compensate(err)
		return nil, err
	}

	// ---- 上游
	uctx, cancel := detach(ctx, upstreamRefundTimeout)
	defer cancel()
	res, uerr := refunder.Refund(uctx, &channel.RefundRequest{
		Channel: ch, Order: channelOrder(o), RefundNo: rf.RefundNo, Amount: rf.Amount, Reason: in.Reason,
		ForeignAmount: s.refundForeign(uctx, o, rf.RefundNo, rf.Amount),
	})
	return s.settleRefund(uctx, rf.RefundNo, res, uerr, false)
}

// precheckRefund 在触发任何前置钩子之前，用订单的当前数据做一遍与事务 A 相同的校验：
// 订单状态、可退金额、商户余额（计入钩子会退回的金额）。全部通过才允许执行前置钩子。
func (s *Service) precheckRefund(ctx context.Context, o *model.Order, amount money.Amount, feeType int64, allowNegative bool) error {
	if err := refundableStatus(o); err != nil {
		return err
	}
	remain := o.Refundable()
	if remain <= 0 {
		return model.Rejected("该订单已全额退款")
	}
	if amount == 0 {
		amount = remain
	}
	if amount > remain {
		return model.Rejected("退款金额超过订单可退金额（剩余可退 %s 元）", remain)
	}
	if allowNegative {
		return nil
	}
	deduct, err := s.refundDeduct(ctx, s.d.Pool, o, amount, feeType)
	if err != nil || deduct <= 0 {
		return err
	}
	credit, err := s.runRefundCredit(ctx, o, amount)
	if err != nil {
		return err
	}
	bal, err := s.d.Ledger.Balance(ctx, o.MerchantID)
	if err != nil {
		return err
	}
	if bal+credit < deduct {
		return model.ErrInsufficientBalance.WithMsg("商户余额不足，请先充值")
	}
	return nil
}

func refundableStatus(o *model.Order) error {
	switch o.Status {
	case model.OrderPaid, model.OrderRefunded, model.OrderFrozen:
		return nil
	}
	return model.Rejected("只支持退款已支付状态的订单")
}

// existingRefund 处理商户退款单号已存在的情况：订单与金额都一致才视为同一笔请求的重试（返回已有退款），
// 否则是商户把同一个幂等键用在了不同的请求上，明确拒绝，避免对方把旧退款的结果当成新请求的结果。
// amount 为 0 表示本次请求是「退剩余全部」，不比较金额。
func (s *Service) existingRefund(ex *model.Refund, tradeNo string, amount money.Amount) (*model.Refund, error) {
	if ex.TradeNo != tradeNo {
		return nil, model.Conflict("商户退款单号已被其它订单使用")
	}
	if amount > 0 && ex.Amount != amount {
		return nil, model.Conflict("商户退款单号已存在，但退款金额与本次请求不一致")
	}
	return ex, nil
}

// refundDeduct 计算本次退款要从商户余额扣减的金额（规则见 Refund 的注释）。在事务 A 内、已锁定订单行时调用；
// 前置校验也用它（不加锁，只用于提前拒绝）。
func (s *Service) refundDeduct(ctx context.Context, q db.Querier, o *model.Order, amount money.Amount, feeType int64) (money.Amount, error) {
	if o.Status == model.OrderFrozen || o.ChannelMode == model.ChannelModeDirect {
		return 0, nil
	}
	if feeType == 1 {
		return amount, nil
	}
	prev, err := store.RefundsByTradeNo(ctx, q, o.TradeNo)
	if err != nil {
		return 0, err
	}
	var deducted money.Amount
	for i := range prev {
		if prev[i].Status != model.RefundFailed {
			deducted += prev[i].DeductAmount
		}
	}
	left := o.MerchantAmount - deducted
	if left < 0 {
		left = 0
	}
	return min(amount, left), nil
}

// settleRefund 根据上游结果收敛退款单。fromQuery 为 true 表示结果来自查询接口：
// 此时 *channel.Error 只说明「查询没发出去」，不能据此判定退款失败。
func (s *Service) settleRefund(ctx context.Context, refundNo string, res *channel.RefundResult, uerr error, fromQuery bool) (*model.Refund, error) {
	var ce *channel.Error
	switch {
	case uerr == nil && res != nil && res.Status == channel.StatusSuccess:
		if err := s.refundSucceed(ctx, refundNo, res.APIRefundNo); err != nil {
			return nil, err
		}
		return store.RefundGet(ctx, s.d.Pool, refundNo)

	case uerr == nil && res != nil && res.Status == channel.StatusFailed:
		return s.refundFailed(ctx, refundNo, res.Msg)

	case uerr == nil && res != nil: // 处理中
		if res.APIRefundNo != "" {
			if _, err := store.RefundSetAPIRefundNo(ctx, s.d.Pool, refundNo, res.APIRefundNo); err != nil {
				s.d.Logger.Warn("trade: 记录上游退款单号失败", "refund_no", refundNo, "err", err)
			}
		}
		return store.RefundGet(ctx, s.d.Pool, refundNo)

	case !fromQuery && errors.As(uerr, &ce):
		// 请求没有发到上游（参数或配置问题）：可以确定没有退款
		msg := ce.Msg
		if ce.Code != "" {
			msg = "[" + ce.Code + "]" + msg
		}
		return s.refundFailed(ctx, refundNo, msg)

	default:
		// 超时、5xx、验签失败、空结果……结果未知：保持处理中，交给 refund_query 任务
		s.d.Logger.WarnContext(ctx, "trade: 退款结果未知，保持处理中", "refund_no", refundNo, "from_query", fromQuery, "err", uerr)
		return store.RefundGet(ctx, s.d.Pool, refundNo)
	}
}

// refundSucceed 是事务 B 的成功分支。幂等：退款单已不在处理中时什么都不做。
func (s *Service) refundSucceed(ctx context.Context, refundNo, apiRefundNo string) error {
	now := s.now()
	return db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
		rf, err := store.RefundGet(ctx, tx, refundNo)
		if err != nil {
			return err
		}
		// 加锁顺序与事务 A 一致：订单 → 退款单 →（钩子：分账单 → 商户）→ 商户。
		// 分账的退款钩子用 OnRefundTxFirst 注册、排在会锁商户行的钩子之前，见 OnRefundTxFirst。
		o, err := store.OrderGetForUpdate(ctx, tx, rf.TradeNo)
		if err != nil {
			return err
		}
		hit, err := store.RefundMarkSuccess(ctx, tx, refundNo, apiRefundNo, now)
		if err != nil || !hit {
			return err
		}
		if err := store.StatsAddRefundOrder(ctx, tx, model.DateOf(now), o, rf.Amount); err != nil {
			return err
		}
		if err := s.runRefundTx(ctx, tx, o, rf); err != nil {
			return err
		}
		if o.Refunded < o.PayAmount {
			return nil
		}
		// 订单已全额退款。还有处理中的退款时先不收尾（它们可能失败并回滚 refunded）
		pending, err := store.RefundProcessingCount(ctx, tx, o.TradeNo)
		if err != nil || pending > 0 {
			return err
		}
		if o.Status == model.OrderFrozen {
			// 冻结时已扣回商户金额；钱全部退给买家后订单终结，不再允许解冻退回
			if _, err := store.OrderSetStatus(ctx, tx, o.TradeNo, model.OrderFrozen, model.OrderRefunded); err != nil {
				return err
			}
		}
		if o.ChannelMode == model.ChannelModeDirect && s.d.Conf != nil && s.d.Conf.GetInt(ctx, sysconf.KeyRefundFeeType) == 0 {
			// 直清订单全额退款：退回下单时收取的服务费。进入「全额退款且无处理中退款」是一次性的终态，不会重复退回
			charged, err := store.BalanceRecordSumByTrade(ctx, tx, o.TradeNo, model.BalOrderFee)
			if err != nil {
				return err
			}
			if _, err := s.d.Ledger.Change(ctx, tx, ledger.ChangeInput{
				MerchantID: o.MerchantID, Direction: model.DirIncome, Amount: charged,
				BizType: model.BalRefundFeeReturn, TradeNo: o.TradeNo, Remark: "订单全额退款，退回服务费",
				Lines: []ledger.Line{ledger.Dr(model.AcctIncOrderFee, charged)},
			}); err != nil {
				return err
			}
		}
		return nil
	})
}

// refundFailed 是事务 B 的失败分支（补偿）：置失败、回滚 orders.refunded、退回已扣的余额。
// 返回失败的退款单与可展示的错误。幂等：退款单已不在处理中时不重复补偿。
func (s *Service) refundFailed(ctx context.Context, refundNo, reason string) (*model.Refund, error) {
	if reason == "" {
		reason = "上游通道拒绝了退款请求"
	}
	now := s.now()
	err := db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
		rf, err := store.RefundGet(ctx, tx, refundNo)
		if err != nil {
			return err
		}
		o, err := store.OrderGetForUpdate(ctx, tx, rf.TradeNo)
		if err != nil {
			return err
		}
		hit, err := store.RefundMarkFailed(ctx, tx, refundNo, reason, now)
		if err != nil || !hit {
			return err
		}
		newStatus := o.Status
		if o.Status == model.OrderRefunded && o.Refunded-rf.Amount <= 0 {
			newStatus = model.OrderPaid
		}
		ok, err := store.OrderSubRefunded(ctx, tx, o.TradeNo, rf.Amount, newStatus)
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("trade: 回滚订单已退款金额失败（refunded 小于退款金额）")
		}
		// 补偿分录与生成退款单时相反（冻结款按退款前后的差额计算，见 refund_ledger.go）；冲销对象为原退款凭证
		var reversal int64
		if orig, err := store.JournalEntryFirstByBiz(ctx, tx, model.BalRefund, refundNo); err == nil {
			reversal = orig.ID
		} else if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		remark := "退款失败退回 " + refundNo
		_, err = s.d.Ledger.ChangeMany(ctx, tx, ledger.ChangeSet{
			BizType: model.BalRefundFeeReturn, BizNo: refundNo, MerchantID: rf.MerchantID, Memo: remark, ReversalOf: reversal,
			Changes: []ledger.ChangeInput{{
				MerchantID: rf.MerchantID, Direction: model.DirIncome, Amount: rf.DeductAmount,
				BizType: model.BalRefundFeeReturn, TradeNo: o.TradeNo, Remark: remark,
			}},
			Lines: refundFailLines(o, rf),
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	rf, err := store.RefundGet(ctx, s.d.Pool, refundNo)
	if err != nil {
		return nil, err
	}
	if rf.Status == model.RefundFailed {
		return rf, model.ErrUpstream.WithMsg("退款失败：%s", rf.ErrMsg)
	}
	return rf, nil
}

// RefundSync 向上游查询一笔处理中的退款并收敛其状态（refund_query 任务与后台「同步」按钮用）。
// 通道支持退款查询时用 RefundQuerier；否则用相同的退款单号重新发起退款（Refunder 以退款单号幂等）。
// 已有终态的退款单原样返回。上游仍无结论时退款单保持处理中，返回 (退款单, nil)。
func (s *Service) RefundSync(ctx context.Context, refundNo string) (*model.Refund, error) {
	rf, err := store.RefundGet(ctx, s.d.Pool, refundNo)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, model.NotFound("退款单不存在")
		}
		return nil, err
	}
	if rf.Status != model.RefundProcessing {
		return rf, nil
	}
	o, err := store.OrderGet(ctx, s.d.Pool, rf.TradeNo)
	if err != nil {
		return nil, err
	}
	_, plugin, ch, err := s.channelFor(ctx, o)
	if err != nil {
		return rf, err
	}
	req := &channel.RefundRequest{Channel: ch, Order: channelOrder(o), RefundNo: rf.RefundNo, Amount: rf.Amount,
		ForeignAmount: s.refundForeign(ctx, o, rf.RefundNo, rf.Amount)}
	uctx, cancel := detach(ctx, upstreamRefundTimeout)
	defer cancel()
	var (
		res  *channel.RefundResult
		uerr error
	)
	if q, ok := plugin.(channel.RefundQuerier); ok {
		res, uerr = q.RefundQuery(uctx, req)
	} else if r, ok := plugin.(channel.Refunder); ok {
		res, uerr = r.Refund(uctx, req)
	} else {
		return rf, model.Rejected("当前支付通道不支持退款查询")
	}
	out, err := s.settleRefund(uctx, refundNo, res, uerr, true)
	if out != nil && out.Status == model.RefundFailed {
		// 同步操作本身成功了（状态已收敛为失败），不把「退款失败」当作本次调用的错误
		return out, nil
	}
	return out, err
}
