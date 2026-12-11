package paypage_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/nodeloc/goepay/internal/api/paypage"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/trade"
	"github.com/nodeloc/goepay/internal/testutil"
	"github.com/nodeloc/goepay/internal/wechat"
)

// fakeWechat 是假的微信服务器：只实现用 code 换 openid 的接口。
type fakeWechat struct {
	*httptest.Server
	mu    sync.Mutex
	calls []url.Values
	fail  bool
}

func newFakeWechat(t *testing.T) *fakeWechat {
	f := &fakeWechat{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/sns/oauth2/access_token" {
			http.NotFound(w, r)
			return
		}
		f.mu.Lock()
		f.calls = append(f.calls, r.URL.Query())
		fail := f.fail
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if fail {
			_, _ = w.Write([]byte(`{"errcode":40029,"errmsg":"invalid code"}`))
			return
		}
		_, _ = w.Write([]byte(`{"access_token":"tok","expires_in":7200,"openid":"openid-` + r.URL.Query().Get("code") + `","scope":"snsapi_base"}`))
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeWechat) seen() []url.Values {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]url.Values(nil), f.calls...)
}

// oauthEnv：微信支付走 mock 通道，通道要求 openid 并绑定了公众号。
func oauthEnv(t *testing.T) (*env, *fakeWechat, *model.WxAccount) {
	wx := newFakeWechat(t)
	e := newEnv(t, paypage.Options{Wechat: wechat.Client{OpenBase: wx.URL, APIBase: wx.URL}})
	acc := testutil.NewWxAccount(t, e.a.Pool)
	e.addChannel(func(c *model.Channel) {
		c.PayTypeID = testutil.PayTypeWxpay
		c.Config = mockConfig(`"need_openid":"1"`)
		c.WxMPID = &acc.ID
	})
	return e, wx, acc
}

// startOAuth 在微信内打开支付页，返回授权跳转里的 state 与下发的 Cookie。
func startOAuth(t *testing.T, e *env, wx *fakeWechat, acc *model.WxAccount, tradeNo string) (string, *http.Cookie) {
	t.Helper()
	rec := e.get(e.path(trade.PageSubmit, tradeNo), withUA(uaWechat))
	wantStatus(t, rec, http.StatusFound)
	loc := rec.Header().Get("Location")
	u, err := url.Parse(loc)
	if err != nil || !strings.HasPrefix(loc, wx.URL+"/connect/oauth2/authorize?") || u.Fragment != "wechat_redirect" {
		t.Fatalf("应跳到公众号授权页：%q", loc)
	}
	q := u.Query()
	if q.Get("appid") != acc.AppID || q.Get("scope") != "snsapi_base" || q.Get("response_type") != "code" {
		t.Fatalf("授权参数不正确：%v", q)
	}
	if want := e.a.Trade.PageURL(testutil.Ctx(t), trade.PageOAuth, tradeNo); q.Get("redirect_uri") != want {
		t.Fatalf("redirect_uri = %q，期望 %q", q.Get("redirect_uri"), want)
	}
	state := q.Get("state")
	if len(state) != 32 {
		t.Fatalf("state 应为 32 位随机十六进制：%q", state)
	}
	var ck *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == "gp_oauth" {
			ck = c
		}
	}
	if ck == nil || ck.Value != state || !ck.HttpOnly || ck.SameSite != http.SameSiteLaxMode || ck.Path != "/pay/oauth/" {
		t.Fatalf("应下发绑定 state 的 HttpOnly Cookie：%+v", ck)
	}
	if strings.Contains(loc, "appsecret") || strings.Contains(loc, "test-appsecret") {
		t.Fatal("授权地址里不应出现 appsecret")
	}
	return state, ck
}

func TestOAuthFlow(t *testing.T) {
	e, wx, acc := oauthEnv(t)
	o := e.create(func(in *trade.CreateOrderInput) { in.PayType = "wxpay"; in.Device = "wechat" })
	cb := e.path(trade.PageOAuth, o.TradeNo)

	// 非微信环境不需要授权：电脑上是二维码
	rec := e.get(e.path(trade.PageSubmit, o.TradeNo))
	wantStatus(t, rec, http.StatusOK)
	wantContains(t, rec, `<svg `)

	state, ck := startOAuth(t, e, wx, acc, o.TradeNo)

	// state 不对 / 没带 Cookie / Cookie 不对 / 没有 state：一律拒绝，且不会去换 openid
	for name, rec := range map[string]*httptest.ResponseRecorder{
		"state 被改":   e.get(cb+"?code=c1&state="+strings.Repeat("0", 32), withUA(uaWechat), withCookie(ck)),
		"没带 Cookie":  e.get(cb+"?code=c1&state="+state, withUA(uaWechat)),
		"Cookie 不对":  e.get(cb+"?code=c1&state="+state, withUA(uaWechat), withCookie(&http.Cookie{Name: "gp_oauth", Value: strings.Repeat("1", 32)})),
		"没有 state":   e.get(cb+"?code=c1", withUA(uaWechat), withCookie(ck)),
		"state 格式非法": e.get(cb+"?code=c1&state=../x", withUA(uaWechat), withCookie(&http.Cookie{Name: "gp_oauth", Value: "../x"})),
	} {
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s：应返回 403，实际 %d", name, rec.Code)
		}
		wantContains(t, rec, "授权已失效", "重新发起支付")
	}
	if n := len(wx.seen()); n != 0 {
		t.Fatalf("state 校验失败时不应请求微信接口，实际请求了 %d 次", n)
	}

	// 用户拒绝授权（没有 code）：state 有效但换不了 openid；state 已被消费
	rec = e.get(cb+"?state="+state, withUA(uaWechat), withCookie(ck))
	wantStatus(t, rec, http.StatusBadRequest)
	rec = e.get(cb+"?code=c1&state="+state, withUA(uaWechat), withCookie(ck))
	wantStatus(t, rec, http.StatusForbidden)

	// 重新走一遍，这次正常回调
	state, ck = startOAuth(t, e, wx, acc, o.TradeNo)
	rec = e.get(cb+"?code=c2&state="+state, withUA(uaWechat), withCookie(ck))
	wantStatus(t, rec, http.StatusFound)
	if loc := rec.Header().Get("Location"); loc != e.path(trade.PageSubmit, o.TradeNo) {
		t.Fatalf("授权完成后应回到支付页：%q", loc)
	}
	if strings.Contains(rec.Header().Get("Location"), "openid") {
		t.Fatal("openid 不应出现在跳转地址里")
	}
	calls := wx.seen()
	if len(calls) != 1 || calls[0].Get("appid") != acc.AppID || calls[0].Get("secret") != "test-appsecret" ||
		calls[0].Get("code") != "c2" || calls[0].Get("grant_type") != "authorization_code" {
		t.Fatalf("换取 openid 的请求不正确：%v", calls)
	}

	// 回调地址不能重放
	rec = e.get(cb+"?code=c2&state="+state, withUA(uaWechat), withCookie(ck))
	wantStatus(t, rec, http.StatusForbidden)
	if len(wx.seen()) != 1 {
		t.Fatal("重放回调不应再次请求微信接口")
	}

	// 带着缓存的 openid 重新发起支付：mock 通道返回 JSAPI 参数 → 调起页
	rec = e.get(e.path(trade.PageSubmit, o.TradeNo), withUA(uaWechat))
	wantStatus(t, rec, http.StatusOK)
	wantStrictCSP(t, rec)
	wantContains(t, rec, `"page":"jsapi"`, `"kind":"mock"`, e.path(trade.PageMock, o.TradeNo), "前往模拟支付", "10.00")
	wantNotContains(t, rec, "openid-c2", "test-appsecret", mockSecret)
}

// state 绑定订单：A 订单的授权结果不能用在 B 订单的回调上。
func TestOAuthStateBoundToOrder(t *testing.T) {
	e, wx, acc := oauthEnv(t)
	a := e.create(func(in *trade.CreateOrderInput) { in.PayType = "wxpay" })
	b := e.create(func(in *trade.CreateOrderInput) { in.PayType = "wxpay" })
	state, ck := startOAuth(t, e, wx, acc, a.TradeNo)
	// 让 B 订单也完成选路
	wantStatus(t, e.get(e.path(trade.PageSubmit, b.TradeNo)), http.StatusOK)

	rec := e.get(e.path(trade.PageOAuth, b.TradeNo)+"?code=c9&state="+state, withUA(uaWechat), withCookie(ck))
	wantStatus(t, rec, http.StatusForbidden)
	if len(wx.seen()) != 0 {
		t.Fatal("state 与订单不匹配时不应请求微信接口")
	}
	// B 订单仍然需要自己授权
	rec = e.get(e.path(trade.PageSubmit, b.TradeNo), withUA(uaWechat))
	wantStatus(t, rec, http.StatusFound)
}

// 微信接口失败：提示重试，不泄露细节。
func TestOAuthExchangeFailure(t *testing.T) {
	e, wx, acc := oauthEnv(t)
	wx.fail = true
	o := e.create(func(in *trade.CreateOrderInput) { in.PayType = "wxpay" })
	state, ck := startOAuth(t, e, wx, acc, o.TradeNo)
	rec := e.get(e.path(trade.PageOAuth, o.TradeNo)+"?code=bad&state="+state, withUA(uaWechat), withCookie(ck))
	wantStatus(t, rec, http.StatusBadGateway)
	wantContains(t, rec, "微信授权失败", "重新发起支付")
	wantNotContains(t, rec, "40029", "invalid code", "test-appsecret")
	// 没拿到 openid：再次进入仍然走授权
	wantStatus(t, e.get(e.path(trade.PageSubmit, o.TradeNo), withUA(uaWechat)), http.StatusFound)
}

// 通道要求 openid 但没有绑定公众号：给出明确提示而不是死循环。
func TestOAuthWithoutBoundAccount(t *testing.T) {
	e := newEnv(t, paypage.Options{})
	e.addChannel(func(c *model.Channel) {
		c.PayTypeID = testutil.PayTypeWxpay
		c.Config = mockConfig(`"need_openid":"1"`)
	})
	o := e.create(func(in *trade.CreateOrderInput) { in.PayType = "wxpay" })
	rec := e.get(e.path(trade.PageSubmit, o.TradeNo), withUA(uaWechat))
	wantStatus(t, rec, http.StatusUnprocessableEntity)
	wantContains(t, rec, "无法在微信内支付")
	if rec.Header().Get("Location") != "" {
		t.Fatal("没有公众号时不应跳转")
	}
}
