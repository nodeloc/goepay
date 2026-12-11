package ledger

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/store"
)

// 对账发现的问题种类（model.LedgerProblem.Kind）。
const (
	ProblemGlobal   = "global"   // 全局借贷不等
	ProblemEntry    = "entry"    // 单张凭证不平衡 / 分录引用了不存在的科目
	ProblemAccount  = "account"  // 由业务表决定余额的科目与业务表不一致（商户可用余额、保证金、冻结款、在途）
	ProblemRecord   = "record"   // 余额流水不衔接
	ProblemRollup   = "rollup"   // 日结与分录重算不一致
	ProblemSuspense = "suspense" // 待查明款项有余额（有业务类型没有映射科目）
	ProblemWarn     = "warn"     // 提示，不算对账失败
)

// 单次对账每类问题最多列出的条数。
const maxProblems = 50

// Reconcile 执行一次对账并记录结果（ledger_verify 任务与后台「立即对账」共用）：
//
//  1. 全部分录借方合计 = 贷方合计；
//  2. 上次对账之后的每张凭证借贷平衡、至少两行、金额与分录一致，分录引用的科目存在；
//  3. 每个商户 M:{id}:AVAIL = merchants.balance，M:{id}:DEPOSIT = 保证金余额，M:{id}:FROZEN = 冻结订单款；
//     结算 / 代付在途与业务单据一致；分账待付与分账单预扣不一致时只提示（人工重新分账的款项会造成差额）；
//  4. 上次对账之后的余额流水首尾衔接，有新流水的商户最后一条的变更后余额 = 当前余额（即 Verify 的增量版）；
//  5. 最近 3 个已日结的业务日，日结发生额 = 分录重算；
//  6. 待查明款项（SUS:UNMAPPED）余额为 0。
//
// 读取在同一个可重复读快照里进行，与并发的入账互不影响。trigger 为 job / admin，operator 为管理员用户名。
func (s *Service) Reconcile(ctx context.Context, trigger, operator string) (*model.LedgerCheck, error) {
	s.verifyMu.Lock()
	defer s.verifyMu.Unlock()
	start := time.Now()
	prev, err := store.LedgerCheckLatest(ctx, s.d.Pool)
	if err != nil {
		return nil, err
	}
	var afterEntry, afterRecord int64
	if prev != nil {
		afterEntry, afterRecord = prev.LastEntryID, prev.LastRecordID
	}
	c := &model.LedgerCheck{Trigger: trigger, Operator: operator, CreatedAt: s.d.Now()}
	var problems []model.LedgerProblem
	add := func(p model.LedgerProblem) { problems = append(problems, p) }

	err = db.InTxOpts(ctx, s.d.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		// 1. 全局借贷
		dr, cr, err := store.LedgerTotals(ctx, tx)
		if err != nil {
			return err
		}
		c.TotalDebit, c.TotalCredit = dr, cr
		if dr != cr {
			add(model.LedgerProblem{Kind: ProblemGlobal, Msg: fmt.Sprintf("全部分录借方合计 %s 元，贷方合计 %s 元，不相等", dr, cr)})
		}

		// 2. 新凭证逐张核对
		n, maxEntry, err := store.LedgerEntryRange(ctx, tx, afterEntry)
		if err != nil {
			return err
		}
		c.Entries, c.LastEntryID = n, maxEntry
		bad, err := store.LedgerBadEntries(ctx, tx, afterEntry, maxProblems)
		if err != nil {
			return err
		}
		for _, id := range bad {
			add(model.LedgerProblem{Kind: ProblemEntry, EntryID: id, Msg: fmt.Sprintf("凭证 %d 借贷不平衡或分录不足两行", id)})
		}
		orphans, err := store.LedgerOrphanLines(ctx, tx, afterEntry, maxProblems)
		if err != nil {
			return err
		}
		for _, id := range orphans {
			add(model.LedgerProblem{Kind: ProblemEntry, Msg: fmt.Sprintf("分录 %d 引用了不存在的科目", id)})
		}
		if len(bad) > 0 || len(orphans) > 0 {
			c.LastEntryID = afterEntry // 有问题的凭证下次仍要报出
		}

		// 3. 由业务表决定余额的科目
		diffs, err := store.LedgerExpectedDiffs(ctx, tx, maxProblems*4)
		if err != nil {
			return err
		}
		for _, d := range diffs {
			p := model.LedgerProblem{Kind: ProblemAccount, MerchantID: d.MerchantID, Account: d.Code,
				Msg: fmt.Sprintf("%s：业务表应为 %s 元，账本为 %s 元", d.Name, d.Expected, d.Actual)}
			if d.Code == model.AcctPSPayable {
				p.Kind = ProblemWarn
				p.Msg = fmt.Sprintf("分账待付：分账单预扣合计 %s 元，账本为 %s 元（退款未完成时冲回的分账回退款需人工重新分账）", d.Expected, d.Actual)
			}
			add(p)
		}
		if c.Merchants, err = store.MerchantCount(ctx, tx); err != nil {
			return err
		}

		// 4. 余额流水衔接（增量）
		gaps, maxRecord, err := store.BalanceRecordGaps(ctx, tx, afterRecord, maxProblems)
		if err != nil {
			return err
		}
		c.LastRecordID = maxRecord
		for _, g := range gaps {
			add(model.LedgerProblem{Kind: ProblemRecord, MerchantID: g.MerchantID,
				Msg: fmt.Sprintf("商户 %d 的余额流水 %d：%s", g.MerchantID, g.RecordID, g.Msg)})
		}
		if len(gaps) > 0 {
			c.LastRecordID = afterRecord
		}

		// 5. 日结
		w, err := store.LedgerRolledThrough(ctx, tx)
		if err != nil {
			return err
		}
		if !w.IsZero() {
			ms, err := store.LedgerRollupMismatch(ctx, tx, w.AddDays(-2), w, maxProblems)
			if err != nil {
				return err
			}
			for _, m := range ms {
				add(model.LedgerProblem{Kind: ProblemRollup,
					Msg: fmt.Sprintf("科目 %d 在 %s 的日结发生额与分录不一致，请在总账页重新日结", m.AccountID, m.Day)})
			}
		}

		// 6. 待查明款项
		if a, err := store.LedgerAccountByCode(ctx, tx, model.AcctSuspense); err == nil {
			d, cr, err := store.LedgerAccountBalance(ctx, tx, a.ID)
			if err != nil {
				return err
			}
			if d != cr {
				add(model.LedgerProblem{Kind: ProblemSuspense, Account: model.AcctSuspense,
					Msg: fmt.Sprintf("待查明款项余额为 %s 元：有余额变动的业务类型没有映射会计科目", d-cr)})
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("ledger: 对账失败：%w", err)
	}
	c.OK = true
	for _, p := range problems {
		if p.Kind != ProblemWarn {
			c.OK = false
		}
	}
	if problems == nil {
		problems = []model.LedgerProblem{}
	}
	if c.Problems, err = json.Marshal(problems); err != nil {
		return nil, err
	}
	c.DurationMS = int(time.Since(start).Milliseconds())
	if err := store.LedgerCheckInsert(ctx, s.d.Pool, c); err != nil {
		return nil, err
	}
	if !c.OK {
		s.d.Logger.ErrorContext(ctx, "ledger: 对账发现不一致", "check_id", c.ID, "problems", len(problems))
		if s.alert != nil {
			s.alert(ctx, c)
		}
	}
	return c, nil
}

// ProblemCount 返回对账结果中不含提示的问题数。
func ProblemCount(c *model.LedgerCheck) int {
	var ps []model.LedgerProblem
	_ = json.Unmarshal(c.Problems, &ps)
	n := 0
	for _, p := range ps {
		if p.Kind != ProblemWarn {
			n++
		}
	}
	return n
}

// Summary 返回一次对账结果的简短说明（通知用）。
func Summary(c *model.LedgerCheck) string {
	if c.OK {
		return "对账通过"
	}
	var ps []model.LedgerProblem
	_ = json.Unmarshal(c.Problems, &ps)
	for _, p := range ps {
		if p.Kind != ProblemWarn {
			return "发现 " + strconv.Itoa(ProblemCount(c)) + " 处不一致，例如：" + p.Msg
		}
	}
	return "发现不一致"
}
