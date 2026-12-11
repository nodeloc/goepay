package merchant

import (
	"bytes"
	"context"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/service/subchannel"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
)

// 子通道（第二批扩展）：商户查看平台为自己配置的子通道；系统开放自助时，商户可以在
// 「允许自助添加子通道」的商户直清通道下填写自己的收款参数。新增与修改需要验证登录密码。
// 参数只回显非密钥项与密钥项的掩码；越权访问与不存在一样返回 404。

// mountSubChannels 注册子通道路由（r 是已登录的路由组）。
func (h *handler) mountSubChannels(r chi.Router) {
	r.Get("/sub-channels", h.mySubList)
	r.Get("/sub-channels/config", h.mySubConfig)
	r.Get("/sub-channels/{id}", h.mySubDetail)
	r.Group(func(r chi.Router) {
		r.Use(h.limit("subchannel", 30, time.Minute))
		r.Post("/sub-channels", h.mySubCreate)
		r.Put("/sub-channels/{id}", h.mySubUpdate)
		r.Post("/sub-channels/{id}/status", h.mySubStatus)
		r.Delete("/sub-channels/{id}", h.mySubDelete)
	})
}

// subChannelDTO 是商户可见的子通道。
type subChannelDTO struct {
	ID           int64             `json:"id"`
	ChannelID    int64             `json:"channel_id"`
	ChannelName  string            `json:"channel_name"`
	PayType      string            `json:"pay_type"`      // 支付方式调用值
	PayTypeName  string            `json:"pay_type_name"` // 支付方式展示名
	Name         string            `json:"name"`
	Status       int16             `json:"status"`
	StatusText   string            `json:"status_text"`
	Weight       int               `json:"weight"`
	PayMin       *money.Amount     `json:"pay_min"`
	PayMax       *money.Amount     `json:"pay_max"`
	Config       map[string]string `json:"config"`
	ConfigMasked map[string]string `json:"config_masked"`
	ConfigSet    map[string]bool   `json:"config_set"`
	ConfigError  string            `json:"config_error,omitempty"`
	Source       int16             `json:"source"` // 0 平台添加 1 自助添加
	Editable     bool              `json:"editable"`
	Remark       string            `json:"remark"`
	ReviewNote   string            `json:"review_note"`
	CreatedAt    time.Time         `json:"created_at"`
	UpdatedAt    time.Time         `json:"updated_at"`
}

// subInputDTO 是一个可填写的参数项（来自通道插件的声明）。
type subInputDTO struct {
	Key      string           `json:"key"`
	Label    string           `json:"label"`
	Type     string           `json:"type"`
	Options  []channel.Option `json:"options,omitempty"`
	Required bool             `json:"required"`
	Secret   bool             `json:"secret"`
	Default  string           `json:"default,omitempty"`
	Note     string           `json:"note,omitempty"`
	ShowIf   string           `json:"show_if,omitempty"`
}

func toSubInputs(in []channel.Input) []subInputDTO {
	out := make([]subInputDTO, 0, len(in))
	for _, i := range in {
		out = append(out, subInputDTO{Key: i.Key, Label: i.Label, Type: string(i.Type), Options: i.Options,
			Required: i.Required, Secret: i.Secret, Default: i.Default, Note: i.Note, ShowIf: i.ShowIf})
	}
	return out
}

// subRefs 是组装 DTO 用的通道与支付方式（数量都很少，一次读全）。
type subRefs struct {
	channels map[int64]model.Channel
	payTypes map[int]model.PayType
	selfOK   map[int64]bool // 当前可以自助维护的通道
	inputs   map[int64][]channel.Input
}

func (h *handler) loadSubRefs(ctx context.Context) (*subRefs, error) {
	all, err := store.ChannelsAll(ctx, h.a.Pool)
	if err != nil {
		return nil, err
	}
	pts, _, err := h.payTypes(ctx)
	if err != nil {
		return nil, err
	}
	self, err := h.a.SubChannel.SelfServiceChannels(ctx)
	if err != nil {
		return nil, err
	}
	rf := &subRefs{channels: make(map[int64]model.Channel, len(all)), payTypes: pts,
		selfOK: map[int64]bool{}, inputs: map[int64][]channel.Input{}}
	for _, c := range all {
		rf.channels[c.ID] = c
	}
	for _, c := range self {
		rf.selfOK[c.ID] = true
	}
	return rf, nil
}

func (rf *subRefs) subInputs(ctx context.Context, h *handler, channelID int64) []channel.Input {
	if v, ok := rf.inputs[channelID]; ok {
		return v
	}
	_, in, err := h.a.SubChannel.SubInputs(ctx, channelID)
	if err != nil {
		in = []channel.Input{}
	}
	rf.inputs[channelID] = in
	return in
}

func (h *handler) toSubChannelDTO(ctx context.Context, sc *model.SubChannel, rf *subRefs) subChannelDTO {
	v := h.a.SubChannel.View(ctx, sc, rf.subInputs(ctx, h, sc.ChannelID))
	d := subChannelDTO{
		ID: sc.ID, ChannelID: sc.ChannelID, Name: sc.Name, Status: sc.Status, StatusText: v.StatusText,
		Weight: sc.Weight, PayMin: sc.PayMin, PayMax: sc.PayMax, Config: v.Config, ConfigMasked: v.ConfigMasked,
		ConfigSet: v.ConfigSet, ConfigError: v.ConfigError, Source: sc.Source, Editable: rf.selfOK[sc.ChannelID],
		Remark: sc.Remark, ReviewNote: sc.ReviewNote, CreatedAt: sc.CreatedAt, UpdatedAt: sc.UpdatedAt,
	}
	if c, ok := rf.channels[sc.ChannelID]; ok {
		d.ChannelName = c.Name
		if p, ok := rf.payTypes[c.PayTypeID]; ok {
			d.PayType, d.PayTypeName = p.Name, p.ShowName
		}
	}
	return d
}

// mySubList GET /sub-channels：自己的全部子通道（数量有上限，不分页）。可选 channel_id、status 过滤。
func (h *handler) mySubList(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	list, err := store.SubChannelsByMerchant(ctx, h.a.Pool, auth.MerchantID(ctx))
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	rf, err := h.loadSubRefs(ctx)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	chID := httpx.QueryInt64(r, "channel_id", 0)
	st := httpx.QueryInt16Ptr(r, "status")
	items := make([]subChannelDTO, 0, len(list))
	for i := len(list) - 1; i >= 0; i-- { // 新的在前
		sc := &list[i]
		if (chID != 0 && sc.ChannelID != chID) || (st != nil && sc.Status != *st) {
			continue
		}
		items = append(items, h.toSubChannelDTO(ctx, sc, rf))
	}
	httpx.OK(w, map[string]any{"items": items})
}

// mySubConfig GET /sub-channels/config：是否开放自助、可以自助添加的通道及其参数项。
func (h *handler) mySubConfig(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	open := h.a.SubChannel.SelfServiceOpen(ctx)
	rf, err := h.loadSubRefs(ctx)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	type chDTO struct {
		ID          int64         `json:"id"`
		Name        string        `json:"name"`
		PayType     string        `json:"pay_type"`
		PayTypeName string        `json:"pay_type_name"`
		Inputs      []subInputDTO `json:"inputs"`
	}
	chans := []chDTO{}
	if open {
		self, err := h.a.SubChannel.SelfServiceChannels(ctx)
		if err != nil {
			httpx.Fail(w, r, err)
			return
		}
		for _, c := range self {
			d := chDTO{ID: c.ID, Name: c.Name, Inputs: toSubInputs(rf.subInputs(ctx, h, c.ID))}
			if p, ok := rf.payTypes[c.PayTypeID]; ok {
				d.PayType, d.PayTypeName = p.Name, p.ShowName
			}
			chans = append(chans, d)
		}
	}
	review := h.a.Conf.GetBool(ctx, sysconf.KeySubChannelReview)
	httpx.OK(w, map[string]any{"self_service": open && len(chans) > 0, "review": review, "channels": chans})
}

func (h *handler) mySubGet(w http.ResponseWriter, r *http.Request) *model.SubChannel {
	id := pathID(r, "id")
	if id == 0 {
		httpx.Fail(w, r, model.NotFound("子通道不存在"))
		return nil
	}
	sc, err := h.a.SubChannel.Get(r.Context(), id, auth.MerchantID(r.Context()))
	if err != nil {
		httpx.Fail(w, r, err)
		return nil
	}
	return sc
}

func (h *handler) mySubOut(w http.ResponseWriter, r *http.Request, sc *model.SubChannel) {
	rf, err := h.loadSubRefs(r.Context())
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{
		"sub_channel": h.toSubChannelDTO(r.Context(), sc, rf),
		"inputs":      toSubInputs(rf.subInputs(r.Context(), h, sc.ChannelID)),
	})
}

// mySubDetail GET /sub-channels/{id}
func (h *handler) mySubDetail(w http.ResponseWriter, r *http.Request) {
	if sc := h.mySubGet(w, r); sc != nil {
		h.mySubOut(w, r, sc)
	}
}

// optAmount 是可清空的金额字段：缺省 = 不修改；null 或 "" = 清空（不限）。
type optAmount struct {
	set, clear bool
	v          money.Amount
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

// mySubInput 是商户新增 / 修改子通道的请求体；未出现的字段不修改。Password 为登录密码（二次验证）。
type mySubInput struct {
	ChannelID int64             `json:"channel_id"` // 仅新增
	Name      *string           `json:"name"`
	Weight    *int              `json:"weight"`
	PayMin    optAmount         `json:"pay_min"`
	PayMax    optAmount         `json:"pay_max"`
	Config    map[string]string `json:"config"`
	Remark    *string           `json:"remark"`
	Password  string            `json:"password"`
}

func (in *mySubInput) toService(merchantID int64) subchannel.Input {
	out := subchannel.Input{ChannelID: in.ChannelID, MerchantID: merchantID, Name: in.Name, Weight: in.Weight,
		Config: in.Config, Remark: in.Remark}
	in.PayMin.apply(&out.PayMin, &out.ClearMin)
	in.PayMax.apply(&out.PayMax, &out.ClearMax)
	return out
}

// mySubCreate POST /sub-channels
func (h *handler) mySubCreate(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var in mySubInput
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	mid := auth.MerchantID(ctx)
	if err := h.a.Account.Reauth(ctx, mid, in.Password, httpx.ClientIP(r)); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	sc, err := h.a.SubChannel.Create(ctx, in.toService(mid), true)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.a.Auth.Audit(r, "merchant.subchannel.create", pathParamID(sc.ID),
		map[string]any{"channel_id": sc.ChannelID, "name": sc.Name, "status": sc.Status})
	h.mySubOut(w, r, sc)
}

// mySubUpdate PUT /sub-channels/{id}
func (h *handler) mySubUpdate(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sc := h.mySubGet(w, r)
	if sc == nil {
		return
	}
	var in mySubInput
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	mid := auth.MerchantID(ctx)
	if err := h.a.Account.Reauth(ctx, mid, in.Password, httpx.ClientIP(r)); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	in.ChannelID = 0
	out, secrets, err := h.a.SubChannel.Update(ctx, sc.ID, in.toService(mid), mid)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	detail := map[string]any{"name": out.Name, "status": out.Status, "config_submitted": in.Config != nil}
	if len(secrets) > 0 {
		detail["secrets_changed"] = secrets
	}
	h.a.Auth.Audit(r, "merchant.subchannel.update", pathParamID(sc.ID), detail)
	h.mySubOut(w, r, out)
}

// mySubStatus POST /sub-channels/{id}/status {enabled}
func (h *handler) mySubStatus(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sc := h.mySubGet(w, r)
	if sc == nil {
		return
	}
	var in struct {
		Enabled bool `json:"enabled"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	out, err := h.a.SubChannel.SetStatus(ctx, sc.ID, in.Enabled, auth.MerchantID(ctx))
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.a.Auth.Audit(r, "merchant.subchannel.status", pathParamID(sc.ID), map[string]any{"enabled": in.Enabled, "status": out.Status})
	h.mySubOut(w, r, out)
}

// mySubDelete DELETE /sub-channels/{id}：只能删除自助添加、且没有订单用过的子通道。
func (h *handler) mySubDelete(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	sc := h.mySubGet(w, r)
	if sc == nil {
		return
	}
	if sc.Source != model.SubSourceMerchant {
		httpx.Fail(w, r, model.Rejected("平台添加的子通道请联系平台处理"))
		return
	}
	if _, err := h.a.SubChannel.Delete(ctx, sc.ID, auth.MerchantID(ctx)); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.a.Auth.Audit(r, "merchant.subchannel.delete", pathParamID(sc.ID), map[string]any{"channel_id": sc.ChannelID, "name": sc.Name})
	httpx.OK(w, nil)
}
