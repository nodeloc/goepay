package admin

import (
	"crypto/rand"
	"net/http"
	"strings"
	"time"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/account"
	"github.com/nodeloc/goepay/internal/service/risk"
	"github.com/nodeloc/goepay/internal/store"
)

// 风控相关的审计动作名。
const (
	actBlacklistAdd    = "blacklist.add"
	actBlacklistRemove = "blacklist.remove"
	actDomainReview    = "domain.review"
	actDomainAdd       = "domain.admin_add"
	actDomainDelete    = "domain.admin_delete"
	actInviteCreate    = "invite.create"
	actInviteDelete    = "invite.delete"
)

// ---------------------------------------------------------------- 黑名单

type blacklistItem struct {
	model.Blacklist
	KindText string `json:"kind_text"`
	Expired  bool   `json:"expired"`
}

// GET /blacklist?kind=&keyword=
func (h *handler) blacklistList(w http.ResponseWriter, r *http.Request) {
	p := httpx.ParsePage(r)
	list, total, err := h.a.Risk.BlacklistList(r.Context(), store.BlacklistFilter{Kind: httpx.QueryInt16Ptr(r, "kind"), Keyword: httpx.QueryString(r, "keyword")}, p)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	now := h.a.Now()
	items := make([]blacklistItem, 0, len(list))
	for _, b := range list {
		items = append(items, blacklistItem{Blacklist: b, KindText: model.BlackKindName(b.Kind), Expired: b.ExpireAt != nil && b.ExpireAt.Before(now)})
	}
	httpx.Paged(w, items, total, p)
}

// POST /blacklist {kind, content, remark?, expire_at?, expire_days?}
// 已存在的条目会被覆盖备注与过期时间。expire_at（RFC3339）与 expire_days 二选一，都不给表示永久。
func (h *handler) blacklistAdd(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Kind       int16      `json:"kind"`
		Content    string     `json:"content"`
		Remark     string     `json:"remark"`
		ExpireAt   *time.Time `json:"expire_at"`
		ExpireDays int        `json:"expire_days"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	in.Content, in.Remark = strings.TrimSpace(in.Content), strings.TrimSpace(in.Remark)
	var v httpx.Validator
	v.In("类型", in.Kind, model.BlackBuyer, model.BlackIP).Required("内容", in.Content).MaxLen("内容", in.Content, 128).
		MaxLen("备注", in.Remark, 200).Check(in.ExpireDays >= 0 && in.ExpireDays <= 3650, "有效天数应在 0 ~ 3650 之间")
	if err := v.Err(); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	expire := in.ExpireAt
	if expire == nil && in.ExpireDays > 0 {
		t := h.a.Now().AddDate(0, 0, in.ExpireDays)
		expire = &t
	}
	if expire != nil && !expire.After(h.a.Now()) {
		httpx.Fail(w, r, model.BadRequest("过期时间必须晚于当前时间"))
		return
	}
	b, err := h.a.Risk.BlacklistAdd(r.Context(), risk.BlacklistInput{Kind: in.Kind, Content: in.Content, Remark: in.Remark, ExpireAt: expire})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actBlacklistAdd, idStr(b.ID), map[string]any{"kind": b.Kind, "content": b.Content, "expire_at": b.ExpireAt})
	httpx.OK(w, blacklistItem{Blacklist: *b, KindText: model.BlackKindName(b.Kind)})
}

// DELETE /blacklist/{id}
func (h *handler) blacklistRemove(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if err := h.a.Risk.BlacklistRemove(r.Context(), id); err != nil {
		httpx.Fail(w, r, notFound(err, "黑名单记录不存在"))
		return
	}
	h.audit(r, actBlacklistRemove, idStr(id), nil)
	httpx.OK(w, nil)
}

// ---------------------------------------------------------------- 风控记录

type riskEventItem struct {
	model.RiskEvent
	KindText     string `json:"kind_text"`
	MerchantName string `json:"merchant_name"`
}

// riskKinds 是风控事件类型及其中文名（按展示顺序）；字典接口与列表共用。
var riskKinds = []enumItem{
	{Value: model.RiskKeyword, Label: "违禁词"}, {Value: model.RiskBlacklist, Label: "黑名单"},
	{Value: model.RiskDomain, Label: "域名未授权"}, {Value: model.RiskRateLimit, Label: "频率限制"},
	{Value: model.RiskNotifyFail, Label: "通知失败"}, {Value: model.RiskAmountMismatch, Label: "金额不符"},
	{Value: model.RiskClosedPaid, Label: "关闭后到账"}, {Value: model.RiskRefundManual, Label: "退款待人工"},
	{Value: model.RiskRebateDebt, Label: "返利欠款"},
}

var riskKindNames = func() map[string]string {
	m := make(map[string]string, len(riskKinds))
	for _, k := range riskKinds {
		m[k.Value.(string)] = k.Label
	}
	return m
}()

// GET /risk-events?merchant_id=&kind=&from=&to=
func (h *handler) riskEventList(w http.ResponseWriter, r *http.Request) {
	f := store.RiskEventFilter{MerchantID: httpx.QueryInt64(r, "merchant_id", 0), Kind: httpx.QueryString(r, "kind"), Created: httpx.QueryTimeRange(r, "from", "to")}
	if f.MerchantID == 0 {
		f.Created = h.defaultRange(f.Created, 30)
	}
	p := httpx.ParsePage(r)
	list, total, err := h.a.Risk.EventList(r.Context(), f, p)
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
	items := make([]riskEventItem, 0, len(list))
	for _, e := range list {
		kind := riskKindNames[e.Kind]
		if kind == "" {
			kind = e.Kind
		}
		items = append(items, riskEventItem{RiskEvent: e, KindText: kind, MerchantName: rf.merchantName(e.MerchantID)})
	}
	httpx.Paged(w, items, total, p)
}

// ---------------------------------------------------------------- 授权域名

type domainItem struct {
	model.MerchantDomain
	StatusText   string `json:"status_text"`
	MerchantName string `json:"merchant_name"`
}

// GET /domains?merchant_id=&status=&keyword=
func (h *handler) domainList(w http.ResponseWriter, r *http.Request) {
	f := store.DomainFilter{MerchantID: httpx.QueryInt64(r, "merchant_id", 0), Status: httpx.QueryInt16Ptr(r, "status"), Keyword: httpx.QueryString(r, "keyword")}
	p := httpx.ParsePage(r)
	list, total, err := store.DomainList(r.Context(), h.a.Pool, f, p)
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
	items := make([]domainItem, 0, len(list))
	for _, d := range list {
		items = append(items, domainItem{MerchantDomain: d, StatusText: model.DomainStatusName(d.Status), MerchantName: rf.merchantName(d.MerchantID)})
	}
	counts, err := store.CountBy(r.Context(), h.a.Pool, "merchant_domains", "status")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	pagedWith(w, items, total, p, map[string]any{"status_counts": statusCounts(counts, 3)})
}

// POST /domains {merchant_id, domain}
// 由管理员直接为商户添加授权域名（状态为已通过）。
func (h *handler) domainAdd(w http.ResponseWriter, r *http.Request) {
	var in struct {
		MerchantID int64  `json:"merchant_id"`
		Domain     string `json:"domain"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	domain, err := account.NormalizeDomain(in.Domain)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if _, err := store.MerchantGet(r.Context(), h.a.Pool, in.MerchantID); err != nil {
		httpx.Fail(w, r, notFound(err, "商户不存在"))
		return
	}
	d := &model.MerchantDomain{MerchantID: in.MerchantID, Domain: domain, Status: model.DomainApproved}
	if err := store.DomainInsert(r.Context(), h.a.Pool, d); err != nil {
		httpx.Fail(w, r, uniqueErr(err, "该商户已登记过这个域名"))
		return
	}
	h.a.Risk.Invalidate(r.Context())
	h.audit(r, actDomainAdd, idStr(d.ID), map[string]any{"merchant_id": d.MerchantID, "domain": d.Domain})
	httpx.OK(w, h.toDomainItem(r, d))
}

// toDomainItem 给单条域名补上状态文案与商户名称（名称解析失败不影响主流程）。
func (h *handler) toDomainItem(r *http.Request, d *model.MerchantDomain) domainItem {
	it := domainItem{MerchantDomain: *d, StatusText: model.DomainStatusName(d.Status)}
	if rf, err := h.loadRefs(r.Context(), []int64{d.MerchantID}); err == nil {
		it.MerchantName = rf.merchantName(d.MerchantID)
	}
	return it
}

// domainReview 返回把域名置为某状态的处理函数。
func (h *handler) domainReview(status int16) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := pathInt64(r, "id")
		if err != nil {
			httpx.Fail(w, r, err)
			return
		}
		d, err := store.DomainGet(r.Context(), h.a.Pool, id)
		if err != nil {
			httpx.Fail(w, r, notFound(err, "域名不存在"))
			return
		}
		if _, err := store.DomainSetStatus(r.Context(), h.a.Pool, id, status); err != nil {
			httpx.Fail(w, r, err)
			return
		}
		h.a.Risk.Invalidate(r.Context())
		h.audit(r, actDomainReview, idStr(id), map[string]any{"merchant_id": d.MerchantID, "domain": d.Domain, "status": status})
		d.Status = status
		httpx.OK(w, h.toDomainItem(r, d))
	}
}

// DELETE /domains/{id}
func (h *handler) domainDelete(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	d, err := store.DomainGet(r.Context(), h.a.Pool, id)
	if err != nil {
		httpx.Fail(w, r, notFound(err, "域名不存在"))
		return
	}
	if _, err := store.DomainDelete(r.Context(), h.a.Pool, id, 0); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.a.Risk.Invalidate(r.Context())
	h.audit(r, actDomainDelete, idStr(id), map[string]any{"merchant_id": d.MerchantID, "domain": d.Domain})
	httpx.OK(w, nil)
}

// ---------------------------------------------------------------- 邀请码

// GET /invite-codes?status=
func (h *handler) inviteList(w http.ResponseWriter, r *http.Request) {
	p := httpx.ParsePage(r)
	list, total, err := store.InviteList(r.Context(), h.a.Pool, httpx.QueryInt16Ptr(r, "status"), p)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	counts, err := store.CountBy(r.Context(), h.a.Pool, "invite_codes", "status")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	pagedWith(w, list, total, p, map[string]any{"status_counts": statusCounts(counts, 2)})
}

// newInviteCode 生成 12 位大写字母数字邀请码（去掉了易混淆字符）。
func newInviteCode() (string, error) {
	const alphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789" // 32 个字符，取模无偏差
	buf := make([]byte, 12)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	for i, b := range buf {
		buf[i] = alphabet[int(b)%len(alphabet)]
	}
	return string(buf), nil
}

// POST /invite-codes {count}
// 批量生成邀请码（一次最多 100 个）。
func (h *handler) inviteCreate(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Count int `json:"count"`
	}
	if err := bindOptional(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if in.Count <= 0 {
		in.Count = 1
	}
	if in.Count > 100 {
		httpx.Fail(w, r, model.BadRequest("一次最多生成 100 个邀请码"))
		return
	}
	out := make([]model.InviteCode, 0, in.Count)
	for len(out) < in.Count {
		code, err := newInviteCode()
		if err != nil {
			httpx.Fail(w, r, err)
			return
		}
		ic, err := store.InviteInsert(r.Context(), h.a.Pool, code)
		if err != nil {
			if db.IsUniqueViolation(err) {
				continue // 极小概率撞码，重新生成
			}
			httpx.Fail(w, r, err)
			return
		}
		out = append(out, *ic)
	}
	h.audit(r, actInviteCreate, "", map[string]any{"count": len(out)})
	httpx.OK(w, map[string]any{"items": out})
}

// DELETE /invite-codes/{id}
func (h *handler) inviteDelete(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	hit, err := store.InviteDelete(r.Context(), h.a.Pool, id)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if !hit {
		httpx.Fail(w, r, model.NotFound("邀请码不存在"))
		return
	}
	h.audit(r, actInviteDelete, idStr(id), nil)
	httpx.OK(w, nil)
}
