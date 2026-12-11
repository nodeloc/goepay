package merchant_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/oauthlogin"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
	"github.com/nodeloc/goepay/internal/wechat"
)

// oauthWx 是假的微信网页授权接口：code → openid，code 只能用一次。
type oauthWx struct {
	mu    sync.Mutex
	codes map[string]string
}

func (f *oauthWx) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	openid, ok := f.codes[r.URL.Query().Get("code")]
	if !ok || r.URL.Query().Get("secret") != "wx-secret-http" {
		_, _ = w.Write([]byte(`{"errcode":40029,"errmsg":"invalid code"}`))
		return
	}
	delete(f.codes, r.URL.Query().Get("code"))
	_, _ = fmt.Fprintf(w, `{"openid":%q}`, openid)
}

func (f *oauthWx) give(code, openid string) {
	f.mu.Lock()
	f.codes[code] = openid
	f.mu.Unlock()
}

func setupOAuth(t *testing.T) (*env, *oauthWx, *model.WxAccount) {
	t.Helper()
	e := setup(t)
	acc := testutil.NewWxAccount(t, e.a.Pool, func(w *model.WxAccount) { w.AppSecret = e.a.Secret.MustSeal("wx-secret-http") })
	fw := &oauthWx{codes: map[string]string{}}
	srv := httptest.NewServer(fw)
	t.Cleanup(srv.Close)
	e.a.OAuth.SetWechatClient(wechat.Client{OpenBase: "https://open.wx.example.com", APIBase: srv.URL})
	e.conf(map[string]string{sysconf.KeyOAuthWechatOpen: "1", sysconf.KeyOAuthWechatAccountID: fmt.Sprint(acc.ID)})
	return e, fw, acc
}

var confirmTokenRe = regexp.MustCompile(`name="token" value="([0-9a-f]{64})"`)

func TestOAuthWechatHTTPFlow(t *testing.T) {
	e, fw, acc := setupOAuth(t)
	m := e.newMerchant()
	if err := store.IdentityInsert(e.ctx, e.a.Pool, &model.MerchantIdentity{
		MerchantID: m.ID, Provider: "wechat", AppID: acc.AppID, OpenID: "openid-http-1",
	}); err != nil {
		t.Fatal(err)
	}
	if !e.client().get("/auth/config").ok().boolean("oauth_wechat") {
		t.Fatalf("公开配置应显示微信登录已开放")
	}

	// ---- 同一设备：start → callback（带 nonce Cookie）→ 302 → finish → 已登录
	c := e.client()
	st := c.post("/auth/oauth/wechat/start", map[string]any{"next": "/merchant/orders"}).ok()
	state := st.str("state")
	if len(state) != 64 || !st.boolean("qrcode") || !strings.Contains(st.str("authorize_url"), "open.wx.example.com") {
		t.Fatalf("start 响应不正确：%s", st.Raw)
	}
	if strings.Contains(string(st.Raw), "nonce") {
		t.Fatalf("nonce 不应出现在响应体里：%s", st.Raw)
	}
	if sc := st.Header.Get("Set-Cookie"); !strings.Contains(sc, "gp_oauth=") || !strings.Contains(sc, "HttpOnly") ||
		!strings.Contains(sc, "Path=/merchant/api/auth/oauth") || !strings.Contains(sc, "SameSite=Lax") {
		t.Fatalf("nonce Cookie 属性不正确：%s", sc)
	}
	fw.give("code-h1", "openid-http-1")
	cb := c.get("/auth/oauth/wechat/callback?code=code-h1&state=" + state)
	if cb.Status != http.StatusFound || cb.Header.Get("Location") != "/merchant/oauth/callback?state="+state {
		t.Fatalf("同设备回调应 302 回前端：%d %s", cb.Status, cb.Header.Get("Location"))
	}
	// 另一个浏览器（没有 nonce）拿到 state 也兑换不了
	e.client().post("/auth/oauth/finish", map[string]any{"state": state}).fail(http.StatusBadRequest, oauthlogin.CodeStateInvalid)
	fr := c.post("/auth/oauth/finish", map[string]any{"state": state}).ok()
	if fr.str("status") != "login" || int64(fr.num("merchant.id")) != m.ID || fr.str("csrf_token") == "" || fr.str("next") != "/merchant/orders" {
		t.Fatalf("finish 应登录成功：%s", fr.Raw)
	}
	c.get("/auth/session").ok()
	c.post("/auth/oauth/finish", map[string]any{"state": state}).fail(http.StatusBadRequest, oauthlogin.CodeStateInvalid)

	// ---- 跨设备（PC 扫码）：手机回调输出确认页，确认后 PC 轮询得到登录
	pc := e.client()
	state = pc.post("/auth/oauth/wechat/start", nil).ok().str("state")
	if pc.post("/auth/oauth/finish", map[string]any{"state": state}).ok().str("status") != "pending" {
		t.Fatalf("授权前应为 pending")
	}
	phone := e.client()
	fw.give("code-h2", "openid-http-1")
	page := phone.get("/auth/oauth/wechat/callback?code=code-h2&state=" + state)
	if page.Status != http.StatusOK || !strings.HasPrefix(page.Header.Get("Content-Type"), "text/html") ||
		!strings.Contains(page.Header.Get("Content-Security-Policy"), "form-action 'self'") ||
		strings.Contains(string(page.Raw), "<script") {
		t.Fatalf("跨设备回调应输出无脚本的确认页：%d %s", page.Status, page.Raw)
	}
	mt := confirmTokenRe.FindSubmatch(page.Raw)
	if mt == nil {
		t.Fatalf("确认页缺少确认令牌：%s", page.Raw)
	}
	if pc.post("/auth/oauth/finish", map[string]any{"state": state}).ok().str("status") != "pending" {
		t.Fatalf("确认前应为 pending")
	}
	form := url.Values{"state": {state}, "token": {string(mt[1])}, "action": {"confirm"}}.Encode()
	done := phone.doWith(http.MethodPost, "/auth/oauth/wechat/confirm", form, map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	if done.Status != http.StatusOK || !strings.Contains(string(done.Raw), "已确认") {
		t.Fatalf("确认失败：%d %s", done.Status, done.Raw)
	}
	fr = pc.post("/auth/oauth/finish", map[string]any{"state": state}).ok()
	if fr.str("status") != "login" || int64(fr.num("merchant.id")) != m.ID {
		t.Fatalf("确认后 PC 应登录成功：%s", fr.Raw)
	}
}

func TestOAuthHTTPUnboundBindAndAccountRoutes(t *testing.T) {
	e, fw, acc := setupOAuth(t)
	m := e.newMerchant()

	// 未绑定：finish 返回 bind_ticket；带着它密码登录 → 自动绑定
	c := e.client()
	state := c.post("/auth/oauth/wechat/start", nil).ok().str("state")
	fw.give("code-u1", "openid-unbound-1")
	c.get("/auth/oauth/wechat/callback?code=code-u1&state=" + state)
	fr := c.post("/auth/oauth/finish", map[string]any{"state": state}).ok()
	if fr.str("status") != "unbound" || len(fr.str("bind_ticket")) != 64 || fr.boolean("can_register") {
		t.Fatalf("未绑定应返回 bind_ticket：%s", fr.Raw)
	}
	lr := c.post("/auth/login", map[string]any{"account": *m.Email, "password": testPassword, "bind_ticket": fr.str("bind_ticket")}).ok()
	if lr.str("bound") != "wechat" {
		t.Fatalf("登录后应完成绑定：%s", lr.Raw)
	}
	c.csrf = lr.str("csrf_token")
	r := c.get("/account/oauth").ok()
	items := r.list("items")
	if len(items) != 2 || !items[0].(map[string]any)["bound"].(bool) {
		t.Fatalf("绑定列表不正确：%s", r.Raw)
	}
	if strings.Contains(string(r.Raw), "openid-unbound-1") {
		t.Fatalf("绑定列表不应输出 openid：%s", r.Raw)
	}

	// 解绑：密码错误 / 正确
	c.doWith(http.MethodDelete, "/account/oauth/wechat", map[string]any{"password": "wrong-password"}, nil).fail(http.StatusUnprocessableEntity, 0)
	c.doWith(http.MethodDelete, "/account/oauth/wechat", map[string]any{"password": testPassword}, nil).ok()

	// 已登录发起绑定：需要密码；finish 需要同一会话 + CSRF
	c.post("/account/oauth/wechat/bind", map[string]any{"password": "wrong-password"}).fail(http.StatusUnprocessableEntity, 0)
	state = c.post("/account/oauth/wechat/bind", map[string]any{"password": testPassword}).ok().str("state")
	fw.give("code-u2", "openid-unbound-2")
	c.get("/auth/oauth/wechat/callback?code=code-u2&state=" + state)
	csrf := c.csrf
	c.csrf = ""
	c.post("/auth/oauth/finish", map[string]any{"state": state}).fail(http.StatusForbidden, 0) // 没带 CSRF：不认会话
	c.csrf = csrf
	if s := c.post("/auth/oauth/finish", map[string]any{"state": state}).ok().str("status"); s != "bound" {
		t.Fatalf("应绑定成功，得到 %s", s)
	}
	id, err := store.IdentityOfMerchant(e.ctx, e.a.Pool, m.ID, "wechat")
	if err != nil || id.OpenID != "openid-unbound-2" || id.AppID != acc.AppID {
		t.Fatalf("绑定关系不正确：%+v %v", id, err)
	}
}

// 回归（安全审查 D13）：回调失败时带给前端的 error 是固定代号而不是可读文案——地址栏里的内容任何人都能构造，
// 前端只按代号查表显示，不原样显示参数内容。
func TestOAuthCallbackErrorIsFixedCode(t *testing.T) {
	e, _, _ := setupOAuth(t)
	c := e.client()
	st := c.post("/auth/oauth/wechat/start", map[string]any{}).ok()
	state := st.str("state")

	loc := func(r *resp) url.Values {
		t.Helper()
		u, err := url.Parse(r.Header.Get("Location"))
		if r.Status != http.StatusFound || err != nil || u.Path != "/merchant/oauth/callback" {
			t.Fatalf("回调失败应 302 回前端：%d %s", r.Status, r.Header.Get("Location"))
		}
		return u.Query()
	}
	// 上游拒绝了这个 code（没有登记过）：upstream
	if q := loc(c.get("/auth/oauth/wechat/callback?code=no-such-code&state=" + state)); q.Get("error") != "upstream" && q.Get("error") != "failed" {
		t.Fatalf("上游失败应归为固定代号：%v", q)
	}
	// state 不存在：state
	bogus := strings.Repeat("ab", 32)
	if q := loc(c.get("/auth/oauth/wechat/callback?code=x&state=" + bogus)); q.Get("error") != "state" {
		t.Fatalf("state 无效应返回代号 state：%v", q)
	}
	// 不管原因是什么，error 都只能是小写字母代号
	for _, path := range []string{
		"/auth/oauth/wechat/callback?code=" + url.QueryEscape("<script>alert(1)</script>") + "&state=" + state,
		"/auth/oauth/wechat/callback?state=" + state,
	} {
		code := loc(c.get(path)).Get("error")
		if code == "" || strings.Trim(code, "abcdefghijklmnopqrstuvwxyz") != "" {
			t.Fatalf("error 应为固定代号：%q", code)
		}
	}
}
