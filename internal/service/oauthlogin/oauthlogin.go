// Package oauthlogin 是商户中心的第三方快捷登录：微信（公众号网页授权）与支付宝（独立的开放平台应用）。
//
// 流程（两种身份提供方一致）：
//
//  1. Start：发起方（浏览器）拿到一次性 state 与授权地址；同时下发 nonce Cookie，state 记录里只存 nonce 的散列。
//     微信在 PC 浏览器里无法直接授权，前端把授权地址渲染成二维码，用户用手机微信扫码；
//  2. Callback：第三方带着 code 与 state 跳回本站，服务端换取 openid / user_id 写回 state 记录。
//     回调浏览器带着同一个 nonce Cookie（同一设备）时直接视为就绪；否则（扫码、换了浏览器）必须在回调设备上
//     显式点击「确认」（防扫码劫持：攻击者把自己发起的二维码发给受害者扫）；
//  3. Finish：发起方凭 state + nonce Cookie 取结果（微信扫码时轮询）。state 只能兑换一次。
//     purpose=login：已绑定 → 建立会话（开启二次验证的返回登录票据）；未绑定 → 签发一次性 bind_ticket，
//     由前端引导「登录已有账号并绑定」或「注册新账号」；purpose=bind：把身份绑定到发起绑定的商户。
//
// 安全要点：state 随机 32 字节、一次性、5 分钟有效，Redis 只存散列；nonce Cookie HttpOnly、SameSite=Lax、
// 限定路径；回调地址由站点地址拼出固定路径，不接受请求里的跳转地址（登录后跳转只允许 /merchant/ 下的站内路径）；
// 一个外部身份只能绑定一个商户（数据库唯一约束）；绑定 / 解绑需要二次验证登录密码；开启 TOTP 的账号
// 第三方登录后仍需动态码；第三方返回的错误与日志不含 appsecret、私钥与带密钥的地址。
package oauthlogin

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/nodeloc/goepay/internal/cache"
	"github.com/nodeloc/goepay/internal/config"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/secret"
	"github.com/nodeloc/goepay/internal/service/account"
	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/wechat"
)

// 身份提供方。
const (
	ProviderWechat = model.IdentityWechat
	ProviderAlipay = model.IdentityAlipay
)

// 发起目的。
const (
	PurposeLogin = "login"
	PurposeBind  = "bind"
)

// 审计动作名。
const (
	ActionBind        = "merchant.oauth.bind"
	ActionUnbind      = "merchant.oauth.unbind"
	ActionAdminUnbind = "merchant.oauth.admin_unbind"
)

const (
	stateTTL      = 5 * time.Minute
	bindTicketTTL = 10 * time.Minute
)

// Deps 是服务依赖。
type Deps struct {
	Pool    *pgxpool.Pool
	Cache   *cache.Cache
	Secret  *secret.Box
	Conf    *sysconf.Service
	Logger  *slog.Logger
	Now     func() time.Time
	Cfg     *config.Config
	HTTP    *http.Client // 访问微信 / 支付宝开放平台：固定超时的上游客户端
	Account *account.Service
	Auth    *auth.Service
}

// Service 是快捷登录服务，可并发使用。
type Service struct {
	d Deps

	mu         sync.RWMutex
	wx         wechat.Client
	alipayAuth string // 支付宝授权页基础地址（测试覆盖）
}

// New 创建快捷登录服务。
func New(d Deps) *Service {
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	return &Service{d: d}
}

// SetWechatClient 覆盖微信接口地址（测试指向 httptest 假服务器）。
func (s *Service) SetWechatClient(c wechat.Client) {
	s.mu.Lock()
	s.wx = c
	s.mu.Unlock()
}

// SetAlipayAuthBase 覆盖支付宝授权页基础地址（测试用）。支付宝网关地址是系统设置 oauth_alipay_gateway。
func (s *Service) SetAlipayAuthBase(u string) {
	s.mu.Lock()
	s.alipayAuth = u
	s.mu.Unlock()
}

func (s *Service) wechatClient() wechat.Client {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.wx
}

// ---------------------------------------------------------------- 错误

var (
	errProvider      = model.NotFound("不支持的登录方式")
	errStateInvalid  = model.NewBizError(CodeStateInvalid, 400, "登录请求已失效，请重新发起")
	errBindTicket    = model.NewBizError(CodeBindTicket, 400, "第三方账号授权已过期，请重新授权")
	errUpstream      = model.NewBizError(502, 502, "第三方授权失败，请稍后重试")
	errIdentityTaken = model.Conflict("该第三方账号已绑定其它商户")
	errAlreadyBound  = model.Conflict("当前账号已绑定该类第三方账号，请先解绑")
	errBindSession   = model.Forbidden("请使用发起绑定的账号完成绑定")
)

// 本包特有的业务码（1200 段）。
const (
	CodeStateInvalid = 1201 // state 不存在 / 已使用 / 已过期 / 不属于当前浏览器
	CodeBindTicket   = 1202 // bind_ticket 无效或已过期
	CodeDisabled     = 1203 // 该登录方式未开放或未配置完整
)

func disabled(provider string) error {
	return model.NewBizError(CodeDisabled, 422, providerTitle(provider)+"快捷登录未开放")
}

func providerTitle(p string) string {
	switch p {
	case ProviderWechat:
		return "微信"
	case ProviderAlipay:
		return "支付宝"
	}
	return p
}

// ValidProvider 判断是否为支持的身份提供方。
func ValidProvider(p string) bool { return p == ProviderWechat || p == ProviderAlipay }

// ---------------------------------------------------------------- 配置

// providerConf 是某个身份提供方当前生效的参数。
type providerConf struct {
	appID  string
	secret string // 微信 appsecret（明文，只在内存里）
	alipay *alipayConf
}

// load 读取并校验身份提供方配置；未开放或配置不完整返回 CodeDisabled。
func (s *Service) load(ctx context.Context, provider string) (*providerConf, error) {
	c := s.d.Conf
	switch provider {
	case ProviderWechat:
		if !c.GetBool(ctx, sysconf.KeyOAuthWechatOpen) {
			return nil, disabled(provider)
		}
		id := c.GetInt(ctx, sysconf.KeyOAuthWechatAccountID)
		if id <= 0 {
			return nil, disabled(provider)
		}
		acc, err := store.WxAccountGet(ctx, s.d.Pool, id)
		if errors.Is(err, store.ErrNotFound) || (err == nil && (acc.Status != model.StatusOn || acc.Kind != model.WxKindMP)) {
			s.d.Logger.WarnContext(ctx, "oauthlogin: 微信登录使用的公众号不存在、已停用或不是公众号", "wx_account_id", id)
			return nil, disabled(provider)
		}
		if err != nil {
			return nil, err
		}
		sec, err := s.d.Secret.Open(acc.AppSecret)
		if err != nil || sec == "" {
			s.d.Logger.ErrorContext(ctx, "oauthlogin: 解密公众号 appsecret 失败", "wx_account_id", id)
			return nil, disabled(provider)
		}
		return &providerConf{appID: acc.AppID, secret: sec}, nil
	case ProviderAlipay:
		if !c.GetBool(ctx, sysconf.KeyOAuthAlipayOpen) {
			return nil, disabled(provider)
		}
		ac, err := s.alipayConf(ctx)
		if err != nil {
			s.d.Logger.WarnContext(ctx, "oauthlogin: 支付宝登录配置不完整", "err", err)
			return nil, disabled(provider)
		}
		return &providerConf{appID: ac.appID, alipay: ac}, nil
	}
	return nil, errProvider
}

// Enabled 判断某个身份提供方当前是否可用（已开放且配置完整）。
func (s *Service) Enabled(ctx context.Context, provider string) bool {
	_, err := s.load(ctx, provider)
	return err == nil
}

// siteURL 返回站点根地址（以 / 结尾）：系统设置 site_url 优先，其次启动配置。
func (s *Service) siteURL(ctx context.Context) string {
	v := s.d.Conf.GetString(ctx, sysconf.KeySiteURL)
	if v == "" && s.d.Cfg != nil {
		v = s.d.Cfg.SiteURL
	}
	if v != "" && !strings.HasSuffix(v, "/") {
		v += "/"
	}
	return v
}

// CallbackPath 返回第三方回调的站内路径（不含站点地址）。
func CallbackPath(provider string) string {
	return "merchant/api/auth/oauth/" + provider + "/callback"
}

func (s *Service) callbackURL(ctx context.Context, provider string) string {
	return s.siteURL(ctx) + CallbackPath(provider)
}

// canRegister 判断未绑定的第三方账号能否直接注册新商户（与 account.PublicConfig 的 oauth_unbound_mode 判定一致）。
func (s *Service) canRegister(ctx context.Context) bool {
	c := s.d.Conf
	return c.GetString(ctx, sysconf.KeyOAuthUnboundMode) == sysconf.OAuthUnboundRegister && c.GetBool(ctx, sysconf.KeyRegOpen)
}

// ---------------------------------------------------------------- 小工具

func randHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err) // 随机数源故障：无法安全继续
	}
	return hex.EncodeToString(b)
}

func hashOf(v string) string {
	sum := sha256.Sum256([]byte(v))
	return hex.EncodeToString(sum[:])
}

func sameHash(a, b string) bool {
	return len(a) > 0 && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// validToken 判断票据形状（64 位十六进制）。
func validToken(t string) bool {
	if len(t) != 64 {
		return false
	}
	for i := 0; i < len(t); i++ {
		c := t[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// getDel 原子地读取并删除 JSON 值；不存在时 ok=false。
func (s *Service) getDel(ctx context.Context, key string, dst any) (bool, error) {
	b, err := s.d.Cache.Client().GetDel(ctx, s.d.Cache.Key(key)).Bytes()
	if errors.Is(err, redis.Nil) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := jsonUnmarshal(b, dst); err != nil {
		return false, err
	}
	return true, nil
}

// setKeepTTL 覆盖 JSON 值但保留原有过期时间。
func (s *Service) setKeepTTL(ctx context.Context, key string, v any) error {
	b, err := jsonMarshal(v)
	if err != nil {
		return err
	}
	return s.d.Cache.Client().SetArgs(ctx, s.d.Cache.Key(key), b, redis.SetArgs{KeepTTL: true}).Err()
}

// audit 以商户身份写审计日志。
func (s *Service) audit(ctx context.Context, merchantID int64, ip, action string, detail any) {
	if s.d.Auth == nil {
		return
	}
	s.d.Auth.AuditAs(ctx, model.ActorMerchant, merchantID, ip, action, fmt.Sprint(merchantID), detail)
}

// SafeNext 校验「登录后跳转」地址：只接受 /merchant/ 下的站内相对路径，其余返回空串。
func SafeNext(next string) string {
	next = strings.TrimSpace(next)
	if next == "" || len(next) > 200 || !strings.HasPrefix(next, "/merchant/") {
		return ""
	}
	if strings.Contains(next, "//") || strings.ContainsAny(next, "\\\r\n\t ") || strings.Contains(next, "/../") {
		return ""
	}
	return next
}
