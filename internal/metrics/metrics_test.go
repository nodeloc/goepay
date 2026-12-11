package metrics

import (
	"bufio"
	"bytes"
	"strings"
	"testing"
)

func render(r *Registry) string {
	var buf bytes.Buffer
	w := &Writer{bw: bufio.NewWriter(&buf)}
	r.Write(w)
	_ = w.bw.Flush()
	return buf.String()
}

func TestTextFormat(t *testing.T) {
	r := NewRegistry()
	c := r.NewCounter("t_requests_total", "请求数。", "route", "code")
	g := r.NewGauge("t_queue", "队列长度。")
	h := r.NewHistogram("t_seconds", "耗时。", []float64{0.1, 1}, "op")

	c.Inc("/a/{id}", "200")
	c.Add(2, "/a/{id}", "200")
	c.Inc(`we"ird\`, "500")
	g.Set(3)
	g.Add(-1)
	h.Observe(0.05, "x")
	h.Observe(0.5, "x")
	h.Observe(5, "x")

	out := render(r)
	for _, want := range []string{
		"# TYPE t_requests_total counter",
		`t_requests_total{route="/a/{id}",code="200"} 3`,
		`t_requests_total{route="we\"ird\\",code="500"} 1`,
		"# TYPE t_queue gauge\nt_queue 2\n",
		`t_seconds_bucket{op="x",le="0.1"} 1`,
		`t_seconds_bucket{op="x",le="1"} 2`,
		`t_seconds_bucket{op="x",le="+Inf"} 3`,
		`t_seconds_sum{op="x"} 5.55`,
		`t_seconds_count{op="x"} 3`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("缺少 %q\n%s", want, out)
		}
	}
	// 按指标名排序输出
	if strings.Index(out, "t_queue") > strings.Index(out, "t_requests_total") {
		t.Error("应按指标名排序")
	}
}

func TestDuplicateAndLabelMismatchPanic(t *testing.T) {
	r := NewRegistry()
	r.NewCounter("dup_total", "x")
	func() {
		defer func() {
			if recover() == nil {
				t.Error("重复登记应 panic")
			}
		}()
		r.NewGauge("dup_total", "x")
	}()
	c := r.NewCounter("l_total", "x", "a")
	defer func() {
		if recover() == nil {
			t.Error("标签数不符应 panic")
		}
	}()
	c.Inc()
}
