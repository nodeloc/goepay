// Package webui 内嵌前端构建产物（dist/admin、dist/merchant），并提供带 SPA 回退与缓存策略的静态文件服务。
//
// 路由约定（以 admin 为例，merchant 相同）：
//
//	/admin            → 301 到 /admin/
//	/admin/           → index.html（Cache-Control: no-cache）
//	/admin/assets/*   → 带内容 hash 的构建产物，长期缓存（immutable）
//	/admin/其它静态文件 → 缓存 1 小时
//	/admin/orders/123 → 文件不存在且路径没有扩展名：视为前端路由，返回 index.html
//	/admin/x.png      → 文件不存在且有扩展名：404
//	/admin/api/*      → API 路由应由 api 包先行匹配；落到这里说明接口不存在，返回 404 JSON 而不是 index.html
//
// dist 下的 index.html 在前端尚未构建时是占位页（带 goepay-placeholder 标记），可用 IsPlaceholder 判断。
package webui

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"
	"sync"
	"testing/fstest"
	"time"
)

//go:embed all:dist
var distFS embed.FS

// placeholderMark 是占位页里的标记。
const placeholderMark = `name="goepay-placeholder"`

// 缓存策略。
const (
	cacheIndex     = "no-cache"
	cacheImmutable = "public, max-age=31536000, immutable"
	cacheStatic    = "public, max-age=3600"
)

func validName(name string) bool {
	if name == "" || len(name) > 32 {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func subFS(name string) (fs.FS, bool) {
	if !validName(name) {
		return nil, false
	}
	if st, err := fs.Stat(distFS, "dist/"+name); err == nil && st.IsDir() {
		if sub, err := fs.Sub(distFS, "dist/"+name); err == nil {
			if _, err := fs.Stat(sub, "index.html"); err == nil {
				return sub, true
			}
		}
	}
	// 仓库不提交前端构建产物（dist 下只有 .keep）：内置应用在未构建时提供占位页，保证从源码直接 go build 可用
	if builtinApps[name] {
		return fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte(placeholderPage(name))}}, true
	}
	return nil, false
}

// builtinApps 是随程序发布的前端应用。
var builtinApps = map[string]bool{"admin": true, "merchant": true}

// placeholderPage 是前端未构建时的占位页（不含脚本与外部资源，符合默认 CSP）。
func placeholderPage(name string) string {
	title := map[string]string{"admin": "管理后台", "merchant": "商户中心"}[name]
	return `<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8"><meta ` + placeholderMark + ` content="1">
<meta name="viewport" content="width=device-width,initial-scale=1"><title>GoePay ` + title + `</title></head>
<body><main><h1>GoePay ` + title + `</h1>
<p>前端尚未构建。请在仓库根目录执行 <code>make web</code>（或 <code>pnpm -C web install &amp;&amp; pnpm -C web build</code>）后重新编译，或使用官方 Docker 镜像。</p>
<p>The web console has not been built. Run <code>make web</code> and rebuild, or use the official Docker image.</p>
</main></body></html>
`
}

// Handler 返回前端应用 name（"admin" / "merchant"）的静态资源处理器，处理 /{name} 与 /{name}/... 下的 GET/HEAD 请求。
// name 未知时返回一个始终应答 404 的处理器（不会 panic）。
func Handler(name string) http.Handler {
	sub, ok := subFS(name)
	if !ok {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "前端应用不存在："+name, http.StatusNotFound)
		})
	}
	return newHandler(sub, name)
}

// Exists 判断前端应用 name 的 index.html 是否存在（含占位页）。
func Exists(name string) bool {
	sub, ok := subFS(name)
	if !ok {
		return false
	}
	st, err := fs.Stat(sub, "index.html")
	return err == nil && !st.IsDir()
}

// IsPlaceholder 判断前端应用 name 的 index.html 是否仍是占位页（前端尚未构建）。应用不存在时返回 false。
func IsPlaceholder(name string) bool {
	sub, ok := subFS(name)
	if !ok {
		return false
	}
	return isPlaceholder(sub)
}

func isPlaceholder(fsys fs.FS) bool {
	b, err := fs.ReadFile(fsys, "index.html")
	return err == nil && bytes.Contains(b, []byte(placeholderMark))
}

// contentTypes 覆盖前端产物常见的扩展名，不依赖操作系统的 mime 数据库。
var contentTypes = map[string]string{
	".html":        "text/html; charset=utf-8",
	".js":          "text/javascript; charset=utf-8",
	".mjs":         "text/javascript; charset=utf-8",
	".css":         "text/css; charset=utf-8",
	".json":        "application/json; charset=utf-8",
	".map":         "application/json; charset=utf-8",
	".webmanifest": "application/manifest+json; charset=utf-8",
	".txt":         "text/plain; charset=utf-8",
	".svg":         "image/svg+xml",
	".png":         "image/png",
	".jpg":         "image/jpeg",
	".jpeg":        "image/jpeg",
	".gif":         "image/gif",
	".webp":        "image/webp",
	".avif":        "image/avif",
	".ico":         "image/x-icon",
	".woff":        "font/woff",
	".woff2":       "font/woff2",
	".ttf":         "font/ttf",
	".wasm":        "application/wasm",
}

func contentType(name string) string {
	ext := strings.ToLower(path.Ext(name))
	if ct, ok := contentTypes[ext]; ok {
		return ct
	}
	if ct := mime.TypeByExtension(ext); ct != "" {
		return ct
	}
	return "application/octet-stream"
}

type handler struct {
	fsys   fs.FS
	prefix string   // "/admin"
	etags  sync.Map // 文件路径 → ETag（内嵌文件不变，首次访问时计算一次）
}

// newHandler 基于任意文件系统构造处理器（测试用 fstest.MapFS 注入）。
func newHandler(fsys fs.FS, name string) http.Handler {
	return &handler{fsys: fsys, prefix: "/" + name}
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "方法不允许", http.StatusMethodNotAllowed)
		return
	}
	p := r.URL.Path
	if p == h.prefix {
		target := h.prefix + "/"
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, target, http.StatusMovedPermanently)
		return
	}
	rel, ok := strings.CutPrefix(p, h.prefix+"/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	// 防目录穿越：出现 .. 段、反斜杠或 NUL 一律拒绝（fs.FS 本身也不接受这类路径，这里提前给出明确应答）
	if strings.ContainsAny(rel, "\\\x00") {
		http.NotFound(w, r)
		return
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == ".." {
			http.NotFound(w, r)
			return
		}
	}
	rel = strings.TrimPrefix(path.Clean("/"+rel), "/")

	if rel == "api" || strings.HasPrefix(rel, "api/") {
		h.apiNotFound(w)
		return
	}
	if rel == "" || rel == "index.html" {
		h.serveIndex(w, r)
		return
	}
	if fs.ValidPath(rel) {
		if st, err := fs.Stat(h.fsys, rel); err == nil && st.Mode().IsRegular() {
			cc := cacheStatic
			if strings.HasPrefix(rel, "assets/") {
				cc = cacheImmutable
			}
			h.serveFile(w, r, rel, cc)
			return
		}
	}
	// 文件不存在（或是目录——不列目录）：没有扩展名的路径视为前端路由
	if path.Ext(rel) == "" {
		h.serveIndex(w, r)
		return
	}
	http.NotFound(w, r)
}

func (h *handler) apiNotFound(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write([]byte(`{"code":404,"msg":"接口不存在"}` + "\n"))
}

func (h *handler) serveIndex(w http.ResponseWriter, r *http.Request) {
	if st, err := fs.Stat(h.fsys, "index.html"); err != nil || !st.Mode().IsRegular() {
		http.Error(w, "前端资源缺失：请先构建前端并重新编译", http.StatusServiceUnavailable)
		return
	}
	h.serveFile(w, r, "index.html", cacheIndex)
}

func (h *handler) serveFile(w http.ResponseWriter, r *http.Request, name, cacheControl string) {
	data, err := fs.ReadFile(h.fsys, name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	etag, ok := h.etags.Load(name)
	if !ok {
		sum := sha256.Sum256(data)
		etag = `"` + hex.EncodeToString(sum[:8]) + `"`
		h.etags.Store(name, etag)
	}
	hd := w.Header()
	hd.Set("Content-Type", contentType(name))
	hd.Set("Cache-Control", cacheControl)
	hd.Set("ETag", etag.(string))
	hd.Set("X-Content-Type-Options", "nosniff")
	// 内嵌文件没有修改时间；传零值时间，条件请求只依赖 ETag
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(data))
}
