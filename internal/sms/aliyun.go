package sms

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // 阿里云 RPC 签名 V1 规定使用 HMAC-SHA1
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"sort"
	"strings"
)

// 阿里云短信（dysmsapi，RPC 风格接口，签名版本 1.0）。
//
// 签名算法（官方文档「RPC 签名机制」）：
//  1. 全部请求参数（不含 Signature）按参数名字典序排序，名与值分别做 RFC 3986 百分号编码后用 = 连接，再用 & 连接；
//  2. 待签名串 = HTTP 方法 + "&" + 编码("/") + "&" + 编码(第 1 步的结果)；
//  3. Signature = Base64(HMAC-SHA1(AccessKeySecret + "&", 待签名串))。

const aliyunEndpoint = "https://dysmsapi.aliyuncs.com/"

type aliyun struct{}

func init() { Register(aliyun{}) }

func (aliyun) Info() Info {
	return Info{
		Name: "aliyun", Title: "阿里云短信", KeyIDLabel: "AccessKey ID", SecretLabel: "AccessKey Secret",
		RegionNote:   "地域 ID，默认 cn-hangzhou",
		TemplateNote: "模板 CODE（如 SMS_123456789），模板变量名为 code",
	}
}

// percentEncode 按 RFC 3986 编码：除字母、数字、- _ . ~ 外全部转成 %XX，空格为 %20。
func percentEncode(s string) string {
	return strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
}

// aliyunSign 计算 RPC 签名。
func aliyunSign(method string, params map[string]string, secret string) string {
	keys := make([]string, 0, len(params))
	for k := range params {
		if k != "Signature" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var b strings.Builder
	for i, k := range keys {
		if i > 0 {
			b.WriteByte('&')
		}
		b.WriteString(percentEncode(k))
		b.WriteByte('=')
		b.WriteString(percentEncode(params[k]))
	}
	stringToSign := method + "&" + percentEncode("/") + "&" + percentEncode(b.String())
	mac := hmac.New(sha1.New, []byte(secret+"&"))
	mac.Write([]byte(stringToSign))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

// paramsJSON 把模板变量序列化成 JSON 对象（保持给定顺序，不转义中文与 HTML 字符）。
func paramsJSON(ps []Param) string {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, p := range ps {
		if i > 0 {
			b.WriteByte(',')
		}
		b.Write(jsonString(p.Name))
		b.WriteByte(':')
		b.Write(jsonString(p.Value))
	}
	b.WriteByte('}')
	return b.String()
}

func jsonString(s string) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return bytes.TrimRight(b.Bytes(), "\n")
}

func randomHex(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		panic(err) // 随机数源故障：无法安全继续
	}
	return hex.EncodeToString(buf)
}

func (c Config) nonce() string {
	if c.Nonce != nil {
		return c.Nonce()
	}
	return randomHex(16)
}

func (aliyun) Send(ctx context.Context, client *http.Client, cfg Config, msg Message) (*Result, error) {
	if err := validate(cfg, msg); err != nil {
		return nil, err
	}
	if msg.SignName == "" {
		return nil, &Error{Msg: "未配置短信签名"}
	}
	region := cfg.Region
	if region == "" {
		region = "cn-hangzhou"
	}
	params := map[string]string{
		"AccessKeyId":      cfg.KeyID,
		"Action":           "SendSms",
		"Format":           "JSON",
		"PhoneNumbers":     msg.Phone,
		"RegionId":         region,
		"SignName":         msg.SignName,
		"SignatureMethod":  "HMAC-SHA1",
		"SignatureNonce":   cfg.nonce(),
		"SignatureVersion": "1.0",
		"TemplateCode":     msg.TemplateID,
		"Timestamp":        cfg.now().UTC().Format("2006-01-02T15:04:05Z"),
		"Version":          "2017-05-25",
	}
	if len(msg.Params) > 0 {
		params["TemplateParam"] = paramsJSON(msg.Params)
	}
	params["Signature"] = aliyunSign(http.MethodPost, params, cfg.Secret)

	form := url.Values{}
	for k, v := range params {
		form.Set(k, v)
	}
	req, err := newRequest(ctx, http.MethodPost, cfg.endpoint(aliyunEndpoint), strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	_, body, err := do(client, req)
	if err != nil {
		return nil, err
	}
	// 业务失败时 HTTP 状态码可能是 4xx，统一以响应体里的 Code 为准
	var out struct {
		Code      string `json:"Code"`
		Message   string `json:"Message"`
		RequestID string `json:"RequestId"`
		BizID     string `json:"BizId"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.Code == "" {
		return nil, &Error{Msg: "阿里云短信返回了无法识别的响应"}
	}
	if out.Code != "OK" {
		return nil, &Error{Code: out.Code, Msg: out.Message}
	}
	id := out.BizID
	if id == "" {
		id = out.RequestID
	}
	return &Result{RequestID: id}, nil
}
