package paypage

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/trade"
	"github.com/nodeloc/goepay/internal/store"
)

// statusResp 是状态轮询接口的响应。
type statusResp struct {
	Paid     bool   `json:"paid"`
	Expired  bool   `json:"expired"`
	Redirect string `json:"redirect"` // 已支付时的去向：商户 return_url（带签名参数）或平台结果页
}

// status 返回订单的支付状态，供扫码页等轮询。只读库，不请求上游。
func (h *Handler) status(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	o, err := h.lookupOrder(r)
	if errors.Is(err, store.ErrNotFound) {
		httpx.Fail(w, r, model.NotFound("订单不存在"))
		return
	}
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	resp := statusResp{}
	if isPaid(o) {
		resp.Paid = true
		resp.Redirect = h.afterPaid(r.Context(), o)
	} else {
		resp.Expired = h.isExpired(r.Context(), o)
	}
	httpx.JSON(w, http.StatusOK, resp)
}

// returnLanding 是上游同步跳转的落地页。
//
// 同步跳转参数来自买家浏览器，可以被任意伪造，所以这里绝不凭参数本身判定支付成功：
//   - 通道插件实现了 channel.Returner 时，先验签；验签通过、报文里的商户订单号就是这笔订单的上游订单号
//     （model.Order.UpstreamTradeNo）且上游确认已支付，才调用 trade.MarkPaid（幂等）；
//   - 否则向上游主动查单一次（trade.SyncUpstream，结果来自上游而非浏览器），之后一律以数据库里的订单状态为准；
//   - 仍未到账则展示「支付结果确认中」并轮询，等待上游异步通知。
func (h *Handler) returnLanding(w http.ResponseWriter, r *http.Request) {
	o := h.loadOrder(w, r)
	if o == nil {
		return
	}
	ctx := r.Context()
	if !isPaid(o) && !o.IsClosed() {
		// 部分插件（PayPal）处理跳转参数时要请求上游：按订单限次，反复刷新只查库
		if h.allow(r, "return", o.TradeNo, returnConfirmPerMinute) {
			h.confirmByReturn(r, o)
		}
		if !h.reloadPaid(ctx, &o) {
			h.confirmByQuery(ctx, o)
			h.reloadPaid(ctx, &o)
		}
	}
	if isPaid(o) {
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, h.afterPaid(ctx, o), http.StatusFound)
		return
	}
	if h.isExpired(ctx, o) {
		h.closedNotice(w, r, o)
		return
	}
	h.page(w, r, http.StatusOK, "pending", &view{
		Title:   "支付结果确认中",
		NoIndex: true,
		Boot:    h.pollBoot(r, o),
		D: payView{
			Order:      h.orderView(ctx, o),
			ReturnPath: h.pagePath(trade.PageSubmit, o.TradeNo),
		},
	})
}

// reloadPaid 重新读取订单，返回是否已支付。
func (h *Handler) reloadPaid(ctx context.Context, o **model.Order) bool {
	if fresh, err := store.OrderGet(ctx, h.a.Pool, (*o).TradeNo); err == nil {
		*o = fresh
	}
	return isPaid(*o)
}

// confirmByReturn 用通道插件验证同步跳转参数；任何一步不成立都只是「不入账」，不影响页面继续。
func (h *Handler) confirmByReturn(r *http.Request, o *model.Order) {
	ctx := r.Context()
	mc, ch, err := h.channelOf(ctx, o)
	if err != nil {
		return
	}
	p, ok := channel.Get(mc.Plugin)
	if !ok {
		return
	}
	ret, ok := p.(channel.Returner)
	if !ok {
		return
	}
	// 插件只认识订单在上游的商户订单号（设置了「上游订单号前缀」时带前缀）
	upNo := o.UpstreamTradeNo()
	req := &channel.NotifyRequest{Channel: ch, Method: r.Method, Header: r.Header, Query: r.URL.Query(), TradeNo: upNo, APITradeNo: o.APITradeNo}
	if r.Method == http.MethodPost {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return
		}
		req.Body = body
		if strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
			req.Form, _ = url.ParseQuery(string(body))
		}
	}
	if len(req.Query) == 0 && len(req.Body) == 0 {
		return // 没有任何参数，谈不上验签
	}
	res, err := ret.Return(ctx, req)
	if err != nil {
		// 验签失败很常见（买家手动刷新、参数被截断、有人试探），只记一条不含参数的日志
		h.log.Info("paypage: 同步跳转验签未通过", "trade_no", o.TradeNo, "plugin", mc.Plugin)
		return
	}
	if res == nil || res.Paid == nil {
		return
	}
	if res.TradeNo != upNo {
		h.log.Warn("paypage: 同步跳转中的订单号与地址不一致，忽略", "trade_no", o.TradeNo, "plugin", mc.Plugin)
		return
	}
	if _, err := h.trade.MarkPaid(ctx, o.TradeNo, *res.Paid); err != nil && !errors.Is(err, model.ErrNotImplemented) {
		h.log.Warn("paypage: 同步跳转验签通过但入账失败", "trade_no", o.TradeNo, "err", err)
	}
}

// confirmByQuery 向上游主动查单一次。同一订单 10 秒内只查一次，避免买家反复刷新落地页时打爆上游。
func (h *Handler) confirmByQuery(ctx context.Context, o *model.Order) {
	if o.ChannelID <= 0 {
		return
	}
	if ok, err := h.a.Cache.SetNX(ctx, "paypage:sync:"+o.TradeNo, "1", 10*time.Second); err != nil || !ok {
		return
	}
	qctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	if _, err := h.trade.SyncUpstream(qctx, o.TradeNo); err != nil {
		if _, isBiz := model.AsBizError(err); !isBiz && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
			h.log.Info("paypage: 落地页主动查单失败", "trade_no", o.TradeNo, "err", err)
		}
	}
}

// resultView 是结果页的数据。
type resultView struct {
	Order   orderView
	State   string // paid / unpaid / closed
	Actions []link
}

// result 是支付结果页：成功 / 未支付 / 已关闭。
func (h *Handler) result(w http.ResponseWriter, r *http.Request) {
	o := h.loadOrder(w, r)
	if o == nil {
		return
	}
	ctx := r.Context()
	d := resultView{Order: h.orderView(ctx, o)}
	title := "支付结果"
	switch {
	case isPaid(o):
		d.State, title = "paid", "支付成功"
		if u := h.merchantReturn(ctx, o); u != "" {
			d.Actions = append(d.Actions, link{Text: "返回商户", Href: u, Primary: true})
		}
	case h.isExpired(ctx, o):
		d.State, title = "closed", "订单已关闭"
	default:
		d.State, title = "unpaid", "订单未支付"
		d.Actions = append(d.Actions,
			link{Text: "继续支付", Href: h.pagePath(trade.PageSubmit, o.TradeNo), Primary: true},
			link{Text: "刷新结果", Href: h.pagePath(trade.PageReturn, o.TradeNo)})
	}
	h.page(w, r, http.StatusOK, "result", &view{Title: title, NoIndex: true, D: d})
}
