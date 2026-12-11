// Package auth 提供登录与会话相关的全部安全原语：
//
//   - 口令：argon2id 生成；校验时兼容 bcrypt 与易支付旧商户哈希，并提示升级（password.go）；
//   - 会话：256 bit 随机令牌，Redis 只保存 SHA-256(token) → 会话 JSON，滑动过期 + 绝对过期，可按主体吊销全部会话（session.go）；
//   - CSRF：每个会话一个令牌，非安全方法必须带 X-CSRF-Token 头（middleware.go）；
//   - TOTP 二次验证，带防重放（totp.go）；
//   - 登录失败限速与阶梯锁定，按用途分开命名空间，按账号 + 按来源（throttle.go）；
//   - chi 中间件 RequireAdmin(perms...) / RequireMerchant，把会话放进 context（middleware.go）；
//   - 管理员登录、改密的完整流程（admin.go）；商户登录流程由 account 服务用这些原语实现；
//   - 审计日志助手 Audit（audit.go）。
//
// 典型的登录流程（商户登录请照此实现）：
//
//	sub := auth.LoginSubject(kind, account)                                           // 客户端提交的账号串一律用 LoginSubject
//	if err := a.Check(ctx, sub, ip); err != nil { return err }                        // 锁定中 → 429
//	user := 查库; ok, rehash, err := auth.VerifyPasswordContext(ctx, user.PasswordHash, pw, salt) // 账号不存在时调 auth.DummyVerifyContext(ctx, pw)
//	if !ok { a.Failed(ctx, sub, ip); a.Audit(...login_fail...); return 401 }
//	if user.TOTPEnabled && !a.TOTPVerifySealed(ctx, kind, user.ID, user.TOTPSecret, code) { 同上；未提供 code 时返回 model.ErrNeedTOTP }
//	a.Succeeded(ctx, sub, ip); if rehash { 用 HashPassword 重新保存 }
//	token, sess, _ := a.CreateSession(ctx, auth.Session{Kind: kind, SubjectID: user.ID, ...}); a.SetCookie(w, kind, token)
package auth

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nodeloc/goepay/internal/cache"
	"github.com/nodeloc/goepay/internal/secret"
	"github.com/nodeloc/goepay/internal/service/sysconf"
)

// Deps 是服务依赖。
type Deps struct {
	Pool   *pgxpool.Pool
	Cache  *cache.Cache
	Secret *secret.Box
	Conf   *sysconf.Service
	Logger *slog.Logger
	Now    func() time.Time
}

// Options 是会话参数；零值使用默认。
type Options struct {
	AdminIdle    time.Duration // 管理员会话空闲过期，默认 2 小时
	MerchantIdle time.Duration // 商户会话空闲过期，默认 12 小时
	AbsoluteMax  time.Duration // 会话绝对有效期（无论是否活跃），默认 7 天
	CookieSecure bool          // Cookie 加 Secure 属性（生产环境必须为 true）
}

// Service 是认证服务，可并发使用。
type Service struct {
	d    Deps
	opts Options

	delay   func(ctx context.Context, d time.Duration) // 登录渐进延迟；nil 表示真实等待（测试可替换）
	onAlert func(ctx context.Context, a SecurityAlert) // 安全告警（见 SetAlert）
}

// 安全告警的种类。
const (
	AlertAccountLocked = "account_locked" // 账号（不分来源）登录失败次数过多：失败过的来源已被锁定，陌生来源受限（见 throttle.go）
	AlertTOTPLocked    = "totp_locked"    // 动态验证码连续错误，已暂停动态码输入
)

// SecurityAlert 是认证服务发出的安全告警（app 把它接到消息通知的「安全告警」事件）。
type SecurityAlert struct {
	Event     string // AlertXxx
	Kind      Kind
	Account   string // 登录账号（已规整为小写）；TOTP 锁定时为主体 ID
	IP        string
	Fails     int64
	LockedFor time.Duration
}

// SetAlert 设置安全告警的接收函数（构造完成后、开始服务前调用一次）。告警只是通知，不影响登录流程。
func (s *Service) SetAlert(fn func(ctx context.Context, a SecurityAlert)) { s.onAlert = fn }

func (s *Service) alert(ctx context.Context, a SecurityAlert) {
	if s.onAlert != nil {
		s.onAlert(context.WithoutCancel(ctx), a)
	}
}

// New 创建认证服务。
func New(d Deps, opts Options) *Service {
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if opts.AdminIdle <= 0 {
		opts.AdminIdle = 2 * time.Hour
	}
	if opts.MerchantIdle <= 0 {
		opts.MerchantIdle = 12 * time.Hour
	}
	if opts.AbsoluteMax <= 0 {
		opts.AbsoluteMax = 7 * 24 * time.Hour
	}
	return &Service{d: d, opts: opts}
}
