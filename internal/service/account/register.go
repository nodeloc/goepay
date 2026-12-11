package account

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
)

const keyAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"

// APIKeyLen 是商户 MD5 签名密钥的长度（与易支付协议一致）。
const APIKeyLen = 32

// GenerateAPIKey 用 crypto/rand 生成 32 位字母数字密钥（拒绝采样，无取模偏差）。
func GenerateAPIKey() (string, error) {
	const n = len(keyAlphabet)           // 62
	const limit = byte(256 - (256 % 62)) // 248：≥ limit 的字节丢弃
	out := make([]byte, 0, APIKeyLen)
	buf := make([]byte, APIKeyLen*2)
	for len(out) < APIKeyLen {
		if _, err := rand.Read(buf); err != nil {
			return "", err
		}
		for _, b := range buf {
			if b >= limit {
				continue
			}
			out = append(out, keyAlphabet[int(b)%n])
			if len(out) == APIKeyLen {
				break
			}
		}
	}
	return string(out), nil
}

// RegisterConfig 是注册 / 登录页需要的公开配置。
type RegisterConfig struct {
	SiteName       string `json:"site_name"`
	RegOpen        bool   `json:"reg_open"`
	InviteRequired bool   `json:"reg_invite_required"`
	EmailVerify    bool   `json:"reg_email_verify"`
	NeedReview     bool   `json:"reg_need_review"`
	KeyLoginOpen   bool   `json:"key_login_open"`
	MailReady      bool   `json:"mail_ready"` // 是否能发出邮件（找回密码依赖它）

	RegMode          string `json:"reg_mode"`           // 注册方式：email / phone / both
	SMSReady         bool   `json:"sms_ready"`          // 是否可以使用短信验证码（手机号注册、短信找回密码、绑定手机号）
	SMSLoginOpen     bool   `json:"sms_login_open"`     // 是否开放短信验证码登录
	OAuthWechat      bool   `json:"oauth_wechat"`       // 是否开放微信快捷登录
	OAuthAlipay      bool   `json:"oauth_alipay"`       // 是否开放支付宝快捷登录
	OAuthUnboundMode string `json:"oauth_unbound_mode"` // 第三方账号未绑定时：bind 引导绑定已有账号 / register 允许直接注册
}

// PublicConfig 返回登录 / 注册页用到的开关。
func (s *Service) PublicConfig(ctx context.Context) RegisterConfig {
	c := s.d.Conf
	smsReady := s.SMSReady(ctx)
	unbound := sysconf.OAuthUnboundBind
	if c.GetString(ctx, sysconf.KeyOAuthUnboundMode) == sysconf.OAuthUnboundRegister && c.GetBool(ctx, sysconf.KeyRegOpen) {
		unbound = sysconf.OAuthUnboundRegister
	}
	return RegisterConfig{
		SiteName:       c.GetString(ctx, sysconf.KeySiteName),
		RegOpen:        c.GetBool(ctx, sysconf.KeyRegOpen),
		InviteRequired: c.GetBool(ctx, sysconf.KeyRegInviteRequired),
		EmailVerify:    c.GetBool(ctx, sysconf.KeyRegEmailVerify),
		NeedReview:     c.GetBool(ctx, sysconf.KeyRegNeedReview),
		KeyLoginOpen:   c.GetBool(ctx, sysconf.KeyKeyLoginOpen),
		MailReady:      s.MailReady(ctx),

		RegMode:          s.regMode(ctx),
		SMSReady:         smsReady,
		SMSLoginOpen:     smsReady && c.GetBool(ctx, sysconf.KeySMSLoginOpen),
		OAuthWechat:      c.GetBool(ctx, sysconf.KeyOAuthWechatOpen) && c.GetInt(ctx, sysconf.KeyOAuthWechatAccountID) > 0,
		OAuthAlipay:      c.GetBool(ctx, sysconf.KeyOAuthAlipayOpen) && c.GetString(ctx, sysconf.KeyOAuthAlipayAppID) != "",
		OAuthUnboundMode: unbound,
	}
}

// RegisterInput 是注册入参。
type RegisterInput struct {
	Email      string
	EmailCode  string // 系统开启「注册需要邮箱验证码」时必填
	Password   string
	InviteCode string // 系统开启「注册需要邀请码」时必填；未要求时可空，填了就必须有效
	IP         string

	Phone   string // 手机号注册（与 Email 二选一）：必须带短信验证码
	SMSCode string // 发往 Phone 的短信验证码（scene=register）

	Ref string // 扩展：邀请链接里的推广码（可空，无效的忽略），只交给注册钩子建立邀请关系

	// Identity 非空表示「第三方账号注册」：调用方（oauthlogin）已经确认该第三方身份属于当前用户，
	// 此时不要求邮箱 / 手机号与验证码，新商户在同一事务内绑定该身份。只能由服务端代码设置，不得来自请求参数。
	Identity *model.MerchantIdentity
}

// Register 注册商户。
//
// 规则：系统未开放注册 → 拒绝；需要邀请码时在创建商户的同一事务内原子核销（并发只有一个成功）；
// 需要邮箱验证码时先校验并核销验证码；需要审核时新商户状态为「待审核」。API 密钥随机生成并密文落库。
// 「邮箱已注册」只会在通过邮箱验证码校验之后才提示（未开启邮箱验证时无法避免，靠接口限速兜底）。
func (s *Service) Register(ctx context.Context, in RegisterInput) (*model.Merchant, error) {
	conf := s.d.Conf
	if !conf.GetBool(ctx, sysconf.KeyRegOpen) {
		return nil, model.Rejected("暂未开放商户注册")
	}
	// 注册凭据三选一：第三方身份 / 手机号 + 短信验证码 / 邮箱（+ 邮箱验证码）
	var email, phone string
	var err error
	switch mode := s.regMode(ctx); {
	case in.Identity != nil:
		if in.Identity.Provider == "" || in.Identity.OpenID == "" || in.Identity.Provider == model.IdentityPhone {
			return nil, model.BadRequest("第三方身份无效")
		}
	case strings.TrimSpace(in.Phone) != "":
		if strings.TrimSpace(in.Email) != "" {
			return nil, model.BadRequest("邮箱与手机号请只填写一项")
		}
		if mode == sysconf.RegModeEmail {
			return nil, model.Rejected("当前仅支持邮箱注册")
		}
		if phone, err = NormalizeMobile(in.Phone); err != nil {
			return nil, err
		}
	default:
		if mode == sysconf.RegModePhone {
			return nil, model.Rejected("当前仅支持手机号注册")
		}
		if email, err = NormalizeEmail(in.Email); err != nil {
			return nil, err
		}
	}
	if err := auth.ValidatePassword(in.Password); err != nil {
		return nil, err
	}
	invite := strings.TrimSpace(in.InviteCode)
	if len(invite) > 64 {
		return nil, model.BadRequest("邀请码无效")
	}
	inviteRequired := conf.GetBool(ctx, sysconf.KeyRegInviteRequired)
	if inviteRequired && invite == "" {
		return nil, model.BadRequest("请输入邀请码")
	}
	if invite != "" {
		// 先做一次只读检查，避免因为邀请码填错而白白消耗邮箱验证码；真正的核销在事务里
		ic, err := store.InviteGetByCode(ctx, s.d.Pool, invite)
		if errors.Is(err, store.ErrNotFound) || (err == nil && ic.Status != model.InviteUnused) {
			return nil, model.Rejected("邀请码无效或已被使用")
		}
		if err != nil {
			return nil, err
		}
	}
	switch {
	case phone != "":
		// 手机号注册始终要求短信验证码：它同时证明了号码归属
		if err := s.verifySMSCode(ctx, SceneRegister, phone, in.SMSCode); err != nil {
			return nil, err
		}
	case email != "" && conf.GetBool(ctx, sysconf.KeyRegEmailVerify):
		if err := s.verifyCode(ctx, SceneRegister, email, strings.TrimSpace(in.EmailCode)); err != nil {
			return nil, err
		}
	}

	hash, err := auth.HashPassword(in.Password)
	if err != nil {
		return nil, err
	}
	key, err := GenerateAPIKey()
	if err != nil {
		return nil, err
	}
	sealed, err := s.d.Secret.Seal(key)
	if err != nil {
		return nil, err
	}
	status := int16(model.MerchantNormal)
	if conf.GetBool(ctx, sysconf.KeyRegNeedReview) {
		status = model.MerchantPending
	}
	groupID := conf.GetInt(ctx, sysconf.KeyRegDefaultGroup)
	if groupID != 0 {
		if _, err := store.GroupGet(ctx, s.d.Pool, groupID); err != nil {
			if !errors.Is(err, store.ErrNotFound) {
				return nil, err
			}
			s.d.Logger.WarnContext(ctx, "account: 默认用户组不存在，新商户归入默认组", "group_id", groupID)
			groupID = 0
		}
	}

	m := &model.Merchant{
		GroupID:       groupID,
		APIKey:        sealed,
		KeyType:       model.KeyTypeAny,
		PasswordHash:  hash,
		Status:        status,
		PayStatus:     model.StatusOn,
		SettleStatus:  model.StatusOn,
		SettleType:    model.SettleAlipay,
		RefundEnabled: true,
	}
	method := "email"
	switch {
	case email != "":
		m.Email = &email
	case phone != "":
		m.Phone, method = &phone, "phone"
	default:
		method = in.Identity.Provider
	}
	err = db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
		if err := store.MerchantInsert(ctx, tx, m); err != nil {
			return err
		}
		if phone != "" {
			if err := store.IdentitySetPhone(ctx, tx, m.ID, phone); err != nil {
				return err
			}
		}
		if in.Identity != nil {
			id := *in.Identity
			id.MerchantID = m.ID
			if err := store.IdentityInsert(ctx, tx, &id); err != nil {
				return err
			}
		}
		if invite != "" {
			hit, err := store.InviteUse(ctx, tx, invite, m.ID, s.d.Now())
			if err != nil {
				return err
			}
			if !hit {
				return model.Rejected("邀请码无效或已被使用")
			}
		}
		return nil
	})
	if err != nil {
		if db.IsUniqueViolation(err) {
			switch {
			case in.Identity != nil:
				return nil, model.Conflict("该第三方账号已绑定其它商户，请直接登录")
			case phone != "":
				return nil, model.Conflict("该手机号已注册，请直接登录或找回密码")
			}
			return nil, model.Conflict("该邮箱已注册，请直接登录或找回密码")
		}
		if _, ok := model.AsBizError(err); ok {
			return nil, err
		}
		return nil, fmt.Errorf("account: 创建商户失败：%w", err)
	}

	s.audit(ctx, m.ID, in.IP, ActionRegister, midStr(m.ID), map[string]any{"invite": invite != "", "status": status, "method": method})
	s.runRegistered(ctx, m, in)
	if email != "" {
		if msg, err := s.welcomeMail(ctx, m.ID, status == model.MerchantPending); err == nil {
			msg.To = email
			s.sendAsync(ctx, msg)
		}
	}
	return m, nil
}

// ResetPasswordInput 是找回密码入参。
type ResetPasswordInput struct {
	Email     string
	EmailCode string
	Password  string // 新密码
	IP        string

	Phone   string // 用手机号找回（与 Email 二选一）：只对已通过短信验证的手机号生效
	SMSCode string // 发往 Phone 的短信验证码（scene=reset）
}

// ResetPassword 通过邮箱验证码重置登录密码，成功后吊销该商户的全部会话并清除登录锁定。
// 邮箱未注册与验证码错误返回同一错误，不泄露账号是否存在。二次验证（TOTP）设置不受影响。
//
// 填写 Phone 时改用短信验证码找回：只对已通过短信验证的手机号生效，其余情况同样表现为「验证码错误」。
func (s *Service) ResetPassword(ctx context.Context, in ResetPasswordInput) error {
	var m *model.Merchant
	var email string
	if strings.TrimSpace(in.Phone) != "" {
		if strings.TrimSpace(in.Email) != "" {
			return model.BadRequest("邮箱与手机号请只填写一项")
		}
		phone, err := NormalizeMobile(in.Phone)
		if err != nil {
			return err
		}
		if err := auth.ValidatePassword(in.Password); err != nil {
			return err
		}
		if err := s.verifySMSCode(ctx, SceneReset, phone, in.SMSCode); err != nil {
			return err
		}
		id, err := store.IdentityPhoneMerchant(ctx, s.d.Pool, phone)
		if errors.Is(err, store.ErrNotFound) {
			return errBadSMSCode
		}
		if err != nil {
			return err
		}
		if m, err = s.getMerchant(ctx, id); err != nil {
			return errBadSMSCode
		}
		if m.Email != nil {
			email = *m.Email
		}
	} else {
		var err error
		if email, err = NormalizeEmail(in.Email); err != nil {
			return err
		}
		if err := auth.ValidatePassword(in.Password); err != nil {
			return err
		}
		if err := s.verifyCode(ctx, SceneReset, email, strings.TrimSpace(in.EmailCode)); err != nil {
			return err
		}
		m, err = store.MerchantGetByEmail(ctx, s.d.Pool, email)
		if errors.Is(err, store.ErrNotFound) {
			return errBadCode
		}
		if err != nil {
			return err
		}
	}
	hash, err := auth.HashPassword(in.Password)
	if err != nil {
		return err
	}
	if _, err := store.MerchantUpdate(ctx, s.d.Pool, m.ID, store.Fields{"password_hash": hash}); err != nil {
		return fmt.Errorf("account: 保存新密码失败：%w", err)
	}
	if _, err := s.d.Auth.RevokeAll(ctx, auth.KindMerchant, m.ID); err != nil {
		return fmt.Errorf("account: 密码已重置，但吊销旧会话失败：%w", err)
	}
	// 解除因多次输错密码造成的登录锁定与二次验证锁定
	if email != "" {
		_ = s.d.Auth.Unlock(ctx, auth.KindMerchant, email)
	}
	if m.Phone != nil && *m.Phone != "" {
		_ = s.d.Auth.Unlock(ctx, auth.KindMerchant, *m.Phone)
	}
	_ = s.d.Auth.Unlock(ctx, auth.KindMerchant, reauthAccount(m.ID))
	s.audit(ctx, m.ID, in.IP, ActionPasswordReset, midStr(m.ID), nil)
	if email != "" {
		if msg, err := s.passwordResetMail(ctx, m.ID); err == nil {
			msg.To = email
			s.sendAsync(ctx, msg)
		}
	}
	return nil
}
