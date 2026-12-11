package stripe

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"testing"
	"time"
)

// Stripe Webhook 签名头。
//
// Stripe 官方文档与官方 SDK 的测试都没有固定的「secret + payload + 时间戳 → 期望 v1」向量：
// stripe-go webhook/client_test.go 使用 testSecret = "whsec_test_secret"，签名在测试运行时用 ComputeSignature 计算，
// 文档示例头（https://docs.stripe.com/webhooks#verify-manually）也没有给出对应的 secret 与 payload。
// 因此这里沿用 stripe-go 测试的输入，按官方文档与 stripe-go 的算法在测试内独立算出期望签名：
//
//   - stripe-go webhook/client.go ComputeSignature：HMAC-SHA256(key=完整的 secret 字符串（含 whsec_ 前缀），
//     message = fmt.Sprintf("%d", t.Unix()) + "." + payload)，十六进制；
//   - generateHeader：fmt.Sprintf("t=%d,%s=%s", timestamp, scheme, hex)。
//
// 出处：https://github.com/stripe/stripe-go/blob/master/webhook/client.go 、
// https://github.com/stripe/stripe-go/blob/master/webhook/client_test.go
const (
	stripeTestSecret = "whsec_test_secret"
	// stripe-go 测试载荷的形状（其中 api_version 原为 SDK 版本，这里固定一个值）。
	stripeTestPayload = "{\n  \"id\": \"evt_test_webhook\",\n  \"object\": \"event\",\n  \"api_version\": \"2024-06-20\"\n}"
)

// computeStripeSignature 按 stripe-go 的 ComputeSignature 独立实现。
func computeStripeSignature(ts time.Time, payload, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(fmt.Sprintf("%d", ts.Unix())))
	mac.Write([]byte("."))
	mac.Write([]byte(payload))
	return hex.EncodeToString(mac.Sum(nil))
}

func TestOfficialWebhookSignatureScheme(t *testing.T) {
	ts := time.Unix(12345, 0) // stripe-go 测试里固定时间戳的用例同样使用 12345
	sig := computeStripeSignature(ts, stripeTestPayload, stripeTestSecret)
	header := fmt.Sprintf("t=%d,%s=%s", ts.Unix(), "v1", sig)

	if err := verifySignature(stripeTestSecret, header, []byte(stripeTestPayload), ts); err != nil {
		t.Fatalf("按官方算法生成的签名应通过: %v", err)
	}
	cases := []struct {
		name   string
		header string
		now    time.Time
		ok     bool
	}{
		// stripe-go：签名头里多出的不可读 v1 应被忽略（Received unexpected error with an unreadable signature）。
		{"附加不可读的 v1", header + ",v1=bad_signature", ts, true},
		// 官方文档：密钥轮换期间同时带多个 v1，任意一个匹配即通过；v0 等其它方案忽略；
		// 必须接受未知条目，不能依赖条目数量与顺序（文档示例头里还有 secret= / destination= / payload= 等调试信息）。
		{"文档格式：多个 v1、v0 与调试条目", "t=12345,v1=5257a869e7ecebeda32affa62cdca3fa51cad7e77a0e56ff536d0ce8e108d8bd,v1=" + sig +
			",v0=6ffbb59b2300aae63f272406069a9788598b792a944a07aba816edb039989a39,secret=whsec_****PzVt,destination=we_test,payload=a25aefc6", ts, true},
		{"条目顺序不同", "v1=" + sig + ",t=12345", ts, true},
		// stripe-go：只有 v0 方案时视为没有有效签名（ErrNoValidSignature）。
		{"只有 v0", "t=12345,v0=" + sig, ts, false},
		{"签名不匹配", "t=12345,v1=" + computeStripeSignature(ts, stripeTestPayload, "whsec_other"), ts, false},
		{"时间戳不在签名覆盖范围内", "t=12346,v1=" + sig, time.Unix(12346, 0), false},
		// 官方默认容忍 5 分钟（stripe-go DefaultTolerance = 300 * time.Second）。
		{"超出 5 分钟容忍", header, ts.Add(5*time.Minute + time.Second), false},
		{"5 分钟以内", header, ts.Add(5 * time.Minute), true},
		// stripe-go：头格式错误（ErrInvalidHeader / ErrNotSigned）。
		{"空头", "", ts, false},
		{"缺时间戳", "v1=" + sig, ts, false},
		{"t= 为空", "t=", ts, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := verifySignature(stripeTestSecret, tc.header, []byte(stripeTestPayload), tc.now)
			if (err == nil) != tc.ok {
				t.Fatalf("err = %v, want ok=%v", err, tc.ok)
			}
		})
	}
	if err := verifySignature(stripeTestSecret, header, []byte(stripeTestPayload+" "), ts); err == nil {
		t.Fatal("请求体改动后应验签失败")
	}
}
