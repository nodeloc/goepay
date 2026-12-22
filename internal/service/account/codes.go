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
	"github.com/nodeloc/goepay/internal/safego"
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

	// 猜测次数的限制（失败计数都在 codeLockWindow 内跨验证码累计）。验证码只能由申请它的浏览器使用（见 Requester），
	// 所以外人只能去猜自己申请、发给别人的那一个；对外人的限制不能变成对本人的封锁：
	//
	//   - 同一来源对同一邮箱 / 手机号、同一场景错 codeLockAfter 次：只暂停这个来源 codeLockFor；
	//   - 不分来源累计超过 codeGuardAfter 次：进入加强防护。邮箱验证码改发 guardCodeLen 位；已经发出的短验证码与
	//     短信验证码（位数不能变）每个只能试 1 次，短信每天最多再发 codeGuardSMSDay 条。本人仍可照常完成。
	//
	// 加强防护下一天能猜的次数：邮箱 5 次 × 每小时 5 个 × 24 小时 = 600 次 / 10^10；短信约 10 次 / 10^6，
	// 都不高于「错 10 次即整体暂停」时的 10 次 / 10^8 与 10 次 / 10^6。
	codeLockAfter   = 10
	codeLockWindow  = 24 * time.Hour
	codeLockFor     = 24 * time.Hour
	codeGuardAfter  = 5
	codeGuardSMSDay = 10
	guardCodeLen    = 10
)

// Requester 标识是谁在申请 / 提交验证码：Nonce 是种在浏览器里的随机串（HttpOnly Cookie），IP 是来源地址。
// 验证码只对申请它的 Nonce 有效。由 HTTP 层放进 context；没有时（命令行、测试）按同一个匿名申请者处理。
type Requester struct {
	Nonce string
	IP    string
}

type requesterKey struct{}

// WithRequester 把验证码申请者放进 context。
func WithRequester(ctx context.Context, rq Requester) context.Context {
	return context.WithValue(ctx, requesterKey{}, rq)
}

func requesterFrom(ctx context.Context) Requester {
	rq, _ := ctx.Value(requesterKey{}).(Requester)
	return rq
}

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

// 验证码本身与单码的校验次数：按申请者分开。
func codeKey(scene, email, nonce string) string {
	return "mcode:v:" + scene + ":" + emailHash(email) + nonceSuffix(nonce)
}
func codeTryKey(scene, email, nonce string) string {
	return "mcode:try:" + scene + ":" + emailHash(email) + nonceSuffix(nonce)
}

func nonceSuffix(nonce string) string {
	if nonce == "" {
		return ""
	}
	return ":" + emailHash("nonce|"+nonce)
}

func codeCoolKey(scene, email string) string  { return "mcode:cd:" + scene + ":" + emailHash(email) }
func codeBadKey(scene, email string) string   { return "mcode:bad:" + scene + ":" + emailHash(email) }
func codeAlertKey(scene, email string) string { return "mcode:alert:" + scene + ":" + emailHash(email) }

// 按来源的失败计数与暂停标记。
func codeSrcBadKey(scene, email, ip string) string {
	return "mcode:sbad:" + scene + ":" + emailHash(email) + srcSuffix(ip)
}
func codeLockKey(scene, email, ip string) string {
	return "mcode:lock:" + scene + ":" + emailHash(email) + srcSuffix(ip)
}

func srcSuffix(ip string) string {
	if ip == "" {
		return ""
	}
	return ":" + httpx.IPKey(ip)
}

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

// codeShapeOK 判断提交的验证码是否可能有效（6~10 位数字）；不是的直接算错，不做比较。
func codeShapeOK(code string) bool {
	if len(code) < codeLen || len(code) > guardCodeLen {
		return false
	}
	for i := 0; i < len(code); i++ {
		if code[i] < '0' || code[i] > '9' {
			return false
		}
	}
	return true
}

// codeLocked 返回当前来源在该场景上对这个邮箱 / 手机号还要暂停多久（0 表示没有暂停）。
func (s *Service) codeLocked(ctx context.Context, scene, target string) (time.Duration, error) {
	ttl, err := s.d.Cache.TTL(ctx, codeLockKey(scene, target, requesterFrom(ctx).IP))
	if err != nil {
		return 0, fmt.Errorf("account: 读取验证码状态失败：%w", err)
	}
	return ttl, nil
}

// codeGuarded 判断该场景对这个邮箱 / 手机号是否处于加强防护（见 codeGuardAfter）。
func (s *Service) codeGuarded(ctx context.Context, scene, target string) (bool, error) {
	n, err := s.d.Cache.Count(ctx, codeBadKey(scene, target))
	if err != nil {
		return false, fmt.Errorf("account: 读取验证码状态失败：%w", err)
	}
	return n >= codeGuardAfter, nil
}

// longCodeMark 标记加强防护下发出的长验证码：它不受「每个只能试 1 次」的限制。
const longCodeMark = "L:"

// issueCode 生成验证码并为当前申请者保存（只存 HMAC），替换它之前申请的那一个。
func (s *Service) issueCode(ctx context.Context, scene, target string, digits int) (string, error) {
	code, err := newCode(digits)
	if err != nil {
		return "", err
	}
	val := s.codeMAC(scene, target, code)
	if digits >= guardCodeLen {
		val = longCodeMark + val
	}
	nonce := requesterFrom(ctx).Nonce
	if err := s.d.Cache.Set(ctx, codeKey(scene, target, nonce), val, codeTTL); err != nil {
		return "", fmt.Errorf("account: 保存验证码失败：%w", err)
	}
	_ = s.d.Cache.Del(ctx, codeTryKey(scene, target, nonce))
	return code, nil
}

// SendCodeInput 是发送验证码的入参。Email 与 Phone 二选一：填 Phone 时发送短信验证码（见 phone.go）。
type SendCodeInput struct {
	Email      string
	Phone      string // 中国大陆手机号；非空时走短信
	Scene      string // SceneRegister / SceneReset / SceneBind；短信另有 SceneLogin
	IP         string
	MerchantID int64 // SceneBind 必填：当前登录商户
}

// SendCode 生成邮箱验证码（找回密码 8 位，其余 6 位，加强防护时 10 位）并发送，返回有效期（秒）。
//
//   - 验证码 5 分钟有效、只能用一次，Redis 只保存与场景和邮箱绑定的 HMAC；
//   - 频控：同一邮箱同一场景 60 秒一次、同一邮箱每小时 5 次、同一来源每小时 20 次；
//   - 只有申请它的浏览器能使用（见 Requester）；校验失败跨验证码累计，见 codeLockAfter 处的说明；
//   - 防枚举：找回密码场景下邮箱未注册时同样返回成功、同样登记一个没人知道的验证码（之后输错的表现与已注册时一致），
//     但不发信（真实发信放到后台，响应耗时不泄露账号是否存在）；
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
	registered := true
	if in.Scene == SceneReset {
		if _, err := store.MerchantGetByEmail(ctx, s.d.Pool, email); errors.Is(err, store.ErrNotFound) {
			registered = false
		} else if err != nil {
			return 0, err
		}
	}

	digits := emailCodeLen(in.Scene)
	if guarded, err := s.codeGuarded(ctx, in.Scene, email); err != nil {
		return 0, err
	} else if guarded {
		digits = guardCodeLen
	}
	code, err := s.issueCode(ctx, in.Scene, email, digits)
	if err != nil {
		return 0, err
	}
	if !registered {
		return ttl, nil // 邮箱未注册：不发信，响应与正常情况一致
	}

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
		safego.Go(s.d.Logger, "account: 发送找回密码验证码", func() {
			defer s.bg.Done()
			sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer cancel()
			if err := mailer.Send(sctx, msg); err != nil {
				s.d.Logger.WarnContext(ctx, "account: 找回密码验证码邮件发送失败", "err", err)
			}
		})
		return ttl, nil
	}
	if err := mailer.Send(ctx, msg); err != nil {
		s.d.Logger.WarnContext(ctx, "account: 验证码邮件发送失败", "scene", in.Scene, "err", err)
		// 没发出去：作废验证码并解除冷却，允许立即重试
		_ = s.d.Cache.Del(ctx, codeKey(in.Scene, email, requesterFrom(ctx).Nonce), codeCoolKey(in.Scene, email))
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
// 当前申请者没有未使用的验证码时直接返回 errBad，不计数：没有东西可猜，也就不能借此影响别人。
// 有验证码时按 codeLockAfter 处的规则计数；不分来源的失败累计到 codeLockAfter 次时调用一次 onAlert（可为 nil）。
// 找回密码与短信登录对未注册的邮箱 / 手机号同样登记验证码，所以计数与提示不泄露账号是否存在。
func (s *Service) verifyCodeAs(ctx context.Context, scene, target, code string, errBad *model.BizError, onAlert func()) error {
	if d, err := s.codeLocked(ctx, scene, target); err != nil {
		return err
	} else if d > 0 {
		return codeLockedErr(d)
	}
	if code == "" {
		return errBad // 没填验证码：不算一次猜测
	}
	rq := requesterFrom(ctx)
	errUsedUp := errBad.WithMsg("验证码错误次数过多，请重新获取")
	key, tryKey := codeKey(scene, target, rq.Nonce), codeTryKey(scene, target, rq.Nonce)
	want, ok, err := s.d.Cache.Get(ctx, key)
	if err != nil {
		return fmt.Errorf("account: 读取验证码失败：%w", err)
	}
	if !ok {
		if n, err := s.d.Cache.Count(ctx, tryKey); err == nil && n > 0 {
			return errUsedUp
		}
		return errBad
	}
	// 先登记再比较：并发提交时也不会多出比较的机会；校验通过后清零
	n, err := s.d.Cache.Incr(ctx, tryKey, 1, codeTTL)
	if err != nil {
		return fmt.Errorf("account: 登记验证码校验次数失败：%w", err)
	}
	total, err := s.d.Cache.Incr(ctx, codeBadKey(scene, target), 1, codeLockWindow)
	if err != nil {
		return fmt.Errorf("account: 登记验证码校验次数失败：%w", err)
	}
	mac, long := strings.CutPrefix(want, longCodeMark)
	limit := int64(codeMaxAttempts)
	if total > codeGuardAfter && !long {
		limit = 1
	}
	if n > limit {
		_ = s.d.Cache.Del(ctx, key)
		return s.codeFailed(ctx, scene, target, total, errUsedUp, onAlert)
	}
	if !codeShapeOK(code) || subtle.ConstantTimeCompare([]byte(s.codeMAC(scene, target, code)), []byte(mac)) != 1 {
		return s.codeFailed(ctx, scene, target, total, errBad, onAlert)
	}
	// 原子核销：并发提交同一个验证码时只有一个请求能删到 key
	deleted, err := s.d.Cache.Client().Del(ctx, s.d.Cache.Key(key)).Result()
	if err != nil {
		return fmt.Errorf("account: 核销验证码失败：%w", err)
	}
	if deleted == 0 {
		return errBad
	}
	_ = s.d.Cache.Del(ctx, tryKey, codeBadKey(scene, target), codeSrcBadKey(scene, target, rq.IP))
	return nil
}

// codeFailed 处理一次校验失败并返回应给用户的错误。total 是不分来源的累计失败次数（已含本次）；
// 当前来源累计达到阈值时暂停这个来源，并作废它手里的验证码。
func (s *Service) codeFailed(ctx context.Context, scene, target string, total int64, fallback error, onAlert func()) error {
	rq := requesterFrom(ctx)
	if total >= codeLockAfter {
		fresh, err := s.d.Cache.SetNX(ctx, codeAlertKey(scene, target), "1", codeLockFor)
		if err != nil {
			s.d.Logger.WarnContext(ctx, "account: 登记验证码告警失败", "err", err)
		} else if fresh {
			s.d.Logger.WarnContext(ctx, "account: 验证码连续校验失败", "scene", scene, "target", emailHash(target), "fails", total)
			if onAlert != nil {
				onAlert()
			}
		}
	}
	n, err := s.d.Cache.Incr(ctx, codeSrcBadKey(scene, target, rq.IP), 1, codeLockWindow)
	if err != nil {
		return fmt.Errorf("account: 登记验证码校验次数失败：%w", err)
	}
	if n < codeLockAfter {
		return fallback
	}
	if err := s.d.Cache.Set(ctx, codeLockKey(scene, target, rq.IP), "1", codeLockFor); err != nil {
		return fmt.Errorf("account: 登记验证码校验次数失败：%w", err)
	}
	_ = s.d.Cache.Del(ctx, codeKey(scene, target, rq.Nonce), codeTryKey(scene, target, rq.Nonce))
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
