// Package app 负责依赖装配：连接池、缓存、加密、HTTP 客户端与全部 service。server 与 worker 共用同一份装配。
//
// 新增 service 时：在 App 上加一个导出字段，并在 build 里按依赖顺序构造。
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nodeloc/goepay/internal/cache"
	"github.com/nodeloc/goepay/internal/config"
	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/geoip"
	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/idgen"
	"github.com/nodeloc/goepay/internal/secret"
	"github.com/nodeloc/goepay/internal/service/account"
	"github.com/nodeloc/goepay/internal/service/applyment"
	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/service/complaint"
	"github.com/nodeloc/goepay/internal/service/growth"
	"github.com/nodeloc/goepay/internal/service/ledger"
	"github.com/nodeloc/goepay/internal/service/notice"
	"github.com/nodeloc/goepay/internal/service/oauthlogin"
	"github.com/nodeloc/goepay/internal/service/payout"
	"github.com/nodeloc/goepay/internal/service/profitshare"
	"github.com/nodeloc/goepay/internal/service/risk"
	"github.com/nodeloc/goepay/internal/service/smssend"
	"github.com/nodeloc/goepay/internal/service/stats"
	"github.com/nodeloc/goepay/internal/service/subchannel"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/service/trade"
)

// App 持有进程内的全部共享依赖与服务。
type App struct {
	Cfg    *config.Config
	Logger *slog.Logger
	Now    func() time.Time

	Pool   *pgxpool.Pool
	Cache  *cache.Cache
	Secret *secret.Box
	IDGen  *idgen.Generator

	HTTP       *http.Client // 访问上游通道：固定超时，复用连接
	NotifyHTTP *http.Client // 访问商户 notify_url：防 SSRF（GOEPAY_ALLOW_PRIVATE_NOTIFY 控制是否放行内网）
	GeoIP      *geoip.DB    // IP 归属地离线库（订单省份）；数据文件缺失时一律返回未知

	Conf      *sysconf.Service
	Auth      *auth.Service
	Ledger    *ledger.Service
	Risk      *risk.Service
	Trade     *trade.Service
	Payout    *payout.Service
	Stats     *stats.Service
	Complaint *complaint.Service
	Account   *account.Service
	Growth    *growth.Service // 商户增值：站内转账、用户组购买、保证金、邀请返利、实名认证

	SubChannel  *subchannel.Service  // 子通道（见 ext_profitshare.go）
	ProfitShare *profitshare.Service // 分账（见 ext_profitshare.go）
	Applyment   *applyment.Service   // 商户进件（见 ext_applyment.go）

	SMS    *smssend.Service    // 短信发送（见 ext_messaging.go）
	Notice *notice.Service     // 消息通知（见 ext_messaging.go）
	OAuth  *oauthlogin.Service // 第三方快捷登录（见 ext_oauth.go）

	ownsPool  bool
	ownsCache bool
	stops     []func()
}

// Options 允许注入现成的依赖（测试用）；零值字段由 New 自行创建。
type Options struct {
	Pool   *pgxpool.Pool
	Cache  *cache.Cache
	Logger *slog.Logger
	Now    func() time.Time
	GeoIP  *geoip.DB // 不给时按配置的数据文件路径载入
}

// New 按配置连接数据库与 Redis 并装配全部服务。不执行迁移（见 goepay migrate），不启动后台订阅（见 Start）。
func New(ctx context.Context, cfg *config.Config) (*App, error) {
	return NewWith(ctx, cfg, Options{})
}

// NewWith 与 New 相同，但可注入连接池、缓存、日志与时钟。注入的连接由调用方负责关闭。
func NewWith(ctx context.Context, cfg *config.Config, o Options) (_ *App, err error) {
	if cfg == nil {
		return nil, errors.New("app: 缺少配置")
	}
	a := &App{Cfg: cfg, Logger: o.Logger, Now: o.Now, Pool: o.Pool, Cache: o.Cache, GeoIP: o.GeoIP}
	if a.Logger == nil {
		a.Logger = cfg.NewLogger()
	}
	if a.Now == nil {
		a.Now = time.Now
	}
	defer func() {
		if err != nil {
			a.Close()
		}
	}()

	if a.Secret, err = secret.New(cfg.MasterKey); err != nil {
		return nil, fmt.Errorf("app: 初始化主密钥失败：%w", err)
	}
	if a.Pool == nil {
		if a.Pool, err = db.Open(ctx, cfg.DatabaseURL, db.Options{MaxConns: cfg.DBMaxConns}); err != nil {
			return nil, err
		}
		a.ownsPool = true
	}
	if a.Cache == nil {
		if a.Cache, err = cache.New(cfg.RedisURL); err != nil {
			return nil, err
		}
		a.ownsCache = true
		pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err = a.Cache.Ping(pctx)
		cancel()
		if err != nil {
			return nil, fmt.Errorf("app: 无法连接 Redis：%w", err)
		}
	}

	a.IDGen = idgen.New(a.Cache)
	a.HTTP = &http.Client{
		Timeout: 15 * time.Second,
		Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			MaxIdleConns:          100,
			MaxIdleConnsPerHost:   20,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: 15 * time.Second,
		},
	}
	a.NotifyHTTP = httpx.NewSafeClient(httpx.SafeClientOptions{AllowPrivate: cfg.AllowPrivateNotify, Timeout: 10 * time.Second})

	a.build()
	return a, nil
}

// build 按依赖顺序构造全部 service。
func (a *App) build() {
	a.Conf = sysconf.New(sysconf.Deps{Pool: a.Pool, Cache: a.Cache, Secret: a.Secret, Logger: a.Logger, Now: a.Now})
	a.Auth = auth.New(
		auth.Deps{Pool: a.Pool, Cache: a.Cache, Secret: a.Secret, Conf: a.Conf, Logger: a.Logger, Now: a.Now},
		auth.Options{CookieSecure: a.Cfg.IsProd()},
	)
	a.Ledger = ledger.New(ledger.Deps{Pool: a.Pool, Cache: a.Cache, Secret: a.Secret, Conf: a.Conf, Logger: a.Logger, Now: a.Now})
	a.Risk = risk.New(risk.Deps{Pool: a.Pool, Cache: a.Cache, Secret: a.Secret, Conf: a.Conf, Logger: a.Logger, Now: a.Now})
	if a.GeoIP == nil {
		a.GeoIP = geoip.Open(a.Cfg.IP2RegionV4, a.Cfg.IP2RegionV6, a.Logger)
	}
	a.Trade = trade.New(trade.Deps{
		Pool: a.Pool, Cache: a.Cache, Secret: a.Secret, Conf: a.Conf, Logger: a.Logger, Now: a.Now,
		Cfg: a.Cfg, IDGen: a.IDGen, Ledger: a.Ledger, Risk: a.Risk, HTTP: a.HTTP, GeoIP: a.GeoIP,
	})
	a.Payout = payout.New(payout.Deps{
		Pool: a.Pool, Cache: a.Cache, Secret: a.Secret, Conf: a.Conf, Logger: a.Logger, Now: a.Now,
		Cfg: a.Cfg, IDGen: a.IDGen, Ledger: a.Ledger, HTTP: a.HTTP,
	})
	a.Stats = stats.New(stats.Deps{Pool: a.Pool, Cache: a.Cache, Secret: a.Secret, Conf: a.Conf, Logger: a.Logger, Now: a.Now})
	a.Complaint = complaint.New(complaint.Deps{Pool: a.Pool, Cache: a.Cache, Secret: a.Secret, Conf: a.Conf, Logger: a.Logger, Now: a.Now})
	a.Account = account.New(account.Deps{
		Pool: a.Pool, Cache: a.Cache, Secret: a.Secret, Conf: a.Conf, Logger: a.Logger, Now: a.Now,
		Cfg: a.Cfg, IDGen: a.IDGen, Auth: a.Auth, Ledger: a.Ledger, Trade: a.Trade,
	})
	a.buildGrowth()
	a.buildProfitShare()
	a.buildApplyment() // 进件（需在子通道之后，见 ext_applyment.go）
	a.buildMessaging()
	a.buildLedger()   // 账本对账告警（需在消息通知之后，见 ext_ledger.go）
	a.buildSecurity() // 登录安全告警（需在消息通知之后，见 ext_security.go）
}

// Start 完成需要数据库已迁移的启动动作：生成平台 RSA 密钥对（如尚未存在）、订阅配置失效广播。
// server 与 worker 在开始对外服务前调用一次；CLI 的一次性命令不需要。
func (a *App) Start(ctx context.Context) error {
	if err := a.Conf.EnsurePlatformKeys(ctx); err != nil {
		return fmt.Errorf("app: 初始化平台密钥失败（是否已执行 goepay migrate？）：%w", err)
	}
	a.stops = append(a.stops, a.Conf.Start(ctx))
	return nil
}

// OnClose 登记一个在 Close 时调用的清理函数（后注册的先执行）。
func (a *App) OnClose(fn func()) { a.stops = append(a.stops, fn) }

// Health 检查 PostgreSQL 与 Redis 的连通性。
func (a *App) Health(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := a.Pool.Ping(ctx); err != nil {
		return fmt.Errorf("postgres: %w", err)
	}
	if err := a.Cache.Ping(ctx); err != nil {
		return fmt.Errorf("redis: %w", err)
	}
	return nil
}

// SiteURL 返回对外站点根地址（以 / 结尾）：优先系统设置 site_url，其次启动配置 GOEPAY_SITE_URL。
func (a *App) SiteURL(ctx context.Context) string {
	if v := a.Conf.GetString(ctx, sysconf.KeySiteURL); v != "" {
		if v[len(v)-1] != '/' {
			v += "/"
		}
		return v
	}
	return a.Cfg.SiteURL
}

// Close 停止后台订阅并关闭自己创建的连接。可重复调用。
func (a *App) Close() {
	for i := len(a.stops) - 1; i >= 0; i-- {
		a.stops[i]()
	}
	a.stops = nil
	if a.HTTP != nil {
		a.HTTP.CloseIdleConnections()
	}
	if a.NotifyHTTP != nil {
		a.NotifyHTTP.CloseIdleConnections()
	}
	if a.ownsCache && a.Cache != nil {
		_ = a.Cache.Close()
		a.ownsCache = false
	}
	if a.ownsPool && a.Pool != nil {
		a.Pool.Close()
		a.ownsPool = false
	}
}
