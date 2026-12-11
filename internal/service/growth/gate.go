package growth

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
)

// 功能门禁：把「未实名 / 保证金未缴足」的限制落实到商户已有的开关上，交易、结算、代付的主流程不需要任何改动。
//
//	规则（系统设置）                         关闭的开关
//	realname_require_pay                      收款 pay_status
//	realname_require_settle                   结算 settle_status、代付 transfer_enabled
//	deposit_require_settle                    结算 settle_status、代付 transfer_enabled
//
// 命中规则的商户，对应开关被置为关闭并在 merchant_gates 记一行；条件解除（实名通过、保证金缴足、规则关闭）后，
// 只有记过账的开关会被恢复，管理员手动关闭的开关不受影响。规则生效期间管理员手动打开被门禁关掉的开关，
// 会在下一轮对账时再次被关闭。
//
// 触发时机：实名审核 / 撤销 / 豁免、保证金变动、商户注册之后立即对该商户对账；
// 后台任务 growth_gate 每分钟全量对账一次，覆盖「修改系统设置」「后台新增商户」「订单收入把保证金补足」等情况。

func (s *Service) gateRules(ctx context.Context) map[int16]store.GateRule {
	c := s.d.Conf
	realname := c.GetBool(ctx, sysconf.KeyRealnameOpen)
	deposit := s.depositOpen(ctx) && c.GetBool(ctx, sysconf.KeyDepositRequireSettle)
	def := int64(c.GetAmount(ctx, sysconf.KeyDepositDefaultRequired))
	settle := store.GateRule{
		Realname: realname && c.GetBool(ctx, sysconf.KeyRealnameRequireSettle),
		Deposit:  deposit, DepositRequired: def,
	}
	return map[int16]store.GateRule{
		model.GatePay:      {Realname: realname && c.GetBool(ctx, sysconf.KeyRealnameRequirePay)},
		model.GateSettle:   settle,
		model.GateTransfer: settle,
	}
}

var gateKinds = []int16{model.GatePay, model.GateSettle, model.GateTransfer}

// gateBatch 是全量对账时每种开关每轮最多处理的商户数（处理不完的留给下一轮）。
const gateBatch = 500

// ReconcileGates 让商户的收款 / 结算 / 代付开关与门禁规则一致，返回发生变化的开关数。
// merchantID 为 0 表示全量对账。幂等，可并发执行：每个商户在独立事务内锁行后重新判断。
func (s *Service) ReconcileGates(ctx context.Context, merchantID int64) (int, error) {
	rules := s.gateRules(ctx)
	if merchantID == 0 {
		active := false
		for _, r := range rules {
			active = active || r.Realname || r.Deposit
		}
		if !active {
			// 没有任何规则生效：只有还存在待恢复的门禁记录时才需要继续
			n, err := store.GateCount(ctx, s.d.Pool)
			if err != nil || n == 0 {
				return 0, err
			}
		}
	}
	changed := 0
	var firstErr error
	for _, kind := range gateKinds {
		rule := rules[kind]
		ids, err := store.GateCandidates(ctx, s.d.Pool, kind, rule, merchantID, gateBatch)
		if err != nil {
			return changed, err
		}
		for _, id := range ids {
			var flipped bool
			// 每个商户一个短事务，同一时刻只持有一个商户行锁，不会与转账等多商户事务形成死锁
			err := db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
				var err error
				flipped, err = store.GateApply(ctx, tx, kind, rule, id)
				return err
			})
			if err != nil {
				s.d.Logger.ErrorContext(ctx, "growth: 门禁对账失败", "merchant_id", id, "kind", kind, "err", err)
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			if flipped {
				changed++
				s.invalidate(ctx, id)
				s.auditSystem(ctx, ActionGateChange, idStr(id), map[string]any{"kind": kind})
			}
		}
	}
	return changed, firstErr
}

// reconcileAfter 在某个商户的实名 / 保证金状态变化后立即对账；失败只记日志，后台任务会兜底。
func (s *Service) reconcileAfter(ctx context.Context, merchantID int64) {
	if _, err := s.ReconcileGates(context.WithoutCancel(ctx), merchantID); err != nil {
		s.d.Logger.WarnContext(ctx, "growth: 门禁对账失败，稍后由任务重试", "merchant_id", merchantID, "err", err)
	}
}

// errSettleClosed 表示商户的结算开关已关闭（管理员手动关闭或系统门禁关闭），资金不能离开本商户。
var errSettleClosed = model.Rejected("该商户的结算功能已关闭，暂不能转出资金")

// CheckOutflow 检查商户的资金能否离开本商户（站内转账转出、商户自建分账接收方的分账等）：
// 商户状态正常、结算开关打开（管理员手动关闭也算关闭），且没有被系统门禁（未实名 / 保证金未缴足）限制。
// 余额是否为负由调用方按各自的金额判断。
func (s *Service) CheckOutflow(ctx context.Context, q db.Querier, merchantID int64) error {
	m, err := store.MerchantGet(ctx, q, merchantID)
	if err != nil {
		return err
	}
	if m.Status != model.MerchantNormal {
		return model.Rejected("当前账号状态不允许转出资金")
	}
	if err := s.checkOutflowGate(ctx, q, merchantID); err != nil {
		return err
	}
	if m.SettleStatus != model.StatusOn {
		return errSettleClosed
	}
	return nil
}

// checkOutflowGate 检查商户的结算是否被系统门禁关掉：门禁记录在、或规则当前命中都算。
// 管理员手动关闭的结算开关由调用方另行检查（站内转账见 transfer.go，其它见 CheckOutflow）。
func (s *Service) checkOutflowGate(ctx context.Context, q db.Querier, merchantID int64) error {
	gates, err := store.GatesOfMerchant(ctx, q, merchantID)
	if err != nil {
		return err
	}
	reason := ""
	for _, g := range gates {
		if g.Kind == model.GateSettle {
			reason = g.Reason
		}
	}
	if reason == "" {
		// 规则刚生效、对账任务还没跑到这个商户时，按规则实时判断
		rule := s.gateRules(ctx)[model.GateSettle]
		if !rule.Realname && !rule.Deposit {
			return nil
		}
		var need []string
		if rule.Realname {
			ok, err := store.RealnameApproved(ctx, q, merchantID)
			if err != nil {
				return err
			}
			if ok == nil {
				need = append(need, model.GateReasonRealname)
			}
		}
		if rule.Deposit {
			d, err := store.DepositGet(ctx, q, merchantID)
			if err != nil {
				return err
			}
			if shortfallOf(d, money.Amount(rule.DepositRequired)) > 0 {
				need = append(need, model.GateReasonDeposit)
			}
		}
		reason = strings.Join(need, ",")
	}
	switch {
	case reason == "":
		return nil
	case strings.Contains(reason, model.GateReasonRealname):
		return model.ErrRealnameNeeded
	default:
		return model.Rejected("保证金未缴足，暂不能转出资金")
	}
}

// Gates 返回商户当前被系统规则关掉的开关。
func (s *Service) Gates(ctx context.Context, merchantID int64) ([]model.MerchantGate, error) {
	return store.GatesOfMerchant(ctx, s.d.Pool, merchantID)
}
