package trade

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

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

	// refundNotFoundGrace 是「上游查不到这笔退款」的保护期：退款创建不足这么久时，查不到只算处理中
	// （上游可能还没落库，例如支付宝发起后约 10 秒内查不到），过了保护期才按失败补偿。
	refundNotFoundGrace = 5 * time.Minute
)

// errRefundDuplicate 让事务 A 回滚：(merchant_id, out_refund_no) 已存在，改为返回已有退款单。
var errRefundDuplicate = errors.New("trade: duplicate out_refund_no")

// Refund 发起退款。以 (merchant_id, out_refund_no) 幂等：重复请求返回已有退款单。
//
// 步骤（docs/architecture.md 4.4）：
//
//	事务 A：锁订单 → 校验 → 扣商户余额 → 插入 refunds(处理中) → 累加 orders.refunded
//	调上游 Refunder.Refund（不随请求取消而中断）
//	事务 B：成功 → 置成功、写统计；明确失败 → 补偿（退回余额、回滚 refunded、恢复分账联动、置失败）；
//	        资金已扣出但没退到买家（上游「异常」）→ 异常待人工（不补偿，告警，由管理员处理）；
//	        超时 / 结果未知 → 保持处理中，由 refund_query 任务调用 RefundSync 收敛。
//
// 返回值：
//   - (退款单, nil)：退款成功，或仍在处理中（看 Status）；
//   - (退款单, *BizError)：上游明确拒绝，已补偿，退款单状态为失败；
//   - (nil, error)：未生成退款单（校验不通过等）。
//
// 扣减商户余额的规则（兼容易支付）：
//   - 冻结中的订单、商户直清通道的订单：不扣余额；冻结中的订单只有平台（管理后台 / 系统）可以退款，
//     商户接口与商户中心发起的一律拒绝（见 refundableStatus）；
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

	if err := refundableStatus(o, in.Source); err != nil {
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
	if err := s.checkUpstreamTradeUnique(ctx, o, plugin, ch); err != nil {
		return nil, err
	}
	feeType := int64(0)
	if s.d.Conf != nil {
		feeType = s.d.Conf.GetInt(ctx, sysconf.KeyRefundFeeType)
	}
	allowNegative := in.Source == model.RefundSourceAdmin || in.Source == model.RefundSourceSystem

	// 有前置钩子时，同一订单的退款串行执行（多进程共用 PostgreSQL 租约锁，见 lockRefund）：前置钩子做过的动作
	// （如分账回退）与随后事务 A 的结果一一对应，不会被同一订单的并发退款打乱。
	if s.hasRefundBefore() {
		unlock, err := s.lockRefund(ctx, o.TradeNo)
		if err != nil {
			return nil, err
		}
		defer unlock()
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
	if err := s.precheckRefund(ctx, o, in.Amount, feeType, in.Source, allowNegative); err != nil {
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
			if err := refundableStatus(lo, in.Source); err != nil {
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
			if err := s.runRefundPrepareTx(ctx, tx, lo, amount, refundNo); err != nil {
				return err
			}

			deduct, err := s.refundDeduct(ctx, tx, lo, amount, feeType)
			if err != nil {
				return err
			}
			r := &model.Refund{
				RefundNo: refundNo, OutRefundNo: outRefundNo, TradeNo: lo.TradeNo, MerchantID: lo.MerchantID,
				Amount: amount, DeductAmount: deduct, Status: model.RefundProcessing,
				Source: in.Source, Operator: in.Operator, Reason: refundReason(in.Reason), CreatedAt: s.now(),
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
		Channel: ch, Order: channelOrder(o), RefundNo: rf.RefundNo, Amount: rf.Amount, Reason: rf.Reason,
		ForeignAmount: s.refundForeign(uctx, o, rf.RefundNo, rf.Amount),
	})
	return s.settleRefund(uctx, rf.RefundNo, res, uerr, false)
}

// precheckRefund 在触发任何前置钩子之前，用订单的当前数据做一遍与事务 A 相同的校验：
// 订单状态、可退金额、商户余额（计入钩子会退回的金额）。全部通过才允许执行前置钩子。
func (s *Service) precheckRefund(ctx context.Context, o *model.Order, amount money.Amount, feeType int64, source int16, allowNegative bool) error {
	if err := refundableStatus(o, source); err != nil {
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

// refundableStatus 判断订单当前状态下 source 来源的退款能否发起。
//
// 冻结中的订单只有平台（管理后台、系统）可以退款：冻结时已把商户实收从余额扣回（可以扣成负数，见 Freeze），
// 冻结期间的退款因此不再扣商户余额、也不检查余额（见 refundDeduct / precheckRefund）。如果商户自己能对
// 冻结订单发起退款，就等于让平台垫付这笔钱——平台冻结订单本来就是为了先把钱控制住。
// 易支付在这里没有限制（冻结订单同样可以通过接口退款且不扣余额），这是有意的收紧，见 docs/api-compat.md。
func refundableStatus(o *model.Order, source int16) error {
	switch o.Status {
	case model.OrderPaid, model.OrderRefunded:
		return nil
	case model.OrderFrozen:
		if source == model.RefundSourceAdmin || source == model.RefundSourceSystem {
			return nil
		}
		return model.Rejected("订单已被平台冻结，暂不能退款，请联系平台处理")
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
	var (
		deducted money.Amount
		zero     bool
	)
	for i := range prev {
		if prev[i].Status != model.RefundFailed {
			deducted += prev[i].DeductAmount
			zero = zero || prev[i].DeductAmount == 0
		}
	}
	if zero {
		// 冻结期间的退款不扣余额（DeductAmount 为 0），解冻时少退回了这部分（见 Unfreeze）——商户实际已经承担，
		// 也要计入「已扣」，否则解冻后再退款会按全额商户实收再扣一遍。冻结只能发生在没有退款时，
		// 冻结 / 解冻流水的差额恰好就是解冻时为冻结期间的退款扣下的金额（从未冻结过则为 0）。
		frozen, err := store.BalanceRecordSumByTrade(ctx, q, o.TradeNo, model.BalOrderFreeze)
		if err != nil {
			return 0, err
		}
		unfrozen, err := store.BalanceRecordSumByTrade(ctx, q, o.TradeNo, model.BalOrderUnfreeze)
		if err != nil {
			return 0, err
		}
		deducted += max(frozen-unfrozen, 0)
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
		if err := s.refundSucceed(ctx, refundNo, res.APIRefundNo, model.RefundProcessing); err != nil {
			return nil, err
		}
		return store.RefundGet(ctx, s.d.Pool, refundNo)

	case uerr == nil && res != nil && res.Status == channel.StatusFailed:
		return s.refundFailed(ctx, refundNo, res.Msg, model.RefundProcessing)

	case uerr == nil && res != nil && res.Status == channel.StatusAbnormal:
		// 资金已从商户号扣出但没退到买家：不能补偿（补偿 = 平台替商户承担一笔已经扣出的钱），转人工
		return s.refundAbnormal(ctx, refundNo, res.APIRefundNo, chutilFirst(res.Msg, "上游退款异常：资金已扣出但未退到买家"))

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
		return s.refundFailed(ctx, refundNo, msg, model.RefundProcessing)

	default:
		// 超时、5xx、验签失败、空结果……结果未知：保持处理中，交给 refund_query 任务
		s.d.Logger.WarnContext(ctx, "trade: 退款结果未知，保持处理中", "refund_no", refundNo, "from_query", fromQuery, "err", uerr)
		return store.RefundGet(ctx, s.d.Pool, refundNo)
	}
}

func chutilFirst(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

// refundSucceed 是事务 B 的成功分支。from 为退款单当前应处的状态（处理中，或人工处理时的异常待人工）。
// 幂等：退款单已不在 from 状态时什么都不做。
func (s *Service) refundSucceed(ctx context.Context, refundNo, apiRefundNo string, from int16) error {
	rf, err := store.RefundGet(ctx, s.d.Pool, refundNo)
	if err != nil {
		return err
	}
	// 与入账一样先按商户在进程内排队（见 keylock.go）。排不上队时照常进行：这只是削峰，不能让退款停在处理中
	if unlock, lerr := s.payLock.lock(ctx, rf.MerchantID); lerr == nil {
		defer unlock()
	}
	now := s.now()
	return s.inTxRetry(ctx, func(tx pgx.Tx) error {
		// 加锁顺序与入账（MarkPaid）、事务 A 一致：订单 → 退款单 →（钩子：分账单 → 商户）→ 商户 → 统计行。
		// 统计行按（日、商户、通道）汇总、同一商户的单据共用，必须最后写：先写统计再等商户行，
		// 会与已锁商户行、正要写同一统计行的入账互相等待（死锁）。
		// 分账的退款钩子用 OnRefundTxFirst 注册、排在会锁商户行的钩子之前，见 OnRefundTxFirst。
		o, err := store.OrderGetForUpdate(ctx, tx, rf.TradeNo)
		if err != nil {
			return err
		}
		hit, err := store.RefundMarkSuccess(ctx, tx, refundNo, apiRefundNo, from, now)
		if err != nil || !hit {
			return err
		}
		if err := s.runRefundTx(ctx, tx, o, rf); err != nil {
			return err
		}
		if err := s.finishFullRefund(ctx, tx, o); err != nil {
			return err
		}
		return store.StatsAddRefundOrder(ctx, tx, model.DateOf(now), o, rf.Amount)
	})
}

// finishFullRefund 在退款成功事务内处理「订单已全额退款」的收尾：冻结订单终结、直清订单退回服务费。未退完时什么都不做。
func (s *Service) finishFullRefund(ctx context.Context, tx pgx.Tx, o *model.Order) error {
	if o.Refunded < o.PayAmount {
		return nil
	}
	// 订单已全额退款。还有未出结果的退款（处理中 / 异常待人工）时先不收尾（它们可能失败并回滚 refunded）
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
}

// inTxRetry 执行事务；遇到死锁 / 序列化失败时重试（最多 3 次）。用于退款的确认与补偿：上游结果已定，不能因为一次锁冲突就丢下。
func (s *Service) inTxRetry(ctx context.Context, fn func(pgx.Tx) error) error {
	for attempt := 1; ; attempt++ {
		err := db.InTx(ctx, s.d.Pool, fn)
		if err == nil || attempt >= 3 || !db.IsRetryable(err) {
			return err
		}
		s.d.Logger.WarnContext(ctx, "trade: 退款事务锁冲突，重试", "attempt", attempt, "err", err)
	}
}

// refundFailed 是事务 B 的失败分支（补偿）：置失败、回滚 orders.refunded、撤销扩展钩子为这笔退款做过的动作
// （如恢复被调低的分账）、退回已扣的余额。from 为退款单当前应处的状态（处理中，或人工确认失败时的异常待人工）。
// 返回失败的退款单与可展示的错误。幂等：退款单已不在 from 状态时不重复补偿。
func (s *Service) refundFailed(ctx context.Context, refundNo, reason string, from int16) (*model.Refund, error) {
	if reason == "" {
		reason = "上游通道拒绝了退款请求"
	}
	now := s.now()
	err := s.inTxRetry(ctx, func(tx pgx.Tx) error {
		rf, err := store.RefundGet(ctx, tx, refundNo)
		if err != nil {
			return err
		}
		o, err := store.OrderGetForUpdate(ctx, tx, rf.TradeNo)
		if err != nil {
			return err
		}
		hit, err := store.RefundMarkFailed(ctx, tx, refundNo, reason, from, now)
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
		// 扩展钩子（分账）：加锁顺序 订单 → 分账单 → 商户，因此排在下面退回商户余额之前
		after := *o
		after.Refunded, after.Status = o.Refunded-rf.Amount, newStatus
		if err := s.runRefundFailTx(ctx, tx, &after, rf); err != nil {
			return err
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

// refundAbnormal 把处理中的退款置为「异常待人工」：不补偿、保留扣款与已退金额，不再自动查询，
// 记风控事件（后台风控记录）并计入待处理事项，由管理员到上游核实后用 RefundResolve 处理。
// 幂等：退款单已不在处理中时不重复告警。
func (s *Service) refundAbnormal(ctx context.Context, refundNo, apiRefundNo, reason string) (*model.Refund, error) {
	hit, err := store.RefundMarkAbnormal(ctx, s.d.Pool, refundNo, apiRefundNo, reason)
	if err != nil {
		return nil, err
	}
	rf, err := store.RefundGet(ctx, s.d.Pool, refundNo)
	if err != nil {
		return nil, err
	}
	if hit {
		msg := "退款单 " + rf.RefundNo + "（订单 " + rf.TradeNo + "，金额 " + rf.Amount.String() + " 元）需要人工处理：" + reason +
			"。请到上游核实后在管理后台「退款记录」中标记成功或确认失败"
		s.d.Logger.ErrorContext(ctx, "trade: 退款转为异常待人工", "refund_no", rf.RefundNo, "trade_no", rf.TradeNo, "reason", reason)
		if s.d.Risk != nil {
			s.d.Risk.Record(context.WithoutCancel(ctx), rf.MerchantID, model.RiskRefundManual, msg, "")
		}
	}
	return rf, nil
}

// RefundSync 向上游查询一笔处理中的退款并收敛其状态（refund_query 任务与后台「同步」按钮用）。
// 已有结果的退款单（含异常待人工）原样返回。上游仍无结论时退款单保持处理中，返回 (退款单, nil)。
//
//   - 通道支持退款查询（RefundQuerier）：按查询结果收敛。查询结果为「查不到」（RefundResult.NotFound）
//     且退款创建不足 refundNotFoundGrace 时只算处理中——上游可能还没落库，过早判失败会补偿一笔其实会成功的退款。
//   - 不支持查询、但声明 Refund 以 RefundNo 幂等（channel.RefundIdempotent）：用原单号重发以取得结果；
//     重发被拒绝不作为终态（首次请求可能已经退款成功，上游因「已退款」拒绝重复请求），转为异常待人工。
//   - 两者都不是（如易支付上游：协议没有退款单号，重发可能重复退款）：不重发，转为异常待人工并告警。
func (s *Service) RefundSync(ctx context.Context, refundNo string) (*model.Refund, error) {
	rf, _, err := s.refundSync(ctx, refundNo)
	return rf, err
}

// refundSync 是 RefundSync 的实现，另外返回上游查询本身的错误（超时、验签失败等，退款单保持处理中），
// 供 refund_query 任务统计失败、识别卡住的通道。
func (s *Service) refundSync(ctx context.Context, refundNo string) (rf *model.Refund, upstreamErr, err error) {
	rf, err = store.RefundGet(ctx, s.d.Pool, refundNo)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, nil, model.NotFound("退款单不存在")
		}
		return nil, nil, err
	}
	if rf.Status != model.RefundProcessing {
		return rf, nil, nil
	}
	o, err := store.OrderGet(ctx, s.d.Pool, rf.TradeNo)
	if err != nil {
		return nil, nil, err
	}
	_, plugin, ch, err := s.channelFor(ctx, o)
	if err != nil {
		return rf, nil, err
	}
	req := &channel.RefundRequest{Channel: ch, Order: channelOrder(o), RefundNo: rf.RefundNo, Amount: rf.Amount, Reason: rf.Reason,
		ForeignAmount: s.refundForeign(ctx, o, rf.RefundNo, rf.Amount)}
	uctx, cancel := detach(ctx, upstreamRefundTimeout)
	defer cancel()
	var (
		res  *channel.RefundResult
		uerr error
	)
	q, canQuery := plugin.(channel.RefundQuerier)
	r, canRefund := plugin.(channel.Refunder)
	switch {
	case canQuery:
		res, uerr = q.RefundQuery(uctx, req)
		if uerr == nil && res != nil && res.Status == channel.StatusFailed && res.NotFound && s.now().Sub(rf.CreatedAt) < refundNotFoundGrace {
			s.d.Logger.InfoContext(ctx, "trade: 上游暂时查不到刚发起的退款，按处理中处理", "refund_no", refundNo, "msg", res.Msg)
			res = &channel.RefundResult{Status: channel.StatusProcessing}
		}
	case canRefund && refundIdempotent(plugin):
		res, uerr = r.Refund(uctx, req)
		if uerr == nil && res != nil && res.Status == channel.StatusFailed {
			rf, err = s.refundAbnormal(uctx, refundNo, res.APIRefundNo,
				"用原退款单号重发被上游拒绝（"+chutilFirst(res.Msg, "未说明原因")+"），首次请求可能已经退款，请到上游核实")
			return rf, nil, err
		}
	case canRefund:
		rf, err = s.refundAbnormal(uctx, refundNo, "", "该通道不支持退款查询、也不能安全重发，退款结果未知，请到上游核实")
		return rf, nil, err
	default:
		return rf, nil, model.Rejected("当前支付通道不支持退款查询")
	}
	out, err := s.settleRefund(uctx, refundNo, res, uerr, true)
	if out != nil && out.Status == model.RefundFailed {
		// 同步操作本身成功了（状态已收敛为失败），不把「退款失败」当作本次调用的错误
		return out, nil, nil
	}
	return out, uerr, err
}

func refundIdempotent(p channel.Plugin) bool {
	ri, ok := p.(channel.RefundIdempotent)
	return ok && ri.RefundIdempotent()
}

// RefundResolve 由管理员人工处理一笔「异常待人工」的退款（到上游核实之后）：
//   - success 为 true：标记成功（买家已收到退款）——与上游确认成功的处理相同：写统计、执行退款成功钩子；
//   - success 为 false：确认失败并补偿——退回商户扣款、回滚已退金额、恢复分账联动。只有确认资金已回到
//     商户号（例如在上游商户平台关闭了退款）时才能这样处理，否则平台会替商户承担这笔已经退出去的钱。
//
// note 为处理说明（必填，写入失败原因）。退款单不是异常待人工时拒绝。
func (s *Service) RefundResolve(ctx context.Context, refundNo string, success bool, note string) (*model.Refund, error) {
	rf, err := store.RefundGet(ctx, s.d.Pool, refundNo)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, model.NotFound("退款单不存在")
		}
		return nil, err
	}
	if rf.Status != model.RefundAbnormal {
		return nil, model.Rejected("只有「异常待人工」的退款可以人工处理（当前：%s）", model.RefundStatusName(rf.Status))
	}
	want := int16(model.RefundSuccess)
	if success {
		if err := s.refundSucceed(ctx, refundNo, "", model.RefundAbnormal); err != nil {
			return nil, err
		}
	} else {
		want = model.RefundFailed
		if _, err := s.refundFailed(ctx, refundNo, "人工确认失败："+note, model.RefundAbnormal); err != nil {
			if _, ok := model.AsBizError(err); !ok {
				return nil, err
			}
		}
	}
	out, err := store.RefundGet(ctx, s.d.Pool, refundNo)
	if err != nil {
		return nil, err
	}
	if out.Status != want {
		return out, model.Conflict("退款单状态已变化，请刷新后重试")
	}
	return out, nil
}
