package sms

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// 腾讯云短信（API 3.0，SendSms，Version 2021-01-11，签名方法 TC3-HMAC-SHA256）。
//
// 签名算法（官方文档「签名方法 v3」）：
//  1. 规范请求串 = 方法 \n URI \n 查询串 \n 规范头部 \n 参与签名的头部列表 \n Hex(SHA256(请求体))；
//     本实现参与签名的头部为 content-type、host、x-tc-action（值小写）；
//  2. 待签名串 = "TC3-HMAC-SHA256" \n 时间戳 \n 日期/服务/tc3_request \n Hex(SHA256(规范请求串))；
//  3. 派生密钥：HMAC("TC3"+SecretKey, 日期) → HMAC(·, 服务) → HMAC(·, "tc3_request")；
//  4. Signature = Hex(HMAC(派生密钥, 待签名串))，放入 Authorization 头。

const (
	tencentEndpoint = "https://sms.tencentcloudapi.com/"
	tencentService  = "sms"
	tencentAction   = "SendSms"
	tencentVersion  = "2021-01-11"
	tencentCT       = "application/json; charset=utf-8"
)

type tencent struct{}

func init() { Register(tencent{}) }

func (tencent) Info() Info {
	return Info{
		Name: "tencent", Title: "腾讯云短信", KeyIDLabel: "SecretId", SecretLabel: "SecretKey", NeedAppID: true,
		RegionNote:   "地域，默认 ap-guangzhou",
		TemplateNote: "模板 ID（纯数字），模板只含一个变量 {1}（验证码）",
	}
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func hmacSHA256(key []byte, msg string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(msg))
	return mac.Sum(nil)
}

// tc3Authorization 计算 Authorization 头的值。host 为请求的主机名，action 为接口名（内部转小写参与签名）。
func tc3Authorization(secretID, secretKey, service, host, action string, payload []byte, ts int64) string {
	date := time.Unix(ts, 0).UTC().Format("2006-01-02")
	signedHeaders := "content-type;host;x-tc-action"
	canonicalHeaders := "content-type:" + tencentCT + "\nhost:" + host + "\nx-tc-action:" + strings.ToLower(action) + "\n"
	canonicalRequest := "POST\n/\n\n" + canonicalHeaders + "\n" + signedHeaders + "\n" + sha256Hex(payload)
	scope := date + "/" + service + "/tc3_request"
	stringToSign := "TC3-HMAC-SHA256\n" + strconv.FormatInt(ts, 10) + "\n" + scope + "\n" + sha256Hex([]byte(canonicalRequest))
	key := hmacSHA256([]byte("TC3"+secretKey), date)
	key = hmacSHA256(key, service)
	key = hmacSHA256(key, "tc3_request")
	signature := hex.EncodeToString(hmacSHA256(key, stringToSign))
	return "TC3-HMAC-SHA256 Credential=" + secretID + "/" + scope + ", SignedHeaders=" + signedHeaders + ", Signature=" + signature
}

func (tencent) Send(ctx context.Context, client *http.Client, cfg Config, msg Message) (*Result, error) {
	if err := validate(cfg, msg); err != nil {
		return nil, err
	}
	if cfg.AppID == "" {
		return nil, &Error{Msg: "未配置腾讯云短信的 SdkAppId"}
	}
	if msg.SignName == "" {
		return nil, &Error{Msg: "未配置短信签名"}
	}
	region := cfg.Region
	if region == "" {
		region = "ap-guangzhou"
	}
	values := make([]string, 0, len(msg.Params))
	for _, p := range msg.Params {
		values = append(values, p.Value)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(map[string]any{
		"PhoneNumberSet":   []string{"+86" + msg.Phone},
		"SmsSdkAppId":      cfg.AppID,
		"SignName":         msg.SignName,
		"TemplateId":       msg.TemplateID,
		"TemplateParamSet": values,
	}); err != nil {
		return nil, err
	}
	payload := bytes.TrimRight(buf.Bytes(), "\n")

	endpoint := cfg.endpoint(tencentEndpoint)
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" {
		return nil, &Error{Msg: "短信接口地址不合法"}
	}
	ts := cfg.now().Unix()
	req, err := newRequest(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", tencentCT)
	req.Header.Set("X-TC-Action", tencentAction)
	req.Header.Set("X-TC-Version", tencentVersion)
	req.Header.Set("X-TC-Timestamp", strconv.FormatInt(ts, 10))
	req.Header.Set("X-TC-Region", region)
	req.Header.Set("Authorization", tc3Authorization(cfg.KeyID, cfg.Secret, tencentService, u.Host, tencentAction, payload, ts))

	_, body, err := do(client, req)
	if err != nil {
		return nil, err
	}
	var out struct {
		Response struct {
			Error *struct {
				Code    string `json:"Code"`
				Message string `json:"Message"`
			} `json:"Error"`
			SendStatusSet []struct {
				SerialNo string `json:"SerialNo"`
				Code     string `json:"Code"`
				Message  string `json:"Message"`
			} `json:"SendStatusSet"`
			RequestID string `json:"RequestId"`
		} `json:"Response"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, &Error{Msg: "腾讯云短信返回了无法识别的响应"}
	}
	if e := out.Response.Error; e != nil {
		return nil, &Error{Code: e.Code, Msg: e.Message}
	}
	if len(out.Response.SendStatusSet) == 0 {
		return nil, &Error{Msg: "腾讯云短信返回了无法识别的响应"}
	}
	st := out.Response.SendStatusSet[0]
	if !strings.EqualFold(st.Code, "Ok") {
		return nil, &Error{Code: st.Code, Msg: st.Message}
	}
	id := st.SerialNo
	if id == "" {
		id = out.Response.RequestID
	}
	return &Result{RequestID: id}, nil
}
