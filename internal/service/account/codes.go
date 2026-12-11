package account

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
)

// 验证码的使用场景。邮箱验证码支持 register / reset / bind；短信验证码另外支持 login（见 phone.go）。
const (
	SceneRegister = "register" // 注册
	SceneReset    = "reset"    // 找回密码
	SceneBind     = "bind"     // 已登录商户绑定 / 更换邮箱或手机号
	SceneLogin    = "login"    // 短信验证码登录（仅手机号）
)

// 验证码参数。
const (
	codeTTL          = 5 * time.Minute  // 有效期
	codeMaxAttempts  = 5                // 单个验证码最多允许的校验次数，超过即作废
	codeCooldown     = 60 * time.Second // 同一邮箱同一场景两次发送的最小间隔
	codePerEmailHour = 5                // 同一邮箱每小时发送上限（所有场景合计）
	codePerIPHour    = 20               // 同一 IP 每小时发送上限
	codeMACPurpose   = "emailcode"
)

// errBadCode 对「没有验证码 / 已过期 / 不匹配 / 账号不存在」使用同一文案。
var errBadCode = model.NewBizError(CodeBadCode, 422, "邮箱验证码错误或已过期")

func validScene(scene string) bool {
	return scene == SceneRegister || scene == SceneReset || scene == SceneBind
}

func emailHash(email string) string {
	sum := sha256.Sum256([]byte(email))
	return hex.EncodeToString(sum[:12])
}

func codeKey(scene, email string) string     { return "mcode:v:" + scene + ":" + emailHash(email) }
func codeTryKey(scene, email string) string  { return "mcode:try:" + scene + ":" + emailHash(email) }
func codeCoolKey(scene, email string) string { return "mcode:cd:" + scene + ":" + emailHash(email) }

// codeMAC 计算验证码的落库值：与场景、邮箱绑定的 HMAC，Redis 中不出现验证码明文。
func (s *Service) codeMAC(scene, email, code string) string {
	return s.d.Secret.MAC(codeMACPurpose, scene+"|"+email+"|"+code)
}

func newCode() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%06d", n.Int64()), nil
}

// SendCodeInput 是发送验证码的入参。Email 与 Phone 二选一：填 Phone 时发送短信验证码（见 phone.go）。
type SendCodeInput struct {
	Email      string
	Phone      string // 中国大陆手机号；非空时走短信
	Scene      string // SceneRegister / SceneReset / SceneBind；短信另有 SceneLogin
	IP         string
	MerchantID int64 // SceneBind 必填：当前登录商户
}

// SendCode 生成 6 位邮箱验证码并发送，返回有效期（秒）。
//
//   - 验证码 5 分钟有效、只能用一次，Redis 只保存与场景和邮箱绑定的 HMAC；
//   - 频控：同一邮箱同一场景 60 秒一次、同一邮箱每小时 5 次、同一 IP 每小时 20 次；
//   - 防枚举：找回密码场景下邮箱未注册时同样返回成功，但不发信（真实发信放到后台，响应耗时不泄露账号是否存在）；
//     注册 / 绑定场景总是发信，邮箱是否已被占用留到提交时、在证明了邮箱归属之后再提示；
//   - 未配置邮件服务：生产环境返回明确错误；其它环境把验证码写入日志，便于本地开发。
func (s *Service) SendCode(ctx context.Context, in SendCodeInput) (expiresIn int, err error) {
	if strings.TrimSpace(in.Phone) != "" {
		if strings.TrimSpace(in.Email) != "" {
			return 0, model.BadRequest("邮箱与手机号请只填写一项")
		}
		return s.sendPhoneCode(ctx, in)
	}
	if !validScene(in.Scene) {
		return 0, model.BadRequest("验证码场景无效")
	}
	email, err := NormalizeEmail(in.Email)
	if err != nil {
		return 0, err
	}
	switch in.Scene {
	case SceneRegister:
		if !s.d.Conf.GetBool(ctx, sysconf.KeyRegOpen) {
			return 0, model.Rejected("暂未开放商户注册")
		}
		if s.regMode(ctx) == sysconf.RegModePhone {
			return 0, model.Rejected("当前仅支持手机号注册")
		}
	case SceneBind:
		if in.MerchantID <= 0 {
			return 0, model.ErrUnauthorized
		}
		m, err := s.getMerchant(ctx, in.MerchantID)
		if err != nil {
			return 0, err
		}
		if m.Email != nil && equalFoldASCII(*m.Email, email) {
			return 0, model.BadRequest("新邮箱不能与当前邮箱相同")
		}
	}

	mailer, mode := s.mailerFor(ctx)
	if mode == mailMissing {
		return 0, errMailNotConfigured
	}

	// 频控：先 IP，再邮箱，最后是冷却时间
	if in.IP != "" {
		if res, err := s.d.Cache.AllowFixed(ctx, "mcode:ip:"+in.IP, codePerIPHour, time.Hour); err != nil {
			return 0, fmt.Errorf("account: 验证码频控不可用：%w", err)
		} else if !res.Allowed {
			return 0, model.TooMany("验证码发送过于频繁，请稍后再试")
		}
	}
	if res, err := s.d.Cache.AllowFixed(ctx, "mcode:mail:"+emailHash(email), codePerEmailHour, time.Hour); err != nil {
		return 0, fmt.Errorf("account: 验证码频控不可用：%w", err)
	} else if !res.Allowed {
		return 0, model.TooMany("该邮箱获取验证码过于频繁，请稍后再试")
	}
	first, err := s.d.Cache.SetNX(ctx, codeCoolKey(in.Scene, email), "1", codeCooldown)
	if err != nil {
		return 0, fmt.Errorf("account: 验证码频控不可用：%w", err)
	}
	if !first {
		return 0, model.TooMany("验证码已发送，请 %d 秒后再试", int(codeCooldown.Seconds()))
	}

	ttl := int(codeTTL.Seconds())
	if in.Scene == SceneReset {
		if _, err := store.MerchantGetByEmail(ctx, s.d.Pool, email); errors.Is(err, store.ErrNotFound) {
			return ttl, nil // 邮箱未注册：不发信，响应与正常情况一致
		} else if err != nil {
			return 0, err
		}
	}

	code, err := newCode()
	if err != nil {
		return 0, err
	}
	if err := s.d.Cache.Set(ctx, codeKey(in.Scene, email), s.codeMAC(in.Scene, email, code), codeTTL); err != nil {
		return 0, fmt.Errorf("account: 保存验证码失败：%w", err)
	}
	_ = s.d.Cache.Del(ctx, codeTryKey(in.Scene, email))

	if mode == mailDevLog {
		// 仅非生产环境：没有配置邮件服务时把验证码写入日志，方便本地开发联调
		s.d.Logger.InfoContext(ctx, "account: 未配置邮件服务，验证码仅写入日志（开发环境）", "scene", in.Scene, "email", email, "code", code)
		return ttl, nil
	}
	msg, err := s.codeMail(ctx, in.Scene, code)
	if err != nil {
		return 0, err
	}
	msg.To = email
	if in.Scene == SceneReset {
		s.bg.Add(1)
		go func() {
			defer s.bg.Done()
			sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer cancel()
			if err := mailer.Send(sctx, msg); err != nil {
				s.d.Logger.WarnContext(ctx, "account: 找回密码验证码邮件发送失败", "err", err)
			}
		}()
		return ttl, nil
	}
	if err := mailer.Send(ctx, msg); err != nil {
		s.d.Logger.WarnContext(ctx, "account: 验证码邮件发送失败", "scene", in.Scene, "err", err)
		// 没发出去：作废验证码并解除冷却，允许立即重试
		_ = s.d.Cache.Del(ctx, codeKey(in.Scene, email), codeCoolKey(in.Scene, email))
		return 0, model.NewBizError(502, 502, "邮件发送失败，请稍后再试")
	}
	return ttl, nil
}

// verifyCode 校验并核销邮箱验证码。每个验证码最多校验 codeMaxAttempts 次，超过即作废；校验通过后立即删除（一次性）。
func (s *Service) verifyCode(ctx context.Context, scene, email, code string) error {
	return s.verifyCodeAs(ctx, scene, email, code, errBadCode)
}

// verifyCodeAs 是 verifyCode 的通用形式：target 为邮箱或手机号，errBad 为校验不通过时返回的错误（业务码相同、文案不同）。
func (s *Service) verifyCodeAs(ctx context.Context, scene, email, code string, errBadCode *model.BizError) error {
	key, tryKey := codeKey(scene, email), codeTryKey(scene, email)
	want, ok, err := s.d.Cache.Get(ctx, key)
	if err != nil {
		return fmt.Errorf("account: 读取验证码失败：%w", err)
	}
	if !ok {
		return errBadCode
	}
	n, err := s.d.Cache.Incr(ctx, tryKey, 1, codeTTL)
	if err != nil {
		return fmt.Errorf("account: 登记验证码校验次数失败：%w", err)
	}
	if n > codeMaxAttempts {
		_ = s.d.Cache.Del(ctx, key, tryKey)
		return errBadCode.WithMsg("验证码错误次数过多，请重新获取")
	}
	if len(code) != 6 || subtle.ConstantTimeCompare([]byte(s.codeMAC(scene, email, code)), []byte(want)) != 1 {
		return errBadCode
	}
	// 原子核销：并发提交同一个验证码时只有一个请求能删到 key
	deleted, err := s.d.Cache.Client().Del(ctx, s.d.Cache.Key(key)).Result()
	if err != nil {
		return fmt.Errorf("account: 核销验证码失败：%w", err)
	}
	if deleted == 0 {
		return errBadCode
	}
	_ = s.d.Cache.Del(ctx, tryKey)
	return nil
}

func equalFoldASCII(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		x, y := a[i], b[i]
		if 'A' <= x && x <= 'Z' {
			x += 'a' - 'A'
		}
		if 'A' <= y && y <= 'Z' {
			y += 'a' - 'A'
		}
		if x != y {
			return false
		}
	}
	return true
}
