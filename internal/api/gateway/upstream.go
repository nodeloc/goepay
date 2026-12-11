package gateway

import (
	"io"
	"mime"
	"net/http"
	"net/url"

	"github.com/go-chi/chi/v5"

	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/service/trade"
)

// upstreamNotify 处理上游通道的支付异步通知：ANY /pay/notify/{trade_no}（结尾的 / 可有可无）。
//
// 这里只负责把原始请求读出来（请求体最多 1MB）交给 trade.HandleUpstreamNotify，再把插件给出的应答原样写回；
// 验签、入账、风控记录都在 service 层。应答里不会出现内部错误信息。
func (h *handler) upstreamNotify(w http.ResponseWriter, r *http.Request) {
	tradeNo := chi.URLParam(r, "trade_no")
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil || len(body) > maxBody {
		http.Error(w, "fail", http.StatusRequestEntityTooLarge)
		return
	}
	in := trade.UpstreamNotify{
		TradeNo:  tradeNo,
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
	ack := h.a.Trade.HandleUpstreamNotify(r.Context(), in)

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
