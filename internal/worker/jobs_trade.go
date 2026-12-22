package worker

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nodeloc/goepay/internal/app"
	"github.com/nodeloc/goepay/internal/cache"
	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/safego"
	"github.com/nodeloc/goepay/internal/service/risk"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/service/trade"
	"github.com/nodeloc/goepay/internal/store"
)

// 交易相关的后台任务：
//
//	notify        常驻循环：投递商户回调（docs/architecture.md 4.3）
//	order_expire  关闭超时未支付的订单，并尽力关闭上游订单
//	order_query   对近 N 分钟未支付的订单向支持查单的通道补单
//	refund_query  收敛处理中的退款
//	cleanup       清理过期的未支付订单、通知记录、风控事件、操作日志与过期黑名单

func init() {
	AddRegistrar(func(s *Scheduler, a *app.App) {
		n := NewNotifier(a)
		// 不设 Singleton：任务认领用 FOR UPDATE SKIP LOCKED + 租约，多个 worker 实例可以同时投递
		s.RegisterLoop(Loop{Name: "notify", Title: "商户回调投递", Run: n.Run})

		s.Register(Job{Name: "order_expire", Title: "关闭超时订单", Interval: time.Minute, Timeout: 5 * time.Minute,
			Run: func(ctx context.Context) error { return runOrderExpire(ctx, a.Trade) }})
		s.Register(Job{Name: "order_query", Title: "主动查单补单", Interval: time.Minute, Timeout: 5 * time.Minute,
			Run: func(ctx context.Context) error {
				_, err := a.Trade.QueryUnpaid(ctx)
				return err
			}})
		s.Register(Job{Name: "refund_query", Title: "退款结果查询", Interval: 2 * time.Minute, Timeout: 10 * time.Minute,
			Run: func(ctx context.Context) error {
				st, err := a.Trade.SyncRefunds(ctx, time.Minute, 100)
				if err != nil {
					return err
				}
				if st.Failed > 0 {
					return fmt.Errorf("有 %d 笔退款查询失败，%d 笔本轮未查（共查询 %d 笔）", st.Failed, st.Skipped, st.Checked)
				}
				return nil
			}})
		s.Register(Job{Name: "cleanup", Title: "清理过期数据", Interval: 6 * time.Hour, Timeout: 30 * time.Minute,
			Run: func(ctx context.Context) error {
				_, err := Cleanup(ctx, a.Pool, a.Conf, a.Risk, a.Now())
				return err
			}})
	})
}

func runOrderExpire(ctx context.Context, t *trade.Service) error {
	for i := 0; i < 50; i++ { // 单次运行最多关 1 万笔，剩下的留给下一轮
		n, err := t.CloseExpired(ctx, 200)
		if err != nil {
			return err
		}
		if n == 0 || ctx.Err() != nil {
			return nil
		}
	}
	return nil
}

// ---------------------------------------------------------------- cleanup

// CleanupStats 是一次清理删除的行数。
type CleanupStats struct {
	UnpaidOrders int64
	NotifyTasks  int64
	RiskEvents   int64
	AuditLogs    int64
	Blacklist    int64
}

// CleanupBatch 是清理时每批删除的行数；CleanupPause 是两批之间的停顿（让出连接与 IO，避免长时间占用）。
// 单次运行每一项最多删 CleanupMaxBatches 批，剩下的留给下一轮。测试可以调小。
var (
	CleanupBatch      = 1000
	CleanupPause      = 20 * time.Millisecond
	CleanupMaxBatches = 2000
)

// deleteInBatches 循环调用 del 直到某批删除 0 行（或达到批数上限、ctx 取消），返回累计删除行数。
func deleteInBatches(ctx context.Context, del func(limit int) (int64, error)) (int64, error) {
	var total int64
	for i := 0; i < CleanupMaxBatches; i++ {
		n, err := del(CleanupBatch)
		total += n
		if err != nil || n < int64(CleanupBatch) {
			return total, err
		}
		select {
		case <-ctx.Done():
			return total, nil
		case <-time.After(CleanupPause):
		}
	}
	return total, nil
}

// Cleanup 按系统设置的保留天数清理过期数据。各项都分批删除；某一项失败会继续清理其它项，最后返回合并的错误。
func Cleanup(ctx context.Context, pool *pgxpool.Pool, conf *sysconf.Service, rk *risk.Service, now time.Time) (CleanupStats, error) {
	var (
		st   CleanupStats
		errs []error
	)
	before := func(key string) (time.Time, bool) {
		days := conf.GetInt(ctx, key)
		if days <= 0 {
			return time.Time{}, false
		}
		return now.AddDate(0, 0, -int(days)), true
	}
	type item struct {
		key   string
		what  string
		count *int64
		del   func(t time.Time, limit int) (int64, error)
	}
	items := []item{
		{sysconf.KeyCleanupUnpaidDays, "清理未支付订单", &st.UnpaidOrders, func(t time.Time, limit int) (int64, error) {
			return store.OrdersDeleteUnpaidBefore(ctx, pool, t, limit)
		}},
		{sysconf.KeyCleanupNotifyDays, "清理通知记录", &st.NotifyTasks, func(t time.Time, limit int) (int64, error) {
			return store.NotifyTasksDeleteBefore(ctx, pool, t, limit)
		}},
		{sysconf.KeyCleanupRiskDays, "清理风控记录", &st.RiskEvents, func(t time.Time, limit int) (int64, error) {
			return store.RiskEventsDeleteBefore(ctx, pool, t, limit)
		}},
		{sysconf.KeyCleanupLogDays, "清理操作日志", &st.AuditLogs, func(t time.Time, limit int) (int64, error) {
			return store.AuditDeleteBefore(ctx, pool, t, limit)
		}},
	}
	for _, it := range items {
		t, ok := before(it.key)
		if !ok || ctx.Err() != nil {
			continue
		}
		n, err := deleteInBatches(ctx, func(limit int) (int64, error) { return it.del(t, limit) })
		*it.count = n
		if err != nil {
			errs = append(errs, fmt.Errorf("%s：%w", it.what, err))
		}
	}
	n, err := store.BlacklistDeleteExpired(ctx, pool, now)
	if err != nil {
		errs = append(errs, fmt.Errorf("清理过期黑名单：%w", err))
	}
	st.Blacklist = n
	if n > 0 && rk != nil {
		rk.Invalidate(ctx)
	}
	return st, errors.Join(errs...)
}

// ---------------------------------------------------------------- notify

// NotifyDelays 是回调失败后的重试间隔：第 1 次立即投递，之后依次间隔 1 分钟、9 分钟、40 分钟、1 小时（共 5 次，兼容易支付）。
var NotifyDelays = []time.Duration{time.Minute, 9 * time.Minute, 40 * time.Minute, time.Hour}

const (
	notifyBodyLimit = 4 << 10 // 响应体最多读 4KB
	notifyPoll      = time.Second

	defaultBreakerThreshold = 5                // 同一主机连续失败多少次后熔断
	defaultBreakerCooldown  = 30 * time.Second // 首次熔断时长；再次失败翻倍，上限 breakerMaxCooldown
	breakerMaxCooldown      = 10 * time.Minute
	breakerProbeWait        = 10 * time.Second // 半开状态下已有探测请求在途时，其余任务延后多久
	breakerFailWindow       = 10 * time.Minute // 两次失败间隔超过这个时间就重新计数

	// notifyMaxAge：创建超过这个时间的任务再遇到熔断就放弃，不再延后。熔断延后不计尝试次数，没有这个上限的话，
	// 目标主机永久失效时任务会一直排队。正常的重试日程不到 2 小时，留 24 小时足够覆盖商户的临时故障。
	notifyMaxAge = 24 * time.Hour
)

// Notifier 投递商户回调：从 notify_tasks 认领到期任务，GET 商户的 notify_url，按结果写回任务。
//
// 隔离：
//   - 认领按商户轮转，单个商户同时在途的投递数不超过 MerchantWorkers，一个商户积压或回调地址不可达不会占满全部并发；
//   - 同一商户的同一目标主机（host:port）连续失败（无响应、超时、5xx）达到阈值后熔断：熔断期间该主机的任务不发请求、
//     不计尝试次数，直接延后到熔断结束；熔断结束后先放一个探测请求，成功即恢复，失败则熔断时长翻倍；
//   - 熔断按「商户 + 主机」统计：notify_url 由商户随意填写，不能让一个商户的坏地址停掉别人的回调；
//   - 首次投递用较短的超时（系统设置「回调首次投递超时」，默认 3 秒），重试用「回调超时」。
//
// 熔断状态与商户并发计数都在进程内，多个 worker 实例各自统计。
type Notifier struct {
	Pool   *pgxpool.Pool
	Cache  *cache.Cache
	Trade  *trade.Service
	Conf   *sysconf.Service
	HTTP   *http.Client // 必须是防 SSRF 的客户端（App.NotifyHTTP）
	Logger *slog.Logger
	Now    func() time.Time

	Workers         int // 并发投递数
	MerchantWorkers int // 单个商户同时在途的投递数上限，默认 Workers/4（至少 1）

	BreakerThreshold int           // 熔断阈值（连续失败次数），默认 5
	BreakerCooldown  time.Duration // 首次熔断时长，默认 30 秒

	mu       sync.Mutex
	inflight map[int64]int // 商户 → 本实例在途的投递数
	hosts    map[breakerKey]*hostState
}

// breakerKey 是熔断状态的键。
type breakerKey struct {
	merchantID int64
	host       string // host:port
}

// hostState 是某商户的一个目标主机的熔断状态。
type hostState struct {
	fails     int           // 连续失败次数
	openUntil time.Time     // 非零：熔断到这个时间
	cooldown  time.Duration // 当前熔断时长
	probing   bool          // 半开：已放行一个探测请求，结果未出
	lastSeen  time.Time
}

// NewNotifier 用 App 的依赖创建投递器。
func NewNotifier(a *app.App) *Notifier {
	n := &Notifier{
		Pool: a.Pool, Cache: a.Cache, Trade: a.Trade, Conf: a.Conf, HTTP: a.NotifyHTTP,
		Logger: a.Logger, Now: a.Now, Workers: 16,
	}
	if a.Cfg != nil && a.Cfg.NotifyWorkers > 0 {
		n.Workers = a.Cfg.NotifyWorkers
	}
	if a.Cfg != nil && a.Cfg.NotifyMerchantWorkers > 0 {
		n.MerchantWorkers = a.Cfg.NotifyMerchantWorkers
	}
	return n
}

// retryTimeout 是重试投递的超时（系统设置「回调超时」，默认 10 秒）。
func (n *Notifier) retryTimeout(ctx context.Context) time.Duration {
	secs := int64(10)
	if n.Conf != nil {
		if v := n.Conf.GetInt(ctx, sysconf.KeyNotifyTimeoutSeconds); v > 0 {
			secs = v
		}
	}
	return time.Duration(secs) * time.Second
}

// timeout 返回第 attempts+1 次投递的超时：首次用「回调首次投递超时」（默认 3 秒，不超过重试超时），之后用重试超时。
func (n *Notifier) timeout(ctx context.Context, attempts int) time.Duration {
	retry := n.retryTimeout(ctx)
	if attempts > 0 {
		return retry
	}
	first := int64(3)
	if n.Conf != nil {
		if v := n.Conf.GetInt(ctx, sysconf.KeyNotifyFirstTimeoutSeconds); v > 0 {
			first = v
		}
	}
	return min(time.Duration(first)*time.Second, retry)
}

func (n *Notifier) maxAttempts(ctx context.Context) int {
	max := len(NotifyDelays) + 1
	if n.Conf != nil {
		if v := int(n.Conf.GetInt(ctx, sysconf.KeyNotifyMaxAttempts)); v >= 1 && v < max {
			max = v
		}
	}
	return max
}

func (n *Notifier) workers() int {
	if n.Workers <= 0 {
		return 16
	}
	return n.Workers
}

func (n *Notifier) merchantWorkers() int {
	if n.MerchantWorkers > 0 {
		return n.MerchantWorkers
	}
	return max(1, n.workers()/4)
}

// claim 认领最多 limit 个到期任务（按商户轮转，扣除本实例各商户已在途的数量），并把它们计入在途。
// 租约 = 最长的单次投递超时 + 30 秒：投递中途进程崩溃的任务会在租约到期后被重新认领。
func (n *Notifier) claim(ctx context.Context, limit int) ([]model.NotifyTask, error) {
	n.mu.Lock()
	busy := make(map[int64]int, len(n.inflight))
	for id, c := range n.inflight {
		busy[id] = c
	}
	n.mu.Unlock()
	tasks, err := store.NotifyTasksClaimDue(ctx, n.Pool, store.NotifyClaim{
		Now: n.Now(), Limit: limit, Lease: n.retryTimeout(ctx) + 30*time.Second,
		PerMerchant: n.merchantWorkers(), Busy: busy,
	})
	if err != nil {
		return nil, err
	}
	n.mu.Lock()
	if n.inflight == nil {
		n.inflight = map[int64]int{}
	}
	for i := range tasks {
		n.inflight[tasks[i].MerchantID]++
	}
	n.mu.Unlock()
	return tasks, nil
}

// release 在一个任务投递结束后把它移出在途计数。
func (n *Notifier) release(merchantID int64) {
	n.mu.Lock()
	if n.inflight[merchantID] <= 1 {
		delete(n.inflight, merchantID)
	} else {
		n.inflight[merchantID]--
	}
	n.mu.Unlock()
}

// launch 在并发槽内异步投递已认领的任务；结束时释放槽位与商户在途计数，并调用 done。
func (n *Notifier) launch(ctx context.Context, tasks []model.NotifyTask, sem chan struct{}, wg *sync.WaitGroup, done func()) {
	for i := range tasks {
		sem <- struct{}{}
		wg.Add(1)
		go func(t model.NotifyTask) {
			defer func() { n.release(t.MerchantID); <-sem; wg.Done(); done() }()
			// 投递不随循环取消而半途而废：最长只有一个 HTTP 超时
			dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), n.timeout(ctx, t.Attempts)+10*time.Second)
			defer cancel()
			if err := safego.Do(func() error { n.Deliver(dctx, t); return nil }); err != nil {
				// 没能写回结果：租约到期后重新认领
				n.Logger.ErrorContext(ctx, "worker: 投递商户回调时发生 panic，已恢复", "trade_no", t.TradeNo, "err", err)
			}
		}(tasks[i])
	}
}

// RunOnce 认领并投递当前到期的任务，全部结束后返回投递（含熔断延后）的任务数（测试与 CLI 用）。
// 调度方式与 Run 相同（商户并发上限、轮转），一次最多处理 Workers×4 个任务。
func (n *Notifier) RunOnce(ctx context.Context) (int, error) {
	sem := make(chan struct{}, n.workers())
	finished := make(chan struct{}, n.workers()*4)
	var wg sync.WaitGroup
	defer wg.Wait()
	total, budget := 0, n.workers()*4
	for total < budget && ctx.Err() == nil {
		free := min(cap(sem)-len(sem), budget-total)
		got := 0
		if free > 0 {
			tasks, err := n.claim(ctx, free)
			if err != nil {
				return total, err
			}
			got = len(tasks)
			total += got
			n.launch(ctx, tasks, sem, &wg, func() { finished <- struct{}{} })
		}
		if free > 0 && got == free {
			continue
		}
		if len(sem) == 0 && got == 0 {
			break // 没有在途的、也领不到新的
		}
		// 等一个在途任务结束（释放并发槽与商户名额）后再领
		select {
		case <-finished:
		case <-ctx.Done():
		}
	}
	return total, nil
}

// Run 是常驻循环：有空闲并发槽就认领任务并投递；空闲时等待唤醒消息（支付成功后发布）、在途任务结束或 1 秒轮询。
// ctx 取消后等在途的投递结束再返回。
func (n *Notifier) Run(ctx context.Context) error {
	wake := make(chan struct{}, 1)
	poke := func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
	if n.Cache != nil {
		stop := n.Cache.Subscribe(ctx, cache.ChanNotifyWake, func(string) { poke() })
		defer stop()
	}
	sem := make(chan struct{}, n.workers())
	var wg sync.WaitGroup
	defer wg.Wait()

	timer := time.NewTimer(notifyPoll)
	defer timer.Stop()
	for {
		if ctx.Err() != nil {
			return nil
		}
		free := cap(sem) - len(sem)
		more := false
		if free > 0 {
			tasks, err := n.claim(ctx, free)
			if err != nil {
				if ctx.Err() != nil {
					return nil
				}
				return fmt.Errorf("认领回调任务失败：%w", err) // 交给调度器按退避重启
			}
			more = len(tasks) == free
			n.launch(ctx, tasks, sem, &wg, poke)
		}
		if more {
			continue
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(notifyPoll)
		select {
		case <-ctx.Done():
			return nil
		case <-wake:
		case <-timer.C:
		}
	}
}

// Deliver 投递一个已认领的任务并把结果写回 notify_tasks（写回带领取时的租约令牌 t.NextAt）：
//
//   - 响应体包含 success / SUCCESS / Success（与易支付一致）→ 成功；
//   - 否则按 NotifyDelays 安排下一次重试；达到最大尝试次数 → 放弃；
//   - 目标地址被防 SSRF 规则拒绝、地址不合法、订单不存在 → 重试也不会成功，直接放弃；
//   - 目标主机熔断中 → 不发请求、不计次数，延后到熔断结束；任务创建已超过 notifyMaxAge 的直接放弃；
//   - 手动重发的任务不受熔断限制，一定会真正请求一次。
func (n *Notifier) Deliver(ctx context.Context, t model.NotifyTask) {
	var (
		target, host string
		fatal        bool
		code         int
	)
	err := n.guard(ctx, t, func() (e error) {
		target, host, fatal, e = n.prepare(ctx, t)
		return e
	})
	if err == nil {
		key := breakerKey{t.MerchantID, host}
		if ok, until := n.allowHost(key); !ok && !store.NotifyTaskResent(t) {
			if now := n.Now(); now.Sub(t.CreatedAt) > notifyMaxAge {
				if _, werr := store.NotifyTaskAbandon(ctx, n.Pool, t.ID, t.NextAt, now, 0, "目标主机长时间无法投递，已放弃（可手动重发）"); werr != nil {
					n.Logger.Error("worker: 写回回调结果失败", "trade_no", t.TradeNo, "err", werr)
				}
				n.Logger.Warn("worker: 商户回调已放弃：目标主机长时间无法投递", "trade_no", t.TradeNo, "attempts", t.Attempts)
				return
			}
			if _, werr := store.NotifyTaskDefer(ctx, n.Pool, t.ID, t.NextAt, until, "目标主机连续投递失败，已暂停投递，"+until.In(model.Location).Format("15:04:05")+" 后重试"); werr != nil {
				n.Logger.Error("worker: 延后回调任务失败", "trade_no", t.TradeNo, "err", werr)
			}
			return
		}
		panicked := true // 与主机可用性无关，但要结束可能占着的探测名额
		err = n.guard(ctx, t, func() (e error) {
			code, fatal, e = n.send(ctx, t, target)
			panicked = false
			return e
		})
		n.recordHost(key, code, fatal || panicked, err)
	}
	now := n.Now()
	attempt := t.Attempts + 1

	var (
		hit  bool
		werr error
	)
	switch {
	case err == nil:
		hit, werr = store.NotifyTaskSuccess(ctx, n.Pool, t.ID, t.NextAt, now, code)
	case fatal || attempt >= n.maxAttempts(ctx):
		hit, werr = store.NotifyTaskAbandon(ctx, n.Pool, t.ID, t.NextAt, now, code, err.Error())
		n.Logger.Warn("worker: 商户回调已放弃", "trade_no", t.TradeNo, "attempts", attempt, "code", code, "err", err)
	default:
		delay := NotifyDelays[min(attempt, len(NotifyDelays))-1]
		hit, werr = store.NotifyTaskRetry(ctx, n.Pool, t.ID, t.NextAt, now, code, err.Error(), now.Add(delay))
	}
	switch {
	case werr != nil:
		// 写回失败：任务保持「待投递」，租约到期后会被重新认领（商户可能收到重复通知，协议允许）
		n.Logger.Error("worker: 写回回调结果失败", "trade_no", t.TradeNo, "err", werr)
	case !hit:
		// 租约已过期并被重新认领、或后台手动重发改写了任务：以对方为准，不覆盖
		n.Logger.Warn("worker: 回调任务租约已失效，本次结果未写回", "trade_no", t.TradeNo)
	}
}

// guard 执行投递的一步，把 panic 转成这个任务的一次失败：调用栈只写日志，写进任务（商户可见）的是通用描述。
func (n *Notifier) guard(ctx context.Context, t model.NotifyTask, fn func() error) error {
	err := safego.Do(fn)
	if safego.IsPanic(err) {
		n.Logger.ErrorContext(ctx, "worker: 投递商户回调时发生 panic，已恢复", "trade_no", t.TradeNo, "err", err)
		return errors.New("系统内部错误")
	}
	return err
}

// prepare 读取订单并生成带签名的回调地址。返回地址、目标主机（host:port，用于熔断）与失败原因。
func (n *Notifier) prepare(ctx context.Context, t model.NotifyTask) (target, host string, fatal bool, err error) {
	o, err := store.OrderGet(ctx, n.Pool, t.TradeNo)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return "", "", true, errors.New("订单不存在")
		}
		return "", "", false, errors.New("读取订单失败")
	}
	target, err = n.Trade.NotifyURL(ctx, o)
	if err != nil {
		return "", "", false, errors.New("生成回调参数失败：" + model.ErrMsg(err, "系统错误"))
	}
	if target == "" {
		return "", "", true, errors.New("订单没有异步通知地址")
	}
	if !httpx.IsHTTPURL(o.NotifyURL) {
		return "", "", true, errors.New("通知地址不是合法的 http(s) 地址")
	}
	u, err := url.Parse(target)
	if err != nil || u.Host == "" {
		return "", "", true, errors.New("通知地址格式不正确")
	}
	host = strings.ToLower(u.Host)
	if u.Port() == "" {
		host += map[string]string{"http": ":80", "https": ":443"}[strings.ToLower(u.Scheme)]
	}
	return target, host, false, nil
}

// send 执行一次 HTTP 投递。返回 HTTP 状态码（未拿到响应为 0）、失败原因、以及该失败是否不必重试。
// 返回的错误文本会存入 notify_tasks.last_error，因此不得包含带签名的完整地址。
func (n *Notifier) send(ctx context.Context, t model.NotifyTask, target string) (code int, fatal bool, err error) {
	rctx, cancel := context.WithTimeout(ctx, n.timeout(ctx, t.Attempts))
	defer cancel()
	req, err := http.NewRequestWithContext(rctx, http.MethodGet, target, nil)
	if err != nil {
		return 0, true, errors.New("通知地址格式不正确")
	}
	req.Header.Set("User-Agent", "GoePay-Notify/1.0")
	resp, err := n.HTTP.Do(req)
	if err != nil {
		if errors.Is(err, httpx.ErrBlockedAddress) {
			return 0, true, errors.New("通知地址指向内网或保留地址，已拒绝访问")
		}
		// 完整的错误只进服务端日志；存进任务、商户能看到的只有归类后的通用描述（见 netErrText）
		n.Logger.InfoContext(ctx, "worker: 商户回调请求失败", "trade_no", t.TradeNo, "err", netErrDetail(err))
		return 0, false, errors.New(netErrText(err))
	}
	defer resp.Body.Close()
	body, rerr := httpx.ReadBody(resp, notifyBodyLimit)
	if rerr != nil && len(body) == 0 {
		n.Logger.InfoContext(ctx, "worker: 读取商户回调响应失败", "trade_no", t.TradeNo, "code", resp.StatusCode, "err", netErrDetail(rerr))
		return resp.StatusCode, false, errors.New("读取响应失败：" + netErrText(rerr))
	}
	strict := n.Conf != nil && n.Conf.GetString(ctx, sysconf.KeyNotifySuccessMatch) == "1"
	if isSuccessAck(body, strict) {
		return resp.StatusCode, false, nil
	}
	return resp.StatusCode, false, fmt.Errorf("商户未返回 success（HTTP %d）：%s", resp.StatusCode, snippet(body))
}

// isSuccessAck 判断商户应答是否表示已收到通知（都不看 HTTP 状态码）：
//
//   - 默认：响应体中包含 success、SUCCESS 或 Success 之一即为成功，与易支付的判定一致
//     （"ok:success"、"<p>SUCCESS</p>" 都算成功，"sUcCeSs" 这类大小写混写不算）；
//   - strict（系统设置「回调成功判定」选严格）：去掉 BOM 与首尾空白后以 success 开头（不区分大小写），
//     "success<br>"、"SUCCESS\n" 算成功，"unsuccess"、"error: success?" 不算。
func isSuccessAck(body []byte, strict bool) bool {
	s := string(body)
	if strict {
		s = strings.TrimSpace(strings.TrimPrefix(s, "\ufeff"))
		return len(s) >= 7 && strings.EqualFold(s[:7], "success")
	}
	return strings.Contains(s, "success") || strings.Contains(s, "SUCCESS") || strings.Contains(s, "Success")
}

// ---------------------------------------------------------------- 目标主机熔断

func (n *Notifier) breakerThreshold() int {
	if n.BreakerThreshold > 0 {
		return n.BreakerThreshold
	}
	return defaultBreakerThreshold
}

func (n *Notifier) breakerCooldown() time.Duration {
	if n.BreakerCooldown > 0 {
		return n.BreakerCooldown
	}
	return defaultBreakerCooldown
}

// allowHost 判断现在能否向该商户的这个主机发请求。不能时返回建议的延后时间（熔断结束时间加少量随机抖动，避免到点后一拥而上）。
func (n *Notifier) allowHost(key breakerKey) (bool, time.Time) {
	now := n.Now()
	n.mu.Lock()
	defer n.mu.Unlock()
	st := n.hosts[key]
	if st == nil || st.openUntil.IsZero() {
		return true, time.Time{}
	}
	st.lastSeen = now
	jitter := time.Duration(rand.Int64N(int64(st.cooldown/5) + 1))
	if now.Before(st.openUntil) {
		return false, st.openUntil.Add(jitter)
	}
	if st.probing { // 半开：已有探测请求在途
		return false, now.Add(breakerProbeWait + jitter)
	}
	st.probing = true
	return true, time.Time{}
}

// recordHost 记录一次投递结果：拿到响应（非 5xx）即视为主机正常；无响应、超时与 5xx 计为失败。
func (n *Notifier) recordHost(key breakerKey, code int, fatal bool, err error) {
	now := n.Now()
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.hosts == nil {
		n.hosts = map[breakerKey]*hostState{}
	}
	st := n.hosts[key]
	if fatal { // 地址被拒绝等与主机可用性无关：不计入，但要结束可能的探测
		if st != nil {
			st.probing = false
		}
		return
	}
	healthy := err == nil || (code > 0 && code < 500)
	if healthy {
		if st != nil {
			delete(n.hosts, key)
		}
		return
	}
	if st == nil {
		if len(n.hosts) >= 10000 {
			n.pruneHostsLocked(now)
		}
		st = &hostState{}
		n.hosts[key] = st
	}
	if st.openUntil.IsZero() && now.Sub(st.lastSeen) > breakerFailWindow {
		st.fails = 0 // 「连续失败」只看最近一段时间，隔很久的零星失败不累计
	}
	st.fails++
	st.lastSeen = now
	switch {
	case st.probing: // 探测失败：熔断时长翻倍
		st.probing = false
		st.cooldown = min(st.cooldown*2, breakerMaxCooldown)
		st.openUntil = now.Add(st.cooldown)
	case st.openUntil.IsZero() && st.fails >= n.breakerThreshold():
		st.cooldown = n.breakerCooldown()
		st.openUntil = now.Add(st.cooldown)
		n.Logger.Warn("worker: 商户回调目标主机连续失败，暂停投递", "merchant_id", key.merchantID, "host", key.host, "fails", st.fails, "cooldown", st.cooldown.String())
	}
}

// pruneHostsLocked 清掉一小时没有动静的主机状态，防止内存无限增长。调用方持有 n.mu。
func (n *Notifier) pruneHostsLocked(now time.Time) {
	for h, st := range n.hosts {
		if now.Sub(st.lastSeen) > time.Hour {
			delete(n.hosts, h)
		}
	}
}

// netErrText 把网络错误归为少数几类通用描述，结果会存入 notify_tasks.last_error、商户在后台能看到。
//
// 不能直接用 err.Error()：*url.Error 的文本带完整 URL（里面有签名）；底层错误里有本机使用的 DNS 服务器地址
// （"lookup x on 10.0.0.2:53"）、解析出来的 IP 与端口、本地端口等内部信息，商户还可以借不同的报错
// 枚举内网域名、把网关当端口扫描器用。完整的错误只写服务端日志（见 netErrDetail）。
func netErrText(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		if ue.Timeout() {
			return "请求超时"
		}
		err = ue.Err
	}
	var (
		dnsErr  *net.DNSError
		certErr *tls.CertificateVerificationError
		recErr  tls.RecordHeaderError
		alert   tls.AlertError
		opErr   *net.OpError
		netErr  net.Error
	)
	switch {
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, os.ErrDeadlineExceeded):
		return "请求超时"
	case errors.Is(err, httpx.ErrTooManyRedirects):
		return "跳转次数过多"
	case errors.Is(err, httpx.ErrBlockedAddress):
		return "通知地址指向内网或保留地址，已拒绝访问"
	case errors.As(err, &dnsErr):
		return "域名解析失败"
	case errors.As(err, &certErr), errors.As(err, &recErr), errors.As(err, &alert), isX509Err(err):
		return "TLS 握手失败（证书无效或协议不兼容）"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "连接被拒绝"
	case errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.EPIPE), errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "连接被对方中断"
	case errors.As(err, &netErr) && netErr.Timeout():
		return "请求超时"
	case errors.As(err, &opErr) && opErr.Op == "dial":
		return "无法连接到目标主机"
	}
	return "请求失败"
}

func isX509Err(err error) bool {
	var (
		a x509.UnknownAuthorityError
		b x509.HostnameError
		c x509.CertificateInvalidError
	)
	return errors.As(err, &a) || errors.As(err, &b) || errors.As(err, &c)
}

// netErrDetail 返回写服务端日志用的错误详情：去掉 *url.Error 外层（它带着含签名的完整地址），保留底层原因。
func netErrDetail(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) && ue.Err != nil {
		return ue.Op + ": " + ue.Err.Error()
	}
	return err.Error()
}

// snippet 取响应体的前 100 个字节作为排查线索。只回显可打印的文本：
// 含控制字符或不是合法 UTF-8 的响应（二进制内容）不回显。
func snippet(b []byte) string {
	b = bytes.TrimSpace(b)
	if len(b) == 0 {
		return "（空响应）"
	}
	cut := false
	if len(b) > 100 {
		b, cut = b[:100], true
		// 不在多字节字符中间截断
		for len(b) > 0 && !utf8.Valid(b) && len(b) > 96 {
			b = b[:len(b)-1]
		}
	}
	if !utf8.Valid(b) {
		return "（非文本响应）"
	}
	s := string(b)
	for _, r := range s {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
		case unicode.IsControl(r) || !unicode.IsPrint(r) && !unicode.IsSpace(r):
			return "（非文本响应）"
		}
	}
	s = strings.Join(strings.Fields(s), " ")
	if cut {
		s += "…"
	}
	return s
}
