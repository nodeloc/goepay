package paypage

import (
	"errors"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/mock"
	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/trade"
	"github.com/nodeloc/goepay/internal/store"
)

// mock 通道的模拟收银页。路由只在 mock 插件已注册（GOEPAY_ENABLE_MOCK_CHANNEL=true，生产环境禁止）时存在，
// 并且每个处理函数都会再确认订单确实走的是 mock 通道——真实通道的订单永远不可能在这里被标记为已支付。
//
// 「模拟支付成功」的实现：服务端读取该订单通道的 secret，用 mock.SignNotify 生成带签名的通知参数，
// 交给 trade.HandleUpstreamNotify —— 这正是 gateway 收到真实上游通知后调用的同一个入口
// （找通道 → 插件 Notify 验签 → MarkPaid）。没有选择「向本站的上游通知地址发一次 HTTP 请求」，
// 是因为进程内调用不依赖站点地址配置与网络可达性（反代后、容器内、测试中都能工作），
// 两种做法经过的业务代码完全相同，差别只是少了一层 HTTP。
const mockPlugin = "mock"

// mockOrder 读出订单并确认它使用的是 mock 通道；不满足时输出「页面不存在」。
func (h *Handler) mockOrder(w http.ResponseWriter, r *http.Request) (*model.Order, *channel.Channel) {
	o := h.loadOrder(w, r)
	if o == nil {
		return nil, nil
	}
	mc, ch, err := h.channelOf(r.Context(), o)
	if errors.Is(err, store.ErrNotFound) || (err == nil && mc.Plugin != mockPlugin) {
		h.gone(w, r)
		return nil, nil
	}
	if err != nil {
		h.internal(w, r, "读取通道失败", err)
		return nil, nil
	}
	return o, ch
}

// mockEntry 处理 mock 插件生成的不带令牌的地址（二维码内容、跳转地址）：确认是 mock 通道的订单后补上令牌。
// 这等于把 mock 订单的页面令牌交给了任何知道订单号的人——只对测试通道的订单成立，可以接受。
//
// 地址里的单号是 mock「上游」收到的商户订单号，即订单的上游订单号（设置了「上游订单号前缀」时带前缀），
// 所以按上游订单号反查；之后的页面地址用的是平台订单号。
func (h *Handler) mockEntry(w http.ResponseWriter, r *http.Request) {
	upNo := chi.URLParam(r, "trade_no")
	if !tradeNoRe.MatchString(upNo) {
		h.gone(w, r)
		return
	}
	o, err := store.OrderGetByUpstreamNo(r.Context(), h.a.Pool, upNo)
	if errors.Is(err, store.ErrNotFound) {
		h.gone(w, r)
		return
	}
	if err != nil {
		h.internal(w, r, "读取订单失败", err)
		return
	}
	mc, _, err := h.channelOf(r.Context(), o)
	if err != nil || mc.Plugin != mockPlugin {
		h.gone(w, r)
		return
	}
	http.Redirect(w, r, h.pagePath(trade.PageMock, o.TradeNo), http.StatusFound)
}

// mockPage 展示模拟收银页。
func (h *Handler) mockPage(w http.ResponseWriter, r *http.Request) {
	o, _ := h.mockOrder(w, r)
	if o == nil {
		return
	}
	if isPaid(o) {
		http.Redirect(w, r, h.pagePath(trade.PageResult, o.TradeNo), http.StatusFound)
		return
	}
	if h.isExpired(r.Context(), o) {
		h.closedNotice(w, r, o)
		return
	}
	h.page(w, r, http.StatusOK, "mock", &view{
		Title:   "模拟支付",
		NoIndex: true,
		D:       payView{Order: h.orderView(r.Context(), o), ReturnPath: h.pagePath(trade.PageMock, o.TradeNo)},
	})
}

// mockPay 处理「模拟支付成功」。
func (h *Handler) mockPay(w http.ResponseWriter, r *http.Request) {
	o, ch := h.mockOrder(w, r)
	if o == nil {
		return
	}
	ctx := r.Context()
	if !isPaid(o) {
		if h.isExpired(ctx, o) {
			h.closedNotice(w, r, o)
			return
		}
		secret := ch.Config["secret"]
		if secret == "" {
			h.message(w, r, http.StatusUnprocessableEntity, "error", "无法模拟支付", "测试通道尚未配置通知签名密钥，请在后台的通道设置中填写。")
			return
		}
		// 模拟的上游只认识下单时收到的商户订单号（订单的上游订单号）
		upNo := o.UpstreamTradeNo()
		form := mock.SignNotify(secret, upNo, o.PayAmount, "MOCK"+upNo, "mock_buyer")
		ack := h.trade.HandleUpstreamNotify(ctx, trade.UpstreamNotify{
			TradeNo: o.TradeNo, Method: http.MethodPost, Form: form, Body: []byte(form.Encode()),
			Header:   http.Header{"Content-Type": {"application/x-www-form-urlencoded"}},
			ClientIP: httpx.ClientIP(r),
		})
		fresh, err := store.OrderGet(ctx, h.a.Pool, o.TradeNo)
		if err != nil {
			h.internal(w, r, "读取订单失败", err)
			return
		}
		if !isPaid(fresh) {
			h.log.Warn("paypage: 模拟支付未能入账", "trade_no", o.TradeNo, "ack_status", ack.Status)
			h.message(w, r, http.StatusUnprocessableEntity, "error", "模拟支付未成功", "订单未能入账，请查看服务端日志与风控记录。",
				link{Text: "返回重试", Href: h.pagePath(trade.PageMock, o.TradeNo), Primary: true})
			return
		}
		o = fresh
	}
	h.forward(w, r, "success", "支付成功", "模拟支付已完成，正在返回…", h.afterPaid(ctx, o))
}

// forward 输出一个立即跳转的中间页，用作 POST 之后的去向。
//
// 不直接 302 的原因：本站页面的 CSP 把 form-action 限制为本站，而 Chromium 会对表单提交之后的整条重定向链
// 继续做这项检查；POST 后直接 302 到商户或上游的地址会被浏览器拦截。中间页里的跳转是一次新的导航，不受影响。
func (h *Handler) forward(w http.ResponseWriter, r *http.Request, kind, heading, msg, target string) {
	h.page(w, r, http.StatusOK, "forward", &view{
		Title:   heading,
		NoIndex: true,
		Refresh: "1;url=" + target,
		Boot:    map[string]any{"redirect": target},
		D: notice{Kind: kind, Heading: heading, Msg: msg,
			Actions: []link{{Text: "如未自动跳转，请点击这里", Href: target, Primary: true}}},
	})
}
