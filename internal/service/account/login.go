package account

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"strings"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
)

// LoginInput 是商户登录入参。按以下顺序判定登录方式：LoginTicket 非空 → 登录票据 + 动态码；
// Phone 或 SMSCode 非空 → 手机号 + 短信验证码；PID 非 0 或 Key 非空 → 商户 ID + 密钥；否则账号 + 密码。
type LoginInput struct {
	Account  string // 邮箱或手机号
	Password string
	PID      int64
	Key      string
	TOTPCode string // 开启二次验证的账号必填
	IP       string
	UA       string

	Phone       string // 短信登录：手机号
	SMSCode     string // 短信登录：验证码（scene=login）
	LoginTicket string // 第一因子已通过后签发的登录票据（见 ticket.go）
	BindTicket  string // 可选：第三方登录未绑定时签发的待绑定票据，登录成功后自动绑定到该账号
}

// LoginResult 是登录成功的结果。Token 由调用方写入 Cookie（Auth.SetCookie）。
type LoginResult struct {
	Token    string
	Session  *auth.Session
	Merchant *model.Merchant

	Bound   string // 本次登录顺带绑定成功的第三方身份（wechat / alipay），没有则为空
	BindErr error  // 带了 BindTicket 但绑定失败的原因（登录本身已成功）
}

// 登录失败统一文案：账号不存在、口令错误、账号形状不对都用同一条，避免泄露账号是否存在。
var (
	errBadCredentials    = model.Unauthorized("账号或密码错误")
	errBadKeyCredentials = model.Unauthorized("商户 ID 或密钥错误")
	errBanned            = model.Forbidden("账号已被停用，如有疑问请联系平台")
)

// dummyKey 用于商户不存在时做一次等长的常数时间比较。
const dummyKey = "00000000000000000000000000000000"

// Login 完成商户登录：锁定检查 → 凭据校验（账号不存在时做等耗时的假校验）→ 账号状态 → 二次验证 →
// 失败计数 / 审计 → 旧口令哈希透明升级 → 创建会话。
//
// 可能返回的业务错误：model.ErrLoginLocked（429）、账号或密码错误（401）、model.ErrNeedTOTP（401，Code=1002：
// 需要带上 totp_code 再次提交；动态码错误时也是这个业务码）、账号已被停用（403）、未开启密钥登录（403）。
//
// 短信登录、登录票据登录在需要二次验证时返回 *LoginPending（同样是 Code=1002，另带 login_ticket）。
func (s *Service) Login(ctx context.Context, in LoginInput) (*LoginResult, error) {
	res, byPassword, err := s.login(ctx, in)
	if err == nil && strings.TrimSpace(in.BindTicket) != "" {
		if byPassword {
			s.bindAfterLogin(ctx, res, in)
		} else {
			// 绑定等于新增一种长期有效的登录方式，与「安全设置」里的绑定一样必须出示登录密码。
			// 只拿到接口密钥或一条短信验证码的人不能借此留下后门；票据不核销，可以改用密码登录后再绑定
			res.BindErr = errBindNeedPassword
		}
	}
	return res, err
}

var errBindNeedPassword = model.Rejected("第三方账号未绑定：请使用账号密码登录来完成绑定，或登录后在「安全设置」中绑定")

// login 按入参选择登录方式；byPassword 表示本次出示了登录密码。
func (s *Service) login(ctx context.Context, in LoginInput) (res *LoginResult, byPassword bool, err error) {
	switch {
	case strings.TrimSpace(in.LoginTicket) != "":
		res, err = s.loginByTicket(ctx, in)
	case strings.TrimSpace(in.Phone) != "" || strings.TrimSpace(in.SMSCode) != "":
		res, err = s.loginBySMS(ctx, in)
	case in.PID != 0 || in.Key != "":
		res, err = s.loginByKey(ctx, in)
	default:
		res, err = s.loginByPassword(ctx, in)
		byPassword = true
	}
	return res, byPassword, err
}

// 登录限速对象（见 auth 包 throttle.go）：客户端提交的账号串只落在「登录」用途里，
// 密钥登录、第三方登录、二次验证各有自己的用途，互相碰不到对方的计数。
func loginSubject(acct string) auth.Subject { return auth.LoginSubject(auth.KindMerchant, acct) }

// subjectLabel 是限速对象写入审计日志时的名字（沿用原来的写法：邮箱 / 手机号、pid:<ID>、wechat:<ID>）。
func subjectLabel(sub auth.Subject) string {
	switch {
	case sub.Scope == auth.ScopeKey:
		return "pid:" + sub.Account
	case sub.Account == "":
		return "-"
	}
	return sub.Account
}

// loginFailed 登记一次失败并写审计，返回应当给用户的错误。
func (s *Service) loginFailed(ctx context.Context, merchantID int64, sub auth.Subject, ip, reason string, fallback error) error {
	return s.loginFailedAs(ctx, merchantID, sub, subjectLabel(sub), ip, reason, fallback)
}

// loginFailedAs 与 loginFailed 相同，审计日志里的账号名由调用方给出（用于不按账号计数的畸形登录名）。
func (s *Service) loginFailedAs(ctx context.Context, merchantID int64, sub auth.Subject, label, ip, reason string, fallback error) error {
	res, err := s.d.Auth.Failed(ctx, sub, ip)
	if err != nil {
		s.d.Logger.ErrorContext(ctx, "account: 登记登录失败出错", "err", err)
	}
	s.audit(ctx, merchantID, ip, auth.ActionLoginFail, label, map[string]any{"reason": reason, "fails": res.Fails})
	if res.LockedFor > 0 {
		mins := int(res.LockedFor.Minutes())
		if mins < 1 {
			mins = 1
		}
		return model.ErrLoginLocked.WithMsg("登录失败次数过多，请 %d 分钟后再试", mins)
	}
	return fallback
}

func (s *Service) loginByPassword(ctx context.Context, in LoginInput) (*LoginResult, error) {
	if strings.TrimSpace(in.Account) == "" || in.Password == "" {
		return nil, model.BadRequest("请输入账号和密码")
	}
	acct, shapeOK := normalizeAccount(in.Account)
	sub := loginSubject(acct)
	if !shapeOK {
		// 形状不对的账号不可能存在：不按账号计数（账号串完全由客户端决定），只按来源计数
		sub = auth.SourceOnlySubject(auth.KindMerchant)
	}
	if err := s.d.Auth.Check(ctx, sub, in.IP); err != nil {
		return nil, err
	}
	if !shapeOK || len(in.Password) > 256 {
		// 同样走一次假校验与失败登记，表现与「账号不存在」一致
		pw := in.Password
		if len(pw) > 256 {
			pw = pw[:256]
		}
		auth.DummyVerifyContext(ctx, pw)
		label := subjectLabel(sub)
		if !shapeOK {
			label = strings.ToLower(strings.TrimSpace(in.Account))
			if len(label) > maxEmailLen {
				label = label[:maxEmailLen]
			}
		}
		return nil, s.loginFailedAs(ctx, 0, sub, label, in.IP, "bad_account", errBadCredentials)
	}
	m, err := store.MerchantGetByAccount(ctx, s.d.Pool, acct)
	if errors.Is(err, store.ErrNotFound) {
		auth.DummyVerifyContext(ctx, in.Password)
		return nil, s.loginFailed(ctx, 0, sub, in.IP, "no_such_user", errBadCredentials)
	}
	if err != nil {
		return nil, fmt.Errorf("account: 查询商户失败：%w", err)
	}
	ok, rehash, err := auth.VerifyPasswordContext(ctx, m.PasswordHash, in.Password, midStr(m.ID))
	if err != nil {
		return nil, err
	}
	if !ok {
		if m.PasswordHash == "" {
			auth.DummyVerifyContext(ctx, in.Password) // 未设置口令的账号：保持与正常校验相近的耗时
		}
		return nil, s.loginFailed(ctx, m.ID, sub, in.IP, "bad_password", errBadCredentials)
	}
	res, err := s.finishLogin(ctx, m, sub, in, "password")
	if err != nil {
		return nil, err
	}
	if rehash {
		// 导入的旧口令哈希（或参数过时的 argon2）在登录成功后透明升级
		if h, herr := auth.HashPassword(in.Password); herr != nil {
			s.d.Logger.WarnContext(ctx, "account: 生成新口令哈希失败", "merchant_id", m.ID, "err", herr)
		} else if _, uerr := store.MerchantUpdate(ctx, s.d.Pool, m.ID, store.Fields{"password_hash": h}); uerr != nil {
			s.d.Logger.WarnContext(ctx, "account: 升级商户口令哈希失败", "merchant_id", m.ID, "err", uerr)
		}
	}
	return res, nil
}

func (s *Service) loginByKey(ctx context.Context, in LoginInput) (*LoginResult, error) {
	if in.PID <= 0 || in.Key == "" {
		return nil, model.BadRequest("请输入商户 ID 和密钥")
	}
	if !s.d.Conf.GetBool(ctx, sysconf.KeyKeyLoginOpen) {
		return nil, model.Forbidden("系统未开放密钥登录，请使用账号密码登录")
	}
	sub := auth.KeySubject(auth.KindMerchant, in.PID)
	acct := subjectLabel(sub)
	if err := s.d.Auth.Check(ctx, sub, in.IP); err != nil {
		return nil, err
	}
	m, err := store.MerchantGet(ctx, s.d.Pool, in.PID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("account: 查询商户失败：%w", err)
	}
	want := dummyKey
	if m != nil {
		plain, oerr := s.d.Secret.Open(m.APIKey)
		if oerr != nil {
			s.d.Logger.ErrorContext(ctx, "account: 商户密钥解密失败", "merchant_id", m.ID)
			m = nil
		} else if plain != "" {
			want = plain
		} else {
			m = nil
		}
	}
	match := subtle.ConstantTimeCompare([]byte(in.Key), []byte(want)) == 1
	if m == nil || !match {
		var id int64
		reason := "no_such_user"
		if m != nil {
			id, reason = m.ID, "bad_key"
		}
		return nil, s.loginFailed(ctx, id, sub, in.IP, reason, errBadKeyCredentials)
	}
	// 密钥正确之后才提示「未开启」，不向没有密钥的人泄露商户配置
	if !m.KeyLogin || m.KeyType == model.KeyTypeRSAOnly {
		s.audit(ctx, m.ID, in.IP, auth.ActionLoginFail, acct, map[string]any{"reason": "key_login_disabled"})
		return nil, model.Forbidden("该商户未开启密钥登录，请使用账号密码登录")
	}
	return s.finishLogin(ctx, m, sub, in, "key")
}

// finishLogin 在凭据校验通过后完成：账号状态 → 二次验证 → 清失败计数 → 创建会话 → 记录登录。
func (s *Service) finishLogin(ctx context.Context, m *model.Merchant, sub auth.Subject, in LoginInput, method string) (*LoginResult, error) {
	acct := subjectLabel(sub)
	if m.Status == model.MerchantBanned {
		s.audit(ctx, m.ID, in.IP, auth.ActionLoginFail, acct, map[string]any{"reason": "banned"})
		return nil, errBanned
	}
	if m.TOTPEnabled {
		if strings.TrimSpace(in.TOTPCode) == "" {
			// 凭据正确但缺动态码：不计失败，提示前端弹出二次验证
			return nil, model.ErrNeedTOTP
		}
		if d := s.d.Auth.TOTPLocked(ctx, auth.KindMerchant, m.ID); d > 0 {
			s.audit(ctx, m.ID, in.IP, auth.ActionLoginFail, acct, map[string]any{"reason": "totp_locked"})
			return nil, auth.TOTPLockedErr(d)
		}
		if !s.d.Auth.TOTPVerifySealed(ctx, auth.KindMerchant, m.ID, m.TOTPSecret, in.TOTPCode) {
			err := s.loginFailed(ctx, m.ID, sub, in.IP, "bad_totp", model.ErrNeedTOTP.WithMsg("动态验证码错误"))
			if d := s.d.Auth.TOTPLocked(ctx, auth.KindMerchant, m.ID); d > 0 {
				return nil, auth.TOTPLockedErr(d)
			}
			return nil, err
		}
	}
	if err := s.d.Auth.Succeeded(ctx, sub, in.IP); err != nil {
		s.d.Logger.WarnContext(ctx, "account: 清除登录失败计数出错", "err", err)
	}
	token, sess, err := s.d.Auth.CreateSession(ctx, auth.Session{
		Kind: auth.KindMerchant, SubjectID: m.ID, Name: DisplayName(m), IP: in.IP, UA: in.UA,
	})
	if err != nil {
		return nil, err
	}
	now := s.d.Now()
	if err := store.MerchantTouchLogin(ctx, s.d.Pool, m.ID, now); err != nil {
		s.d.Logger.WarnContext(ctx, "account: 记录商户登录时间失败", "err", err)
	} else {
		m.LastLoginAt = &now
	}
	s.audit(ctx, m.ID, in.IP, auth.ActionLogin, acct, map[string]any{"method": method})
	return &LoginResult{Token: token, Session: sess, Merchant: m}, nil
}

// DisplayName 返回商户的展示名：邮箱 > 手机号 > 商户号。
func DisplayName(m *model.Merchant) string {
	if m.Email != nil && *m.Email != "" {
		return *m.Email
	}
	if m.Phone != nil && *m.Phone != "" {
		return *m.Phone
	}
	return midStr(m.ID)
}

// ---------------------------------------------------------------- 二次验证登录密码

// reauthAccount 是二次验证限速对象的旧式账号串（auth 的旧接口把它映射到 auth.ScopeReauth）。
func reauthAccount(merchantID int64) string { return "reauth:" + midStr(merchantID) }

func reauthSubject(merchantID int64) auth.Subject {
	return auth.ReauthSubject(auth.KindMerchant, merchantID)
}

var (
	errNoPassword  = model.NewBizError(CodeNoPassword, 422, "账号尚未设置登录密码，请先在「安全设置」中设置")
	errBadPassword = model.NewBizError(CodeBadPassword, 422, "登录密码不正确")
)

// Reauth 对敏感操作做二次验证：校验当前商户的登录密码。
//
// 失败计入二次验证限速（只按商户计数、与登录的计数完全分开：匿名的登录失败影响不到它）并写审计日志；
// 锁定期间返回 model.ErrLoginLocked（429）。密码错误返回 422（Code=CodeBadPassword），
// 不用 401，以免前端把它当作会话失效。账号未设置密码返回 422（Code=CodeNoPassword）。
func (s *Service) Reauth(ctx context.Context, merchantID int64, password, ip string) error {
	_, err := s.reauth(ctx, merchantID, password, ip)
	return err
}

func (s *Service) reauth(ctx context.Context, merchantID int64, password, ip string) (*model.Merchant, error) {
	if password == "" {
		return nil, model.BadRequest("请输入登录密码")
	}
	sub := reauthSubject(merchantID)
	if err := s.d.Auth.Check(ctx, sub, ip); err != nil {
		if be, ok := model.AsBizError(err); ok && be.Code == model.CodeLoginLocked {
			return nil, be.WithMsg("密码错误次数过多，请稍后再试")
		}
		return nil, err
	}
	m, err := s.getMerchant(ctx, merchantID)
	if err != nil {
		return nil, err
	}
	if m.PasswordHash == "" {
		return nil, errNoPassword
	}
	ok := false
	if len(password) <= 256 {
		if ok, _, err = auth.VerifyPasswordContext(ctx, m.PasswordHash, password, midStr(m.ID)); err != nil {
			return nil, err
		}
	}
	if !ok {
		res, ferr := s.d.Auth.Failed(ctx, sub, ip)
		if ferr != nil {
			s.d.Logger.ErrorContext(ctx, "account: 登记二次验证失败出错", "err", ferr)
		}
		s.audit(ctx, merchantID, ip, ActionReauthFail, midStr(merchantID), map[string]any{"fails": res.Fails})
		if res.LockedFor > 0 {
			return nil, model.ErrLoginLocked.WithMsg("密码错误次数过多，请稍后再试")
		}
		return nil, errBadPassword
	}
	if err := s.d.Auth.Succeeded(ctx, sub, ip); err != nil {
		s.d.Logger.WarnContext(ctx, "account: 清除二次验证失败计数出错", "err", err)
	}
	return m, nil
}

// getMerchant 读取商户；不存在时返回 404 业务错误。
func (s *Service) getMerchant(ctx context.Context, merchantID int64) (*model.Merchant, error) {
	m, err := store.MerchantGet(ctx, s.d.Pool, merchantID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, model.NotFound("商户不存在")
	}
	if err != nil {
		return nil, fmt.Errorf("account: 查询商户失败：%w", err)
	}
	return m, nil
}
