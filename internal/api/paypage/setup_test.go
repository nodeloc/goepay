package paypage_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/go-chi/chi/v5"

	"github.com/nodeloc/goepay/internal/api/paypage"
	"github.com/nodeloc/goepay/internal/app"
	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/mock"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/trade"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
	"github.com/nodeloc/goepay/internal/testutil/apptest"
)

const (
	mockSecret = "paypage-test-notify-secret-0001"

	uaPC     = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36"
	uaMobile = "Mozilla/5.0 (iPhone; CPU iPhone OS 17_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.1 Mobile/15E148 Safari/604.1"
	uaWechat = "Mozilla/5.0 (iPhone; CPU iPhone OS 17_2 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Mobile/15E148 MicroMessenger/8.0.45(0x18002d2a) NetType/4G Language/zh_CN"
	uaAlipay = "Mozilla/5.0 (iPhone; CPU iPhone OS 16_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Mobile/20B82 AliApp(AP/10.3.50.6000) AlipayClient/10.3.50.6000 Language/zh-Hans"

	// returnPlugin 是测试用的、实现了 channel.Returner 的通道插件名。
	returnPlugin = "paypagetest_return"
)

var pluginsOnce sync.Once

// registerPlugins 注册测试需要的通道插件。注册表是进程级的，只做一次。
func registerPlugins() {
	pluginsOnce.Do(func() {
		if _, ok := channel.Get("mock"); !ok {
			channel.Register(mock.New(channel.Deps{}))
		}
		channel.Register(returnerPlugin{})
	})
}

// returnerPlugin 模拟「同步跳转带签名」的上游：参数 sig=valid 视为验签通过。
type returnerPlugin struct{}

func (returnerPlugin) Info() channel.Info {
	return channel.Info{Name: returnPlugin, Title: "同步跳转验签测试通道", PayTypes: []string{"wxpay"}}
}

func (returnerPlugin) Submit(ctx context.Context, req *channel.PayRequest) (*channel.PayResult, error) {
	return &channel.PayResult{Type: channel.ResultQRCode, QRCode: "https://upstream.example.com/qr/" + req.Order.TradeNo}, nil
}

func (returnerPlugin) Notify(ctx context.Context, req *channel.NotifyRequest) (*channel.NotifyResult, error) {
	return nil, errors.New("测试插件不处理异步通知")
}

func (returnerPlugin) Return(ctx context.Context, req *channel.NotifyRequest) (*channel.NotifyResult, error) {
	q := req.Query
	if q.Get("sig") != "valid" {
		return nil, errors.New("签名校验失败")
	}
	res := &channel.NotifyResult{TradeNo: q.Get("out_no")}
	if q.Get("state") == "paid" {
		amount, err := money.Parse(q.Get("amount"))
		if err != nil {
			return nil, err
		}
		res.Paid = &channel.PaidInfo{APITradeNo: "UP" + q.Get("out_no"), Buyer: "buyer@example.com", Amount: amount}
	}
	return res, nil
}

// env 是一套完整的测试环境：独立 schema 的 App、一个商户、一条支付宝 mock 通道与挂好路由的处理器。
type env struct {
	t  *testing.T
	a  *app.App
	mr *miniredis.Miniredis
	h  http.Handler
	m  *model.Merchant
	ch *model.Channel
	ms *testutil.MerchantServer
}

func mockConfig(extra string) string {
	if extra != "" {
		extra = "," + extra
	}
	return `{"secret":"` + mockSecret + `"` + extra + `}`
}

// newEnv 搭建环境。chOpts 用来调整默认的支付宝 mock 通道。
func newEnv(t *testing.T, opts paypage.Options, chOpts ...func(*model.Channel)) *env {
	t.Helper()
	registerPlugins()
	a, mr := apptest.NewWithRedis(t)
	e := &env{t: t, a: a, mr: mr}
	e.m = testutil.NewMerchant(t, a.Pool)
	e.ch = testutil.NewChannel(t, a.Pool, append([]func(*model.Channel){
		func(c *model.Channel) { c.Config = mockConfig("") },
	}, chOpts...)...)
	e.ms = testutil.NewMerchantServer(t)
	a.Trade.InvalidateRouting(testutil.Ctx(t))
	e.mount(opts)
	return e
}

// mount（重新）挂载路由；opts.Trade 可注入替身。
func (e *env) mount(opts paypage.Options) {
	r := chi.NewRouter()
	paypage.New(e.a, opts).Routes(r)
	e.h = r
}

// addChannel 追加一条通道并使路由缓存失效。
func (e *env) addChannel(opts ...func(*model.Channel)) *model.Channel {
	e.t.Helper()
	c := testutil.NewChannel(e.t, e.a.Pool, opts...)
	e.a.Trade.InvalidateRouting(testutil.Ctx(e.t))
	return c
}

type reqOpt func(*http.Request)

func withUA(ua string) reqOpt { return func(r *http.Request) { r.Header.Set("User-Agent", ua) } }

func withHeader(k, v string) reqOpt { return func(r *http.Request) { r.Header.Set(k, v) } }

func withCookie(c *http.Cookie) reqOpt { return func(r *http.Request) { r.AddCookie(c) } }

func withIP(ip string) reqOpt { return func(r *http.Request) { r.RemoteAddr = ip + ":40000" } }

// do 发起一次请求（默认是电脑浏览器的页面导航）。form 非空时作为表单请求体。
func (e *env) do(method, target string, form url.Values, opts ...reqOpt) *httptest.ResponseRecorder {
	e.t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req := httptest.NewRequest(method, target, body)
	req.Header.Set("User-Agent", uaPC)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,*/*;q=0.8")
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for _, o := range opts {
		o(req)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

func (e *env) get(target string, opts ...reqOpt) *httptest.ResponseRecorder {
	e.t.Helper()
	return e.do(http.MethodGet, target, nil, opts...)
}

// path 返回带令牌的买家页面路径。
func (e *env) path(action, tradeNo string) string {
	return "/pay/" + action + "/" + tradeNo + "/" + e.a.Trade.PageToken(tradeNo)
}

// create 经交易核心创建一笔商户 API 订单（默认支付宝、10.00 元，回调指向本地的假商户服务器）。
// 交易核心尚未实现时跳过用例。
func (e *env) create(mods ...func(*trade.CreateOrderInput)) *model.Order {
	e.t.Helper()
	in := trade.CreateOrderInput{
		MerchantID:  e.m.ID,
		BizType:     model.BizAPI,
		PayType:     "alipay",
		OutTradeNo:  "OUT" + testutil.NewNo(),
		Name:        "测试商品",
		Amount:      1000,
		NotifyURL:   e.ms.NotifyURL(),
		ReturnURL:   e.ms.ReturnURL(),
		SignVersion: model.SignV1,
		ClientIP:    "192.0.2.10",
		Device:      "pc",
	}
	for _, m := range mods {
		m(&in)
	}
	o, err := e.a.Trade.CreateOrder(testutil.Ctx(e.t), in)
	skipIfStub(e.t, err)
	if err != nil {
		e.t.Fatalf("创建订单失败：%v", err)
	}
	return o
}

func (e *env) order(tradeNo string) *model.Order {
	e.t.Helper()
	o, err := store.OrderGet(testutil.Ctx(e.t), e.a.Pool, tradeNo)
	if err != nil {
		e.t.Fatalf("读取订单失败：%v", err)
	}
	return o
}

func skipIfStub(t *testing.T, err error) {
	t.Helper()
	if errors.Is(err, model.ErrNotImplemented) {
		t.Skip("交易核心尚未实现，跳过")
	}
}

// ---------------------------------------------------------------- 断言

func wantStatus(t *testing.T, rec *httptest.ResponseRecorder, want int) {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("状态码 = %d，期望 %d；Location=%q\n%s", rec.Code, want, rec.Header().Get("Location"), excerpt(rec.Body.String()))
	}
}

func wantContains(t *testing.T, rec *httptest.ResponseRecorder, subs ...string) {
	t.Helper()
	body := rec.Body.String()
	for _, s := range subs {
		if !strings.Contains(body, s) {
			t.Errorf("页面应包含 %q\n%s", s, excerpt(body))
		}
	}
}

func wantNotContains(t *testing.T, rec *httptest.ResponseRecorder, subs ...string) {
	t.Helper()
	body := rec.Body.String()
	for _, s := range subs {
		if strings.Contains(body, s) {
			t.Errorf("页面不应包含 %q", s)
		}
	}
}

var (
	mainRe   = regexp.MustCompile(`(?s)<main.*?</main>`)
	nonceRe  = regexp.MustCompile(`nonce="([^"]+)"`)
	cspNonce = regexp.MustCompile(`'nonce-([^']+)'`)
)

// excerpt 取页面主体，便于在失败信息里阅读。
func excerpt(body string) string {
	if m := mainRe.FindString(body); m != "" {
		body = m
	}
	if len(body) > 1500 {
		body = body[:1500] + "…"
	}
	return body
}

// wantStrictCSP 检查页面下发了严格的 CSP，并且内联脚本的 nonce 与响应头一致。
func wantStrictCSP(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	csp := rec.Header().Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'none'", "script-src 'self' 'nonce-", "style-src 'self'", "frame-ancestors 'none'", "base-uri 'none'", "form-action 'self'"} {
		if !strings.Contains(csp, want) {
			t.Errorf("CSP 缺少 %q：%s", want, csp)
		}
	}
	if strings.Contains(csp, "unsafe-inline") || strings.Contains(csp, "unsafe-eval") {
		t.Errorf("CSP 不应包含 unsafe-*：%s", csp)
	}
	hm := cspNonce.FindStringSubmatch(csp)
	bm := nonceRe.FindStringSubmatch(rec.Body.String())
	if hm == nil || bm == nil || hm[1] != bm[1] || len(hm[1]) < 16 {
		t.Errorf("响应头与页面里的 nonce 不一致或过短：header=%v body=%v", hm, bm)
	}
	if strings.Contains(rec.Body.String(), " style=") || strings.Contains(rec.Body.String(), "<style") {
		t.Error("页面不应包含内联样式（CSP 不允许）")
	}
	return csp
}
