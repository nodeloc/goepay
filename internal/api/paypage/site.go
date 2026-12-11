package paypage

import (
	"io/fs"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
)

// KeySiteAgreement 是服务协议正文的配置项（纯文本，空行分段）。
const KeySiteAgreement = "site_agreement"

func init() {
	sysconf.Register(sysconf.Def{
		Key: KeySiteAgreement, Group: sysconf.GroupSite, Title: "服务协议", Type: sysconf.TypeText,
		Note: "显示在 /agreement 页面；纯文本，空行分段，以「# 」开头的行显示为小标题。留空时页面提示尚未发布",
	})
}

// ---------------------------------------------------------------- 首页

type homeView struct {
	RegOpen bool
}

func (h *Handler) home(w http.ResponseWriter, r *http.Request) {
	h.page(w, r, http.StatusOK, "home", &view{
		Title:     "聚合支付系统",
		cacheable: true,
		D:         homeView{RegOpen: h.a.Conf.GetBool(r.Context(), sysconf.KeyRegOpen)},
	})
}

// ---------------------------------------------------------------- 服务协议

type agreementBlock struct {
	Heading bool
	Text    string
}

type agreementView struct {
	Blocks []agreementBlock
}

func (h *Handler) agreement(w http.ResponseWriter, r *http.Request) {
	raw := strings.ReplaceAll(h.a.Conf.GetString(r.Context(), KeySiteAgreement), "\r\n", "\n")
	var d agreementView
	for _, para := range strings.Split(raw, "\n") {
		para = strings.TrimSpace(para)
		switch {
		case para == "":
		case strings.HasPrefix(para, "# "):
			d.Blocks = append(d.Blocks, agreementBlock{Heading: true, Text: strings.TrimSpace(para[2:])})
		default:
			d.Blocks = append(d.Blocks, agreementBlock{Text: para})
		}
	}
	h.page(w, r, http.StatusOK, "agreement", &view{Title: "服务协议", cacheable: true, D: d})
}

// ---------------------------------------------------------------- 开发文档

// docPage 是文档目录里的一项。
type docPage struct {
	Slug  string
	Title string
	Group string
}

// docPages 决定文档目录的顺序；Slug 对应 templates/doc 下的文件名。
var docPages = []docPage{
	{"index", "接入概览", "开始"},
	{"sign", "签名规则", "开始"},
	{"submit", "页面跳转支付", "收款"},
	{"create", "统一下单", "收款"},
	{"notify", "支付结果通知", "收款"},
	{"query", "订单查询", "收款"},
	{"refund", "订单退款", "收款"},
	{"refundquery", "退款查询", "收款"},
	{"close", "关闭订单", "收款"},
	{"merchant", "商户信息与订单列表", "商户"},
	{"transfer", "代付转账", "代付"},
	{"enums", "支付方式、设备与返回类型", "参考"},
	{"errors", "错误码", "参考"},
	{"examples", "签名示例代码", "参考"},
	{"v1", "V1 兼容接口（MD5）", "参考"},
}

type docNavItem struct {
	docPage
	Href   string
	Active bool
}

type docNavGroup struct {
	Name  string
	Items []docNavItem
}

type docView struct {
	Nav      []docNavGroup
	Current  docPage
	Prev     *docNavItem
	Next     *docNavItem
	API      string          // 站点根地址（以 / 结尾），示例里的接口地址用它拼
	PayTypes []model.PayType // 本站已启用的支付方式（enums 页）
}

func docHref(slug string) string {
	if slug == "index" {
		return "/doc"
	}
	return "/doc/" + slug
}

func (h *Handler) doc(w http.ResponseWriter, r *http.Request) {
	slug := chi.URLParam(r, "page")
	if slug == "" {
		slug = "index"
	}
	idx := -1
	for i, p := range docPages {
		if p.Slug == slug {
			idx = i
		}
	}
	t := h.tpl.docs[slug]
	if idx < 0 || t == nil {
		h.message(w, r, http.StatusNotFound, "error", "文档不存在", "没有找到这篇文档。", link{Text: "返回文档首页", Href: "/doc", Primary: true})
		return
	}
	d := docView{Current: docPages[idx], API: h.a.SiteURL(r.Context())}
	for i, p := range docPages {
		item := docNavItem{docPage: p, Href: docHref(p.Slug), Active: i == idx}
		if n := len(d.Nav); n == 0 || d.Nav[n-1].Name != p.Group {
			d.Nav = append(d.Nav, docNavGroup{Name: p.Group})
		}
		g := &d.Nav[len(d.Nav)-1]
		g.Items = append(g.Items, item)
		switch i {
		case idx - 1:
			prev := item
			d.Prev = &prev
		case idx + 1:
			next := item
			d.Next = &next
		}
	}
	if slug == "enums" {
		// 列表取不到不影响文档其余内容
		d.PayTypes, _ = store.PayTypeList(r.Context(), h.a.Pool, true)
	}
	v := &view{Title: d.Current.Title + " - 开发文档", Page: "doc", cacheable: true, D: d}
	h.render(w, r, http.StatusOK, t, v)
}

// ---------------------------------------------------------------- 静态资源与 404

var staticFS = func() http.Handler {
	sub, err := fs.Sub(embedded, "static")
	if err != nil {
		panic(err)
	}
	return http.StripPrefix("/static/pay/", http.FileServer(http.FS(sub)))
}()

// static 提供内嵌的静态资源。页面里的引用都带 ?v=内容哈希，命中时可以永久缓存；不带版本号的访问只缓存一小时。
func (h *Handler) static(w http.ResponseWriter, r *http.Request) {
	name := chi.URLParam(r, "*")
	if name == "" || strings.HasSuffix(name, "/") {
		h.notFound(w, r) // 不提供目录列表
		return
	}
	if r.URL.Query().Get("v") == assetVersion() {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "public, max-age=3600")
	}
	staticFS.ServeHTTP(w, r)
}

// notFound 是全站的 404：浏览器打开页面时给出 HTML 提示页，接口调用保持 JSON 失败信封。
func (h *Handler) notFound(w http.ResponseWriter, r *http.Request) {
	if wantsHTML(r) {
		h.message(w, r, http.StatusNotFound, "error", "页面不存在", "您访问的页面不存在或已被移除。", link{Text: "返回首页", Href: "/", Primary: true})
		return
	}
	httpx.Fail(w, r, model.NotFound("页面或接口不存在"))
}

// wantsHTML 判断请求是否来自浏览器的页面导航（而不是接口调用）。
func wantsHTML(r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	p := r.URL.Path
	if strings.HasSuffix(p, ".php") || strings.HasPrefix(p, "/api/") ||
		strings.HasPrefix(p, "/admin/api/") || strings.HasPrefix(p, "/merchant/api/") {
		return false
	}
	return strings.Contains(r.Header.Get("Accept"), "text/html")
}
