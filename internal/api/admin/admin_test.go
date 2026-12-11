package admin_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/go-chi/chi/v5"

	"github.com/nodeloc/goepay/internal/api/admin"
	"github.com/nodeloc/goepay/internal/app"
	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/mock"
	"github.com/nodeloc/goepay/internal/config"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/service/ledger"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
	"github.com/nodeloc/goepay/internal/testutil/apptest"
)

// 测试统一使用的登录密码及其哈希（argon2id 计算较慢，全包只算一次）。
const testPassword = "Passw0rd-for-test"

var (
	hashOnce sync.Once
	testHash string

	pluginOnce sync.Once
)

func passwordHash(t testing.TB) string {
	t.Helper()
	hashOnce.Do(func() {
		h, err := auth.HashPassword(testPassword)
		if err != nil {
			t.Fatalf("计算密码哈希失败：%v", err)
		}
		testHash = h
	})
	return testHash
}

// 通道注册表是进程级的：mock 通道全包只注册一次。
func registerMock() {
	pluginOnce.Do(func() {
		if _, ok := channel.Get("mock"); !ok {
			channel.Register(mock.New(channel.Deps{}))
		}
	})
}

// ---------------------------------------------------------------- 环境

type env struct {
	t   *testing.T
	a   *app.App
	mr  *miniredis.Miniredis
	srv *httptest.Server
	ctx context.Context
}

func setup(t *testing.T, opts ...func(*config.Config)) *env {
	t.Helper()
	registerMock()
	a, mr := apptest.NewWithRedis(t, opts...)
	r := chi.NewRouter()
	admin.Mount(r, a)
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	return &env{t: t, a: a, mr: mr, srv: srv, ctx: testutil.Ctx(t)}
}

func (e *env) conf(kv map[string]string) {
	e.t.Helper()
	if err := e.a.Conf.SetMany(e.ctx, kv); err != nil {
		e.t.Fatalf("保存配置失败：%v", err)
	}
}

// newAdmin 创建一个可以用 testPassword 登录的管理员；perms 为空时是超级管理员。
func (e *env) newAdmin(perms ...string) *model.AdminUser {
	e.t.Helper()
	h := passwordHash(e.t)
	return testutil.NewAdmin(e.t, e.a.Pool, func(a *model.AdminUser) {
		a.PasswordHash = h
		if len(perms) > 0 {
			a.IsSuper = false
			a.Permissions = perms
		}
	})
}

func (e *env) merchant(id int64) *model.Merchant {
	e.t.Helper()
	m, err := store.MerchantGet(e.ctx, e.a.Pool, id)
	if err != nil {
		e.t.Fatalf("读取商户失败：%v", err)
	}
	return m
}

func (e *env) give(merchantID int64, amount money.Amount) {
	e.t.Helper()
	if _, err := e.a.Ledger.ChangeAuto(e.ctx, ledger.ChangeInput{
		MerchantID: merchantID, Direction: model.DirIncome, Amount: amount, BizType: model.BalRecharge, Remark: "测试入金",
	}); err != nil {
		e.t.Fatalf("入金失败：%v", err)
	}
}

// verify 校验账本自洽：流水首尾相接且与当前余额一致。
func (e *env) verify(merchantID int64) {
	e.t.Helper()
	if err := e.a.Ledger.Verify(e.ctx, e.a.Pool, merchantID); err != nil {
		e.t.Fatalf("账本不自洽：%v", err)
	}
}

func (e *env) records(merchantID int64, biz string) []model.BalanceRecord {
	e.t.Helper()
	all, err := store.BalanceRecordsOfMerchant(e.ctx, e.a.Pool, merchantID)
	if err != nil {
		e.t.Fatal(err)
	}
	var out []model.BalanceRecord
	for _, r := range all {
		if r.BizType == biz {
			out = append(out, r)
		}
	}
	return out
}

// audits 返回某管理员指定动作的审计日志（按 id 升序）。
func (e *env) audits(adminID int64, action string) []model.AuditLog {
	e.t.Helper()
	actor := int16(model.ActorAdmin)
	list, _, err := store.AuditList(e.ctx, e.a.Pool, store.AuditFilter{ActorType: &actor, ActorID: adminID, Action: action}, store.Page{Page: 1, Size: 100})
	if err != nil {
		e.t.Fatalf("查询审计日志失败：%v", err)
	}
	for i, j := 0, len(list)-1; i < j; i, j = i+1, j-1 {
		list[i], list[j] = list[j], list[i]
	}
	return list
}

// ---------------------------------------------------------------- 客户端

type client struct {
	e    *env
	hc   *http.Client
	csrf string
	// reauth 非空时，每个请求体（nil 或 JSON 对象）都自动带上 admin_password / admin_totp（见 sudo）
	reauth map[string]any
}

// sudo 返回共用同一会话的客户端副本：它发出的每个请求都带上本人登录密码（及动态码），
// 相当于前端收到「需要二次验证」后弹窗重发。只用于挂了二次验证的接口（其它接口不认识这两个字段）。
func (c *client) sudo(totp ...string) *client {
	cp := *c
	cp.reauth = map[string]any{"admin_password": testPassword}
	if len(totp) > 0 {
		cp.reauth["admin_totp"] = totp[0]
	}
	return &cp
}

// dropGrace 清掉全部会话的二次验证宽限期（登录后默认有 5 分钟宽限），用来测「没带密码被拒绝」。
func (e *env) dropGrace() {
	e.t.Helper()
	for _, k := range e.mr.Keys() {
		if strings.Contains(k, "admin:reauth:") {
			e.mr.Del(k)
		}
	}
}

// client 返回一个带独立 Cookie 罐的客户端（相当于一个浏览器）。
func (e *env) client() *client {
	jar, _ := cookiejar.New(nil)
	return &client{e: e, hc: &http.Client{Jar: jar, Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}}
}

type resp struct {
	t      *testing.T
	Status int
	Code   int             `json:"code"`
	Msg    string          `json:"msg"`
	Data   json.RawMessage `json:"data"`
	Raw    []byte
	Header http.Header
}

func (c *client) do(method, path string, body any) *resp {
	c.e.t.Helper()
	var rd io.Reader
	if m, isMap := body.(map[string]any); c.reauth != nil && method != http.MethodGet && (body == nil || isMap) {
		merged := map[string]any{}
		for k, v := range m {
			merged[k] = v
		}
		for k, v := range c.reauth {
			merged[k] = v
		}
		body = merged
	}
	if body != nil {
		switch b := body.(type) {
		case string:
			rd = strings.NewReader(b)
		default:
			raw, err := json.Marshal(body)
			if err != nil {
				c.e.t.Fatalf("序列化请求失败：%v", err)
			}
			rd = bytes.NewReader(raw)
		}
	}
	req, err := http.NewRequest(method, c.e.srv.URL+admin.Prefix+path, rd)
	if err != nil {
		c.e.t.Fatalf("构造请求失败：%v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.csrf != "" {
		req.Header.Set("X-CSRF-Token", c.csrf)
	}
	res, err := c.hc.Do(req)
	if err != nil {
		c.e.t.Fatalf("%s %s 请求失败：%v", method, path, err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	out := &resp{t: c.e.t, Status: res.StatusCode, Raw: raw, Header: res.Header}
	if strings.HasPrefix(res.Header.Get("Content-Type"), "application/json") {
		if err := json.Unmarshal(raw, out); err != nil {
			c.e.t.Fatalf("%s %s 响应不是合法信封：%v\n%s", method, path, err, raw)
		}
	}
	return out
}

func (c *client) get(path string) *resp { c.e.t.Helper(); return c.do(http.MethodGet, path, nil) }
func (c *client) post(path string, body any) *resp {
	c.e.t.Helper()
	return c.do(http.MethodPost, path, body)
}
func (c *client) put(path string, body any) *resp {
	c.e.t.Helper()
	return c.do(http.MethodPut, path, body)
}
func (c *client) del(path string) *resp { c.e.t.Helper(); return c.do(http.MethodDelete, path, nil) }

// login 用用户名 + 密码登录并记下 CSRF 令牌。
func (c *client) login(a *model.AdminUser) *client {
	c.e.t.Helper()
	r := c.post("/auth/login", map[string]any{"username": a.Username, "password": testPassword})
	r.ok()
	c.csrf = r.str("csrf_token")
	if c.csrf == "" {
		c.e.t.Fatalf("登录响应缺少 csrf_token：%s", r.Raw)
	}
	return c
}

// as 创建一个以管理员 a 登录的客户端。
func (e *env) as(a *model.AdminUser) *client {
	e.t.Helper()
	return e.client().login(a)
}

// super 创建一个超级管理员并登录。
func (e *env) super() (*client, *model.AdminUser) {
	e.t.Helper()
	a := e.newAdmin()
	return e.as(a), a
}

// ---------------------------------------------------------------- 断言

func (r *resp) ok() *resp {
	r.t.Helper()
	if r.Status != http.StatusOK || r.Code != 0 {
		r.t.Fatalf("期望成功，实际 HTTP %d code=%d msg=%q body=%s", r.Status, r.Code, r.Msg, r.Raw)
	}
	return r
}

// fail 断言失败响应的 HTTP 状态码（code 传 0 表示不检查业务码）。
func (r *resp) fail(status, code int) *resp {
	r.t.Helper()
	if r.Status != status || r.Code == 0 || (code != 0 && r.Code != code) {
		r.t.Fatalf("期望 HTTP %d code=%d，实际 HTTP %d code=%d msg=%q body=%s", status, code, r.Status, r.Code, r.Msg, r.Raw)
	}
	return r
}

func (r *resp) obj() map[string]any {
	r.t.Helper()
	var m map[string]any
	if len(r.Data) == 0 || string(r.Data) == "null" {
		return map[string]any{}
	}
	if err := json.Unmarshal(r.Data, &m); err != nil {
		r.t.Fatalf("data 不是对象：%v\n%s", err, r.Raw)
	}
	return m
}

// at 按点号路径取 data 里的值，如 "merchant.id"、"items.0.trade_no"。
func (r *resp) at(path string) any {
	r.t.Helper()
	var cur any = r.obj()
	for _, seg := range strings.Split(path, ".") {
		switch v := cur.(type) {
		case map[string]any:
			cur = v[seg]
		case []any:
			i, err := strconv.Atoi(seg)
			if err != nil || i < 0 || i >= len(v) {
				return nil
			}
			cur = v[i]
		default:
			return nil
		}
	}
	return cur
}

func (r *resp) str(path string) string {
	r.t.Helper()
	s, _ := r.at(path).(string)
	return s
}

func (r *resp) num(path string) float64 {
	r.t.Helper()
	n, ok := r.at(path).(float64)
	if !ok {
		r.t.Fatalf("data.%s 不是数字：%v\n%s", path, r.at(path), r.Raw)
	}
	return n
}

func (r *resp) boolean(path string) bool {
	r.t.Helper()
	b, ok := r.at(path).(bool)
	if !ok {
		r.t.Fatalf("data.%s 不是布尔值：%v\n%s", path, r.at(path), r.Raw)
	}
	return b
}

func (r *resp) list(path string) []any {
	r.t.Helper()
	l, ok := r.at(path).([]any)
	if !ok {
		r.t.Fatalf("data.%s 不是数组：%v\n%s", path, r.at(path), r.Raw)
	}
	return l
}

// lacks 断言响应原文里不包含任何给定的敏感内容。
func (r *resp) lacks(secrets ...string) *resp {
	r.t.Helper()
	for _, s := range secrets {
		if s != "" && bytes.Contains(r.Raw, []byte(s)) {
			r.t.Fatalf("响应泄露了敏感内容 %q：%s", s, r.Raw)
		}
	}
	return r
}

func id(n int64) string { return strconv.FormatInt(n, 10) }

// ---------------------------------------------------------------- 路由与鉴权

func TestRoutesOnlyUnderPrefix(t *testing.T) {
	e := setup(t)
	r := chi.NewRouter()
	admin.Mount(r, e.a)
	n := 0
	err := chi.Walk(r, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		n++
		if !strings.HasPrefix(route, admin.Prefix+"/") {
			t.Errorf("路由 %s %s 不在 %s 之下", method, route, admin.Prefix)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n < 100 {
		t.Fatalf("路由数量异常：%d", n)
	}
	t.Logf("管理后台 API 路由共 %d 条", n)
}

func TestNotFoundAndMethod(t *testing.T) {
	e := setup(t)
	c := e.client()
	c.get("/no-such-endpoint").fail(http.StatusNotFound, 0)
	r := c.do(http.MethodPatch, "/auth/login", map[string]any{})
	r.fail(http.StatusMethodNotAllowed, 0)
}

func TestLoginSessionLogout(t *testing.T) {
	e := setup(t)
	a := e.newAdmin(model.PermOrderView, model.PermDashboardView)
	c := e.client()

	// 未登录
	c.get("/auth/session").fail(http.StatusUnauthorized, 0)
	c.get("/orders").fail(http.StatusUnauthorized, 0)

	// 口令错误
	c.post("/auth/login", map[string]any{"username": a.Username, "password": "wrong-password"}).fail(http.StatusUnauthorized, 0)
	// 多余字段被拒绝
	c.post("/auth/login", map[string]any{"username": a.Username, "password": testPassword, "x": 1}).fail(http.StatusBadRequest, 0)

	r := c.post("/auth/login", map[string]any{"username": a.Username, "password": testPassword}).ok()
	r.lacks(passwordHash(t), "password_hash")
	if r.num("user.id") != float64(a.ID) || r.str("user.username") != a.Username || r.boolean("user.is_super") || r.boolean("is_super") {
		t.Fatalf("登录响应不符：%s", r.Raw)
	}
	if len(r.list("permissions")) != 2 || r.str("csrf_token") == "" {
		t.Fatalf("权限或 CSRF 令牌不符：%s", r.Raw)
	}
	c.csrf = r.str("csrf_token")

	s := c.get("/auth/session").ok()
	if s.str("csrf_token") != c.csrf || s.boolean("user.totp_enabled") {
		t.Fatalf("会话信息不符：%s", s.Raw)
	}
	if s.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("接口响应应禁止缓存：%q", s.Header.Get("Cache-Control"))
	}
	if len(e.audits(a.ID, auth.ActionLogin)) != 1 || len(e.audits(a.ID, auth.ActionLoginFail)) != 1 {
		t.Fatal("登录成功 / 失败应各有一条审计")
	}

	c.post("/auth/logout", nil).ok()
	c.get("/auth/session").fail(http.StatusUnauthorized, 0)
}

func TestSuperSessionHasAllPerms(t *testing.T) {
	e := setup(t)
	c, _ := e.super()
	s := c.get("/auth/session").ok()
	if !s.boolean("is_super") || len(s.list("permissions")) != len(model.AllPerms()) {
		t.Fatalf("超管应带全部权限点：%s", s.Raw)
	}
}

func TestLoginLockout(t *testing.T) {
	e := setup(t)
	a := e.newAdmin()
	c := e.client()
	for i := 0; i < 4; i++ {
		c.post("/auth/login", map[string]any{"username": a.Username, "password": "bad"}).fail(http.StatusUnauthorized, 0)
	}
	// 第 5 次失败触发锁定
	c.post("/auth/login", map[string]any{"username": a.Username, "password": "bad"}).fail(http.StatusTooManyRequests, 0)
	// 锁定期间正确的口令也不能登录
	c.post("/auth/login", map[string]any{"username": a.Username, "password": testPassword}).fail(http.StatusTooManyRequests, 0)
	// 锁定到期后恢复
	e.mr.FastForward(61 * time.Second)
	c.post("/auth/login", map[string]any{"username": a.Username, "password": testPassword}).ok()
}

func TestLoginRateLimitPerIP(t *testing.T) {
	e := setup(t)
	c := e.client()
	last := 0
	for i := 0; i < 31; i++ {
		// 每次换一个不存在的用户名：账号维度不会锁定，命中的是接口限流
		last = c.post("/auth/login", map[string]any{"username": "nobody" + strconv.Itoa(i), "password": "x"}).Status
	}
	if last != http.StatusTooManyRequests {
		t.Fatalf("同一 IP 短时间内大量登录应被限流，最后一次返回 %d", last)
	}
}

func TestTOTPFlow(t *testing.T) {
	e := setup(t)
	a := e.newAdmin()
	c := e.as(a)

	// 绑定需要再次输入登录密码
	c.post("/profile/totp/setup", map[string]any{"password": "wrong-password"}).fail(http.StatusUnprocessableEntity, 0)
	r := c.post("/profile/totp/setup", map[string]any{"password": testPassword}).ok()
	secret := r.str("secret")
	if secret == "" || !strings.HasPrefix(r.str("otpauth_url"), "otpauth://totp/") || !strings.HasPrefix(r.str("qr_data_url"), "data:image/png;base64,") {
		t.Fatalf("绑定信息不符：%s", r.Raw)
	}
	c.post("/profile/totp/enable", map[string]any{"code": "000000"}).fail(http.StatusUnprocessableEntity, 0)
	code, err := auth.TOTPCode(secret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	c.post("/profile/totp/enable", map[string]any{"code": code}).ok()
	if !c.get("/auth/session").ok().boolean("user.totp_enabled") {
		t.Fatal("开启后会话信息应显示已开启")
	}
	if len(e.audits(a.ID, "admin.totp.enable")) != 1 {
		t.Fatal("开启二次验证应写审计")
	}

	// 新设备登录：不带动态码 → 失败且 data.totp_required=true
	c2 := e.client()
	r = c2.post("/auth/login", map[string]any{"username": a.Username, "password": testPassword})
	r.fail(http.StatusUnauthorized, 0)
	if !r.boolean("totp_required") {
		t.Fatalf("缺少动态码时应返回 totp_required：%s", r.Raw)
	}
	// 动态码错误 → 同样带 totp_required
	r = c2.post("/auth/login", map[string]any{"username": a.Username, "password": testPassword, "totp_code": "000000"})
	r.fail(http.StatusUnauthorized, 0)
	if !r.boolean("totp_required") {
		t.Fatalf("动态码错误时应返回 totp_required：%s", r.Raw)
	}
	// 口令错误时不能暴露账号开启了二次验证
	r = c2.post("/auth/login", map[string]any{"username": a.Username, "password": "wrong-password", "totp_code": code})
	r.fail(http.StatusUnauthorized, 0)
	if r.at("totp_required") != nil {
		t.Fatalf("口令错误时不应返回 totp_required：%s", r.Raw)
	}
	// 用过的动态码不能重放；下一个时间窗的码可以登录
	next, _ := auth.TOTPCode(secret, time.Now().Add(30*time.Second))
	r = c2.post("/auth/login", map[string]any{"username": a.Username, "password": testPassword, "totp_code": next})
	r.ok()
	c2.csrf = r.str("csrf_token")

	// 关闭：需要密码 + 动态码
	c2.post("/profile/totp/disable", map[string]any{"password": testPassword, "code": "000000"}).fail(http.StatusUnprocessableEntity, 0)
	off, _ := auth.TOTPCode(secret, time.Now().Add(-30*time.Second))
	c2.post("/profile/totp/disable", map[string]any{"password": testPassword, "code": off}).ok()
	e.client().post("/auth/login", map[string]any{"username": a.Username, "password": testPassword}).ok()
}

func TestCSRFRequired(t *testing.T) {
	e := setup(t)
	c, _ := e.super()
	token := c.csrf

	// 读接口不需要 CSRF 头
	c.csrf = ""
	c.get("/announcements").ok()
	// 写接口缺少或带错 CSRF 头都被拒绝
	c.post("/announcements", map[string]any{"content": "测试公告"}).fail(http.StatusForbidden, 0)
	c.csrf = "not-the-token"
	c.post("/announcements", map[string]any{"content": "测试公告"}).fail(http.StatusForbidden, 0)
	if l := c.get("/announcements").ok().list("items"); len(l) != 0 {
		t.Fatalf("被拒绝的请求不应生效：%v", l)
	}
	c.csrf = token
	c.post("/announcements", map[string]any{"content": "测试公告"}).ok()
}

func TestPermissionDenied(t *testing.T) {
	e := setup(t)
	m := testutil.NewMerchant(t, e.a.Pool)
	c := e.as(e.newAdmin(model.PermOrderView))

	c.get("/orders").ok()
	// 没有对应权限点的模块一律 403
	for _, path := range []string{
		"/dashboard", "/merchants", "/merchants/" + id(m.ID), "/groups", "/balance-records", "/channels", "/plugins", "/pay-types",
		"/rolls", "/wx-accounts", "/settlements", "/settle-batches", "/transfers", "/complaints", "/blacklist", "/risk-events",
		"/domains", "/invite-codes", "/settings", "/platform-key", "/announcements", "/jobs", "/system/info", "/audit-logs",
		"/admins", "/stats/report",
	} {
		if r := c.get(path); r.Status != http.StatusForbidden {
			t.Errorf("GET %s 应为 403，实际 %d：%s", path, r.Status, r.Raw)
		}
	}
	// 有查看权限但没有操作权限
	c.post("/orders/2026010112000000001/refund", map[string]any{}).fail(http.StatusForbidden, 0)
	c.post("/orders/2026010112000000001/freeze", nil).fail(http.StatusForbidden, 0)
	c.post("/merchants/"+id(m.ID)+"/balance", map[string]any{"direction": 1, "amount": "1.00", "remark": "x"}).fail(http.StatusForbidden, 0)
	c.post("/merchants/"+id(m.ID)+"/impersonate", map[string]any{"password": testPassword}).fail(http.StatusForbidden, 0)
	c.post("/platform-key/regenerate", map[string]any{"password": testPassword, "confirm": "REGENERATE"}).fail(http.StatusForbidden, 0)

	// 字典、权限字典、待办角标对任何已登录管理员开放
	c.get("/dict").ok()
	c.get("/perms").ok()
	b := c.get("/badges").ok()
	if b.Status != http.StatusOK {
		t.Fatal(b.Raw)
	}
	// 商户搜索需要任一业务查看权限
	c.get("/dict/merchants?q=" + id(m.ID)).ok()
	e.as(e.newAdmin(model.PermSystemLog)).get("/dict/merchants").fail(http.StatusForbidden, 0)
}
