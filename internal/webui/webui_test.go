package webui

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

const testIndex = `<!doctype html><html><head><title>管理后台</title></head><body><div id="root"></div><script type="module" src="/admin/assets/index-a1b2c3d4.js"></script></body></html>`

func testFS() fstest.MapFS {
	return fstest.MapFS{
		"index.html":                 {Data: []byte(testIndex)},
		"assets/index-a1b2c3d4.js":   {Data: []byte(`console.log("app")`)},
		"assets/index-e5f6a7b8.css":  {Data: []byte(`body{margin:0}`)},
		"assets/logo-0f1e2d3c.svg":   {Data: []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`)},
		"assets/font-11223344.woff2": {Data: []byte("woff2-bytes")},
		"favicon.ico":                {Data: []byte{0, 0, 1, 0}},
		"robots.txt":                 {Data: []byte("User-agent: *\nDisallow: /\n")},
		"docs/guide":                 {Data: []byte("无扩展名的真实文件")},
	}
}

func get(h http.Handler, method, target string, hdr ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestRedirectToTrailingSlash(t *testing.T) {
	h := newHandler(testFS(), "admin")
	rec := get(h, "GET", "/admin")
	if rec.Code != http.StatusMovedPermanently || rec.Header().Get("Location") != "/admin/" {
		t.Fatalf("%d %q", rec.Code, rec.Header().Get("Location"))
	}
	rec = get(h, "GET", "/admin?from=bookmark")
	if rec.Header().Get("Location") != "/admin/?from=bookmark" {
		t.Fatalf("跳转应保留查询串：%q", rec.Header().Get("Location"))
	}
}

func TestIndexAndSPAFallback(t *testing.T) {
	h := newHandler(testFS(), "admin")
	for _, p := range []string{"/admin/", "/admin/index.html", "/admin/orders", "/admin/orders/2024010203040512345", "/admin/merchants/1001/detail", "/admin/assets", "/admin/docs"} {
		rec := get(h, "GET", p)
		if rec.Code != 200 || rec.Body.String() != testIndex {
			t.Errorf("%s 应返回 index.html：%d", p, rec.Code)
			continue
		}
		if rec.Header().Get("Cache-Control") != "no-cache" {
			t.Errorf("%s 的 index.html 必须 no-cache：%q", p, rec.Header().Get("Cache-Control"))
		}
		if rec.Header().Get("Content-Type") != "text/html; charset=utf-8" {
			t.Errorf("%s Content-Type=%q", p, rec.Header().Get("Content-Type"))
		}
		if rec.Header().Get("ETag") == "" {
			t.Errorf("%s 缺少 ETag", p)
		}
	}
	// 目录不列出：/admin/assets/ 回退为 index.html 而不是文件列表
	rec := get(h, "GET", "/admin/assets/")
	if rec.Code != 200 || rec.Body.String() != testIndex || strings.Contains(rec.Body.String(), "index-a1b2c3d4.js\"") && strings.Contains(rec.Body.String(), "<pre>") {
		t.Fatalf("目录不应被列出：%d %s", rec.Code, rec.Body.String())
	}
}

func TestStaticFilesAndCacheHeaders(t *testing.T) {
	h := newHandler(testFS(), "admin")
	cases := []struct {
		path, contentType, cacheControl, body string
	}{
		{"/admin/assets/index-a1b2c3d4.js", "text/javascript; charset=utf-8", "public, max-age=31536000, immutable", `console.log("app")`},
		{"/admin/assets/index-e5f6a7b8.css", "text/css; charset=utf-8", "public, max-age=31536000, immutable", `body{margin:0}`},
		{"/admin/assets/logo-0f1e2d3c.svg", "image/svg+xml", "public, max-age=31536000, immutable", ""},
		{"/admin/assets/font-11223344.woff2", "font/woff2", "public, max-age=31536000, immutable", "woff2-bytes"},
		{"/admin/favicon.ico", "image/x-icon", "public, max-age=3600", ""},
		{"/admin/robots.txt", "text/plain; charset=utf-8", "public, max-age=3600", ""},
		{"/admin/docs/guide", "application/octet-stream", "public, max-age=3600", "无扩展名的真实文件"},
	}
	for _, tc := range cases {
		rec := get(h, "GET", tc.path)
		if rec.Code != 200 {
			t.Errorf("%s：%d", tc.path, rec.Code)
			continue
		}
		if got := rec.Header().Get("Content-Type"); got != tc.contentType {
			t.Errorf("%s Content-Type=%q，期望 %q", tc.path, got, tc.contentType)
		}
		if got := rec.Header().Get("Cache-Control"); got != tc.cacheControl {
			t.Errorf("%s Cache-Control=%q，期望 %q", tc.path, got, tc.cacheControl)
		}
		if tc.body != "" && rec.Body.String() != tc.body {
			t.Errorf("%s body=%q", tc.path, rec.Body.String())
		}
		if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s 缺少 nosniff", tc.path)
		}
	}
}

func TestMissingFiles(t *testing.T) {
	h := newHandler(testFS(), "admin")
	// 有扩展名且不存在：404，不回退 index.html（否则浏览器会把 HTML 当 JS/CSS 解析）
	for _, p := range []string{"/admin/assets/index-deadbeef.js", "/admin/missing.css", "/admin/a/b/c.png", "/admin/orders/export.csv"} {
		rec := get(h, "GET", p)
		if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "<div id=\"root\">") {
			t.Errorf("%s 应 404：%d", p, rec.Code)
		}
	}
	// 前缀不匹配
	for _, p := range []string{"/", "/merchant/", "/administrator", "/adminx/"} {
		if rec := get(h, "GET", p); rec.Code != http.StatusNotFound {
			t.Errorf("%s 不属于本应用，应 404：%d", p, rec.Code)
		}
	}
}

func TestAPIPathsNeverFallBackToIndex(t *testing.T) {
	h := newHandler(testFS(), "admin")
	for _, p := range []string{"/admin/api", "/admin/api/", "/admin/api/orders", "/admin/api/auth/session", "/admin/api/no/such/route"} {
		rec := get(h, "GET", p)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s 应 404：%d", p, rec.Code)
			continue
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
			t.Errorf("%s 应返回 JSON：%q", p, ct)
		}
		if got := strings.TrimSpace(rec.Body.String()); got != `{"code":404,"msg":"接口不存在"}` {
			t.Errorf("%s body=%s", p, got)
		}
	}
	// 只是名字以 api 开头的前端路由不受影响
	if rec := get(h, "GET", "/admin/apikeys"); rec.Code != 200 || rec.Body.String() != testIndex {
		t.Fatalf("/admin/apikeys 是前端路由：%d", rec.Code)
	}
}

func TestMethods(t *testing.T) {
	h := newHandler(testFS(), "admin")
	for _, m := range []string{"POST", "PUT", "DELETE", "PATCH", "OPTIONS"} {
		rec := get(h, m, "/admin/")
		if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET, HEAD" {
			t.Errorf("%s 应 405 并带 Allow：%d %q", m, rec.Code, rec.Header().Get("Allow"))
		}
	}
	rec := get(h, "HEAD", "/admin/assets/index-a1b2c3d4.js")
	if rec.Code != 200 || rec.Body.Len() != 0 || rec.Header().Get("Content-Length") != "18" {
		t.Fatalf("HEAD 应只返回头：%d len=%d cl=%q", rec.Code, rec.Body.Len(), rec.Header().Get("Content-Length"))
	}
}

func TestPathTraversal(t *testing.T) {
	// 应用目录之外放一个「机密」文件，确认无论如何都读不到
	root := fstest.MapFS{
		"admin/index.html":    {Data: []byte(testIndex)},
		"admin/robots.txt":    {Data: []byte("ok")},
		"secret.txt":          {Data: []byte("TOP-SECRET")},
		"merchant/index.html": {Data: []byte("MERCHANT-APP")},
	}
	sub, err := fs.Sub(root, "admin")
	if err != nil {
		t.Fatal(err)
	}
	h := newHandler(sub, "admin")
	attacks := []string{
		"/admin/../secret.txt",
		"/admin/..%2fsecret.txt",
		"/admin/%2e%2e/secret.txt",
		"/admin/assets/../../secret.txt",
		"/admin/..\\secret.txt",
		"/admin/%2e%2e%5csecret.txt",
		"/admin/./../merchant/index.html",
		"/admin//../secret.txt",
		"/admin/..",
		"/admin/../",
		"/admin/robots.txt%00.html",
		"/admin/....//secret.txt",
	}
	for _, a := range attacks {
		req := httptest.NewRequest("GET", "/admin/", nil)
		// 直接设置解码后的路径，模拟各种编码绕过
		u := strings.NewReplacer("%2f", "/", "%2e", ".", "%5c", "\\", "%00", "\x00").Replace(a)
		req.URL.Path = u
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		body := rec.Body.String()
		if strings.Contains(body, "TOP-SECRET") || strings.Contains(body, "MERCHANT-APP") {
			t.Fatalf("目录穿越成功：%q → %s", a, body)
		}
		if strings.Contains(u, "..") && !strings.Contains(u, "....") && rec.Code != http.StatusNotFound {
			t.Errorf("含 .. 的路径应 404：%q → %d", a, rec.Code)
		}
	}
}

func TestConditionalRequests(t *testing.T) {
	h := newHandler(testFS(), "admin")
	first := get(h, "GET", "/admin/")
	etag := first.Header().Get("ETag")
	if etag == "" {
		t.Fatal("缺少 ETag")
	}
	rec := get(h, "GET", "/admin/", "If-None-Match", etag)
	if rec.Code != http.StatusNotModified || rec.Body.Len() != 0 {
		t.Fatalf("ETag 命中应 304：%d", rec.Code)
	}
	rec = get(h, "GET", "/admin/", "If-None-Match", `"stale"`)
	if rec.Code != 200 {
		t.Fatalf("ETag 不匹配应 200：%d", rec.Code)
	}
	// 不同文件 ETag 不同；同一文件稳定
	js := get(h, "GET", "/admin/assets/index-a1b2c3d4.js").Header().Get("ETag")
	if js == etag || get(h, "GET", "/admin/").Header().Get("ETag") != etag {
		t.Fatal("ETag 应按内容计算且稳定")
	}
	// Range 请求
	rec = get(h, "GET", "/admin/assets/index-a1b2c3d4.js", "Range", "bytes=0-6")
	if rec.Code != http.StatusPartialContent || rec.Body.String() != "console" {
		t.Fatalf("Range：%d %q", rec.Code, rec.Body.String())
	}
}

func TestMissingIndex(t *testing.T) {
	h := newHandler(fstest.MapFS{"assets/app-12345678.js": {Data: []byte("x")}}, "admin")
	for _, p := range []string{"/admin/", "/admin/orders"} {
		rec := get(h, "GET", p)
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "前端资源缺失") {
			t.Errorf("%s：index.html 缺失应 503 并给出提示：%d %s", p, rec.Code, rec.Body.String())
		}
	}
	// 其它静态文件仍可访问
	if rec := get(h, "GET", "/admin/assets/app-12345678.js"); rec.Code != 200 {
		t.Fatalf("静态文件：%d", rec.Code)
	}
}

func TestPlaceholderDetection(t *testing.T) {
	ph := fstest.MapFS{"index.html": {Data: []byte(`<html><head><meta name="goepay-placeholder" content="1"></head></html>`)}}
	if !isPlaceholder(ph) {
		t.Fatal("应识别占位页")
	}
	if isPlaceholder(testFS()) {
		t.Fatal("真实构建产物不是占位页")
	}
	if isPlaceholder(fstest.MapFS{}) {
		t.Fatal("index.html 缺失不算占位页")
	}
}

// 内嵌的 dist：两个应用都必须有 index.html（真实构建产物或占位页均可），且 Handler 可用。
func TestEmbeddedApps(t *testing.T) {
	for _, name := range []string{"admin", "merchant"} {
		if !Exists(name) {
			t.Fatalf("内嵌的 %s/index.html 不存在", name)
		}
		rec := get(Handler(name), "GET", "/"+name+"/")
		if rec.Code != 200 || !strings.Contains(strings.ToLower(rec.Body.String()), "<!doctype html>") {
			t.Fatalf("%s 首页：%d", name, rec.Code)
		}
		if rec.Header().Get("Cache-Control") != "no-cache" {
			t.Fatalf("%s 首页应 no-cache", name)
		}
		if rec := get(Handler(name), "GET", "/"+name+"/some/spa/route"); rec.Code != 200 {
			t.Fatalf("%s SPA 回退：%d", name, rec.Code)
		}
		if rec := get(Handler(name), "GET", "/"+name+"/api/nope"); rec.Code != 404 {
			t.Fatalf("%s API 404：%d", name, rec.Code)
		}
		_ = IsPlaceholder(name) // 占位页或真实产物均可，只要求不 panic
	}

	// 未知或非法的应用名：404，不 panic
	for _, name := range []string{"nope", "", "../admin", "admin/..", "ADMIN", "a b"} {
		if Exists(name) || IsPlaceholder(name) {
			t.Errorf("%q 不应存在", name)
		}
		rec := get(Handler(name), "GET", "/whatever/")
		if rec.Code != http.StatusNotFound {
			t.Errorf("未知应用 %q 应 404：%d", name, rec.Code)
		}
	}
}
