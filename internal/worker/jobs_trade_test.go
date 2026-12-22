package worker_test

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/app"
	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/mock"
	"github.com/nodeloc/goepay/internal/config"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/service/trade"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
	"github.com/nodeloc/goepay/internal/testutil/apptest"
	"github.com/nodeloc/goepay/internal/worker"
)

const tradeMockSecret = "mock-notify-secret-for-worker-tests-0123"

var mockOnce sync.Once

type tenv struct {
	t   *testing.T
	a   *app.App
	ctx context.Context
	m   *model.Merchant
	ch  *model.Channel
	ms  *testutil.MerchantServer
}

func newTradeEnv(t *testing.T, opts ...func(*config.Config)) *tenv {
	t.Helper()
	mockOnce.Do(func() {
		if _, ok := channel.Get("mock"); !ok {
			channel.Register(mock.New(channel.Deps{}))
		}
	})
	a := apptest.New(t, opts...)
	e := &tenv{t: t, a: a, ctx: testutil.Ctx(t), ms: testutil.NewMerchantServer(t)}
	e.m = testutil.NewMerchant(t, a.Pool)
	e.ch = testutil.NewChannel(t, a.Pool, func(c *model.Channel) { c.Config = `{"secret":"` + tradeMockSecret + `"}` })
	a.Trade.InvalidateChannels(e.ctx)
	return e
}

func (e *tenv) order(amount money.Amount, opts ...func(*trade.CreateOrderInput)) *model.Order {
	e.t.Helper()
	in := trade.CreateOrderInput{
		MerchantID: e.m.ID, BizType: model.BizAPI, PayType: "alipay", OutTradeNo: "W" + testutil.NewNo(),
		Name: "回调测试", Amount: amount, NotifyURL: e.ms.NotifyURL(), ReturnURL: e.ms.ReturnURL(),
		SignVersion: model.SignV1, ClientIP: "203.0.113.20", Device: "pc",
	}
	for _, fn := range opts {
		fn(&in)
	}
	o, err := e.a.Trade.CreateOrder(e.ctx, in)
	if err != nil {
		e.t.Fatalf("CreateOrder: %v", err)
	}
	return o
}

func (e *tenv) paid(amount money.Amount, opts ...func(*trade.CreateOrderInput)) *model.Order {
	e.t.Helper()
	o := e.order(amount, opts...)
	p, err := e.a.Trade.MarkPaid(e.ctx, o.TradeNo, channel.PaidInfo{APITradeNo: "API" + o.TradeNo, Buyer: "buyer-1", Amount: o.PayAmount})
	if err != nil {
		e.t.Fatalf("MarkPaid: %v", err)
	}
	return p
}

func (e *tenv) task(tradeNo string) *model.NotifyTask {
	e.t.Helper()
	tk, err := store.NotifyTaskGetByTradeNo(e.ctx, e.a.Pool, tradeNo)
	if err != nil {
		e.t.Fatalf("NotifyTaskGetByTradeNo: %v", err)
	}
	return tk
}

func (e *tenv) runOnce(n *worker.Notifier) int {
	e.t.Helper()
	cnt, err := n.RunOnce(e.ctx)
	if err != nil {
		e.t.Fatalf("RunOnce: %v", err)
	}
	return cnt
}

// md5Sign 是商户侧按协议独立实现的 MD5 签名。
func md5Sign(v url.Values, key string) string {
	keys := make([]string, 0, len(v))
	for k := range v {
		if k != "sign" && k != "sign_type" && v.Get(k) != "" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+v.Get(k))
	}
	sum := md5.Sum([]byte(strings.Join(parts, "&") + key))
	return hex.EncodeToString(sum[:])
}

func TestNotifyDeliversSignedCallback(t *testing.T) {
	e := newTradeEnv(t)
	o := e.paid(1234, func(in *trade.CreateOrderInput) { in.Param = "uid=7" })
	n := worker.NewNotifier(e.a)

	if got := e.runOnce(n); got != 1 {
		t.Fatalf("应投递 1 个任务，得到 %d", got)
	}
	cbs := e.ms.Callbacks()
	if len(cbs) != 1 || cbs[0].Method != "GET" || cbs[0].Path != "/notify" {
		t.Fatalf("商户应收到一次 GET 回调：%+v", cbs)
	}
	q := cbs[0].Query
	if q.Get("trade_no") != o.TradeNo || q.Get("out_trade_no") != o.OutTradeNo || q.Get("money") != "12.34" ||
		q.Get("trade_status") != "TRADE_SUCCESS" || q.Get("type") != "alipay" || q.Get("param") != "uid=7" {
		t.Fatalf("回调参数不正确：%v", q)
	}
	if q.Get("sign_type") != "MD5" || md5Sign(q, testutil.TestAPIKey) != q.Get("sign") {
		t.Fatalf("商户侧验签失败：%v", q)
	}
	tk := e.task(o.TradeNo)
	if tk.Status != model.NotifySuccess || tk.Attempts != 1 || tk.LastCode != 200 || tk.LastError != "" {
		t.Fatalf("任务应记为成功：%+v", tk)
	}
	// 已成功的任务不会再投递
	if got := e.runOnce(n); got != 0 || e.ms.Count() != 1 {
		t.Fatalf("成功后不应重复投递：%d", got)
	}

	// 应答带空白与大小写差异也算成功；notify_url 自带查询串时用 & 拼接
	e.ms.Respond(200, " SUCCESS\n")
	o2 := e.paid(100, func(in *trade.CreateOrderInput) { in.NotifyURL = e.ms.NotifyURL() + "?from=shop" })
	e.runOnce(n)
	if tk := e.task(o2.TradeNo); tk.Status != model.NotifySuccess {
		t.Fatalf("去空白后等于 success 即成功：%+v", tk)
	}
	last := e.ms.Callbacks()[e.ms.Count()-1]
	if last.Query.Get("from") != "shop" || last.Query.Get("trade_no") != o2.TradeNo {
		t.Fatalf("自带查询串的 notify_url 拼接不正确：%v", last.Query)
	}
}

func TestNotifyRetrySchedule(t *testing.T) {
	e := newTradeEnv(t)
	e.ms.Respond(500, "error")
	o := e.paid(500)

	// 数据库时间精度为微秒，时钟先对齐，便于精确比较
	clock := testutil.NewClock(time.Now().Add(time.Second).Truncate(time.Microsecond))
	n := worker.NewNotifier(e.a)
	n.Now = clock.Now

	// 第 1 次立即投递；之后依次间隔 1 分钟、9 分钟、40 分钟、1 小时；第 5 次失败后放弃
	waits := []time.Duration{time.Minute, 9 * time.Minute, 40 * time.Minute, time.Hour}
	for i, wait := range waits {
		if got := e.runOnce(n); got != 1 {
			t.Fatalf("第 %d 次应投递 1 个任务，得到 %d", i+1, got)
		}
		tk := e.task(o.TradeNo)
		if tk.Status != model.NotifyPending || tk.Attempts != i+1 || tk.LastCode != 500 {
			t.Fatalf("第 %d 次失败后：%+v", i+1, tk)
		}
		if want := clock.Now().Add(wait); !tk.NextAt.Equal(want) {
			t.Fatalf("第 %d 次失败后下次重试应在 %v 之后，得到 %v", i+1, wait, tk.NextAt.Sub(clock.Now()))
		}
		// 还差 1 秒到期：不投递
		clock.Advance(wait - time.Second)
		if got := e.runOnce(n); got != 0 {
			t.Fatalf("未到重试时间不应投递（第 %d 次之后）", i+1)
		}
		clock.Advance(time.Second)
	}
	if got := e.runOnce(n); got != 1 {
		t.Fatalf("第 5 次应投递，得到 %d", got)
	}
	tk := e.task(o.TradeNo)
	if tk.Status != model.NotifyAbandoned || tk.Attempts != 5 {
		t.Fatalf("第 5 次失败后应放弃：%+v", tk)
	}
	if e.ms.Count() != 5 {
		t.Fatalf("商户应共收到 5 次回调，得到 %d", e.ms.Count())
	}
	if strings.Contains(tk.LastError, "sign=") || strings.Contains(tk.LastError, testutil.TestAPIKey) {
		t.Fatalf("失败原因里不得出现签名或密钥：%s", tk.LastError)
	}
	clock.Advance(24 * time.Hour)
	if got := e.runOnce(n); got != 0 {
		t.Fatal("放弃后不应再投递")
	}

	// 手动重发：商户恢复后一次成功
	e.ms.Respond(200, "success")
	if err := e.a.Trade.Renotify(e.ctx, o.TradeNo); err != nil {
		t.Fatal(err)
	}
	clock.Set(time.Now().Add(time.Second))
	if got := e.runOnce(n); got != 1 {
		t.Fatalf("重发后应投递：%d", got)
	}
	if tk := e.task(o.TradeNo); tk.Status != model.NotifySuccess || tk.Attempts != 6 {
		t.Fatalf("重发成功：%+v", tk)
	}
}

func TestNotifyMaxAttemptsAndRecovery(t *testing.T) {
	e := newTradeEnv(t)
	if err := e.a.Conf.Set(e.ctx, sysconf.KeyNotifyMaxAttempts, "2"); err != nil {
		t.Fatal(err)
	}
	clock := testutil.NewClock(time.Now().Add(time.Second))
	n := worker.NewNotifier(e.a)
	n.Now = clock.Now

	// 前一次失败、第二次成功
	var calls int
	e.ms.RespondFunc(func(testutil.Callback) (int, string) {
		calls++
		if calls == 1 {
			return 200, "not yet"
		}
		return 200, "success"
	})
	o := e.paid(100)
	e.runOnce(n)
	if tk := e.task(o.TradeNo); tk.Status != model.NotifyPending || !strings.Contains(tk.LastError, "not yet") {
		t.Fatalf("第一次失败应记录商户的应答片段：%+v", tk)
	}
	clock.Advance(time.Minute)
	e.runOnce(n)
	if tk := e.task(o.TradeNo); tk.Status != model.NotifySuccess || tk.Attempts != 2 {
		t.Fatalf("第二次应成功：%+v", tk)
	}

	// 最大尝试次数为 2：两次失败后放弃
	e.ms.Respond(200, "fail")
	o2 := e.paid(100)
	e.runOnce(n)
	clock.Advance(time.Minute)
	e.runOnce(n)
	if tk := e.task(o2.TradeNo); tk.Status != model.NotifyAbandoned || tk.Attempts != 2 {
		t.Fatalf("达到最大尝试次数应放弃：%+v", tk)
	}
}

func TestNotifyRejectsSSRFTarget(t *testing.T) {
	// 生产配置：不允许回调内网 / 回环地址。商户服务器监听在 127.0.0.1，必须被拒绝
	e := newTradeEnv(t, func(c *config.Config) { c.AllowPrivateNotify = false })
	o := e.paid(100)
	internal := e.paid(100, func(in *trade.CreateOrderInput) { in.NotifyURL = "http://10.0.0.8:8080/internal/admin" })
	meta := e.paid(100, func(in *trade.CreateOrderInput) { in.NotifyURL = "http://169.254.169.254/latest/meta-data/" })

	n := worker.NewNotifier(e.a)
	if got := e.runOnce(n); got != 3 {
		t.Fatalf("应处理 3 个任务，得到 %d", got)
	}
	if e.ms.Count() != 0 {
		t.Fatalf("回环地址上的服务不应收到任何请求，收到 %d 次", e.ms.Count())
	}
	for _, no := range []string{o.TradeNo, internal.TradeNo, meta.TradeNo} {
		tk := e.task(no)
		if tk.Status != model.NotifyAbandoned || tk.Attempts != 1 || !strings.Contains(tk.LastError, "已拒绝访问") {
			t.Fatalf("指向内网的回调应直接放弃：%+v", tk)
		}
	}
}

func TestNotifyTimeoutAndConcurrency(t *testing.T) {
	e := newTradeEnv(t)
	if err := e.a.Conf.Set(e.ctx, sysconf.KeyNotifyTimeoutSeconds, "1"); err != nil {
		t.Fatal(err)
	}
	// 20 笔订单并发投递
	var nos []string
	for i := 0; i < 20; i++ {
		nos = append(nos, e.paid(100).TradeNo)
	}
	n := worker.NewNotifier(e.a)
	n.Workers = 8
	for i := 0; i < 5 && e.ms.Count() < 20; i++ {
		e.runOnce(n)
	}
	if e.ms.Count() != 20 {
		t.Fatalf("应全部投递：%d", e.ms.Count())
	}
	for _, no := range nos {
		if e.task(no).Status != model.NotifySuccess {
			t.Fatalf("订单 %s 的回调应成功", no)
		}
	}

	// 商户超时：记为失败并安排重试
	e.ms.Delay(3 * time.Second)
	o := e.paid(100)
	start := time.Now()
	e.runOnce(n)
	if d := time.Since(start); d > 2500*time.Millisecond {
		t.Fatalf("超时应在约 1 秒后放弃等待，用了 %v", d)
	}
	if tk := e.task(o.TradeNo); tk.Status != model.NotifyPending || tk.Attempts != 1 || !strings.Contains(tk.LastError, "超时") {
		t.Fatalf("超时应记为失败：%+v", tk)
	}
}

func TestNotifyLoopWakesOnPayment(t *testing.T) {
	e := newTradeEnv(t)
	n := worker.NewNotifier(e.a)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- n.Run(ctx) }()
	time.Sleep(100 * time.Millisecond)

	o := e.paid(100)
	if !e.ms.WaitCount(1, 5*time.Second) {
		t.Fatal("支付成功后循环应自动投递回调")
	}
	waitFor(t, "任务记为成功", func() bool { return e.task(o.TradeNo).Status == model.NotifySuccess })
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("循环应正常退出：%v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("循环未在取消后退出")
	}
}

func TestTradeJobs(t *testing.T) {
	e := newTradeEnv(t)
	s := worker.NewFromApp(e.a)
	names := map[string]bool{}
	for _, j := range s.Jobs() {
		names[j.Name] = true
	}
	for _, want := range []string{"order_expire", "order_query", "refund_query", "cleanup"} {
		if !names[want] {
			t.Fatalf("任务 %s 未注册", want)
		}
	}
	var hasLoop bool
	for _, l := range s.Loops() {
		hasLoop = hasLoop || l.Name == "notify"
	}
	if !hasLoop {
		t.Fatal("常驻循环 notify 未注册")
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := e.a.Pool.Exec(e.ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	get := func(no string) *model.Order {
		t.Helper()
		o, err := store.OrderGet(e.ctx, e.a.Pool, no)
		if err != nil {
			t.Fatal(err)
		}
		return o
	}

	// order_expire：只关闭超时的订单
	old, fresh := e.order(100), e.order(100)
	exec(`UPDATE orders SET expire_at = now() - interval '1 second' WHERE trade_no = $1`, old.TradeNo)
	if err := s.RunNow(e.ctx, "order_expire"); err != nil {
		t.Fatal(err)
	}
	if !get(old.TradeNo).IsClosed() || get(fresh.TradeNo).IsClosed() {
		t.Fatal("order_expire 应只关闭超时订单")
	}

	// order_query：上游已支付的订单被补单；太新的订单（<30 秒）与不在窗口内的不查
	q1, q2, q3 := e.order(300), e.order(300), e.order(300)
	exec(`UPDATE orders SET created_at = now() - interval '2 minutes' WHERE trade_no = $1`, q1.TradeNo)
	exec(`UPDATE orders SET created_at = now() - interval '3 hours' WHERE trade_no = $1`, q3.TradeNo)
	if err := s.RunNow(e.ctx, "order_query"); err != nil {
		t.Fatal(err)
	}
	if get(q1.TradeNo).Status != model.OrderUnpaid {
		t.Fatal("上游未支付时不应补单")
	}
	exec(`UPDATE channels SET config = $1 WHERE id = $2`, `{"secret":"`+tradeMockSecret+`","query_paid":"1"}`, e.ch.ID)
	e.a.Trade.InvalidateChannels(e.ctx)
	// 同一订单两次查单有最小间隔：立即再跑不会重复查
	if err := s.RunNow(e.ctx, "order_query"); err != nil {
		t.Fatal(err)
	}
	if get(q1.TradeNo).Status != model.OrderUnpaid {
		t.Fatal("最小间隔内不应重复查单")
	}
	if err := e.a.Conf.Set(e.ctx, sysconf.KeyOrderQueryIntervalSeconds, "10"); err != nil {
		t.Fatal(err)
	}
	if err := e.a.Cache.Del(e.ctx, "oq:"+q1.TradeNo); err != nil {
		t.Fatal(err)
	}
	if err := s.RunNow(e.ctx, "order_query"); err != nil {
		t.Fatal(err)
	}
	if get(q1.TradeNo).Status != model.OrderPaid {
		t.Fatal("order_query 应把上游已支付的订单补单")
	}
	if get(q2.TradeNo).Status != model.OrderUnpaid || get(q3.TradeNo).Status != model.OrderUnpaid {
		t.Fatal("刚创建的与超出窗口的订单不应被查单")
	}
	if bal, _ := e.a.Ledger.Balance(e.ctx, e.m.ID); bal != 300 {
		t.Fatalf("补单应入账一次：%s", bal)
	}

	// refund_query：处理中的退款被收敛
	rf, err := e.a.Trade.Refund(e.ctx, trade.RefundInput{MerchantID: e.m.ID, TradeNo: q1.TradeNo, Amount: 100, Reason: "mock:processing"})
	if err != nil || rf.Status != model.RefundProcessing {
		t.Fatalf("退款应处于处理中：%v %+v", err, rf)
	}
	exec(`UPDATE refunds SET created_at = now() - interval '5 minutes' WHERE refund_no = $1`, rf.RefundNo)
	if err := s.RunNow(e.ctx, "refund_query"); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.RefundGet(e.ctx, e.a.Pool, rf.RefundNo); got.Status != model.RefundSuccess {
		t.Fatalf("refund_query 应收敛退款：%+v", got)
	}

	// cleanup：按保留天数清理
	stale := e.order(100)
	exec(`UPDATE orders SET created_at = now() - interval '30 days' WHERE trade_no = $1`, stale.TradeNo)
	exec(`UPDATE notify_tasks SET status = 1, created_at = now() - interval '400 days' WHERE trade_no = $1`, q1.TradeNo)
	exec(`INSERT INTO risk_events (merchant_id, kind, content, created_at) VALUES ($1, 'keyword', 'old', now() - interval '400 days')`, e.m.ID)
	exec(`INSERT INTO blacklist (kind, content, expire_at) VALUES (1, '192.0.2.77', now() - interval '1 hour'), (1, '192.0.2.78', NULL)`)
	st, err := worker.Cleanup(e.ctx, e.a.Pool, e.a.Conf, e.a.Risk, e.a.Now())
	if err != nil {
		t.Fatal(err)
	}
	if st.UnpaidOrders != 1 || st.NotifyTasks != 1 || st.RiskEvents != 1 || st.Blacklist != 1 {
		t.Fatalf("清理数量不正确：%+v", st)
	}
	if _, err := store.OrderGet(e.ctx, e.a.Pool, stale.TradeNo); err == nil {
		t.Fatal("过期的未支付订单应被清理")
	}
	if get(q1.TradeNo).Status == model.OrderUnpaid || get(fresh.TradeNo) == nil {
		t.Fatal("已支付的订单与未过期的订单不得被清理")
	}
	if err := s.RunNow(e.ctx, "cleanup"); err != nil {
		t.Fatal(err)
	}
}

// cleanup 分批删除：每批最多 CleanupBatch 行，循环到删完为止；未支付订单无论是否已关闭都会被清理。
func TestCleanupDeletesInBatches(t *testing.T) {
	e := newTradeEnv(t)
	oldBatch, oldPause := worker.CleanupBatch, worker.CleanupPause
	worker.CleanupBatch, worker.CleanupPause = 2, time.Millisecond
	t.Cleanup(func() { worker.CleanupBatch, worker.CleanupPause = oldBatch, oldPause })
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := e.a.Pool.Exec(e.ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 5; i++ {
		o := e.order(100)
		// 已关闭的过期未支付订单（走 status = 0 的部分索引，不再只看未关闭的）
		exec(`UPDATE orders SET created_at = now() - interval '30 days', closed_at = now() - interval '30 days' WHERE trade_no = $1`, o.TradeNo)
		p := e.paid(100)
		exec(`UPDATE notify_tasks SET status = 1, created_at = now() - interval '400 days' WHERE trade_no = $1`, p.TradeNo)
		exec(`INSERT INTO risk_events (merchant_id, kind, content, created_at) VALUES ($1, 'keyword', 'old', now() - interval '400 days')`, e.m.ID)
		exec(`INSERT INTO audit_logs (actor_type, action, created_at) VALUES (0, 'old', now() - interval '400 days')`)
	}
	fresh := e.order(100)
	st, err := worker.Cleanup(e.ctx, e.a.Pool, e.a.Conf, e.a.Risk, e.a.Now())
	if err != nil {
		t.Fatal(err)
	}
	if st.UnpaidOrders != 5 || st.NotifyTasks != 5 || st.RiskEvents != 5 || st.AuditLogs != 5 {
		t.Fatalf("分批清理应删完全部过期数据：%+v", st)
	}
	if _, err := store.OrderGet(e.ctx, e.a.Pool, fresh.TradeNo); err != nil {
		t.Fatal("未过期的订单不得被清理")
	}
}

// 一个商户的回调地址很慢（每次都超时）时，其它商户的回调不被拖慢：认领按商户轮转，单商户在途数有上限。
// 修复前只按 next_at 取任务，慢商户更早到期的任务会占满全部并发，正常商户要等慢请求超时后才轮得到。
func TestNotifySlowMerchantDoesNotBlockOthers(t *testing.T) {
	e := newTradeEnv(t)
	if err := e.a.Conf.Set(e.ctx, sysconf.KeyNotifyTimeoutSeconds, "2"); err != nil {
		t.Fatal(err)
	}
	slowSrv := testutil.NewMerchantServer(t)
	slowSrv.Delay(5 * time.Second)
	slow := testutil.NewMerchant(t, e.a.Pool)
	for i := 0; i < 6; i++ { // 慢商户的任务都更早到期
		e.paid(100, func(in *trade.CreateOrderInput) { in.MerchantID, in.NotifyURL = slow.ID, slowSrv.NotifyURL() })
	}
	var fast []string
	for i := 0; i < 3; i++ {
		m := testutil.NewMerchant(t, e.a.Pool)
		for j := 0; j < 2; j++ {
			fast = append(fast, e.paid(100, func(in *trade.CreateOrderInput) { in.MerchantID = m.ID }).TradeNo)
		}
	}

	n := worker.NewNotifier(e.a)
	n.Workers = 4 // 单商户上限默认 Workers/4 = 1
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	start := time.Now()
	go func() { done <- n.Run(ctx) }()
	ok := e.ms.WaitCount(len(fast), 1500*time.Millisecond)
	elapsed := time.Since(start)
	cancel()
	<-done
	if !ok {
		t.Fatalf("正常商户的 %d 个回调应在慢商户超时（2 秒）之前送达，%v 内只收到 %d 个", len(fast), elapsed, e.ms.Count())
	}
	for _, no := range fast {
		if tk := e.task(no); tk.Status != model.NotifySuccess {
			t.Fatalf("正常商户的回调应成功：%+v", tk)
		}
	}
	if c := slowSrv.Count(); c > 1 {
		t.Fatalf("慢商户同时在途的投递不应超过 1 个，实际发出了 %d 个", c)
	}
}

// 同一目标主机连续失败达到阈值后熔断：后续任务不发请求、不计次数，直接延后；熔断结束后探测成功即恢复。
func TestNotifyHostCircuitBreaker(t *testing.T) {
	e := newTradeEnv(t)
	e.ms.Respond(503, "busy")
	var nos []string
	for i := 0; i < 5; i++ {
		nos = append(nos, e.paid(100).TradeNo)
	}
	clock := testutil.NewClock(time.Now().Add(time.Second).Truncate(time.Microsecond))
	n := worker.NewNotifier(e.a)
	n.Now = clock.Now
	n.Workers = 2 // 单商户上限 1：逐个投递，结果确定
	n.BreakerThreshold, n.BreakerCooldown = 2, time.Minute

	if got := e.runOnce(n); got != 5 {
		t.Fatalf("应处理 5 个任务，得到 %d", got)
	}
	if c := e.ms.Count(); c != 2 {
		t.Fatalf("连续失败 2 次后应熔断，不再发请求：实际请求 %d 次", c)
	}
	deferred := 0
	for _, no := range nos {
		tk := e.task(no)
		if tk.Attempts == 0 {
			deferred++
			if !strings.Contains(tk.LastError, "暂停投递") || tk.NextAt.Before(clock.Now().Add(time.Minute)) || tk.NextAt.After(clock.Now().Add(time.Minute+13*time.Second)) {
				t.Fatalf("熔断期间的任务应延后到熔断结束、不计次数：%+v", tk)
			}
		}
	}
	if deferred != 3 {
		t.Fatalf("应有 3 个任务被熔断延后，实际 %d", deferred)
	}

	// 熔断结束、商户恢复：探测成功后全部送达
	e.ms.Respond(200, "<p>result: success</p>") // 与易支付一致：响应中包含 success 即成功
	clock.Advance(2 * time.Minute)
	if got := e.runOnce(n); got != 5 {
		t.Fatalf("熔断结束后应处理全部 5 个任务，得到 %d", got)
	}
	for _, no := range nos {
		if tk := e.task(no); tk.Status != model.NotifySuccess {
			t.Fatalf("恢复后应投递成功：%+v", tk)
		}
	}
}

// 熔断按商户隔离：别的商户把 notify_url 指到同一个主机并不断失败，不影响本商户的回调。
func TestNotifyBreakerIsPerMerchant(t *testing.T) {
	e := newTradeEnv(t)
	other := testutil.NewMerchant(t, e.a.Pool)
	e.ms.Respond(503, "busy")
	for i := 0; i < 3; i++ {
		e.paid(100, func(in *trade.CreateOrderInput) { in.MerchantID = other.ID })
	}
	clock := testutil.NewClock(time.Now().Add(time.Second).Truncate(time.Microsecond))
	n := worker.NewNotifier(e.a)
	n.Now, n.Workers, n.BreakerThreshold, n.BreakerCooldown = clock.Now, 2, 2, time.Hour
	e.runOnce(n)
	if c := e.ms.Count(); c != 2 {
		t.Fatalf("对方商户应已熔断：请求 %d 次", c)
	}
	e.ms.Respond(200, "success")
	o := e.paid(100)
	clock.Advance(time.Second)
	e.runOnce(n)
	if tk := e.task(o.TradeNo); tk.Status != model.NotifySuccess {
		t.Fatalf("本商户的回调不应受别人的熔断影响：%+v", tk)
	}
}

// 熔断延后不计次数，但不能无限延后：超过最大时长就放弃；之后手动重发会绕过熔断真正请求一次。
func TestNotifyDeferredTaskExpiresAndCanBeResent(t *testing.T) {
	e := newTradeEnv(t)
	e.ms.Respond(503, "busy")
	clock := testutil.NewClock(time.Now().Add(time.Second).Truncate(time.Microsecond))
	n := worker.NewNotifier(e.a)
	n.Now, n.Workers, n.BreakerThreshold, n.BreakerCooldown = clock.Now, 2, 1, 72*time.Hour
	e.paid(100)
	e.runOnce(n) // 打开熔断
	o := e.paid(100)
	clock.Advance(time.Second)
	e.runOnce(n)
	if tk := e.task(o.TradeNo); tk.Status != model.NotifyPending || tk.Attempts != 0 {
		t.Fatalf("未超龄的任务应延后：%+v", tk)
	}
	if _, err := e.a.Pool.Exec(e.ctx, `UPDATE notify_tasks SET created_at = $2, next_at = $3 WHERE trade_no = $1`,
		o.TradeNo, clock.Now().Add(-25*time.Hour), clock.Now()); err != nil {
		t.Fatal(err)
	}
	e.runOnce(n)
	if tk := e.task(o.TradeNo); tk.Status != model.NotifyAbandoned || !strings.Contains(tk.LastError, "手动重发") {
		t.Fatalf("超龄任务应放弃：%+v", tk)
	}
	e.ms.Respond(200, "success")
	before := e.ms.Count()
	if hit, err := store.NotifyTaskReset(e.ctx, e.a.Pool, o.TradeNo, clock.Now()); err != nil || !hit {
		t.Fatal(hit, err)
	}
	e.runOnce(n)
	if tk := e.task(o.TradeNo); tk.Status != model.NotifySuccess || e.ms.Count() != before+1 {
		t.Fatalf("手动重发应绕过熔断并送达：%+v", tk)
	}
}

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// 投递过程中的 panic 只算这个任务失败一次，不带走进程；商户可见的错误里没有调用栈。
func TestNotifyPanicIsOneFailedAttempt(t *testing.T) {
	e := newTradeEnv(t)
	o := e.paid(100)
	n := worker.NewNotifier(e.a)
	n.HTTP = &http.Client{Transport: rtFunc(func(*http.Request) (*http.Response, error) { panic("投递炸了") })}
	e.runOnce(n)
	if tk := e.task(o.TradeNo); tk.Status != model.NotifyPending || tk.Attempts != 1 || tk.LastError != "系统内部错误" {
		t.Fatalf("panic 应记为一次失败：%+v", tk)
	}
}

// 「回调超时」调到 10 秒以上要真的生效：App 的客户端自身的超时不能先到。
func TestNotifyClientAllowsMaxConfiguredTimeout(t *testing.T) {
	e := newTradeEnv(t)
	const max = 30 * time.Second
	for _, key := range []string{sysconf.KeyNotifyTimeoutSeconds, sysconf.KeyNotifyFirstTimeoutSeconds} {
		if err := e.a.Conf.Set(e.ctx, key, "30"); err != nil {
			t.Fatal(err)
		}
	}
	if e.a.NotifyHTTP.Timeout <= max {
		t.Fatalf("客户端超时 %v 应大于可配置的最大值 %v", e.a.NotifyHTTP.Timeout, max)
	}
	if tr := e.a.NotifyHTTP.Transport.(*http.Transport); tr.ResponseHeaderTimeout <= max {
		t.Fatalf("响应头超时 %v 应大于 %v", tr.ResponseHeaderTimeout, max)
	}
}
