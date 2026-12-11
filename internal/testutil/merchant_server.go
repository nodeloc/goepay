package testutil

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"
)

// Callback 是模拟商户服务器收到的一次回调。
type Callback struct {
	Method string
	Path   string
	Query  url.Values // GET 参数
	Form   url.Values // POST 表单参数（若有）
	Body   []byte
	Header http.Header
	At     time.Time
}

// Param 取回调参数：先查 GET，再查 POST 表单。
func (c Callback) Param(key string) string {
	if v := c.Query.Get(key); v != "" {
		return v
	}
	return c.Form.Get(key)
}

// MerchantServer 是模拟的商户服务器：记录收到的异步通知，并按配置应答。
// 它监听在 127.0.0.1，投递方需要 allowPrivate 的 HTTP 客户端（测试配置下默认允许）。
type MerchantServer struct {
	*httptest.Server

	mu        sync.Mutex
	callbacks []Callback
	status    int
	body      string
	delay     time.Duration
	handler   func(cb Callback) (status int, body string) // 非 nil 时优先
	notify    chan struct{}
}

// NewMerchantServer 启动模拟商户服务器，默认应答 200 "success"。测试结束自动关闭。
func NewMerchantServer(t testing.TB) *MerchantServer {
	t.Helper()
	ms := &MerchantServer{status: http.StatusOK, body: "success", notify: make(chan struct{}, 1024)}
	ms.Server = httptest.NewServer(http.HandlerFunc(ms.serve))
	t.Cleanup(ms.Server.Close)
	return ms
}

func (ms *MerchantServer) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	cb := Callback{Method: r.Method, Path: r.URL.Path, Query: r.URL.Query(), Body: body, Header: r.Header.Clone(), At: time.Now()}
	if form, err := url.ParseQuery(string(body)); err == nil && r.Header.Get("Content-Type") == "application/x-www-form-urlencoded" {
		cb.Form = form
	}

	ms.mu.Lock()
	ms.callbacks = append(ms.callbacks, cb)
	status, respBody, delay, h := ms.status, ms.body, ms.delay, ms.handler
	ms.mu.Unlock()

	select {
	case ms.notify <- struct{}{}:
	default:
	}
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
			return
		}
	}
	if h != nil {
		status, respBody = h(cb)
	}
	w.WriteHeader(status)
	_, _ = io.WriteString(w, respBody)
}

// NotifyURL 返回可填入订单 notify_url 的地址。
func (ms *MerchantServer) NotifyURL() string { return ms.URL + "/notify" }

// ReturnURL 返回可填入订单 return_url 的地址。
func (ms *MerchantServer) ReturnURL() string { return ms.URL + "/return" }

// Respond 设置之后每次回调的应答状态码与内容（如 500 / "fail"）。
func (ms *MerchantServer) Respond(status int, body string) {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	ms.status, ms.body, ms.handler = status, body, nil
}

// RespondFunc 用函数决定每次回调的应答（如前两次失败、第三次成功）。
func (ms *MerchantServer) RespondFunc(fn func(cb Callback) (status int, body string)) {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	ms.handler = fn
}

// Delay 让之后的每次应答延迟 d（模拟超时）。
func (ms *MerchantServer) Delay(d time.Duration) {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	ms.delay = d
}

// Callbacks 返回已收到的全部回调（副本）。
func (ms *MerchantServer) Callbacks() []Callback {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	return append([]Callback(nil), ms.callbacks...)
}

// Count 返回已收到的回调次数。
func (ms *MerchantServer) Count() int {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	return len(ms.callbacks)
}

// Reset 清空已记录的回调。
func (ms *MerchantServer) Reset() {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	ms.callbacks = nil
}

// WaitCount 等待回调次数达到 n，超时返回 false。
func (ms *MerchantServer) WaitCount(n int, timeout time.Duration) bool {
	deadline := time.After(timeout)
	for {
		if ms.Count() >= n {
			return true
		}
		select {
		case <-ms.notify:
		case <-time.After(20 * time.Millisecond):
		case <-deadline:
			return ms.Count() >= n
		}
	}
}
