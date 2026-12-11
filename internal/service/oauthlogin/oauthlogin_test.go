package oauthlogin_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"

	"github.com/nodeloc/goepay/internal/app"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/account"
	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/service/oauthlogin"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/sign"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
	"github.com/nodeloc/goepay/internal/testutil/apptest"
	"github.com/nodeloc/goepay/internal/wechat"
)

const testPassword = "Test-Passw0rd!"

// ---------------------------------------------------------------- 假微信

type fakeWx struct {
	appID, secret string
	mu            sync.Mutex
	codes         map[string]string // code → openid
	calls         int
}

func (f *fakeWx) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	q := r.URL.Query()
	if r.URL.Path != "/sns/oauth2/access_token" || q.Get("appid") != f.appID || q.Get("secret") != f.secret {
		_, _ = w.Write([]byte(`{"errcode":40125,"errmsg":"invalid appsecret"}`))
		return
	}
	openid, ok := f.codes[q.Get("code")]
	if !ok {
		_, _ = w.Write([]byte(`{"errcode":40029,"errmsg":"invalid code"}`))
		return
	}
	delete(f.codes, q.Get("code")) // code 只能用一次
	_, _ = fmt.Fprintf(w, `{"access_token":"at","expires_in":7200,"openid":%q,"scope":"snsapi_base"}`, openid)
}

// ---------------------------------------------------------------- 假支付宝网关

type fakeAlipay struct {
	t        *testing.T
	appPub   string // 校验请求签名
	aliPriv  string // 给响应签名
	wrongKey string // 用错误的私钥签名（模拟公钥配置错误或篡改）

	mu       sync.Mutex
	users    map[string]string // auth_code → user_id
	verified int
	bad      int
}

func (f *fakeAlipay) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	f.mu.Lock()
	defer f.mu.Unlock()
	pub, err := sign.ParsePublicKey(f.appPub)
	if err != nil {
		f.t.Errorf("解析应用公钥失败：%v", err)
		return
	}
	// 按支付宝规则重建待签名串校验请求签名（含 sign_type，不含 sign）
	v := url.Values{}
	for k, vals := range r.PostForm {
		if k != "sign" {
			v[k] = vals
		}
	}
	content := alipayContent(v)
	if sign.RSAVerify(content, r.PostForm.Get("sign"), pub) != nil {
		f.bad++
		writeJSON(w, `{"error_response":{"code":"40002","msg":"Invalid Arguments","sub_code":"isv.invalid-signature","sub_msg":"验签出错"}}`)
		return
	}
	f.verified++
	method := r.PostForm.Get("method")
	switch method {
	case "alipay.system.oauth.token":
		code := r.PostForm.Get("code")
		switch code {
		case "unsigned":
			writeJSON(w, `{"alipay_system_oauth_token_response":{"user_id":"2088000000000001","access_token":"tok"}}`)
			return
		case "badsign":
			node := `{"user_id":"2088000000000002","access_token":"tok"}`
			writeJSON(w, `{"alipay_system_oauth_token_response":`+node+`,"sign":"`+f.sign(node, f.wrongKey)+`"}`)
			return
		}
		uid, ok := f.users[code]
		if !ok {
			node := `{"code":"40002","msg":"Invalid Arguments","sub_code":"isv.code-invalid","sub_msg":"授权码无效"}`
			writeJSON(w, `{"error_response":`+node+`,"sign":"`+f.sign(node, f.aliPriv)+`"}`)
			return
		}
		delete(f.users, code)
		node := `{"user_id":"` + uid + `","access_token":"tok-` + uid + `","expires_in":1296000}`
		writeJSON(w, `{"alipay_system_oauth_token_response":`+node+`,"sign":"`+f.sign(node, f.aliPriv)+`"}`)
	case "alipay.user.info.share":
		node := `{"code":"10000","msg":"Success","nick_name":"测试用户"}`
		writeJSON(w, `{"alipay_user_info_share_response":`+node+`,"sign":"`+f.sign(node, f.aliPriv)+`"}`)
	default:
		f.t.Errorf("意外的接口：%s", method)
	}
}

func (f *fakeAlipay) sign(content, privB64 string) string {
	priv, err := sign.ParsePrivateKey(privB64)
	if err != nil {
		f.t.Fatalf("解析私钥失败：%v", err)
	}
	s, err := sign.RSASign(content, priv)
	if err != nil {
		f.t.Fatal(err)
	}
	return s
}

func alipayContent(v url.Values) string {
	keys := make([]string, 0, len(v))
	for k := range v {
		if v.Get(k) != "" {
			keys = append(keys, k)
		}
	}
	sortStrings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+v.Get(k))
	}
	return strings.Join(parts, "&")
}

func sortStrings(a []string) {
	for i := 1; i < len(a); i++ {
		for j := i; j > 0 && a[j] < a[j-1]; j-- {
			a[j], a[j-1] = a[j-1], a[j]
		}
	}
}

func writeJSON(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "application/json;charset=utf-8")
	_, _ = w.Write([]byte(body))
}

// ---------------------------------------------------------------- 环境

type env struct {
	t   *testing.T
	a   *app.App
	mr  *miniredis.Miniredis
	ctx context.Context
	svc *oauthlogin.Service
	wx  *fakeWx
	ali *fakeAlipay
	wxa *model.WxAccount
}

func setup(t *testing.T) *env {
	t.Helper()
	a, mr := apptest.NewWithRedis(t)
	e := &env{t: t, a: a, mr: mr, ctx: testutil.Ctx(t), svc: a.OAuth}
	a.Account.SetMailer(account.NewMemoryMailer())
	t.Cleanup(a.Account.Wait)

	// 微信：公众号 + 假接口
	e.wxa = testutil.NewWxAccount(t, a.Pool, func(w *model.WxAccount) { w.AppSecret = a.Secret.MustSeal("wx-secret-1") })
	e.wx = &fakeWx{appID: e.wxa.AppID, secret: "wx-secret-1", codes: map[string]string{}}
	wxSrv := httptest.NewServer(e.wx)
	t.Cleanup(wxSrv.Close)
	e.svc.SetWechatClient(wechat.Client{OpenBase: "https://open.wx.example.com", APIBase: wxSrv.URL})

	// 支付宝：应用密钥对 + 支付宝密钥对 + 假网关
	appPriv, appPub, err := sign.GenerateKeyPair(2048)
	if err != nil {
		t.Fatal(err)
	}
	aliPriv, aliPub, err := sign.GenerateKeyPair(2048)
	if err != nil {
		t.Fatal(err)
	}
	wrongPriv, _, err := sign.GenerateKeyPair(2048)
	if err != nil {
		t.Fatal(err)
	}
	e.ali = &fakeAlipay{t: t, appPub: appPub, aliPriv: aliPriv, wrongKey: wrongPriv, users: map[string]string{}}
	aliSrv := httptest.NewServer(e.ali)
	t.Cleanup(aliSrv.Close)
	e.svc.SetAlipayAuthBase("https://openauth.alipay.example.com")

	e.conf(map[string]string{
		sysconf.KeyOAuthWechatOpen:       "1",
		sysconf.KeyOAuthWechatAccountID:  fmt.Sprint(e.wxa.ID),
		sysconf.KeyOAuthAlipayOpen:       "1",
		sysconf.KeyOAuthAlipayAppID:      "2021000000000001",
		sysconf.KeyOAuthAlipayPrivateKey: appPriv,
		sysconf.KeyOAuthAlipayPublicKey:  aliPub,
		sysconf.KeyOAuthAlipayGateway:    aliSrv.URL + "/gateway.do",
	})
	return e
}

func (e *env) conf(kv map[string]string) {
	e.t.Helper()
	if err := e.a.Conf.SetMany(e.ctx, kv); err != nil {
		e.t.Fatalf("保存配置失败：%v", err)
	}
}

func (e *env) merchant(opts ...func(*model.Merchant)) *model.Merchant {
	e.t.Helper()
	h, err := auth.HashPassword(testPassword)
	if err != nil {
		e.t.Fatal(err)
	}
	all := append([]func(*model.Merchant){func(m *model.Merchant) { m.PasswordHash = h }}, opts...)
	return testutil.NewMerchant(e.t, e.a.Pool, all...)
}

func (e *env) bindWx(m *model.Merchant, openid string) {
	e.t.Helper()
	if err := store.IdentityInsert(e.ctx, e.a.Pool, &model.MerchantIdentity{
		MerchantID: m.ID, Provider: model.IdentityWechat, AppID: e.wxa.AppID, OpenID: openid,
	}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) start(in oauthlogin.StartInput) *oauthlogin.StartResult {
	e.t.Helper()
	if in.Purpose == "" {
		in.Purpose = oauthlogin.PurposeLogin
	}
	if in.IP == "" {
		in.IP = "192.0.2.10"
	}
	res, err := e.svc.Start(e.ctx, in)
	if err != nil {
		e.t.Fatalf("发起授权失败：%v", err)
	}
	if len(res.State) != 64 || len(res.Nonce) != 64 || res.State == res.Nonce {
		e.t.Fatalf("state / nonce 形状不对：%+v", res)
	}
	return res
}

func (e *env) finish(state, nonce string, merchantID int64) (*oauthlogin.FinishResult, error) {
	return e.svc.Finish(e.ctx, oauthlogin.FinishInput{State: state, Nonce: nonce, MerchantID: merchantID, IP: "192.0.2.10", UA: "test"})
}

func wantBiz(t *testing.T, err error, status, code int) {
	t.Helper()
	be, ok := model.AsBizError(err)
	if !ok || be.HTTPStatus != status || (code != 0 && be.Code != code) {
		t.Fatalf("期望业务错误 HTTP %d code=%d，得到 %v", status, code, err)
	}
}

func (e *env) loginMethod(merchantID int64) string {
	e.t.Helper()
	var detail json.RawMessage
	err := e.a.Pool.QueryRow(e.ctx, `SELECT detail FROM audit_logs WHERE actor_type = $1 AND actor_id = $2 AND action = 'login'
		ORDER BY id DESC LIMIT 1`, model.ActorMerchant, merchantID).Scan(&detail)
	if err != nil {
		e.t.Fatalf("查询登录日志失败：%v", err)
	}
	var d struct {
		Method string `json:"method"`
	}
	_ = json.Unmarshal(detail, &d)
	return d.Method
}

// ---------------------------------------------------------------- 用例

func TestWechatScanLoginWithConfirm(t *testing.T) {
	e := setup(t)
	m := e.merchant()
	e.bindWx(m, "openid-scan-1")

	st := e.start(oauthlogin.StartInput{Provider: oauthlogin.ProviderWechat, UA: "Mozilla/5.0 (Windows NT 10.0)"})
	if !st.QRCode {
		t.Fatalf("PC 浏览器发起微信登录应返回二维码模式")
	}
	u, err := url.Parse(st.AuthorizeURL)
	if err != nil || u.Host != "open.wx.example.com" || u.Query().Get("appid") != e.wxa.AppID || u.Query().Get("state") != st.State ||
		u.Query().Get("redirect_uri") != "http://pay.test.example/merchant/api/auth/oauth/wechat/callback" {
		t.Fatalf("授权地址不正确：%s", st.AuthorizeURL)
	}
	// 授权前轮询：pending
	if r, err := e.finish(st.State, st.Nonce, 0); err != nil || r.Status != oauthlogin.FinishPending {
		t.Fatalf("授权前应为 pending：%+v %v", r, err)
	}

	// 手机扫码回调（没有 nonce Cookie）：需要确认
	e.wx.codes["code-1"] = "openid-scan-1"
	cb, err := e.svc.Callback(e.ctx, oauthlogin.CallbackInput{Provider: "wechat", State: st.State, Code: "code-1"})
	if err != nil || !cb.NeedConfirm || len(cb.ConfirmToken) != 64 || cb.InitiatorIP != "192.0.2.10" {
		t.Fatalf("跨设备回调应要求确认：%+v %v", cb, err)
	}
	// 同一 state 的第二次回调被拒
	_, err = e.svc.Callback(e.ctx, oauthlogin.CallbackInput{Provider: "wechat", State: st.State, Code: "code-1"})
	wantBiz(t, err, 400, oauthlogin.CodeStateInvalid)
	if r, err := e.finish(st.State, st.Nonce, 0); err != nil || r.Status != oauthlogin.FinishPending {
		t.Fatalf("确认前应为 pending：%+v %v", r, err)
	}
	// 错误的确认令牌
	wantBiz(t, e.svc.Confirm(e.ctx, st.State, strings.Repeat("a", 64), true), 400, oauthlogin.CodeStateInvalid)
	if err := e.svc.Confirm(e.ctx, st.State, cb.ConfirmToken, true); err != nil {
		t.Fatalf("确认失败：%v", err)
	}
	// 确认令牌只能用一次
	wantBiz(t, e.svc.Confirm(e.ctx, st.State, cb.ConfirmToken, true), 400, oauthlogin.CodeStateInvalid)

	// nonce 不匹配（攻击者拿到 state 但没有发起方的 Cookie）
	_, err = e.finish(st.State, strings.Repeat("b", 64), 0)
	wantBiz(t, err, 400, oauthlogin.CodeStateInvalid)
	_, err = e.finish(st.State, "", 0)
	wantBiz(t, err, 400, oauthlogin.CodeStateInvalid)

	r, err := e.finish(st.State, st.Nonce, 0)
	if err != nil || r.Status != oauthlogin.FinishLogin || r.Login == nil || r.Login.Merchant.ID != m.ID || r.Login.Token == "" {
		t.Fatalf("应登录成功：%+v %v", r, err)
	}
	if got := e.loginMethod(m.ID); got != "wechat" {
		t.Fatalf("登录日志的方式应为 wechat，得到 %q", got)
	}
	// state 只能兑换一次
	_, err = e.finish(st.State, st.Nonce, 0)
	wantBiz(t, err, 400, oauthlogin.CodeStateInvalid)
}

func TestSameDeviceNoConfirmAndCancel(t *testing.T) {
	e := setup(t)
	m := e.merchant()
	e.bindWx(m, "openid-same-1")

	// 微信内置浏览器：不走二维码；回调带着 nonce Cookie → 直接就绪
	st := e.start(oauthlogin.StartInput{Provider: "wechat", UA: "Mozilla/5.0 MicroMessenger/8.0"})
	if st.QRCode {
		t.Fatalf("微信内发起不应返回二维码模式")
	}
	e.wx.codes["code-2"] = "openid-same-1"
	cb, err := e.svc.Callback(e.ctx, oauthlogin.CallbackInput{Provider: "wechat", State: st.State, Code: "code-2", Nonce: st.Nonce})
	if err != nil || cb.NeedConfirm {
		t.Fatalf("同设备回调不应要求确认：%+v %v", cb, err)
	}
	if r, err := e.finish(st.State, st.Nonce, 0); err != nil || r.Status != oauthlogin.FinishLogin {
		t.Fatalf("应登录成功：%+v %v", r, err)
	}

	// 手机上点「取消」：发起方得到 canceled
	st2 := e.start(oauthlogin.StartInput{Provider: "wechat"})
	e.wx.codes["code-3"] = "openid-same-1"
	cb, err = e.svc.Callback(e.ctx, oauthlogin.CallbackInput{Provider: "wechat", State: st2.State, Code: "code-3"})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Confirm(e.ctx, st2.State, cb.ConfirmToken, false); err != nil {
		t.Fatal(err)
	}
	if r, err := e.finish(st2.State, st2.Nonce, 0); err != nil || r.Status != oauthlogin.FinishCanceled || r.Message == "" {
		t.Fatalf("取消后应返回 canceled：%+v %v", r, err)
	}

	// 用户拒绝授权（回调没有 code）
	st3 := e.start(oauthlogin.StartInput{Provider: "wechat"})
	_, err = e.svc.Callback(e.ctx, oauthlogin.CallbackInput{Provider: "wechat", State: st3.State, Nonce: st3.Nonce})
	wantBiz(t, err, 422, 0)
	if r, err := e.finish(st3.State, st3.Nonce, 0); err != nil || r.Status != oauthlogin.FinishCanceled {
		t.Fatalf("拒绝授权应返回 canceled：%+v %v", r, err)
	}
}

func TestStateExpiresAndProviderMismatch(t *testing.T) {
	e := setup(t)
	st := e.start(oauthlogin.StartInput{Provider: "wechat"})
	// state 属于微信，用支付宝回调路径兑换无效
	_, err := e.svc.Callback(e.ctx, oauthlogin.CallbackInput{Provider: "alipay", State: st.State, Code: "x", Nonce: st.Nonce})
	wantBiz(t, err, 400, oauthlogin.CodeStateInvalid)
	// 过期
	e.mr.FastForward(6 * time.Minute)
	e.wx.codes["code-4"] = "openid-x"
	_, err = e.svc.Callback(e.ctx, oauthlogin.CallbackInput{Provider: "wechat", State: st.State, Code: "code-4", Nonce: st.Nonce})
	wantBiz(t, err, 400, oauthlogin.CodeStateInvalid)
	_, err = e.finish(st.State, st.Nonce, 0)
	wantBiz(t, err, 400, oauthlogin.CodeStateInvalid)
	// 形状不对的 state 不查 Redis
	_, err = e.svc.Callback(e.ctx, oauthlogin.CallbackInput{Provider: "wechat", State: "abc", Code: "c"})
	wantBiz(t, err, 400, oauthlogin.CodeStateInvalid)
	// 不支持的方式
	_, err = e.svc.Start(e.ctx, oauthlogin.StartInput{Provider: "qq", Purpose: oauthlogin.PurposeLogin})
	wantBiz(t, err, 404, 0)
}

func TestDisabledProvider(t *testing.T) {
	e := setup(t)
	e.conf(map[string]string{sysconf.KeyOAuthAlipayOpen: "0"})
	_, err := e.svc.Start(e.ctx, oauthlogin.StartInput{Provider: "alipay", Purpose: oauthlogin.PurposeLogin})
	wantBiz(t, err, 422, oauthlogin.CodeDisabled)
	// 公众号被停用
	if _, err := store.WxAccountUpdate(e.ctx, e.a.Pool, e.wxa.ID, store.Fields{"status": model.StatusOff}); err != nil {
		t.Fatal(err)
	}
	_, err = e.svc.Start(e.ctx, oauthlogin.StartInput{Provider: "wechat", Purpose: oauthlogin.PurposeLogin})
	wantBiz(t, err, 422, oauthlogin.CodeDisabled)
}

func TestAlipayUnboundThenBindByPasswordLogin(t *testing.T) {
	e := setup(t)
	m := e.merchant()

	st := e.start(oauthlogin.StartInput{Provider: "alipay"})
	u, _ := url.Parse(st.AuthorizeURL)
	if u.Host != "openauth.alipay.example.com" || u.Query().Get("scope") != "auth_base" || u.Query().Get("app_id") != "2021000000000001" {
		t.Fatalf("支付宝授权地址不正确：%s", st.AuthorizeURL)
	}
	e.ali.users["ac-1"] = "2088000000000011"
	if _, err := e.svc.Callback(e.ctx, oauthlogin.CallbackInput{Provider: "alipay", State: st.State, Code: "ac-1", Nonce: st.Nonce}); err != nil {
		t.Fatalf("回调失败：%v", err)
	}
	if e.ali.verified == 0 || e.ali.bad != 0 {
		t.Fatalf("网关应收到签名正确的请求：verified=%d bad=%d", e.ali.verified, e.ali.bad)
	}
	r, err := e.finish(st.State, st.Nonce, 0)
	if err != nil || r.Status != oauthlogin.FinishUnbound || len(r.BindTicket) != 64 || r.CanRegister {
		t.Fatalf("未绑定应签发 bind_ticket：%+v %v", r, err)
	}
	// 自动注册未开启
	_, err = e.svc.Register(e.ctx, oauthlogin.RegisterInput{BindTicket: r.BindTicket, Password: testPassword})
	wantBiz(t, err, 422, 0)

	// 用密码登录已有账号并附带 bind_ticket → 自动绑定
	lr, err := e.a.Account.Login(e.ctx, account.LoginInput{Account: *m.Email, Password: testPassword, BindTicket: r.BindTicket, IP: "192.0.2.10"})
	if err != nil || lr.Bound != "alipay" || lr.BindErr != nil {
		t.Fatalf("登录后应完成绑定：%+v %v", lr, err)
	}
	id, err := store.IdentityGet(e.ctx, e.a.Pool, "alipay", "2021000000000001", "2088000000000011")
	if err != nil || id.MerchantID != m.ID {
		t.Fatalf("绑定关系不正确：%+v %v", id, err)
	}
	// 票据一次性
	_, err = e.svc.BindAfterLogin(e.ctx, m.ID, r.BindTicket, "192.0.2.10")
	wantBiz(t, err, 400, oauthlogin.CodeBindTicket)

	// 再次用支付宝登录：直接登录
	st2 := e.start(oauthlogin.StartInput{Provider: "alipay"})
	e.ali.users["ac-2"] = "2088000000000011"
	if _, err := e.svc.Callback(e.ctx, oauthlogin.CallbackInput{Provider: "alipay", State: st2.State, Code: "ac-2", Nonce: st2.Nonce}); err != nil {
		t.Fatal(err)
	}
	r2, err := e.finish(st2.State, st2.Nonce, 0)
	if err != nil || r2.Status != oauthlogin.FinishLogin || r2.Login.Merchant.ID != m.ID {
		t.Fatalf("已绑定应直接登录：%+v %v", r2, err)
	}
	if got := e.loginMethod(m.ID); got != "alipay" {
		t.Fatalf("登录日志的方式应为 alipay，得到 %q", got)
	}

	// 同一支付宝账号不能再绑给另一个商户
	m2 := e.merchant()
	st3 := e.start(oauthlogin.StartInput{Provider: "alipay", Purpose: oauthlogin.PurposeBind, MerchantID: m2.ID, Password: testPassword})
	e.ali.users["ac-3"] = "2088000000000011"
	if _, err := e.svc.Callback(e.ctx, oauthlogin.CallbackInput{Provider: "alipay", State: st3.State, Code: "ac-3", Nonce: st3.Nonce}); err != nil {
		t.Fatal(err)
	}
	_, err = e.finish(st3.State, st3.Nonce, m2.ID)
	wantBiz(t, err, 409, 0)
}

func TestAlipayUserInfoNickname(t *testing.T) {
	e := setup(t)
	e.conf(map[string]string{sysconf.KeyOAuthAlipayUserInfo: "1", sysconf.KeyOAuthUnboundMode: sysconf.OAuthUnboundRegister, sysconf.KeyRegOpen: "1"})
	st := e.start(oauthlogin.StartInput{Provider: "alipay"})
	if !strings.Contains(st.AuthorizeURL, "scope=auth_user") {
		t.Fatalf("开启取昵称时 scope 应为 auth_user：%s", st.AuthorizeURL)
	}
	e.ali.users["ac-n"] = "2088000000000021"
	if _, err := e.svc.Callback(e.ctx, oauthlogin.CallbackInput{Provider: "alipay", State: st.State, Code: "ac-n", Nonce: st.Nonce}); err != nil {
		t.Fatal(err)
	}
	r, err := e.finish(st.State, st.Nonce, 0)
	if err != nil || r.Status != oauthlogin.FinishUnbound || r.Nickname != "测试用户" || !r.CanRegister {
		t.Fatalf("应取得昵称并允许注册：%+v %v", r, err)
	}

	// 自动注册：密码太短被拒、票据保留；正确后注册并登录
	_, err = e.svc.Register(e.ctx, oauthlogin.RegisterInput{BindTicket: r.BindTicket, Password: "short"})
	wantBiz(t, err, 400, 0)
	lr, err := e.svc.Register(e.ctx, oauthlogin.RegisterInput{BindTicket: r.BindTicket, Password: testPassword, IP: "192.0.2.10"})
	if err != nil || lr.Merchant == nil || lr.Token == "" {
		t.Fatalf("第三方账号注册失败：%+v %v", lr, err)
	}
	id, err := store.IdentityOfMerchant(e.ctx, e.a.Pool, lr.Merchant.ID, "alipay")
	if err != nil || id.OpenID != "2088000000000021" || id.Nickname != "测试用户" {
		t.Fatalf("新商户应绑定支付宝账号：%+v %v", id, err)
	}
	// 票据已作废
	_, err = e.svc.Register(e.ctx, oauthlogin.RegisterInput{BindTicket: r.BindTicket, Password: testPassword})
	wantBiz(t, err, 400, oauthlogin.CodeBindTicket)
}

func TestAlipayResponseSignature(t *testing.T) {
	e := setup(t)
	for _, code := range []string{"unsigned", "badsign", "no-such-code"} {
		st := e.start(oauthlogin.StartInput{Provider: "alipay"})
		_, err := e.svc.Callback(e.ctx, oauthlogin.CallbackInput{Provider: "alipay", State: st.State, Code: code, Nonce: st.Nonce})
		wantBiz(t, err, 422, 0)
		r, err := e.finish(st.State, st.Nonce, 0)
		if err != nil || r.Status != oauthlogin.FinishCanceled {
			t.Fatalf("%s：应返回 canceled：%+v %v", code, r, err)
		}
		if strings.Contains(r.Message, "2088") {
			t.Fatalf("错误信息不应带上游数据：%s", r.Message)
		}
	}
	// 没有一个未签名 / 验签失败的身份被绑定或登录
	var n int64
	if err := e.a.Pool.QueryRow(e.ctx, `SELECT count(*) FROM merchant_identities`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("不应产生绑定：%d %v", n, err)
	}
}

func TestTOTPAccountNeedsSecondFactor(t *testing.T) {
	e := setup(t)
	secretB32, _, err := auth.TOTPGenerate("GoePay", "t")
	if err != nil {
		t.Fatal(err)
	}
	sealed := e.a.Secret.MustSeal(secretB32)
	m := e.merchant(func(m *model.Merchant) { m.TOTPEnabled = true; m.TOTPSecret = &sealed })
	e.bindWx(m, "openid-totp-1")

	st := e.start(oauthlogin.StartInput{Provider: "wechat"})
	e.wx.codes["code-t"] = "openid-totp-1"
	if _, err := e.svc.Callback(e.ctx, oauthlogin.CallbackInput{Provider: "wechat", State: st.State, Code: "code-t", Nonce: st.Nonce}); err != nil {
		t.Fatal(err)
	}
	r, err := e.finish(st.State, st.Nonce, 0)
	if err != nil || r.Status != oauthlogin.FinishTOTP || len(r.LoginTicket) != 64 || r.Login != nil {
		t.Fatalf("开启二次验证的账号应返回登录票据：%+v %v", r, err)
	}
	good, _ := auth.TOTPCode(secretB32, time.Now())
	lr, err := e.a.Account.Login(e.ctx, account.LoginInput{LoginTicket: r.LoginTicket, TOTPCode: good, IP: "192.0.2.10"})
	if err != nil || lr.Merchant.ID != m.ID {
		t.Fatalf("凭票据 + 动态码应登录成功：%v", err)
	}
}

func TestBindAndUnbindNeedPasswordAndSameSession(t *testing.T) {
	e := setup(t)
	m := e.merchant()
	other := e.merchant()

	_, err := e.svc.Start(e.ctx, oauthlogin.StartInput{Provider: "wechat", Purpose: oauthlogin.PurposeBind, MerchantID: m.ID, Password: "wrong-password"})
	wantBiz(t, err, 422, account.CodeBadPassword)
	_, err = e.svc.Start(e.ctx, oauthlogin.StartInput{Provider: "wechat", Purpose: oauthlogin.PurposeBind, Password: testPassword})
	wantBiz(t, err, 401, 0)

	st := e.start(oauthlogin.StartInput{Provider: "wechat", Purpose: oauthlogin.PurposeBind, MerchantID: m.ID, Password: testPassword})
	e.wx.codes["code-b"] = "openid-bind-1"
	if _, err := e.svc.Callback(e.ctx, oauthlogin.CallbackInput{Provider: "wechat", State: st.State, Code: "code-b", Nonce: st.Nonce}); err != nil {
		t.Fatal(err)
	}
	// 会话不是发起绑定的商户（或没有会话）：拒绝，且不消耗 state
	_, err = e.finish(st.State, st.Nonce, other.ID)
	wantBiz(t, err, 403, 0)
	_, err = e.finish(st.State, st.Nonce, 0)
	wantBiz(t, err, 403, 0)
	r, err := e.finish(st.State, st.Nonce, m.ID)
	if err != nil || r.Status != oauthlogin.FinishBound {
		t.Fatalf("应绑定成功：%+v %v", r, err)
	}
	bs, err := e.svc.Bindings(e.ctx, m.ID)
	if err != nil || len(bs) != 2 || bs[0].Provider != "wechat" || !bs[0].Bound || bs[1].Bound || !bs[0].Enabled {
		t.Fatalf("绑定列表不正确：%+v %v", bs, err)
	}
	var n int64
	_ = e.a.Pool.QueryRow(e.ctx, `SELECT count(*) FROM audit_logs WHERE actor_id = $1 AND action = $2`, m.ID, oauthlogin.ActionBind).Scan(&n)
	if n != 1 {
		t.Fatalf("绑定应写审计，得到 %d", n)
	}
	// 已绑定时不能再次发起绑定
	_, err = e.svc.Start(e.ctx, oauthlogin.StartInput{Provider: "wechat", Purpose: oauthlogin.PurposeBind, MerchantID: m.ID, Password: testPassword})
	wantBiz(t, err, 409, 0)

	// 解绑需要密码
	wantBiz(t, e.svc.Unbind(e.ctx, m.ID, "wechat", "wrong-password", "192.0.2.10"), 422, account.CodeBadPassword)
	if err := e.svc.Unbind(e.ctx, m.ID, "wechat", testPassword, "192.0.2.10"); err != nil {
		t.Fatalf("解绑失败：%v", err)
	}
	wantBiz(t, e.svc.Unbind(e.ctx, m.ID, "wechat", testPassword, "192.0.2.10"), 404, 0)
	if _, err := store.IdentityOfMerchant(e.ctx, e.a.Pool, m.ID, "wechat"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("解绑后不应再有绑定：%v", err)
	}
}

func TestSafeNext(t *testing.T) {
	for in, want := range map[string]string{
		"/merchant/orders":          "/merchant/orders",
		"/merchant/orders?page=2":   "/merchant/orders?page=2",
		"https://evil.example.com/": "",
		"//evil.example.com/":       "",
		"/merchant//evil":           "",
		"/merchant/../admin/":       "",
		"/admin/":                   "",
		"/merchant/\\evil":          "",
		"":                          "",
	} {
		if got := oauthlogin.SafeNext(in); got != want {
			t.Errorf("SafeNext(%q)=%q，期望 %q", in, got, want)
		}
	}
}
