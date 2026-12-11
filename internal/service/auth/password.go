package auth

import (
	"context"
	"crypto/md5"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/bcrypt"

	"github.com/nodeloc/goepay/internal/model"
)

// argon2id 参数（OWASP 推荐的最低配置之一：19 MiB 内存、2 轮、1 线程）。调整后旧哈希会在下次登录成功时自动升级。
const (
	argonTime    uint32 = 2
	argonMemory  uint32 = 19 * 1024 // KiB
	argonThreads uint8  = 1
	argonSaltLen        = 16
	argonKeyLen  uint32 = 32
)

// 口令长度限制。
const (
	MinPasswordLen = 8
	MaxPasswordLen = 128
)

// LegacyMD5Prefix 是从易支付导入的商户旧口令哈希的前缀：epaymd5$<32 位 hex>。
// 早期版本的导入器直接保存这种格式；现在的导入器保存 LegacyWrappedPrefix 格式，
// 已有的这类哈希可用 goepay admin rehash-legacy 一次性包装（见 WrapLegacyMD5）。
const LegacyMD5Prefix = "epaymd5$"

// LegacyWrappedPrefix 是包装后的易支付旧口令哈希的前缀：epaywrap$argon2id$v=19$...，
// 即对旧 MD5 哈希（32 位小写 hex）再做一次 argon2id。数据库泄露时不能再直接用 MD5 撞库；
// 校验时先按易支付算法算出 MD5，再校验 argon2id。商户登录成功后照常升级为标准 argon2id。
const LegacyWrappedPrefix = "epaywrap$"

// legacyMD5Pepper 是易支付旧口令算法里的固定串：hash = md5( md5(口令) + md5(pepper + 商户ID) )。
const legacyMD5Pepper = "1277180438"

// ValidatePassword 校验新口令是否满足最低要求（长度 8~128，不能全是空白）。
func ValidatePassword(pw string) error {
	n := utf8.RuneCountInString(pw)
	if n < MinPasswordLen {
		return model.BadRequest("密码至少 %d 位", MinPasswordLen)
	}
	if len(pw) > MaxPasswordLen {
		return model.BadRequest("密码过长")
	}
	if strings.TrimSpace(pw) == "" {
		return model.BadRequest("密码不能全为空白字符")
	}
	return nil
}

// HashPassword 用 argon2id 生成口令哈希，输出标准 PHC 字符串：
// $argon2id$v=19$m=19456,t=2,p=1$<salt>$<hash>（base64 无填充）。
func HashPassword(pw string) (string, error) { return HashPasswordContext(context.Background(), pw) }

// HashPasswordContext 与 HashPassword 相同，但在排队等待 argon2id 计算名额时响应 ctx 取消（返回 ctx 的错误）。
func HashPasswordContext(ctx context.Context, pw string) (string, error) {
	salt := make([]byte, argonSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key, err := argonKey(ctx, []byte(pw), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, argonMemory, argonTime, argonThreads,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(key)), nil
}

// VerifyPassword 校验口令，兼容四种哈希：
//
//   - argon2id（本系统生成）；参数与当前配置不同时 needsRehash=true；
//   - bcrypt（$2y$ / $2a$ / $2b$，导入的管理员口令）；校验成功 needsRehash=true；
//   - epaywrap$argon2id$...（导入的商户旧口令，MD5 外再包一层 argon2id）；需要 legacySalt = 商户 ID 的十进制字符串；
//     校验成功 needsRehash=true；
//   - epaymd5$<32hex>（早期导入器保存的商户旧口令）；同样需要 legacySalt；校验成功 needsRehash=true。
//
// needsRehash 为 true 时，调用方应在登录成功后用 HashPassword 重新生成并保存。
// 哈希为空或格式未知时返回 false（空哈希表示该账号未设置口令，任何口令都不匹配）。
func VerifyPassword(hash, pw, legacySalt string) (ok, needsRehash bool) {
	ok, needsRehash, _ = VerifyPasswordContext(context.Background(), hash, pw, legacySalt)
	return ok, needsRehash
}

// VerifyPasswordContext 与 VerifyPassword 相同，但在排队等待 argon2id 计算名额时响应 ctx 取消：
// 客户端已断开 / 请求已超时的登录不再占用排队位置。err 非 nil 只表示「没有校验」（ctx 已取消），
// 此时 ok 恒为 false，调用方应直接返回 err，不要把它登记为一次口令错误。
func VerifyPasswordContext(ctx context.Context, hash, pw, legacySalt string) (ok, needsRehash bool, err error) {
	switch {
	case strings.HasPrefix(hash, "$argon2id$") || strings.HasPrefix(hash, "argon2id$"):
		return verifyArgon2(ctx, hash, pw)
	case strings.HasPrefix(hash, "$2y$") || strings.HasPrefix(hash, "$2a$") || strings.HasPrefix(hash, "$2b$"):
		return bcrypt.CompareHashAndPassword([]byte(hash), []byte(pw)) == nil, true, nil
	case strings.HasPrefix(hash, LegacyWrappedPrefix):
		ok, _, err := verifyArgon2(ctx, hash[len(LegacyWrappedPrefix):], LegacyMD5Hash(pw, legacySalt))
		return ok, ok, err
	case strings.HasPrefix(hash, LegacyMD5Prefix):
		want := strings.ToLower(hash[len(LegacyMD5Prefix):])
		if len(want) != 32 {
			return false, false, nil
		}
		got := LegacyMD5Hash(pw, legacySalt)
		return subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1, true, nil
	}
	return false, false, nil
}

// WrapLegacyMD5 把易支付旧商户口令哈希（epaymd5$<32hex> 或不带前缀的 32 位 hex）包装成 epaywrap$ 格式。
// 输入已是 epaywrap$ 或其它格式时返回错误。
func WrapLegacyMD5(hash string) (string, error) {
	md := strings.ToLower(strings.TrimPrefix(hash, LegacyMD5Prefix))
	if len(md) != 32 || strings.Trim(md, "0123456789abcdef") != "" {
		return "", errors.New("auth: 不是易支付旧口令哈希")
	}
	h, err := HashPassword(md)
	if err != nil {
		return "", err
	}
	return LegacyWrappedPrefix + strings.TrimPrefix(h, "$"), nil
}

// LegacyMD5Hash 计算易支付旧商户口令哈希（32 位小写 hex，不含前缀）。导入器与测试使用。
func LegacyMD5Hash(pw, salt string) string {
	inner := md5Hex(pw) + md5Hex(legacyMD5Pepper+salt)
	return md5Hex(inner)
}

func md5Hex(s string) string {
	sum := md5.Sum([]byte(s))
	return hex.EncodeToString(sum[:])
}

// argonSem 限制同时进行的 argon2id 计算数（每次约占 19 MiB 内存、数十毫秒 CPU）：
// 大量并发的登录请求（多数是伪造的）只会排队，不会把内存打满或拖垮其它请求。上限为 CPU 核数（至少 2）。
var argonSem = make(chan struct{}, max(2, runtime.NumCPU()))

// argonKey 是受 argonSem 限制并发的 argon2.IDKey。排队期间 ctx 取消则放弃（不做计算），返回 ctx 的错误。
func argonKey(ctx context.Context, pw, salt []byte, time, memory uint32, threads uint8, keyLen uint32) ([]byte, error) {
	select {
	case argonSem <- struct{}{}:
	case <-ctx.Done():
		return nil, fmt.Errorf("auth: 等待口令计算名额时请求已取消：%w", ctx.Err())
	}
	defer func() { <-argonSem }()
	return argon2.IDKey(pw, salt, time, memory, threads, keyLen), nil
}

type argonParams struct {
	memory, time uint32
	threads      uint8
	salt, key    []byte
}

func parseArgon2(hash string) (*argonParams, error) {
	parts := strings.Split(strings.TrimPrefix(hash, "$"), "$")
	// argon2id, v=19, m=..,t=..,p=.., salt, key
	if len(parts) != 5 || parts[0] != "argon2id" {
		return nil, errors.New("bad format")
	}
	if v, err := strconv.Atoi(strings.TrimPrefix(parts[1], "v=")); err != nil || v != argon2.Version {
		return nil, errors.New("bad version")
	}
	p := &argonParams{}
	for _, kv := range strings.Split(parts[2], ",") {
		k, v, _ := strings.Cut(kv, "=")
		n, err := strconv.ParseUint(v, 10, 32)
		if err != nil {
			return nil, errors.New("bad param")
		}
		switch k {
		case "m":
			p.memory = uint32(n)
		case "t":
			p.time = uint32(n)
		case "p":
			if n > 255 {
				return nil, errors.New("bad param")
			}
			p.threads = uint8(n)
		}
	}
	// 防止被构造的哈希耗尽内存 / CPU
	if p.memory < 8 || p.memory > 1<<20 || p.time < 1 || p.time > 16 || p.threads < 1 || p.threads > 16 {
		return nil, errors.New("param out of range")
	}
	var err error
	if p.salt, err = base64.RawStdEncoding.DecodeString(parts[3]); err != nil || len(p.salt) < 8 {
		return nil, errors.New("bad salt")
	}
	if p.key, err = base64.RawStdEncoding.DecodeString(parts[4]); err != nil || len(p.key) < 16 || len(p.key) > 128 {
		return nil, errors.New("bad key")
	}
	return p, nil
}

func verifyArgon2(ctx context.Context, hash, pw string) (ok, needsRehash bool, err error) {
	p, perr := parseArgon2(hash)
	if perr != nil {
		return false, false, nil
	}
	got, err := argonKey(ctx, []byte(pw), p.salt, p.time, p.memory, p.threads, uint32(len(p.key)))
	if err != nil {
		return false, false, err
	}
	if subtle.ConstantTimeCompare(got, p.key) != 1 {
		return false, false, nil
	}
	outdated := p.memory != argonMemory || p.time != argonTime || p.threads != argonThreads ||
		len(p.key) != int(argonKeyLen) || !strings.HasPrefix(hash, "$")
	return true, outdated, nil
}

// dummyHash 用于账号不存在时做一次等价耗时的校验，避免通过响应时间探测账号是否存在。
var dummyHash, _ = HashPassword("goepay-dummy-password")

// DummyVerify 做一次必然失败、耗时与真实校验相当的口令校验。
func DummyVerify(pw string) {
	_, _ = VerifyPassword(dummyHash, pw, "")
}

// DummyVerifyContext 与 DummyVerify 相同，排队时响应 ctx 取消。
func DummyVerifyContext(ctx context.Context, pw string) {
	_, _, _ = VerifyPasswordContext(ctx, dummyHash, pw, "")
}
