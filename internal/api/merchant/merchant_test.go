package merchant_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/go-chi/chi/v5"

	"github.com/nodeloc/goepay/internal/api/merchant"
	"github.com/nodeloc/goepay/internal/app"
	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/mock"
	"github.com/nodeloc/goepay/internal/config"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/account"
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
	t    *testing.T
	a    *app.App
	mr   *miniredis.Miniredis
	srv  *httptest.Server
	mail *account.MemoryMailer
	ctx  context.Context
}

func setup(t *testing.T, opts ...func(*config.Config)) *env {
	t.Helper()
	registerMock()
	a, mr := apptest.NewWithRedis(t, opts...)
	mail := account.NewMemoryMailer()
	a.Account.SetMailer(mail)
	r := chi.NewRouter()
	merchant.Mount(r, a)
	srv := httptest.NewServer(r)
	t.Cleanup(func() {
		srv.Close()
		a.Account.Wait()
	})
	return &env{t: t, a: a, mr: mr, srv: srv, mail: mail, ctx: testutil.Ctx(t)}
}

func (e *env) conf(kv map[string]string) {
	e.t.Helper()
	if err := e.a.Conf.SetMany(e.ctx, kv); err != nil {
		e.t.Fatalf("保存配置失败：%v", err)
	}
}

// newMerchant 创建一个已设置登录密码（testPassword）的商户。
func (e *env) newMerchant(opts ...func(*model.Merchant)) *model.Merchant {
	e.t.Helper()
	h := passwordHash(e.t)
	all := append([]func(*model.Merchant){func(m *model.Merchant) { m.PasswordHash = h }}, opts...)
	return testutil.NewMerchant(e.t, e.a.Pool, all...)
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

// audits 返回某商户指定动作的审计日志条数。
func (e *env) audits(merchantID int64, action string) int64 {
	e.t.Helper()
	var n int64
	err := e.a.Pool.QueryRow(e.ctx,
		`SELECT count(*) FROM audit_logs WHERE actor_type = $1 AND actor_id = $2 AND action = $3`,
		model.ActorMerchant, merchantID, action).Scan(&n)
	if err != nil {
		e.t.Fatalf("查询审计日志失败：%v", err)
	}
	return n
}

// ---------------------------------------------------------------- 客户端

type client struct {
	e    *env
	hc   *http.Client
	csrf string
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
	return c.doWith(method, path, body, nil)
}

func (c *client) doWith(method, path string, body any, hdr map[string]string) *resp {
	c.e.t.Helper()
	var rd io.Reader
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
	req, err := http.NewRequest(method, c.e.srv.URL+merchant.Prefix+path, rd)
	if err != nil {
		c.e.t.Fatalf("构造请求失败：%v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.csrf != "" {
		req.Header.Set("X-CSRF-Token", c.csrf)
	}
	for k, v := range hdr {
		if v == "" {
			req.Header.Del(k)
		} else {
			req.Header.Set(k, v)
		}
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
	return c.do(http.MethodPost, path, orEmpty(body))
}
func (c *client) put(path string, body any) *resp {
	c.e.t.Helper()
	return c.do(http.MethodPut, path, orEmpty(body))
}
func (c *client) del(path string) *resp { c.e.t.Helper(); return c.do(http.MethodDelete, path, nil) }

func orEmpty(body any) any {
	if body == nil {
		return map[string]any{}
	}
	return body
}

// login 用邮箱 + 密码登录并记下 CSRF 令牌。
func (c *client) login(m *model.Merchant) *client {
	c.e.t.Helper()
	r := c.post("/auth/login", map[string]any{"account": *m.Email, "password": testPassword})
	r.ok()
	c.csrf = r.str("csrf_token")
	if c.csrf == "" {
		c.e.t.Fatalf("登录响应缺少 csrf_token：%s", r.Raw)
	}
	return c
}

// as 创建一个以商户 m 登录的客户端。
func (e *env) as(m *model.Merchant) *client {
	e.t.Helper()
	return e.client().login(m)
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

// noSecrets 断言响应体里不出现任何敏感内容（密码哈希、密钥明文 / 密文、TOTP 密钥等）。
func (r *resp) noSecrets(secrets ...string) *resp {
	r.t.Helper()
	body := string(r.Raw)
	for _, k := range []string{"password_hash", "totp_secret", `"api_key"`, "argon2id", auth.LegacyMD5Prefix} {
		if strings.Contains(body, k) {
			r.t.Fatalf("响应中出现敏感字段 %q：%s", k, body)
		}
	}
	for _, s := range secrets {
		if s != "" && strings.Contains(body, s) {
			r.t.Fatalf("响应中出现敏感内容：%s", body)
		}
	}
	return r
}

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// 路由只注册在 /merchant/api 之下；数量与文档（docs/CONSOLE_API_MERCHANT.md 第 12 节）保持一致。
func TestRoutesUnderPrefix(t *testing.T) {
	e := setup(t)
	r := chi.NewRouter()
	merchant.Mount(r, e.a)
	n := 0
	err := chi.Walk(r, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if !strings.HasPrefix(route, merchant.Prefix+"/") {
			t.Errorf("路由 %s %s 不在 %s 之下", method, route, merchant.Prefix)
		}
		n++
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// 核心 59 + 商户增值 21 + 账户与触达 20 + 分账与子通道 15 + 交易统计 3 + 商户进件 17
	const documented = 59 + 21 + 20 + 15 + 3 + 17
	if n != documented {
		t.Fatalf("路由数量为 %d，与文档记录的 %d 不一致：新增或删除接口后请同步更新文档", n, documented)
	}
}
