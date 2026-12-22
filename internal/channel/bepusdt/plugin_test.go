package bepusdt

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
)

const (
	testToken   = "0123456789ABCDEF0123456789ABCDEF"
	testTradeNo = "2026121310000000001"
	testTradeID = "Zk3pQ9wLx2VbN7mTaa"
	testWallet  = "TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t"
)

// refSign 是测试用的参考签名实现，与插件的实现相互独立：按 BEpusdt 的做法把 JSON 解成 map[string]any
// （数字为 float64），剔除 signature 与空值，按键排序后以 %v 输出每个值。
func refSign(t testing.TB, raw []byte, token string) string {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("参考签名：报文不是 JSON 对象：%v", err)
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		if k != "signature" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		if v := m[k]; v != nil && v != "" {
			parts = append(parts, fmt.Sprintf("%s=%v", k, v))
		}
	}
	sum := md5.Sum([]byte(strings.Join(parts, "&") + token))
	return hex.EncodeToString(sum[:])
}

// gateway 是模拟的 BEpusdt。
type gateway struct {
	t   testing.TB
	srv *httptest.Server
	mu  sync.Mutex

	calls  []gwCall
	create func(req map[string]any) string // 返回完整应答；nil 时返回一笔等待支付的交易
	trades map[string]string               // trade_id → /api/v1/pay/info 的 data（JSON）；没有则 order not found
	cancel string                          // cancel-transaction 的应答；空则成功
	raw    func(w http.ResponseWriter)     // 非 nil 时接管全部应答
}

type gwCall struct {
	Path string
	Body map[string]any
	Raw  []byte
}

func newGateway(t testing.TB) *gateway {
	g := &gateway{t: t, trades: map[string]string{}}
	g.srv = httptest.NewTLSServer(http.HandlerFunc(g.serve))
	t.Cleanup(g.srv.Close)
	return g
}

func (g *gateway) serve(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	g.mu.Lock()
	g.calls = append(g.calls, gwCall{Path: r.URL.Path, Body: body, Raw: raw})
	g.mu.Unlock()
	if g.raw != nil {
		g.raw(w)
		return
	}
	if r.Method != http.MethodPost || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		g.t.Errorf("%s：应为 JSON POST，实际 %s %q", r.URL.Path, r.Method, r.Header.Get("Content-Type"))
	}
	fail := func(msg string) { fmt.Fprintf(w, `{"status_code":400,"message":%q}`, msg) }
	signed := func() bool {
		if sig, _ := body["signature"].(string); sig == "" || sig != refSign(g.t, raw, testToken) {
			fail("签名错误")
			return false
		}
		return true
	}
	switch r.URL.Path {
	case "/api/v1/order/create-transaction":
		if !signed() {
			return
		}
		if g.create != nil {
			io.WriteString(w, g.create(body))
			return
		}
		io.WriteString(w, tradeResp(g.srv.URL, "1"))
	case "/api/v1/order/cancel-transaction":
		if !signed() {
			return
		}
		if g.cancel != "" {
			io.WriteString(w, g.cancel)
			return
		}
		fmt.Fprintf(w, `{"status_code":200,"message":"success","data":{"trade_id":%q},"request_id":""}`, body["trade_id"])
	case "/api/v1/pay/info":
		id, _ := body["trade_id"].(string)
		data, ok := g.trades[id]
		if !ok {
			fail("order not found")
			return
		}
		fmt.Fprintf(w, `{"status_code":200,"message":"success","data":%s,"request_id":""}`, data)
	default:
		http.NotFound(w, r)
	}
}

// tradeResp 是创建交易的成功应答（字段类型与 BEpusdt 一致：金额是字符串，状态是数字）。
func tradeResp(base, status string) string {
	return fmt.Sprintf(`{"status_code":200,"message":"success","data":{"fiat":"CNY","trade_type":"usdt.trc20",`+
		`"trade_id":%q,"order_id":%q,"status":%s,"amount":"12.3","actual_amount":"1.71","token":%q,`+
		`"expiration_time":1199,"payment_url":"%s/pay/checkout/%s"},"request_id":""}`,
		testTradeID, testTradeNo, status, testWallet, base, testTradeID)
}

// infoData 是查询订单返回的 data。
func infoData(orderID, status, money string) string {
	return fmt.Sprintf(`{"trade_id":%q,"order_id":%q,"trade_type":"usdt.trc20","status":%s,"money":%q,`+
		`"actual_amount":"1.71","token":%q,"fiat":"CNY","name":"VIP","expired_at":1797000000}`,
		testTradeID, orderID, status, money, testWallet)
}

func (g *gateway) paths() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]string, 0, len(g.calls))
	for _, c := range g.calls {
		out = append(out, c.Path)
	}
	return out
}

func (g *gateway) last() gwCall {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.calls) == 0 {
		g.t.Fatalf("上游没有收到任何请求")
	}
	return g.calls[len(g.calls)-1]
}

func newPlugin(client *http.Client) *Plugin {
	return New(channel.Deps{HTTP: client, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now: func() time.Time { return time.Date(2026, 12, 13, 10, 0, 0, 0, chutil.Beijing) }})
}

func testChannel(apiURL string, extra ...string) *channel.Channel {
	cfg := map[string]string{"apiurl": apiURL, "token": testToken}
	for i := 0; i+1 < len(extra); i += 2 {
		cfg[extra[i]] = extra[i+1]
	}
	return &channel.Channel{ID: 7, Plugin: "bepusdt", PayType: "usdt", Config: cfg}
}

func testOrder() *channel.Order {
	return &channel.Order{TradeNo: testTradeNo, Name: "VIP会员", Amount: 1230, ClientIP: "203.0.113.9"}
}

func payReq(ch *channel.Channel) *channel.PayRequest {
	return &channel.PayRequest{Channel: ch, Order: testOrder(), Method: channel.MethodWeb, Device: channel.DevicePC,
		NotifyURL: "https://pay.example.com/pay/notify/" + testTradeNo + "/",
		ReturnURL: "https://pay.example.com/pay/return/" + testTradeNo + "/"}
}

func isChannelError(err error) bool {
	var ce *channel.Error
	return errors.As(err, &ce)
}

// ---------------------------------------------------------------- 签名

// TestSignOfficialVector 使用 BEpusdt 接口文档「签名示例」里的参数与结果。
func TestSignOfficialVector(t *testing.T) {
	body, err := signedBody(map[string]any{
		"order_id":     "20220201030210321",
		"amount":       float64(42),
		"notify_url":   "http://example.com/notify",
		"redirect_url": "http://example.com/redirect",
	}, "epusdt_password_xasddawqe")
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatal(err)
	}
	if got := m["signature"]; got != "1cd4b52df5587cfb1968b0c0c6e156cd" {
		t.Fatalf("signature = %v", got)
	}
}

// TestSignNumbers 钉住数字参与签名的文本：必须与 BEpusdt（Go 的 %v）逐字节一致，包括大数的指数写法。
func TestSignNumbers(t *testing.T) {
	cases := []struct {
		amount float64
		want   string
	}{
		{0.01, "0.01"}, {1, "1"}, {12.3, "12.3"}, {28.88, "28.88"}, {100, "100"}, {999999.99, "999999.99"},
		{1000000, "1e+06"}, {1234567.89, "1.23456789e+06"}, {100000000, "1e+08"},
	}
	for _, tc := range cases {
		text, ok, err := signText(tc.amount)
		if err != nil || !ok || text != tc.want {
			t.Errorf("signText(%v) = %q, %v, %v；期望 %q", tc.amount, text, ok, err, tc.want)
		}
		fields := map[string]any{"order_id": "A1", "amount": tc.amount, "timeout": int64(1200), "name": "", "rate": nil}
		body, err := signedBody(fields, testToken)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		_ = json.Unmarshal(body, &m)
		if got, want := m["signature"], refSign(t, body, testToken); got != want {
			t.Errorf("amount=%v：签名 %v 与参考实现 %v 不一致（报文 %s）", tc.amount, got, want, body)
		}
	}
}

func TestSignRejectsNested(t *testing.T) {
	if _, err := sign(map[string]any{"a": map[string]any{"b": 1}}, testToken); err == nil {
		t.Error("嵌套对象应当报错")
	}
	if _, err := sign(map[string]any{"a": []any{1}}, testToken); err == nil {
		t.Error("数组应当报错")
	}
}

// ---------------------------------------------------------------- 参数

func TestLoadConfig(t *testing.T) {
	p := newPlugin(nil)
	ok := func(extra ...string) *channel.Channel { return testChannel("https://usdt.example.com/", extra...) }
	c, err := p.loadConfig(ok())
	if err != nil {
		t.Fatal(err)
	}
	if c.apiURL != "https://usdt.example.com" || c.tradeType != "usdt.trc20" || c.fiat != "CNY" || c.timeout != 0 {
		t.Errorf("默认值不正确：%+v", c)
	}

	// 交易类型：通道参数 > 支付方式调用值（币种.网络）> 默认
	ch := ok()
	ch.PayType = "usdt.bep20"
	if c, _ := p.loadConfig(ch); c == nil || c.tradeType != "usdt.bep20" {
		t.Errorf("支付方式调用值应作为交易类型：%+v", c)
	}
	ch = ok("trade_type", " USDC.Polygon ")
	ch.PayType = "usdt.bep20"
	if c, _ := p.loadConfig(ch); c == nil || c.tradeType != "usdc.polygon" {
		t.Errorf("通道参数应优先：%+v", c)
	}
	if c, _ := p.loadConfig(ok("fiat", "cny", "rate", "~1.02", "address", testWallet, "timeout", "1200")); c == nil ||
		c.fiat != "CNY" || c.rate != "~1.02" || c.address != testWallet || c.timeout != 1200 {
		t.Errorf("可选参数解析不正确：%+v", c)
	}

	// 支付超时：0 等同留空，超出范围收到边界
	for in, want := range map[string]int64{"0": 0, "60": 180, "180": 180, "3600": 3600, "7200": 3600} {
		if c, err := p.loadConfig(ok("timeout", in)); err != nil || c.timeout != want {
			t.Errorf("timeout=%s：得到 %+v %v，期望 %d", in, c, err, want)
		}
	}

	bad := map[string]*channel.Channel{
		"缺少接口地址":   testChannel(""),
		"缺少令牌":     {Config: map[string]string{"apiurl": "https://usdt.example.com"}},
		"明文 http":  testChannel("http://usdt.example.com"),
		"地址带凭据":    testChannel("https://u:p@usdt.example.com"),
		"不是 URL":   testChannel("usdt.example.com"),
		"交易类型格式":   ok("trade_type", "usdt"),
		"交易类型含空格":  ok("trade_type", "usdt. trc20"),
		"法币不支持":    ok("fiat", "KRW"),
		"法币不是人民币":  ok("fiat", "USD"),
		"汇率格式":     ok("rate", "7,4"),
		"汇率含空格":    ok("rate", "~ 1.02"),
		"钱包过短":     ok("address", "T123"),
		"钱包含非法字符":  ok("address", testWallet+" x"),
		"超时不是整数":   ok("timeout", "20m"),
		"超时为负":     ok("timeout", "-1"),
		"通道为空":     nil,
		"超时为小数":    ok("timeout", "600.5"),
		"交易类型过长":   ok("trade_type", "usdt.abcdefghijklmnop"),
		"汇率前缀重复":   ok("rate", "~~1.02"),
		"法币为空白以外值": ok("fiat", "C NY"),
	}
	for name, ch := range bad {
		if _, err := p.loadConfig(ch); !isChannelError(err) {
			t.Errorf("%s：应返回可展示的参数错误，实际 %v", name, err)
		}
	}

	// 非生产环境允许 http（对接本机的 BEpusdt）
	dev := New(channel.Deps{AllowInsecureHTTP: true})
	if _, err := dev.loadConfig(testChannel("http://127.0.0.1:8080")); err != nil {
		t.Errorf("AllowInsecureHTTP 时应允许 http：%v", err)
	}
}

func TestTimeout(t *testing.T) {
	now := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	in := func(d time.Duration) *channel.Order { return &channel.Order{ExpireAt: now.Add(d)} }
	cases := []struct {
		name string
		cfg  int64
		o    *channel.Order
		want int64
	}{
		{"都没有：不传", 0, &channel.Order{}, 0},
		{"只有通道参数", 1200, &channel.Order{}, 1200},
		{"只有订单过期时间", 0, in(20 * time.Minute), 1200},
		{"订单更早", 1800, in(10 * time.Minute), 600},
		{"通道更短", 300, in(30 * time.Minute), 300},
		{"订单剩余不足下限：取下限", 1200, in(time.Minute), 180},
		{"订单已过期：取下限", 0, in(-time.Minute), 180},
		{"订单很久以后才过期：取上限", 0, in(24 * time.Hour), 3600},
	}
	for _, tc := range cases {
		if got := timeout(&config{timeout: tc.cfg}, tc.o, now); got != tc.want {
			t.Errorf("%s：timeout = %d，期望 %d", tc.name, got, tc.want)
		}
	}
}

// ---------------------------------------------------------------- 下单

func TestSubmit(t *testing.T) {
	g := newGateway(t)
	p := newPlugin(g.srv.Client())
	res, err := p.Submit(context.Background(), payReq(testChannel(g.srv.URL)))
	if err != nil {
		t.Fatal(err)
	}
	if res.Type != channel.ResultJump || res.URL != g.srv.URL+"/pay/checkout/"+testTradeID || res.APITradeNo != testTradeID {
		t.Errorf("结果不正确：%+v", res)
	}
	if res.FX != nil {
		t.Error("不应报告外币报价")
	}
	call := g.last()
	if call.Path != "/api/v1/order/create-transaction" {
		t.Fatalf("path = %s", call.Path)
	}
	want := map[string]any{
		"order_id": testTradeNo, "amount": 12.3, "trade_type": "usdt.trc20", "fiat": "CNY", "name": "VIP会员",
		"notify_url":   "https://pay.example.com/pay/notify/" + testTradeNo + "/",
		"redirect_url": "https://pay.example.com/pay/return/" + testTradeNo + "/",
	}
	for k, v := range want {
		if call.Body[k] != v {
			t.Errorf("%s = %#v，期望 %#v", k, call.Body[k], v)
		}
	}
	for _, k := range []string{"rate", "address", "timeout"} {
		if _, has := call.Body[k]; has {
			t.Errorf("未配置的 %s 不应发送", k)
		}
	}
	// 金额必须是 JSON 数字，且不带浮点误差
	if !strings.Contains(string(call.Raw), `"amount":12.3,`) {
		t.Errorf("金额应为 JSON 数字 12.3：%s", call.Raw)
	}
}

func TestSubmitOptions(t *testing.T) {
	g := newGateway(t)
	p := newPlugin(g.srv.Client())
	ch := testChannel(g.srv.URL, "rate", "~1.02", "address", testWallet, "timeout", "1200", "fiat", "CNY")
	ch.PayType = "usdt.bep20"
	req := payReq(ch)
	req.Method = channel.MethodJump
	req.Order.Name = "  " + strings.Repeat("长", 80)
	req.Order.Amount = 100000000 // 1000000.00：签名里是 1e+06
	req.Order.ExpireAt = p.deps.Now().Add(10 * time.Minute)
	if _, err := p.Submit(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	b := g.last().Body
	if b["trade_type"] != "usdt.bep20" || b["fiat"] != "CNY" || b["rate"] != "~1.02" || b["address"] != testWallet {
		t.Errorf("可选参数未按配置发送：%v", b)
	}
	if b["timeout"] != float64(600) {
		t.Errorf("timeout = %v，应取订单剩余的 600 秒", b["timeout"])
	}
	if n := len([]rune(b["name"].(string))); n != 60 {
		t.Errorf("商品名应截到 60 个字符，实际 %d", n)
	}
	if b["amount"] != float64(1000000) {
		t.Errorf("amount = %v", b["amount"])
	}

	// 商品名为空时用订单号
	req = payReq(testChannel(g.srv.URL))
	req.Order.Name = " "
	if _, err := p.Submit(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if g.last().Body["name"] != testTradeNo {
		t.Errorf("name = %v", g.last().Body["name"])
	}
}

func TestSubmitRejects(t *testing.T) {
	g := newGateway(t)
	p := newPlugin(g.srv.Client())
	ctx := context.Background()

	for _, m := range []channel.Method{channel.MethodScan, channel.MethodJSAPI, channel.MethodApp, channel.MethodApplet} {
		req := payReq(testChannel(g.srv.URL))
		req.Method = m
		if _, err := p.Submit(ctx, req); !errors.Is(err, channel.ErrNotSupported) {
			t.Errorf("%s 应返回 ErrNotSupported，实际 %v", m, err)
		}
	}
	mutate := map[string]func(r *channel.PayRequest){
		"订单号为空":  func(r *channel.PayRequest) { r.Order.TradeNo = "" },
		"金额为 0":  func(r *channel.PayRequest) { r.Order.Amount = 0 },
		"缺少通知地址": func(r *channel.PayRequest) { r.NotifyURL = "" },
		"缺少跳转地址": func(r *channel.PayRequest) { r.ReturnURL = "" },
	}
	for name, f := range mutate {
		req := payReq(testChannel(g.srv.URL))
		f(req)
		if _, err := p.Submit(ctx, req); !isChannelError(err) {
			t.Errorf("%s：应返回可展示的错误，实际 %v", name, err)
		}
	}
	if len(g.paths()) != 0 {
		t.Errorf("以上情形都不应请求上游：%v", g.paths())
	}
	if _, err := p.Submit(ctx, nil); err == nil {
		t.Error("空请求应报错")
	}
}

func TestSubmitUpstreamResults(t *testing.T) {
	g := newGateway(t)
	p := newPlugin(g.srv.Client())
	ctx := context.Background()
	cases := []struct {
		name    string
		resp    string
		wantMsg string // 非空：应为含该文本的 *channel.Error
		unknown bool   // 应为结果未知的网络错误
	}{
		{"业务失败", `{"status_code":400,"message":"订单创建失败：交易金额必须在 1 - 99999 之间"}`, "交易金额必须在", false},
		{"已支付", tradeResp("https://usdt.example.com", "2"), "订单已支付", false},
		{"确认中", tradeResp("https://usdt.example.com", "5"), "等待链上确认", false},
		{"没有交易 ID", `{"status_code":200,"message":"success","data":{"order_id":"` + testTradeNo + `","status":1,"payment_url":"https://usdt.example.com/pay/checkout/x"}}`, "未返回交易 ID", false},
		{"收银台地址不合法", `{"status_code":200,"message":"success","data":{"trade_id":"abc","order_id":"` + testTradeNo + `","status":1,"payment_url":"javascript:alert(1)"}}`, "收银台地址不合法", false},
		{"收银台地址为空", `{"status_code":200,"message":"success","data":{"trade_id":"abc","order_id":"` + testTradeNo + `","status":1}}`, "收银台地址不合法", false},
		{"data 不是对象", `{"status_code":200,"message":"success","data":"oops"}`, "", true},
	}
	for _, tc := range cases {
		g.create = func(map[string]any) string { return tc.resp }
		_, err := p.Submit(ctx, payReq(testChannel(g.srv.URL)))
		var ce *channel.Error
		switch {
		case tc.unknown:
			if !chutil.IsUnknownOutcome(err) {
				t.Errorf("%s：应为网络类错误，实际 %v", tc.name, err)
			}
		case !errors.As(err, &ce) || !strings.Contains(ce.Msg, tc.wantMsg):
			t.Errorf("%s：err = %v，期望含 %q", tc.name, err, tc.wantMsg)
		}
	}

	// 返回了别的订单
	g.create = func(map[string]any) string {
		return strings.Replace(tradeResp(g.srv.URL, "1"), testTradeNo, "2026121310000000002", 1)
	}
	if _, err := p.Submit(ctx, payReq(testChannel(g.srv.URL))); err == nil || isChannelError(err) {
		t.Errorf("订单号不一致应为系统错误，实际 %v", err)
	}

	// 令牌错误：上游拒绝签名
	g.create = nil
	if _, err := p.Submit(ctx, payReq(testChannel(g.srv.URL, "token", "wrong-token"))); !isChannelError(err) ||
		!strings.Contains(err.Error(), "签名错误") {
		t.Errorf("令牌错误应带出上游的提示，实际 %v", err)
	}

	// 不是 BEpusdt 的应答 / 5xx
	for name, raw := range map[string]func(w http.ResponseWriter){
		"HTML 页面":  func(w http.ResponseWriter) { io.WriteString(w, "<html>404</html>") },
		"别的 JSON":  func(w http.ResponseWriter) { io.WriteString(w, `{"code":1}`) },
		"HTTP 502": func(w http.ResponseWriter) { w.WriteHeader(502); io.WriteString(w, `{"status_code":200}`) },
	} {
		g.raw = raw
		if _, err := p.Submit(ctx, payReq(testChannel(g.srv.URL))); !chutil.IsUnknownOutcome(err) {
			t.Errorf("%s：应为网络类错误，实际 %v", name, err)
		}
	}
}

// ---------------------------------------------------------------- 回调

// epNotify 与 BEpusdt 发出的回调结构一致：金额是 float64，加密货币数量是字符串，状态是整数。
type epNotify struct {
	TradeID            string  `json:"trade_id"`
	OrderID            string  `json:"order_id"`
	Amount             float64 `json:"amount"`
	ActualAmount       string  `json:"actual_amount"`
	Token              string  `json:"token"`
	BlockTransactionID string  `json:"block_transaction_id"`
	Signature          string  `json:"signature"`
	Status             int     `json:"status"`
}

func notifyBody(t testing.TB, n epNotify, token string) []byte {
	t.Helper()
	n.Signature = ""
	raw, _ := json.Marshal(n)
	n.Signature = refSign(t, raw, token)
	raw, _ = json.Marshal(n)
	return raw
}

func paidNotify(amount float64) epNotify {
	return epNotify{TradeID: testTradeID, OrderID: testTradeNo, Amount: amount, ActualAmount: "1.71", Token: testWallet,
		BlockTransactionID: "12ef6267b42e43959795cf31808d0cc72b3d0a48953ed19c61d4b6665a341d10", Status: 2}
}

func notifyReq(body []byte) *channel.NotifyRequest {
	return &channel.NotifyRequest{Channel: testChannel("https://usdt.example.com"), Method: http.MethodPost,
		Header: http.Header{"Content-Type": {"application/json"}}, Body: body, TradeNo: testTradeNo}
}

func TestNotifyPaid(t *testing.T) {
	p := newPlugin(nil)
	amounts := map[float64]int64{12.3: 1230, 28.88: 2888, 100: 10000, 0.01: 1, 0.5: 50, 1000000: 100000000, 1234567.89: 123456789}
	for f, cents := range amounts {
		res, err := p.Notify(context.Background(), notifyReq(notifyBody(t, paidNotify(f), testToken)))
		if err != nil {
			t.Fatalf("amount=%v：%v", f, err)
		}
		if res.TradeNo != testTradeNo || res.Paid == nil || int64(res.Paid.Amount) != cents || res.Paid.APITradeNo != testTradeID {
			t.Errorf("amount=%v：结果不正确 %+v / %+v", f, res, res.Paid)
		}
		if res.Ack.Status != http.StatusOK || string(res.Ack.Body) != "ok" {
			t.Errorf("应答应为 200 ok：%+v", res.Ack)
		}
	}
}

func TestNotifyNotPaid(t *testing.T) {
	p := newPlugin(nil)
	for _, status := range []int{1, 3, 4, 5, 6} {
		n := paidNotify(12.3)
		n.Status = status
		n.BlockTransactionID = ""
		res, err := p.Notify(context.Background(), notifyReq(notifyBody(t, n, testToken)))
		if err != nil {
			t.Fatalf("status=%d：%v", status, err)
		}
		if res.Paid != nil || res.TradeNo != testTradeNo || res.Ack.Status != http.StatusOK {
			t.Errorf("status=%d：不应入账，且应正常应答：%+v", status, res)
		}
	}
}

func TestNotifyRejects(t *testing.T) {
	p := newPlugin(nil)
	good := notifyBody(t, paidNotify(12.3), testToken)
	// resign 以 mutate 修改报文后重新签名（用于「签名正确但内容不可接受」的情形）
	resign := func(mutate func(m map[string]any)) []byte {
		var m map[string]any
		_ = json.Unmarshal(good, &m)
		mutate(m)
		delete(m, "signature")
		raw, _ := json.Marshal(m)
		m["signature"] = refSign(t, raw, testToken)
		raw, _ = json.Marshal(m)
		return raw
	}
	cases := map[string][]byte{
		"令牌不对":     notifyBody(t, paidNotify(12.3), "another-token"),
		"篡改金额":     []byte(strings.Replace(string(good), `"amount":12.3`, `"amount":0.01`, 1)),
		"篡改订单号":    []byte(strings.Replace(string(good), testTradeNo, "2026121310000000002", 1)),
		"等待支付改成成功": []byte(strings.Replace(string(notifyBody(t, func() epNotify { n := paidNotify(12.3); n.Status = 1; return n }(), testToken)), `"status":1`, `"status":2`, 1)),
		"没有签名": func() []byte {
			var m map[string]any
			_ = json.Unmarshal(good, &m)
			delete(m, "signature")
			raw, _ := json.Marshal(m)
			return raw
		}(),
		"签名为空":       []byte(strings.Replace(string(good), `"signature":"`, `"signature":"","x":"`, 1)),
		"签名大写":       []byte(strings.ToUpper(string(good))),
		"不是 JSON":    []byte("trade_id=1&status=2"),
		"JSON 数组":    []byte(`[1,2]`),
		"多个 JSON 值":  append(append([]byte{}, good...), good...),
		"空报文":        nil,
		"金额三位小数":     resign(func(m map[string]any) { m["amount"] = 12.345 }),
		"金额为 0":      resign(func(m map[string]any) { m["amount"] = 0 }),
		"金额为负":       resign(func(m map[string]any) { m["amount"] = -12.3 }),
		"金额是字符串":     resign(func(m map[string]any) { m["amount"] = "12.3" }),
		"缺少金额":       resign(func(m map[string]any) { delete(m, "amount") }),
		"缺少订单号":      resign(func(m map[string]any) { delete(m, "order_id") }),
		"缺少交易 ID":    resign(func(m map[string]any) { delete(m, "trade_id") }),
		"值里有 &":      resign(func(m map[string]any) { m["token"] = "T1&status=2" }),
		"键里有 =":      resign(func(m map[string]any) { m["a=b"] = "c" }),
		"含嵌套对象":      resign(func(m map[string]any) { m["extra"] = map[string]any{"a": 1} }),
		"状态是字符串 2":   resign(func(m map[string]any) { m["status"] = "2"; delete(m, "amount") }),
		"金额超出范围":     resign(func(m map[string]any) { m["amount"] = 1e12 }),
		"金额带指数的小数":   resign(func(m map[string]any) { m["amount"] = 1e-7 }),
		"签名长度不对":     []byte(strings.Replace(string(good), `"signature":"`, `"signature":"0`, 1)),
		"签名含非十六进制字符": []byte(strings.Replace(string(good), `"signature":"`, `"signature":"zz`, 1)),
	}
	for name, body := range cases {
		res, err := p.Notify(context.Background(), notifyReq(body))
		if name == "状态是字符串 2" {
			// 签名有效但 status 不是数字 2：按「未支付」应答，不入账
			if err != nil || res.Paid != nil {
				t.Errorf("%s：应视为未支付，实际 %+v / %v", name, res, err)
			}
			continue
		}
		if err == nil {
			t.Errorf("%s：应当拒绝", name)
			continue
		}
		if res == nil || res.Paid != nil || res.Ack.Status != http.StatusBadRequest || string(res.Ack.Body) != "fail" {
			t.Errorf("%s：拒绝时应答应为 400 fail 且不入账，实际 %+v", name, res)
		}
	}

	// 通道参数有问题时同样拒绝
	req := notifyReq(good)
	req.Channel = testChannel("https://usdt.example.com", "token", "")
	if _, err := p.Notify(context.Background(), req); err == nil {
		t.Error("没有令牌的通道不能验签")
	}
	if _, err := p.Notify(context.Background(), nil); err == nil {
		t.Error("空请求应报错")
	}
}

// ---------------------------------------------------------------- 查单 / 关单

func queryOrder() *channel.Order {
	o := testOrder()
	o.APITradeNo = testTradeID
	return o
}

func TestQuery(t *testing.T) {
	g := newGateway(t)
	p := newPlugin(g.srv.Client())
	ctx := context.Background()
	ch := testChannel(g.srv.URL)

	// 没有交易 ID：买家还没走到上游，不请求
	if paid, err := p.Query(ctx, ch, testOrder()); paid != nil || err != nil || len(g.paths()) != 0 {
		t.Fatalf("没有交易 ID 时应直接返回未支付：%v %v %v", paid, err, g.paths())
	}
	// 上游没有这笔交易
	if paid, err := p.Query(ctx, ch, queryOrder()); paid != nil || err != nil {
		t.Errorf("上游查不到应返回未支付：%v %v", paid, err)
	}
	if b := g.last(); b.Path != "/api/v1/pay/info" || b.Body["trade_id"] != testTradeID {
		t.Errorf("查单请求不正确：%+v", b)
	}
	for _, status := range []string{"1", "3", "4", "5", "6"} {
		g.trades[testTradeID] = infoData(testTradeNo, status, "12.3")
		if paid, err := p.Query(ctx, ch, queryOrder()); paid != nil || err != nil {
			t.Errorf("status=%s 应返回未支付：%v %v", status, paid, err)
		}
	}
	for _, money := range []string{"12.3", "12.30"} {
		g.trades[testTradeID] = infoData(testTradeNo, "2", money)
		paid, err := p.Query(ctx, ch, queryOrder())
		if err != nil || paid == nil || paid.Amount != 1230 || paid.APITradeNo != testTradeID {
			t.Errorf("money=%s：已支付结果不正确：%+v %v", money, paid, err)
		}
	}

	bad := map[string]string{
		"订单号不一致": infoData("2026121310000000002", "2", "12.3"),
		"金额不一致":  infoData(testTradeNo, "2", "1.23"),
		"金额为 0":  infoData(testTradeNo, "2", "0"),
		"金额缺失":   infoData(testTradeNo, "2", ""),
		"金额不合法":  infoData(testTradeNo, "2", "12.345"),
	}
	for name, data := range bad {
		g.trades[testTradeID] = data
		if paid, err := p.Query(ctx, ch, queryOrder()); paid != nil || err == nil {
			t.Errorf("%s：不应入账且应报错，实际 %+v %v", name, paid, err)
		}
	}

	g.raw = func(w http.ResponseWriter) { io.WriteString(w, `{"status_code":400,"message":"参数错误：x"}`) }
	if _, err := p.Query(ctx, ch, queryOrder()); !isChannelError(err) {
		t.Errorf("其它业务错误应原样报出：%v", err)
	}
	g.raw = func(w http.ResponseWriter) { w.WriteHeader(500) }
	if _, err := p.Query(ctx, ch, queryOrder()); !chutil.IsUnknownOutcome(err) {
		t.Errorf("5xx 应为网络类错误：%v", err)
	}
	if _, err := p.Query(ctx, ch, nil); err == nil {
		t.Error("空订单应报错")
	}
}

func TestClose(t *testing.T) {
	g := newGateway(t)
	p := newPlugin(g.srv.Client())
	ctx := context.Background()
	ch := testChannel(g.srv.URL)
	reset := func() { g.mu.Lock(); g.calls = nil; g.mu.Unlock() }
	const info, cancel = "/api/v1/pay/info", "/api/v1/order/cancel-transaction"

	if err := p.Close(ctx, ch, testOrder()); err != nil || len(g.paths()) != 0 {
		t.Fatalf("没有交易 ID 时无需关闭：%v %v", err, g.paths())
	}
	// 上游没有这笔交易
	if err := p.Close(ctx, ch, queryOrder()); err != nil || fmt.Sprint(g.paths()) != fmt.Sprint([]string{info}) {
		t.Errorf("上游查不到视为成功：%v %v", err, g.paths())
	}
	// 等待支付：发起取消（带签名，由模拟上游校验）
	reset()
	g.trades[testTradeID] = infoData(testTradeNo, "1", "12.3")
	if err := p.Close(ctx, ch, queryOrder()); err != nil || fmt.Sprint(g.paths()) != fmt.Sprint([]string{info, cancel}) {
		t.Fatalf("等待支付应取消：%v %v", err, g.paths())
	}
	if b := g.last().Body; b["trade_id"] != testTradeID || len(b) != 2 {
		t.Errorf("取消请求只应有 trade_id 与 signature：%v", b)
	}
	// 已结束的状态：不再取消
	for _, status := range []string{"3", "4", "6"} {
		reset()
		g.trades[testTradeID] = infoData(testTradeNo, status, "12.3")
		if err := p.Close(ctx, ch, queryOrder()); err != nil || fmt.Sprint(g.paths()) != fmt.Sprint([]string{info}) {
			t.Errorf("status=%s 视为已关闭：%v %v", status, err, g.paths())
		}
	}
	// 已支付 / 确认中：拒绝关闭，交给网关查单
	for _, status := range []string{"2", "5"} {
		reset()
		g.trades[testTradeID] = infoData(testTradeNo, status, "12.3")
		if err := p.Close(ctx, ch, queryOrder()); !isChannelError(err) || fmt.Sprint(g.paths()) != fmt.Sprint([]string{info}) {
			t.Errorf("status=%s 不能关闭：%v %v", status, err, g.paths())
		}
	}
	// 交易属于别的订单：不取消
	reset()
	g.trades[testTradeID] = infoData("2026121310000000002", "1", "12.3")
	if err := p.Close(ctx, ch, queryOrder()); err == nil || fmt.Sprint(g.paths()) != fmt.Sprint([]string{info}) {
		t.Errorf("订单号不一致时不能取消：%v %v", err, g.paths())
	}
	// 取消被上游拒绝
	g.trades[testTradeID] = infoData(testTradeNo, "1", "12.3")
	g.cancel = `{"status_code":400,"message":"当前订单状态不允许取消"}`
	if err := p.Close(ctx, ch, queryOrder()); !isChannelError(err) || !strings.Contains(err.Error(), "不允许取消") {
		t.Errorf("上游拒绝取消应报错：%v", err)
	}
	if err := p.Close(ctx, ch, nil); err == nil {
		t.Error("空订单应报错")
	}
}

// ---------------------------------------------------------------- 其它

func TestInfo(t *testing.T) {
	info := newPlugin(nil).Info()
	if info.Name != "bepusdt" || !info.ReportsAmount || info.WebhookByChannel {
		t.Errorf("插件描述不正确：%+v", info)
	}
	seen := map[string]bool{}
	for _, pt := range info.PayTypes {
		if seen[pt] {
			t.Errorf("支付方式 %s 重复", pt)
		}
		seen[pt] = true
		if strings.Contains(pt, ".") && !tradeTypeRe.MatchString(pt) {
			t.Errorf("交易类型 %s 不符合格式", pt)
		}
	}
	if !seen["usdt"] || !seen["usdt.trc20"] {
		t.Error("应支持 usdt 与 usdt.trc20")
	}
	caps := channel.CapsOf(newPlugin(nil))
	if !caps.Query || !caps.Close || caps.Refund || caps.Transfer {
		t.Errorf("能力声明不正确：%+v", caps)
	}
	for _, in := range info.Inputs {
		if in.Key == "token" && !in.Secret {
			t.Error("对接令牌必须标为密钥")
		}
		if in.Sub {
			t.Errorf("%s 不应允许子通道覆盖", in.Key)
		}
	}
}

// TestNoSecretInErrors 确认错误文本里不会带出对接令牌。
func TestNoSecretInErrors(t *testing.T) {
	g := newGateway(t)
	p := newPlugin(g.srv.Client())
	g.srv.Close() // 连接失败
	_, err := p.Submit(context.Background(), payReq(testChannel(g.srv.URL)))
	if err == nil || strings.Contains(err.Error(), testToken) || strings.Contains(err.Error(), g.srv.URL) {
		t.Errorf("错误不应包含令牌或地址：%v", err)
	}
}
