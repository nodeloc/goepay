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
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/nodeloc/goepay/internal/channel"
)

// Beijing 是上游（支付宝/微信）时间字段使用的时区，固定 UTC+8，不依赖系统 tzdata。
var Beijing = time.FixedZone("CST", 8*3600)

// requireHTTPS 为 true 时，BaseURL 拒绝 http:// 的地址覆盖（见 RequireHTTPS）。
var requireHTTPS atomic.Bool

// RequireHTTPS 设置是否要求通道参数里填写的接口 / 网关地址必须使用 https。
// 插件注册时按运行环境调用一次（plugins.RegisterAll：生产环境要求，开发 / 测试环境不要求，便于对接本地模拟上游）；
// 没有调用过时不要求（只构造单个插件的单元测试）。
//
// 这些地址上跑的是带密钥、带签名的支付请求，响应也常常只靠 TLS 保证真实性：明文 http 会把它们暴露给链路上的任何人。
func RequireHTTPS(on bool) { requireHTTPS.Store(on) }

// BaseURL 校验并返回接口基础地址：raw 为空时取 def（插件内置的官方地址，不做校验）。
// 填写的地址只允许 http/https、必须带主机名、不能带用户名密码（user:pass@host 既容易把请求伪装成发往别的主机，
// 也会把凭据带进日志）；RequireHTTPS(true) 之后只允许 https。
func BaseURL(raw, def string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return def, nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return "", channel.NewError("", "接口地址必须以 http:// 或 https:// 开头")
	}
	if u.User != nil {
		return "", channel.NewError("", "接口地址不能包含用户名或密码")
	}
	if u.Scheme != "https" && requireHTTPS.Load() {
		return "", channel.NewError("", "接口地址必须使用 https://")
	}
	return raw, nil
}

// NoRedirect 返回 c 的一个不跟随重定向的副本（共享底层连接）：收到 3xx 时把它原样交给调用方。
// 通道插件的出站请求都用它——支付接口不会用重定向应答，而跟随重定向会把带密钥、带签名的请求
// 重放到上游（或被篡改的上游）指定的任意地址。
func NoRedirect(c *http.Client) *http.Client {
	if c == nil {
		c = &http.Client{Timeout: 15 * time.Second}
	}
	cp := *c
	cp.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &cp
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
