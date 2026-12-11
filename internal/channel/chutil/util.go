// Package chutil 是各通道插件共用的工具箱，只依赖标准库，不持有任何通道密钥：
//
//	http.go  带大小上限与错误脱敏的出站 HTTP、带客户端证书的 http.Client
//	form.go  自动提交表单、排序拼接的待签名串
//	xml.go   扁平 XML 的安全解析与生成（微信支付 V2 等）
//	keys.go  RSA 密钥 / 证书文本的宽松解析
//	fx.go    人民币与外币之间的定点汇率换算（境外通道）
//	util.go  随机串、北京时间、截断等
package chutil

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nodeloc/goepay/internal/channel"
)

// Beijing 是上游（支付宝/微信）时间字段使用的时区，固定 UTC+8，不依赖系统 tzdata。
var Beijing = time.FixedZone("CST", 8*3600)

// BaseURL 校验并返回接口基础地址：raw 为空时取 def；只允许 http/https。
func BaseURL(raw, def string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return def, nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", channel.NewError("", "接口地址必须以 http:// 或 https:// 开头")
	}
	return raw, nil
}

// Cfg 读取通道参数并去除首尾空白。
func Cfg(ch *channel.Channel, key string) string {
	if ch == nil {
		return ""
	}
	return strings.TrimSpace(ch.Config[key])
}

// NewNonce 返回一个生成 32 位十六进制随机串的函数；r 为 nil 时使用 crypto/rand。
// 测试可注入确定性的随机源。
func NewNonce(r io.Reader) func() string {
	if r == nil {
		r = rand.Reader
	}
	return func() string {
		var buf [16]byte
		if _, err := io.ReadFull(r, buf[:]); err != nil {
			// 随机源失效属于不可恢复的环境问题，绝不能退化为可预测的值。
			panic("chutil: random source failed: " + err.Error())
		}
		return hex.EncodeToString(buf[:])
	}
}

// TruncateBytes 把 s 截断到不超过 n 字节，且不切断 UTF-8 字符。
func TruncateBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// Sleep 等待 d 或直到 ctx 结束。
func Sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// ParseBeijing 解析上游返回的北京时间；格式不符时返回零值。
func ParseBeijing(layout, s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	t, err := time.ParseInLocation(layout, s, Beijing)
	if err != nil {
		return time.Time{}
	}
	return t
}

// FirstNonEmpty 返回第一个非空字符串。
func FirstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
