package auth

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"

	"github.com/nodeloc/goepay/internal/model"
)

// TOTP 参数：6 位数字、30 秒步长、SHA1（与主流验证器 App 兼容），允许前后各 1 个步长的时钟偏差。
const (
	totpPeriod = 30
	totpSkew   = 1
)

// TOTPGenerate 生成新的 TOTP 密钥。返回 base32 密钥（需由调用方用 secret.Box 加密后落库）
// 与 otpauth:// 地址（供前端生成二维码）。issuer 一般取站点名称，account 取用户名或商户 ID。
func TOTPGenerate(issuer, account string) (secretB32, otpauthURL string, err error) {
	key, err := totp.Generate(totp.GenerateOpts{
		Issuer:      issuer,
		AccountName: account,
		Period:      totpPeriod,
		Digits:      otp.DigitsSix,
		Algorithm:   otp.AlgorithmSHA1,
	})
	if err != nil {
		return "", "", err
	}
	return key.Secret(), key.URL(), nil
}

func totpValid(secretB32, code string, at time.Time) bool {
	code = strings.ReplaceAll(strings.TrimSpace(code), " ", "")
	if len(code) != 6 {
		return false
	}
	ok, err := totp.ValidateCustom(code, secretB32, at, totp.ValidateOpts{
		Period: totpPeriod, Skew: totpSkew, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1,
	})
	return err == nil && ok
}

// 动态码错误的单独计数：同一主体 totpFailWindow 内错 totpMaxFails 次后，totpLockFor 内拒绝任何动态码
// （即使正确），防止在登录、关闭二次验证等入口轮流猜测 6 位数字。
const (
	totpMaxFails   = 5
	totpFailWindow = 15 * time.Minute
	totpLockFor    = 15 * time.Minute
)

func totpKey(typ string, kind Kind, subjectID int64) string {
	return "totp:" + typ + ":" + string(kind) + ":" + strconv.FormatInt(subjectID, 10)
}

// TOTPLocked 返回该主体的动态码输入还要锁定多久；未锁定（或 Redis 故障）返回 0。
func (s *Service) TOTPLocked(ctx context.Context, kind Kind, subjectID int64) time.Duration {
	d, err := s.d.Cache.TTL(ctx, totpKey("lock", kind, subjectID))
	if err != nil {
		return 0
	}
	return d
}

// TOTPLockedErr 是动态码输入被锁定时的提示（429，业务码与登录锁定相同）。
func TOTPLockedErr(d time.Duration) error {
	mins := int(d.Round(time.Minute) / time.Minute)
	if mins < 1 {
		mins = 1
	}
	return model.ErrLoginLocked.WithMsg("动态验证码错误次数过多，请 %d 分钟后再试", mins)
}

// totpFailed 登记一次动态码错误，达到上限时锁定动态码输入并发出告警。
func (s *Service) totpFailed(ctx context.Context, kind Kind, subjectID int64) {
	n, err := s.d.Cache.Incr(ctx, totpKey("fail", kind, subjectID), 1, totpFailWindow)
	if err != nil {
		s.d.Logger.Warn("auth: 登记动态码错误次数失败", "err", err)
		return
	}
	if n < totpMaxFails {
		return
	}
	if err := s.d.Cache.Set(ctx, totpKey("lock", kind, subjectID), "1", totpLockFor); err != nil {
		s.d.Logger.Warn("auth: 锁定动态码输入失败", "err", err)
		return
	}
	_ = s.d.Cache.Del(ctx, totpKey("fail", kind, subjectID))
	s.alert(ctx, SecurityAlert{Event: AlertTOTPLocked, Kind: kind, Account: strconv.FormatInt(subjectID, 10), Fails: n, LockedFor: totpLockFor})
}

// TOTPVerify 校验动态码，并在有效期内禁止同一个码被重复使用（防重放）。
// secretB32 为明文 base32 密钥。Redis 故障时仍按算法校验（仅失去防重放与错误计数）。
//
// 错误（含重复使用）单独计数：连续错 totpMaxFails 次后锁定 totpLockFor，锁定期间一律返回 false；
// 调用方可用 TOTPLocked 区分「锁定中」并给出 TOTPLockedErr 提示。校验通过时清零错误计数。
func (s *Service) TOTPVerify(ctx context.Context, kind Kind, subjectID int64, secretB32, code string) bool {
	if s.TOTPLocked(ctx, kind, subjectID) > 0 {
		return false
	}
	code = strings.ReplaceAll(strings.TrimSpace(code), " ", "")
	if secretB32 == "" {
		return false
	}
	if !totpValid(secretB32, code, s.d.Now()) {
		s.totpFailed(ctx, kind, subjectID)
		return false
	}
	usedKey := "totp:used:" + string(kind) + ":" + strconv.FormatInt(subjectID, 10) + ":" + code
	first, err := s.d.Cache.SetNX(ctx, usedKey, "1", time.Duration(totpPeriod*(2*totpSkew+1))*time.Second)
	if err != nil {
		s.d.Logger.WarnContext(ctx, "auth: TOTP 防重放不可用（Redis 故障）", "err", err)
		return true
	}
	if !first {
		s.totpFailed(ctx, kind, subjectID)
		return false
	}
	_ = s.d.Cache.Del(ctx, totpKey("fail", kind, subjectID))
	return true
}

// TOTPVerifySealed 与 TOTPVerify 相同，但接受落库的密文密钥（如 merchant.TOTPSecret），内部解密。
func (s *Service) TOTPVerifySealed(ctx context.Context, kind Kind, subjectID int64, sealed *string, code string) bool {
	if sealed == nil || *sealed == "" {
		return false
	}
	plain, err := s.d.Secret.Open(*sealed)
	if err != nil {
		s.d.Logger.ErrorContext(ctx, "auth: TOTP 密钥解密失败", "kind", kind, "subject_id", subjectID)
		return false
	}
	return s.TOTPVerify(ctx, kind, subjectID, plain, code)
}

// TOTPCode 计算某时刻的动态码（测试与 CLI 使用）。
func TOTPCode(secretB32 string, at time.Time) (string, error) {
	return totp.GenerateCodeCustom(secretB32, at, totp.ValidateOpts{
		Period: totpPeriod, Skew: totpSkew, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1,
	})
}
