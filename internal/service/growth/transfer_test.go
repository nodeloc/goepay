package growth_test

import (
	"strings"
	"testing"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/growth"
	"github.com/nodeloc/goepay/internal/service/sysconf"
)

func openTransfer(e *env, extra map[string]string) {
	kv := map[string]string{
		sysconf.KeyInnerTransferOpen: "1", sysconf.KeyInnerTransferMin: "1.00", sysconf.KeyInnerTransferMax: "0",
		sysconf.KeyInnerTransferDayLimit: "0", sysconf.KeyInnerTransferRateBP: "1.00",
	}
	for k, v := range extra {
		kv[k] = v
	}
	e.conf(kv)
}

func TestTransferBasic(t *testing.T) {
	e := newEnv(t)
	openTransfer(e, nil)
	a, b := e.merchant(), e.merchant()
	e.give(a.ID, 10000)

	tr, replayed, err := e.g.Transfer(e.ctx, growth.TransferInput{FromID: a.ID, ToID: b.ID, Amount: 1000, RequestID: rid("t"), Remark: "货款", IP: "192.0.2.1"})
	if err != nil || replayed {
		t.Fatalf("转账失败：%v replayed=%v", err, replayed)
	}
	if tr.Fee != 10 {
		t.Fatalf("手续费应为 0.10，实际 %s", tr.Fee)
	}
	if got := e.balance(a.ID); got != 10000-1000-10 {
		t.Fatalf("付款方余额 %s", got)
	}
	if got := e.balance(b.ID); got != 1000 {
		t.Fatalf("收款方余额 %s", got)
	}
	if n := len(e.records(a.ID, model.BalInnerTransferOut)); n != 1 {
		t.Fatalf("转出流水 %d 条", n)
	}
	if n := len(e.records(a.ID, model.BalInnerTransferFee)); n != 1 {
		t.Fatalf("手续费流水 %d 条", n)
	}
	in := e.records(b.ID, model.BalInnerTransferIn)
	if len(in) != 1 || in[0].TradeNo != tr.TransferNo {
		t.Fatalf("转入流水不对：%+v", in)
	}
	e.verify(a.ID, b.ID)

	// 双方都能看到这笔转账，第三方看不到
	if _, err := e.g.TransferOf(e.ctx, b.ID, tr.TransferNo); err != nil {
		t.Fatal(err)
	}
	c := e.merchant()
	_, err = e.g.TransferOf(e.ctx, c.ID, tr.TransferNo)
	wantStatus(t, err, 404)

	// 免手续费
	e.conf(map[string]string{sysconf.KeyInnerTransferRateBP: "0"})
	tr2, _, err := e.g.Transfer(e.ctx, growth.TransferInput{FromID: a.ID, ToID: b.ID, Amount: 100, RequestID: rid("t")})
	if err != nil || tr2.Fee != 0 {
		t.Fatalf("免手续费转账：%v %+v", err, tr2)
	}
	if n := len(e.records(a.ID, model.BalInnerTransferFee)); n != 1 {
		t.Fatalf("手续费为 0 时不应写流水，实际 %d 条", n)
	}
	e.verify(a.ID, b.ID)
}

func TestTransferRules(t *testing.T) {
	e := newEnv(t)
	a, b := e.merchant(), e.merchant()
	e.give(a.ID, 100000)

	_, _, err := e.g.Transfer(e.ctx, growth.TransferInput{FromID: a.ID, ToID: b.ID, Amount: 100, RequestID: rid("t")})
	wantBiz(t, err, model.CodeFeatureClosed)

	openTransfer(e, map[string]string{
		sysconf.KeyInnerTransferMin: "5.00", sysconf.KeyInnerTransferMax: "100.00", sysconf.KeyInnerTransferDayLimit: "150.00",
	})
	do := func(from, to int64, amount money.Amount) error {
		_, _, err := e.g.Transfer(e.ctx, growth.TransferInput{FromID: from, ToID: to, Amount: amount, RequestID: rid("t")})
		return err
	}
	wantBiz(t, do(a.ID, b.ID, 499), model.CodeLimitExceeded)
	wantBiz(t, do(a.ID, b.ID, 10001), model.CodeLimitExceeded)
	if err := do(a.ID, b.ID, 10000); err != nil {
		t.Fatal(err)
	}
	wantBiz(t, do(a.ID, b.ID, 5001), model.CodeLimitExceeded) // 日累计 100 + 50.01 > 150
	if err := do(a.ID, b.ID, 5000); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, do(a.ID, a.ID, 1000), 422)      // 给自己转
	wantStatus(t, do(a.ID, 999999999, 1000), 404) // 收款方不存在
	poor := e.merchant()
	e.give(poor.ID, 1000)
	wantBiz(t, do(poor.ID, a.ID, 1000), model.CodeInsufficientBalance) // 余额不足（含手续费）
	_, _, err = e.g.Transfer(e.ctx, growth.TransferInput{FromID: a.ID, ToID: b.ID, Amount: 1000, RequestID: "short"})
	wantStatus(t, err, 400)

	// 收款方被停用：与不存在一样
	banned := e.merchant(func(m *model.Merchant) { m.Status = model.MerchantBanned })
	wantStatus(t, do(b.ID, banned.ID, 1000), 404)
	e.verify(a.ID, b.ID)
}

func TestTransferBlockedByGate(t *testing.T) {
	e := newEnv(t)
	openTransfer(e, map[string]string{sysconf.KeyInnerTransferRateBP: "0"})
	a, b := e.merchant(), e.merchant()
	e.give(a.ID, 10000)
	// 未实名禁止结算：转出被拒，转入不受影响
	e.conf(map[string]string{sysconf.KeyRealnameOpen: "1", sysconf.KeyRealnameRequireSettle: "1"})
	_, _, err := e.g.Transfer(e.ctx, growth.TransferInput{FromID: a.ID, ToID: b.ID, Amount: 100, RequestID: rid("t")})
	wantBiz(t, err, model.CodeRealnameNeeded)
	if _, err := e.g.ExemptRealname(e.ctx, a.ID, "老商户", "tester"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.g.Transfer(e.ctx, growth.TransferInput{FromID: a.ID, ToID: b.ID, Amount: 100, RequestID: rid("t")}); err != nil {
		t.Fatalf("实名后应可转出：%v", err)
	}
}

// 回归（安全审查）：管理员手动关闭结算（settle_status=0）的商户不能借站内转账把钱转走；转入不受影响。
func TestTransferBlockedBySettleClosed(t *testing.T) {
	e := newEnv(t)
	openTransfer(e, map[string]string{sysconf.KeyInnerTransferRateBP: "0"})
	closed := e.merchant(func(m *model.Merchant) { m.SettleStatus = model.StatusOff })
	b := e.merchant()
	e.give(closed.ID, 10000)
	e.give(b.ID, 10000)
	_, _, err := e.g.Transfer(e.ctx, growth.TransferInput{FromID: closed.ID, ToID: b.ID, Amount: 100, RequestID: rid("t")})
	wantStatus(t, err, 422)
	if e.balance(closed.ID) != 10000 {
		t.Fatalf("转出被拒后余额不应变化：%s", e.balance(closed.ID))
	}
	if _, _, err := e.g.Transfer(e.ctx, growth.TransferInput{FromID: b.ID, ToID: closed.ID, Amount: 100, RequestID: rid("t")}); err != nil {
		t.Fatalf("转入不受影响：%v", err)
	}
	if err := e.g.CheckOutflow(e.ctx, e.a.Pool, closed.ID); err == nil {
		t.Fatal("CheckOutflow 应拒绝结算已关闭的商户")
	}
	if err := e.g.CheckOutflow(e.ctx, e.a.Pool, b.ID); err != nil {
		t.Fatalf("CheckOutflow: %v", err)
	}
}

func TestTransferIdempotent(t *testing.T) {
	e := newEnv(t)
	openTransfer(e, nil)
	a, b := e.merchant(), e.merchant()
	e.give(a.ID, 100000)
	key := rid("same")

	// 并发重复提交同一请求编号：只转一次
	const n = 12
	nos := make([]string, n)
	errs := parallel(n, func(i int) error {
		tr, _, err := e.g.Transfer(bg(), growth.TransferInput{FromID: a.ID, ToID: b.ID, Amount: 1000, RequestID: key})
		if err == nil {
			nos[i] = tr.TransferNo
		}
		return err
	})
	for i, err := range errs {
		if err != nil {
			// 极端情况下可能遇到「请求正在处理」，但不应该有其它错误
			if be, ok := model.AsBizError(err); !ok || be.HTTPStatus != 409 {
				t.Fatalf("第 %d 个请求：%v", i, err)
			}
		}
	}
	if got := count(t, e, `SELECT count(*) FROM inner_transfers WHERE from_id = $1`, a.ID); got != 1 {
		t.Fatalf("应只有 1 笔转账，实际 %d", got)
	}
	for _, no := range nos {
		if no != "" && no != nos[firstOK(errs)] {
			t.Fatalf("重放应返回同一单号")
		}
	}
	if got := e.balance(b.ID); got != 1000 {
		t.Fatalf("收款方余额 %s", got)
	}
	// 同一编号、不同金额：409
	_, _, err := e.g.Transfer(e.ctx, growth.TransferInput{FromID: a.ID, ToID: b.ID, Amount: 2000, RequestID: key})
	wantBiz(t, err, model.CodeRequestReplay)
	// 不同付款方用同样的编号互不影响
	e.give(b.ID, 5000)
	if _, replayed, err := e.g.Transfer(e.ctx, growth.TransferInput{FromID: b.ID, ToID: a.ID, Amount: 1000, RequestID: key}); err != nil || replayed {
		t.Fatalf("另一付款方：%v replayed=%v", err, replayed)
	}
	e.verify(a.ID, b.ID)
}

func firstOK(errs []error) int {
	for i, err := range errs {
		if err == nil {
			return i
		}
	}
	return 0
}

// 双向并发互转：固定加锁顺序保证不死锁；余额守恒且不为负。
func TestTransferConcurrentNoDeadlock(t *testing.T) {
	e := newEnv(t)
	openTransfer(e, map[string]string{sysconf.KeyInnerTransferRateBP: "0"})
	ms := []*model.Merchant{e.merchant(), e.merchant(), e.merchant()}
	for _, m := range ms {
		e.give(m.ID, 5000)
	}
	const n = 60
	errs := parallel(n, func(i int) error {
		from, to := ms[i%3], ms[(i+1+i/3%2)%3]
		if from.ID == to.ID {
			to = ms[(i+2)%3]
		}
		_, _, err := e.g.Transfer(bg(), growth.TransferInput{FromID: from.ID, ToID: to.ID, Amount: 700, RequestID: rid("c")})
		return err
	})
	for _, err := range errs {
		if err == nil {
			continue
		}
		if be, ok := model.AsBizError(err); !ok || be.Code != model.CodeInsufficientBalance {
			t.Fatalf("意外错误（可能死锁）：%v", err)
		}
	}
	if okCount(errs) == 0 {
		t.Fatal("没有任何一笔转账成功")
	}
	var total money.Amount
	for _, m := range ms {
		b := e.balance(m.ID)
		if b < 0 {
			t.Fatalf("商户 %d 余额为负：%s", m.ID, b)
		}
		total += b
	}
	if total != 15000 {
		t.Fatalf("余额总和应守恒为 150.00，实际 %s", total)
	}
	e.verify(ms[0].ID, ms[1].ID, ms[2].ID)
}

func TestLookupPayee(t *testing.T) {
	e := newEnv(t)
	openTransfer(e, nil)
	phone := "13800138000"
	a := e.merchant()
	b := e.merchant(func(m *model.Merchant) { m.Phone = &phone; m.SettleName = "张三丰" })

	for _, acct := range []string{idStr(b.ID), *b.Email, phone} {
		p, err := e.g.LookupPayee(e.ctx, a.ID, acct)
		if err != nil {
			t.Fatalf("按 %q 查找：%v", acct, err)
		}
		if p.ID != b.ID || p.Name != "**丰" || strings.Contains(p.Account, *b.Email) || !strings.Contains(p.Account, "*") {
			t.Fatalf("收款方信息未遮挡：%+v", p)
		}
	}
	_, err := e.g.LookupPayee(e.ctx, a.ID, "nobody@example.com")
	wantStatus(t, err, 404)
	_, err = e.g.LookupPayee(e.ctx, a.ID, idStr(a.ID))
	wantStatus(t, err, 422)

	// 有实名时优先展示实名姓名
	e.conf(map[string]string{sysconf.KeyRealnameOpen: "1"})
	app, err := e.g.SubmitRealname(e.ctx, growth.RealnameInput{MerchantID: b.ID, Kind: model.RealnamePersonal, Name: "李四", IDNo: testIDNo})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.g.ApproveRealname(e.ctx, app.ID, "tester"); err != nil {
		t.Fatal(err)
	}
	p, err := e.g.LookupPayee(e.ctx, a.ID, idStr(b.ID))
	if err != nil || p.Name != "*四" {
		t.Fatalf("实名姓名遮挡：%+v %v", p, err)
	}
}
