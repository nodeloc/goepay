package auth

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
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

// TOTPVerify 校验动态码，并在有效期内禁止同一个码被重复使用（防重放）。
// secretB32 为明文 base32 密钥。Redis 故障时仍按算法校验（仅失去防重放）。
func (s *Service) TOTPVerify(ctx context.Context, kind Kind, subjectID int64, secretB32, code string) bool {
	code = strings.ReplaceAll(strings.TrimSpace(code), " ", "")
	if secretB32 == "" || !totpValid(secretB32, code, s.d.Now()) {
		return false
	}
	usedKey := "totp:used:" + string(kind) + ":" + strconv.FormatInt(subjectID, 10) + ":" + code
	first, err := s.d.Cache.SetNX(ctx, usedKey, "1", time.Duration(totpPeriod*(2*totpSkew+1))*time.Second)
	if err != nil {
		s.d.Logger.WarnContext(ctx, "auth: TOTP 防重放不可用（Redis 故障）", "err", err)
		return true
	}
	return first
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
