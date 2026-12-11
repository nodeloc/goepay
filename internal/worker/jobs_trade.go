package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nodeloc/goepay/internal/app"
	"github.com/nodeloc/goepay/internal/cache"
	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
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
				_, err := a.Trade.SyncRefunds(ctx, time.Minute, 100)
				return err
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

// Cleanup 按系统设置的保留天数清理过期数据。各项互不影响：某一项失败会继续清理其它项，最后返回合并的错误。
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

	if t, ok := before(sysconf.KeyCleanupUnpaidDays); ok {
		for i := 0; i < 1000 && ctx.Err() == nil; i++ {
			n, err := store.OrdersDeleteUnpaidBefore(ctx, pool, t, 500)
			if err != nil {
				errs = append(errs, fmt.Errorf("清理未支付订单：%w", err))
				break
			}
			st.UnpaidOrders += n
			if n == 0 {
				break
			}
		}
	}
	if t, ok := before(sysconf.KeyCleanupNotifyDays); ok {
		n, err := store.NotifyTasksDeleteBefore(ctx, pool, t)
		if err != nil {
			errs = append(errs, fmt.Errorf("清理通知记录：%w", err))
		}
		st.NotifyTasks = n
	}
	if t, ok := before(sysconf.KeyCleanupRiskDays); ok {
		n, err := store.RiskEventsDeleteBefore(ctx, pool, t)
		if err != nil {
			errs = append(errs, fmt.Errorf("清理风控记录：%w", err))
		}
		st.RiskEvents = n
	}
	if t, ok := before(sysconf.KeyCleanupLogDays); ok {
		n, err := store.AuditDeleteBefore(ctx, pool, t)
		if err != nil {
			errs = append(errs, fmt.Errorf("清理操作日志：%w", err))
		}
		st.AuditLogs = n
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
)

// Notifier 投递商户回调：从 notify_tasks 认领到期任务，GET 商户的 notify_url，按结果写回任务。
type Notifier struct {
	Pool    *pgxpool.Pool
	Cache   *cache.Cache
	Trade   *trade.Service
	Conf    *sysconf.Service
	HTTP    *http.Client // 必须是防 SSRF 的客户端（App.NotifyHTTP）
	Logger  *slog.Logger
	Now     func() time.Time
	Workers int // 并发投递数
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
	return n
}

func (n *Notifier) timeout(ctx context.Context) time.Duration {
	secs := int64(10)
	if n.Conf != nil {
		if v := n.Conf.GetInt(ctx, sysconf.KeyNotifyTimeoutSeconds); v > 0 {
			secs = v
		}
	}
	return time.Duration(secs) * time.Second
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

// claim 认领最多 limit 个到期任务。租约 = 单次投递超时 + 30 秒：投递中途进程崩溃的任务会在租约到期后被重新认领。
func (n *Notifier) claim(ctx context.Context, limit int) ([]model.NotifyTask, error) {
	return store.NotifyTasksClaimDue(ctx, n.Pool, n.Now(), limit, n.timeout(ctx)+30*time.Second)
}

// RunOnce 认领一批到期任务并发投递，全部结束后返回投递的任务数（测试与 CLI 用）。
func (n *Notifier) RunOnce(ctx context.Context) (int, error) {
	tasks, err := n.claim(ctx, n.workers()*4)
	if err != nil {
		return 0, err
	}
	sem := make(chan struct{}, n.workers())
	var wg sync.WaitGroup
	for i := range tasks {
		sem <- struct{}{}
		wg.Add(1)
		go func(t model.NotifyTask) {
			defer func() { <-sem; wg.Done() }()
			n.Deliver(ctx, t)
		}(tasks[i])
	}
	wg.Wait()
	return len(tasks), nil
}

// Run 是常驻循环：有空闲并发槽就认领任务并投递；空闲时等待唤醒消息（支付成功后发布）或 1 秒轮询。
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
			for i := range tasks {
				sem <- struct{}{}
				wg.Add(1)
				go func(t model.NotifyTask) {
					defer func() { <-sem; wg.Done(); poke() }()
					// 投递不随循环取消而半途而废：最长只有一个 HTTP 超时
					dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), n.timeout(ctx)+10*time.Second)
					defer cancel()
					n.Deliver(dctx, t)
				}(tasks[i])
			}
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

// Deliver 投递一个已认领的任务并把结果写回 notify_tasks：
//
//   - 响应体去掉首尾空白后等于 success（不区分大小写）→ 成功；
//   - 否则按 NotifyDelays 安排下一次重试；达到最大尝试次数 → 放弃；
//   - 目标地址被防 SSRF 规则拒绝、地址不合法、订单不存在 → 重试也不会成功，直接放弃。
func (n *Notifier) Deliver(ctx context.Context, t model.NotifyTask) {
	code, fatal, err := n.send(ctx, t)
	now := n.Now()
	attempt := t.Attempts + 1

	var werr error
	switch {
	case err == nil:
		_, werr = store.NotifyTaskSuccess(ctx, n.Pool, t.ID, now, code)
	case fatal || attempt >= n.maxAttempts(ctx):
		_, werr = store.NotifyTaskAbandon(ctx, n.Pool, t.ID, now, code, err.Error())
		n.Logger.Warn("worker: 商户回调已放弃", "trade_no", t.TradeNo, "attempts", attempt, "code", code, "err", err)
	default:
		delay := NotifyDelays[min(attempt, len(NotifyDelays))-1]
		_, werr = store.NotifyTaskRetry(ctx, n.Pool, t.ID, now, code, err.Error(), now.Add(delay))
	}
	if werr != nil {
		// 写回失败：任务保持「待投递」，租约到期后会被重新认领（商户可能收到重复通知，协议允许）
		n.Logger.Error("worker: 写回回调结果失败", "trade_no", t.TradeNo, "err", werr)
	}
}

// send 执行一次 HTTP 投递。返回 HTTP 状态码（未拿到响应为 0）、失败原因、以及该失败是否不必重试。
// 返回的错误文本会存入 notify_tasks.last_error，因此不得包含带签名的完整地址。
func (n *Notifier) send(ctx context.Context, t model.NotifyTask) (code int, fatal bool, err error) {
	o, err := store.OrderGet(ctx, n.Pool, t.TradeNo)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return 0, true, errors.New("订单不存在")
		}
		return 0, false, errors.New("读取订单失败")
	}
	target, err := n.Trade.NotifyURL(ctx, o)
	if err != nil {
		return 0, false, errors.New("生成回调参数失败：" + model.ErrMsg(err, "系统错误"))
	}
	if target == "" {
		return 0, true, errors.New("订单没有异步通知地址")
	}
	if !httpx.IsHTTPURL(o.NotifyURL) {
		return 0, true, errors.New("通知地址不是合法的 http(s) 地址")
	}

	rctx, cancel := context.WithTimeout(ctx, n.timeout(ctx))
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
		return 0, false, errors.New(netErrText(err))
	}
	defer resp.Body.Close()
	body, rerr := httpx.ReadBody(resp, notifyBodyLimit)
	if rerr != nil && len(body) == 0 {
		return resp.StatusCode, false, errors.New("读取响应失败：" + netErrText(rerr))
	}
	if isSuccessAck(body) {
		return resp.StatusCode, false, nil
	}
	return resp.StatusCode, false, fmt.Errorf("商户未返回 success（HTTP %d）：%s", resp.StatusCode, snippet(body))
}

// isSuccessAck 判断商户应答是否表示已收到通知：去掉 BOM 与首尾空白后以 success 开头（不区分大小写）。
// 兼容易支付商户常见的写法（如 "success<br>"、"SUCCESS\n"），同时拒绝 "fail"、"unsuccess" 之类的应答。
func isSuccessAck(body []byte) bool {
	s := strings.TrimSpace(strings.TrimPrefix(string(body), "\ufeff"))
	return len(s) >= 7 && strings.EqualFold(s[:7], "success")
}

// netErrText 返回不含请求地址的网络错误描述（*url.Error 的文本带完整 URL，里面有签名）。
func netErrText(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		if ue.Timeout() {
			return "请求超时"
		}
		err = ue.Err
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "请求超时"
	}
	if errors.Is(err, httpx.ErrTooManyRedirects) {
		return "跳转次数过多"
	}
	return "请求失败：" + err.Error()
}

// snippet 取响应体的前 100 个字符作为排查线索（去掉控制字符）。
func snippet(b []byte) string {
	s := strings.ToValidUTF8(string(b), "?")
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, strings.TrimSpace(s))
	if r := []rune(s); len(r) > 100 {
		s = string(r[:100]) + "…"
	}
	if s == "" {
		return "（空响应）"
	}
	return s
}
