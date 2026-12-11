package paypage

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"html"
	"html/template"
	"io/fs"
	"net/http"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/sysconf"
)

//go:embed templates static
var embedded embed.FS

// templates 是解析好的模板集合：每个页面 = 公共布局 + 自己的 content。
type templates struct {
	pages map[string]*template.Template // 键：templates/pages 下的文件名（不含扩展名）
	docs  map[string]*template.Template // 键：templates/doc 下的文件名（不含扩展名）
}

var (
	tplOnce  sync.Once
	tplCache *templates

	assetOnce sync.Once
	assetVer  string
)

// assetVersion 是静态资源的版本号：全部内嵌静态文件内容的哈希，内容不变则版本不变。
func assetVersion() string {
	assetOnce.Do(func() {
		sum := sha256.New()
		var names []string
		_ = fs.WalkDir(embedded, "static", func(p string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				names = append(names, p)
			}
			return nil
		})
		sort.Strings(names)
		for _, n := range names {
			b, _ := embedded.ReadFile(n)
			sum.Write([]byte(n))
			sum.Write([]byte{0})
			sum.Write(b)
		}
		assetVer = hex.EncodeToString(sum.Sum(nil))[:10]
	})
	return assetVer
}

// assetURL 返回带版本查询串的静态资源地址。
func assetURL(name string) string {
	return "/static/pay/" + name + "?v=" + assetVersion()
}

var tplFuncs = template.FuncMap{
	"asset":   assetURL,
	"yuan":    func(a money.Amount) string { return a.String() },
	"payIcon": payIconURL,
	"table":   docTable,
	"sample":  docSample,
}

func loadTemplates() *templates {
	tplOnce.Do(func() {
		base := template.Must(template.New("layout").Funcs(tplFuncs).ParseFS(embedded, "templates/layout.html"))
		t := &templates{pages: map[string]*template.Template{}, docs: map[string]*template.Template{}}
		pages, err := fs.Glob(embedded, "templates/pages/*.html")
		if err != nil {
			panic(err)
		}
		for _, p := range pages {
			name := strings.TrimSuffix(path.Base(p), ".html")
			t.pages[name] = template.Must(template.Must(base.Clone()).ParseFS(embedded, p))
		}
		docs, err := fs.Glob(embedded, "templates/doc/*.html")
		if err != nil {
			panic(err)
		}
		for _, p := range docs {
			name := strings.TrimSuffix(path.Base(p), ".html")
			t.docs[name] = template.Must(template.Must(base.Clone()).ParseFS(embedded, "templates/docshell.html", p))
		}
		tplCache = t
	})
	return tplCache
}

// view 是渲染一个页面所需的全部数据。
type view struct {
	Title    string
	SiteName string
	Nonce    string         // 内联脚本的一次性 nonce
	Page     string         // 页面标识：body 的 class，也是前端脚本的分支依据
	NoIndex  bool           // 支付相关页面不希望被搜索引擎收录
	Refresh  string         // <meta http-equiv="refresh"> 的 content（无脚本时的兜底跳转）
	Boot     map[string]any // 传给前端脚本的数据（模板在 JS 上下文中做 JSON 编码）
	D        any            // 页面自己的数据

	formAction string // 额外允许的表单提交目标（CSP form-action），仅承载上游表单的页面使用
	cacheable  bool   // 首页、文档等公开页面允许短时间缓存
}

func newNonce() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err) // 系统随机数不可用时不能继续提供服务
	}
	return base64.RawURLEncoding.EncodeToString(b[:])
}

// buildCSP 生成页面的内容安全策略。
//
// 默认什么都不允许，再逐项放开：脚本只允许本站文件与带 nonce 的内联脚本；样式只允许本站文件（无内联样式）；
// 图片允许本站与 data:；XHR 只允许本站；表单只能提交到本站。formAction 非空时追加为允许的表单目标。
func buildCSP(nonce, formAction string) string {
	fa := "'self'"
	if formAction != "" {
		fa += " " + formAction
	}
	return "default-src 'none'; script-src 'self' 'nonce-" + nonce + "'; style-src 'self'; img-src 'self' data:; " +
		"font-src 'self'; connect-src 'self'; form-action " + fa + "; base-uri 'none'; frame-ancestors 'none'"
}

func (h *Handler) siteName(r *http.Request) string {
	if v := strings.TrimSpace(h.a.Conf.GetString(r.Context(), sysconf.KeySiteName)); v != "" {
		return v
	}
	return "GoePay"
}

// render 渲染页面。先写入缓冲区，模板执行失败时返回 500 而不是输出半个页面。
func (h *Handler) render(w http.ResponseWriter, r *http.Request, status int, t *template.Template, v *view) {
	if t == nil {
		h.log.Error("paypage: 模板不存在", "page", v.Page)
		http.Error(w, "系统繁忙，请稍后再试", http.StatusInternalServerError)
		return
	}
	v.SiteName = h.siteName(r)
	v.Nonce = newNonce()
	if v.Boot == nil {
		v.Boot = map[string]any{}
	}
	v.Boot["page"] = v.Page

	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, "layout", v); err != nil {
		h.log.Error("paypage: 渲染模板失败", "page", v.Page, "err", err, "request_id", httpx.GetRequestID(r.Context()))
		http.Error(w, "系统繁忙，请稍后再试", http.StatusInternalServerError)
		return
	}
	hd := w.Header()
	hd.Set("Content-Type", "text/html; charset=utf-8")
	hd.Set("Content-Security-Policy", buildCSP(v.Nonce, v.formAction))
	if v.cacheable && status == http.StatusOK {
		hd.Set("Cache-Control", "no-cache")
	} else {
		hd.Set("Cache-Control", "no-store")
	}
	if v.NoIndex {
		hd.Set("X-Robots-Tag", "noindex, nofollow")
	}
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = w.Write(buf.Bytes())
	}
}

func (h *Handler) page(w http.ResponseWriter, r *http.Request, status int, name string, v *view) {
	v.Page = name
	h.render(w, r, status, h.tpl.pages[name], v)
}

// ---------------------------------------------------------------- 提示页

// link 是提示页 / 结果页上的一个操作按钮。
type link struct {
	Text    string
	Href    string
	Primary bool
}

// notice 是提示页的数据。
type notice struct {
	Kind      string // error / warn / info / success，决定图标与配色
	Heading   string
	Msg       string
	Actions   []link
	RequestID string
}

// message 渲染统一的提示页。
func (h *Handler) message(w http.ResponseWriter, r *http.Request, status int, kind, heading, msg string, actions ...link) {
	h.page(w, r, status, "message", &view{
		Title:   heading,
		NoIndex: true,
		D: notice{
			Kind: kind, Heading: heading, Msg: msg, Actions: actions,
			RequestID: httpx.GetRequestID(r.Context()),
		},
	})
}

// gone 是「链接无效」页：订单不存在与令牌错误共用，外部无法区分。
func (h *Handler) gone(w http.ResponseWriter, r *http.Request) {
	h.message(w, r, http.StatusNotFound, "error", "页面不存在", "链接无效或已失效，请返回商户页面重新发起支付。")
}

// internal 记录内部错误并展示通用提示（不向页面泄露细节）。
func (h *Handler) internal(w http.ResponseWriter, r *http.Request, what string, err error) {
	if errors.Is(err, r.Context().Err()) && r.Context().Err() != nil {
		return // 买家已离开页面
	}
	h.log.Error("paypage: "+what, "err", err, "path", r.URL.Path, "request_id", httpx.GetRequestID(r.Context()))
	h.message(w, r, http.StatusInternalServerError, "error", "系统繁忙", "暂时无法处理您的请求，请稍后重试。")
}

// bizFail 把业务错误展示为提示页：BizError 与通道的可展示错误显示其消息，其余按内部错误处理。
func (h *Handler) bizFail(w http.ResponseWriter, r *http.Request, what string, err error, actions ...link) {
	var ce *channel.Error
	switch {
	case errors.As(err, &ce):
		h.message(w, r, http.StatusUnprocessableEntity, "error", "无法发起支付", ce.Msg, actions...)
	default:
		be, ok := model.AsBizError(err)
		if !ok {
			h.internal(w, r, what, err)
			return
		}
		status := be.HTTPStatus
		if status < 400 || status > 599 {
			status = http.StatusUnprocessableEntity
		}
		h.message(w, r, status, "error", "无法完成操作", be.Msg, actions...)
	}
}

// ---------------------------------------------------------------- 小工具

// fmtTime 按业务时区格式化时间。
func fmtTime(t time.Time) string {
	return t.In(model.Location).Format("2006-01-02 15:04:05")
}

// codeColumns 是文档表格里整列按代码样式显示的表头。
var codeColumns = map[string]bool{"变量名": true, "调用值": true, "状态值": true, "取值": true}

// nowrapColumns 是内容很短、不应折行的列（否则窄屏下会把 String 拆成两行）。
var nowrapColumns = map[string]bool{"变量名": true, "调用值": true, "状态值": true, "取值": true, "必填": true, "类型": true}

// docTable 把「|」分隔的多行文本渲染成表格（文档页用）：第一个参数是表头，第二个参数每行一条记录。
// 单元格内容全部转义；用 ^ 包住的片段渲染为 <code>；表头在 codeColumns 中的列整列按代码显示。
func docTable(header, rows string) template.HTML {
	heads := strings.Split(header, "|")
	n := len(heads)
	var b strings.Builder
	b.WriteString(`<div class="table-wrap" tabindex="0" role="group" aria-label="表格，可横向滚动"><table`)
	if n >= 4 {
		b.WriteString(` class="wide"`) // 列多的表格在窄屏上横向滚动，而不是把每一列挤成一两个字宽
	}
	b.WriteString(`><thead><tr>`)
	for i, c := range heads {
		heads[i] = strings.TrimSpace(c)
		b.WriteString(`<th scope="col">`)
		b.WriteString(html.EscapeString(heads[i]))
		b.WriteString(`</th>`)
	}
	b.WriteString(`</tr></thead><tbody>`)
	for _, line := range strings.Split(rows, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		cells := strings.SplitN(line, "|", n)
		b.WriteString(`<tr>`)
		for i := 0; i < n; i++ {
			cell := ""
			if i < len(cells) {
				cell = strings.TrimSpace(cells[i])
			}
			if nowrapColumns[heads[i]] {
				b.WriteString(`<td class="nw">`)
			} else {
				b.WriteString(`<td>`)
			}
			if codeColumns[heads[i]] && cell != "" {
				b.WriteString("<code>" + html.EscapeString(cell) + "</code>")
			} else {
				b.WriteString(inlineCode(cell))
			}
			b.WriteString(`</td>`)
		}
		b.WriteString(`</tr>`)
	}
	b.WriteString(`</tbody></table></div>`)
	return template.HTML(b.String())
}

// inlineCode 转义文本，并把成对 ^ 之间的内容包成 <code>。
func inlineCode(s string) string {
	parts := strings.Split(s, "^")
	if len(parts)%2 == 0 { // 标记不成对：按普通文本处理
		return html.EscapeString(s)
	}
	var b strings.Builder
	for i, p := range parts {
		if i%2 == 1 {
			b.WriteString("<code>")
			b.WriteString(html.EscapeString(p))
			b.WriteString("</code>")
		} else {
			b.WriteString(html.EscapeString(p))
		}
	}
	return b.String()
}

// samplePlaceholder 是示例代码文件里代表「本站接口根地址」的占位符，渲染时替换为实际的站点地址。
const samplePlaceholder = "https://pay.example.com/"

// docSample 读取 templates/samples 下的示例代码，替换接口地址占位符并转义后输出。
// 示例以独立文件保存，便于在测试里直接运行它们来核对签名结果。
func docSample(api, name string) (template.HTML, error) {
	b, err := embedded.ReadFile("templates/samples/" + name)
	if err != nil {
		return "", err
	}
	code := string(b)
	if api != "" {
		code = strings.ReplaceAll(code, samplePlaceholder, api)
	}
	return template.HTML(`<pre class="code"><code>` + html.EscapeString(strings.TrimRight(code, "\n")) + `</code></pre>`), nil
}
