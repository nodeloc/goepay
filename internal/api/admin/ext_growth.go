package admin

// 商户增值（站内转账、用户组购买、保证金、邀请返利、实名认证）的管理后台接口。
// 业务规则全部在 service/growth；这里只做权限点、参数解析、审计与名称解析。接口清单见 docs/CONSOLE_API_ADMIN.md「商户增值」一节。

import (
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/growth"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
)

// 审计动作（audit_logs.action）。
const (
	actGroupPlan       = "group.plan.update"
	actGroupTerm       = "merchant.group_term.update"
	actDepositRequired = "deposit.required.update"
	actDepositPrefix   = "deposit." // + refund / offset / penalty
	actInviteRelation  = "invite.relation.update"
	actRebateCancel    = "invite.rebate.cancel"
	actRealnameApprove = "realname.approve"
	actRealnameReject  = "realname.reject"
	actRealnameReveal  = "realname.reveal"
	actRealnameRevoke  = "realname.revoke"
	actRealnameExempt  = "realname.exempt"
)

// mountGrowth 注册商户增值接口（挂在 /admin/api 之下）。
func (h *handler) mountGrowth(r chi.Router) {
	perm := h.a.Auth.RequireAdmin

	r.With(perm()).Get("/growth/badges", h.growthBadges)
	r.With(perm()).Get("/growth/dict", h.growthDict)
	r.With(perm(model.PermMerchantView)).Get("/merchants/{id}/growth", h.merchantGrowth)

	// 站内转账
	r.Group(func(r chi.Router) {
		r.Use(perm(model.PermInnerTransferView))
		r.Get("/inner-transfers", h.innerTransferList)
		r.Get("/inner-transfers/{transfer_no}", h.innerTransferDetail)
	})

	// 用户组购买
	r.With(perm(model.PermMerchantView)).Get("/group-plans", h.groupPlanList)
	r.With(perm(model.PermMerchantView)).Get("/group-orders", h.groupOrderList)
	r.Group(func(r chi.Router) {
		r.Use(perm(model.PermMerchantEdit))
		r.Put("/group-plans/{id}", h.groupPlanSave)
		r.Put("/merchants/{id}/group-term", h.groupTermSave)
	})

	// 保证金
	r.Group(func(r chi.Router) {
		r.Use(perm(model.PermDepositView))
		r.Get("/deposits", h.depositList)
		r.Get("/deposit-records", h.depositRecordList)
	})
	r.Group(func(r chi.Router) {
		// 保证金的额度、退还、抵扣、扣罚都在动商户的钱：二次验证
		r.Use(perm(model.PermDepositOperate), h.limit("deposit-op", 30, time.Minute), h.reauth)
		r.Put("/deposits/{id}/required", h.depositRequiredSave)
		r.Post("/deposits/{id}/{op:refund|offset|penalty}", h.depositOp)
	})

	// 邀请返利
	r.Group(func(r chi.Router) {
		r.Use(perm(model.PermInviteView))
		r.Get("/invites", h.inviteRelationList)
		r.Get("/invite-rebates", h.rebateList)
	})
	r.Group(func(r chi.Router) {
		r.Use(perm(model.PermInviteEdit))
		r.With(h.reauth).Put("/merchants/{id}/inviter", h.inviterSave) // 改邀请人 = 改之后返利打给谁
		r.Post("/invite-rebates/{id}/cancel", h.rebateCancel)
	})

	// 实名认证
	r.Group(func(r chi.Router) {
		r.Use(perm(model.PermRealnameView))
		r.Get("/realname", h.realnameList)
		r.Get("/realname/{id}", h.realnameDetail)
	})
	r.Group(func(r chi.Router) {
		r.Use(perm(model.PermRealnameReview), h.limit("realname-review", 120, time.Minute))
		// 查看完整证件号：处理函数自己每次都校验本人密码（password 字段），不走宽限期
		r.With(h.limit("realname-reveal", 20, time.Minute)).Post("/realname/{id}/reveal", h.realnameReveal)
		r.Post("/realname/{id}/approve", h.realnameApprove)
		r.Post("/realname/{id}/reject", h.realnameReject)
		r.Post("/merchants/{id}/realname/revoke", h.realnameRevoke)
		r.Post("/merchants/{id}/realname/exempt", h.realnameExempt)
	})
}

// ---------------------------------------------------------------- 概览

// GET /growth/badges：待审核的实名申请数（没有 realname.view 权限时为 0）。
func (h *handler) growthBadges(w http.ResponseWriter, r *http.Request) {
	var n int64
	if me(r).HasPerms(model.PermRealnameView) {
		var err error
		if n, err = store.RealnamePendingCount(r.Context(), h.a.Pool); err != nil {
			httpx.Fail(w, r, err)
			return
		}
	}
	httpx.OK(w, map[string]any{"realname_pending": n})
}

// GET /growth/dict：商户增值相关的枚举（值 + 中文名），补充 GET /dict/enums。
func (h *handler) growthDict(w http.ResponseWriter, r *http.Request) {
	i16 := func(f func(int16) string, vals ...int16) []enumItem {
		out := make([]enumItem, len(vals))
		for i, v := range vals {
			out[i] = enumItem{Value: v, Label: f(v)}
		}
		return out
	}
	strs := func(f func(string) string, vals ...string) []enumItem {
		out := make([]enumItem, len(vals))
		for i, v := range vals {
			out[i] = enumItem{Value: v, Label: f(v)}
		}
		return out
	}
	httpx.OK(w, map[string][]enumItem{
		"balance_biz": strs(model.BalanceBizName, model.BalInnerTransferOut, model.BalInnerTransferFee, model.BalInnerTransferIn,
			model.BalGroupBuy, model.BalDepositIn, model.BalDepositOut, model.BalInviteRebate, model.BalInviteReverse),
		"group_order_kind": i16(model.GroupOrderKindName, model.GroupOrderBuy, model.GroupOrderRenew, model.GroupOrderSwitch, model.GroupOrderExpire),
		"deposit_biz":      strs(model.DepositBizName, model.DepOrderHold, model.DepPayIn, model.DepRefund, model.DepOffset, model.DepPenalty),
		"rebate_kind":      i16(model.RebateKindName, model.RebateOrder, model.RebateGroup),
		"rebate_status":    i16(model.RebateStatusName, model.RebatePending, model.RebateSettled, model.RebateCanceled),
		"invite_source":    i16(model.InviteSourceName, model.InviteSourceLegacy, model.InviteSourceLink, model.InviteSourceCode, model.InviteSourceAdmin),
		"realname_kind":    i16(model.RealnameKindName, model.RealnamePersonal, model.RealnameCorp, model.RealnameExempt),
		"realname_status": i16(model.RealnameStatusName, model.RealnamePending, model.RealnameApproved, model.RealnameRejected,
			model.RealnameWithdrawn, model.RealnameRevoked),
		"id_type":   i16(model.IDTypeName, model.IDTypeResident, model.IDTypePassport, model.IDTypeOther),
		"gate_kind": i16(model.GateKindName, model.GatePay, model.GateSettle, model.GateTransfer),
	})
}

// GET /merchants/{id}/growth：商户详情页的增值信息（用户组到期、保证金、实名、邀请人、被系统门禁关掉的开关）。
func (h *handler) merchantGrowth(w http.ResponseWriter, r *http.Request) {
	m, err := h.loadMerchant(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	ctx := r.Context()
	term, err := h.a.Growth.GroupTermOf(ctx, m)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	dep, err := h.a.Growth.Deposit(ctx, m.ID)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	st, err := h.a.Growth.RealnameState(ctx, m.ID)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var inviter any
	if m.ParentID != 0 {
		rf, err := h.loadRefs(ctx, []int64{m.ParentID})
		if err != nil {
			httpx.Fail(w, r, err)
			return
		}
		inviter = map[string]any{"id": m.ParentID, "name": rf.merchantName(m.ParentID)}
	}
	invitees, err := store.MerchantChildCount(ctx, h.a.Pool, m.ID)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	gates := make([]map[string]any, len(st.Gates))
	for i, g := range st.Gates {
		gates[i] = map[string]any{"kind": g.Kind, "reason": g.Reason, "created_at": g.CreatedAt}
	}
	httpx.OK(w, map[string]any{
		"group_term": term, "deposit": dep, "realname": map[string]any{
			"verified": st.Verified, "current": realnameItem(st.Current, nil), "latest": realnameItem(st.Latest, nil),
		},
		"inviter": inviter, "invitee_count": invitees, "gates": gates,
	})
}

// ---------------------------------------------------------------- 站内转账

func (h *handler) innerTransferItems(r *http.Request, list []model.InnerTransfer) ([]map[string]any, error) {
	ids := make([]int64, 0, 2*len(list))
	for _, t := range list {
		ids = append(ids, t.FromID, t.ToID)
	}
	rf, err := h.loadRefs(r.Context(), ids)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, len(list))
	for i, t := range list {
		out[i] = map[string]any{
			"transfer_no": t.TransferNo, "from_id": t.FromID, "from_name": rf.merchantName(t.FromID),
			"to_id": t.ToID, "to_name": rf.merchantName(t.ToID), "amount": t.Amount, "fee": t.Fee,
			"remark": t.Remark, "client_ip": t.ClientIP, "trade_date": t.TradeDate, "created_at": t.CreatedAt,
		}
	}
	return out, nil
}

// GET /inner-transfers：参数 merchant_id（付款或收款）、from_id、to_id、transfer_no、from、to（默认最近 30 天）。
// 另带 summary：筛选范围内的笔数、金额、手续费合计。
func (h *handler) innerTransferList(w http.ResponseWriter, r *http.Request) {
	f := store.InnerTransferFilter{
		MerchantID: httpx.QueryInt64(r, "merchant_id", 0), FromID: httpx.QueryInt64(r, "from_id", 0),
		ToID: httpx.QueryInt64(r, "to_id", 0), TransferNo: httpx.QueryString(r, "transfer_no"),
	}
	f.Created = httpx.QueryTimeRange(r, "from", "to")
	if f.TransferNo == "" {
		f.Created = h.defaultRange(f.Created, 30)
	}
	p := httpx.ParsePage(r)
	list, total, err := store.InnerTransferList(r.Context(), h.a.Pool, f, p)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	sum, err := store.InnerTransferSum(r.Context(), h.a.Pool, f)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	items, err := h.innerTransferItems(r, list)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	pagedWith(w, items, total, p, map[string]any{"summary": sum})
}

// GET /inner-transfers/{transfer_no}
func (h *handler) innerTransferDetail(w http.ResponseWriter, r *http.Request) {
	no, err := pathNo(r, "transfer_no")
	if err != nil {
		httpx.Fail(w, r, notFound(err, "转账记录不存在"))
		return
	}
	t, err := h.a.Growth.TransferOf(r.Context(), 0, no)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	items, err := h.innerTransferItems(r, []model.InnerTransfer{*t})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, items[0])
}

// ---------------------------------------------------------------- 用户组购买

// GET /group-plans：每个商户组一行（含未设置售卖的组）。
func (h *handler) groupPlanList(w http.ResponseWriter, r *http.Request) {
	rows, err := h.a.Growth.GroupPlanRows(r.Context())
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{"items": rows, "open": h.a.Conf.GetBool(r.Context(), sysconf.KeyGroupBuyOpen)})
}

// PUT /group-plans/{id} {buyable, price, duration_days, sort, description}
func (h *handler) groupPlanSave(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var in struct {
		Buyable      bool         `json:"buyable"`
		Price        money.Amount `json:"price"`
		DurationDays int          `json:"duration_days"`
		Sort         int          `json:"sort"`
		Description  string       `json:"description"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	p, err := h.a.Growth.SetGroupPlan(r.Context(), growth.GroupPlanInput{
		GroupID: id, Buyable: in.Buyable, Price: in.Price, DurationDays: in.DurationDays, Sort: in.Sort, Description: in.Description,
	})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actGroupPlan, idStr(id), map[string]any{
		"buyable": p.Buyable, "price": p.Price.String(), "duration_days": p.DurationDays, "sort": p.Sort,
	})
	httpx.OK(w, p)
}

// GET /group-orders：参数 merchant_id、group_id、kind、from、to。
func (h *handler) groupOrderList(w http.ResponseWriter, r *http.Request) {
	f := store.GroupOrderFilter{
		MerchantID: httpx.QueryInt64(r, "merchant_id", 0), GroupID: httpx.QueryInt64(r, "group_id", 0),
		Kind: httpx.QueryInt16Ptr(r, "kind"), Created: httpx.QueryTimeRange(r, "from", "to"),
	}
	p := httpx.ParsePage(r)
	list, total, err := store.GroupOrderList(r.Context(), h.a.Pool, f, p)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	ids := make([]int64, len(list))
	for i, o := range list {
		ids[i] = o.MerchantID
	}
	rf, err := h.loadRefs(r.Context(), ids)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	items := make([]map[string]any, len(list))
	for i, o := range list {
		items[i] = map[string]any{
			"order_no": o.OrderNo, "merchant_id": o.MerchantID, "merchant_name": rf.merchantName(o.MerchantID),
			"kind": o.Kind, "kind_name": model.GroupOrderKindName(o.Kind), "group_id": o.GroupID, "group_name": o.GroupName,
			"from_group_id": o.FromGroupID, "periods": o.Periods, "unit_price": o.UnitPrice, "duration_days": o.DurationDays,
			"credit": o.Credit, "amount": o.Amount, "expire_before": o.ExpireBefore, "expire_after": o.ExpireAfter,
			"created_at": o.CreatedAt,
		}
	}
	httpx.Paged(w, items, total, p)
}

// PUT /merchants/{id}/group-term {expire_at: RFC3339 | null, clear: bool}
// 调整商户当前用户组的到期时间：clear=true 清除到期记录（当前组不再到期）；否则 expire_at 为 null 表示永久。
func (h *handler) groupTermSave(w http.ResponseWriter, r *http.Request) {
	m, err := h.loadMerchant(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var in struct {
		ExpireAt *time.Time `json:"expire_at"`
		Clear    bool       `json:"clear"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	term, err := h.a.Growth.SetGroupTerm(r.Context(), m.ID, in.ExpireAt, in.Clear)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actGroupTerm, idStr(m.ID), map[string]any{"group_id": m.GroupID, "expire_at": in.ExpireAt, "clear": in.Clear})
	httpx.OK(w, map[string]any{"group_term": term})
}

// ---------------------------------------------------------------- 保证金

// GET /deposits：参数 merchant_id、only_held（只看已缴 > 0）、only_owing（只看未缴足）。只列出有保证金账户的商户
// （缴过、或单独设置过额度）；没有账户的商户按系统默认额度计算，见 GET /merchants/{id}/growth。另带 summary。
func (h *handler) depositList(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	f := store.DepositFilter{
		MerchantID: httpx.QueryInt64(r, "merchant_id", 0), OnlyHeld: httpx.QueryBool(r, "only_held", false),
		OnlyOwing: httpx.QueryBool(r, "only_owing", false), Default: h.a.Conf.GetAmount(ctx, sysconf.KeyDepositDefaultRequired),
	}
	p := httpx.ParsePage(r)
	list, total, err := store.DepositList(ctx, h.a.Pool, f, p)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	sum, err := store.DepositSummary(ctx, h.a.Pool)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	ids := make([]int64, len(list))
	for i, d := range list {
		ids[i] = d.MerchantID
	}
	rf, err := h.loadRefs(ctx, ids)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	items := make([]map[string]any, len(list))
	for i := range list {
		d := &list[i]
		v := h.a.Growth.DepositViewOf(ctx, d)
		items[i] = map[string]any{
			"merchant_id": d.MerchantID, "merchant_name": rf.merchantName(d.MerchantID), "required": v.Required,
			"custom": v.Custom, "balance": v.Balance, "shortfall": v.Shortfall, "updated_at": d.UpdatedAt,
		}
	}
	pagedWith(w, items, total, p, map[string]any{"summary": sum, "default_required": f.Default})
}

// GET /deposit-records：参数 merchant_id、biz_type、trade_no、from、to（未指定 merchant_id 时默认最近 30 天）。
func (h *handler) depositRecordList(w http.ResponseWriter, r *http.Request) {
	f := store.DepositRecordFilter{
		MerchantID: httpx.QueryInt64(r, "merchant_id", 0), BizType: httpx.QueryString(r, "biz_type"),
		TradeNo: httpx.QueryString(r, "trade_no"), Created: httpx.QueryTimeRange(r, "from", "to"),
	}
	if f.MerchantID == 0 && f.TradeNo == "" {
		f.Created = h.defaultRange(f.Created, 30)
	}
	p := httpx.ParsePage(r)
	list, total, err := store.DepositRecordList(r.Context(), h.a.Pool, f, p)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	ids := make([]int64, len(list))
	for i, d := range list {
		ids[i] = d.MerchantID
	}
	rf, err := h.loadRefs(r.Context(), ids)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	items := make([]map[string]any, len(list))
	for i, d := range list {
		items[i] = map[string]any{
			"id": d.ID, "merchant_id": d.MerchantID, "merchant_name": rf.merchantName(d.MerchantID), "direction": d.Direction,
			"amount": d.Amount, "balance_before": d.BalanceBefore, "balance_after": d.BalanceAfter, "biz_type": d.BizType,
			"biz_type_text": model.DepositBizName(d.BizType), "trade_no": d.TradeNo, "remark": d.Remark, "operator": d.Operator,
			"created_at": d.CreatedAt,
		}
	}
	httpx.Paged(w, items, total, p)
}

// PUT /deposits/{id}/required {required: "500.00" | null}：null 表示恢复为系统默认额度。
func (h *handler) depositRequiredSave(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var in struct {
		Required *money.Amount `json:"required"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	v, err := h.a.Growth.SetDepositRequired(r.Context(), id, in.Required)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var req any
	if in.Required != nil {
		req = in.Required.String()
	}
	h.audit(r, actDepositRequired, idStr(id), map[string]any{"required": req})
	httpx.OK(w, v)
}

// POST /deposits/{id}/refund|offset|penalty {amount, reason, keep_required, request_id}
func (h *handler) depositOp(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	op := chi.URLParam(r, "op")
	var in struct {
		Amount       money.Amount `json:"amount"`
		Reason       string       `json:"reason"`
		KeepRequired bool         `json:"keep_required"`
		RequestID    string       `json:"request_id"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	rec, err := h.a.Growth.DepositOp(r.Context(), growth.DepositOpInput{
		MerchantID: id, Op: op, Amount: in.Amount, Reason: in.Reason, Operator: me(r).Name,
		KeepRequired: in.KeepRequired, RequestID: strings.TrimSpace(in.RequestID),
	})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actDepositPrefix+op, idStr(id), map[string]any{
		"amount": rec.Amount.String(), "reason": rec.Remark, "record_id": rec.ID, "trade_no": rec.TradeNo,
		"balance_after": rec.BalanceAfter.String(), "keep_required": in.KeepRequired,
	})
	v, err := h.a.Growth.Deposit(r.Context(), id)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{"record": rec, "deposit": v})
}

// ---------------------------------------------------------------- 邀请返利

// GET /invites：邀请关系。参数 inviter_id、invitee_id。
func (h *handler) inviteRelationList(w http.ResponseWriter, r *http.Request) {
	f := store.InviteeFilter{InviterID: httpx.QueryInt64(r, "inviter_id", 0), InviteeID: httpx.QueryInt64(r, "invitee_id", 0)}
	p := httpx.ParsePage(r)
	rows, total, err := store.InviteeList(r.Context(), h.a.Pool, f, p)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	ids := make([]int64, 0, 2*len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID, row.ParentID)
	}
	rf, err := h.loadRefs(r.Context(), ids)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	items := make([]map[string]any, len(rows))
	for i, row := range rows {
		items[i] = map[string]any{
			"invitee_id": row.ID, "invitee_name": rf.merchantName(row.ID), "inviter_id": row.ParentID,
			"inviter_name": rf.merchantName(row.ParentID), "status": row.Status, "registered_at": row.CreatedAt,
			"source": row.Source, "source_name": model.InviteSourceName(row.Source), "bound_at": row.BoundAt,
			"rebate_total": row.RebateTotal,
		}
	}
	httpx.Paged(w, items, total, p)
}

// PUT /merchants/{id}/inviter {inviter_id}：调整邀请人（0 = 解除）。拒绝自邀与成环。
func (h *handler) inviterSave(w http.ResponseWriter, r *http.Request) {
	m, err := h.loadMerchant(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var in struct {
		InviterID int64 `json:"inviter_id"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if err := h.a.Growth.SetInviter(r.Context(), m.ID, in.InviterID); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actInviteRelation, idStr(m.ID), map[string]any{"from": m.ParentID, "to": in.InviterID})
	httpx.OK(w, map[string]any{"invitee_id": m.ID, "inviter_id": in.InviterID})
}

func (h *handler) rebateFilter(r *http.Request) store.InviteRebateFilter {
	return store.InviteRebateFilter{
		InviterID: httpx.QueryInt64(r, "inviter_id", 0), InviteeID: httpx.QueryInt64(r, "invitee_id", 0),
		Kind: httpx.QueryInt16Ptr(r, "kind"), Status: httpx.QueryInt16Ptr(r, "status"), TradeNo: httpx.QueryString(r, "trade_no"),
		Created: httpx.QueryTimeRange(r, "from", "to"),
	}
}

// GET /invite-rebates：参数 inviter_id、invitee_id、kind、status、trade_no、from、to。另带 summary（待入账 / 已入账净额）。
func (h *handler) rebateList(w http.ResponseWriter, r *http.Request) {
	f := h.rebateFilter(r)
	p := httpx.ParsePage(r)
	list, total, err := store.InviteRebateList(r.Context(), h.a.Pool, f, p)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	sum, err := store.InviteRebateSum(r.Context(), h.a.Pool, f)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	ids := make([]int64, 0, 2*len(list))
	for _, rb := range list {
		ids = append(ids, rb.InviterID, rb.InviteeID)
	}
	rf, err := h.loadRefs(r.Context(), ids)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	items := make([]map[string]any, len(list))
	for i := range list {
		items[i] = rebateItem(&list[i], rf)
	}
	pagedWith(w, items, total, p, map[string]any{"summary": sum})
}

func rebateItem(rb *model.InviteRebate, rf *refs) map[string]any {
	out := map[string]any{
		"id": rb.ID, "inviter_id": rb.InviterID, "invitee_id": rb.InviteeID, "kind": rb.Kind, "kind_name": model.RebateKindName(rb.Kind),
		"trade_no": rb.TradeNo, "order_amount": rb.OrderAmount, "base_amount": rb.BaseAmount, "rate_bp": rb.RateBP,
		"amount": rb.Amount, "refunded_base": rb.RefundedBase, "reversed": rb.Reversed, "reversed_applied": rb.ReversedApplied,
		"net": rb.Net(), "status": rb.Status, "status_name": model.RebateStatusName(rb.Status), "settle_at": rb.SettleAt,
		"settled_at": rb.SettledAt, "remark": rb.Remark, "created_at": rb.CreatedAt,
	}
	if rf != nil {
		out["inviter_name"], out["invitee_name"] = rf.merchantName(rb.InviterID), rf.merchantName(rb.InviteeID)
	}
	return out
}

// POST /invite-rebates/{id}/cancel {reason}：取消一条待入账的返利。
func (h *handler) rebateCancel(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var in struct {
		Reason string `json:"reason"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	rb, err := h.a.Growth.CancelRebate(r.Context(), id, in.Reason)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actRebateCancel, idStr(id), map[string]any{"reason": strings.TrimSpace(in.Reason), "amount": rb.Amount.String(), "trade_no": rb.TradeNo})
	httpx.OK(w, rebateItem(rb, nil))
}

// ---------------------------------------------------------------- 实名认证

// realnameItem 组装实名申请（证件号只有遮挡值）。
func realnameItem(a *model.RealnameApplication, rf *refs) map[string]any {
	if a == nil {
		return nil
	}
	out := map[string]any{
		"id": a.ID, "merchant_id": a.MerchantID, "kind": a.Kind, "kind_name": model.RealnameKindName(a.Kind), "name": a.Name,
		"id_type": a.IDType, "id_no_mask": a.IDNoMask, "corp_name": a.CorpName, "corp_no_mask": a.CorpNoMask,
		"status": a.Status, "status_name": model.RealnameStatusName(a.Status), "reason": a.Reason, "reviewer": a.Reviewer,
		"reviewed_at": a.ReviewedAt, "created_at": a.CreatedAt,
	}
	if rf != nil {
		out["merchant_name"] = rf.merchantName(a.MerchantID)
	}
	return out
}

// GET /realname：参数 merchant_id、status、kind、keyword（姓名 / 企业名）、from、to。另带 status_counts（长度 5）。
func (h *handler) realnameList(w http.ResponseWriter, r *http.Request) {
	f := store.RealnameFilter{
		MerchantID: httpx.QueryInt64(r, "merchant_id", 0), Status: httpx.QueryInt16Ptr(r, "status"), Kind: httpx.QueryInt16Ptr(r, "kind"),
		Keyword: httpx.QueryString(r, "keyword"), Created: httpx.QueryTimeRange(r, "from", "to"),
	}
	p := httpx.ParsePage(r)
	list, total, err := store.RealnameList(r.Context(), h.a.Pool, f, p)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	counts, err := store.RealnameStatusCounts(r.Context(), h.a.Pool)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	ids := make([]int64, len(list))
	for i, a := range list {
		ids[i] = a.MerchantID
	}
	rf, err := h.loadRefs(r.Context(), ids)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	items := make([]map[string]any, len(list))
	for i := range list {
		items[i] = realnameItem(&list[i], rf)
	}
	pagedWith(w, items, total, p, map[string]any{"status_counts": statusCounts(counts, 5)})
}

// GET /realname/{id}：申请详情，另带 same_id_others（同一证件号已通过实名的其它商户数）。
func (h *handler) realnameDetail(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	d, err := h.a.Growth.RealnameDetail(r.Context(), id)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	rf, err := h.loadRefs(r.Context(), []int64{d.App.MerchantID})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	out := realnameItem(d.App, rf)
	out["same_id_others"] = d.SameIDOthers
	httpx.OK(w, out)
}

// POST /realname/{id}/reveal {password}：查看完整证件号（二次验证当前管理员的登录密码，逐次审计）。
func (h *handler) realnameReveal(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var in struct {
		Password string `json:"password"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if _, err := h.verifyMyPassword(r, in.Password); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	idNo, corpNo, err := h.a.Growth.RevealRealname(r.Context(), id)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actRealnameReveal, idStr(id), nil)
	httpx.OK(w, map[string]any{"id_no": idNo, "corp_no": corpNo})
}

// POST /realname/{id}/approve
func (h *handler) realnameApprove(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	a, err := h.a.Growth.ApproveRealname(r.Context(), id, me(r).Name)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actRealnameApprove, idStr(id), map[string]any{"merchant_id": a.MerchantID, "kind": a.Kind})
	httpx.OK(w, realnameItem(a, nil))
}

// POST /realname/{id}/reject {reason}
func (h *handler) realnameReject(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var in struct {
		Reason string `json:"reason"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	a, err := h.a.Growth.RejectRealname(r.Context(), id, in.Reason, me(r).Name)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actRealnameReject, idStr(id), map[string]any{"merchant_id": a.MerchantID, "reason": a.Reason})
	httpx.OK(w, realnameItem(a, nil))
}

type reasonReq struct {
	Reason string `json:"reason"`
}

// POST /merchants/{id}/realname/revoke {reason}：撤销商户当前生效的实名（含豁免）。
func (h *handler) realnameRevoke(w http.ResponseWriter, r *http.Request) {
	m, err := h.loadMerchant(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var in reasonReq
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if err := h.a.Growth.RevokeRealname(r.Context(), m.ID, in.Reason, me(r).Name); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actRealnameRevoke, idStr(m.ID), map[string]any{"reason": strings.TrimSpace(in.Reason)})
	httpx.OK(w, nil)
}

// POST /merchants/{id}/realname/exempt {reason}：豁免实名要求（写入一条「后台豁免」的已通过记录）。
func (h *handler) realnameExempt(w http.ResponseWriter, r *http.Request) {
	m, err := h.loadMerchant(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var in reasonReq
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	a, err := h.a.Growth.ExemptRealname(r.Context(), m.ID, in.Reason, me(r).Name)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actRealnameExempt, idStr(m.ID), map[string]any{"reason": a.Reason})
	httpx.OK(w, realnameItem(a, nil))
}
