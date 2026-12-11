package testutil

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/store"
)

// LedgerProblems 检查复式账本与业务表是否一致，返回发现的问题（空表示一致）：
// 全部分录借贷相等、每张凭证平衡、待查明款项为 0（没有未映射的业务类型），
// 以及商户可用余额 / 保证金 / 冻结款、结算与代付在途、分账待付与业务表一致。
func LedgerProblems(ctx context.Context, q db.Querier) ([]string, error) {
	var out []string
	dr, cr, err := store.LedgerTotals(ctx, q)
	if err != nil {
		return nil, err
	}
	if dr != cr {
		out = append(out, fmt.Sprintf("全部分录借方 %s ≠ 贷方 %s", dr, cr))
	}
	bad, err := store.LedgerBadEntries(ctx, q, 0, 0, 20)
	if err != nil {
		return nil, err
	}
	for _, id := range bad {
		out = append(out, fmt.Sprintf("凭证 %d 不平衡", id))
	}
	diffs, err := store.LedgerExpectedDiffs(ctx, q, 50)
	if err != nil {
		return nil, err
	}
	for _, d := range diffs {
		out = append(out, fmt.Sprintf("%s（%s）：业务表 %s，账本 %s", d.Code, d.Name, d.Expected, d.Actual))
	}
	a, err := store.LedgerAccountByCode(ctx, q, model.AcctSuspense)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	if a != nil {
		d, c, err := store.LedgerAccountBalance(ctx, q, a.ID)
		if err != nil {
			return nil, err
		}
		if d != c {
			out = append(out, fmt.Sprintf("待查明款项余额 %s（有业务类型没有映射科目）", d-c))
		}
	}
	return out, nil
}

// AssertLedger 断言复式账本与业务表一致（见 LedgerProblems）。资金类测试在结束前调用。
// tolerate 列出允许与业务表不一致的科目代码（如人工待重新分账时的 PS:PAYABLE）。
func AssertLedger(t testing.TB, q db.Querier, tolerate ...string) {
	t.Helper()
	all, err := LedgerProblems(context.Background(), q)
	if err != nil {
		t.Fatalf("核对账本失败：%v", err)
	}
	var ps []string
next:
	for _, p := range all {
		for _, code := range tolerate {
			if strings.HasPrefix(p, code+"（") {
				continue next
			}
		}
		ps = append(ps, p)
	}
	if len(ps) > 0 {
		t.Fatalf("账本与业务表不一致：\n  %s", strings.Join(ps, "\n  "))
	}
}
