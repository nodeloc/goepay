package profitshare

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/ledger"
	"github.com/nodeloc/goepay/internal/store"
)

// 分账回退：把已分给接收方的资金退回分账方。由退款联动（RefundBefore）或后台手动发起。
//
// 每次回退按「接收方 × 次」生成一张回退单（ps_returns），回退单号是上游的幂等键：
// 处理中的回退单用同一单号再次调用 ProfitShareReturn 即可取得最新结果（任务 SyncReturns 与后台「同步」）。
// 回退成功后，由商户承担的部分（平台代收通道）退回商户余额。

// returnShares 按退款后的剩余金额 remain 计算各接收方应保留的金额，把超出部分回退（remain 为 0 即全部回退）。
// 返回 nil 表示可以继续退款；ErrPSProcessing 表示回退处理中；ErrPSReturnFail 表示回退失败且系统不允许放行。
// 分账单状态不是「分账成功」时返回 errRedispatch。
func (s *Service) returnShares(ctx context.Context, shareNo string, remain money.Amount, source int16, operator string) error {
	_, err := s.returnSharesTracked(ctx, shareNo, remain, source, operator)
	return err
}

// returnSharesTracked 同 returnShares，另外返回本次新建的回退单号（供退款未完成时补偿）。
func (s *Service) returnSharesTracked(ctx context.Context, shareNo string, remain money.Amount, source int16, operator string) ([]string, error) {
	// 先收敛之前遗留的处理中回退单
	pending, err := s.pendingReturns(ctx, shareNo)
	if err != nil {
		return nil, err
	}
	for _, no := range pending {
		if _, err := s.SyncReturn(ctx, no); err != nil {
			s.d.Logger.WarnContext(ctx, "profitshare: 同步分账回退失败", "return_no", no, "err", err)
		}
	}
	var created []model.PSReturn
	err = db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
		ps, err := store.PSOrderGetForUpdate(ctx, tx, shareNo)
		if err != nil {
			return err
		}
		if ps.Status != model.PSSuccess {
			return errRedispatch
		}
		items, err := store.PSOrderItems(ctx, tx, shareNo)
		if err != nil {
			return err
		}
		for _, it := range items {
			if it.InReturn > 0 {
				return model.ErrPSProcessing.WithMsg("该订单的分账回退正在处理中，请稍后再试")
			}
		}
		prev, err := store.PSReturnsByShareNo(ctx, tx, shareNo)
		if err != nil {
			return err
		}
		seq := len(prev)
		for _, it := range items {
			if it.Status != model.PSItemSuccess {
				continue
			}
			keep := min(shareAmount(remain, it.RateBP), it.Amount)
			need := it.Amount - it.Returned - keep
			if need <= 0 {
				continue
			}
			seq++
			r := model.PSReturn{
				ReturnNo: fmt.Sprintf("PR%sN%d", ps.TradeNo, seq), ShareNo: shareNo, ItemID: it.ID, TradeNo: ps.TradeNo,
				MerchantID: ps.MerchantID, Amount: need, Status: model.PSReturnProcessing, Source: source,
				Operator: operator, CreatedAt: s.now(),
			}
			if err := store.PSReturnInsert(ctx, tx, &r); err != nil {
				return err
			}
			if _, err := store.PSOrderItemUpdate(ctx, tx, it.ID, store.Fields{"in_return": it.InReturn + need}); err != nil {
				return err
			}
			created = append(created, r)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	nos := make([]string, 0, len(created))
	for _, r := range created {
		nos = append(nos, r.ReturnNo)
	}
	var failed, processing []string
	for i := range created {
		r, err := s.callReturn(ctx, &created[i], false)
		if err != nil {
			// 退款不会发起：还没向上游发出的回退不再发出，否则任务会替一笔不存在的退款继续回退
			for _, x := range created[i+1:] {
				if serr := s.settleReturn(ctx, x.ReturnNo, model.PSReturnFailed, "", "前一笔回退出错，未发起"); serr != nil {
					s.d.Logger.ErrorContext(ctx, "profitshare: 作废未发起的分账回退失败", "return_no", x.ReturnNo, "err", serr)
				}
			}
			return nos, err
		}
		switch r.Status {
		case model.PSReturnFailed:
			failed = append(failed, r.ErrMsg)
		case model.PSReturnProcessing:
			processing = append(processing, r.ReturnNo)
		}
	}
	switch {
	case len(processing) > 0:
		return nos, model.ErrPSProcessing.WithMsg("分账回退处理中，请稍后再试退款")
	case len(failed) > 0:
		msg := strings.Join(failed, "；")
		if source == model.PSReturnByRefund && s.refundOnReturnFail(ctx) {
			s.riskRecord(ctx, created[0].MerchantID, model.RiskPSReturnFail,
				"分账单 "+shareNo+" 回退失败（"+msg+"），按系统设置仍放行退款，已分出的资金需人工追回")
			return nos, nil
		}
		s.riskRecord(ctx, created[0].MerchantID, model.RiskPSReturnFail, "分账单 "+shareNo+" 回退失败："+msg)
		return nos, model.ErrPSReturnFail.WithMsg("分账回退失败，暂时无法退款：%s", truncate(msg, 100))
	}
	return nos, nil
}

func (s *Service) pendingReturns(ctx context.Context, shareNo string) ([]string, error) {
	list, err := store.PSReturnsByShareNo(ctx, s.d.Pool, shareNo)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, r := range list {
		if r.Status == model.PSReturnProcessing {
			out = append(out, r.ReturnNo)
		}
	}
	return out, nil
}

// Return 后台手动回退：把一张分账成功的分账单已分出的金额全部退回分账方。
func (s *Service) Return(ctx context.Context, shareNo, operator string) (*model.PSOrder, error) {
	ps, err := store.PSOrderGet(ctx, s.d.Pool, shareNo)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, model.NotFound("分账单不存在")
		}
		return nil, err
	}
	if ps.Status != model.PSSuccess {
		return nil, model.Rejected("只有分账成功的分账单可以回退（当前：%s）", model.PSStatusName(ps.Status))
	}
	err = s.returnShares(ctx, shareNo, 0, model.PSReturnByAdmin, operator)
	if errors.Is(err, errRedispatch) {
		err = model.Rejected("分账单状态已变化，请刷新后重试")
	}
	out, gerr := store.PSOrderGet(ctx, s.d.Pool, shareNo)
	if gerr != nil {
		return nil, gerr
	}
	return out, err
}

// SyncReturn 用同一回退单号向上游再次请求（以取得最新结果）并收敛一张处理中的回退单。已有结果的原样返回。
func (s *Service) SyncReturn(ctx context.Context, returnNo string) (*model.PSReturn, error) {
	r, err := store.PSReturnGet(ctx, s.d.Pool, returnNo)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, model.NotFound("回退单不存在")
		}
		return nil, err
	}
	if r.Status != model.PSReturnProcessing {
		return r, nil
	}
	return s.callReturn(ctx, r, true)
}

// callReturn 调用上游回退并收敛回退单。
//
// resync 表示这张回退单之前已经请求过上游、结果未知：此时本地的确定性错误（参数、密钥、通道配置等，请求没有发出）
// 只说明这一次没查成，不代表上一次没有回退成功，必须保持处理中，只有上游明确返回失败才算失败。
// 首次请求（resync 为 false）时，确定没有发出的请求直接记为失败。
func (s *Service) callReturn(ctx context.Context, r *model.PSReturn, resync bool) (*model.PSReturn, error) {
	ps, err := store.PSOrderGet(ctx, s.d.Pool, r.ShareNo)
	if err != nil {
		return nil, err
	}
	it, err := store.PSOrderItemGet(ctx, s.d.Pool, r.ItemID)
	if err != nil {
		return nil, err
	}
	uctx, cancel := detach(ctx)
	defer cancel()
	up, err := s.upstreamOf(ctx, ps.TradeNo)
	var recv channel.PSReceiver
	if err == nil {
		recv, err = s.receiverOf(it)
	}
	if err != nil {
		if resync {
			return nil, err
		}
		s.d.Logger.ErrorContext(ctx, "profitshare: 分账回退未发起", "return_no", r.ReturnNo, "err", err)
		msg := "支付通道或接收方信息不可用"
		if be, ok := model.AsBizError(err); ok {
			msg = be.Msg
		}
		if err := s.settleReturn(uctx, r.ReturnNo, model.PSReturnFailed, "", msg); err != nil {
			return nil, err
		}
		return store.PSReturnGet(uctx, s.d.Pool, r.ReturnNo)
	}
	res, uerr := up.sharer.ProfitShareReturn(uctx, &channel.ProfitShareReturnRequest{
		Channel: up.ch, Order: channelOrder(up.order), ReturnNo: r.ReturnNo, ShareNo: ps.RequestNo(),
		APIShareNo: ps.APIShareNo, Receiver: recv, Amount: r.Amount, Desc: "订单退款，分账回退",
	})
	var outcome int16 = model.PSReturnProcessing
	msg := ""
	switch {
	case uerr == nil && res != nil && res.Status == channel.StatusSuccess:
		outcome = model.PSReturnSuccess
	case uerr == nil && res != nil && res.Status == channel.StatusFailed:
		outcome, msg = model.PSReturnFailed, chutilFirst(res.Msg, "上游拒绝回退")
	case uerr != nil && isDefinite(uerr) && !resync:
		outcome, msg = model.PSReturnFailed, errText(uerr)
	case uerr != nil:
		s.d.Logger.WarnContext(ctx, "profitshare: 分账回退结果未知，保持处理中", "return_no", r.ReturnNo, "err", uerr)
	}
	apiNo := ""
	if res != nil {
		apiNo = res.APIShareNo
	}
	if err := s.settleReturn(uctx, r.ReturnNo, outcome, apiNo, msg); err != nil {
		return nil, err
	}
	return store.PSReturnGet(uctx, s.d.Pool, r.ReturnNo)
}

// orphanReturnAfter：退款联动的回退单创建后这么久仍未归属任何退款，说明当时的退款已经中断（如进程退出），按退款未生成处理。
// 正常流程里前置回退到退款事务只隔几秒到几十秒。
const orphanReturnAfter = 10 * time.Minute

// settleReturn 在事务内收敛回退单（加锁顺序：分账单 → 回退单 → 商户）。幂等：回退单已不在处理中时什么都不做。
// 为退款做的回退在退款已放弃之后才成功的，退回商户的钱随即按 parkAbortedTx 挂为欠接收方。
func (s *Service) settleReturn(ctx context.Context, returnNo string, outcome int16, apiNo, msg string) error {
	now := s.now()
	return db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
		r, err := store.PSReturnGet(ctx, tx, returnNo)
		if err != nil {
			return err
		}
		ps, err := store.PSOrderGetForUpdate(ctx, tx, r.ShareNo)
		if err != nil {
			return err
		}
		if r, err = store.PSReturnGetForUpdate(ctx, tx, returnNo); err != nil {
			return err
		}
		if r.Status != model.PSReturnProcessing {
			return nil
		}
		f := store.Fields{}
		if apiNo != "" {
			f["api_return_no"] = truncate(apiNo, 64)
		}
		if outcome == model.PSReturnProcessing {
			if len(f) == 0 {
				return nil
			}
			_, err := store.PSReturnUpdate(ctx, tx, returnNo, f)
			return err
		}
		it, err := store.PSOrderItemGet(ctx, tx, r.ItemID)
		if err != nil {
			return err
		}
		f["status"] = outcome
		f["finished_at"] = now
		f["err_msg"] = truncate(msg, 200)
		if _, err := store.PSReturnUpdate(ctx, tx, returnNo, f); err != nil {
			return err
		}
		itf := store.Fields{"in_return": max(it.InReturn-r.Amount, 0)}
		if outcome == model.PSReturnFailed {
			_, err := store.PSOrderItemUpdate(ctx, tx, it.ID, itf)
			return err
		}
		itf["returned"] = it.Returned + r.Amount
		if _, err := store.PSOrderItemUpdate(ctx, tx, it.ID, itf); err != nil {
			return err
		}
		psf := store.Fields{"returned": ps.Returned + r.Amount}
		items, err := store.PSOrderItems(ctx, tx, ps.ShareNo)
		if err != nil {
			return err
		}
		all := true
		for _, x := range items {
			if x.Status == model.PSItemSuccess && x.Returned < x.Amount {
				all = false
			}
		}
		if all {
			psf["status"] = model.PSReturned
		}
		if _, err := store.PSOrderUpdate(ctx, tx, ps.ShareNo, psf); err != nil {
			return err
		}
		if all {
			ps.Status = model.PSReturned
		}
		if err := s.creditReturnTx(ctx, tx, ps, it, r); err != nil {
			return err
		}
		if r.Source != model.PSReturnByRefund {
			return nil
		}
		aborted := r.RefundNo == "-"
		if r.RefundNo == "" && now.Sub(r.CreatedAt) > orphanReturnAfter {
			if err := store.PSReturnsDisown(ctx, tx, []string{returnNo}); err != nil {
				return err
			}
			aborted = true
		}
		if !aborted {
			return nil // 属于进行中的退款
		}
		return s.parkAbortedTx(ctx, tx, ps)
	})
}

// creditReturnTx 为一张回退成功的回退单记账。
func (s *Service) creditReturnTx(ctx context.Context, tx pgx.Tx, ps *model.PSOrder, it *model.PSOrderItem, r *model.PSReturn) error {
	if ps.ChannelMode == model.ChannelModeDirect {
		return nil // 直清通道：钱回到商户自己的上游账户，平台账本不记
	}
	if !reserves(ps.ChannelMode, it.Bearer) {
		// 平台承担：钱回到平台代收通道，冲减平台承担的分账。借 通道待清算 / 贷 平台承担的分账
		_, err := s.d.Ledger.Post(ctx, tx, ledger.Entry{
			BizType: model.JournalPSReturned, BizNo: r.ReturnNo, MerchantID: ps.MerchantID, Memo: "分账回退（平台承担部分）" + r.ReturnNo,
			Lines: []ledger.Line{ledger.Dr(ledger.Clearing(ps.ChannelID), r.Amount), ledger.Cr(model.AcctExpProfitShare, r.Amount)},
		})
		return err
	}
	// 商户承担：钱回到平台代收通道，退回商户余额。借 通道待清算 / 贷 商户可用余额
	_, err := s.d.Ledger.Change(ctx, tx, ledger.ChangeInput{
		MerchantID: ps.MerchantID, Direction: model.DirIncome, Amount: r.Amount,
		BizType: model.BalProfitShareReturn, TradeNo: ps.TradeNo, Remark: "分账回退退回 " + r.ReturnNo,
		BizNo: r.ReturnNo, Lines: []ledger.Line{ledger.Dr(ledger.Clearing(ps.ChannelID), r.Amount)},
	})
	return err
}
