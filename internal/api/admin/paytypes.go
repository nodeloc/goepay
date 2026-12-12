package admin

import (
	"net/http"
	"regexp"
	"strings"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/secret"
	"github.com/nodeloc/goepay/internal/store"
)

// 支付方式 / 轮询组 / 公众号·小程序相关的审计动作名。
const (
	actPayTypeSave   = "pay_type.save"
	actPayTypeDelete = "pay_type.delete"
	actRollSave      = "roll.save"
	actRollDelete    = "roll.delete"
	actWxSave        = "wx_account.save"
	actWxDelete      = "wx_account.delete"
)

// ---------------------------------------------------------------- 支付方式

// 允许点号：易支付的 BEpusdt 插件用「币种.网络」（如 usdt.trc20）作调用值，迁移过来的支付方式要能照常编辑。
var payTypeNameRe = regexp.MustCompile(`^[a-z][a-z0-9_.]{1,31}$`)

type payTypeItem struct {
	model.PayType
	ChannelCount int64 `json:"channel_count"`
}

// GET /pay-types
func (h *handler) payTypeList(w http.ResponseWriter, r *http.Request) {
	list, err := store.PayTypeList(r.Context(), h.a.Pool, false)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	chs, err := store.ChannelsAll(r.Context(), h.a.Pool)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	counts := map[int]int64{}
	for _, c := range chs {
		counts[c.PayTypeID]++
	}
	items := make([]payTypeItem, 0, len(list))
	for _, p := range list {
		items = append(items, payTypeItem{PayType: p, ChannelCount: counts[p.ID]})
	}
	httpx.OK(w, map[string]any{"items": items})
}

type payTypeInput struct {
	Name     *string `json:"name"`
	ShowName *string `json:"show_name"`
	Device   *int16  `json:"device"`
	Sort     *int    `json:"sort"`
	Status   *int16  `json:"status"`
}

func (in *payTypeInput) apply(p *model.PayType) error {
	var v httpx.Validator
	if in.Name != nil {
		p.Name = strings.TrimSpace(*in.Name)
	}
	if in.ShowName != nil {
		p.ShowName = strings.TrimSpace(*in.ShowName)
	}
	if in.Device != nil {
		p.Device = *in.Device
	}
	if in.Sort != nil {
		p.Sort = *in.Sort
	}
	if in.Status != nil {
		p.Status = *in.Status
	}
	v.Check(payTypeNameRe.MatchString(p.Name), "调用值只能由小写字母、数字、下划线、点号组成，以字母开头，2 ~ 32 位").
		Required("显示名称", p.ShowName).MaxLen("显示名称", p.ShowName, 32).
		In("适用设备", p.Device, model.PayDeviceAll, model.PayDevicePC, model.PayDeviceMobile).
		Check(validStatus(p.Status), "状态取值不正确")
	return v.Err()
}

// POST /pay-types
func (h *handler) payTypeCreate(w http.ResponseWriter, r *http.Request) {
	var in payTypeInput
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	p := &model.PayType{Status: model.StatusOn}
	if err := in.apply(p); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if err := store.PayTypeInsert(r.Context(), h.a.Pool, p); err != nil {
		httpx.Fail(w, r, uniqueErr(err, "同一调用值与适用设备的支付方式已存在"))
		return
	}
	h.a.Trade.InvalidatePayTypes(r.Context())
	h.audit(r, actPayTypeSave, idStr(int64(p.ID)), map[string]any{"name": p.Name, "created": true})
	httpx.OK(w, p)
}

// PUT /pay-types/{id}
func (h *handler) payTypeUpdate(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	p, err := store.PayTypeGet(r.Context(), h.a.Pool, int(id))
	if err != nil {
		httpx.Fail(w, r, notFound(err, "支付方式不存在"))
		return
	}
	var in payTypeInput
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if err := in.apply(p); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	f := store.Fields{"name": p.Name, "show_name": p.ShowName, "device": p.Device, "sort": p.Sort, "status": p.Status}
	if _, err := store.PayTypeUpdate(r.Context(), h.a.Pool, p.ID, f); err != nil {
		httpx.Fail(w, r, uniqueErr(err, "同一调用值与适用设备的支付方式已存在"))
		return
	}
	h.a.Trade.InvalidatePayTypes(r.Context())
	h.audit(r, actPayTypeSave, idStr(id), map[string]any{"name": p.Name, "status": p.Status})
	httpx.OK(w, p)
}

// DELETE /pay-types/{id}
func (h *handler) payTypeDelete(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	p, err := store.PayTypeGet(r.Context(), h.a.Pool, int(id))
	if err != nil {
		httpx.Fail(w, r, notFound(err, "支付方式不存在"))
		return
	}
	n, err := store.PayTypeChannelCount(r.Context(), h.a.Pool, p.ID)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if n > 0 {
		httpx.Fail(w, r, model.Rejected("该支付方式下还有 %d 个通道，不能删除，可以改为关闭", n))
		return
	}
	if _, err := store.PayTypeDelete(r.Context(), h.a.Pool, p.ID); err != nil {
		if db.IsForeignKeyViolation(err) {
			httpx.Fail(w, r, model.Rejected("该支付方式仍被通道或轮询组引用，不能删除"))
			return
		}
		httpx.Fail(w, r, err)
		return
	}
	h.a.Trade.InvalidatePayTypes(r.Context())
	h.audit(r, actPayTypeDelete, idStr(id), map[string]any{"name": p.Name})
	httpx.OK(w, nil)
}

// ---------------------------------------------------------------- 轮询组

type rollItemView struct {
	model.RollItem
	ChannelName   string `json:"channel_name"`
	ChannelStatus int16  `json:"channel_status"`
}

type rollView struct {
	ID              int64          `json:"id"`
	PayTypeID       int            `json:"pay_type_id"`
	PayTypeShowName string         `json:"pay_type_show_name"`
	Name            string         `json:"name"`
	Kind            int16          `json:"kind"`
	KindText        string         `json:"kind_text"`
	Items           []rollItemView `json:"items"`
	Status          int16          `json:"status"`
}

func toRollView(ro *model.ChannelRoll, rf *refs) rollView {
	v := rollView{ID: ro.ID, PayTypeID: ro.PayTypeID, Name: ro.Name, Kind: ro.Kind, KindText: model.RollKindName(ro.Kind), Status: ro.Status, Items: []rollItemView{}}
	_, v.PayTypeShowName = rf.payType(ro.PayTypeID)
	for _, it := range ro.Items {
		v.Items = append(v.Items, rollItemView{RollItem: it, ChannelName: rf.channelName(it.ChannelID), ChannelStatus: rf.channels[it.ChannelID].Status})
	}
	return v
}

// GET /rolls?pay_type_id=
func (h *handler) rollList(w http.ResponseWriter, r *http.Request) {
	list, err := store.RollList(r.Context(), h.a.Pool, httpx.QueryInt(r, "pay_type_id", 0))
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	rf, err := h.loadRefs(r.Context(), nil)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	items := make([]rollView, 0, len(list))
	for i := range list {
		items = append(items, toRollView(&list[i], rf))
	}
	httpx.OK(w, map[string]any{"items": items})
}

type rollInput struct {
	PayTypeID *int              `json:"pay_type_id"`
	Name      *string           `json:"name"`
	Kind      *int16            `json:"kind"`
	Items     *[]model.RollItem `json:"items"`
	Status    *int16            `json:"status"`
}

func (in *rollInput) apply(ro *model.ChannelRoll, rf *refs) error {
	if in.PayTypeID != nil {
		ro.PayTypeID = *in.PayTypeID
	}
	if in.Name != nil {
		ro.Name = strings.TrimSpace(*in.Name)
	}
	if in.Kind != nil {
		ro.Kind = *in.Kind
	}
	if in.Status != nil {
		ro.Status = *in.Status
	}
	if in.Items != nil {
		ro.Items = *in.Items
	}
	var v httpx.Validator
	_, okPT := rf.payTypes[ro.PayTypeID]
	v.Check(okPT, "请选择支付方式").Required("轮询组名称", ro.Name).MaxLen("轮询组名称", ro.Name, 64).
		In("轮询方式", ro.Kind, model.RollSequential, model.RollWeighted).Check(validStatus(ro.Status), "状态取值不正确").
		Check(len(ro.Items) > 0, "请至少添加一个通道").Check(len(ro.Items) <= 100, "轮询组内的通道不能超过 100 个")
	if err := v.Err(); err != nil {
		return err
	}
	seen := map[int64]bool{}
	for i := range ro.Items {
		it := &ro.Items[i]
		c, ok := rf.channels[it.ChannelID]
		if !ok || c.PayTypeID != ro.PayTypeID {
			return model.BadRequest("通道 %d 不存在或不属于该支付方式", it.ChannelID)
		}
		if seen[it.ChannelID] {
			return model.BadRequest("通道「%s」在轮询组里出现了多次", c.Name)
		}
		seen[it.ChannelID] = true
		if it.Weight <= 0 {
			it.Weight = 1
		}
		if it.Weight > 10000 {
			return model.BadRequest("权重不能超过 10000")
		}
	}
	return nil
}

// POST /rolls
func (h *handler) rollCreate(w http.ResponseWriter, r *http.Request) {
	var in rollInput
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	rf, err := h.loadRefs(r.Context(), nil)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	ro := &model.ChannelRoll{Status: model.StatusOn}
	if err := in.apply(ro, rf); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if err := store.RollInsert(r.Context(), h.a.Pool, ro); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.a.Trade.InvalidateRolls(r.Context())
	h.audit(r, actRollSave, idStr(ro.ID), map[string]any{"name": ro.Name, "created": true})
	httpx.OK(w, toRollView(ro, rf))
}

// PUT /rolls/{id}
func (h *handler) rollUpdate(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	ro, err := store.RollGet(r.Context(), h.a.Pool, id)
	if err != nil {
		httpx.Fail(w, r, notFound(err, "轮询组不存在"))
		return
	}
	var in rollInput
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	rf, err := h.loadRefs(r.Context(), nil)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if err := in.apply(ro, rf); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	f := store.Fields{"pay_type_id": ro.PayTypeID, "name": ro.Name, "kind": ro.Kind, "status": ro.Status, "items": ro.Items}
	if _, err := store.RollUpdate(r.Context(), h.a.Pool, id, f); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.a.Trade.InvalidateRolls(r.Context())
	h.audit(r, actRollSave, idStr(id), map[string]any{"name": ro.Name, "status": ro.Status, "items": len(ro.Items)})
	httpx.OK(w, toRollView(ro, rf))
}

// DELETE /rolls/{id}
func (h *handler) rollDelete(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	ro, err := store.RollGet(r.Context(), h.a.Pool, id)
	if err != nil {
		httpx.Fail(w, r, notFound(err, "轮询组不存在"))
		return
	}
	n, err := store.RollRuleCount(r.Context(), h.a.Pool, id)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if n > 0 {
		httpx.Fail(w, r, model.Rejected("有 %d 条商户组支付规则指定了该轮询组，请先修改规则", n))
		return
	}
	if _, err := store.RollDelete(r.Context(), h.a.Pool, id); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.a.Trade.InvalidateRolls(r.Context())
	h.audit(r, actRollDelete, idStr(id), map[string]any{"name": ro.Name})
	httpx.OK(w, nil)
}

// ---------------------------------------------------------------- 公众号 / 小程序

type wxItem struct {
	model.WxAccount
	AppSecretSet    bool   `json:"appsecret_set"`
	AppSecretMasked string `json:"appsecret_masked"`
}

func (h *handler) toWxItem(a *model.WxAccount) wxItem {
	it := wxItem{WxAccount: *a, AppSecretSet: a.AppSecret != ""}
	if plain, err := h.a.Secret.Open(a.AppSecret); err == nil && plain != "" {
		it.AppSecretMasked = secret.Mask(plain, 2)
	}
	return it
}

// GET /wx-accounts?kind=
func (h *handler) wxList(w http.ResponseWriter, r *http.Request) {
	list, err := store.WxAccountList(r.Context(), h.a.Pool, httpx.QueryInt16Ptr(r, "kind"))
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	items := make([]wxItem, 0, len(list))
	for i := range list {
		items = append(items, h.toWxItem(&list[i]))
	}
	httpx.OK(w, map[string]any{"items": items})
}

// wxInput 是新增 / 编辑公众号、小程序的入参。appsecret 留空表示保持不变。
type wxInput struct {
	Kind      *int16  `json:"kind"`
	Name      *string `json:"name"`
	AppID     *string `json:"appid"`
	AppSecret *string `json:"appsecret"`
	Status    *int16  `json:"status"`
}

// apply 校验并写入 a；返回是否更换了 appsecret。
func (in *wxInput) apply(h *handler, a *model.WxAccount, create bool) (bool, error) {
	if in.Kind != nil {
		a.Kind = *in.Kind
	}
	if in.Name != nil {
		a.Name = strings.TrimSpace(*in.Name)
	}
	if in.AppID != nil {
		a.AppID = strings.TrimSpace(*in.AppID)
	}
	if in.Status != nil {
		a.Status = *in.Status
	}
	changed := false
	if in.AppSecret != nil {
		if s := strings.TrimSpace(*in.AppSecret); s != "" {
			sealed, err := h.a.Secret.Seal(s)
			if err != nil {
				return false, err
			}
			a.AppSecret, changed = sealed, true
		}
	}
	var v httpx.Validator
	v.In("类型", a.Kind, model.WxKindMP, model.WxKindMini).Required("名称", a.Name).MaxLen("名称", a.Name, 64).
		Required("AppID", a.AppID).MaxLen("AppID", a.AppID, 64).Check(validStatus(a.Status), "状态取值不正确").
		Check(!create || a.AppSecret != "", "请填写 AppSecret")
	return changed, v.Err()
}

// POST /wx-accounts
func (h *handler) wxCreate(w http.ResponseWriter, r *http.Request) {
	var in wxInput
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	a := &model.WxAccount{Status: model.StatusOn}
	if _, err := in.apply(h, a, true); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if err := store.WxAccountInsert(r.Context(), h.a.Pool, a); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.a.Trade.InvalidateWxAccounts(r.Context())
	h.audit(r, actWxSave, idStr(a.ID), map[string]any{"name": a.Name, "appid": a.AppID, "created": true})
	httpx.OK(w, h.toWxItem(a))
}

// PUT /wx-accounts/{id}
func (h *handler) wxUpdate(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	a, err := store.WxAccountGet(r.Context(), h.a.Pool, id)
	if err != nil {
		httpx.Fail(w, r, notFound(err, "公众号 / 小程序不存在"))
		return
	}
	var in wxInput
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	oldAppID := a.AppID
	changed, err := in.apply(h, a, false)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	// AppSecret 是配给某个 AppID 的：换了 AppID 就不再沿用已保存的密钥，必须一并重新填写
	if a.AppID != oldAppID && !changed {
		httpx.Fail(w, r, model.BadRequest("修改了 AppID：请在同一次保存里重新填写 AppSecret"))
		return
	}
	f := store.Fields{"kind": a.Kind, "name": a.Name, "appid": a.AppID, "status": a.Status}
	if changed {
		f["appsecret"] = a.AppSecret
	}
	if _, err := store.WxAccountUpdate(r.Context(), h.a.Pool, id, f); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.a.Trade.InvalidateWxAccounts(r.Context())
	h.audit(r, actWxSave, idStr(id), map[string]any{"name": a.Name, "appid": a.AppID, "secret_changed": changed})
	httpx.OK(w, h.toWxItem(a))
}

// DELETE /wx-accounts/{id}
func (h *handler) wxDelete(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	a, err := store.WxAccountGet(r.Context(), h.a.Pool, id)
	if err != nil {
		httpx.Fail(w, r, notFound(err, "公众号 / 小程序不存在"))
		return
	}
	if _, err := store.WxAccountDelete(r.Context(), h.a.Pool, id); err != nil {
		if db.IsForeignKeyViolation(err) {
			httpx.Fail(w, r, model.Rejected("仍有通道绑定了它，请先在通道里解除绑定"))
			return
		}
		httpx.Fail(w, r, err)
		return
	}
	h.a.Trade.InvalidateWxAccounts(r.Context())
	h.audit(r, actWxDelete, idStr(id), map[string]any{"name": a.Name, "appid": a.AppID})
	httpx.OK(w, nil)
}
