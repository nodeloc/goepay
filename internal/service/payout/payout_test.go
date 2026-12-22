package payout_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/app"
	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/mock"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/ledger"
	"github.com/nodeloc/goepay/internal/service/payout"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
	"github.com/nodeloc/goepay/internal/testutil/apptest"
)

// ---------------------------------------------------------------- 测试用插件

// flakyPlugin 是可编程的代付插件：用来模拟「结果未知」「请求未发出」等 mock 通道覆盖不到的分支。
type flakyPlugin struct {
	mu        sync.Mutex
	transfer  func(*channel.TransferRequest) (*channel.TransferResult, error)
	query     func(*channel.TransferRequest) (*channel.TransferResult, error)
	transfers atomic.Int64
}

func (p *flakyPlugin) Info() channel.Info {
	return channel.Info{Name: "flaky_test", Title: "可编程测试插件", PayTypes: []string{"alipay"}, TransTypes: []string{"alipay", "bank"}}
}
func (p *flakyPlugin) Submit(context.Context, *channel.PayRequest) (*channel.PayResult, error) {
	return nil, channel.ErrNotSupported
}
func (p *flakyPlugin) Notify(context.Context, *channel.NotifyRequest) (*channel.NotifyResult, error) {
	return nil, channel.ErrNotSupported
}
func (p *flakyPlugin) Transfer(_ context.Context, req *channel.TransferRequest) (*channel.TransferResult, error) {
	p.transfers.Add(1)
	p.mu.Lock()
	fn := p.transfer
	p.mu.Unlock()
	return fn(req)
}
func (p *flakyPlugin) TransferQuery(_ context.Context, req *channel.TransferRequest) (*channel.TransferResult, error) {
	p.mu.Lock()
	fn := p.query
	p.mu.Unlock()
	return fn(req)
}
func (p *flakyPlugin) Balance(context.Context, *channel.Channel) (money.Amount, error) {
	return 0, channel.ErrNotSupported
}
func (p *flakyPlugin) set(transfer, query func(*channel.TransferRequest) (*channel.TransferResult, error)) {
	p.mu.Lock()
	p.transfer, p.query = transfer, query
	p.mu.Unlock()
}

var (
	pluginOnce sync.Once
	flaky      = &flakyPlugin{}
)

// 通道注册表是进程级的：本包的全部测试共用一次注册。
func registerPlugins() {
	pluginOnce.Do(func() {
		if _, ok := channel.Get("mock"); !ok {
			channel.Register(mock.New(channel.Deps{}))
		}
		channel.Register(flaky)
	})
}

// ---------------------------------------------------------------- 助手

type env struct {
	t   *testing.T
	a   *app.App
	ctx context.Context
}

func setup(t *testing.T) *env {
	t.Helper()
	registerPlugins()
	return &env{t: t, a: apptest.New(t), ctx: testutil.Ctx(t)}
}

func (e *env) conf(kv map[string]string) {
	e.t.Helper()
	if err := e.a.Conf.SetMany(e.ctx, kv); err != nil {
		e.t.Fatalf("保存配置失败：%v", err)
	}
}

func (e *env) give(merchantID int64, amount money.Amount) {
	e.t.Helper()
	if _, err := e.a.Ledger.ChangeAuto(e.ctx, ledger.ChangeInput{
		MerchantID: merchantID, Direction: model.DirIncome, Amount: amount, BizType: model.BalAdjust, Remark: "测试入金",
	}); err != nil {
		e.t.Fatalf("入金失败：%v", err)
	}
}

func (e *env) balance(merchantID int64) money.Amount {
	e.t.Helper()
	m, err := store.MerchantGet(e.ctx, e.a.Pool, merchantID)
	if err != nil {
		e.t.Fatal(err)
	}
	return m.Balance
}

// verify 校验账本自洽：流水首尾相接且与当前余额一致。
func (e *env) verify(merchantID int64) {
	e.t.Helper()
	if err := e.a.Ledger.Verify(e.ctx, e.a.Pool, merchantID); err != nil {
		e.t.Fatalf("账本不自洽：%v", err)
	}
	testutil.AssertLedger(e.t, e.a.Pool)
}

func (e *env) records(merchantID int64, biz string) []model.BalanceRecord {
	e.t.Helper()
	all, err := store.BalanceRecordsOfMerchant(e.ctx, e.a.Pool, merchantID)
	if err != nil {
		e.t.Fatal(err)
	}
	var out []model.BalanceRecord
	for _, r := range all {
		if r.BizType == biz {
			out = append(out, r)
		}
	}
	return out
}

func (e *env) transferMerchant() *model.Merchant {
	return testutil.NewMerchant(e.t, e.a.Pool, func(m *model.Merchant) { m.TransferEnabled = true })
}

func wantBiz(t *testing.T, err error, status int) {
	t.Helper()
	be, ok := model.AsBizError(err)
	if !ok || be.HTTPStatus != status {
		t.Fatalf("期望 HTTP %d 的业务错误，得到 %v", status, err)
	}
}

// ---------------------------------------------------------------- 结算

func TestApplySettleRules(t *testing.T) {
	e := setup(t)
	m := testutil.NewMerchant(t, e.a.Pool)
	e.give(m.ID, 100000) // 1000.00

	// 默认关闭结算
	_, err := e.a.Payout.ApplySettle(e.ctx, m.ID, 0)
	wantBiz(t, err, 422)

	e.conf(map[string]string{
		sysconf.KeySettleOpen: "2", sysconf.KeySettleMinAmount: "100.00",
		sysconf.KeySettleRateBP: "1.00", sysconf.KeySettleFeeMin: "2.00", sysconf.KeySettleFeeMax: "5.00",
	})

	// 低于门槛
	_, err = e.a.Payout.ApplySettle(e.ctx, m.ID, 5000)
	wantBiz(t, err, 422)
	// 超过余额
	_, err = e.a.Payout.ApplySettle(e.ctx, m.ID, 100001)
	if !errors.Is(err, model.ErrInsufficientBalance) {
		t.Fatalf("超额应返回余额不足：%v", err)
	}
	if e.balance(m.ID) != 100000 || len(e.records(m.ID, model.BalSettle)) != 0 {
		t.Fatal("被拒绝的申请不应改动余额")
	}

	// 150.00 × 1% = 1.50 < 下限 2.00 → 手续费 2.00
	st, err := e.a.Payout.ApplySettle(e.ctx, m.ID, 15000)
	if err != nil {
		t.Fatal(err)
	}
	if st.Amount != 15000 || st.Fee != 200 || st.RealAmount != 14800 || st.Status != model.SettlePending || st.Auto ||
		st.Account != m.SettleAccount || st.SettleType != m.SettleType {
		t.Fatalf("结算单不符：%+v", st)
	}
	if e.balance(m.ID) != 85000 {
		t.Fatalf("余额应为 850.00，实际 %s", e.balance(m.ID))
	}
	recs := e.records(m.ID, model.BalSettle)
	if len(recs) != 1 || recs[0].Amount != 15000 || recs[0].TradeNo != payout.SettleNo(st.ID) || recs[0].Direction != model.DirExpense {
		t.Fatalf("结算流水不符：%+v", recs)
	}

	// amount=0 结算全部余额：850.00 × 1% = 8.50 > 上限 5.00 → 5.00
	st, err = e.a.Payout.ApplySettle(e.ctx, m.ID, 0)
	if err != nil || st.Amount != 85000 || st.Fee != 500 || st.RealAmount != 84500 {
		t.Fatalf("%+v %v", st, err)
	}
	if e.balance(m.ID) != 0 {
		t.Fatalf("余额应清零：%s", e.balance(m.ID))
	}
	_, err = e.a.Payout.ApplySettle(e.ctx, m.ID, 0)
	wantBiz(t, err, 422)
	e.verify(m.ID)

	// 未填结算账号 / 结算被关闭 / 收款方式不被允许
	noAcc := testutil.NewMerchant(t, e.a.Pool, func(m *model.Merchant) { m.SettleAccount = "" })
	e.give(noAcc.ID, 50000)
	_, err = e.a.Payout.ApplySettle(e.ctx, noAcc.ID, 0)
	wantBiz(t, err, 422)
	off := testutil.NewMerchant(t, e.a.Pool, func(m *model.Merchant) { m.SettleStatus = model.StatusOff })
	e.give(off.ID, 50000)
	_, err = e.a.Payout.ApplySettle(e.ctx, off.ID, 0)
	wantBiz(t, err, 422)
	qq := testutil.NewMerchant(t, e.a.Pool, func(m *model.Merchant) { m.SettleType = model.SettleQQ })
	e.give(qq.ID, 50000)
	_, err = e.a.Payout.ApplySettle(e.ctx, qq.ID, 0) // 默认只允许 1,2,4
	wantBiz(t, err, 422)
	for _, id := range []int64{noAcc.ID, off.ID, qq.ID} {
		if e.balance(id) != 50000 {
			t.Fatalf("商户 %d 的余额不应变化", id)
		}
	}
	_, err = e.a.Payout.ApplySettle(e.ctx, 99999999, 0)
	wantBiz(t, err, 404)

	// 试算
	q, err := e.a.Payout.SettleQuote(e.ctx, off.ID, 0)
	if err != nil || q.CanApply || q.Reason == "" || q.Balance != 50000 || !q.ManualOpen {
		t.Fatalf("%+v %v", q, err)
	}
	ok := testutil.NewMerchant(t, e.a.Pool)
	e.give(ok.ID, 30000)
	q, err = e.a.Payout.SettleQuote(e.ctx, ok.ID, 0)
	if err != nil || !q.CanApply || q.Amount != 30000 || q.Fee != 300 || q.RealAmount != 29700 {
		t.Fatalf("%+v %v", q, err)
	}
	if e.balance(ok.ID) != 30000 {
		t.Fatal("试算不应改动余额")
	}
}

func TestGroupSettingsOverride(t *testing.T) {
	e := setup(t)
	e.conf(map[string]string{sysconf.KeySettleOpen: "2", sysconf.KeySettleMinAmount: "100.00", sysconf.KeySettleRateBP: "1.00"})
	g := testutil.NewGroup(t, e.a.Pool, func(g *model.MerchantGroup) {
		g.Settings = []byte(`{"settle_rate_bp":"0.50","settle_min_amount":"10.00","other_module_key":123}`)
	})
	m := testutil.NewMerchant(t, e.a.Pool, func(m *model.Merchant) { m.GroupID = g.ID })
	e.give(m.ID, 2000)
	st, err := e.a.Payout.ApplySettle(e.ctx, m.ID, 0) // 20.00：低于全局门槛但高于组门槛；费率 0.5% → 0.10
	if err != nil || st.Fee != 10 || st.RealAmount != 1990 {
		t.Fatalf("%+v %v", st, err)
	}
	if _, err := payout.ParseGroupSettings([]byte(`{"settle_rate_bp":"abc"}`)); err == nil {
		t.Fatal("非法费率应报错")
	}
}

// 并发申请结算不会超扣：余额 100.00，12 个并发各申请 30.00，只能成功 3 个。
func TestApplySettleConcurrent(t *testing.T) {
	e := setup(t)
	e.conf(map[string]string{sysconf.KeySettleOpen: "2", sysconf.KeySettleMinAmount: "1.00"})
	m := testutil.NewMerchant(t, e.a.Pool)
	e.give(m.ID, 10000)

	var okN, insufficient atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := e.a.Payout.ApplySettle(e.ctx, m.ID, 3000)
			switch {
			case err == nil:
				okN.Add(1)
			case errors.Is(err, model.ErrInsufficientBalance):
				insufficient.Add(1)
			default:
				t.Errorf("意外的错误：%v", err)
			}
		}()
	}
	wg.Wait()
	if okN.Load() != 3 || insufficient.Load() != 9 {
		t.Fatalf("成功 %d 个、余额不足 %d 个", okN.Load(), insufficient.Load())
	}
	if e.balance(m.ID) != 1000 {
		t.Fatalf("余额应为 10.00，实际 %s", e.balance(m.ID))
	}
	sums, err := store.SettlementSumByStatus(e.ctx, e.a.Pool, m.ID, model.SettlePending)
	if err != nil || sums.Count != 3 || sums.Amount != 9000 {
		t.Fatalf("%+v %v", sums, err)
	}
	e.verify(m.ID)

	// 并发「结算全部余额」：只有一个成功
	m2 := testutil.NewMerchant(t, e.a.Pool)
	e.give(m2.ID, 5000)
	okN.Store(0)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := e.a.Payout.ApplySettle(e.ctx, m2.ID, 0); err == nil {
				okN.Add(1)
			}
		}()
	}
	wg.Wait()
	if okN.Load() != 1 || e.balance(m2.ID) != 0 {
		t.Fatalf("成功 %d 个，余额 %s", okN.Load(), e.balance(m2.ID))
	}
	e.verify(m2.ID)
}

func TestCompleteAndRejectSettle(t *testing.T) {
	e := setup(t)
	e.conf(map[string]string{sysconf.KeySettleOpen: "2", sysconf.KeySettleMinAmount: "1.00", sysconf.KeySettleRateBP: "2.00"})
	m := testutil.NewMerchant(t, e.a.Pool)
	e.give(m.ID, 30000)
	s1, _ := e.a.Payout.ApplySettle(e.ctx, m.ID, 10000)
	s2, err := e.a.Payout.ApplySettle(e.ctx, m.ID, 10000)
	if err != nil {
		t.Fatal(err)
	}

	// 标记完成
	done, err := e.a.Payout.CompleteSettle(e.ctx, s1.ID, "线下已转账")
	if err != nil || done.Status != model.SettleDone || done.FinishedAt == nil || done.Result != "线下已转账" {
		t.Fatalf("%+v %v", done, err)
	}
	_, err = e.a.Payout.CompleteSettle(e.ctx, s1.ID, "")
	wantBiz(t, err, 409)
	_, err = e.a.Payout.RejectSettle(e.ctx, s1.ID, "x")
	wantBiz(t, err, 409)

	// 驳回：全额（含手续费）退回，只退一次
	var okN atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := e.a.Payout.RejectSettle(e.ctx, s2.ID, "账号有误"); err == nil {
				okN.Add(1)
			} else if be, ok := model.AsBizError(err); !ok || be.HTTPStatus != 409 {
				t.Errorf("意外的错误：%v", err)
			}
		}()
	}
	wg.Wait()
	if okN.Load() != 1 {
		t.Fatalf("并发驳回应只有一个成功，实际 %d", okN.Load())
	}
	got, _ := store.SettlementGet(e.ctx, e.a.Pool, s2.ID)
	if got.Status != model.SettleRejected || got.Result != "账号有误" {
		t.Fatalf("%+v", got)
	}
	if e.balance(m.ID) != 20000 { // 300 - 100 - 100 + 100
		t.Fatalf("余额应为 200.00，实际 %s", e.balance(m.ID))
	}
	if n := len(e.records(m.ID, model.BalSettleReturn)); n != 1 {
		t.Fatalf("退回流水应只有 1 条，实际 %d", n)
	}
	e.verify(m.ID)
	_, err = e.a.Payout.RejectSettle(e.ctx, 99999999, "")
	wantBiz(t, err, 404)
}

func TestAutoSettle(t *testing.T) {
	e := setup(t)
	pool := e.a.Pool
	rich := testutil.NewMerchant(t, pool)
	e.give(rich.ID, 50000)
	poor := testutil.NewMerchant(t, pool)
	e.give(poor.ID, 500)
	noAcc := testutil.NewMerchant(t, pool, func(m *model.Merchant) { m.SettleAccount = "" })
	e.give(noAcc.ID, 50000)
	banned := testutil.NewMerchant(t, pool, func(m *model.Merchant) { m.Status = model.MerchantBanned })
	e.give(banned.ID, 50000)

	// 独立时钟的服务实例：上午 01:30（业务时区）
	clock := testutil.NewClock(time.Date(2031, 5, 10, 1, 30, 0, 0, model.Location))
	svc := payout.New(payout.Deps{Pool: pool, Cache: e.a.Cache, Secret: e.a.Secret, Conf: e.a.Conf, IDGen: e.a.IDGen, Ledger: e.a.Ledger, Now: clock.Now})

	res, err := svc.AutoSettle(e.ctx, false)
	if err != nil || res.Ran {
		t.Fatalf("未开启时不应执行：%+v %v", res, err)
	}
	e.conf(map[string]string{sysconf.KeySettleOpen: "1", sysconf.KeySettleMinAmount: "10.00", sysconf.KeySettleAutoHour: "2"})
	res, err = svc.AutoSettle(e.ctx, false)
	if err != nil || res.Ran {
		t.Fatalf("未到结算时间不应执行：%+v %v", res, err)
	}

	clock.Set(time.Date(2031, 5, 10, 2, 5, 0, 0, model.Location))
	res, err = svc.AutoSettle(e.ctx, false)
	if err != nil || !res.Ran || res.Created != 1 || res.Amount != 50000 || res.Failed != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	if e.balance(rich.ID) != 0 || e.balance(poor.ID) != 500 || e.balance(noAcc.ID) != 50000 || e.balance(banned.ID) != 50000 {
		t.Fatal("只有达到门槛、状态正常且填写了结算账号的商户会被结算")
	}
	list, _, _ := store.SettlementList(e.ctx, pool, store.SettlementFilter{MerchantID: rich.ID}, store.Page{})
	if len(list) != 1 || !list[0].Auto || list[0].Amount != 50000 || list[0].Status != model.SettlePending {
		t.Fatalf("%+v", list)
	}

	// 同一天重复执行：普通触发被日期标记挡住；强制触发被「每商户每天一单」挡住
	e.give(rich.ID, 80000)
	res, _ = svc.AutoSettle(e.ctx, false)
	if res.Ran {
		t.Fatalf("同一天不应再次执行：%+v", res)
	}
	res, err = svc.AutoSettle(e.ctx, true)
	if err != nil || !res.Ran || res.Created != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	if e.balance(rich.ID) != 80000 {
		t.Fatal("同一业务日不应为同一商户重复生成自动结算单")
	}

	// 第二天
	clock.Set(time.Date(2031, 5, 11, 2, 0, 1, 0, model.Location))
	res, err = svc.AutoSettle(e.ctx, false)
	if err != nil || !res.Ran || res.Created != 1 || res.Amount != 80000 {
		t.Fatalf("%+v %v", res, err)
	}
	e.verify(rich.ID)

	// 手动申请不受自动结算影响；仅自动模式下手动申请被拒绝
	_, err = svc.ApplySettle(e.ctx, poor.ID, 0)
	wantBiz(t, err, 422)
	// 后台代生成不受开关与门槛限制
	st, err := svc.AdminCreateSettle(e.ctx, poor.ID, 0)
	if err != nil || st.Amount != 500 || st.Auto {
		t.Fatalf("%+v %v", st, err)
	}
}

func TestBatches(t *testing.T) {
	e := setup(t)
	pool := e.a.Pool
	m := testutil.NewMerchant(t, pool)
	_, err := e.a.Payout.CreateBatch(e.ctx, 0)
	wantBiz(t, err, 422)

	s1 := testutil.NewSettlement(t, pool, m.ID, 10000, func(s *model.Settlement) { s.Fee = 100; s.RealAmount = 9900 })
	s2 := testutil.NewSettlement(t, pool, m.ID, 20000)
	rejected := testutil.NewSettlement(t, pool, m.ID, 500, func(s *model.Settlement) { s.Status = model.SettleRejected })

	b, err := e.a.Payout.CreateBatch(e.ctx, 0)
	if err != nil || b.Count != 2 || b.TotalAmount != 29900 || b.Status != model.BatchOpen {
		t.Fatalf("%+v %v", b, err)
	}
	d, err := e.a.Payout.GetBatch(e.ctx, b.BatchNo)
	if err != nil || len(d.Items) != 2 || d.Items[0].ID != s1.ID || d.Items[1].ID != s2.ID || d.Batch.Count != 2 {
		t.Fatalf("%+v %v", d, err)
	}
	if got, _ := store.SettlementGet(e.ctx, pool, rejected.ID); got.BatchNo != "" {
		t.Fatal("已驳回的结算单不应归批")
	}
	_, err = e.a.Payout.CreateBatch(e.ctx, 0) // 都已归批
	wantBiz(t, err, 422)

	n, err := e.a.Payout.CompleteBatch(e.ctx, b.BatchNo)
	if err != nil || n != 2 {
		t.Fatalf("%d %v", n, err)
	}
	d, _ = e.a.Payout.GetBatch(e.ctx, b.BatchNo)
	if d.Batch.Status != model.BatchDone || d.Items[0].Status != model.SettleDone || d.Items[1].FinishedAt == nil {
		t.Fatalf("%+v", d)
	}
	if n, _ := e.a.Payout.CompleteBatch(e.ctx, b.BatchNo); n != 0 {
		t.Fatal("重复完成不应再命中")
	}
	_, err = e.a.Payout.GetBatch(e.ctx, "nope")
	wantBiz(t, err, 404)
}

// ---------------------------------------------------------------- 代付

func (e *env) openTransfer() {
	e.conf(map[string]string{
		sysconf.KeyTransferOpen: "1", sysconf.KeyTransferRateBP: "1.00", sysconf.KeyTransferFeeMin: "1.00",
		sysconf.KeyTransferMinAmount: "1.00", sysconf.KeyTransferMaxAmount: "5000.00",
	})
}

func (e *env) input(m *model.Merchant, ch *model.Channel, account string, amount money.Amount) payout.TransferInput {
	return payout.TransferInput{
		MerchantID: m.ID, OutBizNo: "OUT" + testutil.NewNo(), PayType: "alipay", ChannelID: ch.ID,
		Account: account, Name: "测试收款人", Amount: amount, Source: model.TransferSourceAPI,
	}
}

func TestCreateTransferChecks(t *testing.T) {
	e := setup(t)
	ch := testutil.NewChannel(t, e.a.Pool)
	m := e.transferMerchant()
	e.give(m.ID, 100000)

	// 平台未开放
	_, err := e.a.Payout.CreateTransfer(e.ctx, e.input(m, ch, "payee@example.com", 10000))
	wantBiz(t, err, 422)
	e.openTransfer()

	// 商户未开通
	plain := testutil.NewMerchant(t, e.a.Pool)
	e.give(plain.ID, 100000)
	_, err = e.a.Payout.CreateTransfer(e.ctx, e.input(plain, ch, "payee@example.com", 10000))
	wantBiz(t, err, 422)

	// 参数与限额
	bad := e.input(m, ch, "payee@example.com", 10000)
	bad.PayType = "paypal"
	_, err = e.a.Payout.CreateTransfer(e.ctx, bad)
	wantBiz(t, err, 400)
	_, err = e.a.Payout.CreateTransfer(e.ctx, e.input(m, ch, "", 10000))
	wantBiz(t, err, 400)
	_, err = e.a.Payout.CreateTransfer(e.ctx, e.input(m, ch, "payee@example.com", 0))
	wantBiz(t, err, 400)
	_, err = e.a.Payout.CreateTransfer(e.ctx, e.input(m, ch, "payee@example.com", 50))
	wantBiz(t, err, 422)
	_, err = e.a.Payout.CreateTransfer(e.ctx, e.input(m, ch, "payee@example.com", 500001))
	wantBiz(t, err, 422)

	// 通道：不存在 / 已关闭 / 插件不支持该方式
	in := e.input(m, ch, "payee@example.com", 10000)
	in.ChannelID = 987654
	_, err = e.a.Payout.CreateTransfer(e.ctx, in)
	wantBiz(t, err, 404)
	off := testutil.NewChannel(t, e.a.Pool, func(c *model.Channel) { c.Status = model.StatusOff })
	_, err = e.a.Payout.CreateTransfer(e.ctx, e.input(m, off, "payee@example.com", 10000))
	wantBiz(t, err, 422)
	fl := testutil.NewChannel(t, e.a.Pool, func(c *model.Channel) { c.Plugin = "flaky_test" })
	in = e.input(m, fl, "payee@example.com", 10000)
	in.PayType = "wxpay"
	_, err = e.a.Payout.CreateTransfer(e.ctx, in)
	wantBiz(t, err, 422)

	// 余额不足：不生成代付单
	poor := e.transferMerchant()
	e.give(poor.ID, 10050) // 需要 100.00 + 1.00
	_, err = e.a.Payout.CreateTransfer(e.ctx, e.input(poor, ch, "payee@example.com", 10000))
	if !errors.Is(err, model.ErrInsufficientBalance) {
		t.Fatalf("应返回余额不足：%v", err)
	}
	zero := int64(poor.ID)
	if _, total, _ := store.TransferList(e.ctx, e.a.Pool, store.TransferFilter{MerchantID: &zero}, store.Page{}); total != 0 {
		t.Fatal("余额不足时不应留下代付单")
	}
	if e.balance(m.ID) != 100000 || e.balance(poor.ID) != 10050 {
		t.Fatal("被拒绝的请求不应改动余额")
	}
}

func TestCreateTransferOutcomes(t *testing.T) {
	e := setup(t)
	e.openTransfer()
	ch := testutil.NewChannel(t, e.a.Pool)
	m := e.transferMerchant()
	e.give(m.ID, 100000)

	// 成功：扣 100.00 + 手续费 1.00
	tr, err := e.a.Payout.CreateTransfer(e.ctx, e.input(m, ch, "payee@example.com", 10000))
	if err != nil || tr.Status != model.TransferSuccess || tr.CostAmount != 10100 || tr.PaidAt == nil || tr.APIOrderNo == "" || tr.ChannelID != ch.ID {
		t.Fatalf("%+v %v", tr, err)
	}
	if e.balance(m.ID) != 89900 {
		t.Fatalf("余额应为 899.00，实际 %s", e.balance(m.ID))
	}
	if fee, err := e.a.Payout.TransferFee(e.ctx, m.ID, 30000); err != nil || fee != 300 {
		t.Fatalf("手续费 %s %v", fee, err)
	}

	// 上游明确失败：置失败并退回
	tr, err = e.a.Payout.CreateTransfer(e.ctx, e.input(m, ch, "fail@example.com", 20000))
	if err != nil || tr.Status != model.TransferFailed || tr.Result == "" {
		t.Fatalf("%+v %v", tr, err)
	}
	if e.balance(m.ID) != 89900 {
		t.Fatalf("失败后余额应退回：%s", e.balance(m.ID))
	}
	if n := len(e.records(m.ID, model.BalTransferReturn)); n != 1 {
		t.Fatalf("退回流水 %d 条", n)
	}

	// 处理中 → 查询成功
	tr, err = e.a.Payout.CreateTransfer(e.ctx, e.input(m, ch, "pending@example.com", 10000))
	if err != nil || tr.Status != model.TransferProcessing {
		t.Fatalf("%+v %v", tr, err)
	}
	if e.balance(m.ID) != 79800 {
		t.Fatalf("处理中应保持扣款：%s", e.balance(m.ID))
	}
	// 其它商户查不到
	_, err = e.a.Payout.QueryTransfer(e.ctx, m.ID+12345, tr.BizNo, "")
	wantBiz(t, err, 404)
	got, err := e.a.Payout.QueryTransfer(e.ctx, m.ID, "", tr.OutBizNo)
	if err != nil || got.Status != model.TransferSuccess || got.BizNo != tr.BizNo {
		t.Fatalf("%+v %v", got, err)
	}

	// 处理中 → 查询失败：退回一次，重复同步 / 作废都不再退
	tr, _ = e.a.Payout.CreateTransfer(e.ctx, e.input(m, ch, "pendingfail@example.com", 10000))
	if tr.Status != model.TransferProcessing || e.balance(m.ID) != 69700 {
		t.Fatalf("%+v %s", tr, e.balance(m.ID))
	}
	for i := 0; i < 3; i++ {
		got, err = e.a.Payout.SyncTransfer(e.ctx, tr.BizNo)
		if err != nil || got.Status != model.TransferFailed {
			t.Fatalf("%+v %v", got, err)
		}
	}
	_, err = e.a.Payout.FailTransfer(e.ctx, tr.BizNo, "x", true)
	wantBiz(t, err, 409)
	if e.balance(m.ID) != 79800 {
		t.Fatalf("失败只应退回一次：%s", e.balance(m.ID))
	}

	// 上游查不到结果 → 管理员核实后作废，并发调用只退一次
	flaky.set(lostTransfer, notFoundQuery)
	tr, _ = e.a.Payout.CreateTransfer(e.ctx, e.input(m, e.flakyChannel(), "payee@example.com", 10000))
	e.backdate(tr.BizNo)
	if got, _ := e.a.Payout.SyncTransfer(e.ctx, tr.BizNo); got.Status != model.TransferProcessing {
		t.Fatalf("%+v", got)
	}
	before := e.balance(m.ID)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = e.a.Payout.FailTransfer(e.ctx, tr.BizNo, "上游确认未出款", true)
		}()
	}
	wg.Wait()
	if e.balance(m.ID) != before+10100 {
		t.Fatalf("作废应只退回一次：%s → %s", before, e.balance(m.ID))
	}
	got, _ = e.a.Payout.GetTransfer(e.ctx, m.ID, tr.BizNo)
	if got.Status != model.TransferFailed || got.Result != "上游确认未出款" {
		t.Fatalf("%+v", got)
	}
	e.verify(m.ID)

	// 定时任务入口
	t1, _ := e.a.Payout.CreateTransfer(e.ctx, e.input(m, ch, "pending-a@example.com", 1000))
	t2, _ := e.a.Payout.CreateTransfer(e.ctx, e.input(m, ch, "pendingforever-b@example.com", 1000))
	st, err := e.a.Payout.SyncPending(e.ctx, -time.Minute, 100)
	if err != nil || st.Checked != 2 || st.Success != 1 || st.Pending != 1 {
		t.Fatalf("%+v %v", st, err)
	}
	if got, _ := e.a.Payout.GetTransfer(e.ctx, 0, t1.BizNo); got.Status != model.TransferSuccess {
		t.Fatalf("%+v", got)
	}
	if got, _ := e.a.Payout.GetTransfer(e.ctx, 0, t2.BizNo); got.Status != model.TransferProcessing {
		t.Fatalf("%+v", got)
	}
	e.verify(m.ID)
}

// 重复提交同一 out_biz_no：只扣一次、只请求上游一次。
func TestCreateTransferIdempotent(t *testing.T) {
	e := setup(t)
	e.openTransfer()
	m := e.transferMerchant()
	e.give(m.ID, 100000)
	fl := testutil.NewChannel(t, e.a.Pool, func(c *model.Channel) { c.Plugin = "flaky_test" })
	flaky.set(func(req *channel.TransferRequest) (*channel.TransferResult, error) {
		time.Sleep(20 * time.Millisecond)
		return &channel.TransferResult{Status: channel.StatusSuccess, APIOrderNo: "UP" + req.BizNo}, nil
	}, nil)
	calls := flaky.transfers.Load()

	in := e.input(m, fl, "payee@example.com", 10000)
	first, err := e.a.Payout.CreateTransfer(e.ctx, in)
	if err != nil || first.Status != model.TransferSuccess {
		t.Fatalf("%+v %v", first, err)
	}
	again, err := e.a.Payout.CreateTransfer(e.ctx, in)
	if err != nil || again.BizNo != first.BizNo {
		t.Fatalf("重复提交应返回原代付单：%+v %v", again, err)
	}
	diff := in
	diff.Amount = 20000
	_, err = e.a.Payout.CreateTransfer(e.ctx, diff)
	wantBiz(t, err, 409)
	if e.balance(m.ID) != 89900 || flaky.transfers.Load()-calls != 1 {
		t.Fatalf("应只扣一次、只请求上游一次：余额 %s，上游调用 %d 次", e.balance(m.ID), flaky.transfers.Load()-calls)
	}

	// 并发提交同一个新单号
	in2 := e.input(m, fl, "payee2@example.com", 5000)
	calls = flaky.transfers.Load()
	var wg sync.WaitGroup
	bizNos := make(chan string, 16)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tr, err := e.a.Payout.CreateTransfer(e.ctx, in2)
			if err != nil {
				t.Errorf("并发重复提交不应报错：%v", err)
				return
			}
			bizNos <- tr.BizNo
		}()
	}
	wg.Wait()
	close(bizNos)
	seen := map[string]bool{}
	for no := range bizNos {
		seen[no] = true
	}
	if len(seen) != 1 {
		t.Fatalf("并发重复提交应得到同一张代付单，实际 %d 张", len(seen))
	}
	if e.balance(m.ID) != 89900-5100 {
		t.Fatalf("并发重复提交只应扣一次：%s", e.balance(m.ID))
	}
	if n := flaky.transfers.Load() - calls; n != 1 {
		t.Fatalf("上游应只被请求一次，实际 %d 次", n)
	}
	if n := len(e.records(m.ID, model.BalTransfer)); n != 2 {
		t.Fatalf("代付流水应为 2 条，实际 %d", n)
	}
	e.verify(m.ID)

	// 不带单号的后台发起不做幂等，也不扣商户余额
	adminIn := payout.TransferInput{PayType: "alipay", ChannelID: fl.ID, Account: "x@example.com", Amount: 100, Source: model.TransferSourceAdmin}
	a1, err1 := e.a.Payout.CreateTransfer(e.ctx, adminIn)
	a2, err2 := e.a.Payout.CreateTransfer(e.ctx, adminIn)
	if err1 != nil || err2 != nil || a1.BizNo == a2.BizNo || a1.CostAmount != 0 || a1.MerchantID != 0 {
		t.Fatalf("%+v %+v %v %v", a1, a2, err1, err2)
	}
}

// 三态：结果未知保持处理中；请求未发出（*channel.Error）按失败退回；查询出错不改状态。
func TestCreateTransferUnknownOutcome(t *testing.T) {
	e := setup(t)
	e.openTransfer()
	m := e.transferMerchant()
	e.give(m.ID, 100000)
	fl := testutil.NewChannel(t, e.a.Pool, func(c *model.Channel) { c.Plugin = "flaky_test" })

	// 结果未知
	flaky.set(func(*channel.TransferRequest) (*channel.TransferResult, error) {
		return nil, errors.New("read tcp: i/o timeout")
	}, func(*channel.TransferRequest) (*channel.TransferResult, error) {
		return nil, errors.New("connection reset")
	})
	tr, err := e.a.Payout.CreateTransfer(e.ctx, e.input(m, fl, "payee@example.com", 10000))
	if err != nil || tr.Status != model.TransferProcessing {
		t.Fatalf("结果未知应保持处理中：%+v %v", tr, err)
	}
	if e.balance(m.ID) != 89900 || len(e.records(m.ID, model.BalTransferReturn)) != 0 {
		t.Fatal("结果未知时不能退回余额")
	}
	// 查询也未知：保持处理中，返回可展示的错误
	got, err := e.a.Payout.SyncTransfer(e.ctx, tr.BizNo)
	wantBiz(t, err, 422)
	if got == nil || got.Status != model.TransferProcessing {
		t.Fatalf("%+v", got)
	}
	// 查询返回业务错误（如上游查无此单）：同样不能据此判失败
	flaky.set(nil, func(*channel.TransferRequest) (*channel.TransferResult, error) {
		return nil, channel.NewError("ORDER_NOT_EXIST", "转账单不存在")
	})
	got, err = e.a.Payout.SyncTransfer(e.ctx, tr.BizNo)
	wantBiz(t, err, 422)
	if got.Status != model.TransferProcessing || e.balance(m.ID) != 89900 {
		t.Fatalf("%+v %s", got, e.balance(m.ID))
	}
	// QueryTransfer 对上游错误不报错，只返回当前状态
	if got, err = e.a.Payout.QueryTransfer(e.ctx, m.ID, tr.BizNo, ""); err != nil || got.Status != model.TransferProcessing {
		t.Fatalf("%+v %v", got, err)
	}
	// 最终上游确认成功
	flaky.set(nil, func(req *channel.TransferRequest) (*channel.TransferResult, error) {
		return &channel.TransferResult{Status: channel.StatusSuccess, APIOrderNo: "UPQ" + req.BizNo}, nil
	})
	got, err = e.a.Payout.SyncTransfer(e.ctx, tr.BizNo)
	if err != nil || got.Status != model.TransferSuccess || got.APIOrderNo != "UPQ"+tr.BizNo || got.PaidAt == nil {
		t.Fatalf("%+v %v", got, err)
	}
	if e.balance(m.ID) != 89900 {
		t.Fatal("成功后余额不应变化")
	}

	// 请求未发出：按失败处理并退回
	flaky.set(func(*channel.TransferRequest) (*channel.TransferResult, error) {
		return nil, channel.NewError("PARAM", "收款账号格式不正确")
	}, nil)
	tr, err = e.a.Payout.CreateTransfer(e.ctx, e.input(m, fl, "bad", 10000))
	if err != nil || tr.Status != model.TransferFailed || tr.Result != "收款账号格式不正确" {
		t.Fatalf("%+v %v", tr, err)
	}
	if e.balance(m.ID) != 89900 {
		t.Fatalf("请求未发出应退回：%s", e.balance(m.ID))
	}

	// 上游受理中并返回单号
	flaky.set(func(req *channel.TransferRequest) (*channel.TransferResult, error) {
		return &channel.TransferResult{Status: channel.StatusProcessing, APIOrderNo: "ACC" + req.BizNo}, nil
	}, nil)
	tr, err = e.a.Payout.CreateTransfer(e.ctx, e.input(m, fl, "payee@example.com", 10000))
	if err != nil || tr.Status != model.TransferProcessing || tr.APIOrderNo != "ACC"+tr.BizNo {
		t.Fatalf("%+v %v", tr, err)
	}
	e.verify(m.ID)
}

func TestPaySettle(t *testing.T) {
	e := setup(t)
	pool := e.a.Pool
	ch := testutil.NewChannel(t, pool)
	m := testutil.NewMerchant(t, pool)
	e.give(m.ID, 100000)
	mk := func(account string) *model.Settlement {
		if _, err := store.MerchantUpdate(e.ctx, pool, m.ID, store.Fields{"settle_account": account}); err != nil {
			t.Fatal(err)
		}
		st, err := e.a.Payout.AdminCreateSettle(e.ctx, m.ID, 10000)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	e.conf(map[string]string{sysconf.KeySettleRateBP: "1.00"})

	// 成功：结算单自动完成，商户余额不再变化（平台出资）
	st := mk("payee@example.com")
	bal := e.balance(m.ID)
	got, tr, err := e.a.Payout.PaySettle(e.ctx, st.ID, ch.ID)
	if err != nil || got.Status != model.SettleDone || got.TransferNo != tr.BizNo || got.FinishedAt == nil {
		t.Fatalf("%+v %+v %v", got, tr, err)
	}
	if tr.Source != model.TransferSourceSettle || tr.MerchantID != 0 || tr.CostAmount != 0 || tr.Amount != st.RealAmount || tr.Amount != 9900 || tr.Status != model.TransferSuccess {
		t.Fatalf("%+v", tr)
	}
	if e.balance(m.ID) != bal {
		t.Fatal("结算打款不应再扣商户余额")
	}
	_, _, err = e.a.Payout.PaySettle(e.ctx, st.ID, ch.ID)
	wantBiz(t, err, 409)

	// 失败：退回待结算，可驳回
	st = mk("fail@example.com")
	got, tr, err = e.a.Payout.PaySettle(e.ctx, st.ID, ch.ID)
	if err != nil || got.Status != model.SettlePending || tr.Status != model.TransferFailed || got.Result == "" {
		t.Fatalf("%+v %+v %v", got, tr, err)
	}
	if _, err := e.a.Payout.RejectSettle(e.ctx, st.ID, "收款账号无效"); err != nil {
		t.Fatal(err)
	}

	// 处理中：不能标记完成 / 驳回 / 重复打款；同步后自动完成
	st = mk("pending@example.com")
	got, tr, err = e.a.Payout.PaySettle(e.ctx, st.ID, 0) // 自动选择通道
	if err != nil || got.Status != model.SettleProcessing || tr.Status != model.TransferProcessing {
		t.Fatalf("%+v %+v %v", got, tr, err)
	}
	_, err = e.a.Payout.CompleteSettle(e.ctx, st.ID, "")
	wantBiz(t, err, 409)
	_, err = e.a.Payout.RejectSettle(e.ctx, st.ID, "")
	wantBiz(t, err, 409)
	_, _, err = e.a.Payout.PaySettle(e.ctx, st.ID, ch.ID)
	wantBiz(t, err, 409)
	if _, err := e.a.Payout.SyncTransfer(e.ctx, tr.BizNo); err != nil {
		t.Fatal(err)
	}
	if got, _ = store.SettlementGet(e.ctx, pool, st.ID); got.Status != model.SettleDone {
		t.Fatalf("%+v", got)
	}

	// 处理中 → 管理员作废代付单：结算单退回待结算
	st = mk("payee@example.com")
	flaky.set(lostTransfer, notFoundQuery)
	_, tr, err = e.a.Payout.PaySettle(e.ctx, st.ID, e.flakyChannel().ID)
	if err != nil {
		t.Fatal(err)
	}
	e.backdate(tr.BizNo)
	if _, err := e.a.Payout.FailTransfer(e.ctx, tr.BizNo, "", true); err != nil {
		t.Fatal(err)
	}
	if got, _ = store.SettlementGet(e.ctx, pool, st.ID); got.Status != model.SettlePending {
		t.Fatalf("%+v", got)
	}

	// 并发打款同一结算单：只产生一笔代付
	st = mk("payee3@example.com")
	var okN atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, _, err := e.a.Payout.PaySettle(e.ctx, st.ID, ch.ID); err == nil {
				okN.Add(1)
			}
		}()
	}
	wg.Wait()
	if okN.Load() != 1 {
		t.Fatalf("并发打款应只有一个成功，实际 %d", okN.Load())
	}
	_, total, _ := store.TransferList(e.ctx, pool, store.TransferFilter{Account: "payee3@example.com"}, store.Page{})
	if total != 1 {
		t.Fatalf("应只有 1 笔代付，实际 %d", total)
	}
	e.verify(m.ID)
}

func TestChannelBalanceAndList(t *testing.T) {
	e := setup(t)
	ch := testutil.NewChannel(t, e.a.Pool, func(c *model.Channel) { c.Config = e.a.Secret.MustSeal(`{"balance":"321.50"}`) })
	amt, err := e.a.Payout.ChannelBalance(e.ctx, ch.ID)
	if err != nil || amt != 32150 {
		t.Fatalf("%s %v", amt, err)
	}
	fl := testutil.NewChannel(t, e.a.Pool, func(c *model.Channel) { c.Plugin = "flaky_test" })
	_, err = e.a.Payout.ChannelBalance(e.ctx, fl.ID)
	wantBiz(t, err, 422)
	_, err = e.a.Payout.ChannelBalance(e.ctx, 424242)
	wantBiz(t, err, 404)
	gone := testutil.NewChannel(t, e.a.Pool, func(c *model.Channel) { c.Plugin = "not_registered" })
	_, err = e.a.Payout.ChannelBalance(e.ctx, gone.ID)
	wantBiz(t, err, 422)

	list, err := e.a.Payout.TransferChannels(e.ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("%+v %v", list, err)
	}

	// 系统设置指定默认代付通道
	e.openTransfer()
	e.conf(map[string]string{sysconf.KeyTransferChannelAlipay: fmt.Sprint(fl.ID)})
	flaky.set(func(req *channel.TransferRequest) (*channel.TransferResult, error) {
		return &channel.TransferResult{Status: channel.StatusSuccess}, nil
	}, nil)
	m := e.transferMerchant()
	e.give(m.ID, 10000)
	tr, err := e.a.Payout.CreateTransfer(e.ctx, payout.TransferInput{
		MerchantID: m.ID, PayType: "alipay", Account: "a@example.com", Amount: 1000, Source: model.TransferSourceMerchant,
	})
	if err != nil || tr.ChannelID != fl.ID {
		t.Fatalf("%+v %v", tr, err)
	}
}
