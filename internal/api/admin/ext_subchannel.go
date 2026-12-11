package admin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/subchannel"
	"github.com/nodeloc/goepay/internal/store"
)

// 子通道（第二批扩展）：商户挂在平台通道下的自有参数的维护与审核，以及通道上的分账 / 子通道开关。
// 业务规则在 service/subchannel；参数一律脱敏输出（密钥项只给掩码），审计里只记录变化的密钥字段名。

// 子通道相关的审计动作名。
const (
	actSubCreate   = "subchannel.create"
	actSubUpdate   = "subchannel.update"
	actSubStatus   = "subchannel.status"
	actSubReview   = "subchannel.review"
	actSubDelete   = "subchannel.delete"
	actChannelFeat = "channel.features"
)

// mountSubChannels 注册子通道相关路由（r 已在 /admin/api 之下）。
func (h *handler) mountSubChannels(r chi.Router) {
	perm := h.a.Auth.RequireAdmin
	r.Group(func(r chi.Router) {
		r.Use(perm(model.PermSubChannelView))
		r.Get("/sub-channels", h.subList)
		r.Get("/sub-channels/pending-count", h.subPendingCount)
		r.Get("/sub-channels/{id}", h.subDetail)
		r.Get("/channels/{id}/sub-inputs", h.subInputs)
	})
	r.Group(func(r chi.Router) {
		// 子通道是商户自己的收款参数：换成别人的参数，这个商户之后的收款就进了别人的账户。写操作都要二次验证
		r.Use(perm(model.PermSubChannelEdit), h.limit("subchannel", 120, time.Minute), h.reauth)
		r.Post("/sub-channels", h.subCreate)
		r.Put("/sub-channels/{id}", h.subUpdate)
		r.Post("/sub-channels/{id}/status", h.subSetStatus)
		r.Post("/sub-channels/{id}/review", h.subReview)
		r.Delete("/sub-channels/{id}", h.subDelete)
	})
	r.With(perm(model.PermChannelEdit), h.reauth).Put("/channels/{id}/features", h.channelFeatures)
}

// subItem 是子通道在列表 / 详情里的形状。
type subItem struct {
	subchannel.View
	MerchantName    string `json:"merchant_name"`
	ChannelName     string `json:"channel_name"`
	ChannelPlugin   string `json:"channel_plugin"`
	ChannelMode     int16  `json:"channel_mode"`
	PayTypeName     string `json:"pay_type_name"`
	PayTypeShowName string `json:"pay_type_show_name"`
	SourceText      string `json:"source_text"`
}

func subSourceText(v int16) string {
	if v == model.SubSourceMerchant {
		return "商户自助添加"
	}
	return "后台添加"
}

func (h *handler) toSubItem(r *http.Request, sc *model.SubChannel, rf *refs, inputs map[int64][]channel.Input) subItem {
	var in []channel.Input
	if inputs != nil {
		if v, ok := inputs[sc.ChannelID]; ok {
			in = v
		} else if _, v, err := h.a.SubChannel.SubInputs(r.Context(), sc.ChannelID); err == nil {
			inputs[sc.ChannelID], in = v, v
		} else {
			inputs[sc.ChannelID] = []channel.Input{}
			in = []channel.Input{}
		}
	}
	it := subItem{View: h.a.SubChannel.View(r.Context(), sc, in), SourceText: subSourceText(sc.Source)}
	it.MerchantName = rf.merchantName(sc.MerchantID)
	it.ChannelName = rf.channelName(sc.ChannelID)
	if c, ok := rf.channels[sc.ChannelID]; ok {
		it.ChannelPlugin, it.ChannelMode = c.Plugin, c.Mode
		it.PayTypeName, it.PayTypeShowName = rf.payType(c.PayTypeID)
	}
	return it
}

// GET /sub-channels?merchant_id=&channel_id=&status=&source=&keyword=&page=&page_size=
func (h *handler) subList(w http.ResponseWriter, r *http.Request) {
	f := store.SubChannelFilter{
		MerchantID: httpx.QueryInt64(r, "merchant_id", 0),
		ChannelID:  httpx.QueryInt64(r, "channel_id", 0),
		Status:     httpx.QueryInt16Ptr(r, "status"),
		Source:     httpx.QueryInt16Ptr(r, "source"),
		Keyword:    httpx.QueryString(r, "keyword"),
	}
	p := httpx.ParsePage(r)
	list, total, err := store.SubChannelList(r.Context(), h.a.Pool, f, p)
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
	inputs := map[int64][]channel.Input{}
	items := make([]subItem, 0, len(list))
	for i := range list {
		items = append(items, h.toSubItem(r, &list[i], rf, inputs))
	}
	httpx.Paged(w, items, total, p)
}

// GET /sub-channels/pending-count
func (h *handler) subPendingCount(w http.ResponseWriter, r *http.Request) {
	n, err := store.SubChannelPendingCount(r.Context(), h.a.Pool)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{"count": n})
}

// subDetailOut 输出详情：子通道本身加上所属通道可覆盖的输入项（编辑表单用）。
func (h *handler) subDetailOut(w http.ResponseWriter, r *http.Request, sc *model.SubChannel) {
	rf, err := h.loadRefs(r.Context(), []int64{sc.MerchantID})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	inputs := map[int64][]channel.Input{}
	it := h.toSubItem(r, sc, rf, inputs)
	httpx.OK(w, map[string]any{"sub_channel": it, "inputs": inputs[sc.ChannelID]})
}

// GET /sub-channels/{id}
func (h *handler) subDetail(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	sc, err := h.a.SubChannel.Get(r.Context(), id, 0)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.subDetailOut(w, r, sc)
}

// GET /channels/{id}/sub-inputs：通道插件声明为可由子通道覆盖的输入项。
func (h *handler) subInputs(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	c, inputs, err := h.a.SubChannel.SubInputs(r.Context(), id)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{
		"channel_id": c.ID, "channel_name": c.Name, "plugin": c.Plugin, "mode": c.Mode,
		"sub_required": c.SubRequired, "sub_self_service": c.SubSelfService, "inputs": inputs,
	})
}

// optAmount 是可清空的金额字段：缺省 = 不修改；null 或 "" = 清空（不限）；"12.30" = 设置。
type optAmount struct {
	set   bool
	clear bool
	v     money.Amount
}

func (o *optAmount) UnmarshalJSON(b []byte) error {
	o.set = true
	b = bytes.TrimSpace(b)
	if string(b) == "null" || string(b) == `""` {
		o.clear = true
		return nil
	}
	if err := o.v.UnmarshalJSON(b); err != nil {
		return err
	}
	if o.v < 0 || o.v > money.MaxAmount {
		return model.BadRequest("金额区间不正确")
	}
	return nil
}

// apply 写入 service 入参。create 为 true 时「清空」等于不设置。
func (o optAmount) apply(dst **money.Amount, clr *bool) {
	if !o.set {
		return
	}
	if o.clear || o.v == 0 {
		*clr = true
		return
	}
	v := o.v
	*dst = &v
}

// subInput 是新增 / 修改子通道的请求体；未出现的字段不修改。
type subInput struct {
	ChannelID  int64             `json:"channel_id"`  // 仅新增
	MerchantID int64             `json:"merchant_id"` // 仅新增
	Name       *string           `json:"name"`
	Status     *int16            `json:"status"` // 0 停用 / 1 启用
	Weight     *int              `json:"weight"`
	PayMin     optAmount         `json:"pay_min"`
	PayMax     optAmount         `json:"pay_max"`
	Config     map[string]string `json:"config"` // 密钥项留空或原样提交掩码 = 不修改
	Remark     *string           `json:"remark"`
}

func (in *subInput) toService() subchannel.Input {
	out := subchannel.Input{
		ChannelID: in.ChannelID, MerchantID: in.MerchantID, Name: in.Name, Status: in.Status,
		Weight: in.Weight, Config: in.Config, Remark: in.Remark,
	}
	in.PayMin.apply(&out.PayMin, &out.ClearMin)
	in.PayMax.apply(&out.PayMax, &out.ClearMax)
	return out
}

func amountStr(a *money.Amount) any {
	if a == nil {
		return nil
	}
	return a.String()
}

// POST /sub-channels
func (h *handler) subCreate(w http.ResponseWriter, r *http.Request) {
	var in subInput
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if in.ChannelID <= 0 || in.MerchantID <= 0 {
		httpx.Fail(w, r, model.BadRequest("请选择通道与商户"))
		return
	}
	sc, err := h.a.SubChannel.Create(r.Context(), in.toService(), false)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	keys := make([]string, 0, len(in.Config))
	for k, v := range in.Config {
		if v != "" {
			keys = append(keys, k)
		}
	}
	h.audit(r, actSubCreate, idStr(sc.ID), map[string]any{
		"channel_id": sc.ChannelID, "merchant_id": sc.MerchantID, "name": sc.Name, "status": sc.Status,
		"weight": sc.Weight, "pay_min": amountStr(sc.PayMin), "pay_max": amountStr(sc.PayMax), "config_keys": keys,
	})
	h.subDetailOut(w, r, sc)
}

// PUT /sub-channels/{id}
func (h *handler) subUpdate(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var in subInput
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	in.ChannelID, in.MerchantID = 0, 0
	if in.Config != nil {
		// 与支付通道相同的规则：验签公钥 / 证书类参数有变化时，已保存的密钥必须重新填写（见 channel_trust.go）
		cur, err := h.a.SubChannel.Get(r.Context(), id, 0)
		if err != nil {
			httpx.Fail(w, r, err)
			return
		}
		if _, inputs, err := h.a.SubChannel.SubInputs(r.Context(), cur.ChannelID); err == nil {
			if v := h.a.SubChannel.View(r.Context(), cur, inputs); v.ConfigError == "" {
				old := storedConfig{plain: v.Config, set: v.ConfigSet, masked: v.ConfigMasked}
				if err := checkSecretReentry(inputs, old, in.Config); err != nil {
					httpx.Fail(w, r, err)
					return
				}
			}
		}
	}
	sc, secrets, err := h.a.SubChannel.Update(r.Context(), id, in.toService(), 0)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	detail := map[string]any{
		"name": sc.Name, "status": sc.Status, "weight": sc.Weight,
		"pay_min": amountStr(sc.PayMin), "pay_max": amountStr(sc.PayMax), "config_submitted": in.Config != nil,
	}
	if len(secrets) > 0 {
		detail["secrets_changed"] = secrets
	}
	h.audit(r, actSubUpdate, idStr(id), detail)
	h.subDetailOut(w, r, sc)
}

// POST /sub-channels/{id}/status {enabled}
func (h *handler) subSetStatus(w http.ResponseWriter, r *http.Request) {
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
	sc, err := h.a.SubChannel.SetStatus(r.Context(), id, in.Enabled, 0)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actSubStatus, idStr(id), map[string]any{"enabled": in.Enabled, "status": sc.Status})
	h.subDetailOut(w, r, sc)
}

// POST /sub-channels/{id}/review {approve, note}
func (h *handler) subReview(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var in struct {
		Approve bool   `json:"approve"`
		Note    string `json:"note"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	sc, err := h.a.SubChannel.Review(r.Context(), id, in.Approve, in.Note)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actSubReview, idStr(id), map[string]any{"approve": in.Approve, "note": sc.ReviewNote})
	h.subDetailOut(w, r, sc)
}

// DELETE /sub-channels/{id}
func (h *handler) subDelete(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	sc, err := h.a.SubChannel.Delete(r.Context(), id, 0)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actSubDelete, idStr(id), map[string]any{"channel_id": sc.ChannelID, "merchant_id": sc.MerchantID, "name": sc.Name})
	httpx.OK(w, nil)
}

// PUT /channels/{id}/features {profit_sharing?, sub_required?, sub_self_service?}
func (h *handler) channelFeatures(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var in struct {
		ProfitSharing  *bool `json:"profit_sharing"`
		SubRequired    *bool `json:"sub_required"`
		SubSelfService *bool `json:"sub_self_service"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	c, err := h.a.SubChannel.SetChannelFeatures(r.Context(), id, subchannel.Features{
		ProfitSharing: in.ProfitSharing, SubRequired: in.SubRequired, SubSelfService: in.SubSelfService,
	})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	raw, _ := json.Marshal(in)
	h.audit(r, actChannelFeat, idStr(id), json.RawMessage(raw))
	httpx.OK(w, map[string]any{
		"id": c.ID, "profit_sharing": c.ProfitSharing, "sub_required": c.SubRequired, "sub_self_service": c.SubSelfService,
	})
}
