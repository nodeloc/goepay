// Package secret 提供敏感字段落库用的 AES-256-GCM 加密。
//
// 密文格式：enc:v1:<base64(nonce | ciphertext+tag)>，nonce 12 字节随机。
// Open 对「未带 enc: 前缀」的输入原样返回：测试造数（testutil 直接写入明文密钥）与早期版本留下的数据依赖这一点；
// 导入器与所有写入路径都会 Seal，正常运行不会产生新的明文。
//
// 已知限制（见 docs/architecture.md 第 5 节「字段加密的边界」）：本包防的是「只拿到数据库、没有主密钥」，
// 不防能改写数据库的人——明文直通意味着可以直接放入选定的明文值；密文没有绑定表 / 列 / 行（未使用 AAD），
// 可以把一处的密文原样搬到另一处。两者都以数据库写权限为前提，收紧它们需要新的密文版本与一次全量重加密。
//
// 分层约定：store 只存取密文原值；加解密统一在 service 层用注入的 *Box 完成。
// 需要加密的字段：merchants.api_key、channels.config、*.totp_secret、wx_accounts.appsecret、sys_config 中 is_secret 的项。
package secret

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Prefix 是当前版本的密文前缀。
const Prefix = "enc:v1:"

// ErrDecrypt 表示密文损坏或主密钥不匹配（故意不区分具体原因）。
var ErrDecrypt = errors.New("secret: 解密失败（密文损坏或主密钥不匹配）")

// Box 持有主密钥，可并发使用。
type Box struct {
	aead   cipher.AEAD
	macKey []byte // 由主密钥派生，仅用于 MAC，与加密密钥隔离
}

// New 用 32 字节主密钥创建 Box。
func New(key []byte) (*Box, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("secret: 主密钥必须是 32 字节，实际 %d 字节", len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	mk := hmac.New(sha256.New, key)
	mk.Write([]byte("github.com/nodeloc/goepay/secret/mac/v1"))
	return &Box{aead: aead, macKey: mk.Sum(nil)}, nil
}

// MAC 计算带用途隔离的 HMAC-SHA256（十六进制）。用于给可猜测的标识（订单号、商户号）
// 生成不可伪造的短令牌；不同 purpose 之间互不通用。
func (b *Box) MAC(purpose, msg string) string {
	h := hmac.New(sha256.New, b.macKey)
	h.Write([]byte(purpose))
	h.Write([]byte{0})
	h.Write([]byte(msg))
	return hex.EncodeToString(h.Sum(nil))
}

// VerifyMAC 以常数时间校验 MAC 的前缀（token 可以是截断后的十六进制串，至少 16 个字符）。
func (b *Box) VerifyMAC(purpose, msg, token string) bool {
	if len(token) < 16 || len(token) > 64 {
		return false
	}
	want := b.MAC(purpose, msg)[:len(token)]
	return hmac.Equal([]byte(want), []byte(token))
}

// GenerateKey 生成一个随机主密钥并以 base64 返回（用于 GOEPAY_MASTER_KEY）。
func GenerateKey() (string, error) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(key), nil
}

// IsSealed 判断字符串是否为本包产生的密文。
func IsSealed(s string) bool { return strings.HasPrefix(s, "enc:") }

// Seal 加密明文。空串原样返回空串（表示「未设置」，避免把空值也变成密文）。
func (b *Box) Seal(plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	nonce := make([]byte, b.aead.NonceSize(), b.aead.NonceSize()+len(plain)+b.aead.Overhead())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	out := b.aead.Seal(nonce, nonce, []byte(plain), nil)
	return Prefix + base64.StdEncoding.EncodeToString(out), nil
}

// MustSeal 与 Seal 相同，但失败时 panic（仅随机数源故障时才会失败）；用于测试与初始化代码。
func (b *Box) MustSeal(plain string) string {
	s, err := b.Seal(plain)
	if err != nil {
		panic(err)
	}
	return s
}

// Open 解密。不带 enc: 前缀的输入视为明文原样返回（见包注释的已知限制）；前缀版本未知或校验失败返回 ErrDecrypt。
func (b *Box) Open(s string) (string, error) {
	if !IsSealed(s) {
		return s, nil
	}
	if !strings.HasPrefix(s, Prefix) {
		return "", ErrDecrypt
	}
	raw, err := base64.StdEncoding.DecodeString(s[len(Prefix):])
	if err != nil || len(raw) < b.aead.NonceSize()+b.aead.Overhead() {
		return "", ErrDecrypt
	}
	ns := b.aead.NonceSize()
	plain, err := b.aead.Open(nil, raw[:ns], raw[ns:], nil)
	if err != nil {
		return "", ErrDecrypt
	}
	return string(plain), nil
}

// SealJSON 把 v 序列化为 JSON 后加密（通道 config 等结构化密文用）。
func (b *Box) SealJSON(v any) (string, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return b.Seal(string(data))
}

// OpenJSON 解密并反序列化到 dst；空串视为「未设置」，dst 保持不变。
func (b *Box) OpenJSON(s string, dst any) error {
	plain, err := b.Open(s)
	if err != nil {
		return err
	}
	if plain == "" {
		return nil
	}
	if err := json.Unmarshal([]byte(plain), dst); err != nil {
		return fmt.Errorf("secret: 解密后的内容不是合法 JSON：%w", err)
	}
	return nil
}

// Mask 返回适合展示的掩码：保留首尾各 keep 个字符，中间以 **** 代替；过短则全部掩掉。
func Mask(s string, keep int) string {
	r := []rune(s)
	if len(r) == 0 {
		return ""
	}
	if keep <= 0 || len(r) <= keep*2 {
		return "****"
	}
	return string(r[:keep]) + "****" + string(r[len(r)-keep:])
}
