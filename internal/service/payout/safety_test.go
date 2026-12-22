package payout_test

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
)

func lostTransfer(*channel.TransferRequest) (*channel.TransferResult, error) {
	return nil, errors.New("测试：应答丢失")
}

func notFoundQuery(*channel.TransferRequest) (*channel.TransferResult, error) {
	return &channel.TransferResult{Status: channel.StatusProcessing, NotFound: true, Msg: "查无此单"}, nil
}

func (e *env) flakyChannel() *model.Channel {
	return testutil.NewChannel(e.t, e.a.Pool, func(c *model.Channel) { c.Plugin = "flaky_test" })
}

// backdate 把代付单的创建时间改到一小时前（强制作废要求请求已不在途中）。
func (e *env) backdate(bizNo string) {
	e.t.Helper()
	if _, err := e.a.Pool.Exec(e.ctx, `UPDATE transfers SET created_at = created_at - interval '1 hour' WHERE biz_no = $1`, bizNo); err != nil {
		e.t.Fatal(err)
	}
}

// 修复前失败：自动选择与默认通道会选中商户直清通道，用某个商户自己的上游账户替平台付款。
func TestTransferRequiresPlatformChannel(t *testing.T) {
	e := setup(t)
	e.openTransfer()
	m := e.transferMerchant()
	e.give(m.ID, 100000)
	direct := testutil.NewChannel(t, e.a.Pool, func(c *model.Channel) { c.Mode = model.ChannelModeDirect })
	in := e.input(m, direct, "payee@example.com", 10000)

	reject := func(what string) {
		t.Helper()
		_, err := e.a.Payout.CreateTransfer(e.ctx, in)
		wantBiz(t, err, 422)
		if what != "" && !strings.Contains(err.Error(), what) {
			t.Fatalf("应说明原因：%v", err)
		}
	}
	reject("直清") // 显式指定
	in.ChannelID = 0
	reject("没有可用的代付通道") // 自动选择
	e.conf(map[string]string{sysconf.KeyTransferChannelAlipay: fmt.Sprint(direct.ID)})
	reject("直清") // 系统设置的默认通道
	if list, err := e.a.Payout.TransferChannels(e.ctx); err != nil || len(list) != 0 {
		t.Fatalf("代付通道列表不应包含直清通道：%+v %v", list, err)
	}

	e.conf(map[string]string{sysconf.KeyTransferChannelAlipay: "0"})
	plat := testutil.NewChannel(t, e.a.Pool)
	tr, err := e.a.Payout.CreateTransfer(e.ctx, in)
	if err != nil || tr.ChannelID != plat.ID {
		t.Fatalf("应跳过直清通道选平台通道：%+v %v", tr, err)
	}
	if e.balance(m.ID) != 100000-10100 {
		t.Fatalf("余额 %s", e.balance(m.ID))
	}
	e.verify(m.ID)
}

// 修复前失败：上游返回的收款确认凭据被丢弃，收款人没法确认收款。
func TestTransferKeepsConfirmPackage(t *testing.T) {
	e := setup(t)
	e.openTransfer()
	m := e.transferMerchant()
	e.give(m.ID, 100000)
	st := channel.StatusProcessing
	flaky.set(func(*channel.TransferRequest) (*channel.TransferResult, error) {
		return &channel.TransferResult{Status: channel.StatusProcessing, APIOrderNo: "B1", Package: "pkg-1"}, nil
	}, func(*channel.TransferRequest) (*channel.TransferResult, error) {
		return &channel.TransferResult{Status: st}, nil // 查询不再返回凭据
	})
	tr, err := e.a.Payout.CreateTransfer(e.ctx, e.input(m, e.flakyChannel(), "openid-1", 10000))
	if err != nil || tr.Status != model.TransferProcessing || tr.ConfirmPackage != "pkg-1" {
		t.Fatalf("%+v %v", tr, err)
	}
	if tr, err = e.a.Payout.SyncTransfer(e.ctx, tr.BizNo); err != nil || tr.ConfirmPackage != "pkg-1" {
		t.Fatalf("查询没有返回凭据时应保留原来的：%+v %v", tr, err)
	}
	st = channel.StatusSuccess
	if tr, err = e.a.Payout.SyncTransfer(e.ctx, tr.BizNo); err != nil || tr.Status != model.TransferSuccess || tr.ConfirmPackage != "" {
		t.Fatalf("到账后凭据应清空：%+v %v", tr, err)
	}
	e.verify(m.ID)
}

// 修复前失败：作废不查上游，等待收款人确认（或已付款）的转账被作废、退款，随后仍可能付出去——同一笔钱付两次。
func TestFailTransferChecksUpstream(t *testing.T) {
	e := setup(t)
	e.openTransfer()
	m := e.transferMerchant()
	e.give(m.ID, 100000)
	fl := e.flakyChannel()
	mk := func(query func(*channel.TransferRequest) (*channel.TransferResult, error)) string {
		t.Helper()
		flaky.set(lostTransfer, query)
		tr, err := e.a.Payout.CreateTransfer(e.ctx, e.input(m, fl, "payee@example.com", 10000))
		if err != nil || tr.Status != model.TransferProcessing {
			t.Fatalf("%+v %v", tr, err)
		}
		return tr.BizNo
	}
	result := func(s channel.RefundStatus) func(*channel.TransferRequest) (*channel.TransferResult, error) {
		return func(*channel.TransferRequest) (*channel.TransferResult, error) {
			return &channel.TransferResult{Status: s, Msg: "上游说明"}, nil
		}
	}
	refused := func(no string, force bool, status int16) {
		t.Helper()
		before := e.balance(m.ID)
		_, err := e.a.Payout.FailTransfer(e.ctx, no, "核实未出款", force)
		wantBiz(t, err, 409)
		got, _ := e.a.Payout.GetTransfer(e.ctx, 0, no)
		if got.Status != status || e.balance(m.ID) != before {
			t.Fatalf("状态 %d 余额 %s → %s", got.Status, before, e.balance(m.ID))
		}
	}

	// 上游仍在处理（等待收款人确认）：force 也不能作废
	no := mk(result(channel.StatusProcessing))
	e.backdate(no)
	refused(no, false, model.TransferProcessing)
	refused(no, true, model.TransferProcessing)
	// 上游已付款：收敛为成功
	flaky.set(lostTransfer, result(channel.StatusSuccess))
	refused(no, true, model.TransferSuccess)
	if e.balance(m.ID) != 89900 {
		t.Fatalf("已付款的不应退回：%s", e.balance(m.ID))
	}

	// 上游已关单：直接收敛为失败并退回
	no = mk(result(channel.StatusFailed))
	got, err := e.a.Payout.FailTransfer(e.ctx, no, "核实未出款", false)
	if err != nil || got.Status != model.TransferFailed || e.balance(m.ID) != 89900 {
		t.Fatalf("%+v %v 余额 %s", got, err, e.balance(m.ID))
	}

	// 查不到 / 查询失败：默认拒绝，核实后可强制作废；刚创建的请求可能仍在途中，不能强制
	for _, q := range []func(*channel.TransferRequest) (*channel.TransferResult, error){
		notFoundQuery,
		func(*channel.TransferRequest) (*channel.TransferResult, error) { return nil, errors.New("超时") },
		func(*channel.TransferRequest) (*channel.TransferResult, error) { return nil, channel.ErrNotSupported },
	} {
		no = mk(q)
		refused(no, true, model.TransferProcessing) // 刚创建
		e.backdate(no)
		refused(no, false, model.TransferProcessing)
		got, err = e.a.Payout.FailTransfer(e.ctx, no, "核实未出款", true)
		if err != nil || got.Status != model.TransferFailed || got.Result != "核实未出款" || e.balance(m.ID) != 89900 {
			t.Fatalf("%+v %v 余额 %s", got, err, e.balance(m.ID))
		}
	}
	e.verify(m.ID)
}

// 修复前失败：已归入批次（文件可能已导出、正在线下付款）的结算单还能在线打款，付两次。
func TestPaySettleRefusesBatched(t *testing.T) {
	e := setup(t)
	ch := testutil.NewChannel(t, e.a.Pool)
	m := testutil.NewMerchant(t, e.a.Pool)
	e.give(m.ID, 100000)
	st, err := e.a.Payout.AdminCreateSettle(e.ctx, m.ID, 10000)
	if err != nil {
		t.Fatal(err)
	}
	b, err := e.a.Payout.CreateBatch(e.ctx, 0)
	if err != nil || b.Count != 1 {
		t.Fatalf("%+v %v", b, err)
	}
	_, _, err = e.a.Payout.PaySettle(e.ctx, st.ID, ch.ID)
	wantBiz(t, err, 422)
	if _, total, _ := store.TransferList(e.ctx, e.a.Pool, store.TransferFilter{Account: st.Account}, store.Page{}); total != 0 {
		t.Fatalf("不应产生代付单：%d", total)
	}
	if got, _ := store.SettlementGet(e.ctx, e.a.Pool, st.ID); got.Status != model.SettlePending {
		t.Fatalf("%+v", got)
	}
	e.verify(m.ID)
}

// 归批与在线打款同时进行：结算单要么在线付款、要么进入批次，不会两者都有。
func TestPaySettleBatchRace(t *testing.T) {
	e := setup(t)
	ch := testutil.NewChannel(t, e.a.Pool)
	m := testutil.NewMerchant(t, e.a.Pool)
	e.give(m.ID, 1000000)
	for range 10 {
		st, err := e.a.Payout.AdminCreateSettle(e.ctx, m.ID, 1000)
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		var payErr error
		wg.Add(2)
		go func() { defer wg.Done(); _, _, payErr = e.a.Payout.PaySettle(e.ctx, st.ID, ch.ID) }()
		go func() { defer wg.Done(); _, _ = e.a.Payout.CreateBatch(e.ctx, 0) }()
		wg.Wait()
		got, _ := store.SettlementGet(e.ctx, e.a.Pool, st.ID)
		if (payErr == nil) == (got.BatchNo != "") {
			t.Fatalf("打款错误 %v，批次 %q", payErr, got.BatchNo)
		}
	}
	e.verify(m.ID)
}

// 修复前失败：每轮总是按创建时间取最早的一批，一个卡住的通道积压超过名额后，其它通道的代付永远得不到查询，
// 任务却仍显示成功。
func TestSyncPendingRotatesAndIsolatesChannels(t *testing.T) {
	e := setup(t)
	stuck, ok := e.flakyChannel(), testutil.NewChannel(t, e.a.Pool)
	var mu sync.Mutex
	seen := map[string]int{}
	flaky.set(nil, func(req *channel.TransferRequest) (*channel.TransferResult, error) {
		mu.Lock()
		seen[req.BizNo]++
		mu.Unlock()
		return nil, errors.New("超时")
	})
	old := func(d time.Duration) func(*model.Transfer) {
		return func(x *model.Transfer) { x.CreatedAt = time.Now().Add(-d); x.CostAmount = 0 }
	}
	for i := range 8 {
		testutil.NewTransfer(t, e.a.Pool, 0, stuck.ID, 100, old(48*time.Hour+time.Duration(i)*time.Minute))
	}
	good := testutil.NewTransfer(t, e.a.Pool, 0, ok.ID, 100, old(time.Hour), func(x *model.Transfer) { x.Account = "pending@example.com" })

	st, err := e.a.Payout.SyncPending(e.ctx, time.Minute, 4)
	if err != nil || st.Checked != 4 || st.Success != 1 || st.Errors != 3 || st.Pending != 3 {
		t.Fatalf("%+v %v", st, err)
	}
	if got, _ := e.a.Payout.GetTransfer(e.ctx, 0, good.BizNo); got.Status != model.TransferSuccess {
		t.Fatalf("正常通道的代付应在第一轮就查到结果：%+v", got)
	}
	// 之后各轮轮转到其余单据；连续出错 3 次后本轮放弃这个通道
	st, err = e.a.Payout.SyncPending(e.ctx, time.Minute, 100)
	if err != nil || st.Checked != 3 || st.Errors != 3 || st.Skipped != 5 {
		t.Fatalf("%+v %v", st, err)
	}
	if st, _ = e.a.Payout.SyncPending(e.ctx, time.Minute, 100); st.Checked != 3 {
		t.Fatalf("%+v", st)
	}
	if len(seen) != 8 {
		t.Fatalf("8 笔都应轮到，实际 %d 笔：%v", len(seen), seen)
	}
}
