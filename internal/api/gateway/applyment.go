package gateway

import (
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/nodeloc/goepay/internal/channel"
)

// applymentNotify 接收进件渠道的上游回调（/applyment/notify/{apply_channel_id}）：
// 微信支付的商户管控通知、支付宝第三方应用授权的回跳等。验签与解析由进件插件完成。
func (h *handler) applymentNotify(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 || h.a.Applyment == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil || len(body) > maxBody {
		http.Error(w, "fail", http.StatusRequestEntityTooLarge)
		return
	}
	req := &channel.NotifyRequest{Method: r.Method, Header: r.Header.Clone(), Query: r.URL.Query(), Body: body}
	if ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); ct == "application/x-www-form-urlencoded" {
		if form, err := url.ParseQuery(string(body)); err == nil {
			req.Form = form
		}
	}
	ack := h.a.Applyment.Notify(r.Context(), id, req)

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
