package trade

import (
	"context"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
)

// 扩展挂接点：分账、邀请返利、消息通知等扩展功能通过钩子接入支付与退款流程，
// 交易核心不反向依赖这些包。钩子应在进程启动、开始接收请求之前注册。

// PaidTxHook 在订单「未支付 → 已支付」的入账事务内、记账之后执行。
// 返回错误会使整笔入账回滚（上游会重试通知），因此只应做必须与入账同成同败的写入。
// 同一订单只会成功执行一次。
type PaidTxHook func(ctx context.Context, tx pgx.Tx, o *model.Order) error

// PaidAfterHook 在入账事务提交之后执行，不影响资金正确性；实现需自行处理失败（记日志、可重试的任务等）。
type PaidAfterHook func(ctx context.Context, o *model.Order)

// RefundTxHook 在一笔退款被确认成功的事务内执行（订单行已加锁）。返回错误会回滚本次状态迁移，
// 退款单保持处理中，由退款查询任务再次收敛。
type RefundTxHook func(ctx context.Context, tx pgx.Tx, o *model.Order, rf *model.Refund) error

// RoutedHook 在订单选定通道（及子通道）并完成计费之后、写库之前执行，返回值并入 orders.ext（nil 表示不追加）。
// 它在下单热路径上：实现只能读进程内缓存，不得访问数据库或上游，也不得修改 o 与 ch。
// 直接下单（CreateOrder）与收银台选定支付方式（PayOrder）都会触发；同一订单只在选定通道的那一次触发。
// 分账用它给命中分账规则的订单打上 profit_sharing 标记并写入规则快照。
type RoutedHook func(ctx context.Context, o *model.Order, ch *model.Channel) map[string]any

// RefundBeforeHook 在一笔退款的前置校验（订单状态、可退金额、商户余额，与事务 A 内的校验一致）全部通过之后、
// 生成退款单（事务 A）之前执行。它不在事务内，可以访问上游——分账用它在退款前回退已分出的资金。
// amount 为本次请求的退款金额（0 = 剩余全部）。返回错误则不发起退款，错误原样返回给调用方（请返回 *model.BizError）。
//
// 钩子成功之后事务 A 仍可能失败（并发退款、并发提现使余额不足等）。此时调用钩子返回的 undo（可为 nil）
// 做补偿，undo 自行记录日志，不返回错误。重复提交同一退款单号的幂等请求不会再次触发。
type RefundBeforeHook func(ctx context.Context, o *model.Order, amount money.Amount) (undo func(ctx context.Context), err error)

// RefundPrepareTxHook 在事务 A 内、可退金额校验通过之后、扣商户余额之前执行（订单行已加锁）。
// amount 为本次实际退款金额，refundNo 为即将生成的平台退款单号（钩子可据此记录自己做过的动作，
// 退款最终失败时由 RefundFailTxHook 恢复）。返回错误则事务 A 整体回滚——钩子在本事务内的写入一并撤销，不需要补偿。
// 分账用它在同一事务里调低尚未发起的分账并退回多预扣的余额。加锁顺序：订单 → 分账单 → 商户。
type RefundPrepareTxHook func(ctx context.Context, tx pgx.Tx, o *model.Order, amount money.Amount, refundNo string) error

// RefundFailTxHook 在一笔退款被确认失败（上游明确拒绝，或管理员确认失败）的补偿事务内执行：
// 订单行已加锁、退款单已置为失败、orders.refunded 已回滚（o 是回滚后的订单），商户扣款尚未退回。
// 用于撤销前置钩子与 RefundPrepareTxHook 为这笔退款做过的动作（如恢复被调低的分账、冲回为退款做的分账回退）。
// 返回错误会回滚本次补偿，退款单保持原状态，稍后重试。加锁顺序同退款成功事务：订单 → 分账单 → 商户。
type RefundFailTxHook func(ctx context.Context, tx pgx.Tx, o *model.Order, rf *model.Refund) error

// RefundCreditHook 只读地估算本次退款中、前置钩子与 RefundPrepareTxHook 会退回商户余额的金额，
// 供退款前置校验判断「余额是否足够」（与事务 A 内的扣款保持一致）。amount 为本次实际退款金额。
type RefundCreditHook func(ctx context.Context, o *model.Order, amount money.Amount) (money.Amount, error)

type hooks struct {
	mu           sync.RWMutex
	paidTx       []namedHook[PaidTxHook]
	paidAfter    []namedHook[PaidAfterHook]
	refundTx     []namedHook[RefundTxHook]
	routed       []namedHook[RoutedHook]
	refundBefore []namedHook[RefundBeforeHook]
	refundPrep   []namedHook[RefundPrepareTxHook]
	refundCredit []namedHook[RefundCreditHook]
	refundFail   []namedHook[RefundFailTxHook]
}

type namedHook[T any] struct {
	name string
	fn   T
}

// OnPaidTx 注册入账事务内钩子；name 用于日志定位。
func (s *Service) OnPaidTx(name string, fn PaidTxHook) {
	s.hooks.mu.Lock()
	defer s.hooks.mu.Unlock()
	s.hooks.paidTx = append(s.hooks.paidTx, namedHook[PaidTxHook]{name, fn})
}

// OnPaidAfter 注册入账提交后的钩子。
func (s *Service) OnPaidAfter(name string, fn PaidAfterHook) {
	s.hooks.mu.Lock()
	defer s.hooks.mu.Unlock()
	s.hooks.paidAfter = append(s.hooks.paidAfter, namedHook[PaidAfterHook]{name, fn})
}

// OnRefundTx 注册退款成功事务内钩子。
func (s *Service) OnRefundTx(name string, fn RefundTxHook) {
	s.hooks.mu.Lock()
	defer s.hooks.mu.Unlock()
	s.hooks.refundTx = append(s.hooks.refundTx, namedHook[RefundTxHook]{name, fn})
}

func (s *Service) runPaidTx(ctx context.Context, tx pgx.Tx, o *model.Order) error {
	s.hooks.mu.RLock()
	list := s.hooks.paidTx
	s.hooks.mu.RUnlock()
	for _, h := range list {
		if err := h.fn(ctx, tx, o); err != nil {
			s.d.Logger.ErrorContext(ctx, "trade: 入账钩子失败，本次入账回滚", "hook", h.name, "trade_no", o.TradeNo, "err", err)
			return err
		}
	}
	return nil
}

func (s *Service) runPaidAfter(ctx context.Context, o *model.Order) {
	s.hooks.mu.RLock()
	list := s.hooks.paidAfter
	s.hooks.mu.RUnlock()
	for _, h := range list {
		func() {
			defer func() {
				if r := recover(); r != nil {
					s.d.Logger.ErrorContext(ctx, "trade: 入账后钩子异常", "hook", h.name, "trade_no", o.TradeNo, "panic", r)
				}
			}()
			h.fn(ctx, o)
		}()
	}
}

func (s *Service) runRefundTx(ctx context.Context, tx pgx.Tx, o *model.Order, rf *model.Refund) error {
	s.hooks.mu.RLock()
	list := s.hooks.refundTx
	s.hooks.mu.RUnlock()
	for _, h := range list {
		if err := h.fn(ctx, tx, o, rf); err != nil {
			s.d.Logger.ErrorContext(ctx, "trade: 退款钩子失败，本次退款确认回滚", "hook", h.name, "refund_no", rf.RefundNo, "err", err)
			return err
		}
	}
	return nil
}

// OnRefundTxFirst 注册退款成功事务内钩子，排在已注册的退款成功钩子之前执行（追加的钩子点）。
//
// 用于「先锁自身数据行、再锁商户行」的钩子（分账：分账单 → 商户）。退款成功事务的加锁顺序因此固定为
// 订单 → 分账单 → 商户，与分账各操作的「分账单 → 商户」一致；若排在会锁商户行的钩子（邀请返利冲回）之后，
// 就成了「订单 → 商户 → 分账单」，与分账操作交叉等待会死锁。
func (s *Service) OnRefundTxFirst(name string, fn RefundTxHook) {
	s.hooks.mu.Lock()
	defer s.hooks.mu.Unlock()
	s.hooks.refundTx = append([]namedHook[RefundTxHook]{{name, fn}}, s.hooks.refundTx...)
}

// OnRouted 注册选路完成钩子（追加的钩子点，见 RoutedHook）。
func (s *Service) OnRouted(name string, fn RoutedHook) {
	s.hooks.mu.Lock()
	defer s.hooks.mu.Unlock()
	s.hooks.routed = append(s.hooks.routed, namedHook[RoutedHook]{name, fn})
}

// OnRefundBefore 注册退款前置钩子（追加的钩子点，见 RefundBeforeHook）。
func (s *Service) OnRefundBefore(name string, fn RefundBeforeHook) {
	s.hooks.mu.Lock()
	defer s.hooks.mu.Unlock()
	s.hooks.refundBefore = append(s.hooks.refundBefore, namedHook[RefundBeforeHook]{name, fn})
}

// runRouted 依次执行选路完成钩子并合并它们返回的扩展信息；没有钩子或都不追加时返回 nil。
func (s *Service) runRouted(ctx context.Context, o *model.Order, ch *model.Channel) map[string]any {
	s.hooks.mu.RLock()
	list := s.hooks.routed
	s.hooks.mu.RUnlock()
	var out map[string]any
	for _, h := range list {
		for k, v := range h.fn(ctx, o, ch) {
			if out == nil {
				out = map[string]any{}
			}
			out[k] = v
		}
	}
	return out
}

// OnRefundPrepareTx 注册事务 A 内的退款准备钩子（追加的钩子点，见 RefundPrepareTxHook）。
func (s *Service) OnRefundPrepareTx(name string, fn RefundPrepareTxHook) {
	s.hooks.mu.Lock()
	defer s.hooks.mu.Unlock()
	s.hooks.refundPrep = append(s.hooks.refundPrep, namedHook[RefundPrepareTxHook]{name, fn})
}

// OnRefundCredit 注册退款余额估算钩子（追加的钩子点，见 RefundCreditHook）。
func (s *Service) OnRefundCredit(name string, fn RefundCreditHook) {
	s.hooks.mu.Lock()
	defer s.hooks.mu.Unlock()
	s.hooks.refundCredit = append(s.hooks.refundCredit, namedHook[RefundCreditHook]{name, fn})
}

func (s *Service) hasRefundBefore() bool {
	s.hooks.mu.RLock()
	defer s.hooks.mu.RUnlock()
	return len(s.hooks.refundBefore) > 0
}

// runRefundBefore 依次执行前置钩子。某个钩子失败时，先撤销已成功的钩子（逆序调用 undo）再返回错误。
// 成功时返回合并后的 undo（逆序调用全部钩子的 undo），没有需要撤销的动作时为 nil。
func (s *Service) runRefundBefore(ctx context.Context, o *model.Order, amount money.Amount) (func(context.Context), error) {
	s.hooks.mu.RLock()
	list := s.hooks.refundBefore
	s.hooks.mu.RUnlock()
	var undos []func(context.Context)
	undoAll := func(ctx context.Context) {
		for i := len(undos) - 1; i >= 0; i-- {
			undos[i](ctx)
		}
	}
	for _, h := range list {
		undo, err := h.fn(ctx, o, amount)
		if err != nil {
			if _, ok := model.AsBizError(err); !ok {
				s.d.Logger.ErrorContext(ctx, "trade: 退款前置钩子失败，本次退款未发起", "hook", h.name, "trade_no", o.TradeNo, "err", err)
			}
			undoAll(ctx)
			return nil, err
		}
		if undo != nil {
			undos = append(undos, undo)
		}
	}
	if len(undos) == 0 {
		return nil, nil
	}
	return undoAll, nil
}

// OnRefundFailTx 注册退款失败补偿事务内钩子（追加的钩子点，见 RefundFailTxHook）。
func (s *Service) OnRefundFailTx(name string, fn RefundFailTxHook) {
	s.hooks.mu.Lock()
	defer s.hooks.mu.Unlock()
	s.hooks.refundFail = append(s.hooks.refundFail, namedHook[RefundFailTxHook]{name, fn})
}

func (s *Service) runRefundFailTx(ctx context.Context, tx pgx.Tx, o *model.Order, rf *model.Refund) error {
	s.hooks.mu.RLock()
	list := s.hooks.refundFail
	s.hooks.mu.RUnlock()
	for _, h := range list {
		if err := h.fn(ctx, tx, o, rf); err != nil {
			s.d.Logger.ErrorContext(ctx, "trade: 退款失败钩子出错，本次补偿回滚", "hook", h.name, "refund_no", rf.RefundNo, "err", err)
			return err
		}
	}
	return nil
}

func (s *Service) runRefundPrepareTx(ctx context.Context, tx pgx.Tx, o *model.Order, amount money.Amount, refundNo string) error {
	s.hooks.mu.RLock()
	list := s.hooks.refundPrep
	s.hooks.mu.RUnlock()
	for _, h := range list {
		if err := h.fn(ctx, tx, o, amount, refundNo); err != nil {
			if _, ok := model.AsBizError(err); !ok {
				s.d.Logger.ErrorContext(ctx, "trade: 退款准备钩子失败，本次退款未发起", "hook", h.name, "trade_no", o.TradeNo, "err", err)
			}
			return err
		}
	}
	return nil
}

func (s *Service) runRefundCredit(ctx context.Context, o *model.Order, amount money.Amount) (money.Amount, error) {
	s.hooks.mu.RLock()
	list := s.hooks.refundCredit
	s.hooks.mu.RUnlock()
	var total money.Amount
	for _, h := range list {
		v, err := h.fn(ctx, o, amount)
		if err != nil {
			return 0, err
		}
		if v > 0 {
			total += v
		}
	}
	return total, nil
}
