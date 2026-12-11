package ledger

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/store"
)

// errAdjustDone 让调账事务回滚：同一 request_id 已经处理过。
var errAdjustDone = errors.New("ledger: adjust request already processed")

// Adjust 后台调账（一笔独立的余额变更，见 ChangeAuto），以 requestID 幂等：
//
//   - requestID 为空：不做幂等，等同 ChangeAuto（兼容旧调用方；超时重试可能调两次）；
//   - 首次请求：在同一事务里登记 request_id（balance_adjust_requests 主键兜底）并调账；
//   - 重复请求：不再调账，返回首次生成的流水与 dup=true；同一 request_id 被用于不同的商户 / 方向 / 金额时返回 409。
//
// 调账失败（如余额不足）时登记一并回滚，可以用同一 request_id 重试。
func (s *Service) Adjust(ctx context.Context, requestID, operator string, in ChangeInput) (rec *model.BalanceRecord, dup bool, err error) {
	if requestID == "" {
		rec, err = s.ChangeAuto(ctx, in)
		return rec, false, err
	}
	err = db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
		ok, err := store.BalanceAdjustRequestClaim(ctx, tx, &model.BalanceAdjustRequest{
			RequestID: requestID, MerchantID: in.MerchantID, Direction: in.Direction, Amount: in.Amount,
			Operator: operator, CreatedAt: s.d.Now(),
		})
		if err != nil {
			return err
		}
		if !ok {
			return errAdjustDone
		}
		if rec, err = s.Change(ctx, tx, in); err != nil {
			return err
		}
		return store.BalanceAdjustRequestSetRecord(ctx, tx, requestID, rec.ID)
	})
	if !errors.Is(err, errAdjustDone) {
		return rec, false, err
	}
	prev, err := store.BalanceAdjustRequestGet(ctx, s.d.Pool, requestID)
	if err != nil {
		return nil, false, err
	}
	if prev.MerchantID != in.MerchantID || prev.Direction != in.Direction || prev.Amount != in.Amount {
		return nil, false, model.Conflict("该调账请求号已用于另一笔调整，请刷新页面后重新提交")
	}
	if rec, err = store.BalanceRecordGet(ctx, s.d.Pool, prev.RecordID); err != nil {
		return nil, false, err
	}
	return rec, true, nil
}
