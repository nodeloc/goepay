package trade

import (
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/ledger"
)

// 退款的记账分录（docs/architecture.md 3.1）。退款单生成（事务 A）时就记账：钱从通道退给买家。
//
//	平台代收：借 商户可用余额 扣款额 / 借 订单手续费收入 （退款额 − 扣款额）/ 贷 通道待清算 退款额
//	冻结订单：借 商户冻结款 x / 借 订单手续费收入 （退款额 − x）/ 贷 通道待清算 退款额（不动可用余额）
//	商户直清：钱从商户自己的账户退出，平台账本不记。
//
// 退款失败的补偿分录方向相反。冻结订单的冻结款余额始终等于 max(商户应得 − 已退款, 0)，
// x 取退款前后这个值的差，与多笔退款成功 / 失败的先后顺序无关。

// frozenLeft 是冻结订单在已退款 refunded 时仍挂在「冻结款」科目上的金额。
func frozenLeft(o *model.Order, refunded money.Amount) money.Amount {
	return max(o.MerchantAmount-refunded, 0)
}

// refundLines 返回生成退款单时除商户可用余额之外的分录。o 为加锁读到的订单（refunded 尚未加上本次退款）。
func refundLines(o *model.Order, amount, deduct money.Amount) []ledger.Line {
	if o.ChannelMode == model.ChannelModeDirect {
		return []ledger.Line{}
	}
	lines := []ledger.Line{ledger.Cr(ledger.Clearing(o.ChannelID), amount)}
	if o.Status == model.OrderFrozen {
		x := frozenLeft(o, o.Refunded) - frozenLeft(o, o.Refunded+amount)
		return append(lines, ledger.Dr(ledger.Frozen(o.MerchantID), x), ledger.Dr(model.AcctIncOrderFee, amount-x))
	}
	return append(lines, ledger.Dr(model.AcctIncOrderFee, amount-deduct))
}

// refundFailLines 返回退款失败补偿时除商户可用余额之外的分录。o 为加锁读到的订单（refunded 仍包含本次退款）。
func refundFailLines(o *model.Order, rf *model.Refund) []ledger.Line {
	if o.ChannelMode == model.ChannelModeDirect {
		return []ledger.Line{}
	}
	lines := []ledger.Line{ledger.Dr(ledger.Clearing(o.ChannelID), rf.Amount)}
	if o.Status == model.OrderFrozen {
		x := frozenLeft(o, o.Refunded-rf.Amount) - frozenLeft(o, o.Refunded)
		return append(lines, ledger.Cr(ledger.Frozen(o.MerchantID), x), ledger.Cr(model.AcctIncOrderFee, rf.Amount-x))
	}
	return append(lines, ledger.Cr(model.AcctIncOrderFee, rf.Amount-rf.DeductAmount))
}
