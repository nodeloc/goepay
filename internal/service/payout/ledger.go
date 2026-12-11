package payout

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/ledger"
)

// 结算与代付的记账（docs/architecture.md 3.1）：
//
//	申请结算        借 商户可用余额 金额 / 贷 结算在途 金额（默认对方科目）
//	驳回结算        借 结算在途 金额 / 贷 商户可用余额 金额（默认对方科目）
//	线下标记完成    借 结算在途 金额 / 贷 平台出款账户 实际到账 / 贷 结算手续费收入 手续费
//	代付通道打款    借 结算在途 金额 / 贷 通道待清算（代付通道）实际到账 / 贷 结算手续费收入 手续费
//	商户发起代付    借 商户可用余额 金额+手续费 / 贷 代付在途（默认对方科目）
//	代付失败退回    借 代付在途 / 贷 商户可用余额（默认对方科目）
//	代付成功        借 代付在途 金额+手续费 / 贷 通道待清算（代付通道）金额 / 贷 代付手续费收入 手续费
//	后台代付成功    借 后台代付支出 / 贷 通道待清算（平台出资，不经商户余额）

// postSettleDone 记「结算打款完成」：channelID 为 0 表示线下打款（平台出款账户），否则为代付通道。
func (s *Service) postSettleDone(ctx context.Context, tx pgx.Tx, st *model.Settlement, channelID int64) error {
	out := model.AcctBankOut
	if channelID > 0 {
		out = ledger.Clearing(channelID)
	}
	_, err := s.d.Ledger.Post(ctx, tx, ledger.Entry{
		BizType: model.JournalSettleDone, BizNo: SettleNo(st.ID), MerchantID: st.MerchantID, Memo: "结算打款完成",
		Lines: []ledger.Line{
			ledger.Dr(model.AcctPayoutSettle, st.Amount),
			ledger.Cr(out, st.RealAmount),
			ledger.Cr(model.AcctIncSettleFee, st.Amount-st.RealAmount),
		},
	})
	return err
}

// postTransferDone 记「代付成功」。结算打款的代付单不在这里记（由 postSettleDone 按结算单记）。
func (s *Service) postTransferDone(ctx context.Context, tx pgx.Tx, t *model.Transfer) error {
	if t.Source == model.TransferSourceSettle {
		return nil
	}
	lines := []ledger.Line{ledger.Cr(ledger.Clearing(t.ChannelID), t.Amount)}
	memo := "代付成功"
	if t.MerchantID > 0 && t.CostAmount > 0 {
		lines = append(lines, ledger.Dr(model.AcctPayoutTransfer, t.CostAmount), ledger.Cr(model.AcctIncTransferFee, t.CostAmount-t.Amount))
	} else {
		lines = append(lines, ledger.Dr(model.AcctExpPayout, t.Amount))
		memo = "后台代付成功（平台出资）"
	}
	_, err := s.d.Ledger.Post(ctx, tx, ledger.Entry{
		BizType: model.JournalTransferDone, BizNo: t.BizNo, MerchantID: t.MerchantID, Memo: memo, Lines: lines,
	})
	return err
}
