package main

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/config"
	"github.com/nodeloc/goepay/internal/metrics"
	"github.com/nodeloc/goepay/internal/testutil/apptest"
)

func TestMetricsOutput(t *testing.T) {
	a := apptest.New(t)
	h := newRouter(a)
	get(t, h, http.MethodGet, "/healthz")
	get(t, h, http.MethodGet, "/admin/api/orders/T123") // 未登录：401，但路由模板已匹配
	get(t, h, http.MethodGet, "/no/such/page/12345")

	rec := httptest.NewRecorder()
	metrics.Handler(collectors(a)...).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/plain; version=0.0.4") {
		t.Fatalf("/metrics：%d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	for _, want := range []string{
		`goepay_http_requests_total{method="GET",route="/healthz",status="200"}`,
		`route="/admin/api/orders/{trade_no}"`,
		`goepay_http_requests_total{method="GET",route="unmatched",status="404"}`,
		"goepay_pgxpool_max_conns 8",
		"goepay_notify_tasks_pending 0",
		"goepay_notify_queue_scrape_ok 1",
		"# TYPE goepay_redis_failures_total counter",
		"# TYPE goepay_trade_keylock_waiters gauge",
		"# TYPE goepay_worker_job_runs_total counter",
		"# TYPE goepay_upstream_request_duration_seconds histogram",
		`goepay_localcache_refresh_total{cache="sysconf",mode="reload",result="ok"}`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/metrics 缺少 %s", want)
		}
	}
	if strings.Contains(body, "T123") || strings.Contains(body, "12345") {
		t.Fatal("原始路径不应出现在指标标签里")
	}
}

func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	return addr
}

// worker 进程没有业务端口：在 GOEPAY_METRICS_ADDR 上提供 /metrics、/livez（调度器心跳）、/readyz。
func TestOpsServer(t *testing.T) {
	addr := freeAddr(t)
	a := apptest.New(t, func(c *config.Config) { c.MetricsAddr = addr })
	alive := true
	stop, err := startOpsServer(a, func() bool { return alive })
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	client := &http.Client{Timeout: 5 * time.Second}
	fetch := func(p string) (int, string) {
		resp, err := client.Get("http://" + addr + p)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, body := fetch("/metrics"); code != 200 || !strings.Contains(body, "go_goroutines") {
		t.Fatalf("/metrics：%d", code)
	}
	if code, _ := fetch("/livez"); code != 200 {
		t.Fatalf("/livez：%d", code)
	}
	if code, _ := fetch("/readyz"); code != 200 {
		t.Fatalf("/readyz：%d", code)
	}
	alive = false
	if code, body := fetch("/livez"); code != http.StatusServiceUnavailable || !strings.Contains(body, "stalled") {
		t.Fatalf("调度器卡死时 /livez：%d %s", code, body)
	}
	// 业务路由不在指标端口上
	if code, _ := fetch("/admin/"); code != http.StatusNotFound {
		t.Fatalf("指标端口不应提供业务路由：%d", code)
	}
}

// 修复前 handler 的 ctx 没有截止时间：卡住的依赖会让请求无限期挂着。
func TestRequestDeadline(t *testing.T) {
	a := apptest.New(t, func(c *config.Config) { c.RequestTimeout = 2 * time.Second })
	var got time.Duration
	probe := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dl, ok := r.Context().Deadline()
		if !ok {
			got = -1
			return
		}
		got = time.Until(dl)
	})
	h := requestDeadline(a)(probe)
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/mapi.php", nil))
	if got <= 0 || got > 2*time.Second {
		t.Fatalf("普通请求的截止时间应约为 2s，实际 %v", got)
	}
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/admin/api/orders/export", nil))
	if got <= 2*time.Second || got > longRequestTimeout {
		t.Fatalf("导出请求应使用更长的截止时间，实际 %v", got)
	}
}
