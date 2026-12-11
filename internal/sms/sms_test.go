package sms

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// 阿里云官方文档「RPC 签名机制」给出的示例：AccessKeySecret 为 testSecret 时签名应为 zJDF+Lrzhj/ThnlvIToysFRq6t4=。
// （示例值均为文档里公开的占位数据，不是真实密钥。）
func TestAliyunSignOfficialVector(t *testing.T) {
	params := map[string]string{
		"AccessKeyId":      "testId",
		"Action":           "SendSms",
		"Format":           "XML",
		"OutId":            "123",
		"PhoneNumbers":     "15300000001",
		"RegionId":         "cn-hangzhou",
		"SignName":         "阿里云短信测试专用",
		"SignatureMethod":  "HMAC-SHA1",
		"SignatureNonce":   "45e25e9b-0a6f-4070-8c85-2956eda1b466",
		"SignatureVersion": "1.0",
		"TemplateCode":     "SMS_71390007",
		"TemplateParam":    `{"customer":"test"}`,
		"Timestamp":        "2017-07-12T02:42:19Z",
		"Version":          "2017-05-25",
	}
	if got := aliyunSign(http.MethodGet, params, "testSecret"); got != "zJDF+Lrzhj/ThnlvIToysFRq6t4=" {
		t.Fatalf("签名与官方示例不一致：%s", got)
	}
	// Signature 自身不参与签名
	params["Signature"] = "whatever"
	if got := aliyunSign(http.MethodGet, params, "testSecret"); got != "zJDF+Lrzhj/ThnlvIToysFRq6t4=" {
		t.Fatalf("Signature 参数不应参与签名：%s", got)
	}
}

func TestPercentEncode(t *testing.T) {
	for in, want := range map[string]string{
		"a b":   "a%20b",
		"a+b":   "a%2Bb",
		"a*b":   "a%2Ab",
		"a~b":   "a~b",
		"a/b=c": "a%2Fb%3Dc",
		"中":     "%E4%B8%AD",
		"-_.":   "-_.",
	} {
		if got := percentEncode(in); got != want {
			t.Errorf("percentEncode(%q)=%q，期望 %q", in, got, want)
		}
	}
}

// 腾讯云官方文档「签名方法 v3」的示例（CVM DescribeInstances，时间戳 1551113065）。
// 文档里的密钥是打了星号的占位串，这里原样使用；期望值为文档给出的签名。
func TestTC3OfficialVector(t *testing.T) {
	// 文档示例的请求体里中文是转义形式（反斜杠 u 加四位十六进制），这里用字符串拼接保持字面量不被工具改写
	payload := `{"Limit": 1, "Filters": [{"Values": ["` + "\\u672a\\u547d\\u540d" + `"], "Name": "instance-name"}]}`
	if got := sha256Hex([]byte(payload)); got != "35e9c5b0e3ae67532d3c9f17ead6c90222632e5b1ff7f6e89887f1398934f064" {
		t.Fatalf("请求体摘要与官方示例不一致：%s", got)
	}
	auth := tc3Authorization("AKIDz8krbsJ5yKBZQpn74WFkmLPx3*******", "Gu5t9xGARNpq86cd98joQYCN3*******",
		"cvm", "cvm.tencentcloudapi.com", "DescribeInstances", []byte(payload), 1551113065)
	want := "TC3-HMAC-SHA256 Credential=AKIDz8krbsJ5yKBZQpn74WFkmLPx3*******/2019-02-25/cvm/tc3_request, " +
		"SignedHeaders=content-type;host;x-tc-action, " +
		"Signature=be4f67d323c78ab9acb7395e43c0dbcf822a9cfac32fea2449a7bc7726b770a3"
	if auth != want {
		t.Fatalf("Authorization 与官方示例不一致：\n得到 %s\n期望 %s", auth, want)
	}
}

func fixedConfig(endpoint string) Config {
	return Config{
		KeyID: "test-key-id", Secret: "test-key-secret", AppID: "1400000000", Endpoint: endpoint,
		Now:   func() time.Time { return time.Unix(1700000000, 0) },
		Nonce: func() string { return "fixed-nonce" },
	}
}

var testMsg = Message{Phone: "13800000001", SignName: "示例支付", TemplateID: "SMS_100001", Params: []Param{{"code", "246810"}}}

func TestAliyunSend(t *testing.T) {
	var form url.Values
	reply := `{"Code":"OK","Message":"OK","RequestId":"REQ-1","BizId":"BIZ-1"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
			t.Errorf("请求方法或类型不正确：%s %s", r.Method, r.Header.Get("Content-Type"))
		}
		_ = r.ParseForm()
		form = r.PostForm
		_, _ = io.WriteString(w, reply)
	}))
	defer srv.Close()
	p, ok := Get("aliyun")
	if !ok {
		t.Fatal("未注册 aliyun")
	}
	res, err := p.Send(context.Background(), srv.Client(), fixedConfig(srv.URL), testMsg)
	if err != nil || res.RequestID != "BIZ-1" {
		t.Fatalf("发送失败：%v %+v", err, res)
	}
	want := map[string]string{
		"AccessKeyId": "test-key-id", "Action": "SendSms", "Format": "JSON", "PhoneNumbers": "13800000001",
		"RegionId": "cn-hangzhou", "SignName": "示例支付", "SignatureMethod": "HMAC-SHA1", "SignatureNonce": "fixed-nonce",
		"SignatureVersion": "1.0", "TemplateCode": "SMS_100001", "TemplateParam": `{"code":"246810"}`,
		"Timestamp": "2023-11-14T22:13:20Z", "Version": "2017-05-25",
	}
	for k, v := range want {
		if form.Get(k) != v {
			t.Errorf("参数 %s=%q，期望 %q", k, form.Get(k), v)
		}
	}
	// 服务端按同一算法重算签名
	got := map[string]string{}
	for k := range form {
		got[k] = form.Get(k)
	}
	if sig := aliyunSign(http.MethodPost, got, "test-key-secret"); sig != form.Get("Signature") || sig == "" {
		t.Fatalf("签名校验失败：%q vs %q", sig, form.Get("Signature"))
	}
	if strings.Contains(form.Encode(), "test-key-secret") {
		t.Fatal("请求里不应出现密钥明文")
	}

	// 业务失败
	reply = `{"Code":"isv.BUSINESS_LIMIT_CONTROL","Message":"触发分钟级流控","RequestId":"REQ-2"}`
	_, err = p.Send(context.Background(), srv.Client(), fixedConfig(srv.URL), testMsg)
	var se *Error
	if !errors.As(err, &se) || se.Code != "isv.BUSINESS_LIMIT_CONTROL" {
		t.Fatalf("应返回服务商错误：%v", err)
	}
	// 响应不可识别
	reply = `<html>bad gateway</html>`
	if _, err = p.Send(context.Background(), srv.Client(), fixedConfig(srv.URL), testMsg); !errors.As(err, &se) {
		t.Fatalf("不可识别的响应应视为失败：%v", err)
	}
}

func TestTencentSend(t *testing.T) {
	var (
		hdr  http.Header
		host string
		body []byte
	)
	reply := `{"Response":{"SendStatusSet":[{"SerialNo":"SN-1","PhoneNumber":"+8613800000001","Fee":1,"Code":"Ok","Message":"send success"}],"RequestId":"REQ-1"}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hdr, host = r.Header.Clone(), r.Host
		body, _ = io.ReadAll(r.Body)
		_, _ = io.WriteString(w, reply)
	}))
	defer srv.Close()
	p, _ := Get("tencent")
	cfg := fixedConfig(srv.URL)
	res, err := p.Send(context.Background(), srv.Client(), cfg, testMsg)
	if err != nil || res.RequestID != "SN-1" {
		t.Fatalf("发送失败：%v %+v", err, res)
	}
	var sent struct {
		PhoneNumberSet   []string
		SmsSdkAppId      string //nolint:revive // 与接口字段名一致
		SignName         string
		TemplateId       string //nolint:revive
		TemplateParamSet []string
	}
	if err := json.Unmarshal(body, &sent); err != nil {
		t.Fatal(err)
	}
	if len(sent.PhoneNumberSet) != 1 || sent.PhoneNumberSet[0] != "+8613800000001" || sent.SmsSdkAppId != "1400000000" ||
		sent.SignName != "示例支付" || sent.TemplateId != "SMS_100001" || len(sent.TemplateParamSet) != 1 || sent.TemplateParamSet[0] != "246810" {
		t.Fatalf("请求体不正确：%s", body)
	}
	if hdr.Get("X-TC-Action") != "SendSms" || hdr.Get("X-TC-Version") != "2021-01-11" || hdr.Get("X-TC-Timestamp") != "1700000000" ||
		hdr.Get("X-TC-Region") != "ap-guangzhou" || hdr.Get("Content-Type") != tencentCT {
		t.Fatalf("公共请求头不正确：%v", hdr)
	}
	// 服务端按同一算法、用收到的 Host 与请求体重算
	want := tc3Authorization("test-key-id", "test-key-secret", "sms", host, "SendSms", body, 1700000000)
	if hdr.Get("Authorization") != want {
		t.Fatalf("Authorization 校验失败：\n%s\n%s", hdr.Get("Authorization"), want)
	}
	if strings.Contains(hdr.Get("Authorization"), "test-key-secret") {
		t.Fatal("Authorization 不应包含密钥明文")
	}

	var se *Error
	reply = `{"Response":{"Error":{"Code":"AuthFailure.SignatureFailure","Message":"签名错误"},"RequestId":"REQ-2"}}`
	if _, err = p.Send(context.Background(), srv.Client(), cfg, testMsg); !errors.As(err, &se) || se.Code != "AuthFailure.SignatureFailure" {
		t.Fatalf("应返回接口级错误：%v", err)
	}
	reply = `{"Response":{"SendStatusSet":[{"Code":"LimitExceeded.PhoneNumberDailyLimit","Message":"超过日上限"}],"RequestId":"REQ-3"}}`
	if _, err = p.Send(context.Background(), srv.Client(), cfg, testMsg); !errors.As(err, &se) || se.Code != "LimitExceeded.PhoneNumberDailyLimit" {
		t.Fatalf("应返回单号码发送错误：%v", err)
	}
	cfg.AppID = ""
	if _, err = p.Send(context.Background(), srv.Client(), cfg, testMsg); !errors.As(err, &se) {
		t.Fatalf("缺少 SdkAppId 应报错：%v", err)
	}
}

func TestSmsBaoSend(t *testing.T) {
	var q url.Values
	reply := "0"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q = r.URL.Query()
		_, _ = io.WriteString(w, reply)
	}))
	defer srv.Close()
	p, _ := Get("smsbao")
	msg := Message{Phone: "13800000001", SignName: "示例支付", TemplateID: "您的验证码是{code}，5 分钟内有效。", Params: []Param{{"code", "246810"}}}
	cfg := fixedConfig(srv.URL + "/sms")
	if _, err := p.Send(context.Background(), srv.Client(), cfg, msg); err != nil {
		t.Fatalf("发送失败：%v", err)
	}
	if q.Get("u") != "test-key-id" || q.Get("p") != smsbaoPassword("test-key-secret") || len(q.Get("p")) != 32 {
		t.Fatalf("账号参数不正确：%v", q)
	}
	if q.Get("m") != "13800000001" || q.Get("c") != "【示例支付】您的验证码是246810，5 分钟内有效。" {
		t.Fatalf("号码或正文不正确：%v", q)
	}
	// ApiKey（32 位十六进制）原样使用
	cfg.Secret = "0123456789abcdef0123456789abcdef"
	if _, err := p.Send(context.Background(), srv.Client(), cfg, msg); err != nil || q.Get("p") != cfg.Secret {
		t.Fatalf("ApiKey 应原样传递：%v %v", err, q.Get("p"))
	}
	var se *Error
	reply = "41"
	if _, err := p.Send(context.Background(), srv.Client(), cfg, msg); !errors.As(err, &se) || se.Code != "41" || se.Msg != "余额不足" {
		t.Fatalf("应返回余额不足：%v", err)
	}
	reply = "<html>error page</html>"
	if _, err := p.Send(context.Background(), srv.Client(), cfg, msg); !errors.As(err, &se) || se.Code != "" {
		t.Fatalf("不可识别的响应应视为失败：%v", err)
	}
}

func TestSmsBaoPassword(t *testing.T) {
	// MD5("123456") 的公开值
	if got := smsbaoPassword("123456"); got != "e10adc3949ba59abbe56e057f20f883e" {
		t.Fatalf("密码摘要不正确：%s", got)
	}
}

func TestValidateAndErrorsHideSecrets(t *testing.T) {
	for _, name := range []string{"aliyun", "tencent", "smsbao"} {
		p, ok := Get(name)
		if !ok {
			t.Fatalf("未注册 %s", name)
		}
		if _, err := p.Send(context.Background(), nil, Config{}, testMsg); err == nil {
			t.Errorf("%s：未配置密钥应报错", name)
		}
		bad := testMsg
		bad.Phone = "12345"
		if _, err := p.Send(context.Background(), nil, fixedConfig("http://127.0.0.1:1"), bad); err == nil {
			t.Errorf("%s：手机号非法应报错", name)
		}
		// 连接失败：错误信息里不得出现地址与密钥
		cfg := fixedConfig("http://127.0.0.1:1/secret-path")
		_, err := p.Send(context.Background(), &http.Client{Timeout: 2 * time.Second}, cfg, func() Message {
			m := testMsg
			if name == "smsbao" {
				m.TemplateID = "验证码{code}"
			}
			return m
		}())
		if err == nil {
			t.Fatalf("%s：连接失败应报错", name)
		}
		if s := err.Error(); strings.Contains(s, "secret-path") || strings.Contains(s, "test-key-secret") || strings.Contains(s, "p=") {
			t.Errorf("%s：错误信息泄露了地址或密钥：%s", name, s)
		}
	}
	if len(List()) < 3 {
		t.Fatalf("应至少注册三个服务商：%v", List())
	}
	for _, p := range []string{"13800000001", "19900000000"} {
		if !ValidPhone(p) {
			t.Errorf("%s 应为合法手机号", p)
		}
	}
	for _, p := range []string{"", "1380000000", "23800000001", "12800000001", "1380000000a", "+8613800000001"} {
		if ValidPhone(p) {
			t.Errorf("%s 不应为合法手机号", p)
		}
	}
}
