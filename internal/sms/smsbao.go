package sms

import (
	"context"
	"crypto/md5" //nolint:gosec // 短信宝协议规定密码以 MD5 传输
	"encoding/hex"
	"net/http"
	"net/url"
	"strings"
)

// 短信宝（HTTP GET 接口）。没有模板库与请求签名：
//
//	GET /sms?u=用户名&p=MD5(密码)&m=手机号&c=URL编码(【签名】正文)
//
// 响应体为纯文本状态码，0 表示成功。密钥一栏也可以直接填写后台生成的 ApiKey（32 位十六进制时原样使用，不再做 MD5）。
// 由于密码摘要出现在请求地址里，本实现默认走 HTTPS，且任何错误信息都不带地址。

const smsbaoEndpoint = "https://api.smsbao.com/sms"

var smsbaoStatus = map[string]string{
	"-1": "参数不全",
	"-2": "服务器空间不支持",
	"30": "账号或密码错误",
	"40": "账号不存在",
	"41": "余额不足",
	"42": "账户已过期",
	"43": "IP 地址受限",
	"50": "内容含有敏感词",
	"51": "手机号码不正确",
}

type smsbao struct{}

func init() { Register(smsbao{}) }

func (smsbao) Info() Info {
	return Info{
		Name: "smsbao", Title: "短信宝", KeyIDLabel: "用户名", SecretLabel: "密码或 ApiKey",
		TemplateNote: "短信正文，用 {code} 表示验证码，例如：您的验证码是{code}，5 分钟内有效。",
	}
}

// smsbaoPassword 返回接口参数 p：ApiKey（32 位十六进制）原样使用，否则取密码的 MD5。
func smsbaoPassword(secret string) string {
	if len(secret) == 32 && strings.Trim(strings.ToLower(secret), "0123456789abcdef") == "" {
		return secret
	}
	sum := md5.Sum([]byte(secret)) //nolint:gosec
	return hex.EncodeToString(sum[:])
}

// smsbaoContent 生成短信正文：【签名】+ 模板里的 {变量} 替换为实际值。
func smsbaoContent(msg Message) string {
	text := msg.TemplateID
	for _, p := range msg.Params {
		text = strings.ReplaceAll(text, "{"+p.Name+"}", p.Value)
	}
	if msg.SignName != "" {
		text = "【" + msg.SignName + "】" + text
	}
	return text
}

func (smsbao) Send(ctx context.Context, client *http.Client, cfg Config, msg Message) (*Result, error) {
	if err := validate(cfg, msg); err != nil {
		return nil, err
	}
	q := url.Values{}
	q.Set("u", cfg.KeyID)
	q.Set("p", smsbaoPassword(cfg.Secret))
	q.Set("m", msg.Phone)
	q.Set("c", smsbaoContent(msg))
	endpoint := cfg.endpoint(smsbaoEndpoint)
	sep := "?"
	if strings.Contains(endpoint, "?") {
		sep = "&"
	}
	req, err := newRequest(ctx, http.MethodGet, endpoint+sep+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	status, body, err := do(client, req)
	if err != nil {
		return nil, err
	}
	code := strings.TrimSpace(string(body))
	if status == http.StatusOK && code == "0" {
		return &Result{}, nil
	}
	if text, ok := smsbaoStatus[code]; ok {
		return nil, &Error{Code: code, Msg: text}
	}
	if len(code) > 16 || code == "" {
		return nil, &Error{Msg: "短信宝返回了无法识别的响应"}
	}
	return nil, &Error{Code: code, Msg: "短信宝返回错误码 " + code}
}
