package httpx

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/testutil"
)

func TestRateLimit(t *testing.T) {
	c, mr := testutil.NewMiniRedis(t)
	hits := 0
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits++; OK(w, nil) })
	do := func(h http.Handler, remote string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/login", nil)
		req.RemoteAddr = remote
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	h := RateLimit(c, RateLimitOptions{Name: "login", Limit: 3, Window: time.Minute})(next)
	for i := 1; i <= 3; i++ {
		if rec := do(h, "198.51.100.1:1000"); rec.Code != 200 {
			t.Fatalf("第 %d 次应放行：%d", i, rec.Code)
		}
	}
	rec := do(h, "198.51.100.1:2000") // 同 IP 不同端口算同一客户端
	if rec.Code != http.StatusTooManyRequests || hits != 3 {
		t.Fatalf("第 4 次应 429：%d hits=%d", rec.Code, hits)
	}
	retry, err := strconv.Atoi(rec.Header().Get("Retry-After"))
	if err != nil || retry < 1 || retry > 60 {
		t.Fatalf("Retry-After=%q", rec.Header().Get("Retry-After"))
	}
	if env := decodeEnvelope(t, rec.Body); env["code"].(float64) != 429 || env["msg"] == "" {
		t.Fatalf("信封不符：%v", env)
	}
	// 其它 IP 不受影响
	if rec := do(h, "198.51.100.2:1000"); rec.Code != 200 {
		t.Fatalf("不同 IP 应独立计数：%d", rec.Code)
	}
	// key 形如 http:<Name>:<key>
	if !mr.Exists("gp:rl:f:http:login:198.51.100.1") {
		t.Fatalf("限流 key 不符：%v", mr.Keys())
	}
	// 不同 Name 独立计数
	other := RateLimit(c, RateLimitOptions{Name: "api", Limit: 3, Window: time.Minute})(next)
	if rec := do(other, "198.51.100.1:1000"); rec.Code != 200 {
		t.Fatalf("不同限流域应独立：%d", rec.Code)
	}
	// 窗口过后恢复
	mr.FastForward(61 * time.Second)
	if rec := do(h, "198.51.100.1:1000"); rec.Code != 200 {
		t.Fatalf("窗口过后应恢复：%d", rec.Code)
	}
}

func TestRateLimitSlidingAndCustomKey(t *testing.T) {
	c := testutil.NewRedis(t)
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { OK(w, nil) })
	h := RateLimit(c, RateLimitOptions{
		Name: "order", Limit: 2, Window: time.Minute, Sliding: true,
		Key: func(r *http.Request) string { return r.URL.Query().Get("pid") },
	})(next)
	do := func(pid string) int {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/submit.php?pid="+pid, nil))
		return rec.Code
	}
	if do("1001") != 200 || do("1001") != 200 || do("1001") != 429 {
		t.Fatal("同一商户第 3 次应被限流")
	}
	if do("1002") != 200 {
		t.Fatal("不同商户独立计数")
	}
	// key 为空：不限流
	for i := 0; i < 5; i++ {
		if do("") != 200 {
			t.Fatal("空 key 不应限流")
		}
	}
}

func TestRateLimitRedisDown(t *testing.T) {
	c, mr := testutil.NewMiniRedis(t)
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { OK(w, nil) })
	open := RateLimit(c, RateLimitOptions{Name: "a", Limit: 1, Window: time.Minute})(next)
	closed := RateLimit(c, RateLimitOptions{Name: "b", Limit: 1, Window: time.Minute, FailClosed: true})(next)
	mr.Close()

	rec := httptest.NewRecorder()
	open.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != 200 {
		t.Fatalf("Redis 故障默认放行：%d", rec.Code)
	}
	rec = httptest.NewRecorder()
	closed.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("FailClosed 应 503：%d", rec.Code)
	}
}

func TestRateLimitDisabled(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { OK(w, nil) })
	for name, h := range map[string]http.Handler{
		"limit<=0": RateLimit(testutil.NewRedis(t), RateLimitOptions{Name: "x", Limit: 0})(next),
		"nil 缓存":   RateLimit(nil, RateLimitOptions{Name: "x", Limit: 1})(next),
	} {
		for i := 0; i < 3; i++ {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
			if rec.Code != 200 {
				t.Fatalf("%s 不应限流：%d", name, rec.Code)
			}
		}
	}
}
