package auth_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nodeloc/goepay/internal/cache"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
)

type env struct {
	a     *auth.Service
	pool  *pgxpool.Pool
	cache *cache.Cache
	mr    *miniredis.Miniredis
	clock *testutil.Clock
	ctx   context.Context
}

// newEnv 构造认证服务。withDB=false 时不连数据库（纯会话/限速/TOTP 测试）。
func newEnv(t *testing.T, withDB bool) *env {
	t.Helper()
	c, mr := testutil.NewMiniRedis(t)
	e := &env{cache: c, mr: mr, clock: testutil.NewClock(time.Now()), ctx: testutil.Ctx(t)}
	if withDB {
		e.pool = testutil.NewDB(t)
	}
	e.a = auth.New(auth.Deps{Pool: e.pool, Cache: c, Secret: testutil.NewSecret(t), Now: e.clock.Now}, auth.Options{})
	return e
}

// advance 同时推进业务时钟与 miniredis 的 TTL 时钟。
func (e *env) advance(d time.Duration) {
	e.clock.Advance(d)
	e.mr.FastForward(d)
}

func TestSessionLifecycle(t *testing.T) {
	e := newEnv(t, false)
	token, sess, err := e.a.CreateSession(e.ctx, auth.Session{Kind: auth.KindAdmin, SubjectID: 7, Name: "root", IsSuper: true, IP: "203.0.113.5", UA: strings.Repeat("u", 500)})
	if err != nil {
		t.Fatal(err)
	}
	if len(token) != 43 || sess.CSRF == "" || len(sess.UA) != 200 {
		t.Fatalf("token 应为 32 字节 base64url：len=%d sess=%+v", len(token), sess)
	}
	// Redis 里只有令牌的 SHA-256，没有令牌本身
	for _, k := range e.mr.Keys() {
		if strings.Contains(k, token) {
			t.Fatalf("Redis key 不应包含令牌原文：%s", k)
		}
		if v, err := e.mr.Get(k); err == nil && strings.Contains(v, token) {
			t.Fatalf("Redis 值不应包含令牌原文：%s", k)
		}
	}
	got, err := e.a.GetSession(e.ctx, auth.KindAdmin, token)
	if err != nil || got.SubjectID != 7 || got.Name != "root" || !got.IsSuper || got.CSRF != sess.CSRF {
		t.Fatalf("%+v %v", got, err)
	}
	// 类型不串：管理员令牌不能当商户令牌用
	if _, err := e.a.GetSession(e.ctx, auth.KindMerchant, token); !errors.Is(err, auth.ErrNoSession) {
		t.Fatalf("跨类型应无效：%v", err)
	}
	for _, bad := range []string{"", "short", token + "x", strings.Repeat("A", 43), strings.Repeat("A", 500)} {
		if _, err := e.a.GetSession(e.ctx, auth.KindAdmin, bad); !errors.Is(err, auth.ErrNoSession) {
			t.Errorf("令牌 %q 应无效：%v", bad, err)
		}
	}
	if err := e.a.DestroySession(e.ctx, auth.KindAdmin, token); err != nil {
		t.Fatal(err)
	}
	if _, err := e.a.GetSession(e.ctx, auth.KindAdmin, token); !errors.Is(err, auth.ErrNoSession) {
		t.Fatalf("注销后应无效：%v", err)
	}
	if _, _, err := e.a.CreateSession(e.ctx, auth.Session{Kind: "other", SubjectID: 1}); err == nil {
		t.Fatal("未知类型应报错")
	}
	if _, _, err := e.a.CreateSession(e.ctx, auth.Session{Kind: auth.KindAdmin}); err == nil {
		t.Fatal("缺少主体应报错")
	}
}

func TestSessionSlidingAndAbsoluteExpiry(t *testing.T) {
	e := newEnv(t, false)
	token, _, _ := e.a.CreateSession(e.ctx, auth.Session{Kind: auth.KindAdmin, SubjectID: 1, Name: "a"})

	// 持续活跃：每 90 分钟访问一次（空闲期 2 小时），会话一直有效
	for i := 0; i < 5; i++ {
		e.advance(90 * time.Minute)
		if _, err := e.a.GetSession(e.ctx, auth.KindAdmin, token); err != nil {
			t.Fatalf("第 %d 次续期后应有效：%v", i, err)
		}
	}
	// 空闲超过 2 小时：过期
	e.advance(2*time.Hour + time.Minute)
	if _, err := e.a.GetSession(e.ctx, auth.KindAdmin, token); !errors.Is(err, auth.ErrNoSession) {
		t.Fatalf("空闲过期：%v", err)
	}

	// 绝对有效期 7 天：即使一直活跃也会过期
	token, _, _ = e.a.CreateSession(e.ctx, auth.Session{Kind: auth.KindAdmin, SubjectID: 1, Name: "a"})
	for elapsed := time.Duration(0); elapsed < 7*24*time.Hour-time.Hour; elapsed += time.Hour {
		e.advance(time.Hour)
		if _, err := e.a.GetSession(e.ctx, auth.KindAdmin, token); err != nil {
			t.Fatalf("活跃 %v 时应有效：%v", elapsed, err)
		}
	}
	e.advance(2 * time.Hour)
	if _, err := e.a.GetSession(e.ctx, auth.KindAdmin, token); !errors.Is(err, auth.ErrNoSession) {
		t.Fatalf("超过绝对有效期应失效：%v", err)
	}

	// 商户空闲期 12 小时
	mt, _, _ := e.a.CreateSession(e.ctx, auth.Session{Kind: auth.KindMerchant, SubjectID: 1001, Name: "m"})
	e.advance(11 * time.Hour)
	if _, err := e.a.GetSession(e.ctx, auth.KindMerchant, mt); err != nil {
		t.Fatalf("商户 11 小时内应有效：%v", err)
	}
	e.advance(13 * time.Hour)
	if _, err := e.a.GetSession(e.ctx, auth.KindMerchant, mt); !errors.Is(err, auth.ErrNoSession) {
		t.Fatalf("商户空闲过期：%v", err)
	}
}

func TestRevokeAll(t *testing.T) {
	e := newEnv(t, false)
	var mine []string
	for i := 0; i < 3; i++ {
		tok, _, _ := e.a.CreateSession(e.ctx, auth.Session{Kind: auth.KindMerchant, SubjectID: 1001, Name: "m"})
		mine = append(mine, tok)
	}
	otherMerchant, _, _ := e.a.CreateSession(e.ctx, auth.Session{Kind: auth.KindMerchant, SubjectID: 1002, Name: "n"})
	sameIDAdmin, _, _ := e.a.CreateSession(e.ctx, auth.Session{Kind: auth.KindAdmin, SubjectID: 1001, Name: "a"})

	n, err := e.a.RevokeAll(e.ctx, auth.KindMerchant, 1001)
	if err != nil || n != 3 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	for _, tok := range mine {
		if _, err := e.a.GetSession(e.ctx, auth.KindMerchant, tok); !errors.Is(err, auth.ErrNoSession) {
			t.Fatalf("吊销后应无效：%v", err)
		}
	}
	if _, err := e.a.GetSession(e.ctx, auth.KindMerchant, otherMerchant); err != nil {
		t.Fatalf("其它商户不受影响：%v", err)
	}
	if _, err := e.a.GetSession(e.ctx, auth.KindAdmin, sameIDAdmin); err != nil {
		t.Fatalf("同 ID 的管理员不受影响：%v", err)
	}
	if n, _ := e.a.RevokeAll(e.ctx, auth.KindMerchant, 1001); n != 0 {
		t.Fatalf("重复吊销 n=%d", n)
	}
}

func TestLoginThrottleLadder(t *testing.T) {
	e := newEnv(t, false)
	const acct, ip = "Root ", "203.0.113.50"
	if err := e.a.CheckLogin(e.ctx, auth.KindAdmin, acct, ip); err != nil {
		t.Fatal(err)
	}
	// 前 4 次失败不锁定，并告知剩余次数
	for i := int64(1); i <= 4; i++ {
		res, err := e.a.LoginFailed(e.ctx, auth.KindAdmin, acct, ip)
		if err != nil || res.Fails != i || res.LockedFor != 0 || res.Remaining != 5-i {
			t.Fatalf("第 %d 次：%+v %v", i, res, err)
		}
	}
	// 第 5 次：锁 1 分钟；账号大小写/空白不敏感
	res, _ := e.a.LoginFailed(e.ctx, auth.KindAdmin, "root", ip)
	if res.LockedFor != time.Minute || res.Remaining != 0 {
		t.Fatalf("第 5 次应锁 1 分钟：%+v", res)
	}
	err := e.a.CheckLogin(e.ctx, auth.KindAdmin, "ROOT", ip)
	if !errors.Is(err, model.ErrLoginLocked) {
		t.Fatalf("锁定期内同一来源应被拒：%v", err)
	}
	if be, _ := model.AsBizError(err); be.HTTPStatus != 429 || !strings.Contains(be.Msg, "分钟") {
		t.Fatalf("应为 429 且提示等待时间：%+v", be)
	}
	// 只锁这个来源：同一账号从其它 IP 不受影响（防止任何人把别人的账号锁住）
	if err := e.a.CheckLogin(e.ctx, auth.KindAdmin, "ROOT", "198.51.100.1"); err != nil {
		t.Fatalf("其它来源不应被锁：%v", err)
	}
	// 其它账号、商户同名账号不受影响
	if err := e.a.CheckLogin(e.ctx, auth.KindAdmin, "alice", "198.51.100.1"); err != nil {
		t.Fatalf("其它账号不应被锁：%v", err)
	}
	if err := e.a.CheckLogin(e.ctx, auth.KindMerchant, "root", "198.51.100.1"); err != nil {
		t.Fatalf("不同主体类型不应互相影响：%v", err)
	}
	// 锁定到期后可再试；继续失败则阶梯升级
	e.advance(61 * time.Second)
	if err := e.a.CheckLogin(e.ctx, auth.KindAdmin, acct, ip); err != nil {
		t.Fatalf("锁定到期应放行：%v", err)
	}
	for i := 6; i <= 7; i++ {
		res, _ = e.a.LoginFailed(e.ctx, auth.KindAdmin, acct, ip)
		if res.LockedFor != time.Minute {
			t.Fatalf("第 %d 次仍在第一档：%+v", i, res)
		}
		e.advance(61 * time.Second)
	}
	res, _ = e.a.LoginFailed(e.ctx, auth.KindAdmin, acct, ip)
	if res.Fails != 8 || res.LockedFor != 5*time.Minute {
		t.Fatalf("第 8 次应锁 5 分钟：%+v", res)
	}
	// 登录成功清零（本来源）
	if err := e.a.LoginSucceededFrom(e.ctx, auth.KindAdmin, acct, ip); err != nil {
		t.Fatal(err)
	}
	if err := e.a.CheckLogin(e.ctx, auth.KindAdmin, acct, ip); err != nil {
		t.Fatalf("成功后应解除锁定：%v", err)
	}
	if res, _ := e.a.LoginFailed(e.ctx, auth.KindAdmin, acct, ip); res.Fails != 1 || res.AccountFail != 1 {
		t.Fatalf("成功后计数应清零：%+v", res)
	}
}

// 回归（安全审查 M2）：攻击者从另一个 IP 狂输错误口令，只会锁住攻击者自己的来源；
// 账号维度（不分来源）只做渐进延迟，真正的用户在自己的 IP 上仍能登录。
func TestLoginLockoutScopedToSource(t *testing.T) {
	e := newEnv(t, false)
	var delays []time.Duration
	e.a.SetLoginDelayForTest(func(_ context.Context, d time.Duration) { delays = append(delays, d) })
	const acct, attacker, user = "admin", "203.0.113.66", "198.51.100.20"
	for i := 0; i < 30; i++ {
		_, _ = e.a.LoginFailed(e.ctx, auth.KindAdmin, acct, attacker)
	}
	if err := e.a.CheckLogin(e.ctx, auth.KindAdmin, acct, attacker); !errors.Is(err, model.ErrLoginLocked) {
		t.Fatalf("攻击者的来源应被锁：%v", err)
	}
	delays = nil
	if err := e.a.CheckLogin(e.ctx, auth.KindAdmin, acct, user); err != nil {
		t.Fatalf("真正的用户从自己的 IP 应能继续登录：%v", err)
	}
	// 30 次失败超过账号维度的阈值 10：渐进延迟，封顶 5 秒
	if len(delays) != 1 || delays[0] != 5*time.Second {
		t.Fatalf("账号维度应只做渐进延迟：%v", delays)
	}
	if err := e.a.LoginSucceededFrom(e.ctx, auth.KindAdmin, acct, user); err != nil {
		t.Fatal(err)
	}
	delays = nil
	if err := e.a.CheckLogin(e.ctx, auth.KindAdmin, acct, user); err != nil || len(delays) != 0 {
		t.Fatalf("登录成功后不再延迟：%v %v", err, delays)
	}
	// 成功登录不解除攻击者来源上的锁定；管理员手动解锁会清掉所有来源
	if err := e.a.CheckLogin(e.ctx, auth.KindAdmin, acct, attacker); !errors.Is(err, model.ErrLoginLocked) {
		t.Fatalf("其它来源的锁定应保留：%v", err)
	}
	for i := 0; i < 5; i++ {
		_, _ = e.a.LoginFailed(e.ctx, auth.KindAdmin, acct, user)
	}
	if err := e.a.Unlock(e.ctx, auth.KindAdmin, acct); err != nil {
		t.Fatal(err)
	}
	if err := e.a.CheckLogin(e.ctx, auth.KindAdmin, acct, user); err != nil {
		t.Fatalf("手动解锁后应放行：%v", err)
	}
	// IP 维度的锁（攻击者 30 次 ≥ 20）不受账号解锁影响
	if err := e.a.CheckLogin(e.ctx, auth.KindAdmin, "other", attacker); !errors.Is(err, model.ErrLoginLocked) {
		t.Fatalf("IP 维度的锁定应保留：%v", err)
	}
}

func TestLoginThrottleByIP(t *testing.T) {
	e := newEnv(t, false)
	const ip = "203.0.113.77"
	// 同一 IP 对 20 个不同账号各失败一次（撞库）：账号都没到阈值，但 IP 被锁
	var res auth.FailResult
	for i := 0; i < 20; i++ {
		res, _ = e.a.LoginFailed(e.ctx, auth.KindMerchant, "user"+string(rune('a'+i))+"@example.com", ip)
	}
	if res.LockedFor != 5*time.Minute {
		t.Fatalf("第 20 次应触发 IP 锁定：%+v", res)
	}
	if err := e.a.CheckLogin(e.ctx, auth.KindMerchant, "fresh@example.com", ip); !errors.Is(err, model.ErrLoginLocked) {
		t.Fatalf("被锁 IP 换账号也应被拒：%v", err)
	}
	if err := e.a.CheckLogin(e.ctx, auth.KindMerchant, "fresh@example.com", "198.51.100.9"); err != nil {
		t.Fatalf("其它 IP 不受影响：%v", err)
	}
	// 某账号登录成功不会清掉 IP 计数
	_ = e.a.LoginSucceeded(e.ctx, auth.KindMerchant, "usera@example.com")
	if err := e.a.CheckLogin(e.ctx, auth.KindMerchant, "usera@example.com", ip); !errors.Is(err, model.ErrLoginLocked) {
		t.Fatalf("IP 锁定不应被账号登录成功解除：%v", err)
	}
	// Redis 故障：返回普通错误而不是放行
	e.mr.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := e.a.CheckLogin(ctx, auth.KindMerchant, "x", ip); err == nil || errors.Is(err, model.ErrLoginLocked) {
		t.Fatalf("Redis 故障应返回内部错误：%v", err)
	}
}

func TestTOTP(t *testing.T) {
	e := newEnv(t, false)
	secretB32, url, err := auth.TOTPGenerate("GoePay 演示", "root")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(url, "otpauth://totp/") || !strings.Contains(url, "secret="+secretB32) {
		t.Fatalf("otpauth 地址不对：%s", url)
	}
	now := e.clock.Now()
	code, _ := auth.TOTPCode(secretB32, now)
	if !e.a.TOTPVerify(e.ctx, auth.KindAdmin, 1, secretB32, " "+code[:3]+" "+code[3:]+" ") {
		t.Fatal("正确的动态码（带空格）应通过")
	}
	// 防重放：同一个码不能用第二次；但不同主体互不影响
	if e.a.TOTPVerify(e.ctx, auth.KindAdmin, 1, secretB32, code) {
		t.Fatal("同一动态码不能重复使用")
	}
	if !e.a.TOTPVerify(e.ctx, auth.KindAdmin, 2, secretB32, code) {
		t.Fatal("其它主体不受影响")
	}
	// 允许前后一个步长的时钟偏差，超出则拒绝
	prev, _ := auth.TOTPCode(secretB32, now.Add(-30*time.Second))
	if prev != code && !e.a.TOTPVerify(e.ctx, auth.KindAdmin, 3, secretB32, prev) {
		t.Fatal("上一个步长的码应通过")
	}
	old, _ := auth.TOTPCode(secretB32, now.Add(-5*time.Minute))
	if e.a.TOTPVerify(e.ctx, auth.KindAdmin, 4, secretB32, old) {
		t.Fatal("5 分钟前的码应被拒绝")
	}
	for _, bad := range []string{"", "12345", "1234567", "abcdef", "000000"} {
		if bad == code {
			continue
		}
		if e.a.TOTPVerify(e.ctx, auth.KindAdmin, 5, secretB32, bad) {
			t.Errorf("%q 不应通过", bad)
		}
	}
	if e.a.TOTPVerify(e.ctx, auth.KindAdmin, 6, "", code) {
		t.Fatal("空密钥不应通过")
	}

	// 密文密钥
	sealed := testutil.NewSecret(t).MustSeal(secretB32)
	e.advance(31 * time.Second)
	next, _ := auth.TOTPCode(secretB32, e.clock.Now())
	if !e.a.TOTPVerifySealed(e.ctx, auth.KindMerchant, 1001, &sealed, next) {
		t.Fatal("密文密钥校验应通过")
	}
	if e.a.TOTPVerifySealed(e.ctx, auth.KindMerchant, 1001, nil, next) {
		t.Fatal("未设置密钥不应通过")
	}
	garbage := "enc:v1:AAAA"
	if e.a.TOTPVerifySealed(e.ctx, auth.KindMerchant, 1001, &garbage, next) {
		t.Fatal("密钥解密失败不应通过")
	}
}

// ---------------------------------------------------------------- 中间件

func doReq(h http.Handler, method, path string, mut func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, nil)
	if mut != nil {
		mut(r)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func bodyCode(t *testing.T, w *httptest.ResponseRecorder) int {
	t.Helper()
	var env struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("响应不是 JSON 信封：%s", w.Body.String())
	}
	return env.Code
}

func TestRequireAdminMiddleware(t *testing.T) {
	e := newEnv(t, false)
	var seen *auth.Session
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = auth.AdminFrom(r.Context())
		if auth.MerchantFrom(r.Context()) != nil || auth.MerchantID(r.Context()) != 0 {
			t.Error("管理员会话不应被当作商户会话")
		}
		w.WriteHeader(204)
	})
	refund := e.a.RequireAdmin(model.PermOrderRefund)(ok)
	anyAdmin := e.a.RequireAdmin()(ok)
	super := e.a.RequireSuper(ok)

	opTok, opSess, _ := e.a.CreateSession(e.ctx, auth.Session{Kind: auth.KindAdmin, SubjectID: 2, Name: "op", Perms: []string{model.PermOrderView}})
	rfTok, rfSess, _ := e.a.CreateSession(e.ctx, auth.Session{Kind: auth.KindAdmin, SubjectID: 3, Name: "rf", Perms: []string{model.PermOrderView, model.PermOrderRefund}})
	suTok, suSess, _ := e.a.CreateSession(e.ctx, auth.Session{Kind: auth.KindAdmin, SubjectID: 1, Name: "root", IsSuper: true})
	mTok, mSess, _ := e.a.CreateSession(e.ctx, auth.Session{Kind: auth.KindMerchant, SubjectID: 1001, Name: "m"})
	with := func(cookie, tok, csrf string) func(*http.Request) {
		return func(r *http.Request) {
			r.AddCookie(&http.Cookie{Name: cookie, Value: tok})
			if csrf != "" {
				r.Header.Set(auth.CSRFHeader, csrf)
			}
		}
	}

	// 未登录 / 伪造令牌 → 401
	if w := doReq(refund, "GET", "/x", nil); w.Code != 401 || bodyCode(t, w) != 401 {
		t.Fatalf("未登录：%d %s", w.Code, w.Body)
	}
	w := doReq(refund, "GET", "/x", with(auth.CookieAdmin, strings.Repeat("z", 43), ""))
	if w.Code != 401 || !strings.Contains(w.Header().Get("Set-Cookie"), "Max-Age=0") {
		t.Fatalf("伪造令牌应 401 并清除 Cookie：%d %v", w.Code, w.Header())
	}
	// 商户令牌放进管理员 Cookie → 401
	if w := doReq(refund, "GET", "/x", with(auth.CookieAdmin, mTok, "")); w.Code != 401 {
		t.Fatalf("商户令牌不能访问后台：%d", w.Code)
	}
	// 权限不足 → 403
	if w := doReq(refund, "GET", "/x", with(auth.CookieAdmin, opTok, "")); w.Code != 403 {
		t.Fatalf("缺少权限：%d", w.Code)
	}
	// 有权限的 GET 不需要 CSRF
	if w := doReq(refund, "GET", "/x", with(auth.CookieAdmin, rfTok, "")); w.Code != 204 || seen == nil || seen.SubjectID != 3 {
		t.Fatalf("有权限：%d", w.Code)
	}
	// 写操作必须带正确的 CSRF 头
	if w := doReq(refund, "POST", "/x", with(auth.CookieAdmin, rfTok, "")); w.Code != 403 {
		t.Fatalf("缺少 CSRF：%d", w.Code)
	}
	if w := doReq(refund, "POST", "/x", with(auth.CookieAdmin, rfTok, opSess.CSRF)); w.Code != 403 {
		t.Fatalf("别人的 CSRF：%d", w.Code)
	}
	for _, m := range []string{"POST", "PUT", "PATCH", "DELETE"} {
		if w := doReq(refund, m, "/x", with(auth.CookieAdmin, rfTok, rfSess.CSRF)); w.Code != 204 {
			t.Fatalf("%s 带 CSRF 应通过：%d", m, w.Code)
		}
	}
	// 超管拥有全部权限
	if w := doReq(refund, "POST", "/x", with(auth.CookieAdmin, suTok, suSess.CSRF)); w.Code != 204 {
		t.Fatalf("超管：%d", w.Code)
	}
	if w := doReq(super, "GET", "/x", with(auth.CookieAdmin, suTok, "")); w.Code != 204 {
		t.Fatalf("RequireSuper 超管：%d", w.Code)
	}
	if w := doReq(super, "GET", "/x", with(auth.CookieAdmin, rfTok, "")); w.Code != 403 {
		t.Fatalf("RequireSuper 普通管理员：%d", w.Code)
	}
	if w := doReq(anyAdmin, "GET", "/x", with(auth.CookieAdmin, opTok, "")); w.Code != 204 {
		t.Fatalf("RequireAdmin() 任意管理员：%d", w.Code)
	}

	// 商户中间件
	var mid int64
	mh := e.a.RequireMerchant(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mid = auth.MerchantID(r.Context())
		if auth.AdminFrom(r.Context()) != nil {
			t.Error("商户会话不应被当作管理员会话")
		}
		w.WriteHeader(204)
	}))
	if w := doReq(mh, "GET", "/x", with(auth.CookieMerchant, mTok, "")); w.Code != 204 || mid != 1001 {
		t.Fatalf("商户 GET：%d mid=%d", w.Code, mid)
	}
	if w := doReq(mh, "POST", "/x", with(auth.CookieMerchant, mTok, "")); w.Code != 403 {
		t.Fatalf("商户 POST 缺 CSRF：%d", w.Code)
	}
	if w := doReq(mh, "POST", "/x", with(auth.CookieMerchant, mTok, mSess.CSRF)); w.Code != 204 {
		t.Fatalf("商户 POST：%d", w.Code)
	}
	if w := doReq(mh, "GET", "/x", with(auth.CookieMerchant, suTok, "")); w.Code != 401 {
		t.Fatalf("管理员令牌不能访问商户中心：%d", w.Code)
	}
	if w := doReq(mh, "GET", "/x", nil); w.Code != 401 {
		t.Fatalf("未登录：%d", w.Code)
	}

	// 吊销后立即失效
	_, _ = e.a.RevokeAll(e.ctx, auth.KindAdmin, 3)
	if w := doReq(refund, "GET", "/x", with(auth.CookieAdmin, rfTok, "")); w.Code != 401 {
		t.Fatalf("吊销后：%d", w.Code)
	}
	// 退出登录
	lw := httptest.NewRecorder()
	lr := httptest.NewRequest("POST", "/logout", nil)
	lr.AddCookie(&http.Cookie{Name: auth.CookieAdmin, Value: suTok})
	e.a.Logout(lw, lr, auth.KindAdmin)
	if !strings.Contains(lw.Header().Get("Set-Cookie"), "gp_admin=;") {
		t.Fatalf("退出应清 Cookie：%v", lw.Header())
	}
	if w := doReq(super, "GET", "/x", with(auth.CookieAdmin, suTok, "")); w.Code != 401 {
		t.Fatalf("退出后：%d", w.Code)
	}
	// Redis 故障 → 503，而不是放行或 500 泄露细节
	e.mr.Close()
	if w := doReq(anyAdmin, "GET", "/x", with(auth.CookieAdmin, opTok, "")); w.Code != 503 || strings.Contains(w.Body.String(), "dial") {
		t.Fatalf("Redis 故障：%d %s", w.Code, w.Body)
	}

	defer func() {
		if recover() == nil {
			t.Error("未定义的权限点应在装配路由时 panic")
		}
	}()
	e.a.RequireAdmin("order.typo")
}

func TestCookieAttributes(t *testing.T) {
	c, _ := testutil.NewMiniRedis(t)
	prod := auth.New(auth.Deps{Cache: c, Secret: testutil.NewSecret(t)}, auth.Options{CookieSecure: true})
	w := httptest.NewRecorder()
	prod.SetCookie(w, auth.KindAdmin, "tok")
	sc := w.Header().Get("Set-Cookie")
	for _, want := range []string{"gp_admin=tok", "HttpOnly", "Secure", "SameSite=Lax", "Path=/"} {
		if !strings.Contains(sc, want) {
			t.Errorf("Cookie 缺少 %s：%s", want, sc)
		}
	}
	dev := auth.New(auth.Deps{Cache: c, Secret: testutil.NewSecret(t)}, auth.Options{})
	w = httptest.NewRecorder()
	dev.SetCookie(w, auth.KindMerchant, "tok")
	sc = w.Header().Get("Set-Cookie")
	if !strings.Contains(sc, "gp_merchant=tok") || strings.Contains(sc, "Secure") || !strings.Contains(sc, "HttpOnly") {
		t.Errorf("开发环境 Cookie：%s", sc)
	}
}

// ---------------------------------------------------------------- 管理员登录流程（需要数据库）

func TestAdminLoginFlow(t *testing.T) {
	e := newEnv(t, true)
	hash, _ := auth.HashPassword("Sup3r-secret")
	admin := testutil.NewAdmin(t, e.pool, func(a *model.AdminUser) {
		a.Username = "root"
		a.PasswordHash = hash
		a.IsSuper = false
		a.Permissions = []string{model.PermOrderView}
	})
	in := auth.AdminLoginInput{Username: " root ", Password: "Sup3r-secret", IP: "203.0.113.8", UA: "test-agent"}

	token, sess, err := e.a.AdminLogin(e.ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if sess.SubjectID != admin.ID || sess.Name != "root" || sess.IsSuper || len(sess.Perms) != 1 || sess.IP != "203.0.113.8" {
		t.Fatalf("%+v", sess)
	}
	if got, err := e.a.GetSession(e.ctx, auth.KindAdmin, token); err != nil || got.SubjectID != admin.ID {
		t.Fatalf("登录后会话应可用：%v", err)
	}
	a2, _ := store.AdminGet(e.ctx, e.pool, admin.ID)
	if a2.LastLoginAt == nil || a2.LastLoginIP == nil || *a2.LastLoginIP != "203.0.113.8" {
		t.Fatalf("应记录登录时间与 IP：%+v", a2)
	}

	// 口令错误与账号不存在：同样的 401 文案
	bad := in
	bad.Password = "wrong-password"
	_, _, err1 := e.a.AdminLogin(e.ctx, bad)
	ghost := in
	ghost.Username = "nobody"
	_, _, err2 := e.a.AdminLogin(e.ctx, ghost)
	b1, _ := model.AsBizError(err1)
	b2, _ := model.AsBizError(err2)
	if b1 == nil || b2 == nil || b1.HTTPStatus != 401 || b1.Msg != b2.Msg {
		t.Fatalf("两种失败应不可区分：%v / %v", err1, err2)
	}
	if _, _, err := e.a.AdminLogin(e.ctx, auth.AdminLoginInput{Username: "root"}); err == nil {
		t.Fatal("缺少口令应报错")
	}

	// 审计：1 次成功 + 2 次失败，且不含口令
	logs, total, _ := store.AuditList(e.ctx, e.pool, store.AuditFilter{}, store.Page{})
	if total != 3 {
		t.Fatalf("审计条数 %d", total)
	}
	for _, l := range logs {
		if strings.Contains(string(l.Detail), "Sup3r") || strings.Contains(string(l.Detail), "wrong-password") {
			t.Fatalf("审计日志不得包含口令：%s", l.Detail)
		}
	}

	// 禁用账号：口令正确也拒绝，文案与口令错误一致
	_, _ = store.AdminUpdate(e.ctx, e.pool, admin.ID, store.Fields{"status": model.StatusOff})
	if _, _, err := e.a.AdminLogin(e.ctx, in); err == nil || err.Error() != b1.Msg {
		t.Fatalf("禁用账号：%v", err)
	}
	_, _ = store.AdminUpdate(e.ctx, e.pool, admin.ID, store.Fields{"status": model.StatusOn})

	// 连续失败触发锁定：第 5 次失败起返回 429，之后口令正确也进不去
	_ = e.a.LoginSucceeded(e.ctx, auth.KindAdmin, "root")
	var last error
	for i := 0; i < 5; i++ {
		_, _, last = e.a.AdminLogin(e.ctx, bad)
	}
	if !errors.Is(last, model.ErrLoginLocked) {
		t.Fatalf("第 5 次失败应返回锁定：%v", last)
	}
	if _, _, err := e.a.AdminLogin(e.ctx, in); !errors.Is(err, model.ErrLoginLocked) {
		t.Fatalf("锁定期内正确口令也应被拒：%v", err)
	}
	e.advance(61 * time.Second)
	if _, _, err := e.a.AdminLogin(e.ctx, in); err != nil {
		t.Fatalf("锁定到期后应可登录：%v", err)
	}
}

func TestAdminLoginUpgradesBcryptAndTOTP(t *testing.T) {
	e := newEnv(t, true)
	// 导入的 bcrypt 口令（PHP 生成的 $2y$，虚构口令 admin888）
	const phpHash = "$2y$10$kgZaiWdWcyVDuTZzLUTtJOa9R5.jHamoXDzov8PdviOMPKRUzVyTe"
	admin := testutil.NewAdmin(t, e.pool, func(a *model.AdminUser) { a.Username = "legacy"; a.PasswordHash = phpHash })
	in := auth.AdminLoginInput{Username: "legacy", Password: "admin888", IP: "203.0.113.8"}
	if _, _, err := e.a.AdminLogin(e.ctx, in); err != nil {
		t.Fatal(err)
	}
	got, _ := store.AdminGet(e.ctx, e.pool, admin.ID)
	if !strings.HasPrefix(got.PasswordHash, "$argon2id$") {
		t.Fatalf("登录成功后应升级为 argon2id：%s", got.PasswordHash[:10])
	}
	if _, _, err := e.a.AdminLogin(e.ctx, in); err != nil {
		t.Fatalf("升级后原口令仍可登录：%v", err)
	}

	// 开启 TOTP
	secretB32, _, _ := auth.TOTPGenerate("GoePay", "legacy")
	sealed := testutil.NewSecret(t).MustSeal(secretB32)
	_, _ = store.AdminUpdate(e.ctx, e.pool, admin.ID, store.Fields{"totp_secret": sealed, "totp_enabled": true})

	_, _, err := e.a.AdminLogin(e.ctx, in)
	if !errors.Is(err, model.ErrNeedTOTP) {
		t.Fatalf("缺动态码应返回 ErrNeedTOTP：%v", err)
	}
	wrong := in
	wrong.TOTPCode = "000000"
	if code, _ := auth.TOTPCode(secretB32, e.clock.Now()); code == "000000" {
		wrong.TOTPCode = "111111"
	}
	if _, _, err := e.a.AdminLogin(e.ctx, wrong); err == nil || errors.Is(err, model.ErrNeedTOTP) {
		t.Fatalf("动态码错误：%v", err)
	}
	// 口令错误时不应提示需要动态码（否则可用来验证口令是否正确之外，还会跳过失败计数）
	badPw := in
	badPw.Password = "nope-nope"
	if _, _, err := e.a.AdminLogin(e.ctx, badPw); errors.Is(err, model.ErrNeedTOTP) {
		t.Fatal("口令错误时不应返回 ErrNeedTOTP")
	}
	okIn := in
	okIn.TOTPCode, _ = auth.TOTPCode(secretB32, e.clock.Now())
	if _, _, err := e.a.AdminLogin(e.ctx, okIn); err != nil {
		t.Fatalf("正确动态码应登录成功：%v", err)
	}
	// 同一动态码重放被拒
	if _, _, err := e.a.AdminLogin(e.ctx, okIn); err == nil {
		t.Fatal("动态码重放应被拒")
	}
}

func TestAdminPasswordChangeRevokesSessions(t *testing.T) {
	e := newEnv(t, true)
	hash, _ := auth.HashPassword("old-password-1")
	admin := testutil.NewAdmin(t, e.pool, func(a *model.AdminUser) { a.Username = "root"; a.PasswordHash = hash })
	tok, _, err := e.a.AdminLogin(e.ctx, auth.AdminLoginInput{Username: "root", Password: "old-password-1", IP: "203.0.113.8"})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.a.AdminChangePassword(e.ctx, admin.ID, "wrong-old", "new-password-2"); err == nil {
		t.Fatal("旧口令错误应拒绝")
	}
	if err := e.a.AdminChangePassword(e.ctx, admin.ID, "old-password-1", "short"); err == nil {
		t.Fatal("新口令过短应拒绝")
	}
	if _, err := e.a.GetSession(e.ctx, auth.KindAdmin, tok); err != nil {
		t.Fatalf("改密失败不应吊销会话：%v", err)
	}
	if err := e.a.AdminChangePassword(e.ctx, admin.ID, "old-password-1", "new-password-2"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.a.GetSession(e.ctx, auth.KindAdmin, tok); !errors.Is(err, auth.ErrNoSession) {
		t.Fatalf("改密后旧会话必须失效：%v", err)
	}
	if _, _, err := e.a.AdminLogin(e.ctx, auth.AdminLoginInput{Username: "root", Password: "old-password-1", IP: "203.0.113.8"}); err == nil {
		t.Fatal("旧口令不应再能登录")
	}
	if _, _, err := e.a.AdminLogin(e.ctx, auth.AdminLoginInput{Username: "root", Password: "new-password-2", IP: "203.0.113.8"}); err != nil {
		t.Fatalf("新口令应可登录：%v", err)
	}
	if err := e.a.AdminSetPassword(e.ctx, 999999, "whatever-123"); err == nil {
		t.Fatal("不存在的管理员")
	}
}

func TestAuditHelper(t *testing.T) {
	e := newEnv(t, true)
	r := httptest.NewRequest("POST", "/admin/api/merchants/1001/balance", nil)
	r.RemoteAddr = "203.0.113.20:5555"
	r = r.WithContext(auth.WithSession(r.Context(), &auth.Session{Kind: auth.KindAdmin, SubjectID: 9, Name: "root"}))
	e.a.Audit(r, "merchant.balance", "1001", map[string]any{"amount": "10.00", "direction": 1})
	// 未登录的请求记为系统
	e.a.Audit(httptest.NewRequest("GET", "/", nil), "probe", "", nil)

	logs, total, err := store.AuditList(e.ctx, e.pool, store.AuditFilter{}, store.Page{})
	if err != nil || total != 2 {
		t.Fatalf("%d %v", total, err)
	}
	first := logs[1]
	if first.ActorType != model.ActorAdmin || first.ActorID != 9 || first.Action != "merchant.balance" || first.Target != "1001" || first.IP != "203.0.113.20" {
		t.Fatalf("%+v", first)
	}
	if !strings.Contains(string(first.Detail), `"amount": "10.00"`) && !strings.Contains(string(first.Detail), `"amount":"10.00"`) {
		t.Fatalf("detail=%s", first.Detail)
	}
	if logs[0].ActorType != model.ActorSystem || string(logs[0].Detail) != "{}" {
		t.Fatalf("%+v", logs[0])
	}
}
