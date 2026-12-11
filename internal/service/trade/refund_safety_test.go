package trade_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
	"github.com/nodeloc/goepay/internal/channel/mock"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/ledger"
	"github.com/nodeloc/goepay/internal/service/trade"
	"github.com/nodeloc/goepay/internal/store"
)

// scripted 是只实现 Refunder（不实现 RefundQuerier）的测试插件，退款结果由 next 决定，并统计调用次数。
// 名为 nqtest 的不声明幂等（相当于易支付上游插件），nqidem 声明「Refund 以 RefundNo 幂等」。
type scripted struct {
	mock  *mock.Plugin
	name  string
	calls atomic.Int32
	mu    sync.Mutex
	next  func(n int32) (*channel.RefundResult, error)
}

func (p *scripted) Info() channel.Info {
	i := p.mock.Info()
	i.Name = p.name
	return i
}

func (p *scripted) Submit(ctx context.Context, req *channel.PayRequest) (*channel.PayResult, error) {
	return p.mock.Submit(ctx, req)
}

func (p *scripted) Notify(ctx context.Context, req *channel.NotifyRequest) (*channel.NotifyResult, error) {
	return p.mock.Notify(ctx, req)
}

func (p *scripted) Refund(context.Context, *channel.RefundRequest) (*channel.RefundResult, error) {
	n := p.calls.Add(1)
	p.mu.Lock()
	fn := p.next
	p.mu.Unlock()
	return fn(n)
}

func (p *scripted) script(fn func(n int32) (*channel.RefundResult, error)) {
	p.mu.Lock()
	p.next = fn
	p.mu.Unlock()
	p.calls.Store(0)
}

type idemScripted struct{ *scripted }

func (idemScripted) RefundIdempotent() bool { return true }

var (
	scriptedOnce sync.Once
	nqPlugin     = &scripted{name: "nqtest"}
	idemPlugin   = idemScripted{&scripted{name: "nqidem"}}
)

func registerScripted() {
	scriptedOnce.Do(func() {
		nqPlugin.mock = mock.New(channel.Deps{})
		idemPlugin.mock = mock.New(channel.Deps{})
		channel.Register(nqPlugin)
		channel.Register(idemPlugin)
	})
}

var errUnknown = &chutil.NetError{Err: errors.New("测试：应答丢失")}

func (e *env) riskEvents(kind string) int64 {
	e.t.Helper()
	_, n, err := store.RiskEventList(e.ctx, e.a.Pool, store.RiskEventFilter{MerchantID: e.m.ID, Kind: kind}, store.Page{})
	if err != nil {
		e.t.Fatal(err)
	}
	return n
}

// 问题 1（修复前失败：处理中的退款被 RefundSync 用 Refund 重发，上游收到两次退款请求）：
// 不支持查询、也没有声明幂等的通道，结果未知的退款不自动重发，转为异常待人工并告警。
func TestRefundNoQuerierNotResent(t *testing.T) {
	registerScripted()
	e := newEnv(t, func(c *model.Channel) { c.Plugin = "nqtest" })
	nqPlugin.script(func(int32) (*channel.RefundResult, error) { return nil, errUnknown })
	o := e.paid(1000)
	rf, err := e.refund(o.TradeNo, 400, "NQ-1")
	if err != nil || rf.Status != model.RefundProcessing {
		t.Fatalf("结果未知应保持处理中：%v %+v", err, rf)
	}
	st, err := e.a.Trade.SyncRefunds(e.ctx, 0, 10)
	if err != nil || st.Checked != 1 {
		t.Fatalf("SyncRefunds：%v %+v", err, st)
	}
	if n := nqPlugin.calls.Load(); n != 1 {
		t.Fatalf("不能自动重发退款：上游收到 %d 次", n)
	}
	got, _ := e.a.Trade.FindRefund(e.ctx, e.m.ID, rf.RefundNo, "")
	if got.Status != model.RefundAbnormal || got.ErrMsg == "" || got.FinishedAt != nil {
		t.Fatalf("应转为异常待人工：%+v", got)
	}
	if e.balance() != 600 || e.getOrder(o.TradeNo).Refunded != 400 {
		t.Fatalf("异常待人工不补偿：余额 %s", e.balance())
	}
	if e.riskEvents(model.RiskRefundManual) != 1 {
		t.Fatal("应记风控事件转人工")
	}
	// 之后的查询任务不再碰它，也不重复告警
	if st, _ := e.a.Trade.SyncRefunds(e.ctx, 0, 10); st.Checked != 0 || nqPlugin.calls.Load() != 1 || e.riskEvents(model.RiskRefundManual) != 1 {
		t.Fatalf("异常待人工不再自动处理：%+v", st)
	}
	// 未出结果时不能冻结 / 解冻
	wantBiz(t, e.a.Trade.Freeze(e.ctx, o.TradeNo), 422)
	e.verifyLedger()
}

// 问题 1：声明了幂等的通道可以用原单号重发；重发得到的「失败」不作为终态（首次请求可能已经退款）。
func TestRefundIdempotentResend(t *testing.T) {
	registerScripted()
	e := newEnv(t, func(c *model.Channel) { c.Plugin = "nqidem" })
	idemPlugin.script(func(n int32) (*channel.RefundResult, error) {
		if n == 1 {
			return nil, errUnknown
		}
		return &channel.RefundResult{Status: channel.StatusFailed, Msg: "已全额退款"}, nil
	})
	o := e.paid(1000)
	rf, err := e.refund(o.TradeNo, 1000, "ID-1")
	if err != nil || rf.Status != model.RefundProcessing {
		t.Fatalf("%v %+v", err, rf)
	}
	got, err := e.a.Trade.RefundSync(e.ctx, rf.RefundNo)
	if err != nil || got.Status != model.RefundAbnormal || idemPlugin.calls.Load() != 2 {
		t.Fatalf("重发被拒绝应转异常待人工而不是失败补偿：%v %+v", err, got)
	}
	if e.balance() != 0 {
		t.Fatalf("不应补偿：%s", e.balance())
	}

	// 重发成功：正常收敛为成功
	idemPlugin.script(func(n int32) (*channel.RefundResult, error) {
		if n == 1 {
			return nil, errUnknown
		}
		return &channel.RefundResult{Status: channel.StatusSuccess, APIRefundNo: "UP1"}, nil
	})
	e.give(1000)
	o2 := e.paid(1000)
	rf2, _ := e.refund(o2.TradeNo, 500, "ID-2")
	if got, err := e.a.Trade.RefundSync(e.ctx, rf2.RefundNo); err != nil || got.Status != model.RefundSuccess {
		t.Fatalf("重发成功：%v %+v", err, got)
	}
	e.verifyLedger()
}

// 问题 3（修复前失败：ABNORMAL 被当作失败补偿，平台替商户承担了已经扣出的钱）：
// 上游「异常」转为异常待人工，不补偿；管理员可以标记成功或确认失败并补偿。对商户按处理中展示。
func TestRefundAbnormalManualResolve(t *testing.T) {
	e := newEnv(t)
	o := e.paid(1000)
	rf, err := e.refund(o.TradeNo, 400, "AB-1", func(in *trade.RefundInput) { in.Reason = "mock:abnormal" })
	if err != nil || rf.Status != model.RefundAbnormal {
		t.Fatalf("上游异常应转异常待人工：%v %+v", err, rf)
	}
	if model.RefundPublicStatus(rf.Status) != model.RefundProcessing {
		t.Fatal("对外应按处理中展示")
	}
	if e.balance() != 600 || e.getOrder(o.TradeNo).Refunded != 400 || e.riskEvents(model.RiskRefundManual) != 1 {
		t.Fatalf("不补偿并告警：余额 %s", e.balance())
	}
	// 同一单号重试：原样返回
	if again, err := e.refund(o.TradeNo, 400, "AB-1"); err != nil || again.Status != model.RefundAbnormal {
		t.Fatalf("幂等：%v %+v", err, again)
	}
	// 「同步」不改变异常待人工
	if got, err := e.a.Trade.RefundSync(e.ctx, rf.RefundNo); err != nil || got.Status != model.RefundAbnormal {
		t.Fatalf("同步：%v %+v", err, got)
	}
	// 人工标记成功
	got, err := e.a.Trade.RefundResolve(e.ctx, rf.RefundNo, true, "上游核实已退款")
	if err != nil || got.Status != model.RefundSuccess || got.FinishedAt == nil {
		t.Fatalf("标记成功：%v %+v", err, got)
	}
	if e.balance() != 600 {
		t.Fatalf("标记成功不改余额：%s", e.balance())
	}
	_, err = e.a.Trade.RefundResolve(e.ctx, rf.RefundNo, false, "x")
	wantBiz(t, err, 422)

	// 人工确认失败：补偿
	rf2, _ := e.refund(o.TradeNo, 600, "AB-2", func(in *trade.RefundInput) { in.Reason = "mock:abnormal" })
	if e.balance() != 0 || rf2.Status != model.RefundAbnormal {
		t.Fatalf("第二笔：%+v 余额 %s", rf2, e.balance())
	}
	got, err = e.a.Trade.RefundResolve(e.ctx, rf2.RefundNo, false, "商户平台已关闭该退款")
	if err != nil || got.Status != model.RefundFailed || got.ErrMsg == "" {
		t.Fatalf("确认失败：%v %+v", err, got)
	}
	if e.balance() != 600 || e.getOrder(o.TradeNo).Refunded != 400 {
		t.Fatalf("确认失败应补偿：余额 %s", e.balance())
	}
	e.verifyLedger()
}

// 问题 4（修复前失败：刚发起的退款查询「查不到」就被判失败并补偿）：创建不足 5 分钟时只算处理中。
func TestRefundQueryNotFoundGrace(t *testing.T) {
	e := newEnv(t)
	e.exec(`UPDATE channels SET config = $1 WHERE id = $2`,
		`{"secret":"`+mockSecret+`","refund_result":"processing","refund_query_result":"notfound"}`, e.ch.ID)
	e.a.Trade.InvalidateChannels(e.ctx)
	o := e.paid(1000)
	rf, err := e.refund(o.TradeNo, 400, "NF-1")
	if err != nil || rf.Status != model.RefundProcessing {
		t.Fatalf("%v %+v", err, rf)
	}
	got, err := e.a.Trade.RefundSync(e.ctx, rf.RefundNo)
	if err != nil || got.Status != model.RefundProcessing || e.balance() != 600 {
		t.Fatalf("保护期内查不到应保持处理中：%v %+v", err, got)
	}
	// 过了保护期仍查不到：按失败补偿
	e.exec(`UPDATE refunds SET created_at = now() - interval '6 minutes' WHERE refund_no = $1`, rf.RefundNo)
	got, err = e.a.Trade.RefundSync(e.ctx, rf.RefundNo)
	if err != nil || got.Status != model.RefundFailed || e.balance() != 1000 {
		t.Fatalf("保护期后查不到应判失败：%v %+v 余额 %s", err, got, e.balance())
	}
	// 明确失败不受保护期影响
	e.exec(`UPDATE channels SET config = $1 WHERE id = $2`,
		`{"secret":"`+mockSecret+`","refund_result":"processing","refund_query_result":"fail"}`, e.ch.ID)
	e.a.Trade.InvalidateChannels(e.ctx)
	rf2, _ := e.refund(o.TradeNo, 400, "NF-2")
	if got, err := e.a.Trade.RefundSync(e.ctx, rf2.RefundNo); err != nil || got.Status != model.RefundFailed {
		t.Fatalf("明确失败：%v %+v", err, got)
	}
	e.verifyLedger()
}

// 问题 6（修复前失败：最终余额 -3.00）：冻结期间退款、解冻后再退剩余，「扣商户实收」模式下合计只扣商户实收。
func TestRefundAfterUnfreezeDeductsMerchantAmountOnce(t *testing.T) {
	e := newEnv(t, func(c *model.Channel) { c.RateBP = 9700 })
	o := e.paid(10000) // 商户实收 97.00
	if err := e.a.Trade.Freeze(e.ctx, o.TradeNo); err != nil {
		t.Fatal(err)
	}
	if _, err := e.refund(o.TradeNo, 5000, "", byAdmin); err != nil {
		t.Fatal(err)
	}
	if err := e.a.Trade.Unfreeze(e.ctx, o.TradeNo); err != nil {
		t.Fatal(err)
	}
	if e.balance() != 4700 {
		t.Fatalf("解冻退回 97 − 50：%s", e.balance())
	}
	rf, err := e.refund(o.TradeNo, 0, "")
	if err != nil || rf.Amount != 5000 || rf.DeductAmount != 4700 {
		t.Fatalf("解冻后退剩余只应扣 47.00：%v %+v", err, rf)
	}
	if e.balance() != 0 {
		t.Fatalf("全额退款后商户余额应为 0：%s", e.balance())
	}
	e.verifyLedger()

	// 从未冻结过的订单不受影响；冻结后没退款就解冻的也不受影响
	o2 := e.paid(10000)
	if err := e.a.Trade.Freeze(e.ctx, o2.TradeNo); err != nil {
		t.Fatal(err)
	}
	if err := e.a.Trade.Unfreeze(e.ctx, o2.TradeNo); err != nil {
		t.Fatal(err)
	}
	a, _ := e.refund(o2.TradeNo, 6000, "")
	b, _ := e.refund(o2.TradeNo, 0, "")
	if a.DeductAmount != 6000 || b.DeductAmount != 3700 || e.balance() != 0 {
		t.Fatalf("冻结又解冻（无退款）：扣 %s + %s，余额 %s", a.DeductAmount, b.DeductAmount, e.balance())
	}
	e.verifyLedger()
}

// 回归（安全审查 B1）：冻结中的订单只有平台（管理后台 / 系统）可以退款。冻结期间的退款不扣商户余额、也不检查余额，
// 修复前商户用接口（来源 API）或商户中心（来源 商户后台）就能对冻结订单发起退款，由平台垫付。
func TestRefundFrozenOrderIsPlatformOnly(t *testing.T) {
	e := newEnv(t, func(c *model.Channel) { c.RateBP = 9800 })
	o := e.paid(10000)
	// 商户把这笔收入提走之后订单被冻结：余额被扣成负数
	if _, err := e.a.Ledger.ChangeAuto(e.ctx, ledger.ChangeInput{
		MerchantID: e.m.ID, Direction: model.DirExpense, Amount: e.balance(), BizType: model.BalAdjust, Remark: "测试扣款（模拟已提现）",
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.a.Trade.Freeze(e.ctx, o.TradeNo); err != nil {
		t.Fatal(err)
	}
	bal := e.balance()
	if bal != -9800 {
		t.Fatalf("前提：冻结后余额应为 -98.00：%s", bal)
	}

	for _, src := range []int16{model.RefundSourceAPI, model.RefundSourceMerchant} {
		_, err := e.refund(o.TradeNo, 1000, "", func(in *trade.RefundInput) { in.Source = src })
		if be := wantBiz(t, err, 422); !strings.Contains(be.Msg, "冻结") {
			t.Fatalf("来源 %d：应提示订单已冻结，得到 %q", src, be.Msg)
		}
		_, err = e.refund(o.TradeNo, 0, "", func(in *trade.RefundInput) { in.Source = src })
		wantBiz(t, err, 422)
	}
	if cur := e.getOrder(o.TradeNo); cur.Refunded != 0 || cur.Status != model.OrderFrozen || e.balance() != bal {
		t.Fatalf("被拒绝的退款不应改变订单与余额：%+v 余额 %s", cur, e.balance())
	}
	var n int
	if err := e.a.Pool.QueryRow(e.ctx, `SELECT count(*) FROM refunds WHERE trade_no = $1`, o.TradeNo).Scan(&n); err != nil || n != 0 {
		t.Fatalf("不应生成退款单：%d %v", n, err)
	}

	// 管理后台照常可以退款（不扣商户余额，订单保持冻结）
	rf, err := e.refund(o.TradeNo, 3000, "", byAdmin)
	if err != nil || rf.Status != model.RefundSuccess || rf.DeductAmount != 0 {
		t.Fatalf("管理后台应可退款冻结订单：%v %+v", err, rf)
	}
	if cur := e.getOrder(o.TradeNo); cur.Refunded != 3000 || cur.Status != model.OrderFrozen || e.balance() != bal {
		t.Fatalf("后台退款后：%+v 余额 %s", cur, e.balance())
	}
	// 解冻后恢复为普通订单：商户可以按正常规则退剩余部分（要有余额）
	if err := e.a.Trade.Unfreeze(e.ctx, o.TradeNo); err != nil {
		t.Fatal(err)
	}
	_, err = e.refund(o.TradeNo, 1000, "")
	wantBiz(t, err, model.CodeInsufficientBalance)
	e.give(10000)
	if rf, err := e.refund(o.TradeNo, 1000, ""); err != nil || rf.DeductAmount != 1000 {
		t.Fatalf("解冻后商户退款应正常扣余额：%v %+v", err, rf)
	}
	e.verifyLedger()
}
