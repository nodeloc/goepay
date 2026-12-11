package paypal

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
)

// 测试凭证均为虚构值。
const (
	testClientID  = "AbTestClientId00000000000000000000000000000000000001"
	testSecret    = "EtestClientSecret-never-real-0000000000000000000001"
	testWebhookID = "WH-TEST0000000000001"
	testOrderID   = "5O190127TN364715T"
	testCaptureID = "3C679366HH908993F"
	testTradeNo   = "2026121110000000001"
	testReturnURL = "https://pay.example.com/pay/return/2026121110000000001"
	notFoundBody  = `{"name":"RESOURCE_NOT_FOUND","message":"The specified resource does not exist.","details":[{"issue":"INVALID_RESOURCE_ID","description":"Specified resource ID does not exist."}]}`
)

var fixedNow = time.Date(2026, 12, 11, 2, 0, 0, 0, time.UTC)

// clock 是可拨动的测试时钟。
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// ppServer 是模拟的 PayPal：签发 access token、校验 Bearer token、按「方法 路径」分发业务接口。
type ppServer struct {
	t            testing.TB
	srv          *httptest.Server
	mu           sync.Mutex
	creds        map[string]string // client_id → client_secret
	issued       map[string]bool   // 仍然有效的 access token
	everIssued   []string
	tokenCalls   int
	tokenTTL     int
	tokenDelay   time.Duration
	rejectAll    bool // 业务接口一律返回 401
	unauthorized int
	calls        []ppCall
	handlers     map[string]func(c ppCall) (int, string)
	delay        time.Duration // 业务接口的响应延迟
}

type ppCall struct {
	Key    string // "METHOD /path"
	Header http.Header
	Body   []byte
	JSON   map[string]any
}

func newPPServer(t testing.TB) *ppServer {
	s := &ppServer{
		t:        t,
		creds:    map[string]string{testClientID: testSecret},
		issued:   map[string]bool{},
		tokenTTL: 32400,
		handlers: map[string]func(ppCall) (int, string){},
	}
	s.srv = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *ppServer) on(key string, h func(c ppCall) (int, string)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.handlers[key] = h
}

// reply 注册一个固定应答。
func (s *ppServer) reply(key string, status int, body string) {
	s.on(key, func(ppCall) (int, string) { return status, body })
}

func (s *ppServer) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	w.Header().Set("Content-Type", "application/json")
	if r.URL.Path == "/v1/oauth2/token" {
		s.serveToken(w, r, body)
		return
	}
	tok, isBearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	s.mu.Lock()
	if !isBearer || !s.issued[tok] || s.rejectAll {
		s.unauthorized++
		s.mu.Unlock()
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, `{"name":"AUTHENTICATION_FAILURE","message":"Authentication failed due to invalid authentication credentials or a missing Authorization header."}`)
		return
	}
	call := ppCall{Key: r.Method + " " + r.URL.Path, Header: r.Header.Clone(), Body: body}
	_ = json.Unmarshal(body, &call.JSON)
	s.calls = append(s.calls, call)
	h := s.handlers[call.Key]
	delay := s.delay
	s.mu.Unlock()
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
			return
		}
	}
	status, resp := http.StatusNotFound, notFoundBody
	if h != nil {
		status, resp = h(call)
	}
	w.WriteHeader(status)
	io.WriteString(w, resp)
}

func (s *ppServer) serveToken(w http.ResponseWriter, r *http.Request, body []byte) {
	s.mu.Lock()
	s.tokenCalls++
	n := s.tokenCalls
	delay := s.tokenDelay
	s.mu.Unlock()
	if delay > 0 {
		time.Sleep(delay)
	}
	form, _ := url.ParseQuery(string(body))
	if r.Method != http.MethodPost || form.Get("grant_type") != "client_credentials" ||
		!strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
		s.t.Errorf("取 token 的请求格式不正确: %s %q", r.Method, body)
	}
	id, secret, ok := r.BasicAuth()
	s.mu.Lock()
	defer s.mu.Unlock()
	if want, known := s.creds[id]; !ok || !known || want != secret {
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, `{"error":"invalid_client","error_description":"Client Authentication failed"}`)
		return
	}
	tok := fmt.Sprintf("A21AAtest-access-token-%04d", n)
	s.issued[tok] = true
	s.everIssued = append(s.everIssued, tok)
	fmt.Fprintf(w, `{"scope":"https://uri.example.com/services/payments","access_token":"%s","token_type":"Bearer","app_id":"APP-TEST","expires_in":%d}`, tok, s.tokenTTL)
}

// revoke 让已签发的 token 全部失效（模拟上游提前作废）。
func (s *ppServer) revoke() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.issued = map[string]bool{}
}

func (s *ppServer) stats() (tokenCalls, unauthorized int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tokenCalls, s.unauthorized
}

// keys 返回收到的业务请求（不含取 token），以逗号连接。
func (s *ppServer) keys() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, len(s.calls))
	for i, c := range s.calls {
		out[i] = c.Key
	}
	return strings.Join(out, ",")
}

func (s *ppServer) all() []ppCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]ppCall(nil), s.calls...)
}

func (s *ppServer) last() ppCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.calls) == 0 {
		s.t.Fatalf("服务端没有收到任何业务请求")
	}
	return s.calls[len(s.calls)-1]
}

// secrets 返回不允许出现在错误文本里的敏感内容：Client Secret 与所有签发过的 token。
func (s *ppServer) secrets() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string{testSecret, "Bearer", "Basic"}, s.everIssued...)
}

func assertNoLeak(t *testing.T, s *ppServer, err error) {
	t.Helper()
	if err == nil {
		return
	}
	for _, secret := range s.secrets() {
		if strings.Contains(err.Error(), secret) {
			t.Errorf("错误信息泄露了敏感内容 %q: %v", secret, err)
		}
	}
}

func newPlugin(client *http.Client) (*Plugin, *clock) {
	ck := &clock{t: fixedNow}
	return New(channel.Deps{
		HTTP:   client,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now:    ck.Now,
	}), ck
}

// testChannel 返回一条指向模拟上游的通道；kv 为追加 / 覆盖的参数。
func testChannel(apiBase string, kv ...string) *channel.Channel {
	ch := &channel.Channel{
		ID: 7, Plugin: "paypal", PayType: "paypal",
		Config: map[string]string{
			"client_id": testClientID, "client_secret": testSecret, "mode": "sandbox",
			"currency": "USD", "webhook_id": testWebhookID, "api_base": apiBase,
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

// captureBody 生成一笔扣款的 JSON。
func captureBody(id, status, value, currency, customID string) string {
	return fmt.Sprintf(`{"id":%q,"status":%q,"amount":{"currency_code":%q,"value":%q},"custom_id":%q,"invoice_id":%q,`+
		`"final_capture":true,"create_time":"2026-12-11T02:00:05Z","update_time":"2026-12-11T02:00:07Z"}`,
		id, status, currency, value, customID, customID)
}

// orderBody 生成一个订单的 JSON；captures 为空表示尚未扣款。
func orderBody(id, status string, captures ...string) string {
	payments := ""
	if len(captures) > 0 {
		payments = `,"payments":{"captures":[` + strings.Join(captures, ",") + `]}`
	}
	return fmt.Sprintf(`{"id":%q,"status":%q,"intent":"CAPTURE",`+
		`"payer":{"email_address":"buyer@example.com","payer_id":"QYR5Z8XDVJNXQ"},`+
		`"purchase_units":[{"reference_id":"default","custom_id":%q,"invoice_id":%q,`+
		`"amount":{"currency_code":"USD","value":"12.30"}%s}],`+
		`"links":[{"href":"https://api.example.com/v2/checkout/orders/%s","rel":"self","method":"GET"}]}`,
		id, status, testTradeNo, testTradeNo, payments, id)
}

// completedOrder 是「已扣款 12.30 美元」的订单。
func completedOrder() string {
	return orderBody(testOrderID, "COMPLETED", captureBody(testCaptureID, "COMPLETED", "12.30", "USD", testTradeNo))
}

func issueBody(status int, issue, desc string) (int, string) {
	return status, fmt.Sprintf(`{"name":"UNPROCESSABLE_ENTITY","message":"The requested action could not be performed.","debug_id":"f0a1b2c3d4e5","details":[{"issue":%q,"description":%q}]}`, issue, desc)
}

// webhookHeaders 是一份完整的 Webhook 签名请求头。
func webhookHeaders() http.Header {
	h := http.Header{}
	h.Set("Paypal-Transmission-Id", "69cd13f0-d67a-11e5-baa3-778b53f4ae55")
	h.Set("Paypal-Transmission-Time", "2026-12-11T02:00:08Z")
	h.Set("Paypal-Transmission-Sig", "dGVzdC1zaWduYXR1cmUtbm90LXJlYWw=")
	h.Set("Paypal-Cert-Url", "https://api.example.com/v1/notifications/certs/CERT-TEST")
	h.Set("Paypal-Auth-Algo", "SHA256withRSA")
	return h
}

// trustEvent 让模拟的验签接口只认可 authentic 这一份事件原文：
// 请求里的 webhook_event 必须与它逐字节一致，且各签名字段、webhook_id 与期望值相同，才返回 SUCCESS。
func (s *ppServer) trustEvent(authentic []byte) {
	want := webhookHeaders()
	s.on("POST /v1/notifications/verify-webhook-signature", func(c ppCall) (int, string) {
		var got struct {
			AuthAlgo         string `json:"auth_algo"`
			CertURL          string `json:"cert_url"`
			TransmissionID   string `json:"transmission_id"`
			TransmissionSig  string `json:"transmission_sig"`
			TransmissionTime string `json:"transmission_time"`
			WebhookID        string `json:"webhook_id"`
		}
		if err := json.Unmarshal(c.Body, &got); err != nil {
			s.t.Errorf("验签请求不是合法 JSON: %v", err)
		}
		ok := bytes.HasSuffix(c.Body, append(append([]byte(`,"webhook_event":`), authentic...), '}')) &&
			got.AuthAlgo == want.Get("Paypal-Auth-Algo") && got.CertURL == want.Get("Paypal-Cert-Url") &&
			got.TransmissionID == want.Get("Paypal-Transmission-Id") && got.TransmissionSig == want.Get("Paypal-Transmission-Sig") &&
			got.TransmissionTime == want.Get("Paypal-Transmission-Time") && got.WebhookID == testWebhookID
		if ok {
			return http.StatusOK, `{"verification_status":"SUCCESS"}`
		}
		return http.StatusOK, `{"verification_status":"FAILURE"}`
	})
}

// eventBody 生成一份 Webhook 事件。刻意带上缩进、非 ASCII 字符与 < > &：
// 这些内容一旦被重新序列化就会变样，用来确认插件转发的是原文。
func eventBody(eventType, resource string) []byte {
	return []byte("{\n  \"id\": \"WH-2WR32451HC0233532-67976317FL4543714\",\n  \"event_version\": \"1.0\",\n" +
		"  \"create_time\" : \"2026-12-11T02:00:08.000Z\",\n  \"resource_type\": \"capture\",\n" +
		"  \"event_type\": \"" + eventType + "\",\n" +
		"  \"summary\": \"Payment completed for $ 12.30 USD <b>测试</b> & more\",\n" +
		"  \"resource\": " + resource + "\n}\n")
}
