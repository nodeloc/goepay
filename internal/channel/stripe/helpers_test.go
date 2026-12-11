package stripe

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
)

// 测试用的虚构密钥。
const (
	testSecretKey     = "sk_test_FakeKeyForUnitTests0000000001"
	testWebhookSecret = "whsec_FakeWebhookSecretForUnitTests01"
	testTradeNo       = "2026121110000000001"
	testReturnURL     = "https://pay.example.com/pay/return/2026121110000000001"
)

var fixedNow = time.Date(2026, 12, 11, 2, 0, 0, 0, time.UTC) // Unix 1796954400

// stripeCall 是假上游收到的一次请求。
type stripeCall struct {
	Method  string
	Path    string
	Query   url.Values
	Form    url.Values
	Auth    string
	IdemKey string
	CType   string
}

// fakeStripe 是模拟的 Stripe 接口：校验 Bearer 密钥，按「方法 + 路径」分发。
type fakeStripe struct {
	t        testing.TB
	srv      *httptest.Server
	mu       sync.Mutex
	calls    []stripeCall
	handlers map[string]func(c stripeCall) (int, string)
	delay    time.Duration
}

func newFakeStripe(t testing.TB) *fakeStripe {
	f := &fakeStripe{t: t, handlers: map[string]func(stripeCall) (int, string){}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

// on 注册处理函数，key 形如 "POST /v1/refunds"。
func (f *fakeStripe) on(key string, h func(c stripeCall) (int, string)) { f.handlers[key] = h }

// reply 注册固定应答。
func (f *fakeStripe) reply(key string, status int, body string) {
	f.on(key, func(stripeCall) (int, string) { return status, body })
}

func (f *fakeStripe) serve(w http.ResponseWriter, r *http.Request) {
	if f.delay > 0 {
		select {
		case <-time.After(f.delay):
		case <-r.Context().Done():
			return
		}
	}
	raw, _ := io.ReadAll(r.Body)
	form, err := url.ParseQuery(string(raw))
	if err != nil {
		f.t.Errorf("请求体不是合法的表单: %v", err)
	}
	c := stripeCall{
		Method: r.Method, Path: r.URL.Path, Query: r.URL.Query(), Form: form,
		Auth: r.Header.Get("Authorization"), IdemKey: r.Header.Get("Idempotency-Key"), CType: r.Header.Get("Content-Type"),
	}
	f.mu.Lock()
	f.calls = append(f.calls, c)
	h := f.handlers[r.Method+" "+r.URL.Path]
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if c.Auth != "Bearer "+testSecretKey {
		// 模拟真实上游：鉴权失败的提示里带有密钥片段。
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, `{"error":{"type":"invalid_request_error","message":"Invalid API Key provided: `+strings.TrimPrefix(c.Auth, "Bearer ")+`"}}`)
		return
	}
	status, body := http.StatusNotFound, `{"error":{"type":"invalid_request_error","code":"resource_missing","message":"No such resource"}}`
	if h != nil {
		status, body = h(c)
	}
	w.WriteHeader(status)
	io.WriteString(w, body)
}

// paths 返回按顺序收到的「方法 路径」，逗号分隔。
func (f *fakeStripe) paths() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.calls))
	for i, c := range f.calls {
		out[i] = c.Method + " " + c.Path
	}
	return strings.Join(out, ",")
}

func (f *fakeStripe) call(i int) stripeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	if i < 0 {
		i += len(f.calls)
	}
	if i < 0 || i >= len(f.calls) {
		f.t.Fatalf("没有第 %d 次请求（共 %d 次）", i, len(f.calls))
	}
	return f.calls[i]
}

func (f *fakeStripe) last() stripeCall { return f.call(-1) }

// syncBuffer 收集日志输出，供断言「日志里没有密钥」。
type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func newPlugin(client *http.Client) *Plugin {
	return New(channel.Deps{
		HTTP:   client,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now:    func() time.Time { return fixedNow },
	})
}

// testChannel 返回一个 Stripe 通道；kv 为追加 / 覆盖的通道参数。
func testChannel(apiBase, payType string, kv ...string) *channel.Channel {
	ch := &channel.Channel{
		ID: 7, Plugin: "stripe", PayType: payType,
		Config: map[string]string{
			"secret_key": testSecretKey, "webhook_secret": testWebhookSecret, "api_base": apiBase,
		},
	}
	for i := 0; i+1 < len(kv); i += 2 {
		ch.Config[kv[i]] = kv[i+1]
	}
	return ch
}

func testOrder() *channel.Order {
	return &channel.Order{
		TradeNo:   testTradeNo,
		Name:      "VIP会员 <1&2>",
		Amount:    1230,
		ClientIP:  "203.0.113.9",
		CreatedAt: fixedNow,
		ExpireAt:  fixedNow.Add(30 * time.Minute),
	}
}

func payRequest(ch *channel.Channel) *channel.PayRequest {
	return &channel.PayRequest{
		Channel: ch, Order: testOrder(), Method: channel.MethodWeb, Device: channel.DevicePC,
		NotifyURL: "https://pay.example.com/pay/notify/" + testTradeNo,
		ReturnURL: testReturnURL,
		SiteURL:   "https://pay.example.com/",
	}
}

// signHeader 用测试内独立的实现生成 Stripe-Signature 头：HMAC-SHA256(secret, "<t>.<body>")。
func signHeader(secret string, ts time.Time, body []byte) string {
	t := strconv.FormatInt(ts.Unix(), 10)
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(t + "." + string(body)))
	return "t=" + t + ",v1=" + hex.EncodeToString(m.Sum(nil))
}

// notifyRequest 生成一份带合法签名的 Webhook 请求。
func notifyRequest(ch *channel.Channel, body string) *channel.NotifyRequest {
	h := http.Header{}
	h.Set("Stripe-Signature", signHeader(testWebhookSecret, fixedNow, []byte(body)))
	return &channel.NotifyRequest{Channel: ch, Method: http.MethodPost, Header: h, Body: []byte(body)}
}

// sessionJSON 生成一个 Checkout Session 对象；extra 为追加的顶层字段（原样拼接的 JSON 片段）。
func sessionJSON(id, status, payStatus string, amount int64, currency, extra string) string {
	s := `{"id":"` + id + `","object":"checkout.session","mode":"payment","status":"` + status + `","payment_status":"` + payStatus +
		`","client_reference_id":"` + testTradeNo + `","metadata":{"trade_no":"` + testTradeNo + `"},"amount_total":` +
		strconv.FormatInt(amount, 10) + `,"currency":"` + currency + `"`
	if extra != "" {
		s += "," + extra
	}
	return s + "}"
}

// eventJSON 生成一个 Webhook 事件。
func eventJSON(typ, object string) string {
	return `{"id":"evt_test_0001","object":"event","type":"` + typ + `","created":` + strconv.FormatInt(fixedNow.Unix()-3, 10) +
		`,"data":{"object":` + object + `}}`
}

func stripeErr(typ, code, msg string) string {
	return `{"error":{"type":"` + typ + `","code":"` + code + `","message":"` + msg + `"}}`
}

func jsonUnmarshal(s string, out any) error { return json.Unmarshal([]byte(s), out) }
