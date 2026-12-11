// Package sign 实现兼容易支付协议的商户接口签名：待签名串、MD5（V1）与 RSA-SHA256（V2）。
//
// 待签名串规则（与易支付的 PHP 实现行为一致，见 testdata 中的对照向量）：
//   - 剔除 sign、sign_type 两个参数；
//   - 剔除「空值」：仅指空字符串（PHP 的 null 或 ”）。字符串 "0"、"0.00"、单个空格都不是空值，必须参与签名；
//   - 剔除数组型参数（PHP 中 a[]=1、a[k]=1 会被解析为数组）；
//   - 其余参数按 key 的字节序（ASCII）升序，以 k=v 形式用 & 连接，值不做 URL 编码；
//   - 全部参数都被剔除时待签名串为空串。
//
// MD5：小写 hex( md5(待签名串 + 商户 key) )。RSA：SHA256WithRSA（PKCS#1 v1.5），签名结果标准 base64。
// 验签一律常数时间比较。
//
// 已知差异：PHP 的 ksort 对「纯数字 key」按数值排序（"9" 在 "10" 前），本实现统一按字节序；
// 接口参数名不会是纯数字，实际无影响。
package sign

import (
	"crypto/md5"
	"crypto/subtle"
	"encoding/hex"
	"net/url"
	"sort"
	"strings"
)

// 签名类型（sign_type 参数取值）。
const (
	TypeMD5 = "MD5"
	TypeRSA = "RSA"
)

// Content 生成待签名串。
func Content(params map[string]string) string {
	keys := make([]string, 0, len(params))
	n := 0
	for k, v := range params {
		if skip(k, v) {
			continue
		}
		keys = append(keys, k)
		n += len(k) + len(v) + 2
	}
	if len(keys) == 0 {
		return ""
	}
	sort.Strings(keys)
	var b strings.Builder
	b.Grow(n)
	for i, k := range keys {
		if i > 0 {
			b.WriteByte('&')
		}
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(params[k])
	}
	return b.String()
}

func skip(k, v string) bool {
	return v == "" || k == "sign" || k == "sign_type" || strings.IndexByte(k, '[') >= 0
}

// FromValues 把表单/查询参数转换为签名用的参数表，行为对齐 PHP 的 $_GET/$_POST：
// 同名参数取最后一个；带 [ 的 key（PHP 会解析成数组）被丢弃。
func FromValues(v url.Values) map[string]string {
	out := make(map[string]string, len(v))
	for k, vals := range v {
		if len(vals) == 0 || strings.IndexByte(k, '[') >= 0 {
			continue
		}
		out[k] = vals[len(vals)-1]
	}
	return out
}

// ContentValues 是 Content(FromValues(v)) 的简写。
func ContentValues(v url.Values) string { return Content(FromValues(v)) }

// MD5 计算 V1 签名：md5(待签名串 + key) 的小写十六进制。
func MD5(params map[string]string, key string) string {
	return md5Hex(Content(params) + key)
}

// VerifyMD5 校验 V1 签名（常数时间比较）。协议约定签名为小写 hex，大写签名不被接受。
func VerifyMD5(params map[string]string, key, sign string) bool {
	if len(sign) != 32 || key == "" {
		return false
	}
	want := MD5(params, key)
	return subtle.ConstantTimeCompare([]byte(want), []byte(sign)) == 1
}

func md5Hex(s string) string {
	sum := md5.Sum([]byte(s))
	return hex.EncodeToString(sum[:])
}
