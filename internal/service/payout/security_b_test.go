package payout_test

import (
	"strings"
	"testing"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
)

// 回归（安全审查 B7b）：商户自己发起的代付（API / 商户后台）与结算、站内转账一样是「余额离开本商户」，
// 必须受结算开关与系统门禁（未实名 / 保证金未缴足）约束，并且每次发起都实时判断。
// 修复前代付只看 transfer_enabled：管理员关闭了商户的结算（风控处置）之后，开通了代付的商户仍可以把余额付出去；
// 门禁规则刚生效、后台对账任务还没把 transfer_enabled 关掉的窗口里也一样。
func TestMerchantTransferRespectsSettleGate(t *testing.T) {
	e := setup(t)
	ch := testutil.NewChannel(t, e.a.Pool)
	e.openTransfer()
	m := e.transferMerchant()
	e.give(m.ID, 100000)
	bal := e.balance(m.ID)
	rejected := func(source int16, want string) {
		t.Helper()
		in := e.input(m, ch, "payee@example.com", 10000)
		in.Source = source
		_, err := e.a.Payout.CreateTransfer(e.ctx, in)
		be, ok := model.AsBizError(err)
		if !ok || !strings.Contains(be.Msg, want) {
			t.Fatalf("应被拒绝（%s）：%v", want, err)
		}
		if e.balance(m.ID) != bal {
			t.Fatal("被拒绝的代付不应扣款")
		}
	}
	accepted := func(source int16) {
		t.Helper()
		in := e.input(m, ch, "payee@example.com", 10000)
		in.Source = source
		tr, err := e.a.Payout.CreateTransfer(e.ctx, in)
		if err != nil || tr.Status != model.TransferSuccess {
			t.Fatalf("代付应成功：%v %+v", err, tr)
		}
		bal = e.balance(m.ID)
	}
	accepted(model.TransferSourceAPI)

	// 管理员关闭了商户的结算：API 与商户后台发起的代付都被拒绝
	if _, err := store.MerchantUpdate(e.ctx, e.a.Pool, m.ID, store.Fields{"settle_status": model.StatusOff}); err != nil {
		t.Fatal(err)
	}
	rejected(model.TransferSourceAPI, "结算功能已关闭")
	rejected(model.TransferSourceMerchant, "结算功能已关闭")
	// 管理后台代商户发起的代付是平台的决定，不受限制
	accepted(model.TransferSourceAdmin)
	if _, err := store.MerchantUpdate(e.ctx, e.a.Pool, m.ID, store.Fields{"settle_status": model.StatusOn}); err != nil {
		t.Fatal(err)
	}
	accepted(model.TransferSourceMerchant)

	// 门禁规则刚生效（未实名不能结算），对账任务还没有跑：transfer_enabled 仍是开的，但代付已经被实时拦下
	e.conf(map[string]string{sysconf.KeyRealnameOpen: "1", sysconf.KeyRealnameRequireSettle: "1"})
	if cur, err := store.MerchantGet(e.ctx, e.a.Pool, m.ID); err != nil || !cur.TransferEnabled || cur.SettleStatus != model.StatusOn {
		t.Fatalf("测试前提不成立：对账之前开关应仍为打开：%+v %v", cur, err)
	}
	in := e.input(m, ch, "payee@example.com", 10000)
	if _, err := e.a.Payout.CreateTransfer(e.ctx, in); err == nil || err.Error() != model.ErrRealnameNeeded.Error() {
		t.Fatalf("未实名的商户应被门禁拦下：%v", err)
	}
	if e.balance(m.ID) != bal {
		t.Fatal("被门禁拦下的代付不应扣款")
	}
	accepted(model.TransferSourceAdmin)
	// 规则关闭后恢复
	e.conf(map[string]string{sysconf.KeyRealnameOpen: "0"})
	accepted(model.TransferSourceAPI)
	e.verify(m.ID)
}
