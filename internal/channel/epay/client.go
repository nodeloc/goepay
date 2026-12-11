package epay

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
)

// config 是一次调用内解析出的通道参数，用完即弃。
type config struct {
	apiURL string // 以 / 结尾
	pid    string
	key    string
}

func (p *Plugin) loadConfig(ch *channel.Channel) (*config, error) {
	if ch == nil {
		return nil, channel.NewError("", "通道参数缺失")
	}
	c := &config{pid: chutil.Cfg(ch, "pid"), key: chutil.Cfg(ch, "key")}
	raw := chutil.Cfg(ch, "apiurl")
	switch {
	case raw == "":
		return nil, channel.NewError("", "接口地址不能为空")
	case c.pid == "":
		return nil, channel.NewError("", "商户ID不能为空")
	case c.key == "":
		return nil, channel.NewError("", "商户密钥不能为空")
	}
	base, err := chutil.BaseURL(raw, "")
	if err != nil {
		return nil, err
	}
	// 查单与退款接口把商户密钥明文放在请求里，查单响应也没有签名：只能靠 TLS 保证机密与完整。
	// 非生产环境（Deps.AllowInsecureHTTP）才放行 http，便于对接本地模拟上游。
	if !p.deps.AllowInsecureHTTP && !strings.HasPrefix(strings.ToLower(base), "https://") {
		return nil, channel.NewError("", "接口地址必须使用 https://")
	}
	c.apiURL = strings.TrimRight(base, "/") + "/"
	return c, nil
}

// signMD5 计算 V1 签名：按 key 升序，剔除 sign、sign_type 与空值，以 k=v 用 & 连接，
// 末尾直接拼接商户密钥后取 MD5（小写十六进制）。
func signMD5(params map[string]string, key string) string {
	s := chutil.SignString(params, func(k, v string) bool {
		return k == "sign" || k == "sign_type" || v == ""
	})
	sum := md5.Sum([]byte(s + key))
	return hex.EncodeToString(sum[:])
}

// sanitizeValue 去掉会破坏「k=v&」拼接边界的字符。
//
// V1 的待签名串不做转义：若某个被签名的值里含有 "&k=v"，同一个签名就能对应另一种参数切分，
// 攻击者可借此把一笔真实付款的签名重新切分成另一笔订单的「支付成功」通知。
// 因此凡是由商户或买家决定内容、又会被上游原样带回并签名的字段（目前只有 name），
// 发给上游前都要剔除 & 与 =（只影响发给上游的副本，平台自己的订单数据保持原样）。
func sanitizeValue(v string) string {
	if !strings.ContainsAny(v, "&=") {
		return v
	}
	return strings.Map(func(r rune) rune {
		if r == '&' || r == '=' {
			return ' '
		}
		return r
	}, v)
}

// verifyMD5 以常数时间校验签名。
func verifyMD5(params map[string]string, key string) bool {
	got := params["sign"]
	if got == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(strings.ToLower(got)), []byte(signMD5(params, key))) == 1
}

// signed 返回补上 sign / sign_type 的表单。
func signed(params map[string]string, key string) url.Values {
	v := url.Values{}
	for k, val := range params {
		if val != "" {
			v.Set(k, val)
		}
	}
	v.Set("sign", signMD5(params, key))
	v.Set("sign_type", "MD5")
	return v
}

// errNotJSON 表示上游返回的不是协议约定的 JSON 对象（多半是接口不存在或网关错误页）。
var errNotJSON = errors.New("上游返回的不是 JSON")

// result 是上游返回的 JSON 对象。各家实现对数字/字符串的使用并不统一，统一按文本读取。
type result map[string]any

func (r result) str(key string) string {
	switch v := r[key].(type) {
	case string:
		return v
	case json.Number:
		return v.String()
	case bool:
		if v {
			return "1"
		}
		return "0"
	}
	return ""
}

func decodeJSON(body []byte) (result, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var r result
	if err := dec.Decode(&r); err != nil || r == nil {
		return nil, errNotJSON
	}
	// 协议约定每个应答都有 code 字段；没有它说明对方不是易支付接口。
	if _, ok := r["code"]; !ok {
		return nil, errNotJSON
	}
	return r, nil
}

// request 调用上游接口并解析 JSON。form 为 nil 时用 GET。
// 返回的 status 供调用方区分「接口不存在」。错误信息不包含 URL（查单接口的密钥在 query 里）。
func (p *Plugin) request(ctx context.Context, rawURL string, form url.Values) (status int, r result, err error) {
	var body []byte
	if form == nil {
		status, body, err = chutil.Get(ctx, p.deps.HTTP, rawURL)
	} else {
		status, body, err = chutil.PostForm(ctx, p.deps.HTTP, rawURL, form)
	}
	if err != nil {
		return status, nil, err
	}
	r, err = decodeJSON(body)
	if err != nil {
		return status, nil, err
	}
	if status >= http.StatusInternalServerError {
		return status, nil, &chutil.NetError{Err: errors.New("上游接口返回 HTTP 5xx")}
	}
	return status, r, nil
}
