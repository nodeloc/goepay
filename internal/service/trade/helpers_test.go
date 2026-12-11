package trade_test

import (
	"context"
	"strconv"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/app"
	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/mock"
	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/ledger"
	"github.com/nodeloc/goepay/internal/service/risk"
	"github.com/nodeloc/goepay/internal/service/sysconf"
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
	ctx context.Context
	m   *model.Merchant
	ch  *model.Channel
}

// newEnv 装配完整的 App，并造一个商户与一条 mock 支付宝通道（平台代收、费率 100%）。
func newEnv(t testing.TB, chOpts ...func(*model.Channel)) *env {
	t.Helper()
	registerMock()
	a := apptest.New(t)
	e := &env{t: t, a: a, ctx: testutil.Ctx(t)}
	e.m = testutil.NewMerchant(t, a.Pool)
	e.ch = e.channel(chOpts...)
	return e
}

func (e *env) channel(opts ...func(*model.Channel)) *model.Channel {
	e.t.Helper()
	all := append([]func(*model.Channel){func(c *model.Channel) {
		c.Config = `{"secret":"` + mockSecret + `"}`
	}}, opts...)
	c := testutil.NewChannel(e.t, e.a.Pool, all...)
	e.a.Trade.InvalidateChannels(e.ctx)
	return c
}

// order 走 CreateOrder 建一笔支付宝订单。
func (e *env) order(amount money.Amount, opts ...func(*trade.CreateOrderInput)) *model.Order {
	e.t.Helper()
	o, err := e.a.Trade.CreateOrder(e.ctx, e.input(amount, opts...))
	if err != nil {
		e.t.Fatalf("CreateOrder: %v", err)
	}
	return o
}

func (e *env) input(amount money.Amount, opts ...func(*trade.CreateOrderInput)) trade.CreateOrderInput {
	in := trade.CreateOrderInput{
		MerchantID: e.m.ID, BizType: model.BizAPI, PayType: "alipay",
		OutTradeNo: "OUT" + testutil.NewNo(), Name: "测试商品", Amount: amount,
		NotifyURL: "https://merchant.example.com/notify", ReturnURL: "https://merchant.example.com/return",
		SignVersion: model.SignV1, ClientIP: "203.0.113.10", Device: "pc",
	}
	for _, fn := range opts {
		fn(&in)
	}
	return in
}

// paid 建单并置为已支付（上游金额与订单一致）。
func (e *env) paid(amount money.Amount, opts ...func(*trade.CreateOrderInput)) *model.Order {
	e.t.Helper()
	o := e.order(amount, opts...)
	p, err := e.a.Trade.MarkPaid(e.ctx, o.TradeNo, channel.PaidInfo{APITradeNo: "API" + o.TradeNo, Buyer: "buyer@example.com", Amount: o.PayAmount})
	if err != nil {
		e.t.Fatalf("MarkPaid: %v", err)
	}
	return p
}

func (e *env) balance() money.Amount {
	e.t.Helper()
	b, err := e.a.Ledger.Balance(e.ctx, e.m.ID)
	if err != nil {
		e.t.Fatalf("Balance: %v", err)
	}
	return b
}

func (e *env) give(amount money.Amount) {
	e.t.Helper()
	if _, err := e.a.Ledger.ChangeAuto(e.ctx, ledger.ChangeInput{
		MerchantID: e.m.ID, Direction: model.DirIncome, Amount: amount, BizType: model.BalAdjust, Remark: "测试加款",
	}); err != nil {
		e.t.Fatalf("give: %v", err)
	}
}

func (e *env) getOrder(tradeNo string) *model.Order {
	e.t.Helper()
	o, err := store.OrderGet(e.ctx, e.a.Pool, tradeNo)
	if err != nil {
		e.t.Fatalf("OrderGet: %v", err)
	}
	return o
}

// verifyLedger 校验商户账本自洽（流水首尾相接、末行等于余额），以及复式账本与业务表一致。
func (e *env) verifyLedger() {
	e.t.Helper()
	if err := e.a.Ledger.Verify(e.ctx, e.a.Pool, e.m.ID); err != nil {
		e.t.Fatalf("账本不自洽：%v", err)
	}
	testutil.AssertLedger(e.t, e.a.Pool)
}

func (e *env) records(tradeNo string) []model.BalanceRecord {
	e.t.Helper()
	rs, err := store.BalanceRecordsByTradeNo(e.ctx, e.a.Pool, tradeNo)
	if err != nil {
		e.t.Fatalf("BalanceRecordsByTradeNo: %v", err)
	}
	return rs
}

func (e *env) setConf(k, v string) {
	e.t.Helper()
	if err := e.a.Conf.Set(e.ctx, k, v); err != nil {
		e.t.Fatalf("Conf.Set(%s): %v", k, err)
	}
}

func (e *env) exec(sql string, args ...any) {
	e.t.Helper()
	if err := db.InTx(e.ctx, e.a.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(e.ctx, sql, args...)
		return err
	}); err != nil {
		e.t.Fatalf("exec: %v", err)
	}
}

func wantBiz(t testing.TB, err error, code int) *model.BizError {
	t.Helper()
	be, ok := model.AsBizError(err)
	if !ok {
		t.Fatalf("期望业务错误（code=%d），得到 %v", code, err)
	}
	if code != 0 && be.Code != code && be.HTTPStatus != code {
		t.Fatalf("期望 code/status=%d，得到 code=%d status=%d msg=%s", code, be.Code, be.HTTPStatus, be.Msg)
	}
	return be
}

func riskInput(kind int16, content string) risk.BlacklistInput {
	return risk.BlacklistInput{Kind: kind, Content: content, Remark: "测试"}
}

// newGroupWithRule 新建商户组并为支付宝写入一条规则，返回组 ID（路由缓存已失效）。
func newGroupWithRule(e *env, r model.GroupPayRule) int64 {
	e.t.Helper()
	g := testutil.NewGroup(e.t, e.a.Pool)
	r.GroupID, r.PayTypeID = g.ID, testutil.PayTypeAlipay
	testutil.NewGroupRule(e.t, e.a.Pool, r)
	e.a.Trade.InvalidateGroupRules(e.ctx)
	return g.ID
}

// useGroup 把测试商户移到指定商户组。
func (e *env) useGroup(groupID int64) {
	e.t.Helper()
	e.exec(`UPDATE merchants SET group_id = $1 WHERE id = $2`, groupID, e.m.ID)
	e.a.Trade.InvalidateMerchant(e.ctx, e.m.ID)
}

func newMerchant(e *env) int64 {
	e.t.Helper()
	return testutil.NewMerchant(e.t, e.a.Pool).ID
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func paidInfo(amount money.Amount) channel.PaidInfo {
	return channel.PaidInfo{APITradeNo: "API" + testutil.NewNo(), Buyer: "buyer@example.com", Amount: amount}
}

// noRateLimit 关闭按买家 IP 的下单限速（需要连续下很多单的测试用）。
func (e *env) noRateLimit() {
	e.t.Helper()
	e.setConf(sysconf.KeyOrderLimitPerMinute, "0")
}
