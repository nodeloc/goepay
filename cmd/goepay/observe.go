package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nodeloc/goepay/internal/app"
	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/metrics"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/worker"
)

// ---------------------------------------------------------------- 健康检查
//
//	/livez   进程存活：只要能响应就是 200（加 ?pg=1 时同时要求 PostgreSQL 可达）。用于容器重启判定。
//	/readyz  可接收流量：PostgreSQL 必须可用；Redis 状态以字段报告，默认不影响结论
//	         （GOEPAY_REDIS_REQUIRED=true 时 Redis 不可用也返回 503）。用于负载均衡摘除判定。
//	/healthz 向后兼容的旧端点：结论与 /readyz 相同，响应体只有 status。
//
// 响应只给出各依赖的 ok / down / degraded，不暴露错误详情（写日志）。
//
// 这些端点不需要登录。凡是要探测 PostgreSQL / Redis 的，结果都在进程内缓存 readyCacheTTL：
// 无论外面每秒打来多少次健康检查，落到数据库与 Redis 上的探测每 readyCacheTTL 至多一次。

// readyCacheTTL 是就绪检查结果的缓存时长（测试可改为 0 关闭缓存）。
var readyCacheTTL = 2 * time.Second

// readyCache 缓存就绪检查的结果。同一时刻只有一个请求真正去探测，其余请求等它的结果。
type readyCache struct {
	a *app.App

	mu sync.Mutex
	at time.Time
	rd app.Readiness
}

func newReadyCache(a *app.App) *readyCache { return &readyCache{a: a} }

func (c *readyCache) get(ctx context.Context) app.Readiness {
	c.mu.Lock()
	defer c.mu.Unlock()
	if readyCacheTTL > 0 && !c.at.IsZero() && time.Since(c.at) < readyCacheTTL {
		return c.rd
	}
	// 探测结果要给后面的请求共用：不随发起它的那个请求取消（Ready 自带 3 秒超时）
	rd := c.a.Ready(context.WithoutCancel(ctx))
	logReadiness(ctx, c.a, rd)
	c.rd, c.at = rd, time.Now()
	return rd
}

func livez(a *app.App, rc *readyCache, alive func() bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if alive != nil && !alive() {
			httpx.JSON(w, http.StatusServiceUnavailable, map[string]string{"status": "stalled"})
			return
		}
		if r.URL.Query().Get("pg") == "1" && a != nil && rc != nil {
			if rd := rc.get(r.Context()); rd.PGErr != nil {
				httpx.JSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable", "postgres": "down"})
				return
			}
		}
		httpx.JSON(w, http.StatusOK, map[string]string{"status": "ok"})
	}
}

func readyz(a *app.App, rc *readyCache) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		rd := rc.get(r.Context())
		body := map[string]string{"status": "ok", "postgres": rd.Postgres, "redis": rd.Redis}
		if !rd.Ready {
			body["status"] = "unavailable"
			httpx.JSON(w, http.StatusServiceUnavailable, body)
			return
		}
		if rd.RedisErr != nil {
			body["status"] = "degraded"
		}
		httpx.JSON(w, http.StatusOK, body)
	}
}

// healthz 供旧的负载均衡与容器编排配置探活：只暴露「好 / 不好」，结论与 /readyz 一致（Redis 默认不影响）。
func healthz(a *app.App, rc *readyCache) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		rd := rc.get(r.Context())
		if !rd.Ready {
			httpx.JSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable"})
			return
		}
		httpx.JSON(w, http.StatusOK, map[string]string{"status": "ok"})
	}
}

func logReadiness(ctx context.Context, a *app.App, rd app.Readiness) {
	if rd.PGErr != nil {
		a.Logger.ErrorContext(ctx, "健康检查：PostgreSQL 不可用", "err", rd.PGErr)
	}
	if rd.RedisErr != nil {
		level := a.Logger.WarnContext
		if a.Cfg.RedisRequired {
			level = a.Logger.ErrorContext
		}
		level(ctx, "健康检查：Redis 不可用（降级运行）", "err", rd.RedisErr, "required", a.Cfg.RedisRequired)
	}
}

// ---------------------------------------------------------------- 请求截止时间

// requestDeadline 给全部请求加处理截止时间（GOEPAY_HTTP_REQUEST_TIMEOUT_SECONDS）。
// 导出与材料上传要更久：用接近 http.Server.WriteTimeout 的上限，且放宽这些请求取到的数据库连接的 statement_timeout。
func requestDeadline(a *app.App) func(http.Handler) http.Handler {
	d := a.Cfg.RequestTimeout
	if d <= 0 {
		return func(next http.Handler) http.Handler { return next }
	}
	long := longRequestTimeout
	if long < d {
		long = d
	}
	set := httpx.Deadline(d, func(r *http.Request) time.Duration {
		if isLongRequest(r) {
			return long
		}
		return d
	})
	return func(next http.Handler) http.Handler {
		inner := set(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if isLongRequest(r) && a.Cfg.DBStatementTimeout > 0 && a.Cfg.DBStatementTimeout < long {
				r = r.WithContext(db.WithSessionTimeouts(r.Context(), long, a.Cfg.DBIdleTxTimeout))
			}
			inner.ServeHTTP(w, r)
		})
	}
}

// longRequestTimeout 是导出 / 上传类请求的截止时间：略小于 newHTTPServer 的 WriteTimeout（60s）。
const longRequestTimeout = 55 * time.Second

func isLongRequest(r *http.Request) bool {
	return strings.HasSuffix(r.URL.Path, "/export") || (r.Method == http.MethodPost && uploadPaths[r.URL.Path])
}

// ---------------------------------------------------------------- 指标与本机健康端点

// collectors 返回依赖进程内对象的指标：连接池状态、商户回调积压。
func collectors(a *app.App) []metrics.Collector {
	nq := &notifyQueueCollector{a: a}
	return []metrics.Collector{
		func(w *metrics.Writer) {
			st := a.Pool.Stat()
			w.Gauge("goepay_pgxpool_total_conns", "连接池当前连接数。", float64(st.TotalConns()))
			w.Gauge("goepay_pgxpool_acquired_conns", "连接池中正在被使用的连接数。", float64(st.AcquiredConns()))
			w.Gauge("goepay_pgxpool_idle_conns", "连接池中空闲的连接数。", float64(st.IdleConns()))
			w.Gauge("goepay_pgxpool_max_conns", "连接池上限。", float64(st.MaxConns()))
			w.Header("goepay_pgxpool_acquire_total", "累计取连接次数。", "counter")
			w.Sample("goepay_pgxpool_acquire_total", float64(st.AcquireCount()))
			w.Header("goepay_pgxpool_empty_acquire_total", "取连接时池中没有空闲连接、需要等待或新建的次数。", "counter")
			w.Sample("goepay_pgxpool_empty_acquire_total", float64(st.EmptyAcquireCount()))
			w.Header("goepay_pgxpool_acquire_wait_seconds_total", "取连接累计等待秒数。", "counter")
			w.Sample("goepay_pgxpool_acquire_wait_seconds_total", st.AcquireDuration().Seconds())
			w.Header("goepay_pgxpool_canceled_acquire_total", "取连接时因 ctx 取消而放弃的次数。", "counter")
			w.Sample("goepay_pgxpool_canceled_acquire_total", float64(st.CanceledAcquireCount()))
		},
		nq.collect,
	}
}

// notifyQueueCollector 输出商户回调积压。查询结果缓存 10 秒，避免频繁抓取打库。
type notifyQueueCollector struct {
	a *app.App

	mu  sync.Mutex
	at  time.Time
	st  store.NotifyQueueStats
	err error
}

func (c *notifyQueueCollector) collect(w *metrics.Writer) {
	c.mu.Lock()
	if time.Since(c.at) > 10*time.Second {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		c.st, c.err = store.NotifyQueueStatsGet(ctx, c.a.Pool)
		cancel()
		c.at = time.Now()
	}
	st, err := c.st, c.err
	c.mu.Unlock()
	up := 1.0
	if err != nil {
		up = 0
	}
	w.Gauge("goepay_notify_queue_scrape_ok", "最近一次统计商户回调积压是否成功（1 成功 / 0 失败）。", up)
	if err != nil {
		return
	}
	w.Gauge("goepay_notify_tasks_pending", "待投递的商户回调任务数。", float64(st.Pending))
	w.Gauge("goepay_notify_tasks_oldest_pending_seconds", "最老的待投递回调任务自创建以来的秒数。", st.OldestSeconds)
	w.Gauge("goepay_notify_tasks_due", "已到投递时间但尚未投递的回调任务数。", float64(st.DueCount))
	w.Gauge("goepay_notify_tasks_max_overdue_seconds", "已到期回调任务中最久的逾期秒数（投递跟不上时持续增长）。", st.MaxDueSeconds)
}

// startOpsServer 在 GOEPAY_METRICS_ADDR 上启动 /metrics、/livez、/readyz（未配置时什么也不做）。
// alive 为 nil 表示只看进程能否响应；worker 进程传入调度器心跳。返回停止函数。
func startOpsServer(a *app.App, alive func() bool) (stop func(), err error) {
	addr := a.Cfg.MetricsAddr
	if addr == "" {
		return func() {}, nil
	}
	// 非本机地址：生产环境须显式设置 GOEPAY_METRICS_ALLOW_REMOTE，否则配置校验阶段就已拒绝启动（见 config）
	rc := newReadyCache(a)
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", metrics.Handler(collectors(a)...))
	mux.Handle("GET /livez", livez(a, rc, alive))
	mux.Handle("GET /readyz", readyz(a, rc))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 30 * time.Second}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			a.Logger.Error("指标端口异常退出", "err", err)
		}
	}()
	a.Logger.Info("指标与健康检查端口已启动", "addr", ln.Addr().String())
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}, nil
}

// schedulerAlive 把调度器心跳转成 /livez 的判定：调度循环 30 秒没有运转视为卡死。
func schedulerAlive(s *worker.Scheduler) func() bool {
	return func() bool { return s.Alive(30 * time.Second) }
}
