// Package ledger 是商户余额变更的唯一入口。
//
// 规则：merchants.balance 的每一次变化都必须经 Change 完成，并且与触发它的业务写入处于同一个事务：
//
//	err := db.InTx(ctx, pool, func(tx pgx.Tx) error {
//	    // ……业务写入（订单置为已支付、插入退款单等）……
//	    _, err := ledger.Change(ctx, tx, ledger.ChangeInput{
//	        MerchantID: o.MerchantID, Direction: model.DirIncome, Amount: o.MerchantAmount,
//	        BizType: model.BalOrderIncome, TradeNo: o.TradeNo,
//	    })
//	    return err
//	})
//
// Change 在事务内对商户行加 FOR UPDATE 锁 → 校验余额 → 更新余额 → 写一行 balance_records（含变更前后余额）。
// 同一商户的并发变更因此被串行化，流水的 balance_before / balance_after 首尾相接。
//
// 死锁提示：一个事务里需要变更多个商户余额时，请按 merchant_id 升序依次调用。
package ledger

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nodeloc/goepay/internal/cache"
	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/secret"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
)

// Deps 是服务依赖（与其它 service 保持同一形状；本服务实际只用到 Pool / Logger / Now）。
type Deps struct {
	Pool   *pgxpool.Pool
	Cache  *cache.Cache
	Secret *secret.Box
	Conf   *sysconf.Service
	Logger *slog.Logger
	Now    func() time.Time
}

// Service 是账本服务，可并发使用。
type Service struct {
	d Deps
}

// New 创建账本服务。
func New(d Deps) *Service {
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	return &Service{d: d}
}

// ChangeInput 描述一次余额变更。
type ChangeInput struct {
	MerchantID    int64
	Direction     int16        // model.DirIncome / model.DirExpense
	Amount        money.Amount // 变更金额（分），必须 ≥ 0；为 0 时不记账
	BizType       string       // model.BalXxx
	TradeNo       string       // 关联业务单号（订单号 / 退款单号 / 结算单号 / 代付单号），可空
	Remark        string
	AllowNegative bool // 支出时允许余额扣成负数（如直清通道的服务费、后台强制调账）
}

// Change 在事务 tx 内完成一次余额变更并返回写入的流水。
//
//   - Amount 为 0：不加锁、不写流水，返回 (nil, nil)；
//   - 支出且余额不足（未设置 AllowNegative）：返回 model.ErrInsufficientBalance，调用方应让事务回滚；
//   - 商户不存在：返回 404 业务错误。
func (s *Service) Change(ctx context.Context, tx pgx.Tx, in ChangeInput) (*model.BalanceRecord, error) {
	if tx == nil {
		return nil, errors.New("ledger: 必须在事务内调用 Change")
	}
	if in.Direction != model.DirIncome && in.Direction != model.DirExpense {
		return nil, fmt.Errorf("ledger: 非法的变更方向 %d", in.Direction)
	}
	if in.BizType == "" {
		return nil, errors.New("ledger: 缺少业务类型")
	}
	if in.Amount < 0 {
		return nil, fmt.Errorf("ledger: 变更金额不能为负（%d）", int64(in.Amount))
	}
	if in.Amount == 0 {
		return nil, nil
	}

	m, err := store.MerchantGetForUpdate(ctx, tx, in.MerchantID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, model.NotFound("商户不存在")
		}
		return nil, fmt.Errorf("ledger: 锁定商户 %d 失败：%w", in.MerchantID, err)
	}

	before := m.Balance
	var after money.Amount
	if in.Direction == model.DirIncome {
		after = before + in.Amount
		if after < before {
			return nil, fmt.Errorf("ledger: 商户 %d 余额溢出", in.MerchantID)
		}
	} else {
		after = before - in.Amount
		if after > before {
			return nil, fmt.Errorf("ledger: 商户 %d 余额溢出", in.MerchantID)
		}
		if after < 0 && !in.AllowNegative {
			return nil, model.ErrInsufficientBalance
		}
	}

	ok, err := store.MerchantSetBalance(ctx, tx, in.MerchantID, before, after)
	if err != nil {
		return nil, fmt.Errorf("ledger: 更新商户 %d 余额失败：%w", in.MerchantID, err)
	}
	if !ok {
		// 已持有行锁却未命中，只可能是别处绕过账本改了余额
		return nil, fmt.Errorf("ledger: 商户 %d 余额在锁定期间被改动", in.MerchantID)
	}

	rec := &model.BalanceRecord{
		MerchantID:    in.MerchantID,
		Direction:     in.Direction,
		Amount:        in.Amount,
		BalanceBefore: before,
		BalanceAfter:  after,
		BizType:       in.BizType,
		TradeNo:       in.TradeNo,
		Remark:        in.Remark,
		CreatedAt:     s.d.Now(),
	}
	if err := store.BalanceRecordInsert(ctx, tx, rec); err != nil {
		return nil, fmt.Errorf("ledger: 写入余额流水失败：%w", err)
	}
	return rec, nil
}

// ChangeAuto 自己开启事务完成一次独立的余额变更（如后台调账）。业务上还有其它写入时请用 Change。
func (s *Service) ChangeAuto(ctx context.Context, in ChangeInput) (rec *model.BalanceRecord, err error) {
	err = db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
		rec, err = s.Change(ctx, tx, in)
		return err
	})
	if err != nil {
		return nil, err
	}
	return rec, nil
}

// Balance 返回商户当前余额（不加锁，仅用于展示）。
func (s *Service) Balance(ctx context.Context, merchantID int64) (money.Amount, error) {
	m, err := store.MerchantGet(ctx, s.d.Pool, merchantID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return 0, model.NotFound("商户不存在")
		}
		return 0, err
	}
	return m.Balance, nil
}

// Verify 校验某商户的账本自洽性：流水按 id 首尾相接、每行的前后余额与方向/金额一致、最后一行等于当前余额。
// 用于对账任务与测试；全量读取该商户流水，不要在请求路径上调用。
func (s *Service) Verify(ctx context.Context, q db.Querier, merchantID int64) error {
	m, err := store.MerchantGet(ctx, q, merchantID)
	if err != nil {
		return err
	}
	recs, err := store.BalanceRecordsOfMerchant(ctx, q, merchantID)
	if err != nil {
		return err
	}
	var prev money.Amount // 商户初始余额为 0
	for i, r := range recs {
		if r.BalanceBefore != prev {
			return fmt.Errorf("ledger: 商户 %d 第 %d 条流水(id=%d) 的变更前余额 %s 与上一条的变更后余额 %s 不衔接",
				merchantID, i+1, r.ID, r.BalanceBefore, prev)
		}
		want := r.BalanceBefore + r.Amount
		if r.Direction == model.DirExpense {
			want = r.BalanceBefore - r.Amount
		}
		if r.BalanceAfter != want {
			return fmt.Errorf("ledger: 商户 %d 流水(id=%d) 前后余额与金额不符", merchantID, r.ID)
		}
		prev = r.BalanceAfter
	}
	if m.Balance != prev {
		return fmt.Errorf("ledger: 商户 %d 当前余额 %s 与流水推算的 %s 不一致", merchantID, m.Balance, prev)
	}
	return nil
}
