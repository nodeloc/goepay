package alipayauth_test

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/applyment"
	"github.com/nodeloc/goepay/internal/applyment/alipayauth"
	"github.com/nodeloc/goepay/internal/channel"
)

// 全部为虚构的测试数据。
const testAppID = "2021000000000001"

var fixedNow = time.Date(2026, 12, 11, 2, 0, 0, 0, time.UTC)

var (
	keyOnce   sync.Once
	appKey    *rsa.PrivateKey // 第三方应用私钥
	alipayKey *rsa.PrivateKey // 模拟支付宝私钥
	evilKey   *rsa.PrivateKey
)

func keys(tb testing.TB) {
	tb.Helper()
	keyOnce.Do(func() {
		gen := func() *rsa.PrivateKey {
			k, err := rsa.GenerateKey(rand.Reader, 2048)
			if err != nil {
				panic(err)
			}
			return k
		}
		appKey, alipayKey, evilKey = gen(), gen(), gen()
	})
}

func b64PKCS8(k *rsa.PrivateKey) string {
	der, _ := x509.MarshalPKCS8PrivateKey(k)
	return base64.StdEncoding.EncodeToString(der)
}

func b64PKIX(k *rsa.PublicKey) string {
	der, _ := x509.MarshalPKIXPublicKey(k)
	return base64.StdEncoding.EncodeToString(der)
}

func sign(k *rsa.PrivateKey, content string) string {
	h := sha256.Sum256([]byte(content))
	sig, _ := rsa.SignPKCS1v15(nil, k, crypto.SHA256, h[:])
	return base64.StdEncoding.EncodeToString(sig)
}

func verify(k *rsa.PublicKey, content, sig string) bool {
	raw, err := base64.StdEncoding.DecodeString(sig)
	if err != nil {
		return false
	}
	h := sha256.Sum256([]byte(content))
	return rsa.VerifyPKCS1v15(k, crypto.SHA256, h[:], raw) == nil
}

// signContent 是测试内独立实现的待签名串：除 sign 外的非空参数按键名排序后以 & 连接。
func signContent(v url.Values) string {
	keys := make([]string, 0, len(v))
	for k := range v {
		if k != "sign" && v.Get(k) != "" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+v.Get(k))
	}
	return strings.Join(parts, "&")
}

type gwCall struct {
	Method string
	Form   url.Values
	Biz    map[string]any
}

type gateway struct {
	t        testing.TB
	srv      *httptest.Server
	mu       sync.Mutex
	calls    []gwCall
	handlers map[string]func(c gwCall) string
	signer   *rsa.PrivateKey
}

func newGateway(t testing.TB) *gateway {
	keys(t)
	g := &gateway{t: t, handlers: map[string]func(gwCall) string{}, signer: alipayKey}
	g.srv = httptest.NewServer(http.HandlerFunc(g.serve))
	t.Cleanup(g.srv.Close)
	return g
}

func (g *gateway) on(method string, h func(c gwCall) string) { g.handlers[method] = h }

func (g *gateway) serve(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	form := r.PostForm
	if len(form) == 0 {
		form = r.URL.Query()
	}
	method := form.Get("method")
	if form.Get("app_id") != testAppID || !verify(&appKey.PublicKey, signContent(form), form.Get("sign")) {
		g.t.Errorf("网关收到的请求签名无效：%s", method)
	}
	if form.Get("app_auth_token") != "" {
		g.t.Errorf("授权类接口必须以应用自身身份调用，不得带 app_auth_token")
	}
	c := gwCall{Method: method, Form: form}
	_ = json.Unmarshal([]byte(form.Get("biz_content")), &c.Biz)
	g.mu.Lock()
	g.calls = append(g.calls, c)
	h := g.handlers[method]
	g.mu.Unlock()
	body := `{"code":"40004","msg":"Business Failed","sub_code":"isv.no-handler","sub_msg":"未注册"}`
	if h != nil {
		body = h(c)
	}
	node := strings.ReplaceAll(method, ".", "_") + "_response"
	_, _ = io.WriteString(w, `{"`+node+`":`+body+`,"sign":"`+sign(g.signer, body)+`"}`)
}

func (g *gateway) count(method string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := 0
	for _, c := range g.calls {
		if c.Method == method {
			n++
		}
	}
	return n
}

func newPlugin() *alipayauth.Plugin {
	return alipayauth.New(channel.Deps{
		HTTP:   &http.Client{Timeout: 5 * time.Second},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now:    func() time.Time { return fixedNow },
	}, nil)
}

func newEnv(g *gateway) *applyment.Env {
	return &applyment.Env{
		ApplyChannelID: 8,
		Config:         map[string]string{},
		Channel: &channel.Channel{ID: 1, Plugin: "alipay", PayType: "alipay", Config: map[string]string{
			"sign_type": "0", "appid": testAppID, "appsecret": b64PKCS8(appKey), "appkey": b64PKIX(&alipayKey.PublicKey),
			"gateway_url": g.srv.URL, "app_auth_token": "platform-should-not-use",
		}},
		NotifyURL: "https://pay.example.com/applyment/notify/8",
		SiteURL:   "https://pay.example.com/",
		State:     func(no string) (string, error) { return no + ".sig", nil },
		StateTTL:  30 * time.Minute,
		CheckState: func(s string) (string, bool) {
			no, ok := strings.CutSuffix(s, ".sig")
			return no, ok && no != ""
		},
	}
}

func app(secrets map[string]string) *applyment.Application {
	return &applyment.Application{MerchantID: 1000, ApplyNo: "AP2026121100000002", MchType: alipayauth.MchTypeMerchant,
		Info: map[string]any{"merchant_name": "示例小店"}, Secrets: secrets}
}

func TestSubmitBuildsAuthLink(t *testing.T) {
	g := newGateway(t)
	res, err := newPlugin().Submit(context.Background(), &applyment.SubmitRequest{Env: newEnv(g), App: app(nil)})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != 3 || res.SignURL == "" {
		t.Fatalf("应进入待授权并给出链接：%+v", res)
	}
	u, _ := url.Parse(res.SignURL)
	q := u.Query()
	if !strings.HasPrefix(res.SignURL, alipayauth.DefaultAuthURL+"?") || q.Get("app_id") != testAppID ||
		q.Get("redirect_uri") != "https://pay.example.com/applyment/notify/8" || q.Get("state") != "AP2026121100000002.sig" {
		t.Fatalf("授权链接不对：%s", res.SignURL)
	}
	if g.count("alipay.open.auth.token.app") != 0 {
		t.Fatal("生成授权链接不应调用上游")
	}
}

func redirect(code, state, appID string) *channel.NotifyRequest {
	q := url.Values{"app_auth_code": {code}, "state": {state}, "app_id": {appID}, "source": {"alipay_app_auth"}}
	return &channel.NotifyRequest{Method: http.MethodGet, Query: q}
}

func TestNotifyExchangesToken(t *testing.T) {
	for _, style := range []string{"tokens", "legacy"} {
		t.Run(style, func(t *testing.T) {
			g := newGateway(t)
			g.on("alipay.open.auth.token.app", func(c gwCall) string {
				if c.Biz["grant_type"] != "authorization_code" || c.Biz["code"] != "CODE123" {
					t.Errorf("换取令牌的参数不对：%v", c.Biz)
				}
				if style == "legacy" {
					return `{"code":"10000","msg":"Success","user_id":"2088000000000001","auth_app_id":"2021000000000099",` +
						`"app_auth_token":"202612BBtoken","app_refresh_token":"202612BBrefresh","expires_in":31536000}`
				}
				return `{"code":"10000","msg":"Success","tokens":[{"user_id":"2088000000000001","auth_app_id":"2021000000000099",` +
					`"app_auth_token":"202612BBtoken","app_refresh_token":"202612BBrefresh","expires_in":31536000,"re_expires_in":32140800}]}`
			})
			res, err := newPlugin().Notify(context.Background(), newEnv(g), redirect("CODE123", "AP2026121100000002.sig", testAppID))
			if err != nil {
				t.Fatal(err)
			}
			if res.ApplyNo != "AP2026121100000002" || res.Update == nil || res.Update.Status != 4 {
				t.Fatalf("应完成授权：%+v", res)
			}
			u := res.Update
			if u.SubMchID != "2088000000000001" || u.Secrets["app_auth_token"] != "202612BBtoken" ||
				u.Secrets["app_refresh_token"] != "202612BBrefresh" || u.SubConfig["app_auth_token"] != "202612BBtoken" {
				t.Fatalf("令牌没有正确返回：%+v", u)
			}
			if res.Ack.Status != 200 || !strings.Contains(string(res.Ack.Body), "授权成功") || strings.Contains(string(res.Ack.Body), "202612BBtoken") {
				t.Fatalf("结果页不对或泄露了令牌：%s", res.Ack.Body)
			}
		})
	}
}

func TestNotifyRejectsForgedOrBadRequests(t *testing.T) {
	g := newGateway(t)
	g.on("alipay.open.auth.token.app", func(gwCall) string {
		return `{"code":"40004","msg":"Business Failed","sub_code":"isv.code-invalid","sub_msg":"授权码无效"}`
	})
	p := newPlugin()
	// state 伪造
	if res, err := p.Notify(context.Background(), newEnv(g), redirect("CODE123", "AP2026121100000002.forged", testAppID)); err == nil || res.Update != nil {
		t.Fatal("伪造的 state 必须拒绝")
	}
	// app_id 不一致
	if res, err := p.Notify(context.Background(), newEnv(g), redirect("CODE123", "AP2026121100000002.sig", "2021000000000777")); err == nil || res.Update != nil {
		t.Fatal("app_id 不一致必须拒绝")
	}
	if g.count("alipay.open.auth.token.app") != 0 {
		t.Fatal("校验失败时不应调用上游")
	}
	// 授权码无效（明确失败）
	res, err := p.Notify(context.Background(), newEnv(g), redirect("BAD", "AP2026121100000002.sig", testAppID))
	if err == nil || res.Update != nil || !strings.Contains(string(res.Ack.Body), "授权码无效") {
		t.Fatalf("授权码无效时不应完成：%+v %v", res, err)
	}
	// 应答签名被伪造
	g.signer = evilKey
	g.on("alipay.open.auth.token.app", func(gwCall) string {
		return `{"code":"10000","msg":"Success","app_auth_token":"forged","user_id":"2088000000000001"}`
	})
	if res, err := p.Notify(context.Background(), newEnv(g), redirect("CODE123", "AP2026121100000002.sig", testAppID)); err == nil || res.Update != nil {
		t.Fatal("应答验签失败时不得采信令牌")
	}
}

func TestQueryTokenStatus(t *testing.T) {
	g := newGateway(t)
	p := newPlugin()
	// 尚未授权：保持待授权，不调用上游
	res, err := p.Query(context.Background(), &applyment.QueryRequest{Env: newEnv(g), App: app(nil)})
	if err != nil || res.Status != 3 || g.count("alipay.open.auth.token.app.query") != 0 {
		t.Fatalf("未授权时应保持待授权：%+v %v", res, err)
	}
	secrets := map[string]string{"app_auth_token": "202612BBtoken"}
	g.on("alipay.open.auth.token.app.query", func(c gwCall) string {
		if c.Biz["app_auth_token"] != "202612BBtoken" {
			t.Errorf("查询参数不对：%v", c.Biz)
		}
		return `{"code":"10000","msg":"Success","user_id":"2088000000000001","auth_app_id":"2021000000000099","expires_in":31536000,` +
			`"auth_methods":["alipay.trade.create"],"auth_start":"2026-12-11 10:00:00","auth_end":"2027-12-11 10:00:00","status":"valid"}`
	})
	res, err = p.Query(context.Background(), &applyment.QueryRequest{Env: newEnv(g), App: app(secrets)})
	if err != nil || res.Status != 4 || res.SubConfig["app_auth_token"] != "202612BBtoken" || res.SubMchID != "2088000000000001" {
		t.Fatalf("有效令牌应为已完成：%+v %v", res, err)
	}
	g.on("alipay.open.auth.token.app.query", func(gwCall) string {
		return `{"code":"10000","msg":"Success","user_id":"2088000000000001","status":"invalid"}`
	})
	if res, err = p.Query(context.Background(), &applyment.QueryRequest{Env: newEnv(g), App: app(secrets)}); err != nil || res.Status != 7 {
		t.Fatalf("失效令牌应冻结：%+v %v", res, err)
	}
	g.on("alipay.open.auth.token.app.query", func(gwCall) string {
		return `{"code":"20000","msg":"Service Currently Unavailable","sub_code":"isp.unknow-error","sub_msg":"系统繁忙"}`
	})
	_, err = p.Query(context.Background(), &applyment.QueryRequest{Env: newEnv(g), App: app(secrets)})
	var ce *channel.Error
	if err == nil || errors.As(err, &ce) {
		t.Fatalf("系统异常应按结果未知处理：%v", err)
	}
}

// 授权链接会过期：待授权时可以重新获取；已完成的申请只能明确发起重新授权；已冻结的没有任何入口。
func TestAuthorizeOperations(t *testing.T) {
	g := newGateway(t)
	p := newPlugin()
	keys := func(a *applyment.Application) string {
		var out []string
		for _, o := range p.Operations(a) {
			out = append(out, o.Key+":"+o.Type)
		}
		return strings.Join(out, ",")
	}
	a := app(nil)
	a.Status = 3
	res, err := p.Submit(context.Background(), &applyment.SubmitRequest{Env: newEnv(g), App: a})
	if err != nil {
		t.Fatal(err)
	}
	a.Ext = map[string]any{"sign_url": res.SignURL}
	if got := keys(a); got != "auth_link:action" {
		t.Fatalf("没有失效时间的旧链接不应再展示：%s", got)
	}
	a.Ext[applyment.ExtSignURLExpires] = res.Ext[applyment.ExtSignURLExpires]
	if got := keys(a); got != "authorize:link,auth_link:action" {
		t.Fatalf("待授权的操作不对：%s", got)
	}
	a.Ext[applyment.ExtSignURLExpires] = "2000-01-01T00:00:00Z"
	if got := keys(a); got != "auth_link:action" {
		t.Fatalf("过期的链接不应再展示：%s", got)
	}
	a.Status = 4
	if got := keys(a); got != "reauthorize:action" {
		t.Fatalf("已完成的操作不对：%s", got)
	}
	a.Status = 7
	if got := keys(a); got != "" {
		t.Fatalf("已冻结的申请不应有授权入口：%s", got)
	}

	a.Status = 4
	out, _, err := p.Operate(context.Background(), &applyment.QueryRequest{Env: newEnv(g), App: a}, "reauthorize")
	if err != nil || out.Status != 0 || out.SignURL == "" {
		t.Fatalf("重新授权应只返回链接：%+v %v", out, err)
	}
	// 签发不了 state 时没有链接
	env := newEnv(g)
	env.State = func(string) (string, error) { return "", errors.New("redis down") }
	if _, _, err := p.Operate(context.Background(), &applyment.QueryRequest{Env: env, App: a}, "auth_link"); err == nil {
		t.Fatal("签发 state 失败时应报错")
	}
	// 参数不对的回调不消耗 state
	env = newEnv(g)
	env.CheckState = func(string) (string, bool) { t.Error("app_id 不一致时不应核销 state"); return "", false }
	if res, err := p.Notify(context.Background(), env, redirect("CODE123", "AP2026121100000002.sig", "2021000000000777")); err == nil || res.Update != nil {
		t.Fatal("app_id 不一致必须拒绝")
	}
}
