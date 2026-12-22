package profitshare_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/alicebob/miniredis/v2"

	"github.com/nodeloc/goepay/internal/app"
	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/mock"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/profitshare"
	"github.com/nodeloc/goepay/internal/service/subchannel"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/service/trade"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
	"github.com/nodeloc/goepay/internal/testutil/apptest"
)

const mockSecret = "mock-notify-secret-for-tests-0123456789"

// flaky 是包装了 mock 的测试插件「pstest」：可以让下一次分账 / 查询 / 回退返回「结果未知」，并统计上游调用次数。
// 结果未知时请求仍会交给 mock（模拟「上游已受理、应答丢失」），之后的查询能查到。
type flaky struct {
	*mock.Plugin
	shareUnknown  atomic.Int32 // >0：接下来这么多次 ProfitShare 返回结果未知
	queryUnknown  atomic.Int32
	returnUnknown atomic.Int32
	returnNotSent atomic.Int32 // >0：接下来这么多次 ProfitShareReturn 在本地就失败（请求没有发出）
	shareCalls    atomic.Int32
	returnCalls   atomic.Int32
	lastSubMch    atomic.Value // 最近一次分账请求所用通道参数里的 refund_result（核对子通道叠加）
	lastSubID     atomic.Int64
}

var errLost = errors.New("测试：应答丢失")

func (f *flaky) Info() channel.Info {
	i := f.Plugin.Info()
	i.Name = "pstest"
	return i
}

func (f *flaky) ProfitShare(ctx context.Context, req *channel.ProfitShareRequest) (*channel.ProfitShareResult, error) {
	f.shareCalls.Add(1)
	if req.Channel != nil {
		f.lastSubMch.Store(req.Channel.Config["refund_result"])
		f.lastSubID.Store(req.Channel.SubID)
	}
	res, err := f.Plugin.ProfitShare(ctx, req)
	if f.shareUnknown.Add(-1) >= 0 {
		return nil, errLost
	}
	return res, err
}

func (f *flaky) ProfitShareQuery(ctx context.Context, req *channel.ProfitShareRequest) (*channel.ProfitShareResult, error) {
	if f.queryUnknown.Add(-1) >= 0 {
		return nil, errLost
	}
	return f.Plugin.ProfitShareQuery(ctx, req)
}

func (f *flaky) ProfitShareReturn(ctx context.Context, req *channel.ProfitShareReturnRequest) (*channel.ProfitShareResult, error) {
	f.returnCalls.Add(1)
	if f.returnNotSent.Add(-1) >= 0 {
		return nil, channel.NewError("", "测试：本地参数错误，请求未发出")
	}
	res, err := f.Plugin.ProfitShareReturn(ctx, req)
	if f.returnUnknown.Add(-1) >= 0 {
		return nil, errLost
	}
	return res, err
}

var (
	registerOnce sync.Once
	testPlugin   *flaky
)

func register() {
	registerOnce.Do(func() {
		if _, ok := channel.Get("mock"); !ok {
			channel.Register(mock.New(channel.Deps{}))
		}
		testPlugin = &flaky{Plugin: mock.New(channel.Deps{})}
		channel.Register(testPlugin)
	})
}

type env struct {
	t   *testing.T
	a   *app.App
	mr  *miniredis.Miniredis
	ctx context.Context
	m   *model.Merchant
	ch  *model.Channel
	ps  *profitshare.Service
}

// newEnv 装配 App，造一个商户与一条开启了分账的「pstest」支付宝通道（平台代收、商户得 100%），分账不延迟。
func newEnv(t *testing.T, chOpts ...func(*model.Channel)) *env {
	t.Helper()
	register()
	a, mr := apptest.NewWithRedis(t)
	e := &env{t: t, a: a, mr: mr, ctx: testutil.Ctx(t), ps: a.ProfitShare}
	e.m = testutil.NewMerchant(t, a.Pool)
	opts := append([]func(*model.Channel){func(c *model.Channel) {
		c.Plugin = "pstest"
		c.Config = `{"secret":"` + mockSecret + `"}`
	}}, chOpts...)
	e.ch = testutil.NewChannel(t, a.Pool, opts...)
	yes := true
	if _, err := store.ChannelSetFeatures(e.ctx, a.Pool, e.ch.ID, &yes, nil, nil); err != nil {
		t.Fatal(err)
	}
	a.Trade.InvalidateChannels(e.ctx)
	e.setConf(sysconf.KeyPSDelayMinutes, "0")
	return e
}

func (e *env) setConf(k, v string) {
	e.t.Helper()
	if err := e.a.Conf.Set(e.ctx, k, v); err != nil {
		e.t.Fatalf("Conf.Set(%s): %v", k, err)
	}
}

func bp(s string) *money.BP {
	v, err := money.ParseBP(s)
	if err != nil {
		panic(err)
	}
	return &v
}

func i16(v int16) *int16 { return &v }

// receiver 经服务新增一个平台配置的接收方（会向 mock 登记）。
func (e *env) receiver(account, rate string, merchantID int64, bearer int16) *model.PSReceiver {
	e.t.Helper()
	r, err := e.ps.CreateReceiver(e.ctx, profitshare.ReceiverInput{
		ChannelID: e.ch.ID, MerchantID: merchantID, AccountType: channel.PSAlipayUserID, Account: account,
		RateBP: bp(rate), Bearer: &bearer,
	}, 0)
	if err != nil {
		e.t.Fatalf("CreateReceiver(%s): %v", account, err)
	}
	return r
}

// rawReceiver 直接写库新增接收方（绕过上游登记：mock 会拒绝 fail 开头的账号）。
func (e *env) rawReceiver(account, rate string, bearer int16) *model.PSReceiver {
	e.t.Helper()
	r := &model.PSReceiver{
		ChannelID: e.ch.ID, MerchantID: e.m.ID, Bearer: bearer, AccountType: channel.PSAlipayUserID,
		Account: e.a.Secret.MustSeal(account), AccountMask: account, RateBP: *bp(rate), Status: model.StatusOn,
	}
	if err := store.PSReceiverInsert(e.ctx, e.a.Pool, r); err != nil {
		e.t.Fatal(err)
	}
	e.ps.InvalidateReceivers(e.ctx)
	return r
}

func (e *env) order(amount money.Amount) *model.Order {
	e.t.Helper()
	o, err := e.a.Trade.CreateOrder(e.ctx, trade.CreateOrderInput{
		MerchantID: e.m.ID, BizType: model.BizAPI, PayType: "alipay", OutTradeNo: "OUT" + testutil.NewNo(),
		Name: "测试商品", Amount: amount, NotifyURL: "https://merchant.example.com/notify",
		SignVersion: model.SignV1, ClientIP: "203.0.113.10", Device: "pc",
	})
	if err != nil {
		e.t.Fatalf("CreateOrder: %v", err)
	}
	return o
}

func (e *env) markPaid(o *model.Order) *model.Order {
	e.t.Helper()
	p, err := e.a.Trade.MarkPaid(e.ctx, o.TradeNo, channel.PaidInfo{APITradeNo: "API" + o.TradeNo, Amount: o.PayAmount})
	if err != nil {
		e.t.Fatalf("MarkPaid: %v", err)
	}
	return p
}

func (e *env) paid(amount money.Amount) *model.Order {
	e.t.Helper()
	return e.markPaid(e.order(amount))
}

func (e *env) share(tradeNo string) *profitshare.OrderView {
	e.t.Helper()
	v, err := e.ps.GetOrder(e.ctx, profitshare.ShareNoOf(tradeNo), 0)
	if err != nil {
		e.t.Fatalf("GetOrder: %v", err)
	}
	return &v
}

func (e *env) balance() money.Amount {
	e.t.Helper()
	b, err := e.a.Ledger.Balance(e.ctx, e.m.ID)
	if err != nil {
		e.t.Fatal(err)
	}
	return b
}

func (e *env) verifyLedger(tolerate ...string) {
	e.t.Helper()
	if err := e.a.Ledger.Verify(e.ctx, e.a.Pool, e.m.ID); err != nil {
		e.t.Fatalf("账本不自洽：%v", err)
	}
	testutil.AssertLedger(e.t, e.a.Pool, tolerate...)
}

func (e *env) runDue() {
	e.t.Helper()
	if _, err := e.ps.RunDue(e.ctx, 100); err != nil {
		e.t.Fatalf("RunDue: %v", err)
	}
}

func (e *env) runQuery() {
	e.t.Helper()
	if _, err := e.ps.RunQuery(e.ctx, 0, 100); err != nil {
		e.t.Fatalf("RunQuery: %v", err)
	}
}

func (e *env) refund(o *model.Order, amount money.Amount) (*model.Refund, error) {
	return e.a.Trade.Refund(e.ctx, trade.RefundInput{
		MerchantID: o.MerchantID, TradeNo: o.TradeNo, Amount: amount, OutRefundNo: "R" + testutil.NewNo(),
		Source: model.RefundSourceMerchant,
	})
}

func (e *env) riskCount(kind string) int64 {
	e.t.Helper()
	_, n, err := store.RiskEventList(e.ctx, e.a.Pool, store.RiskEventFilter{MerchantID: e.m.ID, Kind: kind}, store.Page{})
	if err != nil {
		e.t.Fatal(err)
	}
	return n
}

func wantCode(t *testing.T, err error, code int) {
	t.Helper()
	be, ok := model.AsBizError(err)
	if !ok || be.Code != code {
		t.Fatalf("期望业务码 %d，得到 %v", code, err)
	}
}

func yuan(s string) money.Amount {
	a, err := money.Parse(s)
	if err != nil {
		panic(err)
	}
	return a
}

// ---------------------------------------------------------------- 下单打标与规则快照

func TestRoutedSnapshotAndPaid(t *testing.T) {
	e := newEnv(t)
	plat := e.receiver("2088000000000001", "10.00", 0, model.PSBearerPlatform)
	mine := e.receiver("2088000000000002", "5.00", e.m.ID, model.PSBearerMerchant)
	other := testutil.NewMerchant(t, e.a.Pool)
	e.receiver("2088000000000003", "7.00", other.ID, model.PSBearerMerchant) // 别的商户的，不应命中

	o := e.order(yuan("100.00"))
	var ext map[string]any
	if err := json.Unmarshal(o.Ext, &ext); err != nil || ext["profit_sharing"] != true || ext["ps_rule"] == nil {
		t.Fatalf("订单应打上分账标记与规则快照：%s", o.Ext)
	}

	// 下单后修改规则：已下的单按快照分账
	if _, err := e.ps.UpdateReceiver(e.ctx, plat.ID, profitshare.ReceiverInput{RateBP: bp("20.00")}, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := e.ps.UpdateReceiver(e.ctx, mine.ID, profitshare.ReceiverInput{Status: i16(model.StatusOff)}, 0); err != nil {
		t.Fatal(err)
	}
	e.markPaid(o)
	v := e.share(o.TradeNo)
	if v.Status != model.PSPending || len(v.Items) != 2 || v.Amount != yuan("15.00") || v.Reserved != yuan("5.00") {
		t.Fatalf("分账单不符：%+v", v.PSOrder)
	}
	if v.Items[0].RateBP != *bp("10.00") || v.Items[0].Amount != yuan("10.00") || v.Items[1].Amount != yuan("5.00") {
		t.Fatalf("明细应按快照：%+v", v.Items)
	}
	// 商户得 100.00，其中 5.00 由商户承担、已预扣
	if b := e.balance(); b != yuan("95.00") {
		t.Fatalf("余额 = %s，期望 95.00", b)
	}
	e.verifyLedger()

	// 新订单按新规则：平台 20%，商户接收方已停用
	o2 := e.paid(yuan("10.00"))
	v2 := e.share(o2.TradeNo)
	if len(v2.Items) != 1 || v2.Amount != yuan("2.00") || v2.Reserved != 0 {
		t.Fatalf("新订单应按新规则：%+v", v2.PSOrder)
	}
}

func TestRoutedRules(t *testing.T) {
	e := newEnv(t)
	r := e.receiver("2088000000000001", "10.00", 0, model.PSBearerPlatform)
	if _, err := e.ps.UpdateReceiver(e.ctx, r.ID, profitshare.ReceiverInput{MinAmount: ptrAmount(yuan("5.00"))}, 0); err != nil {
		t.Fatal(err)
	}
	// 低于最低金额：不分账
	o := e.paid(yuan("4.99"))
	if _, err := e.ps.GetOrder(e.ctx, profitshare.ShareNoOf(o.TradeNo), 0); err == nil {
		t.Fatal("低于最低金额不应生成分账单")
	}
	// 分账金额向下取整为 0：不分账
	if _, err := e.ps.UpdateReceiver(e.ctx, r.ID, profitshare.ReceiverInput{MinAmount: ptrAmount(0)}, 0); err != nil {
		t.Fatal(err)
	}
	o = e.paid(yuan("0.09"))
	if _, err := e.ps.GetOrder(e.ctx, profitshare.ShareNoOf(o.TradeNo), 0); err == nil {
		t.Fatal("分账金额为 0 不应生成分账单")
	}
	// 向下取整：3.33 × 10% = 0.333 → 0.33
	o = e.paid(yuan("3.33"))
	if v := e.share(o.TradeNo); v.Amount != yuan("0.33") {
		t.Fatalf("分账金额应向下取整：%s", v.Amount)
	}
	// 通道关闭分账：不打标
	no := false
	if _, err := store.ChannelSetFeatures(e.ctx, e.a.Pool, e.ch.ID, &no, nil, nil); err != nil {
		t.Fatal(err)
	}
	e.a.Trade.InvalidateChannels(e.ctx)
	o = e.order(yuan("10.00"))
	if len(o.Ext) > 0 && string(o.Ext) != "{}" && string(o.Ext) != "null" {
		var ext map[string]any
		_ = json.Unmarshal(o.Ext, &ext)
		if ext["profit_sharing"] != nil {
			t.Fatalf("通道未开启分账不应打标：%s", o.Ext)
		}
	}
}

func ptrAmount(a money.Amount) *money.Amount { return &a }

func TestMerchantReceiverNeedsSwitch(t *testing.T) {
	e := newEnv(t)
	in := profitshare.ReceiverInput{ChannelID: e.ch.ID, AccountType: channel.PSAlipayUserID, Account: "2088000000000009", RateBP: bp("5.00")}
	if _, err := e.ps.CreateReceiver(e.ctx, in, e.m.ID); err == nil {
		t.Fatal("系统未开放时商户不能自行配置接收方")
	}
	e.setConf(sysconf.KeyPSMerchantReceiver, "1")
	r, err := e.ps.CreateReceiver(e.ctx, in, e.m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if r.Owner != model.PSOwnerMerchant || r.Bearer != model.PSBearerMerchant || r.MerchantID != e.m.ID {
		t.Fatalf("商户配置的接收方应归属本商户、由商户承担：%+v", r)
	}
	o := e.paid(yuan("100.00"))
	if v := e.share(o.TradeNo); v.Reserved != yuan("5.00") {
		t.Fatalf("应预扣 5.00：%+v", v.PSOrder)
	}
	// 开关关闭后新订单不再命中商户配置的接收方
	e.setConf(sysconf.KeyPSMerchantReceiver, "0")
	o = e.paid(yuan("100.00"))
	if _, err := e.ps.GetOrder(e.ctx, profitshare.ShareNoOf(o.TradeNo), 0); err == nil {
		t.Fatal("开关关闭后不应再按商户配置的接收方分账")
	}
	// 别的商户看不到、改不了
	other := testutil.NewMerchant(t, e.a.Pool)
	if _, err := e.ps.GetReceiver(e.ctx, r.ID, other.ID); err == nil {
		t.Fatal("越权读取应返回不存在")
	}
}

func TestReceiverValidation(t *testing.T) {
	e := newEnv(t)
	e.setConf(sysconf.KeyPSMaxRate, "20.00")
	base := profitshare.ReceiverInput{ChannelID: e.ch.ID, AccountType: channel.PSAlipayUserID, Account: "2088000000000001", RateBP: bp("15.00")}
	if _, err := e.ps.CreateReceiver(e.ctx, base, 0); err != nil {
		t.Fatal(err)
	}
	bad := base
	bad.Account, bad.MerchantID, bad.RateBP = "2088000000000002", e.m.ID, bp("6.00")
	if _, err := e.ps.CreateReceiver(e.ctx, bad, 0); err == nil {
		t.Fatal("全部商户 15% + 指定商户 6% 超过 20% 上限，应拒绝")
	}
	bad.RateBP = bp("5.00")
	if _, err := e.ps.CreateReceiver(e.ctx, bad, 0); err != nil {
		t.Fatalf("合计 20%% 应允许：%v", err)
	}
	wx := base
	wx.AccountType = channel.PSMerchant
	wx.Account, wx.RateBP = "1900000109", bp("1.00")
	if _, err := e.ps.CreateReceiver(e.ctx, wx, 0); err == nil {
		t.Fatal("商户号类型需要填写名称")
	}
	upstreamFail := base
	upstreamFail.Account, upstreamFail.RateBP = "fail-receiver", bp("1.00")
	if _, err := e.ps.CreateReceiver(e.ctx, upstreamFail, 0); err == nil {
		t.Fatal("上游拒绝登记时不应保存")
	}
	global := base
	global.Bearer = i16(model.PSBearerMerchant)
	global.Account = "2088000000000003"
	if _, err := e.ps.CreateReceiver(e.ctx, global, 0); err == nil {
		t.Fatal("全部商户的接收方不能由商户承担")
	}
	// 上游限制：微信插件 30%（系统设置更高时取 30%）
	e.setConf(sysconf.KeyPSMaxRate, "50.00")
	if got := e.ps.MaxRate(e.ctx, "wxpayn"); got != 3000 {
		t.Fatalf("微信上限应为 30%%：%s", got)
	}
}

// ---------------------------------------------------------------- 入账：并发只生成一张

func TestConcurrentPaidSingleShare(t *testing.T) {
	e := newEnv(t)
	e.receiver("2088000000000001", "10.00", e.m.ID, model.PSBearerMerchant)
	o := e.order(yuan("50.00"))
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = e.a.Trade.MarkPaid(e.ctx, o.TradeNo, channel.PaidInfo{APITradeNo: "API" + o.TradeNo, Amount: o.PayAmount})
		}()
	}
	wg.Wait()
	list, total, err := store.PSOrderList(e.ctx, e.a.Pool, store.PSOrderFilter{TradeNo: o.TradeNo}, store.Page{})
	if err != nil || total != 1 || len(list) != 1 {
		t.Fatalf("应只有一张分账单：%d %v", total, err)
	}
	recs, err := store.BalanceRecordsByTradeNo(e.ctx, e.a.Pool, o.TradeNo)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, r := range recs {
		if r.BizType == model.BalProfitShare {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("预扣流水应只有 1 条，实际 %d", n)
	}
	if b := e.balance(); b != yuan("45.00") {
		t.Fatalf("余额 = %s", b)
	}
	e.verifyLedger()
}

// ---------------------------------------------------------------- 分账三态

func TestShareSuccess(t *testing.T) {
	e := newEnv(t)
	e.receiver("2088000000000001", "10.00", 0, model.PSBearerPlatform)
	e.receiver("2088000000000002", "5.00", e.m.ID, model.PSBearerMerchant)
	o := e.paid(yuan("100.00"))
	before := e.balance()
	e.runDue()
	v := e.share(o.TradeNo)
	if v.Status != model.PSSuccess || v.Reserved != 0 || v.FinishStatus != model.PSFinishNone || v.Amount != yuan("15.00") {
		t.Fatalf("应分账成功：%+v", v.PSOrder)
	}
	for _, it := range v.Items {
		if it.Status != model.PSItemSuccess || it.Reserved != 0 {
			t.Fatalf("明细应成功：%+v", it)
		}
	}
	ch := &channel.Channel{ID: e.ch.ID}
	rec, ok := testPlugin.Share(ch, v.ShareNo)
	if !ok || !rec.Finish || len(rec.Receivers) != 2 {
		t.Fatalf("上游应收到带完结标记的分账：%+v", rec)
	}
	// 预扣即最终扣款，成功时余额不再变化
	if b := e.balance(); b != before {
		t.Fatalf("成功时余额不应变化：%s → %s", before, b)
	}
	// 再次发起：不会重复请求
	calls := testPlugin.shareCalls.Load()
	if _, err := e.ps.Submit(e.ctx, v.ShareNo, true, "admin"); err == nil {
		t.Fatal("已成功的分账单不能再次发起")
	}
	if testPlugin.shareCalls.Load() != calls {
		t.Fatal("不应再调用上游")
	}
	e.verifyLedger()
}

func TestShareExplicitFailThenCancel(t *testing.T) {
	e := newEnv(t)
	e.rawReceiver("fail-account", "10.00", model.PSBearerMerchant)
	o := e.paid(yuan("100.00"))
	e.runDue()
	v := e.share(o.TradeNo)
	if v.Status != model.PSFailed || v.Items[0].Status != model.PSItemFailed || v.Reserved != yuan("10.00") {
		t.Fatalf("应分账失败且预扣保留：%+v %+v", v.PSOrder, v.Items)
	}
	if b := e.balance(); b != yuan("90.00") {
		t.Fatalf("失败待处理时预扣保留：%s", b)
	}
	// 人工重试：换请求号
	if _, err := e.ps.Submit(e.ctx, v.ShareNo, true, "admin"); err == nil {
		t.Fatal("重试仍会失败")
	}
	v = e.share(o.TradeNo)
	if v.Attempt != 1 || v.RequestNo != v.ShareNo+"R1" || v.Status != model.PSFailed {
		t.Fatalf("重试应使用新请求号：%+v", v.PSOrder)
	}
	// 取消：退回预扣
	ps, err := e.ps.Cancel(e.ctx, v.ShareNo, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if ps.Status != model.PSCancelled || ps.Reserved != 0 || ps.FinishStatus != model.PSFinishNone {
		t.Fatalf("取消后：%+v", ps)
	}
	if b := e.balance(); b != yuan("100.00") {
		t.Fatalf("取消应退回预扣：%s", b)
	}
	e.verifyLedger()
}

func TestShareUnknownThenQuery(t *testing.T) {
	e := newEnv(t)
	e.receiver("2088000000000001", "10.00", e.m.ID, model.PSBearerMerchant)
	o := e.paid(yuan("100.00"))
	testPlugin.shareUnknown.Store(1)
	calls := testPlugin.shareCalls.Load()
	e.runDue()
	v := e.share(o.TradeNo)
	if v.Status != model.PSProcessing {
		t.Fatalf("结果未知应保持处理中：%+v", v.PSOrder)
	}
	// 处理中不会被再次发起（任务与人工都不行）
	e.runDue()
	if _, err := e.ps.Submit(e.ctx, v.ShareNo, true, "admin"); err == nil {
		t.Fatal("处理中不能再次发起")
	}
	if got := testPlugin.shareCalls.Load() - calls; got != 1 {
		t.Fatalf("上游只应被请求 1 次，实际 %d", got)
	}
	// 查询也没有结论：仍处理中
	testPlugin.queryUnknown.Store(1)
	e.runQuery()
	if v = e.share(o.TradeNo); v.Status != model.PSProcessing {
		t.Fatalf("查询无结论应保持处理中：%+v", v.PSOrder)
	}
	// 退款被拦下
	if _, err := e.refund(o, yuan("1.00")); err == nil {
		t.Fatal("分账处理中应拒绝退款")
	} else {
		wantCode(t, err, model.CodePSProcessing)
	}
	e.runQuery()
	if v = e.share(o.TradeNo); v.Status != model.PSSuccess {
		t.Fatalf("查询后应收敛为成功：%+v", v.PSOrder)
	}
	e.verifyLedger()
}

func TestShareProcessingThenQuery(t *testing.T) {
	e := newEnv(t)
	e.receiver("pending-ok", "10.00", e.m.ID, model.PSBearerMerchant)
	e.receiver("pendingfail-x", "5.00", e.m.ID, model.PSBearerMerchant)
	o := e.paid(yuan("100.00"))
	e.runDue()
	if v := e.share(o.TradeNo); v.Status != model.PSProcessing {
		t.Fatalf("上游处理中：%+v", v.PSOrder)
	}
	e.runQuery()
	v := e.share(o.TradeNo)
	// 一个成功一个失败：整单成功，失败那部分的预扣退回
	if v.Status != model.PSSuccess || v.Amount != yuan("10.00") || v.Items[1].Status != model.PSItemFailed {
		t.Fatalf("部分成功：%+v %+v", v.PSOrder, v.Items)
	}
	if b := e.balance(); b != yuan("90.00") {
		t.Fatalf("失败接收方的预扣应退回：%s", b)
	}
	e.verifyLedger()
}

func TestConcurrentSubmitIdempotent(t *testing.T) {
	e := newEnv(t)
	e.receiver("2088000000000001", "10.00", 0, model.PSBearerPlatform)
	e.setConf(sysconf.KeyPSDelayMinutes, "60")
	o := e.paid(yuan("100.00"))
	shareNo := profitshare.ShareNoOf(o.TradeNo)
	e.runDue() // 未到期：不发起
	if v := e.share(o.TradeNo); v.Status != model.PSPending {
		t.Fatalf("未到期不应发起：%+v", v.PSOrder)
	}
	calls := testPlugin.shareCalls.Load()
	var wg sync.WaitGroup
	var ok atomic.Int32
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := e.ps.Submit(e.ctx, shareNo, true, "admin"); err == nil {
				ok.Add(1)
			}
		}()
	}
	wg.Wait()
	if got := testPlugin.shareCalls.Load() - calls; got != 1 || ok.Load() != 1 {
		t.Fatalf("并发发起应只请求上游 1 次（实际 %d 次，成功 %d 个）", got, ok.Load())
	}
}

// ---------------------------------------------------------------- 退款联动

func TestRefundBeforeShare(t *testing.T) {
	e := newEnv(t)
	e.setConf(sysconf.KeyPSDelayMinutes, "60")
	e.receiver("2088000000000001", "10.00", e.m.ID, model.PSBearerMerchant)
	e.receiver("2088000000000002", "5.00", 0, model.PSBearerPlatform)
	o := e.paid(yuan("100.00"))
	if b := e.balance(); b != yuan("90.00") {
		t.Fatalf("余额 %s", b)
	}
	if _, err := e.refund(o, yuan("40.00")); err != nil {
		t.Fatal(err)
	}
	v := e.share(o.TradeNo)
	if v.Status != model.PSPending || v.Items[0].Amount != yuan("6.00") || v.Items[1].Amount != yuan("3.00") || v.Reserved != yuan("6.00") {
		t.Fatalf("部分退款后应等比调低：%+v %+v", v.PSOrder, v.Items)
	}
	// 90 + 4（退回多预扣的）- 40（退款）
	if b := e.balance(); b != yuan("54.00") {
		t.Fatalf("余额 %s", b)
	}
	if _, err := e.refund(o, 0); err != nil {
		t.Fatal(err)
	}
	v = e.share(o.TradeNo)
	if v.Status != model.PSCancelled || v.Amount != 0 || v.Reserved != 0 || v.FinishStatus != model.PSFinishNone {
		t.Fatalf("全额退款后应取消且无需解冻：%+v", v.PSOrder)
	}
	if b := e.balance(); b != 0 {
		t.Fatalf("全额退款后余额应为 0：%s", b)
	}
	e.verifyLedger()
}

func TestRefundAfterShareReturns(t *testing.T) {
	e := newEnv(t)
	e.receiver("2088000000000001", "10.00", e.m.ID, model.PSBearerMerchant)
	e.receiver("2088000000000002", "4.00", 0, model.PSBearerPlatform)
	o := e.paid(yuan("100.00"))
	e.runDue()
	if v := e.share(o.TradeNo); v.Status != model.PSSuccess {
		t.Fatalf("应先分账成功：%+v", v.PSOrder)
	}
	// 部分退款 50：两个接收方各回退一半
	if _, err := e.refund(o, yuan("50.00")); err != nil {
		t.Fatal(err)
	}
	v := e.share(o.TradeNo)
	if v.Status != model.PSSuccess || v.Returned != yuan("7.00") || len(v.Returns) != 2 {
		t.Fatalf("部分回退：%+v %+v", v.PSOrder, v.Returns)
	}
	for _, r := range v.Returns {
		if r.Status != model.PSReturnSuccess || r.Source != model.PSReturnByRefund {
			t.Fatalf("回退单：%+v", r)
		}
	}
	// 90 + 5（商户承担部分回退）- 50
	if b := e.balance(); b != yuan("45.00") {
		t.Fatalf("余额 %s", b)
	}
	if _, err := e.refund(o, 0); err != nil {
		t.Fatal(err)
	}
	v = e.share(o.TradeNo)
	if v.Status != model.PSReturned || v.Returned != yuan("14.00") {
		t.Fatalf("全额退款后应全部回退：%+v", v.PSOrder)
	}
	if b := e.balance(); b != 0 {
		t.Fatalf("余额应为 0：%s", b)
	}
	if n := len(testPlugin.ShareReturns(&channel.Channel{ID: e.ch.ID})); n < 4 {
		t.Fatalf("上游应收到 4 笔回退，实际 %d", n)
	}
	e.verifyLedger()
}

func TestReturnFailBlocksRefund(t *testing.T) {
	e := newEnv(t)
	e.receiver("returnfail-1", "10.00", e.m.ID, model.PSBearerMerchant)
	o := e.paid(yuan("100.00"))
	e.runDue()
	_, err := e.refund(o, yuan("10.00"))
	wantCode(t, err, model.CodePSReturnFail)
	if cur, _ := store.OrderGet(e.ctx, e.a.Pool, o.TradeNo); cur.Refunded != 0 {
		t.Fatal("回退失败时不应发起退款")
	}
	if e.riskCount(model.RiskPSReturnFail) == 0 {
		t.Fatal("回退失败应记风控事件")
	}
	if b := e.balance(); b != yuan("90.00") {
		t.Fatalf("余额 %s", b)
	}
	// 系统设置放行：退款继续，退款成功后记「多分」风控事件
	e.setConf(sysconf.KeyPSRefundOnReturnFail, "1")
	if _, err := e.refund(o, yuan("10.00")); err != nil {
		t.Fatalf("放行后应能退款：%v", err)
	}
	if e.riskCount(model.RiskPSOverShare) == 0 {
		t.Fatal("退款后已分金额超出应分金额应记风控事件")
	}
	e.verifyLedger()
}

func TestReturnProcessingThenSync(t *testing.T) {
	e := newEnv(t)
	e.receiver("returnpending-1", "10.00", e.m.ID, model.PSBearerMerchant)
	o := e.paid(yuan("100.00"))
	e.runDue()
	_, err := e.refund(o, yuan("100.00"))
	wantCode(t, err, model.CodePSProcessing)
	v := e.share(o.TradeNo)
	if len(v.Returns) != 1 || v.Returns[0].Status != model.PSReturnProcessing || v.Items[0].InReturn != yuan("10.00") {
		t.Fatalf("回退应处理中：%+v %+v", v.Returns, v.Items)
	}
	e.runQuery()
	v = e.share(o.TradeNo)
	if v.Status != model.PSReturned || v.Returns[0].Status != model.PSReturnSuccess || v.Items[0].InReturn != 0 {
		t.Fatalf("同步后回退成功：%+v %+v", v.PSOrder, v.Returns)
	}
	if _, err := e.refund(o, yuan("100.00")); err != nil {
		t.Fatalf("回退完成后应能退款：%v", err)
	}
	if len(e.share(o.TradeNo).Returns) != 1 {
		t.Fatal("已回退完的不应再次回退")
	}
	if b := e.balance(); b != 0 {
		t.Fatalf("余额应为 0：%s", b)
	}
	e.verifyLedger()
}

func TestReturnUnknownKeepsProcessing(t *testing.T) {
	e := newEnv(t)
	e.receiver("2088000000000001", "10.00", 0, model.PSBearerPlatform)
	o := e.paid(yuan("100.00"))
	e.runDue()
	testPlugin.returnUnknown.Store(1)
	_, err := e.refund(o, yuan("100.00"))
	wantCode(t, err, model.CodePSProcessing)
	// 同一回退单号再次请求，上游幂等
	e.runQuery()
	v := e.share(o.TradeNo)
	if v.Status != model.PSReturned || len(v.Returns) != 1 {
		t.Fatalf("结果未知后经同步收敛：%+v %+v", v.PSOrder, v.Returns)
	}
	// 平台承担：回退不动商户余额
	if b := e.balance(); b != yuan("100.00") {
		t.Fatalf("余额 %s", b)
	}
	e.verifyLedger()
}

// ---------------------------------------------------------------- 手动操作、直清通道、告警

func TestManualReturnAndCancelFinish(t *testing.T) {
	e := newEnv(t)
	e.receiver("2088000000000001", "10.00", e.m.ID, model.PSBearerMerchant)
	o := e.paid(yuan("100.00"))
	e.runDue()
	ps, err := e.ps.Return(e.ctx, profitshare.ShareNoOf(o.TradeNo), "admin")
	if err != nil || ps.Status != model.PSReturned {
		t.Fatalf("手动回退：%+v %v", ps, err)
	}
	if b := e.balance(); b != yuan("100.00") {
		t.Fatalf("回退后商户承担的部分应退回：%s", b)
	}

	e.setConf(sysconf.KeyPSDelayMinutes, "60")
	o2 := e.paid(yuan("50.00"))
	ps, err = e.ps.Cancel(e.ctx, profitshare.ShareNoOf(o2.TradeNo), "admin")
	if err != nil || ps.Status != model.PSCancelled || ps.FinishStatus != model.PSFinishDone {
		t.Fatalf("取消后应立即解冻：%+v %v", ps, err)
	}
	if !testPlugin.ShareFinished(&channel.Channel{ID: e.ch.ID}, o2.TradeNo) {
		t.Fatal("上游应收到完结分账")
	}
	if b := e.balance(); b != yuan("150.00") {
		t.Fatalf("取消应退回预扣：%s", b)
	}
	e.verifyLedger()
}

func TestDirectChannelNoLedger(t *testing.T) {
	e := newEnv(t, func(c *model.Channel) { c.Mode = model.ChannelModeDirect })
	e.receiver("2088000000000001", "10.00", e.m.ID, model.PSBearerMerchant)
	o := e.paid(yuan("100.00"))
	v := e.share(o.TradeNo)
	if v.Reserved != 0 || v.ChannelMode != model.ChannelModeDirect {
		t.Fatalf("直清通道不预扣：%+v", v.PSOrder)
	}
	e.runDue()
	if _, err := e.refund(o, 0); err != nil {
		t.Fatal(err)
	}
	recs, _ := store.BalanceRecordsByTradeNo(e.ctx, e.a.Pool, o.TradeNo)
	for _, r := range recs {
		if r.BizType == model.BalProfitShare || r.BizType == model.BalProfitShareReturn {
			t.Fatalf("直清通道的分账不应产生余额流水：%+v", r)
		}
	}
	if v := e.share(o.TradeNo); v.Status != model.PSReturned {
		t.Fatalf("应已回退：%+v", v.PSOrder)
	}
	e.verifyLedger()
}

func TestAlarm(t *testing.T) {
	e := newEnv(t)
	e.receiver("pendingforever-1", "10.00", 0, model.PSBearerPlatform)
	o := e.paid(yuan("100.00"))
	e.runDue()
	if _, err := e.a.Pool.Exec(e.ctx, `UPDATE ps_orders SET submitted_at = now() - interval '3 days' WHERE trade_no = $1`, o.TradeNo); err != nil {
		t.Fatal(err)
	}
	n, err := e.ps.RunAlarm(e.ctx, 100)
	if err != nil || n != 1 {
		t.Fatalf("应告警 1 次：%d %v", n, err)
	}
	if n, _ = e.ps.RunAlarm(e.ctx, 100); n != 0 {
		t.Fatal("同一张单只告警一次")
	}
	if e.riskCount(model.RiskPSStuck) != 1 {
		t.Fatal("应记一条风控事件")
	}
}

// ---------------------------------------------------------------- 子通道订单

func TestSubChannelOrderShares(t *testing.T) {
	e := newEnv(t)
	// 平台代收通道下的子通道只能填不改变收款方的标识（不能覆盖子商户号与收款凭证）
	const subMch = "processing"
	name := "自有参数"
	sc, err := e.a.SubChannel.Create(e.ctx, subchannel.Input{
		ChannelID: e.ch.ID, MerchantID: e.m.ID, Name: &name, Config: map[string]string{"refund_result": subMch},
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	// 用平台参数收款的接收方（子通道 0）不适用于子通道订单；挂在子通道下的才适用
	e.receiver("2088000000000001", "10.00", 0, model.PSBearerPlatform)
	r, err := e.ps.CreateReceiver(e.ctx, profitshare.ReceiverInput{
		ChannelID: e.ch.ID, SubChannelID: sc.ID, AccountType: channel.PSAlipayUserID, Account: "2088000000000002", RateBP: bp("3.00"),
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if r.MerchantID != e.m.ID {
		t.Fatalf("挂在子通道下的接收方应自动归属子通道的商户：%+v", r)
	}
	o := e.paid(yuan("100.00"))
	if o.SubChannelID != sc.ID {
		t.Fatalf("订单应走子通道：%+v", o)
	}
	v := e.share(o.TradeNo)
	if v.SubChannelID != sc.ID || len(v.Items) != 1 || v.Items[0].ReceiverID != r.ID {
		t.Fatalf("子通道订单只应命中子通道下的接收方：%+v %+v", v.PSOrder, v.Items)
	}
	e.runDue()
	if got := testPlugin.lastSubMch.Load(); got != subMch || testPlugin.lastSubID.Load() != sc.ID {
		t.Fatalf("分账应使用叠加了子通道参数的通道：refund_result=%v sub=%d", got, testPlugin.lastSubID.Load())
	}
	if v = e.share(o.TradeNo); v.Status != model.PSSuccess {
		t.Fatalf("应分账成功：%+v", v.PSOrder)
	}
	e.verifyLedger()
}
