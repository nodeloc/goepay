// Package ledger 是商户余额变更的唯一入口，也是复式账本（记账凭证）的唯一写入方。
//
// 规则：merchants.balance 的每一次变化都必须经 Change（或 ChangeMany）完成，并且与触发它的业务写入处于同一个事务：
//
//	err := db.InTx(ctx, pool, func(tx pgx.Tx) error {
//	    // ……业务写入（订单置为已支付、插入退款单等）……
//	    _, err := ledger.Change(ctx, tx, ledger.ChangeInput{
//	        MerchantID: o.MerchantID, Direction: model.DirIncome, Amount: o.MerchantAmount,
//	        BizType: model.BalOrderIncome, TradeNo: o.TradeNo,
//	        Lines: []ledger.Line{ledger.Dr(ledger.Clearing(o.ChannelID), o.PayAmount), ledger.Cr(model.AcctIncOrderFee, fee)},
//	    })
//	    return err
//	})
//
// Change 在事务内用一条 UPDATE 锁商户行、校验并更新余额（行锁持有到事务结束），再用一条语句写入「记账凭证 + 分录 + balance_records」：
//   - 商户「可用余额」科目 M:{id}:AVAIL 的那一行分录由 Direction / Amount 自动生成（收入记贷方，支出记借方）；
//   - 对方分录由调用方在 Lines 里给出；不给时按 BizType 的默认对方科目生成（见 CounterAccount）；
//   - 借贷不平衡直接返回错误（提交时数据库的延迟约束触发器还会再校验一次）。
//
// 同一商户的并发变更因此被串行化，流水的 balance_before / balance_after 首尾相接。平台科目（手续费收入、通道待清算等）
// 不维护余额行，只追加分录，没有热点行锁；科目余额 = 日结（ledger_daily）+ 之后的分录。
//
// 死锁提示：一个事务里需要变更多个商户余额时，请按 merchant_id 升序依次调用（或先按顺序锁好再用 ChangeMany）。
package ledger

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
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

	accounts sync.Map // 科目代码 → id（只缓存已提交的科目）

	verifyMu sync.Mutex // 同一进程内的对账不并发
	alert    func(ctx context.Context, c *model.LedgerCheck)
}

// SetAlert 设置对账不通过时的告警回调（装配时注入管理员通知）。应在开始服务之前调用。
func (s *Service) SetAlert(fn func(ctx context.Context, c *model.LedgerCheck)) { s.alert = fn }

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
	Amount        money.Amount // 变更金额（分），必须 ≥ 0；为 0 时不改余额、不写流水
	BizType       string       // model.BalXxx
	TradeNo       string       // 关联业务单号（订单号 / 退款单号 / 结算单号 / 代付单号），可空
	Remark        string
	AllowNegative bool // 支出时允许余额扣成负数（如直清通道的服务费、后台强制调账）

	// Lines 是凭证上除本商户可用余额之外的分录（对方科目）。nil 时按 BizType 的默认对方科目生成一行。
	// Amount 为 0 而 Lines 不为空时，只记这几行分录（如冻结订单退款：不动可用余额，从冻结款里退）。
	Lines []Line
	// BizNo 是凭证的业务单号，空时取 TradeNo（如退款凭证用退款单号，而流水的 TradeNo 仍是订单号）。
	BizNo string
}

func (in *ChangeInput) validate() error {
	if in.Direction != model.DirIncome && in.Direction != model.DirExpense {
		return fmt.Errorf("ledger: 非法的变更方向 %d", in.Direction)
	}
	if in.BizType == "" {
		return errors.New("ledger: 缺少业务类型")
	}
	if in.Amount < 0 {
		return fmt.Errorf("ledger: 变更金额不能为负（%d）", int64(in.Amount))
	}
	return nil
}

// Change 在事务 tx 内完成一次余额变更、记一张凭证，并返回写入的流水。
//
//   - Amount 为 0：不加锁、不写流水，返回 (nil, nil)（Lines 不为空时仍记这些分录）；
//   - 支出且余额不足（未设置 AllowNegative）：返回 model.ErrInsufficientBalance，调用方应让事务回滚；
//   - 商户不存在：返回 404 业务错误；
//   - 分录借贷不平衡：返回内部错误（属于调用方的编程错误）。
func (s *Service) Change(ctx context.Context, tx pgx.Tx, in ChangeInput) (*model.BalanceRecord, error) {
	if tx == nil {
		return nil, errors.New("ledger: 必须在事务内调用 Change")
	}
	if err := in.validate(); err != nil {
		return nil, err
	}
	lines := in.Lines
	if lines == nil {
		lines = defaultCounter(in)
	}
	bizNo := in.BizNo
	if bizNo == "" {
		bizNo = in.TradeNo
	}
	recs, err := s.ChangeMany(ctx, tx, ChangeSet{
		BizType: in.BizType, BizNo: bizNo, MerchantID: in.MerchantID, Memo: in.Remark,
		Changes: []ChangeInput{in}, Lines: lines,
	})
	if err != nil {
		return nil, err
	}
	return recs[0], nil
}

// ChangeSet 把多笔余额变更与其它分录记在同一张凭证上（如站内转账：转出、手续费、转入）。
type ChangeSet struct {
	BizType    string
	BizNo      string
	MerchantID int64 // 凭证的主要商户；0 时取第一笔变更的商户
	Memo       string
	ReversalOf int64
	Changes    []ChangeInput // 依次锁商户行、改余额、写流水（其中的 Lines / BizNo 不使用）
	Lines      []Line        // 除各商户可用余额之外的分录
}

// ChangeMany 在事务 tx 内依次完成 cs.Changes 的余额变更，并与 cs.Lines 一起记成一张凭证。
// 返回与 Changes 一一对应的流水（金额为 0 的为 nil）。多个商户时请按 merchant_id 升序排列（或事先按序锁好）。
func (s *Service) ChangeMany(ctx context.Context, tx pgx.Tx, cs ChangeSet) ([]*model.BalanceRecord, error) {
	if tx == nil {
		return nil, errors.New("ledger: 必须在事务内调用 ChangeMany")
	}
	if cs.BizType == "" {
		return nil, errors.New("ledger: 缺少业务类型")
	}
	now := s.d.Now()
	out := make([]*model.BalanceRecord, len(cs.Changes))
	var recs []*model.BalanceRecord
	lines := make([]Line, 0, len(cs.Changes)+len(cs.Lines))
	for i := range cs.Changes {
		in := &cs.Changes[i]
		if err := in.validate(); err != nil {
			return nil, err
		}
		if in.Amount == 0 {
			continue
		}
		rec, err := s.applyBalance(ctx, tx, in, now)
		if err != nil {
			return nil, err
		}
		out[i] = rec
		recs = append(recs, rec)
		if in.Direction == model.DirIncome {
			lines = append(lines, Cr(Avail(in.MerchantID), in.Amount))
		} else {
			lines = append(lines, Dr(Avail(in.MerchantID), in.Amount))
		}
		if cs.MerchantID == 0 {
			cs.MerchantID = in.MerchantID
		}
	}
	lines = append(lines, cs.Lines...)
	e := Entry{BizType: cs.BizType, BizNo: cs.BizNo, MerchantID: cs.MerchantID, Memo: cs.Memo, ReversalOf: cs.ReversalOf, Lines: lines}
	if _, err := s.post(ctx, tx, e, recs, now); err != nil {
		return nil, err
	}
	return out, nil
}

// applyBalance 锁商户行、校验并更新余额，返回待写入的流水（尚未落库）。
// 加锁、校验与更新由一条 UPDATE 完成（UPDATE 本身持有行锁直到事务结束，与先 SELECT … FOR UPDATE 等价），
// 入账热路径上少一次数据库往返；未命中时再查一次区分「商户不存在」与「余额不足」。
func (s *Service) applyBalance(ctx context.Context, tx pgx.Tx, in *ChangeInput, now time.Time) (*model.BalanceRecord, error) {
	delta := in.Amount
	if in.Direction != model.DirIncome {
		delta = -in.Amount
	}
	before, after, ok, err := store.MerchantAddBalance(ctx, tx, in.MerchantID, delta, in.Direction != model.DirIncome && !in.AllowNegative)
	if err != nil {
		return nil, fmt.Errorf("ledger: 更新商户 %d 余额失败：%w", in.MerchantID, err)
	}
	if !ok {
		if _, err := store.MerchantGet(ctx, tx, in.MerchantID); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil, model.NotFound("商户不存在")
			}
			return nil, fmt.Errorf("ledger: 查询商户 %d 失败：%w", in.MerchantID, err)
		}
		return nil, model.ErrInsufficientBalance
	}
	return &model.BalanceRecord{
		MerchantID:    in.MerchantID,
		Direction:     in.Direction,
		Amount:        in.Amount,
		BalanceBefore: before,
		BalanceAfter:  after,
		BizType:       in.BizType,
		TradeNo:       in.TradeNo,
		Remark:        in.Remark,
		CreatedAt:     now,
	}, nil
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

// Verify 校验某商户的余额流水自洽性：流水按 id 首尾相接、每行的前后余额与方向/金额一致、最后一行等于当前余额。
// 用于对账与测试；全量读取该商户流水，不要在请求路径上调用。全局的借贷与科目对账见 Reconcile。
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
