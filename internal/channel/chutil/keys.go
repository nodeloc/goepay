package chutil

import (
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"math/big"
	"regexp"
	"strings"
)

// maxRSABits 是接受的最大 RSA 模长。上游（支付宝、微信等）的密钥与证书都在 2048~4096 位之间；
// 子通道的密钥由商户自己填写，超大的密钥会让每次签名 / 验签耗掉大量 CPU。
const maxRSABits = 4096

var errRSATooLarge = errors.New("RSA 密钥长度超过 4096 位")

func rsaSizeOK(n *big.Int) bool { return n != nil && n.BitLen() <= maxRSABits }

var (
	pemHeaderRe = regexp.MustCompile(`-----[A-Z0-9 ]+-----`)
	spaceRe     = regexp.MustCompile(`\s+`)
)

// DecodeKeyText 把后台粘贴的密钥文本还原为 DER。
// 兼容：带或不带 PEM 头尾、正文带或不带换行、整段粘成一行、Windows 换行、缺失 base64 填充。
func DecodeKeyText(s string) ([]byte, error) {
	s = pemHeaderRe.ReplaceAllString(s, "")
	s = spaceRe.ReplaceAllString(s, "")
	if s == "" {
		return nil, errors.New("密钥为空")
	}
	der, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		der, err = base64.RawStdEncoding.DecodeString(strings.TrimRight(s, "="))
	}
	if err != nil {
		return nil, errors.New("密钥不是合法的 base64")
	}
	return der, nil
}

// ParseRSAPrivateKey 解析 RSA 私钥文本，兼容 PKCS#8 与 PKCS#1（不看 PEM 头里写的类型，只看内容）。
func ParseRSAPrivateKey(s string) (*rsa.PrivateKey, error) {
	der, err := DecodeKeyText(s)
	if err != nil {
		return nil, err
	}
	if k, err := x509.ParsePKCS8PrivateKey(der); err == nil {
		if rk, ok := k.(*rsa.PrivateKey); ok {
			if !rsaSizeOK(rk.N) {
				return nil, errRSATooLarge
			}
			return rk, nil
		}
		return nil, errors.New("不是 RSA 私钥")
	}
	rk, err := x509.ParsePKCS1PrivateKey(der)
	if err != nil {
		return nil, errors.New("私钥格式不正确")
	}
	if !rsaSizeOK(rk.N) {
		return nil, errRSATooLarge
	}
	return rk, nil
}

// ParseRSAPublicKey 解析 RSA 公钥文本，兼容 PKIX(SPKI) 与 PKCS#1；误粘贴成证书时取证书里的公钥。
func ParseRSAPublicKey(s string) (*rsa.PublicKey, error) {
	if strings.Contains(s, "BEGIN CERTIFICATE") {
		return RSAPublicKeyFromCert(s)
	}
	der, err := DecodeKeyText(s)
	if err != nil {
		return nil, err
	}
	if k, err := x509.ParsePKIXPublicKey(der); err == nil {
		if rk, ok := k.(*rsa.PublicKey); ok {
			if !rsaSizeOK(rk.N) {
				return nil, errRSATooLarge
			}
			return rk, nil
		}
		return nil, errors.New("不是 RSA 公钥")
	}
	rk, err := x509.ParsePKCS1PublicKey(der)
	if err != nil {
		return nil, errors.New("公钥格式不正确")
	}
	if !rsaSizeOK(rk.N) {
		return nil, errRSATooLarge
	}
	return rk, nil
}

// PEMCertificates 取出文本中全部证书的 DER（忽略证书前后的其它内容）。
func PEMCertificates(s string) [][]byte {
	rest := []byte(strings.ReplaceAll(s, "\r\n", "\n"))
	var out [][]byte
	for {
		var blk *pem.Block
		blk, rest = pem.Decode(rest)
		if blk == nil {
			return out
		}
		if blk.Type == "CERTIFICATE" {
			out = append(out, blk.Bytes)
		}
	}
}

// RSAPublicKeyFromCert 从证书文本（取第一张）中提取 RSA 公钥。
func RSAPublicKeyFromCert(s string) (*rsa.PublicKey, error) {
	ders := PEMCertificates(s)
	if len(ders) == 0 {
		return nil, errors.New("未找到证书")
	}
	c, err := x509.ParseCertificate(ders[0])
	if err != nil {
		return nil, errors.New("证书格式不正确")
	}
	rk, ok := c.PublicKey.(*rsa.PublicKey)
	if !ok {
		return nil, errors.New("不是 RSA 证书")
	}
	if !rsaSizeOK(rk.N) {
		return nil, errRSATooLarge
	}
	return rk, nil
}
