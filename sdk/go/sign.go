// Package goepay 是 GoePay 商户接口的 Go SDK（兼容易支付协议的 V1 MD5 / V2 RSA 接口）。只依赖标准库。
//
// 签名规则（V1、V2 共用）：
//
//  1. 去掉 sign、sign_type、值为空字符串的参数，以及数组型参数（键名带 [）；
//  2. 按键名的字节序升序；
//  3. 以 k=v 用 & 连接，值保持原样，不做 URL 编码。
//
// V1：md5(待签名串 + 商户密钥) 的小写十六进制。V2：SHA256withRSA（PKCS#1 v1.5），标准 Base64。
package goepay

import (
	"bytes"
	"crypto"
	"crypto/md5"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
)

// Params 是一组接口参数（协议里的字段名 → 值）。金额等一律是字符串。
type Params map[string]string

// SignContent 生成待签名串。
func SignContent(p Params) string {
	keys := make([]string, 0, len(p))
	for k, v := range p {
		if v == "" || k == "sign" || k == "sign_type" || strings.IndexByte(k, '[') >= 0 {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for i, k := range keys {
		if i > 0 {
			b.WriteByte('&')
		}
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(p[k])
	}
	return b.String()
}

// MD5Sign 计算 V1 签名。
func MD5Sign(p Params, key string) string {
	sum := md5.Sum([]byte(SignContent(p) + key))
	return hex.EncodeToString(sum[:])
}

// MD5Verify 校验 V1 签名（常数时间比较）。签名取自 p["sign"]，协议约定为 32 位小写十六进制。
func MD5Verify(p Params, key string) bool {
	got := p["sign"]
	if len(got) != 32 || key == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(MD5Sign(p, key)), []byte(got)) == 1
}

// 密钥解析错误。错误信息里不包含密钥内容。
var (
	ErrInvalidPrivateKey = errors.New("goepay: RSA 私钥格式不正确，需要 Base64 编码的 PKCS#8 DER 或 PEM")
	ErrInvalidPublicKey  = errors.New("goepay: RSA 公钥格式不正确，需要 Base64 编码的 X.509 DER 或 PEM")
)

func derBytes(s string) ([]byte, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, false
	}
	if strings.Contains(s, "-----BEGIN") {
		block, _ := pem.Decode([]byte(s))
		if block == nil {
			return nil, false
		}
		return block.Bytes, true
	}
	s = strings.Join(strings.Fields(s), "")
	der, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return nil, false
	}
	return der, true
}

// ParsePrivateKey 解析商户 RSA 私钥：Base64 编码的 PKCS#8 DER（商户中心给出的格式）或 PEM；兼容 PKCS#1。
func ParsePrivateKey(s string) (*rsa.PrivateKey, error) {
	der, ok := derBytes(s)
	if !ok {
		return nil, ErrInvalidPrivateKey
	}
	if k, err := x509.ParsePKCS8PrivateKey(der); err == nil {
		if rk, ok := k.(*rsa.PrivateKey); ok {
			return rk, nil
		}
		return nil, ErrInvalidPrivateKey
	}
	if rk, err := x509.ParsePKCS1PrivateKey(der); err == nil {
		return rk, nil
	}
	return nil, ErrInvalidPrivateKey
}

// ParsePublicKey 解析平台公钥：Base64 编码的 X.509（SubjectPublicKeyInfo）DER 或 PEM；兼容 PKCS#1。
func ParsePublicKey(s string) (*rsa.PublicKey, error) {
	der, ok := derBytes(s)
	if !ok {
		return nil, ErrInvalidPublicKey
	}
	if k, err := x509.ParsePKIXPublicKey(der); err == nil {
		if rk, ok := k.(*rsa.PublicKey); ok {
			return rk, nil
		}
		return nil, ErrInvalidPublicKey
	}
	if rk, err := x509.ParsePKCS1PublicKey(der); err == nil {
		return rk, nil
	}
	return nil, ErrInvalidPublicKey
}

// RSASign 计算 V2 签名：用商户私钥对待签名串做 SHA256withRSA，返回 Base64。
func RSASign(p Params, priv *rsa.PrivateKey) (string, error) {
	if priv == nil {
		return "", ErrInvalidPrivateKey
	}
	digest := sha256.Sum256([]byte(SignContent(p)))
	sig, err := rsa.SignPKCS1v15(rand.Reader, priv, crypto.SHA256, digest[:])
	if err != nil {
		return "", fmt.Errorf("goepay: RSA 签名失败：%w", err)
	}
	return base64.StdEncoding.EncodeToString(sig), nil
}

// RSAVerify 用平台公钥校验平台的通知或响应。签名取自 p["sign"]。
func RSAVerify(p Params, pub *rsa.PublicKey) bool {
	sig := strings.TrimSpace(p["sign"])
	if sig == "" || pub == nil {
		return false
	}
	// 经 URL 传递时 Base64 里的 + 可能被还原成空格
	raw, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(sig, " ", "+"))
	if err != nil {
		return false
	}
	digest := sha256.Sum256([]byte(SignContent(p)))
	return rsa.VerifyPKCS1v15(pub, crypto.SHA256, digest[:], raw) == nil
}

// ParamsFromValues 把查询参数或表单转成参数表：同名参数取最后一个。
// 处理通知时这样用：goepay.ParamsFromValues(r.URL.Query())。
func ParamsFromValues(v url.Values) Params {
	out := make(Params, len(v))
	for k, vals := range v {
		if len(vals) > 0 {
			out[k] = vals[len(vals)-1]
		}
	}
	return out
}

// ParamsFromQuery 解析查询串（不带开头的 ?）。
func ParamsFromQuery(query string) (Params, error) {
	v, err := url.ParseQuery(strings.TrimPrefix(query, "?"))
	if err != nil {
		return nil, err
	}
	return ParamsFromValues(v), nil
}

// Result 是接口返回的 JSON 对象。数字以 json.Number 保存（保留原文），用 Str / Int / List 读取。
type Result map[string]any

// Str 返回字段的文本：字符串原样，数字取其字面量，其余（null、数组、对象、不存在）为空串。
func (r Result) Str(key string) string {
	switch v := r[key].(type) {
	case string:
		return v
	case json.Number:
		return v.String()
	}
	return ""
}

// Int 返回整数字段；字段不存在或不是整数时 ok 为 false。
func (r Result) Int(key string) (n int64, ok bool) {
	if v, isNum := r[key].(json.Number); isNum {
		if i, err := v.Int64(); err == nil {
			return i, true
		}
	}
	return 0, false
}

// List 返回数组字段里的对象（例如订单列表的 data）。
func (r Result) List(key string) []Result {
	arr, _ := r[key].([]any)
	out := make([]Result, 0, len(arr))
	for _, it := range arr {
		if m, ok := it.(map[string]any); ok {
			out = append(out, Result(m))
		}
	}
	return out
}

// ParseResponse 解析接口返回的 JSON，并取出参与签名的字段：顶层的字符串与数字（数字取 JSON 里的原文），
// null、数组、对象、布尔不参与。
func ParseResponse(body []byte) (Result, Params, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return nil, nil, err
	}
	if m == nil {
		return nil, nil, errors.New("goepay: 响应不是 JSON 对象")
	}
	p := make(Params, len(m))
	for k, v := range m {
		switch t := v.(type) {
		case string:
			p[k] = t
		case json.Number:
			p[k] = t.String()
		}
	}
	return Result(m), p, nil
}

// VerifyResponse 校验一份 V2 成功响应的平台签名。
func VerifyResponse(body []byte, platformPublicKey *rsa.PublicKey) bool {
	_, p, err := ParseResponse(body)
	if err != nil || p["sign_type"] != "RSA" {
		return false
	}
	return RSAVerify(p, platformPublicKey)
}
