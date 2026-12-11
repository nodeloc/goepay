// Package config 负责从环境变量（以及工作目录下的 .env 文件）加载并校验运行配置。
//
// 全部配置项都以 GOEPAY_ 为前缀，见 .env.example。真实环境变量优先于 .env 文件。
package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/nodeloc/goepay/internal/logctx"
)

// 运行环境取值。
const (
	EnvDev  = "dev"
	EnvProd = "prod"
	EnvTest = "test"
)

// Config 是进程的全部启动配置。业务可调参数（站点名称、结算规则等）不在这里，见 service/sysconf。
type Config struct {
	Env         string // dev / prod / test
	HTTPAddr    string // 监听地址，默认 127.0.0.1:8190
	DatabaseURL string // postgres://user:pass@host:port/db
	RedisURL    string // redis://[:pass@]host:port/db
	MasterKey   []byte // 32 字节主密钥（AES-256-GCM），用于敏感字段落库加密
	SiteURL     string // 站点根地址，保证以 / 结尾，如 https://pay.example.com/

	TrustedProxies     []netip.Prefix // 只有来自这些网段的请求才采信 X-Forwarded-For / X-Real-IP
	AllowPrivateNotify bool           // 允许商户回调地址指向内网（仅开发测试）
	EnableMockChannel  bool           // 注册 mock 测试通道（生产必须关闭）

	LogLevel  slog.Level
	LogFormat string // json / text

	// 仅开发环境：把短信服务商 / 微信开放接口指向本机假服务，便于在不外呼的情况下联调（生产环境设置即拒绝启动）
	DevSMSEndpoint   string
	DevWechatOpenURL string
	DevWechatAPIURL  string

	// ip2region 离线库（IP 归属地 → 订单省份）。文件不存在时省份记为未知，不影响下单。
	IP2RegionV4 string // 默认 ./data/ip2region_v4.xdb
	IP2RegionV6 string // 默认 ./data/ip2region_v6.xdb

	DBMaxConns    int // 连接池上限
	NotifyWorkers int // 商户回调并发投递数
	// NotifyMerchantWorkers 是单个商户同时在途的回调投递数上限；0 表示自动（NotifyWorkers/4，至少 1）
	NotifyMerchantWorkers int
	ShutdownTimeout       time.Duration // 优雅退出等待时长

	// 运行时韧性（见 docs/deployment.md「超时与降级」）
	DBStatementTimeout time.Duration // 会话默认 statement_timeout，0 = 不限；后台任务按自己的超时放宽
	DBIdleTxTimeout    time.Duration // 会话默认 idle_in_transaction_session_timeout，0 = 不限
	RequestTimeout     time.Duration // HTTP 请求的处理截止时间（写入请求 ctx），0 = 不限
	RedisOpTimeout     time.Duration // 单次 Redis 命令的读写超时
	RedisBreakerFails  int           // Redis 连续失败多少次后熔断，0 = 不熔断
	RedisBreakerCool   time.Duration // 熔断后多久放一个探测请求
	RedisRequired      bool          // true：Redis 不可用时拒绝启动、/readyz 返回 503；默认 false（降级运行）

	// MetricsAddr 是 /metrics 与本机健康检查（/livez、/readyz）的独立监听地址，空 = 不开启。
	// 只应监听本机或内网地址，不要暴露到公网。
	MetricsAddr string
	// MetricsAllowRemote 允许 MetricsAddr 监听非本机地址（GOEPAY_METRICS_ALLOW_REMOTE）。
	// 生产环境下不显式开启就拒绝启动：指标端口没有鉴权。
	MetricsAllowRemote bool

	// Warnings 是加载配置时发现的、不至于拒绝启动但值得运维留意的问题（启动时由调用方写入日志）。
	Warnings []string
}

// IsProd 是否生产环境。
func (c *Config) IsProd() bool { return c.Env == EnvProd }

// Load 先读取工作目录下的 .env（不存在则忽略），再从环境变量构建配置并校验。
func Load() (*Config, error) {
	if err := LoadDotEnv(".env"); err != nil {
		return nil, err
	}
	return FromLookup(os.LookupEnv)
}

// FromLookup 从给定的查找函数构建配置，便于测试。
func FromLookup(lookup func(string) (string, bool)) (*Config, error) {
	get := func(key, def string) string {
		if v, ok := lookup(key); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
		return def
	}
	var errs []error
	var warnings []string
	fail := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }
	warn := func(format string, args ...any) { warnings = append(warnings, fmt.Sprintf(format, args...)) }

	c := &Config{
		Env:         strings.ToLower(get("GOEPAY_ENV", "")),
		HTTPAddr:    get("GOEPAY_HTTP_ADDR", "127.0.0.1:8190"),
		DatabaseURL: get("GOEPAY_DATABASE_URL", ""),
		RedisURL:    get("GOEPAY_REDIS_URL", ""),
		SiteURL:     get("GOEPAY_SITE_URL", ""),
		LogFormat:   strings.ToLower(get("GOEPAY_LOG_FORMAT", "json")),
	}

	switch c.Env {
	case "":
		// 没有默认值：忘记设置时若按 dev 运行，Cookie 不带 Secure、没有 HSTS，验证码还可能写进日志
		fail("缺少 GOEPAY_ENV：请显式设置运行环境（生产环境设为 prod；可选 dev / prod / test）")
	case EnvDev, EnvProd, EnvTest:
	case "production":
		c.Env = EnvProd
	case "development":
		c.Env = EnvDev
	default:
		fail("GOEPAY_ENV 取值无效：%q（可选 dev / prod / test）", c.Env)
	}

	if _, _, err := net.SplitHostPort(c.HTTPAddr); err != nil {
		fail("GOEPAY_HTTP_ADDR 格式不正确：%v", err)
	}

	if c.DatabaseURL == "" {
		fail("缺少 GOEPAY_DATABASE_URL")
	} else if u, err := url.Parse(c.DatabaseURL); err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		fail("GOEPAY_DATABASE_URL 必须是 postgres:// 开头的连接串")
	}
	if c.RedisURL == "" {
		fail("缺少 GOEPAY_REDIS_URL")
	} else if u, err := url.Parse(c.RedisURL); err != nil || (u.Scheme != "redis" && u.Scheme != "rediss") {
		fail("GOEPAY_REDIS_URL 必须是 redis:// 或 rediss:// 开头的连接串")
	}

	if mk := get("GOEPAY_MASTER_KEY", ""); mk == "" {
		fail("缺少 GOEPAY_MASTER_KEY：必须是 base64 编码的 32 字节随机数，可用 `goepay keygen` 或 `openssl rand -base64 32` 生成；出于安全考虑没有默认值")
	} else if key, err := DecodeMasterKey(mk); err != nil {
		fail("GOEPAY_MASTER_KEY 无效：%v", err)
	} else if n := distinctBytes(key); c.IsProd() && n < weakKeyReject {
		// 长度够但明显不是随机数（全 0、重复字节、把一个短词重复填满 32 字节等）：真正随机的 32 字节不可能被这条规则拒绝
		fail("GOEPAY_MASTER_KEY 不是随机数（32 个字节里只有 %d 种取值）：请用 `goepay keygen` 或 `openssl rand -base64 32` 重新生成", n)
	} else {
		if c.IsProd() && n < weakKeyWarn {
			warn("GOEPAY_MASTER_KEY 看起来不是随机生成的（32 个字节里只有 %d 种取值，像是口令或十六进制文本）：它保护着数据库里的全部密钥，新部署请改用 `goepay keygen` 生成；已有数据的实例不要直接更换（已有密文会解不开，见 docs/deployment.md「主密钥」）", n)
		}
		c.MasterKey = key
	}

	if c.SiteURL == "" {
		if c.IsProd() {
			fail("生产环境必须设置 GOEPAY_SITE_URL")
		} else {
			c.SiteURL = "http://" + c.HTTPAddr + "/"
		}
	}
	if c.SiteURL != "" {
		u, err := url.Parse(c.SiteURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			fail("GOEPAY_SITE_URL 必须是 http(s):// 开头的完整地址")
		} else if !strings.HasSuffix(c.SiteURL, "/") {
			c.SiteURL += "/"
		}
	}

	if tp, err := ParsePrefixes(get("GOEPAY_TRUSTED_PROXIES", "")); err != nil {
		fail("GOEPAY_TRUSTED_PROXIES 无效：%v", err)
	} else {
		c.TrustedProxies = tp
	}

	parseBool := func(key string, def bool) bool {
		v := get(key, "")
		if v == "" {
			return def
		}
		b, err := strconv.ParseBool(v)
		if err != nil {
			fail("%s 必须是 true 或 false", key)
			return def
		}
		return b
	}
	parseInt := func(key string, def, min, max int) int {
		v := get(key, "")
		if v == "" {
			return def
		}
		n, err := strconv.Atoi(v)
		if err != nil || n < min || n > max {
			fail("%s 必须是 %d~%d 之间的整数", key, min, max)
			return def
		}
		return n
	}

	c.AllowPrivateNotify = parseBool("GOEPAY_ALLOW_PRIVATE_NOTIFY", false)
	c.EnableMockChannel = parseBool("GOEPAY_ENABLE_MOCK_CHANNEL", false)
	c.DevSMSEndpoint = get("GOEPAY_DEV_SMS_ENDPOINT", "")
	c.DevWechatOpenURL = get("GOEPAY_DEV_WECHAT_OPEN_BASE", "")
	c.DevWechatAPIURL = get("GOEPAY_DEV_WECHAT_API_BASE", "")
	for key, v := range map[string]string{"GOEPAY_DEV_SMS_ENDPOINT": c.DevSMSEndpoint, "GOEPAY_DEV_WECHAT_OPEN_BASE": c.DevWechatOpenURL, "GOEPAY_DEV_WECHAT_API_BASE": c.DevWechatAPIURL} {
		if v != "" && !strings.HasPrefix(v, "http://") && !strings.HasPrefix(v, "https://") {
			fail("%s 必须是 http(s) 地址", key)
		}
	}
	c.IP2RegionV4 = get("GOEPAY_IP2REGION_V4", "./data/ip2region_v4.xdb")
	c.IP2RegionV6 = get("GOEPAY_IP2REGION_V6", "./data/ip2region_v6.xdb")
	c.DBMaxConns = parseInt("GOEPAY_DB_MAX_CONNS", 20, 1, 1000)
	c.NotifyWorkers = parseInt("GOEPAY_NOTIFY_WORKERS", 16, 1, 256)
	c.NotifyMerchantWorkers = parseInt("GOEPAY_NOTIFY_MERCHANT_WORKERS", 0, 0, 256)
	c.ShutdownTimeout = time.Duration(parseInt("GOEPAY_SHUTDOWN_TIMEOUT_SECONDS", 20, 1, 600)) * time.Second
	c.DBStatementTimeout = time.Duration(parseInt("GOEPAY_DB_STATEMENT_TIMEOUT_SECONDS", 30, 0, 3600)) * time.Second
	c.DBIdleTxTimeout = time.Duration(parseInt("GOEPAY_DB_IDLE_TX_TIMEOUT_SECONDS", 60, 0, 3600)) * time.Second
	c.RequestTimeout = time.Duration(parseInt("GOEPAY_HTTP_REQUEST_TIMEOUT_SECONDS", 30, 0, 600)) * time.Second
	c.RedisOpTimeout = time.Duration(parseInt("GOEPAY_REDIS_OP_TIMEOUT_MS", 200, 10, 10000)) * time.Millisecond
	c.RedisBreakerFails = parseInt("GOEPAY_REDIS_BREAKER_THRESHOLD", 5, 0, 1000)
	c.RedisBreakerCool = time.Duration(parseInt("GOEPAY_REDIS_BREAKER_COOLDOWN_SECONDS", 10, 1, 600)) * time.Second
	c.RedisRequired = parseBool("GOEPAY_REDIS_REQUIRED", false)
	c.MetricsAddr = get("GOEPAY_METRICS_ADDR", "")
	c.MetricsAllowRemote = parseBool("GOEPAY_METRICS_ALLOW_REMOTE", false)
	if c.MetricsAddr != "" {
		if host, _, err := net.SplitHostPort(c.MetricsAddr); err != nil {
			fail("GOEPAY_METRICS_ADDR 格式不正确：%v", err)
		} else if c.MetricsAddr == c.HTTPAddr {
			fail("GOEPAY_METRICS_ADDR 不能与 GOEPAY_HTTP_ADDR 相同：指标端口应单独监听本机地址")
		} else if !IsLoopbackHost(host) {
			// 指标端口没有鉴权：/metrics 里有路由、流量与连接池状态，/readyz 会去探测数据库
			switch {
			case c.IsProd() && !c.MetricsAllowRemote:
				fail("生产环境的 GOEPAY_METRICS_ADDR 必须是本机地址（127.0.0.1 / ::1 / localhost）；确实需要让监控系统跨主机抓取时，请设置 GOEPAY_METRICS_ALLOW_REMOTE=true 并用防火墙只放行监控系统")
			default:
				warn("GOEPAY_METRICS_ADDR（%s）不是本机地址：指标端口没有鉴权，请确认防火墙只放行监控系统访问", c.MetricsAddr)
			}
		}
	}

	switch strings.ToLower(get("GOEPAY_LOG_LEVEL", "info")) {
	case "debug":
		c.LogLevel = slog.LevelDebug
	case "info":
		c.LogLevel = slog.LevelInfo
	case "warn", "warning":
		c.LogLevel = slog.LevelWarn
	case "error":
		c.LogLevel = slog.LevelError
	default:
		fail("GOEPAY_LOG_LEVEL 取值无效（可选 debug / info / warn / error）")
	}
	if c.LogFormat != "json" && c.LogFormat != "text" {
		fail("GOEPAY_LOG_FORMAT 取值无效（可选 json / text）")
	}

	if c.IsProd() {
		if c.AllowPrivateNotify {
			fail("生产环境禁止开启 GOEPAY_ALLOW_PRIVATE_NOTIFY")
		}
		if c.EnableMockChannel {
			fail("生产环境禁止开启 GOEPAY_ENABLE_MOCK_CHANNEL（mock 通道可以在没有真实付款的情况下把订单标记为已支付）")
		}
		if strings.HasPrefix(c.SiteURL, "http://") {
			fail("生产环境的 GOEPAY_SITE_URL 必须使用 https")
		}
		if c.DevSMSEndpoint != "" || c.DevWechatOpenURL != "" || c.DevWechatAPIURL != "" {
			fail("生产环境禁止设置 GOEPAY_DEV_* 开发联调变量")
		}
		// 监听在本机地址，说明前面一定有反向代理；不设可信代理就不会采信 X-Forwarded-For，
		// 所有请求的来源都是反向代理的地址
		if host, _, err := net.SplitHostPort(c.HTTPAddr); err == nil && IsLoopbackHost(host) && len(c.TrustedProxies) == 0 {
			warn("GOEPAY_HTTP_ADDR（%s）只监听本机、而 GOEPAY_TRUSTED_PROXIES 为空：所有请求的来源 IP 都会被记成反向代理的地址——全站共用一个限流桶（一个人刷接口，所有人被限流），登录失败锁定与 IP 黑名单失去意义。请把反向代理的地址（同机部署填 127.0.0.1,::1）写进 GOEPAY_TRUSTED_PROXIES", c.HTTPAddr)
		}
	}
	if u, err := url.Parse(c.DatabaseURL); err == nil && c.DatabaseURL != "" {
		if host := u.Hostname(); !localServiceHost(host) && strings.EqualFold(u.Query().Get("sslmode"), "disable") {
			warn("GOEPAY_DATABASE_URL 指向非本机地址（%s）却设置了 sslmode=disable：数据库口令与全部业务数据将明文经过网络，请启用 TLS（sslmode=verify-full）", host)
		}
	}
	if u, err := url.Parse(c.RedisURL); err == nil && c.RedisURL != "" {
		_, hasPass := u.User.Password()
		if host := u.Hostname(); !localServiceHost(host) && !hasPass {
			warn("GOEPAY_REDIS_URL 指向非本机地址（%s）却没有设置口令：登录会话、验证码等都保存在 Redis 里，请为 Redis 设置口令（并尽量使用 rediss://）", host)
		}
	}

	if len(errs) > 0 {
		return nil, fmt.Errorf("配置错误：%w", errors.Join(errs...))
	}
	c.Warnings = warnings
	return c, nil
}

// IsLoopbackHost 判断监听 / 连接地址的主机部分是否为本机回环（127.0.0.0/8、::1、localhost）。
func IsLoopbackHost(h string) bool {
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(strings.Trim(h, "[]"))
	return ip != nil && ip.IsLoopback()
}

// localServiceHost 判断数据库 / Redis 的主机是否算「本机或同一私有网络里的服务名」，这类地址不做明文传输告警：
// 空（Unix 套接字）、回环地址、localhost，以及不带点的单标签主机名（docker compose / Kubernetes 的服务名，
// 如 postgres、redis——流量只在容器网络内）。IP 地址（含内网段）与带点的域名都算远程。
func localServiceHost(h string) bool {
	if h == "" || strings.HasPrefix(h, "/") || IsLoopbackHost(h) {
		return true
	}
	return net.ParseIP(h) == nil && !strings.Contains(h, ".")
}

// 主密钥的随机性只能粗略判断：数一数 32 个字节里有多少种不同的取值。均匀随机的 32 字节平均有 30 种以上，
// 少于 20 种的概率不到 10^-12。生产环境下：
//   - 少于 weakKeyReject 种：拒绝启动（全 0、重复字节、把一个短词循环填满）；
//   - 少于 weakKeyWarn 种：只告警（例如把 32 个十六进制字符当成了密钥——约 128 位熵，能用但不符合要求；
//     不拒绝是为了不让已经这样部署的实例在升级后起不来）。
const (
	weakKeyReject = 8
	weakKeyWarn   = 20
)

func distinctBytes(key []byte) int {
	var seen [256]bool
	distinct := 0
	for _, b := range key {
		if !seen[b] {
			seen[b] = true
			distinct++
		}
	}
	return distinct
}

// DecodeMasterKey 解析 base64（标准或 URL 安全、带或不带填充）编码的 32 字节主密钥。
func DecodeMasterKey(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	var key []byte
	var err error
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if key, err = enc.DecodeString(s); err == nil {
			break
		}
	}
	if err != nil {
		return nil, errors.New("不是合法的 base64")
	}
	if len(key) != 32 {
		return nil, fmt.Errorf("解码后长度为 %d 字节，要求 32 字节", len(key))
	}
	return key, nil
}

// ParsePrefixes 解析逗号分隔的 IP 或 CIDR 列表。
func ParsePrefixes(s string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if strings.Contains(part, "/") {
			p, err := netip.ParsePrefix(part)
			if err != nil {
				return nil, fmt.Errorf("%q 不是合法的 CIDR", part)
			}
			out = append(out, p.Masked())
			continue
		}
		addr, err := netip.ParseAddr(part)
		if err != nil {
			return nil, fmt.Errorf("%q 不是合法的 IP", part)
		}
		addr = addr.Unmap()
		out = append(out, netip.PrefixFrom(addr, addr.BitLen()))
	}
	return out, nil
}

// NewLogger 按配置构建 slog.Logger（输出到 stderr）。
// 外面包一层 logctx.Handler：用 XxxContext(ctx, …) 记日志时自动带上 ctx 里的 request_id / trade_no / merchant_id。
func (c *Config) NewLogger() *slog.Logger {
	opts := &slog.HandlerOptions{Level: c.LogLevel}
	var h slog.Handler
	if c.LogFormat == "text" {
		h = slog.NewTextHandler(os.Stderr, opts)
	} else {
		h = slog.NewJSONHandler(os.Stderr, opts)
	}
	return slog.New(logctx.NewHandler(h))
}
