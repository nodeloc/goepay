package sign

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"
)

// 密钥解析错误（消息可直接展示给商户/管理员）。
var (
	ErrInvalidPrivateKey = errors.New("RSA 私钥格式不正确")
	ErrInvalidPublicKey  = errors.New("RSA 公钥格式不正确")
	ErrWeakKey           = errors.New("RSA 密钥长度不足 2048 位")
	ErrKeyTooLarge       = errors.New("RSA 密钥长度超过 4096 位")
	ErrKeyExponent       = errors.New("RSA 公钥指数必须是 65537")
	ErrVerify            = errors.New("签名校验失败")
)

// 接受的 RSA 密钥参数。上限是为了挡住「超大密钥」：验签耗时随模长与公钥指数增长，
// 一把几万位、指数也巨大的公钥能让每次验签（哪怕签名是错的）耗掉近百毫秒 CPU，
// 而公钥由商户自己上传、验签发生在鉴权之前，等于一个放大倍数很高的 CPU 攻击面。
// 正常生成的密钥（OpenSSL、各语言标准库、本项目的 SDK 与 GenerateKeyPair）都是 2048~4096 位、指数 65537。
const (
	minKeyBits  = 2048
	maxKeyBits  = 4096
	keyExponent = 65537
)

// checkKey 校验 RSA 公钥参数（私钥校验它的公钥部分）。
func checkKey(pub *rsa.PublicKey) error {
	switch bits := pub.N.BitLen(); {
	case bits < minKeyBits:
		return ErrWeakKey
	case bits > maxKeyBits:
		return ErrKeyTooLarge
	}
	if pub.E != keyExponent {
		return ErrKeyExponent
	}
	return nil
}

// derBytes 从多种写法中取出 DER：
//   - 易支付协议的密钥格式：base64(DER)，无 PEM 头，可能夹带空白/换行；
//   - 完整 PEM（-----BEGIN ...-----）。
func derBytes(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, errors.New("empty key")
	}
	if strings.Contains(s, "-----BEGIN") {
		block, _ := pem.Decode([]byte(s))
		if block == nil {
			return nil, errors.New("bad pem")
		}
		return block.Bytes, nil
	}
	s = strings.Map(func(r rune) rune {
		switch r {
		case ' ', '\t', '\r', '\n':
			return -1
		}
		return r
	}, s)
	if der, err := base64.StdEncoding.DecodeString(s); err == nil {
		return der, nil
	}
	return base64.RawStdEncoding.DecodeString(strings.TrimRight(s, "="))
}

// ParsePrivateKey 解析 RSA 私钥：base64(DER) 或 PEM；PKCS#8 优先，兼容 PKCS#1。
// 只接受 2048~4096 位、公钥指数 65537 的密钥（见 checkKey）。
func ParsePrivateKey(s string) (*rsa.PrivateKey, error) {
	der, err := derBytes(s)
	if err != nil {
		return nil, ErrInvalidPrivateKey
	}
	var key *rsa.PrivateKey
	if k, err := x509.ParsePKCS8PrivateKey(der); err == nil {
		rk, ok := k.(*rsa.PrivateKey)
		if !ok {
			return nil, ErrInvalidPrivateKey
		}
		key = rk
	} else if rk, err := x509.ParsePKCS1PrivateKey(der); err == nil {
		key = rk
	} else {
		return nil, ErrInvalidPrivateKey
	}
	if err := checkKey(&key.PublicKey); err != nil {
		return nil, err
	}
	return key, nil
}

// ParsePublicKey 解析 RSA 公钥：base64(DER) 或 PEM；PKIX(SubjectPublicKeyInfo) 优先，兼容 PKCS#1。
// 只接受 2048~4096 位、公钥指数 65537 的密钥（见 checkKey）。验签用的商户公钥每次从库里读出后都经这里解析，
// 所以早先已经存进去的超大公钥同样会在这里被拒绝（表现为验签失败）。
func ParsePublicKey(s string) (*rsa.PublicKey, error) {
	der, err := derBytes(s)
	if err != nil {
		return nil, ErrInvalidPublicKey
	}
	var key *rsa.PublicKey
	if k, err := x509.ParsePKIXPublicKey(der); err == nil {
		rk, ok := k.(*rsa.PublicKey)
		if !ok {
			return nil, ErrInvalidPublicKey
		}
		key = rk
	} else if rk, err := x509.ParsePKCS1PublicKey(der); err == nil {
		key = rk
	} else {
		return nil, ErrInvalidPublicKey
	}
	if err := checkKey(key); err != nil {
		return nil, err
	}
	return key, nil
}

// NormalizePublicKey 校验公钥并转成落库格式（base64 的 PKIX DER，无 PEM 头、无换行）。
// 商户在后台粘贴带 PEM 头或 PKCS#1 的公钥时用它规整。
func NormalizePublicKey(s string) (string, error) {
	key, err := ParsePublicKey(s)
	if err != nil {
		return "", err
	}
	der, err := x509.MarshalPKIXPublicKey(key)
	if err != nil {
		return "", ErrInvalidPublicKey
	}
	return base64.StdEncoding.EncodeToString(der), nil
}

// RSASign 对待签名串做 SHA256WithRSA 签名，返回标准 base64。
func RSASign(content string, priv *rsa.PrivateKey) (string, error) {
	h := sha256.Sum256([]byte(content))
	sig, err := rsa.SignPKCS1v15(rand.Reader, priv, crypto.SHA256, h[:])
	if err != nil {
		return "", fmt.Errorf("sign: RSA 签名失败：%w", err)
	}
	return base64.StdEncoding.EncodeToString(sig), nil
}

// RSAVerify 校验 SHA256WithRSA 签名；失败统一返回 ErrVerify。
func RSAVerify(content, signB64 string, pub *rsa.PublicKey) error {
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(signB64))
	if err != nil {
		// 经 URL 传递时 + 可能被还原成空格
		sig, err = base64.StdEncoding.DecodeString(strings.ReplaceAll(strings.TrimSpace(signB64), " ", "+"))
		if err != nil {
			return ErrVerify
		}
	}
	h := sha256.Sum256([]byte(content))
	if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, h[:], sig); err != nil {
		return ErrVerify
	}
	return nil
}

// RSA 计算 V2 签名（对参数表生成待签名串后签名）。
func RSA(params map[string]string, priv *rsa.PrivateKey) (string, error) {
	return RSASign(Content(params), priv)
}

// VerifyRSA 校验 V2 签名。
func VerifyRSA(params map[string]string, pub *rsa.PublicKey, sign string) bool {
	if sign == "" || pub == nil {
		return false
	}
	return RSAVerify(Content(params), sign, pub) == nil
}

// GenerateKeyPair 生成 RSA 密钥对，返回与易支付兼容的存储格式：私钥 base64(PKCS#8 DER)、公钥 base64(PKIX DER)。
func GenerateKeyPair(bits int) (privateKey, publicKey string, err error) {
	if bits < minKeyBits {
		bits = minKeyBits
	}
	key, err := rsa.GenerateKey(rand.Reader, bits)
	if err != nil {
		return "", "", err
	}
	privDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return "", "", err
	}
	pubDER, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return "", "", err
	}
	return base64.StdEncoding.EncodeToString(privDER), base64.StdEncoding.EncodeToString(pubDER), nil
}

// ToPEM 把 base64(DER) 包装成 PEM 文本，typ 为 "PRIVATE KEY" 或 "PUBLIC KEY"（给商户下载/展示用）。
func ToPEM(b64 string, typ string) (string, error) {
	der, err := derBytes(b64)
	if err != nil {
		return "", errors.New("密钥格式不正确")
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: der})), nil
}
