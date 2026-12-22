package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/nodeloc/goepay/internal/api/admin"
	"github.com/nodeloc/goepay/internal/api/gateway"
	"github.com/nodeloc/goepay/internal/api/merchant"
	"github.com/nodeloc/goepay/internal/api/paypage"
	"github.com/nodeloc/goepay/internal/app"
	applyplugins "github.com/nodeloc/goepay/internal/applyment/plugins"
	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/plugins"
	"github.com/nodeloc/goepay/internal/config"
	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/safego"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/webui"
	"github.com/nodeloc/goepay/internal/worker"
)

// maxBodyBytes 是请求体上限（1MB）。
const maxBodyBytes = 1 << 20

// uploadBodyBytes 是进件材料上传接口的请求体上限（文件本身限 5MB，由接口校验；这里留出 multipart 开销）。
const uploadBodyBytes = 6 << 20

var uploadPaths = map[string]bool{"/admin/api/applyments/upload": true, "/merchant/api/applyments/upload": true}

// bodyLimit 按路径选择请求体上限：只有进件材料上传放宽，其余一律 maxBodyBytes。
func bodyLimit() func(http.Handler) http.Handler {
	small, large := httpx.BodyLimit(maxBodyBytes), httpx.BodyLimit(uploadBodyBytes)
	return func(next http.Handler) http.Handler {
		s, l := small(next), large(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && uploadPaths[r.URL.Path] {
				l.ServeHTTP(w, r)
				return
			}
			s.ServeHTTP(w, r)
		})
	}
}

var pluginsOnce sync.Once

// registerPlugins 注册内置通道插件。通道注册表是进程级的，重复注册会 panic，所以每个进程只做一次。
func registerPlugins(a *app.App) {
	pluginsOnce.Do(func() {
		deps := channel.Deps{HTTP: a.HTTP, Logger: a.Logger, Now: a.Now, AllowInsecureHTTP: !a.Cfg.IsProd()}
		plugins.RegisterAll(deps, a.Cfg.EnableMockChannel)
		applyplugins.RegisterAll(deps, a.Cfg.EnableMockChannel) // 进件插件（mock 进件随 mock 通道开关）
	})
}

// boot 装配 App 并完成对外服务前的检查：迁移必须已全部执行、平台密钥就绪、插件已注册。
// server 与 worker 共用。
func boot(ctx context.Context) (*app.App, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, err
	}
	a, err := app.New(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if err := requireMigrated(ctx, a); err != nil {
		a.Close()
		return nil, err
	}
	if err := a.Start(ctx); err != nil {
		a.Close()
		return nil, err
	}
	registerPlugins(a)
	for _, w := range cfg.Warnings {
		a.Logger.Warn("配置检查：" + w)
	}
	if cfg.EnableMockChannel {
		a.Logger.Warn("mock 测试通道已开启：订单可以在没有真实付款的情况下被标记为已支付，切勿用于生产环境")
	}
	if cfg.AllowPrivateNotify {
		a.Logger.Warn("已允许商户回调地址指向内网（GOEPAY_ALLOW_PRIVATE_NOTIFY），仅限开发测试")
	}
	return a, nil
}

// requireMigrated 在还有未执行的迁移时拒绝启动：新代码跑在旧表结构上，出错的方式不可预期。
func requireMigrated(ctx context.Context, a *app.App) error {
	ms, err := db.MigrationStatus(ctx, a.Pool)
	if err != nil {
		return fmt.Errorf("检查数据库迁移状态失败：%w", err)
	}
	var pending []string
	for _, m := range ms {
		if m.AppliedAt == nil {
			pending = append(pending, m.Version)
		}
	}
	if len(pending) > 0 {
		return fmt.Errorf("数据库有 %d 个迁移尚未执行（%s），请先运行：goepay migrate", len(pending), strings.Join(pending, "、"))
	}
	return nil
}

func cmdServer(ctx context.Context, std stdio, args []string) error {
	fs := newFlagSet(std, "server", "server [--with-worker] [--addr host:port]")
	withWorker := fs.Bool("with-worker", false, "在同一进程内运行后台任务（开发或小规模部署）")
	addr := fs.String("addr", "", "监听地址，覆盖 GOEPAY_HTTP_ADDR")
	if err := parseFlags(fs, args); err != nil {
		return err
	}

	a, err := boot(ctx)
	if err != nil {
		return err
	}
	defer a.Close()
	log := a.Logger

	if n, err := store.AdminCount(ctx, a.Pool, false); err != nil {
		return fmt.Errorf("查询管理员失败：%w", err)
	} else if n == 0 {
		log.Warn("尚未创建任何管理员，后台无法登录；请运行：goepay admin create --username <用户名>")
	}
	for _, name := range []string{"admin", "merchant"} {
		if webui.IsPlaceholder(name) {
			log.Warn("前端尚未构建，当前提供的是占位页", "app", name)
		}
	}

	listen := a.Cfg.HTTPAddr
	if *addr != "" {
		listen = *addr
	}
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return fmt.Errorf("监听 %s 失败：%w", listen, err)
	}
	return serve(ctx, a, ln, *withWorker)
}

// serve 在 ln 上提供 HTTP 服务直到 ctx 取消，然后优雅关闭：先停止接收请求并排空在途请求，再停后台任务。
func serve(ctx context.Context, a *app.App, ln net.Listener, withWorker bool) error {
	log := a.Logger
	srv := newHTTPServer(a, newRouter(a))

	// worker 使用独立的 context：收到退出信号后先停止接收 HTTP 请求，再停后台任务
	var (
		workerDone   chan error
		workerCancel context.CancelFunc = func() {}
	)
	var alive func() bool // 指标端口 /livez 的判定：带 worker 时看调度器心跳
	if withWorker {
		var wctx context.Context
		wctx, workerCancel = context.WithCancel(context.Background())
		workerDone = make(chan error, 1)
		sched := worker.NewFromApp(a)
		alive = schedulerAlive(sched)
		log.Info("后台任务已随 server 启动", "jobs", len(sched.Jobs()), "loops", len(sched.Loops()))
		go func() { workerDone <- safego.Do(func() error { return sched.Run(wctx) }) }()
	}
	defer workerCancel()

	stopOps, err := startOpsServer(a, alive)
	if err != nil {
		workerCancel()
		return fmt.Errorf("监听 GOEPAY_METRICS_ADDR 失败：%w", err)
	}
	defer stopOps()

	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(ln) }()
	log.Info("HTTP 服务已启动", "addr", ln.Addr().String(), "env", a.Cfg.Env, "version", version)

	var runErr error
	select {
	case <-ctx.Done():
		log.Info("收到退出信号，开始优雅关闭", "timeout", shutdownTimeout(a.Cfg).String())
	case err := <-serveErr:
		runErr = fmt.Errorf("HTTP 服务异常退出：%w", err)
	case err := <-workerDone: // 未带 worker 时为 nil channel，永不就绪
		workerDone = nil
		if err == nil {
			err = errors.New("调度器提前退出")
		}
		runErr = fmt.Errorf("后台任务异常退出：%w", err)
	}

	sctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout(a.Cfg))
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil {
		log.Warn("HTTP 服务未能在限定时间内排空，强制关闭", "err", err)
		_ = srv.Close()
	}
	workerCancel()
	if workerDone != nil {
		select {
		case err := <-workerDone:
			if err != nil && runErr == nil {
				runErr = fmt.Errorf("后台任务退出时出错：%w", err)
			}
		case <-sctx.Done():
			log.Warn("后台任务未能在限定时间内结束")
		}
	}
	log.Info("已退出")
	return runErr
}

func cmdWorker(ctx context.Context, std stdio, args []string) error {
	fs := newFlagSet(std, "worker", "worker")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	a, err := boot(ctx)
	if err != nil {
		return err
	}
	defer a.Close()

	sched := worker.NewFromApp(a)
	// worker 没有业务 HTTP 端口：在 GOEPAY_METRICS_ADDR 上提供 /metrics 与 /livez（调度器心跳）、/readyz
	stopOps, err := startOpsServer(a, schedulerAlive(sched))
	if err != nil {
		return fmt.Errorf("监听 GOEPAY_METRICS_ADDR 失败：%w", err)
	}
	defer stopOps()
	a.Logger.Info("后台任务进程已启动", "jobs", len(sched.Jobs()), "loops", len(sched.Loops()), "version", version)
	done := make(chan error, 1)
	go func() { done <- safego.Do(func() error { return sched.Run(ctx) }) }()

	select {
	case err := <-done: // ctx 取消后 Run 等任务收尾再返回；提前返回说明启动失败
		return err
	case <-ctx.Done():
	}
	a.Logger.Info("收到退出信号，等待进行中的任务结束", "timeout", shutdownTimeout(a.Cfg).String())
	select {
	case err := <-done:
		a.Logger.Info("已退出")
		return err
	case <-time.After(shutdownTimeout(a.Cfg)):
		return errors.New("后台任务未能在限定时间内结束，强制退出")
	}
}

func shutdownTimeout(cfg *config.Config) time.Duration {
	if cfg.ShutdownTimeout > 0 {
		return cfg.ShutdownTimeout
	}
	return 20 * time.Second
}

// newHTTPServer 设置读写超时，防慢连接占用。WriteTimeout 要覆盖最慢的同步接口（下单时请求上游通道，上游超时 15 秒）。
func newHTTPServer(a *app.App, h http.Handler) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          slog.NewLogLogger(a.Logger.Handler(), slog.LevelWarn),
	}
}

// newRouter 装配全部路由。
//
// 路由归属：
//
//	/livez、/readyz、/healthz     存活 / 就绪检查（见 observe.go；Redis 默认只降级、不判为未就绪）
//	/admin/api/*、/merchant/api/*  后台与商户中心 JSON API（api/admin、api/merchant）
//	/admin/*、/merchant/*        前端静态资源（webui，带 SPA 回退）
//	/user、/user/*               301 到 /merchant/（兼容旧书签）
//	其余                         商户收单 API 与上游回调（api/gateway）、收银台与支付页（api/paypage）
func newRouter(a *app.App) http.Handler {
	r := chi.NewRouter()
	r.Use(
		httpx.RequestID,
		httpx.RealIP(a.Cfg.TrustedProxies),
		httpx.AccessLog(a.Logger),
		httpx.Metrics, // 按路由模板计数与计时（指标只在 GOEPAY_METRICS_ADDR 上输出）
		httpx.Recover(a.Logger),
		httpx.SecurityHeaders(httpx.SecurityOptions{HSTS: a.Cfg.IsProd()}),
		bodyLimit(),
		requestDeadline(a), // 请求处理截止时间（GOEPAY_HTTP_REQUEST_TIMEOUT_SECONDS）
	)
	r.NotFound(func(w http.ResponseWriter, r *http.Request) {
		httpx.Fail(w, r, model.NotFound("页面或接口不存在"))
	})
	r.MethodNotAllowed(func(w http.ResponseWriter, r *http.Request) {
		httpx.Fail(w, r, model.NewBizError(http.StatusMethodNotAllowed, http.StatusMethodNotAllowed, "不支持的请求方法"))
	})

	rc := newReadyCache(a) // 健康检查不需要登录：探测结果短暂缓存，防止被人拿来反复敲数据库
	r.Get("/healthz", healthz(a, rc))
	r.Get("/livez", livez(a, rc, nil))
	r.Get("/readyz", readyz(a, rc))
	// 首页默认跳到商户中心；paypage 如需自己的首页，在 Mount 里重新注册 GET / 即可覆盖
	r.Get("/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/merchant/", http.StatusFound)
	})

	// 静态资源先于 API 注册：API 包只能在 /admin/api、/merchant/api 之下注册路由；
	// 如果误把整个 /admin 或 /merchant 前缀 Mount 走，chi 会在启动时 panic，而不是悄悄把页面顶掉
	for _, name := range []string{"admin", "merchant"} {
		h := webui.Handler(name)
		r.Handle("/"+name, h)
		r.Handle("/"+name+"/*", h)
	}
	toMerchant := func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/merchant/", http.StatusMovedPermanently)
	}
	r.HandleFunc("/user", toMerchant)
	r.HandleFunc("/user/*", toMerchant)

	gateway.Mount(r, a)
	paypage.Mount(r, a)
	admin.Mount(r, a)
	merchant.Mount(r, a)
	return r
}
