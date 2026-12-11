package channel

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestWithMetricsRecordsPerPlugin(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/boom" {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	base := &http.Client{}
	d := Deps{HTTP: base}.WithMetrics("t_plugin")
	if d.HTTP == base {
		t.Fatal("应返回新的客户端，不修改共享客户端")
	}
	before := mUpstreamDuration.Count("t_plugin")
	for _, p := range []string{"/", "/boom"} {
		resp, err := d.HTTP.Get(srv.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	if _, err := d.HTTP.Get("http://127.0.0.1:1/"); err == nil {
		t.Fatal("连接失败应报错")
	}
	if n := mUpstreamDuration.Count("t_plugin") - before; n != 3 {
		t.Fatalf("应记录 3 次耗时，实际 %d", n)
	}
	if mUpstreamErrors.Value("t_plugin", "http5xx") != 1 || mUpstreamErrors.Value("t_plugin", "network") != 1 {
		t.Fatal("5xx 与网络错误应分别计数")
	}
	if mUpstreamRequests.Value("t_plugin", "2xx") != 1 {
		t.Fatal("成功请求应按状态码类别计数")
	}
}
