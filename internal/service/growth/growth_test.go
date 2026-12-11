package growth_test

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/app"
	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/mock"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/growth"
	"github.com/nodeloc/goepay/internal/service/ledger"
	"github.com/nodeloc/goepay/internal/service/trade"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
	"github.com/nodeloc/goepay/internal/testutil/apptest"
)

const mockSecret = "mock-notify-secret-for-tests-0123456789"

var registerOnce sync.Once

// registerMock 在进程内注册一次 mock 通道插件（注册表是进程级全局的）。
func registerMock() {
	registerOnce.Do(func() {
		if _, ok := channel.Get("mock"); !ok {
			channel.Register(mock.New(channel.Deps{}))
		}
	})
}

type env struct {
	t   testing.TB
	a   *app.App
	g   *growth.Service
	ctx context.Context
	ch  *model.Channel
}

func newEnv(t testing.TB) *env {
	t.Helper()
	registerMock()
	a := apptest.New(t)
	e := &env{t: t, a: a, g: a.Growth, ctx: testutil.Ctx(t)}
	e.ch = testutil.NewChannel(t, a.Pool, func(c *model.Channel) { c.Config = `{"secret":"` + mockSecret + `"}` })
	a.Trade.InvalidateChannels(e.ctx)
	return e
}

// withClock 返回共用同一数据库、但使用可控时钟的服务实例。
func (e *env) withClock(c *testutil.Clock) *growth.Service {
	return growth.New(growth.Deps{
		Pool: e.a.Pool, Cache: e.a.Cache, Secret: e.a.Secret, Conf: e.a.Conf, Logger: e.a.Logger, Now: c.Now,
		Cfg: e.a.Cfg, IDGen: e.a.IDGen, Ledger: e.a.Ledger, Auth: e.a.Auth, Invalidator: e.a.Trade, Risk: e.a.Risk,
	})
}

func (e *env) conf(kv map[string]string) {
	e.t.Helper()
	if err := e.a.Conf.SetMany(e.ctx, kv); err != nil {
		e.t.Fatalf("写入配置失败：%v", err)
	}
}

func (e *env) merchant(opts ...func(*model.Merchant)) *model.Merchant {
	e.t.Helper()
	return testutil.NewMerchant(e.t, e.a.Pool, opts...)
}

func (e *env) give(id int64, amount money.Amount) {
	e.t.Helper()
	if _, err := e.a.Ledger.ChangeAuto(e.ctx, ledger.ChangeInput{
		MerchantID: id, Direction: model.DirIncome, Amount: amount, BizType: model.BalAdjust, Remark: "测试加款",
	}); err != nil {
		e.t.Fatalf("加款失败：%v", err)
	}
}

func (e *env) balance(id int64) money.Amount {
	e.t.Helper()
	m, err := store.MerchantGet(e.ctx, e.a.Pool, id)
	if err != nil {
		e.t.Fatal(err)
	}
	return m.Balance
}

func (e *env) get(id int64) *model.Merchant {
	e.t.Helper()
	m, err := store.MerchantGet(e.ctx, e.a.Pool, id)
	if err != nil {
		e.t.Fatal(err)
	}
	return m
}

// verify 校验余额账本与保证金账本都自洽。
func (e *env) verify(ids ...int64) {
	e.t.Helper()
	for _, id := range ids {
		if err := e.a.Ledger.Verify(e.ctx, e.a.Pool, id); err != nil {
			e.t.Fatalf("余额账本不自洽：%v", err)
		}
		if err := e.g.VerifyDeposit(e.ctx, e.a.Pool, id); err != nil {
			e.t.Fatalf("保证金账本不自洽：%v", err)
		}
		testutil.AssertLedger(e.t, e.a.Pool)
	}
}

func (e *env) records(id int64, biz string) []model.BalanceRecord {
	e.t.Helper()
	all, err := store.BalanceRecordsOfMerchant(e.ctx, e.a.Pool, id)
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

// newOrder 插入一笔已选好通道的未支付订单：买家实付 pay，商户实收 got，平台利润 pay − got。
func (e *env) newOrder(merchantID int64, pay, got money.Amount, opts ...func(*model.Order)) *model.Order {
	e.t.Helper()
	return testutil.NewOrder(e.t, e.a.Pool, merchantID, append([]func(*model.Order){func(o *model.Order) {
		o.ChannelID, o.Amount, o.PayAmount, o.MerchantAmount, o.Profit = e.ch.ID, pay, pay, got, pay-got
	}}, opts...)...)
}

func (e *env) markPaid(o *model.Order) *model.Order {
	e.t.Helper()
	p, err := e.a.Trade.MarkPaid(e.ctx, o.TradeNo, channel.PaidInfo{APITradeNo: "API" + o.TradeNo, Buyer: "buyer@example.com", Amount: o.PayAmount})
	if err != nil {
		e.t.Fatalf("MarkPaid：%v", err)
	}
	return p
}

// paid 建单并走完整的入账流程。
func (e *env) paid(merchantID int64, pay, got money.Amount, opts ...func(*model.Order)) *model.Order {
	e.t.Helper()
	return e.markPaid(e.newOrder(merchantID, pay, got, opts...))
}

func (e *env) refund(o *model.Order, amount money.Amount) *model.Refund {
	e.t.Helper()
	rf, err := e.a.Trade.Refund(e.ctx, trade.RefundInput{
		TradeNo: o.TradeNo, Amount: amount, Source: model.RefundSourceAdmin, Operator: "tester",
	})
	if err != nil {
		e.t.Fatalf("退款失败：%v", err)
	}
	if rf.Status != model.RefundSuccess {
		e.t.Fatalf("退款应成功，实际状态 %d", rf.Status)
	}
	return rf
}

func rid(prefix string) string {
	return fmt.Sprintf("%s-%d-%d", prefix, time.Now().UnixNano(), testutil.Seq())
}

// wantBiz 断言 err 是指定业务码的 BizError。
func wantBiz(t testing.TB, err error, code int) {
	t.Helper()
	be, ok := model.AsBizError(err)
	if !ok {
		t.Fatalf("期望业务错误 %d，实际 %v", code, err)
	}
	if be.Code != code {
		t.Fatalf("期望业务码 %d，实际 %d（%s）", code, be.Code, be.Msg)
	}
}

func wantStatus(t testing.TB, err error, status int) {
	t.Helper()
	be, ok := model.AsBizError(err)
	if !ok || be.HTTPStatus != status {
		t.Fatalf("期望 HTTP %d 的业务错误，实际 %v", status, err)
	}
}

func count(t testing.TB, e *env, sql string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := e.a.Pool.QueryRow(e.ctx, sql, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// parallel 并发执行 n 次 fn，返回各自的错误。
func parallel(n int, fn func(i int) error) []error {
	errs := make([]error, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs[i] = fn(i)
		}()
	}
	close(start)
	wg.Wait()
	return errs
}

func okCount(errs []error) (ok int) {
	for _, err := range errs {
		if err == nil {
			ok++
		}
	}
	return ok
}

func bg() context.Context { return context.Background() }

// ledgerExpense 是后台扣款（允许扣成负数）的入参。
func ledgerExpense(id int64, amount money.Amount) ledger.ChangeInput {
	return ledger.ChangeInput{MerchantID: id, Direction: model.DirExpense, Amount: amount, BizType: model.BalAdjust, Remark: "测试扣款", AllowNegative: true}
}

func idStr(id int64) string { return strconv.FormatInt(id, 10) }

// residentID 给 17 位本体补上 GB 11643 校验位，生成格式合法的虚构身份证号。
func residentID(body string) string {
	weights := [17]int{7, 9, 10, 5, 8, 4, 2, 1, 6, 3, 7, 9, 10, 5, 8, 4, 2}
	sum := 0
	for i := 0; i < 17; i++ {
		sum += int(body[i]-'0') * weights[i]
	}
	return body + string("10X98765432"[sum%11])
}

// testIDNo 是测试用的虚构身份证号（格式与校验位合法）。
var testIDNo = residentID("11010119900307123")
