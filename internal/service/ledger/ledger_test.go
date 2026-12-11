package ledger_test

import (
	"context"
	"errors"
	"math/rand"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/ledger"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
)

func setup(t *testing.T) (*ledger.Service, *pgxpool.Pool, context.Context) {
	t.Helper()
	pool := testutil.NewDB(t)
	return ledger.New(ledger.Deps{Pool: pool}), pool, testutil.Ctx(t)
}

func balance(t *testing.T, pool *pgxpool.Pool, id int64) money.Amount {
	t.Helper()
	m, err := store.MerchantGet(context.Background(), pool, id)
	if err != nil {
		t.Fatal(err)
	}
	return m.Balance
}

func TestChangeBasics(t *testing.T) {
	l, pool, ctx := setup(t)
	m := testutil.NewMerchant(t, pool)

	rec, err := l.ChangeAuto(ctx, ledger.ChangeInput{MerchantID: m.ID, Direction: model.DirIncome, Amount: 1000, BizType: model.BalOrderIncome, TradeNo: "T1", Remark: "订单收入"})
	if err != nil {
		t.Fatal(err)
	}
	if rec.ID == 0 || rec.BalanceBefore != 0 || rec.BalanceAfter != 1000 || rec.Direction != model.DirIncome || rec.TradeNo != "T1" || rec.Remark != "订单收入" {
		t.Fatalf("流水不符：%+v", rec)
	}
	rec, err = l.ChangeAuto(ctx, ledger.ChangeInput{MerchantID: m.ID, Direction: model.DirExpense, Amount: 300, BizType: model.BalRefund, TradeNo: "R1"})
	if err != nil || rec.BalanceBefore != 1000 || rec.BalanceAfter != 700 {
		t.Fatalf("%+v %v", rec, err)
	}
	if balance(t, pool, m.ID) != 700 {
		t.Fatalf("余额 %v", balance(t, pool, m.ID))
	}
	if b, err := l.Balance(ctx, m.ID); err != nil || b != 700 {
		t.Fatalf("Balance=%v %v", b, err)
	}

	// 余额不足：返回业务错误，余额与流水都不变
	_, err = l.ChangeAuto(ctx, ledger.ChangeInput{MerchantID: m.ID, Direction: model.DirExpense, Amount: 701, BizType: model.BalSettle})
	if !errors.Is(err, model.ErrInsufficientBalance) {
		t.Fatalf("应返回余额不足：%v", err)
	}
	if be, ok := model.AsBizError(err); !ok || be.HTTPStatus != 422 {
		t.Fatalf("应为 422 业务错误：%v", err)
	}
	// 恰好扣到 0 可以
	if _, err := l.ChangeAuto(ctx, ledger.ChangeInput{MerchantID: m.ID, Direction: model.DirExpense, Amount: 700, BizType: model.BalSettle}); err != nil {
		t.Fatal(err)
	}
	// AllowNegative：允许透支
	rec, err = l.ChangeAuto(ctx, ledger.ChangeInput{MerchantID: m.ID, Direction: model.DirExpense, Amount: 50, BizType: model.BalOrderFee, AllowNegative: true})
	if err != nil || rec.BalanceAfter != -50 {
		t.Fatalf("%+v %v", rec, err)
	}
	if balance(t, pool, m.ID) != -50 {
		t.Fatal("余额应为 -0.50")
	}
	recs, _ := store.BalanceRecordsOfMerchant(ctx, pool, m.ID)
	if len(recs) != 4 {
		t.Fatalf("失败的变更不应留下流水：%d", len(recs))
	}
	if err := l.Verify(ctx, pool, m.ID); err != nil {
		t.Fatal(err)
	}
}

func TestChangeValidation(t *testing.T) {
	l, pool, ctx := setup(t)
	m := testutil.NewMerchant(t, pool)

	// 金额为 0：不记账
	rec, err := l.ChangeAuto(ctx, ledger.ChangeInput{MerchantID: m.ID, Direction: model.DirIncome, Amount: 0, BizType: model.BalOrderIncome})
	if err != nil || rec != nil {
		t.Fatalf("金额 0 应返回 (nil, nil)：%+v %v", rec, err)
	}
	bad := []ledger.ChangeInput{
		{MerchantID: m.ID, Direction: model.DirIncome, Amount: -1, BizType: model.BalAdjust},
		{MerchantID: m.ID, Direction: 0, Amount: 1, BizType: model.BalAdjust},
		{MerchantID: m.ID, Direction: 3, Amount: 1, BizType: model.BalAdjust},
		{MerchantID: m.ID, Direction: model.DirIncome, Amount: 1},
	}
	for i, in := range bad {
		if _, err := l.ChangeAuto(ctx, in); err == nil {
			t.Errorf("第 %d 个非法入参应报错", i)
		} else if _, isBiz := model.AsBizError(err); isBiz {
			t.Errorf("第 %d 个：编程错误不应包装成可展示的业务错误：%v", i, err)
		}
	}
	if _, err := l.Change(ctx, nil, ledger.ChangeInput{MerchantID: m.ID, Direction: model.DirIncome, Amount: 1, BizType: model.BalAdjust}); err == nil {
		t.Error("不在事务内应报错")
	}
	_, err = l.ChangeAuto(ctx, ledger.ChangeInput{MerchantID: 987654, Direction: model.DirIncome, Amount: 1, BizType: model.BalAdjust})
	if be, ok := model.AsBizError(err); !ok || be.HTTPStatus != 404 {
		t.Errorf("商户不存在应为 404：%v", err)
	}
	if _, err := l.Balance(ctx, 987654); err == nil {
		t.Error("商户不存在")
	}
	if n, _ := store.BalanceRecordsOfMerchant(ctx, pool, m.ID); len(n) != 0 || balance(t, pool, m.ID) != 0 {
		t.Fatal("非法调用不应产生任何变更")
	}
}

// 余额变更与业务写入同事务：外层回滚则余额与流水一起回滚。
func TestChangeRollsBackWithOuterTx(t *testing.T) {
	l, pool, ctx := setup(t)
	m := testutil.NewMerchant(t, pool)
	boom := errors.New("业务后续步骤失败")
	err := db.InTx(ctx, pool, func(tx pgx.Tx) error {
		rec, err := l.Change(ctx, tx, ledger.ChangeInput{MerchantID: m.ID, Direction: model.DirIncome, Amount: 500, BizType: model.BalRecharge})
		if err != nil || rec.BalanceAfter != 500 {
			t.Errorf("%+v %v", rec, err)
		}
		// 同一事务内连续变更：第二次能看到第一次的结果
		rec, err = l.Change(ctx, tx, ledger.ChangeInput{MerchantID: m.ID, Direction: model.DirExpense, Amount: 200, BizType: model.BalTransfer})
		if err != nil || rec.BalanceBefore != 500 || rec.BalanceAfter != 300 {
			t.Errorf("%+v %v", rec, err)
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatal(err)
	}
	if recs, _ := store.BalanceRecordsOfMerchant(ctx, pool, m.ID); len(recs) != 0 || balance(t, pool, m.ID) != 0 {
		t.Fatal("外层事务回滚后不应留下余额变更")
	}
}

// 并发：多个 goroutine 对同一商户同时加减，最终余额 = 成功变更的代数和，流水逐行首尾相接，余额从不为负。
func TestConcurrentChanges(t *testing.T) {
	l, pool, ctx := setup(t)
	m := testutil.NewMerchant(t, pool)
	other := testutil.NewMerchant(t, pool) // 另一商户同时变更，互不影响

	if _, err := l.ChangeAuto(ctx, ledger.ChangeInput{MerchantID: m.ID, Direction: model.DirIncome, Amount: 5000, BizType: model.BalRecharge}); err != nil {
		t.Fatal(err)
	}

	const workers, perWorker = 16, 40
	var expected atomic.Int64
	expected.Store(5000)
	var okCount, insufficient atomic.Int64
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(seed int64) {
			defer wg.Done()
			rng := rand.New(rand.NewSource(seed))
			for i := 0; i < perWorker; i++ {
				amt := money.Amount(rng.Intn(900) + 1)
				in := ledger.ChangeInput{MerchantID: m.ID, Amount: amt, TradeNo: "C" + testutil.NewNo()}
				if rng.Intn(100) < 45 {
					in.Direction, in.BizType = model.DirIncome, model.BalOrderIncome
				} else {
					in.Direction, in.BizType = model.DirExpense, model.BalRefund
				}
				_, err := l.ChangeAuto(ctx, in)
				switch {
				case err == nil:
					okCount.Add(1)
					if in.Direction == model.DirIncome {
						expected.Add(int64(amt))
					} else {
						expected.Add(-int64(amt))
					}
				case errors.Is(err, model.ErrInsufficientBalance):
					insufficient.Add(1)
				default:
					t.Errorf("意外错误：%v", err)
				}
				if i%10 == 0 {
					_, _ = l.ChangeAuto(ctx, ledger.ChangeInput{MerchantID: other.ID, Direction: model.DirIncome, Amount: 1, BizType: model.BalAdjust})
				}
			}
		}(int64(w) + 1)
	}
	wg.Wait()

	got := balance(t, pool, m.ID)
	if int64(got) != expected.Load() {
		t.Fatalf("最终余额 %s，期望 %s", got, money.Amount(expected.Load()))
	}
	recs, err := store.BalanceRecordsOfMerchant(ctx, pool, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(recs)) != okCount.Load()+1 {
		t.Fatalf("流水条数 %d，成功变更 %d(+1 初始充值)", len(recs), okCount.Load())
	}
	// 逐行自洽
	var prev money.Amount
	for i, r := range recs {
		if r.BalanceBefore != prev {
			t.Fatalf("第 %d 条流水(id=%d) 不衔接：before=%s，上一条 after=%s", i, r.ID, r.BalanceBefore, prev)
		}
		want := r.BalanceBefore + r.Amount
		if r.Direction == model.DirExpense {
			want = r.BalanceBefore - r.Amount
		}
		if r.BalanceAfter != want {
			t.Fatalf("第 %d 条流水前后余额与金额不符：%+v", i, r)
		}
		if r.BalanceAfter < 0 {
			t.Fatalf("余额不应为负：%+v", r)
		}
		prev = r.BalanceAfter
	}
	if prev != got {
		t.Fatalf("最后一条流水的余额 %s 与商户余额 %s 不一致", prev, got)
	}
	if err := l.Verify(ctx, pool, m.ID); err != nil {
		t.Fatal(err)
	}
	if err := l.Verify(ctx, pool, other.ID); err != nil {
		t.Fatal(err)
	}
	if balance(t, pool, other.ID) != workers*4 {
		t.Fatalf("另一商户余额 %s", balance(t, pool, other.ID))
	}
	if insufficient.Load() == 0 {
		t.Log("本次运行没有触发余额不足分支（随机性所致）")
	}
	t.Logf("成功 %d 次，余额不足 %d 次，最终余额 %s", okCount.Load(), insufficient.Load(), got)
}

// 并发扣款不会超扣：余额 100，50 个 goroutine 各扣 30，只能成功 3 次。
func TestConcurrentExpenseNeverOverdraws(t *testing.T) {
	l, pool, ctx := setup(t)
	m := testutil.NewMerchant(t, pool)
	if _, err := l.ChangeAuto(ctx, ledger.ChangeInput{MerchantID: m.ID, Direction: model.DirIncome, Amount: 100, BizType: model.BalRecharge}); err != nil {
		t.Fatal(err)
	}
	var ok, rejected atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := l.ChangeAuto(ctx, ledger.ChangeInput{MerchantID: m.ID, Direction: model.DirExpense, Amount: 30, BizType: model.BalTransfer})
			switch {
			case err == nil:
				ok.Add(1)
			case errors.Is(err, model.ErrInsufficientBalance):
				rejected.Add(1)
			default:
				t.Errorf("意外错误：%v", err)
			}
		}()
	}
	wg.Wait()
	if ok.Load() != 3 || rejected.Load() != 47 || balance(t, pool, m.ID) != 10 {
		t.Fatalf("成功 %d 拒绝 %d 余额 %s", ok.Load(), rejected.Load(), balance(t, pool, m.ID))
	}
	if err := l.Verify(ctx, pool, m.ID); err != nil {
		t.Fatal(err)
	}
}

func TestVerifyDetectsTampering(t *testing.T) {
	l, pool, ctx := setup(t)
	m := testutil.NewMerchant(t, pool)
	for i := 0; i < 3; i++ {
		if _, err := l.ChangeAuto(ctx, ledger.ChangeInput{MerchantID: m.ID, Direction: model.DirIncome, Amount: 100, BizType: model.BalRecharge}); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Verify(ctx, pool, m.ID); err != nil {
		t.Fatal(err)
	}
	// 绕过账本直接改余额（模拟 bug）：必须被发现
	if _, err := pool.Exec(ctx, `UPDATE merchants SET balance = balance + 1 WHERE id = $1`, m.ID); err != nil {
		t.Fatal(err)
	}
	if err := l.Verify(ctx, pool, m.ID); err == nil || !strings.Contains(err.Error(), "不一致") {
		t.Fatalf("应发现余额与流水不一致：%v", err)
	}
	_, _ = pool.Exec(ctx, `UPDATE merchants SET balance = balance - 1 WHERE id = $1`, m.ID)
	// 篡改中间一条流水
	if _, err := pool.Exec(ctx, `UPDATE balance_records SET balance_after = balance_after + 5 WHERE id = (SELECT min(id) FROM balance_records WHERE merchant_id = $1)`, m.ID); err != nil {
		t.Fatal(err)
	}
	if err := l.Verify(ctx, pool, m.ID); err == nil {
		t.Fatal("应发现流水被篡改")
	}
}
