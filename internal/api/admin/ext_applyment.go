package admin

import (
	"errors"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/nodeloc/goepay/internal/api/applyhttp"
	ap "github.com/nodeloc/goepay/internal/applyment"
	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/applyment"
	"github.com/nodeloc/goepay/internal/store"
)

// 商户进件（第三批）：进件渠道配置、代商户填写与提交、进度查询、手工改状态、商户管控记录。
// 业务规则在 service/applyment。表单数据与材料属于敏感个人信息：输出一律脱敏，材料只能经本接口读取，
// 审计只记录动作与 ID，不记录表单内容、文件名或渠道密钥。

// 进件相关的审计动作名。
const (
	actApplyChCreate   = "applyment.channel_create"
	actApplyChUpdate   = "applyment.channel_update"
	actApplyChStatus   = "applyment.channel_status"
	actApplyChAction   = "applyment.channel_action"
	actApplyChDelete   = "applyment.channel_delete"
	actApplyCreate     = "applyment.create"
	actApplyUpdate     = "applyment.update"
	actApplySubmit     = "applyment.submit"
	actApplyQuery      = "applyment.query"
	actApplyOp         = "applyment.op"
	actApplyPayStatus  = "applyment.pay_status"
	actApplyDelete     = "applyment.delete"
	actApplyRemark     = "applyment.remark"
	actApplyMerchant   = "applyment.merchant"
	actApplyStatus     = "applyment.status"
	actApplyUpload     = "applyment.upload"
	actApplyFileView   = "applyment.file_view"
	actApplyRiskStatus = "applyment.risk_status"
)

// mountApplyments 注册进件相关路由（r 已在 /admin/api 之下）。
func (h *handler) mountApplyments(r chi.Router) {
	perm := h.a.Auth.RequireAdmin
	r.Group(func(r chi.Router) {
		r.Use(perm(model.PermApplymentView))
		r.Get("/applyment-plugins", h.applyPlugins)
		r.Get("/apply-channels", h.applyChannelList)
		r.Get("/apply-channels/{id}", h.applyChannelDetail)
		r.Get("/applyments", h.applyList)
		r.Get("/applyments/form", h.applyForm)
		r.Get("/applyments/banks", h.applyBanks)
		r.Get("/applyments/branches", h.applyBranches)
		r.Get("/applyments/regions", h.applyRegions)
		r.Get("/applyments/{id}", h.applyDetail)
		r.Get("/mch-risks", h.mchRiskList)
		// 查看证件照片等材料：单独限速，防止批量拉取
		r.With(h.limit("applyment-file", 300, time.Minute)).Get("/applyments/files/{id}", h.applyFile)
	})
	r.Group(func(r chi.Router) {
		r.Use(perm(model.PermApplymentOperate), h.limit("applyment", 120, time.Minute))
		// 进件渠道带上游凭据并关联支付通道：配置类写操作与通道一样要二次验证
		r.With(h.reauth).Post("/apply-channels", h.applyChannelCreate)
		r.With(h.reauth).Put("/apply-channels/{id}", h.applyChannelUpdate)
		r.With(h.reauth).Post("/apply-channels/{id}/status", h.applyChannelStatus)
		r.Post("/apply-channels/{id}/action", h.applyChannelAction)
		r.With(h.reauth).Delete("/apply-channels/{id}", h.applyChannelDelete)
		r.With(h.auditGuard).Post("/applyments", h.applyCreate)
		r.With(h.limit("applyment-upload", 60, time.Minute)).Post("/applyments/upload", h.applyUpload)
		r.With(h.auditGuard).Put("/applyments/{id}", h.applyUpdate)
		// 提交、签约 / 授权、启停收款、换商户、改状态都会决定货款进谁的账户：二次验证（新建 / 修改时带 submit 的见 applyReauth）
		r.With(h.reauth).Post("/applyments/{id}/submit", h.applySubmit)
		r.Post("/applyments/{id}/query", h.applyQuery)
		r.With(h.reauth).Post("/applyments/{id}/op", h.applyOp)
		r.With(h.reauth).Post("/applyments/{id}/pay-status", h.applyPayStatus)
		r.Delete("/applyments/{id}", h.applyDelete)
		r.Put("/applyments/{id}/remark", h.applyRemark)
		r.With(h.reauth).Put("/applyments/{id}/merchant", h.applyMerchant)
		r.With(h.reauth).Put("/applyments/{id}/status", h.applyStatus)
		r.Post("/mch-risks/{id}/status", h.mchRiskStatus)
	})
}

// ---------------------------------------------------------------- 进件渠道

// applyChannelItem 是进件渠道在列表里的形状。
type applyChannelItem struct {
	model.ApplyChannel
	PluginTitle string `json:"plugin_title"`
	ChannelName string `json:"channel_name"`
}

func (h *handler) toApplyChannelItem(c *model.ApplyChannel, rf *refs) applyChannelItem {
	it := applyChannelItem{ApplyChannel: *c, ChannelName: rf.channelName(c.ChannelID), PluginTitle: c.Plugin}
	if it.GroupIDs == nil {
		it.GroupIDs = []int64{}
	}
	if p, ok := ap.Get(c.Plugin); ok {
		it.PluginTitle = p.Info().Title
	}
	return it
}

// GET /applyment-plugins
func (h *handler) applyPlugins(w http.ResponseWriter, r *http.Request) {
	httpx.OK(w, map[string]any{"items": h.a.Applyment.Plugins()})
}

// GET /apply-channels
func (h *handler) applyChannelList(w http.ResponseWriter, r *http.Request) {
	list, err := h.a.Applyment.Channels(r.Context())
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	rf, err := h.loadRefs(r.Context(), nil)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	items := make([]applyChannelItem, 0, len(list))
	for i := range list {
		items = append(items, h.toApplyChannelItem(&list[i], rf))
	}
	httpx.OK(w, map[string]any{"items": items})
}

// applyChannelOut 输出进件渠道详情（参数脱敏）。
func (h *handler) applyChannelOut(w http.ResponseWriter, r *http.Request, c *model.ApplyChannel) {
	rf, err := h.loadRefs(r.Context(), nil)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	v := h.a.Applyment.ViewChannel(r.Context(), c)
	it := h.toApplyChannelItem(c, rf)
	httpx.OK(w, map[string]any{
		"apply_channel": it, "inputs": v.Inputs, "config": v.Config, "config_masked": v.ConfigMasked,
		"config_set": v.ConfigSet, "config_error": v.ConfigError, "actions": v.Actions, "notify_url": v.NotifyURL,
		"plugin_ok": v.PluginOK, "mch_types": v.MchTypes,
	})
}

// GET /apply-channels/{id}
func (h *handler) applyChannelDetail(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	c, err := h.a.Applyment.GetChannel(r.Context(), id)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.applyChannelOut(w, r, c)
}

// applyChannelBody 是新增 / 修改进件渠道的请求体；未出现的字段不修改。
type applyChannelBody struct {
	Plugin      string            `json:"plugin"`
	ChannelID   *int64            `json:"channel_id"`
	Name        *string           `json:"name"`
	Description *string           `json:"description"`
	Price       *money.Amount     `json:"price"`
	Sort        *int              `json:"sort"`
	GroupIDs    []int64           `json:"group_ids"`
	Status      *int16            `json:"status"`
	Config      map[string]string `json:"config"`
}

func (b *applyChannelBody) toService() applyment.ChannelInput {
	return applyment.ChannelInput{
		Plugin: b.Plugin, ChannelID: b.ChannelID, Name: trimPtr(b.Name), Description: trimPtr(b.Description),
		Price: b.Price, Sort: b.Sort, GroupIDs: b.GroupIDs, Status: b.Status, Config: b.Config,
	}
}

func applyChannelAudit(c *model.ApplyChannel, secrets []string, configSubmitted bool) map[string]any {
	d := map[string]any{
		"plugin": c.Plugin, "channel_id": c.ChannelID, "name": c.Name, "price": c.Price.String(),
		"sort": c.Sort, "group_ids": c.GroupIDs, "status": c.Status, "config_submitted": configSubmitted,
	}
	if len(secrets) > 0 {
		d["secrets_changed"] = secrets // 只记字段名
	}
	return d
}

// POST /apply-channels
func (h *handler) applyChannelCreate(w http.ResponseWriter, r *http.Request) {
	var in applyChannelBody
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	c, secrets, err := h.a.Applyment.CreateChannel(r.Context(), in.toService())
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actApplyChCreate, idStr(c.ID), applyChannelAudit(c, secrets, in.Config != nil))
	h.applyChannelOut(w, r, c)
}

// PUT /apply-channels/{id}
func (h *handler) applyChannelUpdate(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var in applyChannelBody
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	in.Plugin = ""
	if in.Config != nil {
		// 与支付通道相同的规则：地址、验签公钥类参数有变化时，已保存的密钥必须重新填写（见 channel_trust.go）
		cur, err := h.a.Applyment.GetChannel(r.Context(), id)
		if err != nil {
			httpx.Fail(w, r, err)
			return
		}
		if v := h.a.Applyment.ViewChannel(r.Context(), cur); v.ConfigError == "" {
			old := storedConfig{plain: v.Config, set: v.ConfigSet, masked: v.ConfigMasked}
			if err := checkSecretReentry(v.Inputs, old, in.Config); err != nil {
				httpx.Fail(w, r, err)
				return
			}
		}
	}
	c, secrets, err := h.a.Applyment.UpdateChannel(r.Context(), id, in.toService())
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actApplyChUpdate, idStr(id), applyChannelAudit(c, secrets, in.Config != nil))
	h.applyChannelOut(w, r, c)
}

// POST /apply-channels/{id}/status {enabled}
func (h *handler) applyChannelStatus(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var in struct {
		Enabled bool `json:"enabled"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	c, err := h.a.Applyment.SetChannelStatus(r.Context(), id, in.Enabled)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actApplyChStatus, idStr(id), map[string]any{"enabled": in.Enabled})
	h.applyChannelOut(w, r, c)
}

// POST /apply-channels/{id}/action {action}
func (h *handler) applyChannelAction(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var in struct {
		Action string `json:"action"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	msg, err := h.a.Applyment.RunChannelAction(r.Context(), id, in.Action)
	h.audit(r, actApplyChAction, idStr(id), map[string]any{"action": in.Action, "ok": err == nil})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{"msg": msg})
}

// DELETE /apply-channels/{id}
func (h *handler) applyChannelDelete(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	c, err := h.a.Applyment.DeleteChannel(r.Context(), id)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actApplyChDelete, idStr(id), map[string]any{"plugin": c.Plugin, "name": c.Name})
	httpx.OK(w, nil)
}

// ---------------------------------------------------------------- 进件申请

// canOperateApply 判断当前管理员能否看到签约 / 授权链接：打开链接就能完成签约，只读权限看不到。
func canOperateApply(r *http.Request) bool { return me(r).HasPerms(model.PermApplymentOperate) }

// applyView 组装详情，没有操作权限时去掉链接与操作按钮。
func (h *handler) applyView(r *http.Request, a *model.ApplyMerchant) (*applyment.DetailView, error) {
	v, err := h.a.Applyment.View(r.Context(), a, false)
	if err != nil {
		return nil, err
	}
	if !canOperateApply(r) {
		v.HideLinks()
	}
	return v, nil
}

// applyItems 转换列表项并补上商户名称。
func (h *handler) applyItems(r *http.Request, rows []model.ApplyMerchant) ([]applyment.Item, error) {
	items, err := h.a.Applyment.Items(r.Context(), rows, false)
	if err != nil {
		return nil, err
	}
	ids := make([]int64, 0, len(rows))
	for i := range rows {
		ids = append(ids, rows[i].MerchantID)
	}
	rf, err := h.loadRefs(r.Context(), ids)
	if err != nil {
		return nil, err
	}
	for i := range items {
		items[i].MerchantName = rf.merchantName(items[i].MerchantID)
		if !canOperateApply(r) {
			items[i].HideLinks()
		}
	}
	return items, nil
}

// GET /applyments?merchant_id=&apply_channel_id=&status=&keyword=&page=&page_size=
func (h *handler) applyList(w http.ResponseWriter, r *http.Request) {
	f := store.ApplyMerchantFilter{
		MerchantID:     httpx.QueryInt64(r, "merchant_id", 0),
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
	items, err := h.applyItems(r, rows)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	pagedWith(w, items, total, p, map[string]any{"status_counts": counts})
}

// applyOut 输出详情。
func (h *handler) applyOut(w http.ResponseWriter, r *http.Request, a *model.ApplyMerchant) {
	v, err := h.applyView(r, a)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if items, err := h.applyItems(r, []model.ApplyMerchant{*a}); err == nil && len(items) == 1 {
		v.Applyment.MerchantName = items[0].MerchantName
	}
	httpx.OK(w, v)
}

// GET /applyments/{id}
func (h *handler) applyDetail(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	a, err := h.a.Applyment.Get(r.Context(), id, 0)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.applyOut(w, r, a)
}

// applyChannelParam 取 apply_channel_id 对应的进件渠道（后台不受可见性与启用状态限制）。
func (h *handler) applyChannelParam(r *http.Request) (*model.ApplyChannel, error) {
	id := httpx.QueryInt64(r, "apply_channel_id", 0)
	if id <= 0 {
		return nil, model.BadRequest("请选择进件渠道")
	}
	return h.a.Applyment.GetChannel(r.Context(), id)
}

// GET /applyments/form?apply_channel_id=&mch_type=&id=
func (h *handler) applyForm(w http.ResponseWriter, r *http.Request) {
	var existing *model.ApplyMerchant
	if id := httpx.QueryInt64(r, "id", 0); id > 0 {
		a, err := h.a.Applyment.Get(r.Context(), id, 0)
		if err != nil {
			httpx.Fail(w, r, err)
			return
		}
		existing = a
	}
	var (
		ac  *model.ApplyChannel
		err error
	)
	if existing != nil {
		ac, err = h.a.Applyment.GetChannel(r.Context(), existing.ApplyChannelID)
	} else {
		ac, err = h.applyChannelParam(r)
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
func (h *handler) applyBanks(w http.ResponseWriter, r *http.Request) {
	ac, err := h.applyChannelParam(r)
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
func (h *handler) applyBranches(w http.ResponseWriter, r *http.Request) {
	ac, err := h.applyChannelParam(r)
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
func (h *handler) applyRegions(w http.ResponseWriter, r *http.Request) {
	ac, err := h.applyChannelParam(r)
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

// POST /applyments/upload（multipart：file、apply_channel_id、kind、merchant_id）
func (h *handler) applyUpload(w http.ResponseWriter, r *http.Request) {
	u, err := applyhttp.ReadUpload(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if u.MerchantID <= 0 {
		httpx.Fail(w, r, model.BadRequest("请先选择商户"))
		return
	}
	if _, err := store.MerchantGet(r.Context(), h.a.Pool, u.MerchantID); err != nil {
		httpx.Fail(w, r, notFound(err, "商户不存在"))
		return
	}
	if _, err := h.a.Applyment.GetChannel(r.Context(), u.ApplyChannelID); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	f, err := h.a.Applyment.Upload(r.Context(), applyment.UploadInput{
		MerchantID: u.MerchantID, ApplyChannelID: u.ApplyChannelID, Kind: u.Kind, Name: u.Name, Data: u.Data,
	})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actApplyUpload, idStr(f.ID), map[string]any{"merchant_id": f.MerchantID, "mime": f.Mime, "size": f.Size})
	httpx.OK(w, map[string]any{"id": idStr(f.ID), "name": f.Name, "mime": f.Mime, "size": f.Size})
}

// GET /applyments/files/{id}
func (h *handler) applyFile(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	f, data, err := h.a.Applyment.File(r.Context(), id, 0)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actApplyFileView, idStr(f.ID), map[string]any{"merchant_id": f.MerchantID})
	applyhttp.ServeFile(w, f, data)
}

// applyBody 是新建 / 修改申请的请求体。
type applyBody struct {
	ApplyChannelID int64          `json:"apply_channel_id"`
	MerchantID     int64          `json:"merchant_id"`
	MchType        string         `json:"mch_type"`
	Info           map[string]any `json:"info"`
	Submit         bool           `json:"submit"`

	// 保存后立即提交时的二次验证（字段名与 h.reauth 相同）；只存草稿不需要
	AdminPassword string `json:"admin_password"`
	AdminTOTP     string `json:"admin_totp"`
}

// applyReauth 对「保存并提交」做与 /submit 相同的二次验证，在保存之前调用；不通过时输出响应并返回 false。
func (h *handler) applyReauth(w http.ResponseWriter, r *http.Request, in *applyBody) bool {
	if !in.Submit {
		return true
	}
	if data, err := h.checkReauth(r, false, in.AdminPassword, in.AdminTOTP); err != nil {
		httpx.FailData(w, r, err, data)
		return false
	}
	return true
}

// applySaved 输出保存 / 提交的结果：失败但申请已保存时，失败信封带上 {id, field}。
func (h *handler) applySaved(w http.ResponseWriter, r *http.Request, a *model.ApplyMerchant, err error) {
	if err != nil {
		applyhttp.FailSave(w, r, err, a)
		return
	}
	h.applyOut(w, r, a)
}

// POST /applyments：代商户填写
func (h *handler) applyCreate(w http.ResponseWriter, r *http.Request) {
	var in applyBody
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if in.MerchantID <= 0 {
		httpx.Fail(w, r, model.BadRequest("请先选择商户"))
		return
	}
	if !h.applyReauth(w, r, &in) {
		return
	}
	a, err := h.a.Applyment.Create(r.Context(), applyment.SaveInput{
		ApplyChannelID: in.ApplyChannelID, MerchantID: in.MerchantID, MchType: in.MchType, Info: in.Info, Submit: in.Submit,
	}, nil)
	if a != nil {
		h.audit(r, actApplyCreate, idStr(a.ID), map[string]any{
			"merchant_id": a.MerchantID, "apply_channel_id": a.ApplyChannelID, "submit": in.Submit, "ok": err == nil,
		})
	}
	h.applySaved(w, r, a, err)
}

// PUT /applyments/{id}
func (h *handler) applyUpdate(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var in applyBody
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if !h.applyReauth(w, r, &in) {
		return
	}
	a, err := h.a.Applyment.Update(r.Context(), id, 0, applyment.SaveInput{MchType: in.MchType, Info: in.Info, Submit: in.Submit}, nil)
	if a != nil {
		h.audit(r, actApplyUpdate, idStr(id), map[string]any{"submit": in.Submit, "ok": err == nil})
	}
	h.applySaved(w, r, a, err)
}

// POST /applyments/{id}/submit
func (h *handler) applySubmit(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	a, err := h.a.Applyment.Submit(r.Context(), id, 0)
	h.audit(r, actApplySubmit, idStr(id), map[string]any{"ok": err == nil})
	h.applySaved(w, r, a, err)
}

// POST /applyments/{id}/query
func (h *handler) applyQuery(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	a, err := h.a.Applyment.Query(r.Context(), id, 0)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actApplyQuery, idStr(id), map[string]any{"status": a.Status})
	h.applyOut(w, r, a)
}

// POST /applyments/{id}/op {op}
func (h *handler) applyOp(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var in struct {
		Op string `json:"op"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	res, err := h.a.Applyment.Operate(r.Context(), id, 0, in.Op)
	h.audit(r, actApplyOp, idStr(id), map[string]any{"op": in.Op, "ok": err == nil})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	v, err := h.applyView(r, res.Row)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{"msg": res.Msg, "url": res.URL, "applyment": v.Applyment, "form": v.Form, "info": v.Info, "operations": v.Operations})
}

// POST /applyments/{id}/pay-status {enabled}
func (h *handler) applyPayStatus(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var in struct {
		Enabled bool `json:"enabled"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	a, err := h.a.Applyment.SetPayStatus(r.Context(), id, 0, in.Enabled)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actApplyPayStatus, idStr(id), map[string]any{"enabled": in.Enabled})
	h.applyOut(w, r, a)
}

// DELETE /applyments/{id}
func (h *handler) applyDelete(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	a, err := h.a.Applyment.Delete(r.Context(), id, 0)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actApplyDelete, idStr(id), map[string]any{"merchant_id": a.MerchantID, "apply_no": a.ApplyNo, "status": a.Status})
	httpx.OK(w, nil)
}

// PUT /applyments/{id}/remark {remark}
func (h *handler) applyRemark(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var in struct {
		Remark string `json:"remark"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	a, err := h.a.Applyment.SetRemark(r.Context(), id, in.Remark)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actApplyRemark, idStr(id), map[string]any{"remark": a.Remark})
	h.applyOut(w, r, a)
}

// PUT /applyments/{id}/merchant {merchant_id}
func (h *handler) applyMerchant(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var in struct {
		MerchantID int64 `json:"merchant_id"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	a, from, err := h.a.Applyment.ChangeMerchant(r.Context(), id, in.MerchantID)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actApplyMerchant, idStr(id), map[string]any{"from": from, "to": a.MerchantID})
	h.applyOut(w, r, a)
}

// PUT /applyments/{id}/status {status, reason}
func (h *handler) applyStatus(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var in struct {
		Status *int16 `json:"status"`
		Reason string `json:"reason"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if in.Status == nil {
		httpx.Fail(w, r, model.BadRequest("请选择状态"))
		return
	}
	a, old, err := h.a.Applyment.SetStatus(r.Context(), id, *in.Status, in.Reason)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actApplyStatus, idStr(id), map[string]any{"from": old, "to": a.Status, "reason": a.Reason})
	h.applyOut(w, r, a)
}

// ---------------------------------------------------------------- 商户管控记录

// mchRiskItem 是管控记录在后台列表里的形状。
type mchRiskItem struct {
	model.MchRisk
	ChannelName  string `json:"channel_name"`
	MerchantName string `json:"merchant_name"`
	StatusText   string `json:"status_text"`
}

// GET /mch-risks?merchant_id=&channel_id=&status=&keyword=&page=&page_size=
func (h *handler) mchRiskList(w http.ResponseWriter, r *http.Request) {
	f := store.MchRiskFilter{
		MerchantID: httpx.QueryInt64(r, "merchant_id", 0),
		ChannelID:  httpx.QueryInt64(r, "channel_id", 0),
		Status:     httpx.QueryInt16Ptr(r, "status"),
		Keyword:    httpx.QueryString(r, "keyword"),
	}
	p := httpx.ParsePage(r)
	list, total, err := store.MchRiskList(r.Context(), h.a.Pool, f, p)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	ids := make([]int64, 0, len(list))
	for i := range list {
		ids = append(ids, list[i].MerchantID)
	}
	rf, err := h.loadRefs(r.Context(), ids)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	chs, err := h.a.Applyment.Channels(r.Context())
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	names := make(map[int64]string, len(chs))
	for _, c := range chs {
		names[c.ID] = c.Name
	}
	items := make([]mchRiskItem, 0, len(list))
	for i := range list {
		it := mchRiskItem{MchRisk: list[i], StatusText: model.MchRiskStatusName(list[i].Status)}
		it.MerchantName = rf.merchantName(list[i].MerchantID)
		if n, ok := names[list[i].ChannelID]; ok {
			it.ChannelName = n
		} else {
			it.ChannelName = "进件渠道 #" + idStr(list[i].ChannelID) + "（已删除）"
		}
		items = append(items, it)
	}
	httpx.Paged(w, items, total, p)
}

// POST /mch-risks/{id}/status {status}
func (h *handler) mchRiskStatus(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var in struct {
		Status *int16 `json:"status"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if in.Status == nil {
		httpx.Fail(w, r, model.BadRequest("请选择状态"))
		return
	}
	rk, err := h.a.Applyment.SetRiskStatus(r.Context(), id, *in.Status)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			err = model.NotFound("管控记录不存在")
		}
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actApplyRiskStatus, idStr(id), map[string]any{"status": rk.Status})
	httpx.OK(w, mchRiskItem{MchRisk: *rk, StatusText: model.MchRiskStatusName(rk.Status)})
}
