package account

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/safego"
	"github.com/nodeloc/goepay/internal/service/smssend"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/sms"
	"github.com/nodeloc/goepay/internal/store"
)

// 手机号与短信验证码。
//
// 约定：
//   - 只支持中国大陆 11 位手机号（sms.ValidPhone）；
//   - 「已验证的手机号」= merchants.phone 与一条 provider=phone 的身份记录一致。只有通过短信验证码
//     （手机号注册、绑定 / 更换手机号）才会写入这条记录；管理员在后台填写的、导入的旧手机号都算未验证（资料接口已不能修改手机号）；
//   - 短信登录、短信找回密码只对已验证的手机号生效，未验证或未注册的号码表现与「验证码错误」一致，不泄露账号是否存在；
//   - 短信验证码与邮箱验证码共用同一套机制：5 分钟有效、一次性、最多校验 5 次、同场景 60 秒冷却、
//     每小时上限、只能由申请它的浏览器使用、累计输错后的来源暂停与加强防护（见 codes.go）；另外再受 smssend 的
//     「手机号 / 来源 / 全站」日上限约束，防短信轰炸。短信验证码固定 6 位（服务商的验证码模板普遍限制 4~6 位）。

// SMSSender 是 account 发送短信验证码所依赖的能力（由 smssend.Service 实现，测试用 MemorySMS）。
type SMSSender interface {
	// Available 判断当前能否受理验证码短信；不能时返回可展示的业务错误。
	Available(ctx context.Context) error
	// Reserve 登记一次发送意图并检查日上限（手机号 / IP / 全站）。
	Reserve(ctx context.Context, phone, ip string) error
	// SendCode 真正发出验证码短信。
	SendCode(ctx context.Context, in smssend.CodeInput) error
}

// SetSMS 注入短信发送能力；未注入时所有短信相关功能返回「未配置」。
func (s *Service) SetSMS(sender SMSSender) {
	s.mu.Lock()
	s.sms = sender
	s.mu.Unlock()
}

func (s *Service) smsSender() SMSSender {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.sms
}

// SMSReady 判断当前是否可以使用短信验证码（已配置短信服务；非生产环境未配置时验证码写日志，同样算可用）。
func (s *Service) SMSReady(ctx context.Context) bool {
	sender := s.smsSender()
	return sender != nil && sender.Available(ctx) == nil
}

// ActionPhoneChange 是绑定 / 更换手机号的审计动作名。
const ActionPhoneChange = "merchant.phone.change"

var (
	errBadSMSCode       = model.NewBizError(CodeBadCode, 422, "短信验证码错误或已过期")
	errSMSNotConfigured = model.NewBizError(503, 503, "短信服务尚未配置，暂时无法发送短信，请联系平台管理员")
)

// regMode 返回注册方式（email / phone / both），非法值按 email 处理。
func (s *Service) regMode(ctx context.Context) string {
	switch v := s.d.Conf.GetString(ctx, sysconf.KeyRegMode); v {
	case sysconf.RegModePhone, sysconf.RegModeBoth:
		return v
	}
	return sysconf.RegModeEmail
}

// NormalizeMobile 校验短信可达的手机号（中国大陆 11 位）。
func NormalizeMobile(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", model.BadRequest("请输入手机号")
	}
	if !sms.ValidPhone(p) {
		return "", model.BadRequest("手机号格式不正确（仅支持中国大陆 11 位手机号）")
	}
	return p, nil
}

// phoneTarget 返回手机号在验证码机制里的标识：带密钥散列，Redis 里不出现手机号明文。
func (s *Service) phoneTarget(phone string) string {
	return "tel:" + s.d.Secret.MAC("phonecode", phone)
}

// verifySMSCode 校验并核销短信验证码。失败次数同样跨验证码累计（见 verifyCodeAs）；
// 找回密码场景累计输错过多时，给该手机号对应账号的邮箱发一封提醒。
func (s *Service) verifySMSCode(ctx context.Context, scene, phone, code string) error {
	var onAlert func()
	if scene == SceneReset {
		onAlert = func() { s.notifyResetBlocked(ctx, "", phone) }
	}
	return s.verifyCodeAs(ctx, scene, s.phoneTarget(phone), strings.TrimSpace(code), errBadSMSCode, onAlert)
}

// PhoneVerified 判断商户当前的手机号是否已通过短信验证。
func (s *Service) PhoneVerified(ctx context.Context, m *model.Merchant) bool {
	if m == nil || m.Phone == nil || *m.Phone == "" {
		return false
	}
	ok, err := store.IdentityPhoneVerified(ctx, s.d.Pool, m.ID, *m.Phone)
	if err != nil {
		s.d.Logger.WarnContext(ctx, "account: 查询手机号验证状态失败", "merchant_id", m.ID, "err", err)
		return false
	}
	return ok
}

// sendPhoneCode 发送短信验证码（SendCode 在填写了手机号时转到这里）。
//
//   - 场景：register（手机号注册）、login（短信登录）、reset（找回密码）、bind（已登录商户绑定 / 更换 / 验证手机号）；
//   - 频控：同一手机号同一场景 60 秒一次、同一手机号每小时 5 次、同一 IP 每小时 20 次（与邮箱验证码合计），
//     再加 smssend 的日上限（手机号 / IP / 全站）；
//   - 防枚举：login / reset 场景下号码没有对应的已验证账号时同样返回成功、同样消耗配额、同样登记一个没人知道的验证码，但不发短信；
//     这两个场景的真实发送放到后台，响应耗时不泄露账号是否存在。
func (s *Service) sendPhoneCode(ctx context.Context, in SendCodeInput) (int, error) {
	switch in.Scene {
	case SceneRegister, SceneLogin, SceneReset, SceneBind:
	default:
		return 0, model.BadRequest("验证码场景无效")
	}
	phone, err := NormalizeMobile(in.Phone)
	if err != nil {
		return 0, err
	}
	conf := s.d.Conf
	switch in.Scene {
	case SceneRegister:
		if !conf.GetBool(ctx, sysconf.KeyRegOpen) {
			return 0, model.Rejected("暂未开放商户注册")
		}
		if s.regMode(ctx) == sysconf.RegModeEmail {
			return 0, model.Rejected("当前仅支持邮箱注册")
		}
	case SceneLogin:
		if !conf.GetBool(ctx, sysconf.KeySMSLoginOpen) {
			return 0, model.Rejected("系统未开放短信验证码登录")
		}
	case SceneBind:
		if in.MerchantID <= 0 {
			return 0, model.ErrUnauthorized
		}
		m, err := s.getMerchant(ctx, in.MerchantID)
		if err != nil {
			return 0, err
		}
		if m.Phone != nil && *m.Phone == phone && s.PhoneVerified(ctx, m) {
			return 0, model.BadRequest("该手机号已绑定并通过验证")
		}
	}
	sender := s.smsSender()
	if sender == nil {
		return 0, errSMSNotConfigured
	}
	if err := sender.Available(ctx); err != nil {
		return 0, err
	}

	target := s.phoneTarget(phone)
	if d, err := s.codeLocked(ctx, in.Scene, target); err != nil {
		return 0, err
	} else if d > 0 {
		return 0, codeLockedErr(d)
	}
	// 频控：先来源，再手机号，然后是冷却时间，最后是日上限
	if in.IP != "" {
		if res, err := s.d.Cache.AllowFixed(ctx, codeIPKey(in.IP), codePerIPHour, time.Hour); err != nil {
			return 0, fmt.Errorf("account: 验证码频控不可用：%w", err)
		} else if !res.Allowed {
			return 0, model.TooMany("验证码发送过于频繁，请稍后再试")
		}
	}
	if res, err := s.d.Cache.AllowFixed(ctx, "mcode:tel:"+emailHash(target), codePerEmailHour, time.Hour); err != nil {
		return 0, fmt.Errorf("account: 验证码频控不可用：%w", err)
	} else if !res.Allowed {
		return 0, model.TooMany("该手机号获取验证码过于频繁，请稍后再试")
	}
	first, err := s.d.Cache.SetNX(ctx, codeCoolKey(in.Scene, target), "1", codeCooldown)
	if err != nil {
		return 0, fmt.Errorf("account: 验证码频控不可用：%w", err)
	}
	if !first {
		return 0, model.TooMany("验证码已发送，请 %d 秒后再试", int(codeCooldown.Seconds()))
	}
	// 加强防护：短信验证码的位数不能变，只能限制还能发几个（每个只能试 1 次）
	if guarded, err := s.codeGuarded(ctx, in.Scene, target); err != nil {
		return 0, err
	} else if guarded {
		if res, err := s.d.Cache.AllowFixed(ctx, "mcode:gtel:"+emailHash(target), codeGuardSMSDay, 24*time.Hour); err != nil {
			return 0, fmt.Errorf("account: 验证码频控不可用：%w", err)
		} else if !res.Allowed {
			return 0, model.TooMany("该手机号今日获取验证码次数已达上限，请明天再试")
		}
	}
	if err := sender.Reserve(ctx, phone, in.IP); err != nil {
		return 0, err
	}

	ttl := int(codeTTL.Seconds())
	var merchantID int64
	registered := true
	switch in.Scene {
	case SceneLogin, SceneReset:
		id, err := store.IdentityPhoneMerchant(ctx, s.d.Pool, phone)
		if errors.Is(err, store.ErrNotFound) {
			registered = false
		} else if err != nil {
			return 0, err
		}
		merchantID = id
	case SceneBind:
		merchantID = in.MerchantID
	}

	code, err := s.issueCode(ctx, in.Scene, target, codeLen)
	if err != nil {
		return 0, err
	}
	if !registered {
		return ttl, nil // 没有对应的已验证账号：不发短信，响应与正常情况一致
	}

	msg := smssend.CodeInput{Phone: phone, Scene: in.Scene, Code: code, IP: in.IP, MerchantID: merchantID}
	if in.Scene == SceneLogin || in.Scene == SceneReset {
		s.bg.Add(1)
		safego.Go(s.d.Logger, "account: 发送验证码短信", func() {
			defer s.bg.Done()
			sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer cancel()
			if err := sender.SendCode(sctx, msg); err != nil {
				s.d.Logger.WarnContext(ctx, "account: 验证码短信发送失败", "scene", in.Scene, "err", err)
			}
		})
		return ttl, nil
	}
	if err := sender.SendCode(ctx, msg); err != nil {
		// 没发出去：作废验证码并解除冷却，允许立即重试（日配额不退还）
		_ = s.d.Cache.Del(ctx, codeKey(in.Scene, target, requesterFrom(ctx).Nonce), codeCoolKey(in.Scene, target))
		if _, ok := model.AsBizError(err); ok {
			return 0, err
		}
		s.d.Logger.WarnContext(ctx, "account: 验证码短信发送失败", "scene", in.Scene, "err", err)
		return 0, model.NewBizError(502, 502, "短信发送失败，请稍后再试")
	}
	return ttl, nil
}

// ---------------------------------------------------------------- 短信登录

// loginBySMS 用「手机号 + 短信验证码」登录。只对已验证的手机号生效；验证码错误计入登录失败（阶梯锁定与密码登录共用）。
// 账号开启了二次验证时返回 *LoginPending（Code=1002，带 login_ticket），随后凭票据 + 动态码完成登录。
func (s *Service) loginBySMS(ctx context.Context, in LoginInput) (*LoginResult, error) {
	if !s.d.Conf.GetBool(ctx, sysconf.KeySMSLoginOpen) {
		return nil, model.Forbidden("系统未开放短信验证码登录，请使用账号密码登录")
	}
	phone := strings.TrimSpace(in.Phone)
	code := strings.TrimSpace(in.SMSCode)
	if phone == "" || code == "" {
		return nil, model.BadRequest("请输入手机号和短信验证码")
	}
	if !sms.ValidPhone(phone) {
		return nil, model.BadRequest("手机号格式不正确")
	}
	sub := loginSubject(phone)
	if err := s.d.Auth.Check(ctx, sub, in.IP); err != nil {
		return nil, err
	}
	if err := s.verifySMSCode(ctx, SceneLogin, phone, code); err != nil {
		if be, ok := model.AsBizError(err); ok && be.Code == CodeBadCode {
			return nil, s.loginFailed(ctx, 0, sub, in.IP, "bad_sms_code", err)
		}
		return nil, err
	}
	id, err := store.IdentityPhoneMerchant(ctx, s.d.Pool, phone)
	if errors.Is(err, store.ErrNotFound) {
		// 验证码发出之后手机号被换绑：按验证码无效处理
		return nil, s.loginFailed(ctx, 0, sub, in.IP, "no_such_user", errBadSMSCode)
	}
	if err != nil {
		return nil, fmt.Errorf("account: 查询商户失败：%w", err)
	}
	m, err := s.getMerchant(ctx, id)
	if err != nil {
		return nil, err
	}
	return s.finishWithTicket(ctx, m, sub, in, "sms")
}

// ---------------------------------------------------------------- 绑定 / 更换手机号

// ChangePhoneInput 是绑定 / 更换手机号的入参。
type ChangePhoneInput struct {
	Phone     string // 新手机号（也可以是当前尚未验证的手机号，用于补做验证）
	SMSCode   string // 发往该手机号的短信验证码（scene=bind）
	Password  string // 登录密码（二次验证）
	IP        string
	KeepToken string // 当前会话令牌：其它会话会被下线
}

// ChangePhone 绑定 / 更换 / 验证手机号：二次验证密码 + 该手机号的短信验证码。成功后其它会话下线。
func (s *Service) ChangePhone(ctx context.Context, merchantID int64, in ChangePhoneInput) error {
	phone, err := NormalizeMobile(in.Phone)
	if err != nil {
		return err
	}
	m, err := s.reauth(ctx, merchantID, in.Password, in.IP)
	if err != nil {
		return err
	}
	if err := s.requireVerifiedEmail(ctx, m); err != nil {
		return err
	}
	same := m.Phone != nil && *m.Phone == phone
	if same && s.PhoneVerified(ctx, m) {
		return model.BadRequest("该手机号已绑定并通过验证")
	}
	if err := s.verifySMSCode(ctx, SceneBind, phone, in.SMSCode); err != nil {
		return err
	}
	err = db.InTx(ctx, s.d.Pool, func(tx pgx.Tx) error {
		if !same {
			if _, err := store.MerchantUpdate(ctx, tx, merchantID, store.Fields{"phone": phone}); err != nil {
				return err
			}
		}
		return store.IdentitySetPhone(ctx, tx, merchantID, phone)
	})
	if err != nil {
		if db.IsUniqueViolation(err) {
			// 调用方已证明自己控制该手机号，此时提示占用不构成枚举
			return model.Conflict("该手机号已被其它账号使用")
		}
		return fmt.Errorf("account: 保存手机号失败：%w", err)
	}
	s.revokeOthers(ctx, merchantID, in.KeepToken)
	s.audit(ctx, merchantID, in.IP, ActionPhoneChange, midStr(merchantID),
		map[string]any{"phone": smssend.MaskPhone(phone), "verify_only": same})
	return nil
}

// ---------------------------------------------------------------- 测试用短信发送器

// MemorySMS 把验证码短信保存在内存里，供测试断言；也可以让它模拟发送失败或配额用尽。
type MemorySMS struct {
	mu         sync.Mutex
	msgs       []smssend.CodeInput
	err        error
	reserveErr error
	reserved   int
}

// NewMemorySMS 创建内存短信发送器。
func NewMemorySMS() *MemorySMS { return &MemorySMS{} }

// Available 总是可用。
func (m *MemorySMS) Available(context.Context) error { return nil }

// Reserve 记录一次发送意图；设置了 LimitWith 时返回该错误。
func (m *MemorySMS) Reserve(context.Context, string, string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.reserveErr != nil {
		return m.reserveErr
	}
	m.reserved++
	return nil
}

// SendCode 记录短信；设置了 FailWith 时返回该错误且不记录。
func (m *MemorySMS) SendCode(_ context.Context, in smssend.CodeInput) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return m.err
	}
	m.msgs = append(m.msgs, in)
	return nil
}

// FailWith 让之后的发送都返回 err（传 nil 恢复正常）。
func (m *MemorySMS) FailWith(err error) {
	m.mu.Lock()
	m.err = err
	m.mu.Unlock()
}

// LimitWith 让之后的 Reserve 都返回 err（传 nil 恢复正常）。
func (m *MemorySMS) LimitWith(err error) {
	m.mu.Lock()
	m.reserveErr = err
	m.mu.Unlock()
}

// Count 返回已发送短信数。
func (m *MemorySMS) Count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.msgs)
}

// Reserved 返回 Reserve 被成功调用的次数。
func (m *MemorySMS) Reserved() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.reserved
}

// LastTo 返回发给 phone 的最近一条短信。
func (m *MemorySMS) LastTo(phone string) (smssend.CodeInput, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := len(m.msgs) - 1; i >= 0; i-- {
		if m.msgs[i].Phone == phone {
			return m.msgs[i], true
		}
	}
	return smssend.CodeInput{}, false
}

// Reset 清空已记录的短信。
func (m *MemorySMS) Reset() {
	m.mu.Lock()
	m.msgs = nil
	m.reserved = 0
	m.mu.Unlock()
}
