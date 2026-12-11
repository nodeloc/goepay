// Package metrics 是一个极简的 Prometheus 指标实现：计数器、仪表、直方图（都可带标签），
// 以及按 Prometheus 文本格式（text/plain; version=0.0.4）输出的 HTTP Handler。
//
// 为什么不用 prometheus/client_golang：本项目只需要几十个指标、三种类型、文本格式输出，
// 手写实现约 300 行、零新依赖；client_golang 会带进 protobuf、procfs 等一串间接依赖，
// 对一个支付系统来说供应链面越小越好。指标名与格式完全兼容 Prometheus，以后需要时可以无痛换成官方库。
//
// 约定：
//   - 指标在各包的包级变量里用 NewCounter / NewGauge / NewHistogram 定义，自动登记到 Default；
//   - 标签值必须是有限集合（路由模板、插件名、任务名……），不要放订单号、商户号、原始路径等无界的值；
//   - 依赖进程内对象的指标（连接池、队列积压）不登记到 Default，而是在构造 Handler 时以 Collector 传入。
package metrics

import (
	"bufio"
	"fmt"
	"io"
	"math"
	"net/http"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Registry 是一组指标。
type Registry struct {
	mu   sync.Mutex
	byID map[string]metric
}

type metric interface {
	name() string
	write(w *Writer)
}

// NewRegistry 创建空的指标集合（测试用；业务代码用 Default）。
func NewRegistry() *Registry { return &Registry{byID: map[string]metric{}} }

// Default 是进程级的默认指标集合。
var Default = NewRegistry()

func (r *Registry) register(m metric) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, dup := r.byID[m.name()]; dup {
		panic("metrics: 重复的指标 " + m.name())
	}
	r.byID[m.name()] = m
}

// Write 按指标名排序输出全部指标。
func (r *Registry) Write(w *Writer) {
	r.mu.Lock()
	list := make([]metric, 0, len(r.byID))
	for _, m := range r.byID {
		list = append(list, m)
	}
	r.mu.Unlock()
	sort.Slice(list, func(i, j int) bool { return list[i].name() < list[j].name() })
	for _, m := range list {
		m.write(w)
	}
}

// ---------------------------------------------------------------- 输出

// Writer 按 Prometheus 文本格式写出指标。Collector 用它输出临时计算的值。
type Writer struct {
	bw *bufio.Writer
}

// Header 写出 HELP 与 TYPE 行。typ 取 counter / gauge / histogram。
func (w *Writer) Header(name, help, typ string) {
	fmt.Fprintf(w.bw, "# HELP %s %s\n# TYPE %s %s\n", name, escapeHelp(help), name, typ)
}

// Sample 写出一个样本。labels 为成对的 名, 值。
func (w *Writer) Sample(name string, v float64, labels ...string) {
	w.bw.WriteString(name)
	writeLabels(w.bw, labels)
	w.bw.WriteByte(' ')
	w.bw.WriteString(formatFloat(v))
	w.bw.WriteByte('\n')
}

// Gauge 是 Header + 单个 Sample 的便捷写法。
func (w *Writer) Gauge(name, help string, v float64, labels ...string) {
	w.Header(name, help, "gauge")
	w.Sample(name, v, labels...)
}

func writeLabels(bw *bufio.Writer, labels []string) {
	if len(labels) == 0 {
		return
	}
	bw.WriteByte('{')
	for i := 0; i+1 < len(labels); i += 2 {
		if i > 0 {
			bw.WriteByte(',')
		}
		bw.WriteString(labels[i])
		bw.WriteString(`="`)
		bw.WriteString(escapeLabel(labels[i+1]))
		bw.WriteByte('"')
	}
	bw.WriteByte('}')
}

func escapeLabel(s string) string {
	if !strings.ContainsAny(s, "\\\"\n") {
		return s
	}
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(s)
}

func escapeHelp(s string) string {
	if !strings.ContainsAny(s, "\\\n") {
		return s
	}
	return strings.NewReplacer(`\`, `\\`, "\n", `\n`).Replace(s)
}

func formatFloat(v float64) string {
	switch {
	case math.IsInf(v, 1):
		return "+Inf"
	case math.IsInf(v, -1):
		return "-Inf"
	case math.IsNaN(v):
		return "NaN"
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
}

// ---------------------------------------------------------------- 带标签的序列

type vec struct {
	n, help string
	labels  []string

	mu     sync.Mutex
	series map[string]*series
}

type series struct {
	labelValues []string
	mu          sync.Mutex
	v           float64
	buckets     []uint64 // 直方图：每个上界的（非累计）计数
	count       uint64
	sum         float64
}

func newVec(name, help string, labels []string) vec {
	return vec{n: name, help: help, labels: labels, series: map[string]*series{}}
}

func (v *vec) name() string { return v.n }

func (v *vec) get(lvs []string, nb int) *series {
	if len(lvs) != len(v.labels) {
		panic(fmt.Sprintf("metrics: %s 需要 %d 个标签值，实际 %d 个", v.n, len(v.labels), len(lvs)))
	}
	key := strings.Join(lvs, "\xff")
	v.mu.Lock()
	s := v.series[key]
	if s == nil {
		s = &series{labelValues: append([]string(nil), lvs...)}
		if nb > 0 {
			s.buckets = make([]uint64, nb)
		}
		v.series[key] = s
	}
	v.mu.Unlock()
	return s
}

// sorted 返回按标签值排序的序列快照，输出稳定。
func (v *vec) sorted() []*series {
	v.mu.Lock()
	out := make([]*series, 0, len(v.series))
	for _, s := range v.series {
		out = append(out, s)
	}
	v.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		return strings.Join(out[i].labelValues, "\xff") < strings.Join(out[j].labelValues, "\xff")
	})
	return out
}

func (v *vec) pairs(s *series, extra ...string) []string {
	out := make([]string, 0, 2*len(v.labels)+len(extra))
	for i, l := range v.labels {
		out = append(out, l, s.labelValues[i])
	}
	return append(out, extra...)
}

// ---------------------------------------------------------------- Counter

// Counter 是只增不减的计数器（可带标签）。
type Counter struct{ vec }

// NewCounter 定义并登记到 Default。name 应以 _total 结尾。
func NewCounter(name, help string, labels ...string) *Counter {
	return Default.NewCounter(name, help, labels...)
}

// NewCounter 定义计数器并登记到本集合。
func (r *Registry) NewCounter(name, help string, labels ...string) *Counter {
	c := &Counter{newVec(name, help, labels)}
	r.register(c)
	return c
}

// Inc 加 1。
func (c *Counter) Inc(labelValues ...string) { c.Add(1, labelValues...) }

// Add 增加 d（d 必须非负）。
func (c *Counter) Add(d float64, labelValues ...string) {
	if d < 0 {
		return
	}
	s := c.get(labelValues, 0)
	s.mu.Lock()
	s.v += d
	s.mu.Unlock()
}

// Value 返回当前值（测试用）。
func (c *Counter) Value(labelValues ...string) float64 {
	s := c.get(labelValues, 0)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.v
}

func (c *Counter) write(w *Writer) {
	w.Header(c.n, c.help, "counter")
	for _, s := range c.sorted() {
		s.mu.Lock()
		v := s.v
		s.mu.Unlock()
		w.Sample(c.n, v, c.pairs(s)...)
	}
}

// ---------------------------------------------------------------- Gauge

// Gauge 是可增可减的仪表（可带标签）。
type Gauge struct{ vec }

// NewGauge 定义并登记到 Default。
func NewGauge(name, help string, labels ...string) *Gauge {
	return Default.NewGauge(name, help, labels...)
}

// NewGauge 定义仪表并登记到本集合。
func (r *Registry) NewGauge(name, help string, labels ...string) *Gauge {
	g := &Gauge{newVec(name, help, labels)}
	r.register(g)
	return g
}

// Set 设为 v。
func (g *Gauge) Set(v float64, labelValues ...string) {
	s := g.get(labelValues, 0)
	s.mu.Lock()
	s.v = v
	s.mu.Unlock()
}

// Add 增加 d（可为负）。
func (g *Gauge) Add(d float64, labelValues ...string) {
	s := g.get(labelValues, 0)
	s.mu.Lock()
	s.v += d
	s.mu.Unlock()
}

// Value 返回当前值（测试用）。
func (g *Gauge) Value(labelValues ...string) float64 {
	s := g.get(labelValues, 0)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.v
}

func (g *Gauge) write(w *Writer) {
	w.Header(g.n, g.help, "gauge")
	for _, s := range g.sorted() {
		s.mu.Lock()
		v := s.v
		s.mu.Unlock()
		w.Sample(g.n, v, g.pairs(s)...)
	}
}

// ---------------------------------------------------------------- Histogram

// DefBuckets 是耗时直方图（秒）的默认上界。
var DefBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30}

// Histogram 是直方图（可带标签）。
type Histogram struct {
	vec
	bounds []float64
}

// NewHistogram 定义并登记到 Default。buckets 为 nil 时用 DefBuckets。
func NewHistogram(name, help string, buckets []float64, labels ...string) *Histogram {
	return Default.NewHistogram(name, help, buckets, labels...)
}

// NewHistogram 定义直方图并登记到本集合。
func (r *Registry) NewHistogram(name, help string, buckets []float64, labels ...string) *Histogram {
	if buckets == nil {
		buckets = DefBuckets
	}
	b := append([]float64(nil), buckets...)
	sort.Float64s(b)
	h := &Histogram{vec: newVec(name, help, labels), bounds: b}
	r.register(h)
	return h
}

// Observe 记录一个观测值。
func (h *Histogram) Observe(v float64, labelValues ...string) {
	s := h.get(labelValues, len(h.bounds))
	i := sort.SearchFloat64s(h.bounds, v) // 第一个 >= v 的上界
	s.mu.Lock()
	if i < len(h.bounds) {
		s.buckets[i]++
	}
	s.count++
	s.sum += v
	s.mu.Unlock()
}

// ObserveSince 记录从 t0 到现在的秒数。
func (h *Histogram) ObserveSince(t0 time.Time, labelValues ...string) {
	h.Observe(time.Since(t0).Seconds(), labelValues...)
}

// Count 返回观测次数（测试用）。
func (h *Histogram) Count(labelValues ...string) uint64 {
	s := h.get(labelValues, len(h.bounds))
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.count
}

func (h *Histogram) write(w *Writer) {
	w.Header(h.n, h.help, "histogram")
	for _, s := range h.sorted() {
		s.mu.Lock()
		buckets := append([]uint64(nil), s.buckets...)
		count, sum := s.count, s.sum
		s.mu.Unlock()
		var cum uint64
		for i, b := range h.bounds {
			cum += buckets[i]
			w.Sample(h.n+"_bucket", float64(cum), h.pairs(s, "le", formatFloat(b))...)
		}
		w.Sample(h.n+"_bucket", float64(count), h.pairs(s, "le", "+Inf")...)
		w.Sample(h.n+"_sum", sum, h.pairs(s)...)
		w.Sample(h.n+"_count", float64(count), h.pairs(s)...)
	}
}

// ---------------------------------------------------------------- HTTP

// Collector 在每次抓取时输出临时计算的指标（连接池状态、队列积压等）。
type Collector func(w *Writer)

// ContentType 是 Prometheus 文本格式的 Content-Type。
const ContentType = "text/plain; version=0.0.4; charset=utf-8"

var startTime = time.Now()

// WriteAll 输出进程指标、Default 中的全部指标以及 extra。
func WriteAll(out io.Writer, extra ...Collector) error {
	w := &Writer{bw: bufio.NewWriter(out)}
	writeProcess(w)
	Default.Write(w)
	for _, c := range extra {
		if c != nil {
			c(w)
		}
	}
	return w.bw.Flush()
}

// Handler 返回 /metrics 的处理器。
func Handler(extra ...Collector) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		rw.Header().Set("Content-Type", ContentType)
		rw.Header().Set("Cache-Control", "no-store")
		_ = WriteAll(rw, extra...)
	})
}

func writeProcess(w *Writer) {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	w.Gauge("go_goroutines", "当前 goroutine 数。", float64(runtime.NumGoroutine()))
	w.Gauge("go_memstats_heap_alloc_bytes", "堆上已分配且仍在使用的字节数。", float64(ms.HeapAlloc))
	w.Gauge("go_memstats_sys_bytes", "从操作系统获得的内存字节数。", float64(ms.Sys))
	w.Header("go_gc_cycles_total", "已完成的 GC 次数。", "counter")
	w.Sample("go_gc_cycles_total", float64(ms.NumGC))
	w.Gauge("process_start_time_seconds", "进程启动时间（Unix 秒）。", float64(startTime.Unix()))
}
