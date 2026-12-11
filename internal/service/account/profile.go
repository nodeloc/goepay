package account

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/secret"
	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
)

// ---------------------------------------------------------------- 资料

// ProfileInput 是资料修改入参；nil 字段不修改。
type ProfileInput struct {
	Phone    *string // 手机号：只能与当前值相同（忽略）或清空（需要登录密码）；换号走 ChangePhone（短信验证）
	QQ       *string
	SiteURL  *string
	Password string // 仅清空手机号时需要
	IP       string
}

// errPhoneViaSMS 表示资料接口不能把手机号改成另一个号码。
var errPhoneViaSMS = model.Rejected("修改手机号需要短信验证，请到「安全设置」中绑定或更换手机号")

// UpdateProfile 修改商户资料（QQ / 站点地址；手机号只允许清空）。邮箱走 ChangeEmail，手机号走 ChangePhone。
//
// 手机号是登录账号，也是站内转账查找收款方的依据：不经短信验证就能改成任意号码，可以抢占别人的号码
// （号码主人无法注册或绑定，别人按手机号转账会转给抢注者），因此这里不再允许改成别的号码。
func (s *Service) UpdateProfile(ctx context.Context, merchantID int64, in ProfileInput) (*model.Merchant, error) {
	m, err := s.getMerchant(ctx, merchantID)
	if err != nil {
		return nil, err
	}
	f := store.Fields{}
	changed := []string{}
	if in.Phone != nil {
		phone, err := NormalizePhone(*in.Phone)
		if err != nil {
			return nil, err
		}
		cur := ""
		if m.Phone != nil {
			cur = *m.Phone
		}
		if phone != cur {
			if phone != "" {
				return nil, errPhoneViaSMS
			}
			if m.Email == nil || *m.Email == "" {
				return nil, model.Rejected("账号没有绑定邮箱，不能清空手机号")
			}
			if _, err := s.reauth(ctx, merchantID, in.Password, in.IP); err != nil {
				return nil, err
			}
			if phone == "" {
				f["phone"] = nil
			} else {
				f["phone"] = phone
			}
			changed = append(changed, "phone")
		}
	}
	if in.QQ != nil {
		qq := strings.TrimSpace(*in.QQ)
		if qq != "" && !qqRe.MatchString(qq) {
			return nil, model.BadRequest("QQ 号格式不正确")
		}
		if qq != m.QQ {
			f["qq"] = qq
			changed = append(changed, "qq")
		}
	}
	if in.SiteURL != nil {
		u := strings.TrimSpace(*in.SiteURL)
		if u != "" && (len(u) > maxSiteURLLen || !httpx.IsHTTPURL(u)) {
			return nil, model.BadRequest("站点地址必须是 http(s):// 开头的完整地址，且不超过 %d 个字符", maxSiteURLLen)
		}
		if u != m.SiteURL {
			f["site_url"] = u
			changed = append(changed, "site_url")
		}
	}
	if len(f) == 0 {
		return m, nil
	}
	if _, err := store.MerchantUpdate(ctx, s.d.Pool, merchantID, f); err != nil {
		if db.IsUniqueViolation(err) {
			return nil, model.Conflict("该手机号已被其它账号使用")
		}
		return nil, fmt.Errorf("account: 保存资料失败：%w", err)
	}
	s.audit(ctx, merchantID, in.IP, ActionProfileUpdate, midStr(merchantID), map[string]any{"fields": changed})
	return s.getMerchant(ctx, merchantID)
}

// ChangeEmailInput 是更换邮箱入参。
type ChangeEmailInput struct {
	Email     string // 新邮箱
	EmailCode string // 发往新邮箱的验证码（scene=bind）
	Password  string // 登录密码（二次验证）
	IP        string
	KeepToken string // 当前会话令牌：其它会话会被下线
}

// ChangeEmail 绑定 / 更换登录邮箱：二次验证密码 + 新邮箱验证码。成功后其它会话下线。
func (s *Service) ChangeEmail(ctx context.Context, merchantID int64, in ChangeEmailInput) error {
	email, err := NormalizeEmail(in.Email)
	if err != nil {
		return err
	}
	m, err := s.reauth(ctx, merchantID, in.Password, in.IP)
	if err != nil {
		return err
	}
	// 当前邮箱尚未验证过归属时，允许「换成」它自己：效果是补做验证
	if m.Email != nil && equalFoldASCII(*m.Email, email) && !m.EmailUnverified {
		return model.BadRequest("新邮箱不能与当前邮箱相同")
	}
	if err := s.verifyCode(ctx, SceneBind, email, strings.TrimSpace(in.EmailCode)); err != nil {
		return err
	}
	// 新邮箱的验证码已通过：邮箱归属已验证
	if _, err := store.MerchantUpdate(ctx, s.d.Pool, merchantID, store.Fields{"email": email, "email_unverified": false}); err != nil {
		if db.IsUniqueViolation(err) {
			// 调用方已证明自己控制该邮箱，此时提示占用不构成枚举
			return model.Conflict("该邮箱已被其它账号使用")
		}
		return fmt.Errorf("account: 保存邮箱失败：%w", err)
	}
	s.revokeOthers(ctx, merchantID, in.KeepToken)
	s.audit(ctx, merchantID, in.IP, ActionEmailChange, midStr(merchantID), map[string]any{"email": maskEmail(email)})
	return nil
}

// ---------------------------------------------------------------- 密码

// ChangePasswordInput 是修改密码入参。
type ChangePasswordInput struct {
	OldPassword string // 已设置密码的账号必填
	EmailCode   string // 尚未设置密码的账号：发往账号绑定邮箱的验证码（scene=reset）
	SMSCode     string // 尚未设置密码的账号：发往账号已验证手机号的短信验证码（scene=reset），与 EmailCode 二选一
	NewPassword string
	IP          string
	KeepToken   string // 当前会话令牌：其它会话会被下线
}

// ChangePassword 修改登录密码并吊销其它会话。原密码错误计入二次验证限速。
//
// 账号尚未设置密码时（只用密钥登录的导入商户、第三方登录注册的账号）是「首次设置」：必须证明自己控制着账号
// 绑定的邮箱或已验证的手机号（见 verifyOwnerCode）。商户密钥不能作为凭据——会话本身就可能是用密钥登录得到的，
// 再用同一个密钥设置密码等于没有验证：泄露的 API 密钥会被升级成对账号的完全控制（登录密码是查看 / 重置密钥、
// 改结算账号、提现等敏感操作的二次验证凭据）。
func (s *Service) ChangePassword(ctx context.Context, merchantID int64, in ChangePasswordInput) error {
	if err := auth.ValidatePassword(in.NewPassword); err != nil {
		return err
	}
	m, err := s.getMerchant(ctx, merchantID)
	if err != nil {
		return err
	}
	first := m.PasswordHash == ""
	by := "password"
	if first {
		if by, err = s.verifyOwnerCode(ctx, m, in.EmailCode, in.SMSCode); err != nil {
			return err
		}
	} else {
		if _, err := s.reauth(ctx, merchantID, in.OldPassword, in.IP); err != nil {
			if be, ok := model.AsBizError(err); ok && be.Code == CodeBadPassword {
				return be.WithMsg("原密码不正确")
			}
			return err
		}
		if in.OldPassword == in.NewPassword {
			return model.BadRequest("新密码不能与原密码相同")
		}
	}
	hash, err := auth.HashPassword(in.NewPassword)
	if err != nil {
		return err
	}
	if _, err := store.MerchantUpdate(ctx, s.d.Pool, merchantID, store.Fields{"password_hash": hash}); err != nil {
		return fmt.Errorf("account: 保存新密码失败：%w", err)
	}
	if _, err := s.d.Auth.RevokeOthers(ctx, auth.KindMerchant, merchantID, in.KeepToken); err != nil {
		return fmt.Errorf("account: 密码已修改，但下线其它会话失败：%w", err)
	}
	s.audit(ctx, merchantID, in.IP, ActionPasswordChange, midStr(merchantID), map[string]any{"first": first, "by": by})
	return nil
}

// 首次设置登录密码时的提示。
var (
	errFirstPasswordNeedCode = model.BadRequest("账号尚未设置登录密码：请先获取发往绑定邮箱或手机号的验证码，再设置密码（商户密钥不能作为凭据）")
	errFirstPasswordNoOwner  = model.Rejected("账号没有绑定邮箱或已验证的手机号，无法自助设置登录密码，请联系平台重置登录密码")
)

// verifyOwnerCode 是「首次设置登录密码」的身份证明：发往账号绑定邮箱的验证码，或发往账号已验证手机号的短信验证码
// （都用找回密码的场景 scene=reset，经 /auth/send-code 获取），返回用的是哪一种（email / sms）。
//
// 这与未登录的「找回密码」要求的是同一个凭据，所以不会比找回密码更弱；区别只是当前会话得以保留。
// 验证码的错误次数上限、一次性核销都在 verifyCodeAs 里。既没有邮箱也没有已验证手机号的账号（平台手工创建、
// 只发了商户号与密钥）不能自助设置，由平台在管理后台重置登录密码。
func (s *Service) verifyOwnerCode(ctx context.Context, m *model.Merchant, emailCode, smsCode string) (string, error) {
	emailCode, smsCode = strings.TrimSpace(emailCode), strings.TrimSpace(smsCode)
	hasEmail := m.Email != nil && *m.Email != ""
	hasPhone := s.PhoneVerified(ctx, m)
	switch {
	case !hasEmail && !hasPhone:
		return "", errFirstPasswordNoOwner
	case emailCode != "" && smsCode != "":
		return "", model.BadRequest("邮箱验证码与短信验证码请只填写一项")
	case emailCode != "":
		if !hasEmail {
			return "", model.BadRequest("账号没有绑定邮箱，请改用短信验证码")
		}
		email, err := NormalizeEmail(*m.Email)
		if err != nil {
			return "", errFirstPasswordNoOwner
		}
		return "email", s.verifyCode(ctx, SceneReset, email, emailCode)
	case smsCode != "":
		if !hasPhone {
			return "", model.BadRequest("账号没有已验证的手机号，请改用邮箱验证码")
		}
		return "sms", s.verifySMSCode(ctx, SceneReset, *m.Phone, smsCode)
	}
	return "", errFirstPasswordNeedCode
}

// revokeOthers 下线其它会话；失败只记日志（主操作已完成）。
func (s *Service) revokeOthers(ctx context.Context, merchantID int64, keepToken string) {
	if _, err := s.d.Auth.RevokeOthers(ctx, auth.KindMerchant, merchantID, keepToken); err != nil {
		s.d.Logger.ErrorContext(ctx, "account: 下线其它会话失败", "merchant_id", merchantID, "err", err)
	}
}

// ---------------------------------------------------------------- TOTP

const (
	totpPendingTTL  = 10 * time.Minute
	totpMaxAttempts = 5
)

func totpPendingKey(merchantID int64) string { return "mtotp:pending:" + midStr(merchantID) }
func totpTryKey(merchantID int64) string     { return "mtotp:try:" + midStr(merchantID) }

// TOTPSetupResult 是开始绑定二次验证的结果：把 Secret 或 URL（二维码）录入验证器 App 后，再调 TOTPEnable 确认。
type TOTPSetupResult struct {
	Secret string // base32 密钥，仅此一次返回
	URL    string // otpauth:// 地址
}

// TOTPSetup 开始绑定二次验证：二次验证密码后生成密钥。密钥先以密文暂存 Redis（10 分钟），确认动态码后才落库生效。
func (s *Service) TOTPSetup(ctx context.Context, merchantID int64, password, ip string) (*TOTPSetupResult, error) {
	m, err := s.reauth(ctx, merchantID, password, ip)
	if err != nil {
		return nil, err
	}
	if m.TOTPEnabled {
		return nil, model.Conflict("已开启二次验证，如需更换请先关闭")
	}
	issuer := s.d.Conf.GetString(ctx, sysconf.KeySiteName)
	if issuer == "" {
		issuer = "GoePay"
	}
	sec, url, err := auth.TOTPGenerate(issuer, DisplayName(m))
	if err != nil {
		return nil, err
	}
	sealed, err := s.d.Secret.Seal(sec)
	if err != nil {
		return nil, err
	}
	if err := s.d.Cache.Set(ctx, totpPendingKey(merchantID), sealed, totpPendingTTL); err != nil {
		return nil, fmt.Errorf("account: 暂存二次验证密钥失败：%w", err)
	}
	_ = s.d.Cache.Del(ctx, totpTryKey(merchantID))
	return &TOTPSetupResult{Secret: sec, URL: url}, nil
}

// TOTPEnable 用验证器 App 上的动态码确认绑定，成功后二次验证生效、其它会话下线。
func (s *Service) TOTPEnable(ctx context.Context, merchantID int64, code, ip, keepToken string) error {
	sealed, ok, err := s.d.Cache.Get(ctx, totpPendingKey(merchantID))
	if err != nil {
		return fmt.Errorf("account: 读取二次验证密钥失败：%w", err)
	}
	if !ok {
		return model.Rejected("绑定已超时，请重新开始")
	}
	n, err := s.d.Cache.Incr(ctx, totpTryKey(merchantID), 1, totpPendingTTL)
	if err != nil {
		return err
	}
	if n > totpMaxAttempts {
		_ = s.d.Cache.Del(ctx, totpPendingKey(merchantID), totpTryKey(merchantID))
		return model.Rejected("动态验证码错误次数过多，请重新开始绑定")
	}
	plain, err := s.d.Secret.Open(sealed)
	if err != nil {
		return fmt.Errorf("account: 二次验证密钥解密失败：%w", err)
	}
	if !s.d.Auth.TOTPVerify(ctx, auth.KindMerchant, merchantID, plain, code) {
		return model.Rejected("动态验证码错误")
	}
	hit, err := store.MerchantUpdate(ctx, s.d.Pool, merchantID, store.Fields{"totp_secret": sealed, "totp_enabled": true})
	if err != nil {
		return fmt.Errorf("account: 保存二次验证设置失败：%w", err)
	}
	if !hit {
		return model.NotFound("商户不存在")
	}
	_ = s.d.Cache.Del(ctx, totpPendingKey(merchantID), totpTryKey(merchantID))
	s.revokeOthers(ctx, merchantID, keepToken)
	s.audit(ctx, merchantID, ip, ActionTOTPEnable, midStr(merchantID), nil)
	return nil
}

// TOTPDisable 关闭二次验证：需要登录密码与当前动态码。成功后其它会话下线。
// 验证器丢失时无法自助关闭，需由平台管理员重置。
func (s *Service) TOTPDisable(ctx context.Context, merchantID int64, password, code, ip, keepToken string) error {
	m, err := s.reauth(ctx, merchantID, password, ip)
	if err != nil {
		return err
	}
	if !m.TOTPEnabled {
		return model.Rejected("尚未开启二次验证")
	}
	if !s.d.Auth.TOTPVerifySealed(ctx, auth.KindMerchant, merchantID, m.TOTPSecret, code) {
		res, _ := s.d.Auth.LoginFailed(ctx, auth.KindMerchant, reauthAccount(merchantID), ip)
		s.audit(ctx, merchantID, ip, ActionReauthFail, midStr(merchantID), map[string]any{"fails": res.Fails, "by": "totp"})
		if res.LockedFor > 0 {
			return model.ErrLoginLocked.WithMsg("验证失败次数过多，请稍后再试")
		}
		return model.Rejected("动态验证码错误")
	}
	if _, err := store.MerchantUpdate(ctx, s.d.Pool, merchantID, store.Fields{"totp_secret": nil, "totp_enabled": false}); err != nil {
		return fmt.Errorf("account: 保存二次验证设置失败：%w", err)
	}
	s.revokeOthers(ctx, merchantID, keepToken)
	s.audit(ctx, merchantID, ip, ActionTOTPDisable, midStr(merchantID), nil)
	return nil
}

// ---------------------------------------------------------------- 结算账号

// SettleAccountInput 是结算账号设置入参。
type SettleAccountInput struct {
	SettleType int16  // model.SettleAlipay / SettleWxpay / SettleQQ / SettleBank
	Account    string // 收款账号
	Name       string // 收款人姓名
	Password   string // 登录密码（二次验证）
	IP         string
}

var (
	bankCardRe = regexp.MustCompile(`^[0-9]{8,30}$`)
	wxIDRe     = regexp.MustCompile(`^[A-Za-z0-9_-]{5,64}$`)
)

// AllowedSettleTypes 返回系统允许的结算收款方式（按系统设置 settle_types，剔除非法值）。
func (s *Service) AllowedSettleTypes(ctx context.Context) []int16 {
	out := []int16{}
	for _, v := range s.d.Conf.GetList(ctx, sysconf.KeySettleTypes) {
		n, err := strconv.ParseInt(v, 10, 16)
		if err != nil || !model.ValidSettleType(int16(n)) || slices.Contains(out, int16(n)) {
			continue
		}
		out = append(out, int16(n))
	}
	return out
}

// SetSettleAccount 设置结算账号（二次验证密码，写审计）。
func (s *Service) SetSettleAccount(ctx context.Context, merchantID int64, in SettleAccountInput) (*model.Merchant, error) {
	account, name := strings.TrimSpace(in.Account), strings.TrimSpace(in.Name)
	if !model.ValidSettleType(in.SettleType) || !slices.Contains(s.AllowedSettleTypes(ctx), in.SettleType) {
		return nil, model.BadRequest("不支持该结算方式")
	}
	if account == "" {
		return nil, model.BadRequest("请输入收款账号")
	}
	if name == "" {
		return nil, model.BadRequest("请输入收款人姓名")
	}
	if utf8.RuneCountInString(name) > 32 || !printable(name) {
		return nil, model.BadRequest("收款人姓名格式不正确")
	}
	if len(account) > 64 || !printable(account) {
		return nil, model.BadRequest("收款账号格式不正确")
	}
	switch in.SettleType {
	case model.SettleAlipay:
		if !emailRe.MatchString(account) && !phoneRe.MatchString(account) {
			return nil, model.BadRequest("支付宝账号应为手机号或邮箱")
		}
	case model.SettleWxpay:
		if !wxIDRe.MatchString(account) {
			return nil, model.BadRequest("微信账号格式不正确（微信号或 OpenID）")
		}
	case model.SettleQQ:
		if !qqRe.MatchString(account) {
			return nil, model.BadRequest("QQ 号格式不正确")
		}
	case model.SettleBank:
		if !bankCardRe.MatchString(account) {
			return nil, model.BadRequest("银行卡号应为 8~30 位数字")
		}
	}
	if _, err := s.reauth(ctx, merchantID, in.Password, in.IP); err != nil {
		return nil, err
	}
	if _, err := store.MerchantUpdate(ctx, s.d.Pool, merchantID, store.Fields{
		"settle_type": in.SettleType, "settle_account": account, "settle_name": name,
	}); err != nil {
		return nil, fmt.Errorf("account: 保存结算账号失败：%w", err)
	}
	s.audit(ctx, merchantID, in.IP, ActionSettleAccount, midStr(merchantID),
		map[string]any{"settle_type": in.SettleType, "account": secret.Mask(account, 3)})
	return s.getMerchant(ctx, merchantID)
}

// maskEmail 把邮箱掩码成 ab****@example.com 的形式（审计日志用）。
func maskEmail(email string) string {
	i := strings.LastIndexByte(email, '@')
	if i <= 0 {
		return "****"
	}
	local := email[:i]
	if len(local) > 2 {
		local = local[:2]
	}
	return local + "****" + email[i:]
}
