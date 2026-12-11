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
	fail := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }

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
	} else {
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
	}

	if len(errs) > 0 {
		return nil, fmt.Errorf("配置错误：%w", errors.Join(errs...))
	}
	return c, nil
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
func (c *Config) NewLogger() *slog.Logger {
	opts := &slog.HandlerOptions{Level: c.LogLevel}
	if c.LogFormat == "text" {
		return slog.New(slog.NewTextHandler(os.Stderr, opts))
	}
	return slog.New(slog.NewJSONHandler(os.Stderr, opts))
}
