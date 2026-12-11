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

	"github.com/nodeloc/goepay/internal/httpx"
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
	codePerIPHour    = 20               // 同一来源（IPv4 地址 / IPv6 的 /64）每小时发送上限
	codeMACPurpose   = "emailcode"

	codeLen      = 6 // 验证码位数（短信验证码受服务商模板限制，固定 6 位）
	resetCodeLen = 8 // 找回密码的邮箱验证码位数：它单独就能换掉登录密码，猜中的代价最高

	// 同一邮箱 / 手机号、同一场景的校验失败次数跨验证码累计：codeLockWindow 内达到 codeLockAfter 次，
	// 该场景对这个邮箱 / 手机号暂停 codeLockFor（不能校验、也不再发码）。单个验证码最多错 5 次、每小时最多发 5 个，
	// 没有这一层时每天可以猜 600 次；有了它每天最多 10 次。
	codeLockAfter  = 10
	codeLockWindow = 24 * time.Hour
	codeLockFor    = 24 * time.Hour
)

// errBadCode 对「没有验证码 / 已过期 / 不匹配 / 账号不存在」使用同一文案。
var errBadCode = model.NewBizError(CodeBadCode, 422, "邮箱验证码错误或已过期")

// codeLockedErr 是验证码场景被暂停时的提示（429）。邮箱 / 手机号是否注册过都一样，不泄露账号是否存在。
func codeLockedErr(d time.Duration) error {
	hours := int((d + time.Hour - 1) / time.Hour)
	if hours < 1 {
		hours = 1
	}
	return model.TooMany("验证码错误次数过多，为保护账号安全已暂停验证，请 %d 小时后再试", hours)
}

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
func codeBadKey(scene, email string) string  { return "mcode:bad:" + scene + ":" + emailHash(email) }
func codeLockKey(scene, email string) string { return "mcode:lock:" + scene + ":" + emailHash(email) }

// codeIPKey 是按来源限制发码次数的键：IPv6 按 /64 聚合（按完整地址计数等于不限）。
func codeIPKey(ip string) string { return "mcode:ip:" + httpx.IPKey(ip) }

// codeMAC 计算验证码的落库值：与场景、邮箱绑定的 HMAC，Redis 中不出现验证码明文。
func (s *Service) codeMAC(scene, email, code string) string {
	return s.d.Secret.MAC(codeMACPurpose, scene+"|"+email+"|"+code)
}

// newCode 生成 digits 位数字验证码。
func newCode(digits int) (string, error) {
	limit := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(digits)), nil)
	n, err := rand.Int(rand.Reader, limit)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%0*d", digits, n.Int64()), nil
}

// emailCodeLen 返回邮箱验证码的位数：找回密码 8 位，其余 6 位。
func emailCodeLen(scene string) int {
	if scene == SceneReset {
		return resetCodeLen
	}
	return codeLen
}

// codeShapeOK 判断提交的验证码是否可能有效（6~8 位数字）；不是的直接算错，不做比较。
func codeShapeOK(code string) bool {
	if len(code) < codeLen || len(code) > resetCodeLen {
		return false
	}
	for i := 0; i < len(code); i++ {
		if code[i] < '0' || code[i] > '9' {
			return false
		}
	}
	return true
}

// codeLocked 返回该场景对这个邮箱 / 手机号还要暂停多久（0 表示没有暂停）。
func (s *Service) codeLocked(ctx context.Context, scene, target string) (time.Duration, error) {
	ttl, err := s.d.Cache.TTL(ctx, codeLockKey(scene, target))
	if err != nil {
		return 0, fmt.Errorf("account: 读取验证码状态失败：%w", err)
	}
	return ttl, nil
}

// SendCodeInput 是发送验证码的入参。Email 与 Phone 二选一：填 Phone 时发送短信验证码（见 phone.go）。
type SendCodeInput struct {
	Email      string
	Phone      string // 中国大陆手机号；非空时走短信
	Scene      string // SceneRegister / SceneReset / SceneBind；短信另有 SceneLogin
	IP         string
	MerchantID int64 // SceneBind 必填：当前登录商户
}

// SendCode 生成邮箱验证码（找回密码 8 位，其余 6 位）并发送，返回有效期（秒）。
//
//   - 验证码 5 分钟有效、只能用一次，Redis 只保存与场景和邮箱绑定的 HMAC；
//   - 频控：同一邮箱同一场景 60 秒一次、同一邮箱每小时 5 次、同一来源每小时 20 次；
//   - 校验失败跨验证码累计：同一邮箱同一场景 24 小时内错 10 次，该场景暂停 24 小时（不再发码、不能校验）；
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
		// 当前邮箱尚未验证过归属时，允许给它自己发码（用于补做验证）
		if m.Email != nil && equalFoldASCII(*m.Email, email) && !m.EmailUnverified {
			return 0, model.BadRequest("新邮箱不能与当前邮箱相同")
		}
	}

	mailer, mode := s.mailerFor(ctx)
	if mode == mailMissing {
		return 0, errMailNotConfigured
	}
	if d, err := s.codeLocked(ctx, in.Scene, email); err != nil {
		return 0, err
	} else if d > 0 {
		return 0, codeLockedErr(d)
	}

	// 频控：先来源，再邮箱，最后是冷却时间
	if in.IP != "" {
		if res, err := s.d.Cache.AllowFixed(ctx, codeIPKey(in.IP), codePerIPHour, time.Hour); err != nil {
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

	code, err := newCode(emailCodeLen(in.Scene))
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
	return s.verifyCodeAs(ctx, scene, email, code, errBadCode, nil)
}

// verifyCodeAs 是 verifyCode 的通用形式：target 为邮箱或手机号，errBad 为校验不通过时返回的错误（业务码相同、文案不同）。
//
// 失败次数有两层：单个验证码最多校验 codeMaxAttempts 次；同一 target、同一场景的失败跨验证码累计，
// codeLockWindow 内达到 codeLockAfter 次后该场景暂停 codeLockFor（返回 429），首次暂停时调用 onLock（可为 nil）。
// 无论该 target 当前有没有验证码都同样计数、同样提示：找回密码时不能据此判断邮箱 / 手机号是否注册过。
func (s *Service) verifyCodeAs(ctx context.Context, scene, target, code string, errBad *model.BizError, onLock func()) error {
	if d, err := s.codeLocked(ctx, scene, target); err != nil {
		return err
	} else if d > 0 {
		return codeLockedErr(d)
	}
	if code == "" {
		return errBad // 没填验证码：不算一次猜测
	}
	key, tryKey := codeKey(scene, target), codeTryKey(scene, target)
	want, ok, err := s.d.Cache.Get(ctx, key)
	if err != nil {
		return fmt.Errorf("account: 读取验证码失败：%w", err)
	}
	n, err := s.d.Cache.Incr(ctx, tryKey, 1, codeTTL)
	if err != nil {
		return fmt.Errorf("account: 登记验证码校验次数失败：%w", err)
	}
	if n > codeMaxAttempts {
		// 作废验证码；计数保留到过期（或重新发码），期间一律提示重新获取
		_ = s.d.Cache.Del(ctx, key)
		return s.codeFailed(ctx, scene, target, errBad.WithMsg("验证码错误次数过多，请重新获取"), onLock)
	}
	if !ok || !codeShapeOK(code) || subtle.ConstantTimeCompare([]byte(s.codeMAC(scene, target, code)), []byte(want)) != 1 {
		return s.codeFailed(ctx, scene, target, errBad, onLock)
	}
	// 原子核销：并发提交同一个验证码时只有一个请求能删到 key
	deleted, err := s.d.Cache.Client().Del(ctx, s.d.Cache.Key(key)).Result()
	if err != nil {
		return fmt.Errorf("account: 核销验证码失败：%w", err)
	}
	if deleted == 0 {
		return errBad
	}
	_ = s.d.Cache.Del(ctx, tryKey, codeBadKey(scene, target))
	return nil
}

// codeFailed 登记一次校验失败并返回应给用户的错误：累计达到阈值时暂停该场景、作废当前验证码。
func (s *Service) codeFailed(ctx context.Context, scene, target string, fallback error, onLock func()) error {
	n, err := s.d.Cache.Incr(ctx, codeBadKey(scene, target), 1, codeLockWindow)
	if err != nil {
		return fmt.Errorf("account: 登记验证码校验次数失败：%w", err)
	}
	if n < codeLockAfter {
		return fallback
	}
	fresh, err := s.d.Cache.SetNX(ctx, codeLockKey(scene, target), "1", codeLockFor)
	if err != nil {
		return fmt.Errorf("account: 登记验证码校验次数失败：%w", err)
	}
	_ = s.d.Cache.Del(ctx, codeKey(scene, target), codeTryKey(scene, target))
	if fresh {
		s.d.Logger.WarnContext(ctx, "account: 验证码连续校验失败，已暂停该场景", "scene", scene, "target", emailHash(target), "fails", n)
		if onLock != nil {
			onLock()
		}
	}
	return codeLockedErr(codeLockFor)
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
