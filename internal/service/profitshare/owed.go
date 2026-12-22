package profitshare

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/ledger"
	"github.com/nodeloc/goepay/internal/store"
)

// 欠付：退款没有完成（未生成或最终失败），但为它做的分账回退 / 调低已经没法恢复时，这部分钱仍欠接收方。
//
// 每条明细用 ps_order_items.owed 记录当前欠付多少，对应的钱挂在分账待付（PS:PAYABLE）：商户承担的从商户余额扣出，
// 平台承担的记平台分账支出。应欠多少始终由 owedTarget 按订单剩余金额重新计算，balanceOwedTx 只记变化的差额，因此
//
//   - 退款失败：欠付增加，钱从商户余额挂到分账待付；
//   - 之后同一订单再次退款：接收方应得减少，欠付随之减少，多出来的钱从分账待付退回商户（恰好一次）；
//   - 这笔退款也失败：重新计算后恢复原状；
//   - 管理员在系统外把钱补付给接收方（ResolveOwed）：欠付转为已补付（resettled），之后的退款不会再退给商户，
//     已补付的部分超出应得时由退款成功钩子记风控事件。

// refundReturned 汇总各明细由退款联动做的、已成功的回退金额。管理员手动回退是主动收回，不欠接收方，不计入。
func refundReturned(rets []model.PSReturn) map[int64]money.Amount {
	out := map[int64]money.Amount{}
	for _, r := range rets {
		if r.Source == model.PSReturnByRefund && r.Status == model.PSReturnSuccess {
			out[r.ItemID] += r.Amount
		}
	}
	return out
}

// owedTarget 计算订单剩余金额为 remain 时应欠某明细接收方的金额。byRefund 是该明细由退款联动回退成功的合计。
//
// 接收方应得 = min(比例 × remain, amount + short)；已得 = 分账成功的 amount − 退款联动回退 + 已补付
// （尚未发起的按计划金额 amount 计）。欠付只可能来自退款造成的回退与调低，所以不超过这两项之和。
func owedTarget(psStatus int16, it *model.PSOrderItem, remain, byRefund money.Amount) money.Amount {
	entitled := min(shareAmount(remain, it.RateBP), it.Amount+it.Short)
	held := it.Resettled
	switch {
	case it.Status == model.PSItemSuccess:
		held += it.Amount - byRefund
	case psStatus == model.PSPending || psStatus == model.PSFailed || psStatus == model.PSProcessing:
		if it.Status != model.PSItemCancelled {
			held += it.Amount
		}
	}
	return min(max(entitled-held, 0), byRefund+it.Short)
}

// owedMerchantPart 返回欠付减少 n 时其中应退回商户的部分（按当初扣出的比例，全部释放时恰好等于 owed_merchant）。
func owedMerchantPart(it *model.PSOrderItem, n money.Amount) money.Amount {
	if n <= 0 || it.Owed <= 0 {
		return 0
	}
	if n >= it.Owed {
		return it.OwedMerchant
	}
	return money.Amount(int64(it.OwedMerchant) * int64(n) / int64(it.Owed))
}

// owedChange 是一次欠付校正的结果。
type owedChange struct {
	parked         money.Amount // 新增欠付
	parkedMerchant money.Amount // 其中从商户余额扣出
	released       money.Amount // 减少的欠付
}

// balanceOwedTx 按订单剩余金额 remain 重新计算各明细的欠付，把差额记入账本（分账单已加锁；之后会锁商户行）。
func (s *Service) balanceOwedTx(ctx context.Context, tx pgx.Tx, ps *model.PSOrder, remain money.Amount, remark string) (owedChange, error) {
	var ch owedChange
	items, err := store.PSOrderItems(ctx, tx, ps.ShareNo)
	if err != nil {
		return ch, err
	}
	rets, err := store.PSReturnsByShareNo(ctx, tx, ps.ShareNo)
	if err != nil {
		return ch, err
	}
	byRefund := refundReturned(rets)
	var releasedMerchant money.Amount
	for i := range items {
		it := &items[i]
		target := owedTarget(ps.Status, it, remain, byRefund[it.ID])
		merchant := it.OwedMerchant
		switch d := target - it.Owed; {
		case d == 0:
			continue
		case d > 0:
			ch.parked += d
			if reserves(ps.ChannelMode, it.Bearer) {
				ch.parkedMerchant += d
				merchant += d
			}
		default:
			part := owedMerchantPart(it, -d)
			ch.released -= d
			releasedMerchant += part
			merchant -= part
		}
		if _, err := store.PSOrderItemUpdate(ctx, tx, it.ID, store.Fields{"owed": target, "owed_merchant": merchant}); err != nil {
			return ch, err
		}
	}
	if err := s.postOwedTx(ctx, tx, ps, model.DirExpense, ch.parked, ch.parkedMerchant, remark); err != nil {
		return ch, err
	}
	return ch, s.postOwedTx(ctx, tx, ps, model.DirIncome, ch.released, releasedMerchant, remark)
}

// postOwedTx 记一笔欠付变动：DirExpense 挂账（借 商户 / 借 平台承担的分账 / 贷 分账待付），DirIncome 反向。
// 直清通道的钱不经平台账，只在明细上记录，账本不记。
func (s *Service) postOwedTx(ctx context.Context, tx pgx.Tx, ps *model.PSOrder, dir int16, total, merchant money.Amount, remark string) error {
	if total <= 0 || ps.ChannelMode == model.ChannelModeDirect {
		return nil
	}
	in := ledger.ChangeInput{
		MerchantID: ps.MerchantID, Direction: dir, Amount: merchant, TradeNo: ps.TradeNo, Remark: remark,
	}
	if dir == model.DirExpense {
		in.BizType = model.BalProfitShare
		in.AllowNegative = true // 这笔钱是回退 / 调低时刚退给商户的
		in.Lines = []ledger.Line{ledger.Cr(model.AcctPSPayable, total), ledger.Dr(model.AcctExpProfitShare, total-merchant)}
	} else {
		in.BizType = model.BalProfitShareReturn
		in.Lines = []ledger.Line{ledger.Dr(model.AcctPSPayable, total), ledger.Cr(model.AcctExpProfitShare, total-merchant)}
	}
	_, err := s.d.Ledger.Change(ctx, tx, in)
	return err
}

// forgiveOwedTx 免除 match 选中的明细的欠付（不再分给这些接收方）：挂账的钱退回商户 / 冲回平台支出。分账单已加锁。
func (s *Service) forgiveOwedTx(ctx context.Context, tx pgx.Tx, ps *model.PSOrder, items []model.PSOrderItem, match func(*model.PSOrderItem) bool, remark string) error {
	var total, merchant money.Amount
	for i := range items {
		it := &items[i]
		if (it.Owed == 0 && it.Short == 0) || !match(it) {
			continue
		}
		total += it.Owed
		merchant += it.OwedMerchant
		if _, err := store.PSOrderItemUpdate(ctx, tx, it.ID, store.Fields{"short": 0, "owed": 0, "owed_merchant": 0}); err != nil {
			return err
		}
	}
	return s.postOwedTx(ctx, tx, ps, model.DirIncome, total, merchant, remark)
}

// remainNowTx 返回订单当前（已扣除处理中与成功的退款）剩余的金额。
func remainNowTx(ctx context.Context, tx pgx.Tx, tradeNo string) (money.Amount, error) {
	o, err := store.OrderGet(ctx, tx, tradeNo)
	if err != nil {
		return 0, err
	}
	return max(o.PayAmount-o.Refunded, 0), nil
}

// ResolveOwed 登记「欠接收方的钱已在系统外补付」：把分账单上全部欠付转为已补付，账本上从分账待付转出到收款通道
// （借 分账待付 / 贷 通道待清算；直清通道不记账）。登记后再次退款不会把这部分退给商户。返回登记的金额。
func (s *Service) ResolveOwed(ctx context.Context, shareNo, operator string) (money.Amount, error) {
	var total money.Amount
	err := db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
		total = 0
		ps, err := store.PSOrderGetForUpdate(ctx, tx, shareNo)
		if err != nil {
			return err
		}
		items, err := store.PSOrderItems(ctx, tx, shareNo)
		if err != nil {
			return err
		}
		for _, it := range items {
			if it.Owed <= 0 {
				continue
			}
			total += it.Owed
			if _, err := store.PSOrderItemUpdate(ctx, tx, it.ID, store.Fields{
				"owed": 0, "owed_merchant": 0, "resettled": it.Resettled + it.Owed,
			}); err != nil {
				return err
			}
		}
		if total == 0 {
			return model.Rejected("该分账单没有待补付给接收方的金额")
		}
		if ps.ChannelMode == model.ChannelModeDirect {
			return nil
		}
		_, err = s.d.Ledger.Post(ctx, tx, ledger.Entry{
			BizType: model.JournalPSShared, BizNo: shareNo, MerchantID: ps.MerchantID,
			Memo:  truncate("人工补付接收方 "+shareNo+"（"+operator+"）", 200),
			Lines: []ledger.Line{ledger.Dr(model.AcctPSPayable, total), ledger.Cr(ledger.Clearing(ps.ChannelID), total)},
		})
		return err
	})
	if errors.Is(err, store.ErrNotFound) {
		return 0, model.NotFound("分账单不存在")
	}
	return total, err
}
