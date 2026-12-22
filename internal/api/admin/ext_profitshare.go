package admin

import (
	"context"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/profitshare"
	"github.com/nodeloc/goepay/internal/store"
)

// 分账（第二批扩展）：接收方维护、分账单查询与人工处理。业务规则在 service/profitshare。
// 接收方账号只输出掩码；查看完整账号单独授权（profitshare.manage）并写审计。

// 分账相关的审计动作名。
const (
	actPSReceiverCreate = "profitshare.receiver.create"
	actPSReceiverUpdate = "profitshare.receiver.update"
	actPSReceiverDelete = "profitshare.receiver.delete"
	actPSReceiverReveal = "profitshare.receiver.reveal"
	actPSSubmit         = "profitshare.submit"
	actPSQuery          = "profitshare.query"
	actPSCancel         = "profitshare.cancel"
	actPSReturn         = "profitshare.return"
	actPSFinish         = "profitshare.finish"
	actPSReturnSync     = "profitshare.return.sync"
	actPSResolveOwed    = "profitshare.resolve_owed"
)

// mountProfitShare 注册分账相关路由（r 已在 /admin/api 之下）。
func (h *handler) mountProfitShare(r chi.Router) {
	perm := h.a.Auth.RequireAdmin
	r.Group(func(r chi.Router) {
		r.Use(perm(model.PermProfitShareView))
		r.Get("/profit-share/dict", h.psDict)
		r.Get("/profit-share/channels", h.psChannels)
		r.Get("/profit-share/receivers", h.psReceiverList)
		r.Get("/profit-share/receivers/{id}", h.psReceiverDetail)
		r.Get("/profit-share/orders", h.psOrderList)
		r.Get("/profit-share/orders/{share_no}", h.psOrderDetail)
	})
	r.Group(func(r chi.Router) {
		r.Use(perm(model.PermProfitShareManage), h.limit("ps-manage", 60, time.Minute))
		// 接收方决定分出去的钱打给谁、按什么比例；查看完整账号与姓名同样敏感：二次验证
		r.With(h.reauth).Post("/profit-share/receivers", h.psReceiverCreate)
		r.With(h.reauth).Put("/profit-share/receivers/{id}", h.psReceiverUpdate)
		r.Delete("/profit-share/receivers/{id}", h.psReceiverDelete)
		r.With(h.reauth).Post("/profit-share/receivers/{id}/reveal", h.psReceiverReveal)
	})
	r.Group(func(r chi.Router) {
		r.Use(perm(model.PermProfitShareOperate), h.limit("ps-operate", 60, time.Minute))
		// 人工发起分账 / 回退会让上游实际划款：二次验证；查询、取消、完结不往外划钱
		r.With(h.reauth).Post("/profit-share/orders/{share_no}/submit", h.psOp(actPSSubmit, func(ctx context.Context, no, op string) (*model.PSOrder, error) {
			return h.a.ProfitShare.Submit(ctx, no, true, op)
		}))
		r.Post("/profit-share/orders/{share_no}/query", h.psOp(actPSQuery, func(ctx context.Context, no, _ string) (*model.PSOrder, error) {
			return h.a.ProfitShare.Query(ctx, no)
		}))
		r.Post("/profit-share/orders/{share_no}/cancel", h.psOp(actPSCancel, h.a.ProfitShare.Cancel))
		r.With(h.reauth).Post("/profit-share/orders/{share_no}/return", h.psOp(actPSReturn, h.a.ProfitShare.Return))
		r.Post("/profit-share/orders/{share_no}/finish", h.psOp(actPSFinish, func(ctx context.Context, no, _ string) (*model.PSOrder, error) {
			return h.a.ProfitShare.Finish(ctx, no, true)
		}))
		// 登记后这笔钱不会再退给商户：二次验证
		r.With(h.reauth).Post("/profit-share/orders/{share_no}/resolve-owed", h.psResolveOwed)
		r.Post("/profit-share/returns/{return_no}/sync", h.psReturnSync)
	})
}

// ---------------------------------------------------------------- 字典 / 通道

// psDict 返回分账与子通道相关的枚举（值 + 中文名），补充 GET /dict/enums。
func psDict() map[string][]enumItem {
	strs := func(f func(string) string, vals ...string) []enumItem {
		out := make([]enumItem, len(vals))
		for i, v := range vals {
			out[i] = enumItem{Value: v, Label: f(v)}
		}
		return out
	}
	return map[string][]enumItem{
		"balance_biz":  strs(model.BalanceBizName, model.BalProfitShare, model.BalProfitShareReturn),
		"risk_kind":    {{Value: model.RiskPSReturnFail, Label: "分账回退失败"}, {Value: model.RiskPSOverShare, Label: "退款后多分"}, {Value: model.RiskPSStuck, Label: "分账超时"}},
		"account_type": strs(profitshare.AccountTypeName, channel.PSMerchant, channel.PSPersonalOpenID, channel.PSAlipayUserID, channel.PSAlipayLoginName),
		"ps_status":    enumOf(model.PSStatusName, model.PSPending, model.PSProcessing, model.PSSuccess, model.PSFailed, model.PSCancelled, model.PSReturned),
		"ps_item":      enumOf(model.PSItemStatusName, model.PSItemPending, model.PSItemSuccess, model.PSItemFailed, model.PSItemCancelled),
		"ps_finish":    enumOf(model.PSFinishStatusName, model.PSFinishNone, model.PSFinishPending, model.PSFinishDone, model.PSFinishFailed),
		"ps_return":    enumOf(model.PSReturnStatusName, model.PSReturnProcessing, model.PSReturnSuccess, model.PSReturnFailed),
		"ps_owner":     enumOf(model.PSOwnerName, model.PSOwnerPlatform, model.PSOwnerMerchant),
		"ps_bearer":    enumOf(model.PSBearerName, model.PSBearerPlatform, model.PSBearerMerchant),
		"sub_status":   enumOf(model.SubChannelStatusName, model.SubChannelOff, model.SubChannelOn, model.SubChannelPending, model.SubChannelRejected),
		"sub_source":   enumOf(subSourceText, model.SubSourceAdmin, model.SubSourceMerchant),
	}
}

// GET /profit-share/dict
func (h *handler) psDict(w http.ResponseWriter, r *http.Request) { httpx.OK(w, psDict()) }

// psChannelItem 是可配置分账的通道（插件支持分账）。
type psChannelItem struct {
	ID              int64    `json:"id"`
	Name            string   `json:"name"`
	Plugin          string   `json:"plugin"`
	Mode            int16    `json:"mode"`
	ModeText        string   `json:"mode_text"`
	Status          int16    `json:"status"`
	PayTypeName     string   `json:"pay_type_name"`
	PayTypeShowName string   `json:"pay_type_show_name"`
	ProfitSharing   bool     `json:"profit_sharing"`
	MaxRate         money.BP `json:"max_rate"`
	AccountTypes    []option `json:"account_types"`
}

type option struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

func accountTypeOptions(plugin string) []option {
	types := profitshare.AccountTypes(plugin)
	out := make([]option, 0, len(types))
	for _, t := range types {
		out = append(out, option{Value: t, Label: profitshare.AccountTypeName(t)})
	}
	return out
}

// GET /profit-share/channels：插件支持分账的全部通道，含分账开关、比例上限、可用的接收方账号类型。
func (h *handler) psChannels(w http.ResponseWriter, r *http.Request) {
	rf, err := h.loadRefs(r.Context(), nil)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	chs, err := store.ChannelsAll(r.Context(), h.a.Pool)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	items := []psChannelItem{}
	for _, c := range chs {
		p, ok := channel.Get(c.Plugin)
		if !ok {
			continue
		}
		if _, ok := p.(channel.ProfitSharer); !ok {
			continue
		}
		it := psChannelItem{
			ID: c.ID, Name: c.Name, Plugin: c.Plugin, Mode: c.Mode, ModeText: model.ChannelModeName(c.Mode), Status: c.Status,
			ProfitSharing: c.ProfitSharing, MaxRate: h.a.ProfitShare.MaxRate(r.Context(), c.Plugin), AccountTypes: accountTypeOptions(c.Plugin),
		}
		it.PayTypeName, it.PayTypeShowName = rf.payType(c.PayTypeID)
		items = append(items, it)
	}
	httpx.OK(w, map[string]any{"items": items})
}

// ---------------------------------------------------------------- 接收方

// psReceiverItem 是接收方在列表 / 详情里的形状。
type psReceiverItem struct {
	profitshare.ReceiverView
	ChannelName  string `json:"channel_name"`
	MerchantName string `json:"merchant_name"`
}

func (h *handler) toPSReceiver(rv *model.PSReceiver, rf *refs) psReceiverItem {
	it := psReceiverItem{ReceiverView: h.a.ProfitShare.ViewReceiver(rv), ChannelName: rf.channelName(rv.ChannelID)}
	if rv.MerchantID == 0 {
		it.MerchantName = "全部商户"
	} else {
		it.MerchantName = rf.merchantName(rv.MerchantID)
	}
	return it
}

// GET /profit-share/receivers?channel_id=&sub_channel_id=&merchant_id=&owner=&status=&keyword=&page=&page_size=
func (h *handler) psReceiverList(w http.ResponseWriter, r *http.Request) {
	f := store.PSReceiverFilter{
		ChannelID:    httpx.QueryInt64(r, "channel_id", 0),
		SubChannelID: httpx.QueryInt64Ptr(r, "sub_channel_id"),
		MerchantID:   httpx.QueryInt64Ptr(r, "merchant_id"),
		Owner:        httpx.QueryInt16Ptr(r, "owner"),
		Status:       httpx.QueryInt16Ptr(r, "status"),
		Keyword:      httpx.QueryString(r, "keyword"),
	}
	p := httpx.ParsePage(r)
	list, total, err := h.a.ProfitShare.ListReceivers(r.Context(), f, p)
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
	items := make([]psReceiverItem, 0, len(list))
	for i := range list {
		items = append(items, h.toPSReceiver(&list[i], rf))
	}
	httpx.Paged(w, items, total, p)
}

func (h *handler) writePSReceiver(w http.ResponseWriter, r *http.Request, rv *model.PSReceiver) {
	rf, err := h.loadRefs(r.Context(), []int64{rv.MerchantID})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, h.toPSReceiver(rv, rf))
}

// GET /profit-share/receivers/{id}
func (h *handler) psReceiverDetail(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	rv, err := h.a.ProfitShare.GetReceiver(r.Context(), id, 0)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.writePSReceiver(w, r, rv)
}

// psReceiverReq 是新增 / 修改接收方的请求体。修改时 channel_id、sub_channel_id、merchant_id、account_type、
// account、name 被忽略（创建后不可修改）。
type psReceiverReq struct {
	ChannelID    int64         `json:"channel_id"`
	SubChannelID int64         `json:"sub_channel_id"`
	MerchantID   int64         `json:"merchant_id"`
	AccountType  string        `json:"account_type"`
	Account      string        `json:"account"`
	Name         string        `json:"name"`
	Bearer       *int16        `json:"bearer"`
	Relation     *string       `json:"relation"`
	Rate         *money.BP     `json:"rate_bp"`
	MinAmount    *money.Amount `json:"min_amount"`
	Status       *int16        `json:"status"`
	Remark       *string       `json:"remark"`
}

func (q *psReceiverReq) input() profitshare.ReceiverInput {
	return profitshare.ReceiverInput{
		ChannelID: q.ChannelID, SubChannelID: q.SubChannelID, MerchantID: q.MerchantID, AccountType: q.AccountType,
		Account: q.Account, Name: q.Name, Bearer: q.Bearer, Relation: q.Relation, RateBP: q.Rate,
		MinAmount: q.MinAmount, Status: q.Status, Remark: q.Remark,
	}
}

func receiverAudit(rv *model.PSReceiver) map[string]any {
	return map[string]any{
		"channel_id": rv.ChannelID, "sub_channel_id": rv.SubChannelID, "merchant_id": rv.MerchantID,
		"account_type": rv.AccountType, "account": rv.AccountMask, "rate": rv.RateBP.String(),
		"bearer": rv.Bearer, "min_amount": rv.MinAmount.String(), "status": rv.Status,
	}
}

// POST /profit-share/receivers
func (h *handler) psReceiverCreate(w http.ResponseWriter, r *http.Request) {
	var in psReceiverReq
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	rv, err := h.a.ProfitShare.CreateReceiver(r.Context(), in.input(), 0)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actPSReceiverCreate, idStr(rv.ID), receiverAudit(rv))
	h.writePSReceiver(w, r, rv)
}

// PUT /profit-share/receivers/{id}
func (h *handler) psReceiverUpdate(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var in psReceiverReq
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	before, err := h.a.ProfitShare.GetReceiver(r.Context(), id, 0)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	rv, err := h.a.ProfitShare.UpdateReceiver(r.Context(), id, in.input(), 0)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actPSReceiverUpdate, idStr(id), map[string]any{"before": receiverAudit(before), "after": receiverAudit(rv)})
	h.writePSReceiver(w, r, rv)
}

// DELETE /profit-share/receivers/{id}
func (h *handler) psReceiverDelete(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	rv, err := h.a.ProfitShare.DeleteReceiver(r.Context(), id, 0)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actPSReceiverDelete, idStr(id), receiverAudit(rv))
	httpx.OK(w, map[string]any{"id": id})
}

// POST /profit-share/receivers/{id}/reveal：查看完整账号与姓名（写审计）。
func (h *handler) psReceiverReveal(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	account, name, err := h.a.ProfitShare.RevealReceiver(r.Context(), id)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actPSReceiverReveal, idStr(id), nil)
	httpx.OK(w, map[string]any{"account": account, "name": name})
}

// ---------------------------------------------------------------- 分账单

// psOrderItem 是分账单在列表 / 详情里的形状。
type psOrderItem struct {
	profitshare.OrderView
	MerchantName string `json:"merchant_name"`
	ChannelName  string `json:"channel_name"`
}

// GET /profit-share/orders?merchant_id=&channel_id=&receiver_id=&share_no=&trade_no=&status=&finish_status=&from=&to=&page=&page_size=
// 不带单号与商户时默认最近 30 天。响应附带 summary（store.PSOrderTotals）。
func (h *handler) psOrderList(w http.ResponseWriter, r *http.Request) {
	f := store.PSOrderFilter{
		MerchantID:   httpx.QueryInt64(r, "merchant_id", 0),
		ChannelID:    httpx.QueryInt64(r, "channel_id", 0),
		ReceiverID:   httpx.QueryInt64(r, "receiver_id", 0),
		ShareNo:      httpx.QueryString(r, "share_no"),
		TradeNo:      httpx.QueryString(r, "trade_no"),
		Status:       httpx.QueryInt16Ptr(r, "status"),
		FinishStatus: httpx.QueryInt16Ptr(r, "finish_status"),
		Created:      httpx.QueryTimeRange(r, "from", "to"),
	}
	if f.ShareNo == "" && f.TradeNo == "" && f.MerchantID == 0 && f.ReceiverID == 0 {
		f.Created = h.defaultRange(f.Created, 30)
	}
	p := httpx.ParsePage(r)
	list, total, err := h.a.ProfitShare.ListOrders(r.Context(), f, p)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	sum, err := h.a.ProfitShare.Summary(r.Context(), f)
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
	items := make([]psOrderItem, 0, len(list))
	for i := range list {
		items = append(items, psOrderItem{OrderView: list[i], MerchantName: rf.merchantName(list[i].MerchantID), ChannelName: rf.channelName(list[i].ChannelID)})
	}
	pagedWith(w, items, total, p, map[string]any{
		"summary": sum,
		"range":   map[string]any{"from": timeOrNil(f.Created.From), "to": timeOrNil(f.Created.To)},
	})
}

func (h *handler) writePSOrder(w http.ResponseWriter, r *http.Request, shareNo string) {
	v, err := h.a.ProfitShare.GetOrder(r.Context(), shareNo, 0)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	rf, err := h.loadRefs(r.Context(), []int64{v.MerchantID})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, psOrderItem{OrderView: v, MerchantName: rf.merchantName(v.MerchantID), ChannelName: rf.channelName(v.ChannelID)})
}

// GET /profit-share/orders/{share_no}：详情（含明细与回退记录）。
func (h *handler) psOrderDetail(w http.ResponseWriter, r *http.Request) {
	no, err := pathNo(r, "share_no")
	if err != nil {
		httpx.Fail(w, r, notFound(err, "分账单不存在"))
		return
	}
	h.writePSOrder(w, r, no)
}

// psOp 包装分账单上的人工操作：执行 → 写审计（无论成败）→ 出错时返回错误，否则返回最新详情。
func (h *handler) psOp(action string, fn func(ctx context.Context, shareNo, operator string) (*model.PSOrder, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		no, err := pathNo(r, "share_no")
		if err != nil {
			httpx.Fail(w, r, notFound(err, "分账单不存在"))
			return
		}
		ps, err := fn(r.Context(), no, me(r).Name)
		detail := map[string]any{"ok": err == nil}
		if ps != nil {
			detail["status"] = ps.Status
			detail["finish_status"] = ps.FinishStatus
		}
		if ps != nil || err == nil {
			h.audit(r, action, no, detail)
		}
		if err != nil {
			httpx.Fail(w, r, err)
			return
		}
		h.writePSOrder(w, r, no)
	}
}

// POST /profit-share/orders/{share_no}/resolve-owed：登记「欠接收方的钱已在系统外补付」。
func (h *handler) psResolveOwed(w http.ResponseWriter, r *http.Request) {
	no, err := pathNo(r, "share_no")
	if err != nil {
		httpx.Fail(w, r, notFound(err, "分账单不存在"))
		return
	}
	amount, err := h.a.ProfitShare.ResolveOwed(r.Context(), no, me(r).Name)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actPSResolveOwed, no, map[string]any{"amount": amount.String()})
	h.writePSOrder(w, r, no)
}

// POST /profit-share/returns/{return_no}/sync：同步一笔处理中的分账回退。
func (h *handler) psReturnSync(w http.ResponseWriter, r *http.Request) {
	no, err := pathNo(r, "return_no")
	if err != nil {
		httpx.Fail(w, r, notFound(err, "回退单不存在"))
		return
	}
	rt, err := h.a.ProfitShare.SyncReturn(r.Context(), no)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actPSReturnSync, no, map[string]any{"status": rt.Status})
	h.writePSOrder(w, r, rt.ShareNo)
}
