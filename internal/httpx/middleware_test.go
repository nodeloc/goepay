package httpx

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// logCapture 返回写入缓冲区的 JSON logger，便于断言日志内容。
func logCapture(level slog.Level) (*slog.Logger, *bytes.Buffer) {
	buf := &bytes.Buffer{}
	return slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: level})), buf
}

func decodeEnvelope(t *testing.T, body io.Reader) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.NewDecoder(body).Decode(&m); err != nil {
		t.Fatalf("响应不是 JSON：%v", err)
	}
	return m
}

func TestRequestID(t *testing.T) {
	var seen string
	h := RequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = GetRequestID(r.Context())
	}))

	// 未提供：生成 32 位 hex
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if len(seen) != 32 || rec.Header().Get("X-Request-Id") != seen {
		t.Fatalf("应生成请求号并写回响应头：%q / %q", seen, rec.Header().Get("X-Request-Id"))
	}
	first := seen

	// 合法的外部请求号被沿用
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("X-Request-Id", "abc-DEF_123")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if seen != "abc-DEF_123" || rec.Header().Get("X-Request-Id") != "abc-DEF_123" {
		t.Fatalf("合法请求号应沿用：%q", seen)
	}

	// 非法的（含特殊字符 / 过长）被替换，防止日志注入
	for _, bad := range []string{"a b", "x\"y", "id;rm", "中文", strings.Repeat("a", 65), "a\nb"} {
		req := httptest.NewRequest("GET", "/", nil)
		req.Header["X-Request-Id"] = []string{bad}
		h.ServeHTTP(httptest.NewRecorder(), req)
		if seen == bad || len(seen) != 32 || seen == first {
			t.Errorf("非法请求号 %q 应被重新生成，实际 %q", bad, seen)
		}
	}
	if GetRequestID(httptest.NewRequest("GET", "/", nil).Context()) != "" {
		t.Fatal("未挂中间件时应返回空串")
	}
}

func TestRecover(t *testing.T) {
	logger, buf := logCapture(slog.LevelInfo)
	h := RequestID(Recover(logger)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/panic":
			panic("数据库密码是 hunter2")
		case "/partial":
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte("partial"))
			panic("late")
		case "/abort":
			panic(http.ErrAbortHandler)
		}
		_, _ = w.Write([]byte("fine"))
	})))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/panic?sign=SECRET", nil))
	if rec.Code != 500 {
		t.Fatalf("status=%d", rec.Code)
	}
	body := rec.Body.String()
	env := decodeEnvelope(t, strings.NewReader(body))
	if env["code"].(float64) != 500 || env["msg"] != "系统繁忙，请稍后再试" {
		t.Fatalf("信封不符：%v", env)
	}
	if strings.Contains(body, "hunter2") {
		t.Fatal("panic 内容不得返回给客户端")
	}
	logged := buf.String()
	if !strings.Contains(logged, "hunter2") || !strings.Contains(logged, "stack") || !strings.Contains(logged, "request_id") {
		t.Fatalf("应记录 panic 与堆栈：%s", logged)
	}
	if strings.Contains(logged, "SECRET") {
		t.Fatal("日志不得包含查询串")
	}

	// 已写出部分响应：不再追加信封
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/partial", nil))
	if rec.Code != http.StatusAccepted || rec.Body.String() != "partial" {
		t.Fatalf("已写出的响应不应被改写：%d %q", rec.Code, rec.Body.String())
	}

	// ErrAbortHandler 继续上抛
	func() {
		defer func() {
			if rec := recover(); rec != http.ErrAbortHandler {
				t.Fatalf("ErrAbortHandler 应继续上抛：%v", rec)
			}
		}()
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/abort", nil))
	}()

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/ok", nil))
	if rec.Code != 200 || rec.Body.String() != "fine" {
		t.Fatal("正常请求不受影响")
	}
}

func TestAccessLog(t *testing.T) {
	logger, buf := logCapture(slog.LevelInfo)
	h := RequestID(AccessLog(logger)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/err":
			w.WriteHeader(http.StatusBadGateway)
		case "/silent":
		default:
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte("hello"))
		}
	})))

	req := httptest.NewRequest("POST", "/api.php?act=query&pid=1001&key=MERCHANTKEY&sign=SIGNVALUE", strings.NewReader("password=TOPSECRET"))
	req.Header.Set("User-Agent", strings.Repeat("u", 500))
	req.RemoteAddr = "198.51.100.7:4321"
	h.ServeHTTP(httptest.NewRecorder(), req)

	line := buf.String()
	var entry map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &entry); err != nil {
		t.Fatalf("日志不是单行 JSON：%v\n%s", err, line)
	}
	if entry["method"] != "POST" || entry["path"] != "/api.php" || entry["status"].(float64) != 201 ||
		entry["bytes"].(float64) != 5 || entry["ip"] != "198.51.100.7" || entry["request_id"] == "" {
		t.Fatalf("字段不符：%v", entry)
	}
	if len(entry["ua"].(string)) != 200 {
		t.Fatalf("UA 应截断到 200：%d", len(entry["ua"].(string)))
	}
	if _, ok := entry["duration_ms"]; !ok {
		t.Fatal("缺少耗时")
	}
	for _, secret := range []string{"MERCHANTKEY", "SIGNVALUE", "TOPSECRET", "act=query"} {
		if strings.Contains(line, secret) {
			t.Fatalf("日志不得包含查询串或请求体：发现 %q", secret)
		}
	}

	// 5xx 记 error 级别；未显式写状态码按 200
	buf.Reset()
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/err", nil))
	if !strings.Contains(buf.String(), `"level":"ERROR"`) || !strings.Contains(buf.String(), `"status":502`) {
		t.Fatalf("5xx 应为 error 级别：%s", buf.String())
	}
	buf.Reset()
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/silent", nil))
	if !strings.Contains(buf.String(), `"status":200`) {
		t.Fatalf("未写状态码按 200：%s", buf.String())
	}

	// /healthz 降为 debug：info 级别下不输出
	buf.Reset()
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/healthz", nil))
	if buf.Len() != 0 {
		t.Fatalf("/healthz 在 info 级别不应输出：%s", buf.String())
	}
	dbg, dbuf := logCapture(slog.LevelDebug)
	AccessLog(dbg)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).
		ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/healthz", nil))
	if !strings.Contains(dbuf.String(), `"level":"DEBUG"`) {
		t.Fatalf("/healthz 应以 debug 输出：%s", dbuf.String())
	}
}

func TestAccessLogAndRecoverShareWriter(t *testing.T) {
	logger, buf := logCapture(slog.LevelInfo)
	h := AccessLog(logger)(Recover(logger)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("boom")
	})))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/x", nil))
	if rec.Code != 500 || !strings.Contains(buf.String(), `"status":500`) {
		t.Fatalf("访问日志应记录 Recover 写出的 500：%d %s", rec.Code, buf.String())
	}
}

func TestRespWriterPassThrough(t *testing.T) {
	rec := httptest.NewRecorder()
	rw := wrapWriter(rec)
	if wrapWriter(rw) != rw {
		t.Fatal("重复包装应复用")
	}
	rw.WriteHeader(http.StatusEarlyHints)
	if rw.wrote {
		t.Fatal("1xx 不算最终状态")
	}
	rw.Flush()
	if !rec.Flushed {
		t.Fatal("Flush 应透传")
	}
	if rw.Unwrap() != http.ResponseWriter(rec) {
		t.Fatal("Unwrap 应返回底层 writer")
	}
}

func TestSecurityHeaders(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/pay" {
			// handler 可以覆盖默认策略
			w.Header().Set("Content-Security-Policy", "default-src 'self'; form-action https:")
		}
	})
	rec := httptest.NewRecorder()
	SecurityHeaders(SecurityOptions{})(next).ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	h := rec.Header()
	want := map[string]string{
		"X-Content-Type-Options":  "nosniff",
		"X-Frame-Options":         "DENY",
		"Referrer-Policy":         "strict-origin-when-cross-origin",
		"Content-Security-Policy": DefaultCSP,
	}
	for k, v := range want {
		if h.Get(k) != v {
			t.Errorf("%s = %q，期望 %q", k, h.Get(k), v)
		}
	}
	if h.Get("Permissions-Policy") == "" {
		t.Error("缺少 Permissions-Policy")
	}
	if h.Get("Strict-Transport-Security") != "" {
		t.Error("未开启 HSTS 时不应输出")
	}
	for _, part := range []string{"default-src 'self'", "object-src 'none'", "frame-ancestors 'none'", "base-uri 'self'", "script-src 'self'"} {
		if !strings.Contains(DefaultCSP, part) {
			t.Errorf("DefaultCSP 缺少 %q", part)
		}
	}
	if strings.Contains(DefaultCSP, "script-src 'self' 'unsafe-inline'") || strings.Contains(DefaultCSP, "unsafe-eval") {
		t.Error("默认策略不得允许内联/eval 脚本")
	}

	rec = httptest.NewRecorder()
	SecurityHeaders(SecurityOptions{HSTS: true, CSP: "default-src 'none'"})(next).ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if !strings.HasPrefix(rec.Header().Get("Strict-Transport-Security"), "max-age=") || rec.Header().Get("Content-Security-Policy") != "default-src 'none'" {
		t.Fatalf("自定义选项未生效：%v", rec.Header())
	}

	rec = httptest.NewRecorder()
	SecurityHeaders(SecurityOptions{})(next).ServeHTTP(rec, httptest.NewRequest("GET", "/pay", nil))
	if !strings.Contains(rec.Header().Get("Content-Security-Policy"), "form-action https:") {
		t.Fatal("handler 应能覆盖 CSP")
	}
}

func TestBodyLimit(t *testing.T) {
	var readErr error
	var got int
	h := BodyLimit(10)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		got, readErr = len(b), err
		if err != nil {
			Fail(w, r, err)
			return
		}
		OK(w, nil)
	}))

	// 未超限
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/", strings.NewReader("0123456789")))
	if rec.Code != 200 || got != 10 || readErr != nil {
		t.Fatalf("恰好等于上限应放行：%d %d %v", rec.Code, got, readErr)
	}

	// Content-Length 已超限：不进入 handler
	got = -1
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/", strings.NewReader("0123456789X")))
	if rec.Code != http.StatusRequestEntityTooLarge || got != -1 {
		t.Fatalf("应直接 413：%d got=%d", rec.Code, got)
	}
	if env := decodeEnvelope(t, rec.Body); env["code"].(float64) != 413 || env["msg"] != "请求体过大" {
		t.Fatalf("信封不符：%v", env)
	}

	// 未声明长度（chunked）：读取时被截断，Fail 映射为 413
	req := httptest.NewRequest("POST", "/", io.NopCloser(strings.NewReader(strings.Repeat("x", 100))))
	req.ContentLength = -1
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge || readErr == nil {
		t.Fatalf("流式超限应 413：%d %v", rec.Code, readErr)
	}

	// n<=0 不限制；GET 无请求体不受影响
	rec = httptest.NewRecorder()
	BodyLimit(0)(h).ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != 200 {
		t.Fatalf("GET：%d", rec.Code)
	}
}
