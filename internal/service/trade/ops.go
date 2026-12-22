package trade

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/ledger"
	"github.com/nodeloc/goepay/internal/store"
)

// Freeze 冻结已支付订单（扣回已入账的商户金额）。
//
// 规则（兼容易支付）：只有「已支付」状态可冻结；商户直清通道的订单不经平台余额，不能冻结；
// 扣回金额为商户应得金额，余额不足时扣成负数。有处理中的退款时先等退款出结果。
func (s *Service) Freeze(ctx context.Context, tradeNo string) error {
	return db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
		o, err := s.lockOrder(ctx, tx, tradeNo)
		if err != nil {
			return err
		}
		switch {
		case o.Status == model.OrderFrozen:
			return model.Rejected("订单已经是冻结状态")
		case o.Status != model.OrderPaid:
			return model.Rejected("只能冻结已支付状态的订单")
		case o.ChannelMode == model.ChannelModeDirect:
			return model.Rejected("当前支付通道为商户直清，不支持冻结")
		}
		if n, err := store.RefundProcessingCount(ctx, tx, tradeNo); err != nil {
			return err
		} else if n > 0 {
			return model.Rejected("该订单有处理中的退款，请稍后再试")
		}
		if _, err := s.d.Ledger.Change(ctx, tx, ledger.ChangeInput{
			MerchantID: o.MerchantID, Direction: model.DirExpense, Amount: o.MerchantAmount,
			BizType: model.BalOrderFreeze, TradeNo: o.TradeNo, Remark: "订单冻结", AllowNegative: true,
		}); err != nil {
			return err
		}
		hit, err := store.OrderSetStatus(ctx, tx, tradeNo, model.OrderPaid, model.OrderFrozen)
		if err != nil {
			return err
		}
		if !hit {
			return model.Conflict("订单状态已变化，请刷新后重试")
		}
		return nil
	})
}

// Unfreeze 解冻订单（退回冻结时扣回的金额）。
//
// 冻结期间发生过退款的（冻结订单退款不扣商户余额），解冻时只退回「商户应得金额 − 已退款金额」（不小于 0），
// 订单状态变为已退款；没有退款的全额退回，状态恢复为已支付。
func (s *Service) Unfreeze(ctx context.Context, tradeNo string) error {
	return db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
		o, err := s.lockOrder(ctx, tx, tradeNo)
		if err != nil {
			return err
		}
		if o.Status != model.OrderFrozen {
			return model.Rejected("订单不是冻结状态")
		}
		if n, err := store.RefundProcessingCount(ctx, tx, tradeNo); err != nil {
			return err
		} else if n > 0 {
			return model.Rejected("该订单有处理中的退款，请稍后再试")
		}
		back := o.MerchantAmount - o.Refunded
		if back < 0 {
			back = 0
		}
		if _, err := s.d.Ledger.Change(ctx, tx, ledger.ChangeInput{
			MerchantID: o.MerchantID, Direction: model.DirIncome, Amount: back,
			BizType: model.BalOrderUnfreeze, TradeNo: o.TradeNo, Remark: "订单解冻",
		}); err != nil {
			return err
		}
		to := int16(model.OrderPaid)
		if o.Refunded > 0 {
			to = model.OrderRefunded
		}
		hit, err := store.OrderSetStatus(ctx, tx, tradeNo, model.OrderFrozen, to)
		if err != nil {
			return err
		}
		if !hit {
			return model.Conflict("订单状态已变化，请刷新后重试")
		}
		return nil
	})
}

func (s *Service) lockOrder(ctx context.Context, tx pgx.Tx, tradeNo string) (*model.Order, error) {
	o, err := store.OrderGetForUpdate(ctx, tx, tradeNo)
	if errors.Is(err, store.ErrNotFound) {
		return nil, model.NotFound("订单不存在")
	}
	return o, err
}

// Renotify 重新投递商户回调（重置 notify_tasks 并唤醒 worker）。
func (s *Service) Renotify(ctx context.Context, tradeNo string) error {
	o, err := store.OrderGet(ctx, s.d.Pool, tradeNo)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return model.NotFound("订单不存在")
		}
		return err
	}
	if o.Status == model.OrderUnpaid {
		return model.Rejected("订单尚未支付，不能发送回调")
	}
	if !needsCallback(o) {
		return model.Rejected("该订单没有异步通知地址，无需回调")
	}
	if o.Intercepted() {
		// 黑名单买家的订单：钱已（或正在）退回时不能再通知商户支付成功；自动退款没有成功、人工确认放行时才允许补发
		if o.Refunded > 0 {
			return model.Rejected("该订单已被风控拦截并退款，不能再发送支付成功通知")
		}
		if err := store.OrderSetIntercepted(ctx, s.d.Pool, tradeNo, false); err != nil {
			return err
		}
	}
	now := s.now()
	hit, err := store.NotifyTaskReset(ctx, s.d.Pool, tradeNo, now)
	if err != nil {
		return err
	}
	if !hit {
		// 支付时没有登记过任务（例如当时被黑名单拦截）：补建一条
		if _, err := store.NotifyTaskInsert(ctx, s.d.Pool, tradeNo, o.MerchantID, now); err != nil {
			return err
		}
	}
	s.wakeNotify(ctx, tradeNo)
	return nil
}
