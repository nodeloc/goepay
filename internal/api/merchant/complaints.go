package merchant

import (
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/service/complaint"
	"github.com/nodeloc/goepay/internal/store"
)

// complaintList GET /complaints：投诉列表。参数：status、trade_no、created_from、created_to。
func (h *handler) complaintList(w http.ResponseWriter, r *http.Request) {
	f := store.ComplaintFilter{MerchantID: auth.MerchantID(r.Context())}
	var err error
	if f.Status, err = queryInt16(r, "status"); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if f.TradeNo, err = queryNo(r, "trade_no"); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if f.Created, err = queryTimeRange(r, "created_from", "created_to"); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	p := httpx.ParsePage(r)
	items, total, err := store.ComplaintList(r.Context(), h.a.Pool, f, p)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	pending, err := store.ComplaintCountByStatus(r.Context(), h.a.Pool, f.MerchantID, model.ComplaintPending)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	pagedWith(w, toComplaints(items), total, p, map[string]any{"pending": pending})
}

// complaintDetail GET /complaints/{id}：投诉详情与往来回复。非本人投诉返回 404。
func (h *handler) complaintDetail(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	c, err := h.a.Account.ComplaintOf(ctx, auth.MerchantID(ctx), pathID(r, "id"))
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.writeComplaint(w, r, c)
}

type complaintReplyReq struct {
	Content string   `json:"content"`
	Images  []string `json:"images"` // 可选：图片地址（https）
}

// complaintReply POST /complaints/{id}/reply：回复投诉。
func (h *handler) complaintReply(w http.ResponseWriter, r *http.Request) {
	var in complaintReplyReq
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	in.Content = strings.TrimSpace(in.Content)
	var v httpx.Validator
	v.Required("回复内容", in.Content).
		Check(utf8.ValidString(in.Content), "回复内容包含非法字符").
		Check(utf8.RuneCountInString(in.Content) <= complaint.MaxReplyLen, "回复内容过长").
		Check(len(in.Images) <= complaint.MaxReplyImages, "图片数量超出限制")
	for _, img := range in.Images {
		v.Check(httpx.IsHTTPURL(img) && len(img) <= 1024, "图片地址不正确")
	}
	if err := v.Err(); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	ctx := r.Context()
	m := current(r)
	// 归属校验在前：非本人投诉一律 404
	c, err := h.a.Account.ComplaintOf(ctx, m.ID, pathID(r, "id"))
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if err := h.replyComplaint(r, m, c, in.Content, in.Images); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.a.Auth.Audit(r, "merchant.complaint.reply", pathParamID(c.ID), nil)
	h.complaintDetailOf(w, r, c.ID)
}

// complaintFinish POST /complaints/{id}/finish：标记投诉已处理完成。
func (h *handler) complaintFinish(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	m := current(r)
	c, err := h.a.Account.ComplaintOf(ctx, m.ID, pathID(r, "id"))
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if err := h.finishComplaint(r, m, c); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.a.Auth.Audit(r, "merchant.complaint.finish", pathParamID(c.ID), nil)
	h.complaintDetailOf(w, r, c.ID)
}

// complaintDetailOf 重新读取并输出投诉详情（回复 / 完结之后返回最新状态）。
func (h *handler) complaintDetailOf(w http.ResponseWriter, r *http.Request, id int64) {
	ctx := r.Context()
	c, err := h.a.Account.ComplaintOf(ctx, auth.MerchantID(ctx), id)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.writeComplaint(w, r, c)
}

// writeComplaint 输出投诉详情：投诉、回复时间线、当前能否在线处理。
func (h *handler) writeComplaint(w http.ResponseWriter, r *http.Request, c *model.Complaint) {
	replies, err := store.ComplaintRepliesList(r.Context(), h.a.Pool, c.ID)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{
		"complaint": toComplaint(c),
		"replies":   toComplaintReplies(replies),
		"can_reply": h.canHandleComplaint(r, c),
	})
}
