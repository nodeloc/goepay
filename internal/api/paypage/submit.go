package paypage

import (
	"errors"
	"html"
	"html/template"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/trade"
	"github.com/nodeloc/goepay/internal/store"
)

// submit 是买家入口：未选支付方式时展示收银台，否则向上游发起支付并按结果渲染对应页面。
func (h *Handler) submit(w http.ResponseWriter, r *http.Request) {
	o := h.loadOrder(w, r)
	if o == nil {
		return
	}
	ctx := r.Context()
	if isPaid(o) {
		http.Redirect(w, r, h.pagePath(trade.PageResult, o.TradeNo), http.StatusFound)
		return
	}
	if h.isExpired(ctx, o) {
		h.closedNotice(w, r, o)
		return
	}

	dev := DetectDevice(r.UserAgent())
	typ := ""
	if o.PayTypeID == 0 {
		typ = r.URL.Query().Get("type")
		if typ == "" {
			h.cashier(w, r, o, dev)
			return
		}
		if !payTypeRe.MatchString(typ) {
			h.message(w, r, http.StatusBadRequest, "error", "支付方式不正确", "请返回上一页重新选择支付方式。",
				link{Text: "重新选择", Href: h.pagePath(trade.PageSubmit, o.TradeNo), Primary: true})
			return
		}
	}

	// 每次进入都会请求上游，按 IP 限速防止被刷
	if !h.allow(r, "submit", httpx.ClientKey(r), submitLimitPerMinute) {
		h.message(w, r, http.StatusTooManyRequests, "warn", "操作过于频繁", "请稍等片刻再刷新页面。")
		return
	}

	in := trade.PayInput{TradeNo: o.TradeNo, PayType: typ, Method: channel.MethodWeb, Device: dev}
	if dev == channel.DeviceWechat {
		if id, ok := h.cachedOpenID(ctx, o.TradeNo); ok {
			in.SubOpenID, in.SubAppID = id.OpenID, id.AppID
		}
	}
	po, res, err := h.trade.Pay(ctx, in)
	if err != nil {
		h.payError(w, r, o, in, err)
		return
	}
	if po == nil {
		// 重新读取：收银台刚选完支付方式时，原来的 o 还没有支付方式与实付金额
		if po, err = store.OrderGet(ctx, h.a.Pool, o.TradeNo); err != nil {
			h.internal(w, r, "读取订单失败", err)
			return
		}
	}
	h.payResult(w, r, po, res, dev)
}

// closedNotice 提示订单已关闭 / 已超时。
func (h *Handler) closedNotice(w http.ResponseWriter, r *http.Request, o *model.Order) {
	heading, msg := "订单已超时", "该订单超过了支付有效期，请返回商户页面重新下单。"
	if o.IsClosed() {
		heading, msg = "订单已关闭", "该订单已被关闭，无法继续支付。如需购买请返回商户页面重新下单。"
	}
	h.message(w, r, http.StatusGone, "warn", heading, msg)
}

// payError 处理 trade.Pay 的失败：需要 openid 时转公众号授权，其余展示友好的提示页。
func (h *Handler) payError(w http.ResponseWriter, r *http.Request, o *model.Order, in trade.PayInput, err error) {
	switch {
	case errors.Is(err, channel.ErrNeedOpenID):
		if in.Device != channel.DeviceWechat {
			h.message(w, r, http.StatusUnprocessableEntity, "info", "请在微信内打开",
				"该支付方式需要在微信内完成，请用微信扫码或在微信中打开本页面。")
			return
		}
		if in.SubOpenID != "" {
			// 已经带着 openid 仍被要求授权：不再重复跳转，避免循环
			h.log.Warn("paypage: 通道在已提供 openid 时仍要求授权", "trade_no", o.TradeNo)
			h.message(w, r, http.StatusUnprocessableEntity, "error", "无法发起支付", "微信授权未生效，请关闭页面后重新扫码。")
			return
		}
		h.oauthStart(w, r, o.TradeNo)
	case errors.Is(err, channel.ErrNotSupported):
		h.message(w, r, http.StatusUnprocessableEntity, "info", "当前环境不支持该支付方式",
			"请更换浏览器或设备后重试；如果问题仍然存在，请联系商户。")
	case errors.Is(err, model.ErrOrderPaid):
		http.Redirect(w, r, h.pagePath(trade.PageResult, o.TradeNo), http.StatusFound)
	case errors.Is(err, model.ErrOrderClosed), errors.Is(err, model.ErrOrderExpired):
		// 在读出订单与发起支付之间被关闭 / 超时
		if fresh, ferr := store.OrderGet(r.Context(), h.a.Pool, o.TradeNo); ferr == nil {
			o = fresh
		}
		h.closedNotice(w, r, o)
	default:
		var acts []link
		if o.PayTypeID == 0 {
			// 来自收银台：所选支付方式不可用时可以回去换一种
			acts = append(acts, link{Text: "选择其他支付方式", Href: h.pagePath(trade.PageSubmit, o.TradeNo), Primary: true})
		}
		h.bizFail(w, r, "发起支付失败", err, acts...)
	}
}

// payResult 按上游返回的调起方式渲染页面。
func (h *Handler) payResult(w http.ResponseWriter, r *http.Request, o *model.Order, res *channel.PayResult, dev channel.Device) {
	if res == nil {
		h.internal(w, r, "发起支付失败", errors.New("trade.Pay 返回了空结果"))
		return
	}
	switch res.Type {
	case channel.ResultJump:
		switch {
		case isHTTPURL(res.URL):
			http.Redirect(w, r, res.URL, http.StatusFound)
		case isAppURL(res.URL):
			h.schemePage(w, r, o, res.URL) // 浏览器对 302 到自定义协议的处理不一致，交给页面拉起
		default:
			h.badUpstream(w, r, o, "跳转地址")
		}
	case channel.ResultHTML:
		h.formPage(w, r, o, res.HTML)
	case channel.ResultQRCode:
		h.qrPage(w, r, o, res.QRCode, dev)
	case channel.ResultJSAPI:
		h.jsapiPage(w, r, o, res.Data)
	case channel.ResultURLScheme:
		if !isAppURL(res.URL) && !isHTTPURL(res.URL) {
			h.badUpstream(w, r, o, "拉起地址")
			return
		}
		h.schemePage(w, r, o, res.URL)
	case channel.ResultApp:
		h.message(w, r, http.StatusOK, "info", "请在 APP 内完成支付",
			"该订单需要在商户的手机 APP 内调起支付，网页端无法完成。支付后可点击下方按钮查看结果。",
			link{Text: "查看支付结果", Href: h.pagePath(trade.PageReturn, o.TradeNo), Primary: true})
	case channel.ResultScan:
		// 付款码支付在 trade.Pay 内已完成入账
		http.Redirect(w, r, h.pagePath(trade.PageResult, o.TradeNo), http.StatusFound)
	default:
		h.badUpstream(w, r, o, "支付参数")
	}
}

// badUpstream 记录通道返回的无法识别的结果（细节只进日志）。
func (h *Handler) badUpstream(w http.ResponseWriter, r *http.Request, o *model.Order, what string) {
	h.log.Error("paypage: 通道返回了无法处理的"+what, "trade_no", o.TradeNo, "channel_id", o.ChannelID,
		"request_id", httpx.GetRequestID(r.Context()))
	h.message(w, r, http.StatusBadGateway, "error", "无法发起支付", "支付通道返回的数据异常，请稍后重试或联系商户。")
}

// ---------------------------------------------------------------- 收银台

type cashierType struct {
	Name     string
	ShowName string
	Href     string
}

type cashierView struct {
	Order orderView
	Types []cashierType
}

func (h *Handler) cashier(w http.ResponseWriter, r *http.Request, o *model.Order, dev channel.Device) {
	types, err := h.trade.PayTypesFor(r.Context(), o.MerchantID, int64(o.Amount), string(dev))
	if err != nil {
		h.bizFail(w, r, "读取可用支付方式失败", err)
		return
	}
	if len(types) == 0 {
		h.message(w, r, http.StatusOK, "warn", "暂无可用的支付方式", "商户暂未开通适用于当前设备与金额的支付方式，请联系商户。")
		return
	}
	base := h.pagePath(trade.PageSubmit, o.TradeNo)
	d := cashierView{Order: h.orderView(r.Context(), o)}
	for _, t := range types {
		d.Types = append(d.Types, cashierType{Name: t.Name, ShowName: t.ShowName, Href: base + "?type=" + url.QueryEscape(t.Name)})
	}
	h.page(w, r, http.StatusOK, "cashier", &view{Title: "选择支付方式", NoIndex: true, D: d})
}

// ---------------------------------------------------------------- 扫码页

type payView struct {
	Order      orderView
	QR         template.HTML // 内联 SVG 二维码
	Hint       string
	Mobile     bool
	ExpireAt   string
	ReturnPath string        // 「我已完成支付」
	SubmitPath string        // 重新发起支付（刷新二维码）
	Form       template.HTML // 上游表单（html 类型）
	OpenURL    template.URL  // App 拉起地址（urlscheme 类型）
	Kind       string        // JSAPI 环境：wechat / alipay / mock
}

// pollBoot 是带状态轮询的页面共用的前端数据。
func (h *Handler) pollBoot(r *http.Request, o *model.Order) map[string]any {
	left := int(h.expireAt(r.Context(), o).Sub(h.a.Now()).Seconds())
	if left < 0 {
		left = 0
	}
	return map[string]any{
		"statusUrl": h.pagePath(trade.PageStatus, o.TradeNo),
		"returnUrl": h.pagePath(trade.PageReturn, o.TradeNo),
		"expireIn":  left,
	}
}

func scanHint(payType, showName string) string {
	switch payType {
	case "alipay":
		return "请使用支付宝「扫一扫」完成支付"
	case "wxpay":
		return "请使用微信「扫一扫」完成支付"
	case "qqpay":
		return "请使用手机 QQ「扫一扫」完成支付"
	case "bank":
		return "请使用云闪付或银行 App「扫一扫」完成支付"
	}
	if showName != "" {
		return "请使用" + showName + "扫码完成支付"
	}
	return "请扫描二维码完成支付"
}

func (h *Handler) qrPage(w http.ResponseWriter, r *http.Request, o *model.Order, content string, dev channel.Device) {
	if content == "" || len(content) > 2000 {
		h.badUpstream(w, r, o, "二维码内容")
		return
	}
	svg, err := qrSVG(content)
	if err != nil {
		h.internal(w, r, "生成二维码失败", err)
		return
	}
	ov := h.orderView(r.Context(), o)
	h.page(w, r, http.StatusOK, "qrcode", &view{
		Title:   "扫码支付",
		NoIndex: true,
		Boot:    h.pollBoot(r, o),
		D: payView{
			Order:      ov,
			QR:         svg,
			Hint:       scanHint(ov.PayType, ov.PayTypeName),
			Mobile:     dev != channel.DevicePC,
			ExpireAt:   fmtTime(h.expireAt(r.Context(), o)),
			ReturnPath: h.pagePath(trade.PageReturn, o.TradeNo),
			SubmitPath: h.pagePath(trade.PageSubmit, o.TradeNo),
		},
	})
}

// ---------------------------------------------------------------- 上游表单页

var (
	scriptRe     = regexp.MustCompile(`(?is)<script\b.*?(</script\s*>|$)`)
	formActionRe = regexp.MustCompile(`(?is)<form\b[^>]*?\baction\s*=\s*(?:"([^"]*)"|'([^']*)')`)
)

// formTarget 从上游表单里取出提交地址的协议，返回 CSP form-action 需要追加的来源表达式。
//
// 这里按协议放开（https: / http:）而不是只放开表单的主机：Chromium 会对表单提交后的重定向继续检查
// form-action，而上游网关在收到表单后通常还要跳到别的域名（收银台、风控页），只放开一个主机会被拦在半路。
// 脚本、样式等其它指令保持不变。
func formTarget(formHTML string) string {
	m := formActionRe.FindStringSubmatch(formHTML)
	if m == nil {
		return ""
	}
	action := html.UnescapeString(m[1] + m[2])
	u, err := url.Parse(strings.TrimSpace(action))
	if err != nil {
		return ""
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return "https:"
	case "http":
		return "http: https:"
	}
	return "" // 相对地址：提交到本站，默认策略已允许
}

// formPage 承载上游的自动提交表单。表单片段由通道插件生成（值已转义）；其中自带的内联脚本一律去掉，
// 改由本站脚本负责自动提交，页面上同时保留可见的提交按钮兜底。
func (h *Handler) formPage(w http.ResponseWriter, r *http.Request, o *model.Order, formHTML string) {
	clean := strings.TrimSpace(scriptRe.ReplaceAllString(formHTML, ""))
	if !strings.Contains(strings.ToLower(clean), "<form") {
		h.badUpstream(w, r, o, "表单")
		return
	}
	h.page(w, r, http.StatusOK, "form", &view{
		Title:      "正在前往支付",
		NoIndex:    true,
		formAction: formTarget(clean),
		D:          payView{Order: h.orderView(r.Context(), o), Form: template.HTML(clean)},
	})
}

// ---------------------------------------------------------------- JSAPI 调起页

func (h *Handler) jsapiPage(w http.ResponseWriter, r *http.Request, o *model.Order, data any) {
	ov := h.orderView(r.Context(), o)
	boot := h.pollBoot(r, o)
	kind := ""
	switch {
	case dataField(data, "mock") == "1":
		// 测试通道：没有真实的 JS 桥，引导到模拟支付页
		kind = "mock"
		boot["jsapi"] = map[string]any{"kind": kind, "url": h.pagePath(trade.PageMock, o.TradeNo)}
	case ov.PayType == "wxpay":
		kind = "wechat"
		boot["jsapi"] = map[string]any{"kind": kind, "params": data}
	case ov.PayType == "alipay":
		kind = "alipay"
		tradeNO, _ := data.(string)
		if tradeNO == "" {
			tradeNO = dataField(data, "tradeNO")
		}
		boot["jsapi"] = map[string]any{"kind": kind, "tradeNO": tradeNO}
	default:
		h.message(w, r, http.StatusUnprocessableEntity, "info", "当前环境不支持该支付方式", "请更换浏览器或设备后重试。")
		return
	}
	h.page(w, r, http.StatusOK, "jsapi", &view{
		Title:   "确认支付",
		NoIndex: true,
		Boot:    boot,
		D:       payView{Order: ov, Kind: kind, ReturnPath: h.pagePath(trade.PageReturn, o.TradeNo)},
	})
}

// dataField 从通道返回的调起参数（map[string]string 或 map[string]any）里取一个字符串字段。
func dataField(data any, key string) string {
	switch m := data.(type) {
	case map[string]string:
		return m[key]
	case map[string]any:
		s, _ := m[key].(string)
		return s
	}
	return ""
}

// ---------------------------------------------------------------- App 拉起页

// schemePage 拉起支付 App（weixin://、alipays:// 等，或上游给出的 https 中转地址）。target 已通过协议白名单校验。
func (h *Handler) schemePage(w http.ResponseWriter, r *http.Request, o *model.Order, target string) {
	boot := h.pollBoot(r, o)
	boot["openUrl"] = target
	h.page(w, r, http.StatusOK, "scheme", &view{
		Title:   "打开 App 支付",
		NoIndex: true,
		Boot:    boot,
		D: payView{
			Order:      h.orderView(r.Context(), o),
			OpenURL:    template.URL(target), // 已校验协议，允许 html/template 输出自定义协议
			ReturnPath: h.pagePath(trade.PageReturn, o.TradeNo),
		},
	})
}
