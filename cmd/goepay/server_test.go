package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/config"
	"github.com/nodeloc/goepay/internal/testutil"
	"github.com/nodeloc/goepay/internal/testutil/apptest"
)

func get(t *testing.T, h http.Handler, method, target string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, target, nil))
	return rec
}

// noReadyCache 关闭就绪检查结果的缓存（要在依赖故障后立刻看到新结论的测试用）。
func noReadyCache(t *testing.T) {
	t.Helper()
	old := readyCacheTTL
	readyCacheTTL = 0
	t.Cleanup(func() { readyCacheTTL = old })
}

// 回归（安全审查 D9）：健康检查不需要登录，探测结果在进程内短暂缓存——
// 无论外面打来多少次请求，落到 PostgreSQL / Redis 上的探测每个缓存周期至多一次。
func TestReadinessCached(t *testing.T) {
	a, mr := apptest.NewWithRedis(t)
	old := readyCacheTTL
	readyCacheTTL = time.Hour
	t.Cleanup(func() { readyCacheTTL = old })
	h := newRouter(a)
	if rec := get(t, h, http.MethodGet, "/readyz"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"redis":"ok"`) {
		t.Fatalf("readyz：%d %s", rec.Code, rec.Body)
	}
	before := mr.CommandCount()
	acquired := a.Pool.Stat().AcquireCount()
	for i := 0; i < 200; i++ {
		for _, p := range []string{"/healthz", "/readyz", "/livez?pg=1", "/livez"} {
			if rec := get(t, h, http.MethodGet, p); rec.Code != http.StatusOK {
				t.Fatalf("%s：%d %s", p, rec.Code, rec.Body)
			}
		}
	}
	if n := mr.CommandCount() - before; n != 0 {
		t.Fatalf("缓存期内不应再探测 Redis，多了 %d 条命令", n)
	}
	if n := a.Pool.Stat().AcquireCount() - acquired; n != 0 {
		t.Fatalf("缓存期内不应再探测 PostgreSQL，多取了 %d 次连接", n)
	}
	// 缓存期内依赖故障：仍返回缓存的结论；缓存过期后反映新状态
	mr.Close()
	if rec := get(t, h, http.MethodGet, "/readyz"); !strings.Contains(rec.Body.String(), `"redis":"ok"`) {
		t.Fatalf("缓存期内应返回缓存的结论：%s", rec.Body)
	}
	readyCacheTTL = time.Nanosecond
	time.Sleep(time.Millisecond)
	if rec := get(t, h, http.MethodGet, "/readyz"); !strings.Contains(rec.Body.String(), `"redis":"down"`) {
		t.Fatalf("缓存过期后应重新探测：%s", rec.Body)
	}
}

func TestRouter(t *testing.T) {
	noReadyCache(t)
	a, mr := apptest.NewWithRedis(t)
	h := newRouter(a)

	// 健康检查 + 全局中间件（请求号、安全头）
	rec := get(t, h, http.MethodGet, "/healthz")
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"status":"ok"}` {
		t.Fatalf("healthz：%d %s", rec.Code, rec.Body)
	}
	hd := rec.Header()
	if hd.Get("X-Request-Id") == "" || hd.Get("X-Content-Type-Options") != "nosniff" || hd.Get("X-Frame-Options") != "DENY" ||
		hd.Get("Content-Security-Policy") == "" || hd.Get("Referrer-Policy") == "" {
		t.Fatalf("缺少全局响应头：%v", hd)
	}
	if hd.Get("Strict-Transport-Security") != "" {
		t.Fatal("非生产环境不应下发 HSTS")
	}

	// 旧书签兼容
	for _, p := range []string{"/user", "/user/", "/user/order.php?x=1"} {
		rec = get(t, h, http.MethodGet, p)
		if rec.Code != http.StatusMovedPermanently || rec.Header().Get("Location") != "/merchant/" {
			t.Fatalf("%s 应 301 到 /merchant/：%d %q", p, rec.Code, rec.Header().Get("Location"))
		}
	}
	if rec = get(t, h, http.MethodGet, "/"); rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("首页：%d %q", rec.Code, rec.Header().Get("Content-Type"))
	}

	// 前端页面与 SPA 回退
	for _, name := range []string{"admin", "merchant"} {
		rec = get(t, h, http.MethodGet, "/"+name)
		if rec.Code != http.StatusMovedPermanently || rec.Header().Get("Location") != "/"+name+"/" {
			t.Fatalf("/%s 应跳到带斜杠的地址：%d %q", name, rec.Code, rec.Header().Get("Location"))
		}
		for _, p := range []string{"/" + name + "/", "/" + name + "/orders/123"} {
			rec = get(t, h, http.MethodGet, p)
			if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
				t.Fatalf("%s 应返回页面：%d %q", p, rec.Code, rec.Header().Get("Content-Type"))
			}
		}
		// 不存在的接口不能回退成 index.html
		rec = get(t, h, http.MethodGet, "/"+name+"/api/no-such-endpoint")
		if rec.Code != http.StatusNotFound || !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") {
			t.Fatalf("/%s/api/* 未注册的接口应返回 JSON 404：%d %q", name, rec.Code, rec.Header().Get("Content-Type"))
		}
	}

	// 未知路径与方法：统一的失败信封
	var env struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
	}
	rec = get(t, h, http.MethodGet, "/no/such/page")
	if rec.Code != http.StatusNotFound || json.Unmarshal(rec.Body.Bytes(), &env) != nil || env.Code == 0 || env.Msg == "" {
		t.Fatalf("404：%d %s", rec.Code, rec.Body)
	}
	if rec = get(t, h, http.MethodPost, "/healthz"); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("405：%d %s", rec.Code, rec.Body)
	}

	// Redis 故障：只降级，不让负载均衡摘掉整站（修复前 /healthz 在 Redis 故障时返回 503）
	mr.Close()
	rec = get(t, h, http.MethodGet, "/healthz")
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"status":"ok"}` {
		t.Fatalf("Redis 故障时 healthz 应保持 200：%d %s", rec.Code, rec.Body)
	}
	rec = get(t, h, http.MethodGet, "/readyz")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"redis":"down"`) || !strings.Contains(rec.Body.String(), `"status":"degraded"`) {
		t.Fatalf("Redis 故障时 readyz 应报告降级：%d %s", rec.Code, rec.Body)
	}
	if rec = get(t, h, http.MethodGet, "/livez"); rec.Code != http.StatusOK {
		t.Fatalf("livez：%d %s", rec.Code, rec.Body)
	}
}

// 配置要求 Redis 时，Redis 故障才判为未就绪；PostgreSQL 故障一律未就绪，且不向外暴露原因。
func TestReadinessPolicy(t *testing.T) {
	noReadyCache(t)
	a, mr := apptest.NewWithRedis(t, func(c *config.Config) { c.RedisRequired = true })
	h := newRouter(a)
	if rec := get(t, h, http.MethodGet, "/readyz"); rec.Code != http.StatusOK ||
		strings.TrimSpace(rec.Body.String()) != `{"postgres":"ok","redis":"ok","status":"ok"}` {
		t.Fatalf("readyz：%d %s", rec.Code, rec.Body)
	}
	mr.Close()
	for _, p := range []string{"/healthz", "/readyz"} {
		if rec := get(t, h, http.MethodGet, p); rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("GOEPAY_REDIS_REQUIRED=true 时 Redis 故障 %s 应为 503：%d %s", p, rec.Code, rec.Body)
		}
	}

	b := apptest.New(t)
	hb := newRouter(b)
	b.Pool.Close()
	rec := get(t, hb, http.MethodGet, "/healthz")
	if rec.Code != http.StatusServiceUnavailable || strings.TrimSpace(rec.Body.String()) != `{"status":"unavailable"}` {
		t.Fatalf("PostgreSQL 故障时 healthz：%d %s", rec.Code, rec.Body)
	}
	if rec = get(t, hb, http.MethodGet, "/readyz"); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"postgres":"down"`) {
		t.Fatalf("PostgreSQL 故障时 readyz：%d %s", rec.Code, rec.Body)
	}
	if rec = get(t, hb, http.MethodGet, "/livez"); rec.Code != http.StatusOK {
		t.Fatalf("livez 不应依赖数据库：%d", rec.Code)
	}
	if rec = get(t, hb, http.MethodGet, "/livez?pg=1"); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("livez?pg=1 应检查数据库：%d", rec.Code)
	}
}

func TestRouterProdSendsHSTS(t *testing.T) {
	a := apptest.New(t)
	prod := *a.Cfg
	prod.Env = "prod"
	b := *a
	b.Cfg = &prod
	if rec := get(t, newRouter(&b), http.MethodGet, "/healthz"); rec.Header().Get("Strict-Transport-Security") == "" {
		t.Fatal("生产环境应下发 HSTS")
	}
}

// 真实监听 + 优雅关闭：在途请求处理完才退出，同进程的调度器随之停止。
func TestServeGracefulShutdown(t *testing.T) {
	a := apptest.New(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- serve(ctx, a, ln, true) }()

	url := "http://" + ln.Addr().String() + "/healthz"
	client := &http.Client{Timeout: 5 * time.Second}
	var resp *http.Response
	for i := 0; ; i++ {
		if resp, err = client.Get(url); err == nil {
			break
		}
		if i > 100 {
			t.Fatalf("服务未就绪：%v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("healthz：%d", resp.StatusCode)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("优雅关闭应返回 nil：%v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("服务未能在限定时间内退出")
	}
	if _, err := client.Get(url); err == nil {
		t.Fatal("关闭后不应再接受连接")
	}
}

func TestRequireMigrated(t *testing.T) {
	a := apptest.New(t)
	ctx := testutil.Ctx(t)
	if err := requireMigrated(ctx, a); err != nil {
		t.Fatalf("已迁移的库不应报错：%v", err)
	}
	if _, err := a.Pool.Exec(ctx, `DELETE FROM schema_migrations`); err != nil {
		t.Fatal(err)
	}
	if err := requireMigrated(ctx, a); err == nil || !strings.Contains(err.Error(), "goepay migrate") {
		t.Fatalf("有未执行的迁移时应拒绝启动并提示命令：%v", err)
	}
}
