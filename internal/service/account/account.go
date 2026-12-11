// Package account 实现商户账户相关业务：注册（邀请码 / 邮箱验证码）、登录（密码 / pid+key / TOTP）、资料与安全设置、
// API 密钥（查看、重置、配置 RSA 公钥）、授权域名、测试支付与余额充值、收款码、概览数据、邮件发送。
//
// 约定：
//   - 登录流程按 auth 包文档里的模板实现（Check → VerifyPasswordContext → Failed/Succeeded → CreateSession）；
//     旧商户口令校验时 legacySalt 传商户 ID 的十进制字符串，校验成功且 needsRehash 时立即用 auth.HashPassword 升级；
//   - 敏感操作（查看/重置密钥、改结算账号、改邮箱、解绑 TOTP 等）先经 Reauth 二次验证登录密码，失败计入限速，并写审计日志；
//   - 找回密码后吊销全部会话；自助改密、重置密钥、关闭 TOTP 后吊销「其它」会话（当前会话刚通过二次验证，予以保留）；
//   - merchants.api_key 用 Deps.Secret 加解密，只有 RevealAPIKey / ResetAPIKey 返回明文；
//   - 所有方法都以调用方传入的 merchantID 限定数据范围，该 ID 必须来自会话（auth.MerchantID），不得取自请求参数。
package account

import (
	"context"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nodeloc/goepay/internal/cache"
	"github.com/nodeloc/goepay/internal/config"
	"github.com/nodeloc/goepay/internal/idgen"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/secret"
	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/service/ledger"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/service/trade"
)

// Deps 是服务依赖。
type Deps struct {
	Pool   *pgxpool.Pool
	Cache  *cache.Cache
	Secret *secret.Box
	Conf   *sysconf.Service
	Logger *slog.Logger
	Now    func() time.Time

	Cfg    *config.Config
	IDGen  *idgen.Generator
	Auth   *auth.Service
	Ledger *ledger.Service
	Trade  *trade.Service // 充值 / 测试订单经 trade.CreateOrder 创建

	Mailer Mailer // 可选：注入后一律用它发信（测试用 MemoryMailer）；nil 时按系统设置的 smtp_* 现建 SMTP 发信器
}

// Service 是商户账户服务，可并发使用。
type Service struct {
	d Deps

	mu     sync.RWMutex
	mailer Mailer
	sms    SMSSender        // 短信验证码发送能力（SetSMS 注入）
	binder LoginBinder      // 登录后兑换第三方绑定票据（SetLoginBinder 注入）
	onReg  []RegisteredHook // 注册成功后的扩展钩子（OnRegistered 注册，见 ext_hooks.go）

	bg sync.WaitGroup // 后台邮件发送
}

// New 创建商户账户服务。
func New(d Deps) *Service {
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	return &Service{d: d, mailer: d.Mailer}
}

// SetMailer 替换发信器（测试注入 MemoryMailer；传 nil 恢复为按系统设置发信）。
func (s *Service) SetMailer(m Mailer) {
	s.mu.Lock()
	s.mailer = m
	s.mu.Unlock()
}

// Wait 等待后台邮件发送全部结束（测试与优雅退出时调用）。
func (s *Service) Wait() { s.bg.Wait() }

// 本包特有的业务码（1100 段），前端可据此分支。
const (
	CodeBadPassword = 1101 // 二次验证的登录密码不正确
	CodeNoPassword  = 1102 // 账号尚未设置登录密码
	CodeBadCode     = 1103 // 邮箱验证码错误或已过期

	CodeEmailUnverified = 1104 // 登录邮箱尚未验证归属，不能绑定其它登录方式 / 开启密钥登录
)

// 审计动作名（audit_logs.action）。登录相关沿用 auth.ActionLogin / ActionLoginFail / ActionLogout。
const (
	ActionRegister       = "merchant.register"
	ActionPasswordReset  = "merchant.password.reset"
	ActionPasswordChange = "merchant.password.change"
	ActionReauthFail     = "merchant.reauth_fail"
	ActionProfileUpdate  = "merchant.profile.update"
	ActionEmailChange    = "merchant.email.change"
	ActionSettleAccount  = "merchant.settle_account.update"
	ActionKeyView        = "merchant.key.view"
	ActionKeyReset       = "merchant.key.reset"
	ActionKeyType        = "merchant.key_type.update"
	ActionPublicKey      = "merchant.public_key.update"
	ActionKeyLogin       = "merchant.key_login.update"
	ActionTOTPEnable     = "merchant.totp.enable"
	ActionTOTPDisable    = "merchant.totp.disable"
	ActionDomainAdd      = "merchant.domain.add"
	ActionDomainDelete   = "merchant.domain.delete"
	ActionSessionRevoke  = "merchant.session.revoke"
)

func midStr(id int64) string { return strconv.FormatInt(id, 10) }

// audit 以商户身份写审计日志。detail 中不得出现口令、密钥等敏感内容。
func (s *Service) audit(ctx context.Context, merchantID int64, ip, action, target string, detail any) {
	if s.d.Auth == nil {
		return
	}
	s.d.Auth.AuditAs(ctx, model.ActorMerchant, merchantID, ip, action, target, detail)
}

// invalidateMerchant 通知各进程丢弃该商户的进程内缓存（密钥、公钥、签名方式等变更后调用）。
func (s *Service) invalidateMerchant(ctx context.Context, merchantID int64) {
	if s.d.Trade != nil {
		// 交易核心缓存了商户凭据：本进程立即丢弃，并由它广播给其它进程
		s.d.Trade.InvalidateMerchant(ctx, merchantID)
		return
	}
	if s.d.Cache == nil {
		return
	}
	if err := s.d.Cache.Publish(ctx, cache.ChanInvalidate, "merchant:"+midStr(merchantID)); err != nil {
		s.d.Logger.WarnContext(ctx, "account: 广播商户缓存失效失败", "merchant_id", merchantID, "err", err)
	}
}

// Merchant 读取商户（不存在返回 404 业务错误）。
func (s *Service) Merchant(ctx context.Context, merchantID int64) (*model.Merchant, error) {
	m, err := s.getMerchant(ctx, merchantID)
	if err != nil {
		return nil, err
	}
	return m, nil
}
