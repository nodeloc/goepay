package gateway_test

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/nodeloc/goepay/internal/api/gateway"
	"github.com/nodeloc/goepay/internal/service/sysconf"
)

var benchSeq atomic.Int64

// benchGateway 压测一个下单接口：直接调用路由（不经过网络），含验签、建单、向 mock 上游下单与响应签名。
// 请求的签名在计时外预先算好（那是商户侧的开销）。
func benchGateway(b *testing.B, path string, sign func(e *env, p map[string]string) map[string]string, okCode string) {
	e := newEnv(b)
	for _, k := range []string{sysconf.KeyOrderLimitPerMinute, sysconf.KeyAPILimitIPPerMinute, sysconf.KeyAPILimitPIDPerMinute} {
		e.setConf(k, "0")
	}
	r := chi.NewRouter()
	gateway.Mount(r, e.a)

	prefix := "GB" + strconv.FormatInt(time.Now().UnixNano(), 36) + "-"
	bodies := make([]string, b.N+32)
	for i := range bodies {
		p := e.orderParams("10.00")
		p["out_trade_no"] = prefix + strconv.Itoa(i)
		p["method"] = "web"
		bodies[i] = toValues(sign(e, p)).Encode()
	}
	call := func(body string) bool {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return strings.HasPrefix(w.Body.String(), `{"code":`+okCode+`,`)
	}
	for i := 0; i < 32; i++ { // 预热
		if !call(bodies[b.N+i]) {
			b.Fatal("预热请求失败")
		}
	}
	benchSeq.Store(0)
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if !call(bodies[benchSeq.Add(1)-1]) {
				b.Error("下单失败")
				return
			}
		}
	})
	b.StopTimer()
	b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "orders/s")
}

// BenchmarkMAPI：V1 /mapi.php（MD5 验签）。
func BenchmarkMAPI(b *testing.B) {
	benchGateway(b, "/mapi.php", func(e *env, p map[string]string) map[string]string { return e.v1Sign(p) }, "1")
}

// BenchmarkV2Create：V2 /api/pay/create（RSA 验签 + 响应 RSA 签名）。
func BenchmarkV2Create(b *testing.B) {
	benchGateway(b, "/api/pay/create", func(e *env, p map[string]string) map[string]string { return e.v2Sign(p) }, "0")
}
