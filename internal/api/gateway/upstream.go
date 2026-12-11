package gateway

import (
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/service/trade"
)

// upstreamNotify 处理上游通道的支付异步通知：ANY /pay/notify/{trade_no}（结尾的 / 可有可无）。
//
// 这里只负责把原始请求读出来（请求体最多 1MB）交给 trade.HandleUpstreamNotify，再把插件给出的应答原样写回；
// 验签、入账、风控记录都在 service 层。应答里不会出现内部错误信息。
func (h *handler) upstreamNotify(w http.ResponseWriter, r *http.Request) {
	in, ok := readUpstreamNotify(w, r)
	if !ok {
		return
	}
	in.TradeNo = chi.URLParam(r, "trade_no")
	writeAck(w, h.a.Trade.HandleUpstreamNotify(r.Context(), in))
}

// channelNotify 处理按通道登记的上游 Webhook：ANY /pay/notify/ch/{channel_id}（结尾的 / 可有可无）。
// Stripe、PayPal 等只能登记一个固定地址的上游使用；订单号从通知报文中取（见 trade.HandleChannelNotify）。
func (h *handler) channelNotify(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "channel_id"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "fail", http.StatusNotFound)
		return
	}
	in, ok := readUpstreamNotify(w, r)
	if !ok {
		return
	}
	writeAck(w, h.a.Trade.HandleChannelNotify(r.Context(), id, in))
}

// readUpstreamNotify 读出上游通知的原始请求（请求体最多 1MB）。
func readUpstreamNotify(w http.ResponseWriter, r *http.Request) (trade.UpstreamNotify, bool) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil || len(body) > maxBody {
		http.Error(w, "fail", http.StatusRequestEntityTooLarge)
		return trade.UpstreamNotify{}, false
	}
	in := trade.UpstreamNotify{
		Method:   r.Method,
		Header:   r.Header.Clone(),
		Query:    r.URL.Query(),
		Body:     body,
		ClientIP: httpx.ClientIP(r),
	}
	if ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); ct == "application/x-www-form-urlencoded" {
		if form, err := url.ParseQuery(string(body)); err == nil {
			in.Form = form
		}
	}
	return in, true
}

// writeAck 把插件给出的应答原样写回上游。
func writeAck(w http.ResponseWriter, ack channel.Ack) {
	hd := w.Header()
	ct := ack.ContentType
	if ct == "" {
		ct = "text/plain; charset=utf-8"
	}
	hd.Set("Content-Type", ct)
	hd.Set("Cache-Control", "no-store")
	status := ack.Status
	if status < 100 || status > 599 {
		status = http.StatusOK
	}
	w.WriteHeader(status)
	_, _ = w.Write(ack.Body)
}
