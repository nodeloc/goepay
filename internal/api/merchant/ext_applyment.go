package merchant

import (
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/nodeloc/goepay/internal/api/applyhttp"
	ap "github.com/nodeloc/goepay/internal/applyment"
	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/applyment"
	"github.com/nodeloc/goepay/internal/store"
)

// 商户进件（第三批）：商户在平台开放的进件渠道下填写资料、上传材料、提交上游、查询进度与签约，
// 完成后平台自动创建子通道。一切读写都按当前商户隔离，越权与不存在一样返回 404。
// 表单数据与材料属于敏感个人信息：回显一律脱敏，审计只记录动作与 ID。

// mountApplyments 注册进件路由（r 是已登录的路由组）。
func (h *handler) mountApplyments(r chi.Router) {
	r.Get("/applyments", h.myApplyList)
	r.Get("/applyments/channels", h.myApplyChannels)
	r.Get("/applyments/form", h.myApplyForm)
	r.Get("/applyments/banks", h.myApplyBanks)
	r.Get("/applyments/branches", h.myApplyBranches)
	r.Get("/applyments/regions", h.myApplyRegions)
	r.Get("/applyments/{id}", h.myApplyDetail)
	r.With(h.limit("applyment-file", 300, time.Minute)).Get("/applyments/files/{id}", h.myApplyFile)
	r.Get("/mch-risks", h.myMchRiskList)
	r.With(h.limit("applyment-upload", 60, time.Minute)).Post("/applyments/upload", h.myApplyUpload)
	r.Group(func(r chi.Router) {
		r.Use(h.limit("applyment", 60, time.Minute))
		r.Post("/applyments", h.myApplyCreate)
		r.Put("/applyments/{id}", h.myApplyUpdate)
		r.Post("/applyments/{id}/submit", h.myApplySubmit)
		r.Post("/applyments/{id}/query", h.myApplyQuery)
		r.Post("/applyments/{id}/op", h.myApplyOp)
		r.Post("/applyments/{id}/pay-status", h.myApplyPayStatus)
		r.Delete("/applyments/{id}", h.myApplyDelete)
	})
}

func applyAudit(r *http.Request, h *handler, action string, id int64, detail map[string]any) {
	h.a.Auth.Audit(r, "merchant.applyment."+action, strconv.FormatInt(id, 10), detail)
}

// applyChannelDTO 是商户可见的进件渠道。
type applyChannelDTO struct {
	ID          int64            `json:"id"`
	Name        string           `json:"name"`
	Description string           `json:"description"`
	Price       string           `json:"price"`
	Plugin      string           `json:"plugin"`
	PluginTitle string           `json:"plugin_title"`
	MchTypes    []channel.Option `json:"mch_types"`
}

// GET /applyments/channels
func (h *handler) myApplyChannels(w http.ResponseWriter, r *http.Request) {
	list, err := h.a.Applyment.VisibleChannels(r.Context(), current(r))
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	items := make([]applyChannelDTO, 0, len(list))
	for _, c := range list {
		p, ok := ap.Get(c.Plugin)
		if !ok {
			continue
		}
		info := p.Info()
		items = append(items, applyChannelDTO{ID: c.ID, Name: c.Name, Description: c.Description, Price: c.Price.String(),
			Plugin: c.Plugin, PluginTitle: info.Title, MchTypes: info.MchTypes})
	}
	httpx.OK(w, map[string]any{"items": items})
}

// GET /applyments?status=&apply_channel_id=&keyword=&page=&page_size=
func (h *handler) myApplyList(w http.ResponseWriter, r *http.Request) {
	f := store.ApplyMerchantFilter{
		MerchantID:     current(r).ID,
		ApplyChannelID: httpx.QueryInt64(r, "apply_channel_id", 0),
		Status:         httpx.QueryInt16Ptr(r, "status"),
		Keyword:        httpx.QueryString(r, "keyword"),
	}
	p := httpx.ParsePage(r)
	rows, total, counts, err := h.a.Applyment.List(r.Context(), f, p)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	items, err := h.a.Applyment.Items(r.Context(), rows, true)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	pagedWith(w, items, total, p, map[string]any{"status_counts": counts})
}

func (h *handler) myApplyOut(w http.ResponseWriter, r *http.Request, a *model.ApplyMerchant) {
	v, err := h.a.Applyment.View(r.Context(), a, true)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, v)
}

// GET /applyments/{id}
func (h *handler) myApplyDetail(w http.ResponseWriter, r *http.Request) {
	a, err := h.a.Applyment.Get(r.Context(), pathID(r, "id"), current(r).ID)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.myApplyOut(w, r, a)
}

// myApplyChannel 取商户可用的进件渠道（apply_channel_id 参数）。
func (h *handler) myApplyChannel(r *http.Request) (*model.ApplyChannel, error) {
	id := httpx.QueryInt64(r, "apply_channel_id", 0)
	if id <= 0 {
		return nil, model.BadRequest("请选择进件渠道")
	}
	return h.a.Applyment.ChannelFor(r.Context(), id, current(r))
}

// GET /applyments/form?apply_channel_id=&mch_type=&id=
func (h *handler) myApplyForm(w http.ResponseWriter, r *http.Request) {
	m := current(r)
	var (
		existing *model.ApplyMerchant
		ac       *model.ApplyChannel
		err      error
	)
	if id := httpx.QueryInt64(r, "id", 0); id > 0 {
		if existing, err = h.a.Applyment.Get(r.Context(), id, m.ID); err != nil {
			httpx.Fail(w, r, err)
			return
		}
		ac, err = h.a.Applyment.ChannelFor(r.Context(), existing.ApplyChannelID, m)
	} else {
		ac, err = h.myApplyChannel(r)
	}
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	v, err := h.a.Applyment.Form(r.Context(), ac, httpx.QueryString(r, "mch_type"), existing)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, v)
}

// GET /applyments/banks?apply_channel_id=&account_type=&keyword=&page=
func (h *handler) myApplyBanks(w http.ResponseWriter, r *http.Request) {
	ac, err := h.myApplyChannel(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	items, more, err := h.a.Applyment.Banks(r.Context(), ac, httpx.QueryString(r, "account_type"),
		httpx.QueryString(r, "keyword"), httpx.QueryInt(r, "page", 1))
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{"items": items, "more": more})
}

// GET /applyments/branches?apply_channel_id=&bank=&city=&keyword=&page=
func (h *handler) myApplyBranches(w http.ResponseWriter, r *http.Request) {
	ac, err := h.myApplyChannel(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	items, more, err := h.a.Applyment.Branches(r.Context(), ac, httpx.QueryString(r, "bank"), httpx.QueryString(r, "city"),
		httpx.QueryString(r, "keyword"), httpx.QueryInt(r, "page", 1))
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{"items": items, "more": more})
}

// GET /applyments/regions?apply_channel_id=&parent=
func (h *handler) myApplyRegions(w http.ResponseWriter, r *http.Request) {
	ac, err := h.myApplyChannel(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	items, err := h.a.Applyment.Regions(r.Context(), ac, httpx.QueryString(r, "parent"))
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{"items": items})
}

// POST /applyments/upload（multipart：file、apply_channel_id、kind）
func (h *handler) myApplyUpload(w http.ResponseWriter, r *http.Request) {
	m := current(r)
	u, err := applyhttp.ReadUpload(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if _, err := h.a.Applyment.ChannelFor(r.Context(), u.ApplyChannelID, m); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	f, err := h.a.Applyment.Upload(r.Context(), applyment.UploadInput{
		MerchantID: m.ID, ApplyChannelID: u.ApplyChannelID, Kind: u.Kind, Name: u.Name, Data: u.Data,
	})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	applyAudit(r, h, "upload", f.ID, map[string]any{"mime": f.Mime, "size": f.Size})
	httpx.OK(w, map[string]any{"id": strconv.FormatInt(f.ID, 10), "name": f.Name, "mime": f.Mime, "size": f.Size})
}

// GET /applyments/files/{id}
func (h *handler) myApplyFile(w http.ResponseWriter, r *http.Request) {
	id := pathID(r, "id")
	if id == 0 {
		httpx.Fail(w, r, model.NotFound("文件不存在"))
		return
	}
	f, data, err := h.a.Applyment.File(r.Context(), id, current(r).ID)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	applyhttp.ServeFile(w, f, data)
}

type myApplyBody struct {
	ApplyChannelID int64          `json:"apply_channel_id"`
	MchType        string         `json:"mch_type"`
	Info           map[string]any `json:"info"`
	Submit         bool           `json:"submit"`
	Password       string         `json:"password"` // submit 为 true 时必填：当前登录密码
}

// applyReauth 二次验证登录密码：提交进件、签约 / 授权、启停收款都会决定货款进谁的账户，只凭会话不够。
// 不通过时输出响应并返回 false。
func (h *handler) applyReauth(w http.ResponseWriter, r *http.Request, password string) bool {
	if err := h.a.Account.Reauth(r.Context(), current(r).ID, password, httpx.ClientIP(r)); err != nil {
		httpx.Fail(w, r, err)
		return false
	}
	return true
}

func (h *handler) myApplySaved(w http.ResponseWriter, r *http.Request, a *model.ApplyMerchant, err error) {
	if err != nil {
		applyhttp.FailSave(w, r, err, a)
		return
	}
	h.myApplyOut(w, r, a)
}

// POST /applyments
func (h *handler) myApplyCreate(w http.ResponseWriter, r *http.Request) {
	var in myApplyBody
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if in.Submit && !h.applyReauth(w, r, in.Password) {
		return
	}
	a, err := h.a.Applyment.Create(r.Context(), applyment.SaveInput{
		ApplyChannelID: in.ApplyChannelID, MchType: in.MchType, Info: in.Info, Submit: in.Submit,
	}, current(r))
	if a != nil {
		applyAudit(r, h, "create", a.ID, map[string]any{"apply_channel_id": a.ApplyChannelID, "submit": in.Submit, "ok": err == nil})
	}
	h.myApplySaved(w, r, a, err)
}

// PUT /applyments/{id}
func (h *handler) myApplyUpdate(w http.ResponseWriter, r *http.Request) {
	var in myApplyBody
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if in.Submit && !h.applyReauth(w, r, in.Password) {
		return
	}
	m := current(r)
	id := pathID(r, "id")
	a, err := h.a.Applyment.Update(r.Context(), id, m.ID, applyment.SaveInput{MchType: in.MchType, Info: in.Info, Submit: in.Submit}, m)
	if a != nil {
		applyAudit(r, h, "update", id, map[string]any{"submit": in.Submit, "ok": err == nil})
	}
	h.myApplySaved(w, r, a, err)
}

// POST /applyments/{id}/submit {password}
func (h *handler) myApplySubmit(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Password string `json:"password"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if !h.applyReauth(w, r, in.Password) {
		return
	}
	id := pathID(r, "id")
	a, err := h.a.Applyment.Submit(r.Context(), id, current(r).ID)
	if a != nil {
		applyAudit(r, h, "submit", id, map[string]any{"ok": err == nil})
	}
	h.myApplySaved(w, r, a, err)
}

// POST /applyments/{id}/query
func (h *handler) myApplyQuery(w http.ResponseWriter, r *http.Request) {
	a, err := h.a.Applyment.Query(r.Context(), pathID(r, "id"), current(r).ID)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.myApplyOut(w, r, a)
}

// POST /applyments/{id}/op {op, password}。url 是本次操作新生成的签约 / 授权链接（没有时为空）。
func (h *handler) myApplyOp(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Op       string `json:"op"`
		Password string `json:"password"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if !h.applyReauth(w, r, in.Password) {
		return
	}
	id := pathID(r, "id")
	res, err := h.a.Applyment.Operate(r.Context(), id, current(r).ID, in.Op)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	applyAudit(r, h, "op", id, map[string]any{"op": in.Op})
	v, err := h.a.Applyment.View(r.Context(), res.Row, true)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{"msg": res.Msg, "url": res.URL, "applyment": v.Applyment, "form": v.Form, "info": v.Info, "operations": v.Operations})
}

// POST /applyments/{id}/pay-status {enabled, password}
func (h *handler) myApplyPayStatus(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Enabled  bool   `json:"enabled"`
		Password string `json:"password"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if !h.applyReauth(w, r, in.Password) {
		return
	}
	id := pathID(r, "id")
	a, err := h.a.Applyment.SetPayStatus(r.Context(), id, current(r).ID, in.Enabled)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	applyAudit(r, h, "pay_status", id, map[string]any{"enabled": in.Enabled})
	h.myApplyOut(w, r, a)
}

// DELETE /applyments/{id}
func (h *handler) myApplyDelete(w http.ResponseWriter, r *http.Request) {
	id := pathID(r, "id")
	a, err := h.a.Applyment.Delete(r.Context(), id, current(r).ID)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	applyAudit(r, h, "delete", id, map[string]any{"apply_no": a.ApplyNo})
	httpx.OK(w, nil)
}

// myMchRiskDTO 是商户可见的管控记录。
type myMchRiskDTO struct {
	model.MchRisk
	StatusText string `json:"status_text"`
}

// GET /mch-risks?status=&keyword=&page=&page_size=
func (h *handler) myMchRiskList(w http.ResponseWriter, r *http.Request) {
	f := store.MchRiskFilter{
		MerchantID: current(r).ID,
		Status:     httpx.QueryInt16Ptr(r, "status"),
		Keyword:    httpx.QueryString(r, "keyword"),
	}
	p := httpx.ParsePage(r)
	list, total, err := store.MchRiskList(r.Context(), h.a.Pool, f, p)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	items := make([]myMchRiskDTO, 0, len(list))
	for i := range list {
		items = append(items, myMchRiskDTO{MchRisk: list[i], StatusText: model.MchRiskStatusName(list[i].Status)})
	}
	httpx.Paged(w, items, total, p)
}
