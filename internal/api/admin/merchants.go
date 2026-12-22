package admin

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/app"
	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/secret"
	"github.com/nodeloc/goepay/internal/service/account"
	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/service/ledger"
	"github.com/nodeloc/goepay/internal/service/stats"
	"github.com/nodeloc/goepay/internal/sign"
	"github.com/nodeloc/goepay/internal/store"
)

// 商户相关的审计动作名。
const (
	actMerchantCreate      = "merchant.create"
	actMerchantUpdate      = "merchant.update"
	actMerchantPassword    = "merchant.password.admin_reset"
	actMerchantKeyReset    = "merchant.key.admin_reset"
	actMerchantPublicKey   = "merchant.public_key.admin_update"
	actMerchantBalance     = "merchant.balance.adjust"
	actMerchantUnlock      = "merchant.unlock"
	actMerchantKick        = "merchant.kick"
	actMerchantTOTPReset   = "merchant.totp.admin_reset"
	actMerchantImpersonate = "merchant.impersonate"
)

// maxAdjustAmount 是单次余额调整的上限（1000 万元），防止手误多打几个零。
const maxAdjustAmount money.Amount = 10_000_000_00

// optional 区分 JSON 字段的三种状态：未出现 / null（或空串）/ 有值。用于可清空的字段（如单笔限额）。
type optional[T any] struct {
	Set  bool
	Null bool
	Val  T
}

func (o *optional[T]) UnmarshalJSON(b []byte) error {
	o.Set = true
	if t := bytes.TrimSpace(b); bytes.Equal(t, []byte("null")) || bytes.Equal(t, []byte(`""`)) {
		o.Null = true
		return nil
	}
	return json.Unmarshal(b, &o.Val)
}

// ptr 返回可直接写入数据库的值：null → nil。
func (o optional[T]) ptr() *T {
	if o.Null {
		return nil
	}
	v := o.Val
	return &v
}

// merchantItem 是商户列表 / 详情里的一行（不含密钥、口令哈希）。
type merchantItem struct {
	model.Merchant
	Name        string `json:"name"`
	GroupName   string `json:"group_name"`
	StatusText  string `json:"status_text"`
	HasPassword bool   `json:"has_password"`
	HasKey      bool   `json:"has_key"`
}

func toMerchantItem(m *model.Merchant, groups map[int64]string) merchantItem {
	return merchantItem{
		Merchant: *m, Name: stats.MerchantLabel(m), GroupName: groups[m.GroupID], StatusText: model.MerchantStatusName(m.Status),
		HasPassword: m.PasswordHash != "", HasKey: m.APIKey != "",
	}
}

func (h *handler) groupNames(r *http.Request) (map[int64]string, error) {
	groups, err := store.GroupList(r.Context(), h.a.Pool)
	if err != nil {
		return nil, err
	}
	out := make(map[int64]string, len(groups))
	for _, g := range groups {
		out[g.ID] = g.Name
	}
	return out, nil
}

// merchantFilterOf 解析商户列表 / 导出共用的过滤参数。
func merchantFilterOf(r *http.Request) store.MerchantFilter {
	return store.MerchantFilter{
		ID: httpx.QueryInt64(r, "id", 0), GroupID: httpx.QueryInt64Ptr(r, "group_id"), ParentID: httpx.QueryInt64Ptr(r, "parent_id"),
		Status: httpx.QueryInt16Ptr(r, "status"), Keyword: httpx.QueryString(r, "keyword"),
		Created: httpx.QueryTimeRange(r, "from", "to"), Sort: httpx.QueryString(r, "sort"),
	}
}

// GET /merchants
// 另带 status_counts：全表按状态计数（下标即状态值：0 已封禁 1 正常 2 待审核），供页签角标。
func (h *handler) merchantList(w http.ResponseWriter, r *http.Request) {
	f := merchantFilterOf(r)
	p := httpx.ParsePage(r)
	list, total, err := store.MerchantList(r.Context(), h.a.Pool, f, p)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	groups, err := h.groupNames(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	items := make([]merchantItem, 0, len(list))
	for i := range list {
		items = append(items, toMerchantItem(&list[i], groups))
	}
	sum, err := store.MerchantSummary(r.Context(), h.a.Pool)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	counts, err := store.CountBy(r.Context(), h.a.Pool, "merchants", "status")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	pagedWith(w, items, total, p, map[string]any{"summary": sum, "status_counts": statusCounts(counts, 3)})
}

// merchantInput 是新增 / 编辑商户的入参；nil 字段表示不修改（新增时取默认值）。
type merchantInput struct {
	Email           *string                `json:"email"`
	Phone           *string                `json:"phone"`
	Password        *string                `json:"password"` // 仅新增时使用；编辑请用「重置登录密码」
	GroupID         *int64                 `json:"group_id"`
	QQ              *string                `json:"qq"`
	SiteURL         *string                `json:"site_url"`
	KeyType         *int16                 `json:"key_type"`
	SettleType      *int16                 `json:"settle_type"`
	SettleAccount   *string                `json:"settle_account"`
	SettleName      *string                `json:"settle_name"`
	Status          *int16                 `json:"status"`
	PayStatus       *int16                 `json:"pay_status"`
	SettleStatus    *int16                 `json:"settle_status"`
	RefundEnabled   *bool                  `json:"refund_enabled"`
	TransferEnabled *bool                  `json:"transfer_enabled"`
	KeyLogin        *bool                  `json:"key_login"`
	FeeMode         *int16                 `json:"fee_mode"`
	PayMin          optional[money.Amount] `json:"pay_min"`
	PayMax          optional[money.Amount] `json:"pay_max"`
	Remark          *string                `json:"remark"`
	// AdminPassword 是当前管理员本人的登录密码：修改「商户安全设置」类字段（见 securityFields）时必填。
	AdminPassword string `json:"admin_password"`
}

// fields 校验入参并转成要写入的列。cur 为 nil 表示新增。
func (in *merchantInput) fields(h *handler, r *http.Request, cur *model.Merchant) (store.Fields, error) {
	f := store.Fields{}
	var v httpx.Validator
	if in.Email != nil {
		if e := strings.TrimSpace(*in.Email); e == "" {
			f["email"] = nil
		} else {
			norm, err := account.NormalizeEmail(e)
			if err != nil {
				return nil, err
			}
			f["email"] = norm
		}
	}
	if in.Phone != nil {
		if p := strings.TrimSpace(*in.Phone); p == "" {
			f["phone"] = nil
		} else {
			norm, err := account.NormalizePhone(p)
			if err != nil {
				return nil, err
			}
			f["phone"] = norm
		}
	}
	if in.GroupID != nil {
		if _, err := store.GroupGet(r.Context(), h.a.Pool, *in.GroupID); err != nil {
			return nil, notFound(err, "商户组不存在")
		}
		f["group_id"] = *in.GroupID
	}
	str := func(col, label string, p *string, max int) {
		if p != nil {
			s := strings.TrimSpace(*p)
			v.MaxLen(label, s, max)
			f[col] = s
		}
	}
	str("qq", "QQ", in.QQ, 20)
	str("site_url", "网站地址", in.SiteURL, 255)
	str("settle_account", "结算账号", in.SettleAccount, 128)
	str("settle_name", "结算姓名", in.SettleName, 64)
	str("remark", "备注", in.Remark, 500)
	if in.KeyType != nil {
		v.In("签名方式", *in.KeyType, model.KeyTypeAny, model.KeyTypeRSAOnly)
		if *in.KeyType == model.KeyTypeRSAOnly && (cur == nil || cur.PublicKey == "") {
			v.Check(false, "商户尚未配置 RSA 公钥，不能设为「仅 RSA」")
		}
		f["key_type"] = *in.KeyType
	}
	if in.SettleType != nil {
		v.Check(model.ValidSettleType(*in.SettleType), "结算方式不正确")
		f["settle_type"] = *in.SettleType
	}
	if in.Status != nil {
		v.In("商户状态", *in.Status, model.MerchantBanned, model.MerchantNormal, model.MerchantPending)
		f["status"] = *in.Status
	}
	if in.PayStatus != nil {
		v.Check(validStatus(*in.PayStatus), "支付权限取值不正确")
		f["pay_status"] = *in.PayStatus
	}
	if in.SettleStatus != nil {
		v.Check(validStatus(*in.SettleStatus), "结算权限取值不正确")
		f["settle_status"] = *in.SettleStatus
	}
	if in.FeeMode != nil {
		v.In("手续费承担方", *in.FeeMode, model.FeeModeMerchant, model.FeeModeBuyer)
		f["fee_mode"] = *in.FeeMode
	}
	if in.RefundEnabled != nil {
		f["refund_enabled"] = *in.RefundEnabled
	}
	if in.TransferEnabled != nil {
		f["transfer_enabled"] = *in.TransferEnabled
	}
	if in.KeyLogin != nil {
		f["key_login"] = *in.KeyLogin
	}
	if in.PayMin.Set {
		v.Check(in.PayMin.Null || in.PayMin.Val >= 0, "单笔最小金额不能为负数")
		f["pay_min"] = in.PayMin.ptr()
	}
	if in.PayMax.Set {
		v.Check(in.PayMax.Null || in.PayMax.Val >= 0, "单笔最大金额不能为负数")
		f["pay_max"] = in.PayMax.ptr()
	}
	if in.PayMin.Set && in.PayMax.Set && !in.PayMin.Null && !in.PayMax.Null {
		v.Check(in.PayMax.Val == 0 || in.PayMin.Val <= in.PayMax.Val, "单笔最小金额不能大于最大金额")
	}
	return f, v.Err()
}

func uniqueErr(err error, msg string) error {
	if db.IsUniqueViolation(err) {
		return model.Conflict("%s", msg)
	}
	return err
}

// POST /merchants
// 新增商户并生成 API 密钥；密钥明文只在本次响应里返回一次。
func (h *handler) merchantCreate(w http.ResponseWriter, r *http.Request) {
	var in merchantInput
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	f, err := in.fields(h, r, nil)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	changed := securityChanges(f, nil)
	if len(changed) > 0 {
		if err := h.requireMerchantSecurity(r, in.AdminPassword); err != nil {
			httpx.Fail(w, r, err)
			return
		}
	}
	m := &model.Merchant{
		KeyType: model.KeyTypeAny, Status: model.MerchantNormal, PayStatus: model.StatusOn, SettleStatus: model.StatusOn,
		SettleType: model.SettleAlipay, RefundEnabled: true,
	}
	if in.Password != nil && *in.Password != "" {
		if err := auth.ValidatePassword(*in.Password); err != nil {
			httpx.Fail(w, r, err)
			return
		}
		if m.PasswordHash, err = auth.HashPassword(*in.Password); err != nil {
			httpx.Fail(w, r, err)
			return
		}
	}
	key, err := account.GenerateAPIKey()
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if m.APIKey, err = h.a.Secret.Seal(key); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	applyMerchantFields(m, f)
	if err := store.MerchantInsert(r.Context(), h.a.Pool, m); err != nil {
		httpx.Fail(w, r, uniqueErr(err, "邮箱或手机号已被其它商户使用"))
		return
	}
	detail := map[string]any{"group_id": m.GroupID, "email": m.Email, "phone": m.Phone}
	if len(changed) > 0 {
		detail["security_fields"] = changed
	}
	h.audit(r, actMerchantCreate, idStr(m.ID), detail)
	if m.TransferEnabled {
		h.securityAlert(r, "开启商户代付（新建商户）", m.ID, "新商户创建时即开启了代付 API")
	}
	groups, _ := h.groupNames(r)
	w.Header().Set("Cache-Control", "no-store")
	httpx.OK(w, map[string]any{"merchant": toMerchantItem(m, groups), "api_key": key})
}

// applyMerchantFields 把已校验的列值写进新建的商户结构体。
func applyMerchantFields(m *model.Merchant, f store.Fields) {
	for k, val := range f {
		switch k {
		case "email":
			if s, ok := val.(string); ok {
				m.Email = &s
			}
		case "phone":
			if s, ok := val.(string); ok {
				m.Phone = &s
			}
		case "group_id":
			m.GroupID = val.(int64)
		case "qq":
			m.QQ = val.(string)
		case "site_url":
			m.SiteURL = val.(string)
		case "settle_account":
			m.SettleAccount = val.(string)
		case "settle_name":
			m.SettleName = val.(string)
		case "remark":
			m.Remark = val.(string)
		case "key_type":
			m.KeyType = val.(int16)
		case "settle_type":
			m.SettleType = val.(int16)
		case "status":
			m.Status = val.(int16)
		case "pay_status":
			m.PayStatus = val.(int16)
		case "settle_status":
			m.SettleStatus = val.(int16)
		case "fee_mode":
			m.FeeMode = val.(int16)
		case "refund_enabled":
			m.RefundEnabled = val.(bool)
		case "transfer_enabled":
			m.TransferEnabled = val.(bool)
		case "key_login":
			m.KeyLogin = val.(bool)
		case "pay_min":
			m.PayMin, _ = val.(*money.Amount)
		case "pay_max":
			m.PayMax, _ = val.(*money.Amount)
		}
	}
}

// loadMerchant 按路径参数 id 读取商户。
func (h *handler) loadMerchant(r *http.Request) (*model.Merchant, error) {
	id, err := pathInt64(r, "id")
	if err != nil {
		return nil, err
	}
	m, err := store.MerchantGet(r.Context(), h.a.Pool, id)
	if err != nil {
		return nil, notFound(err, "商户不存在")
	}
	return m, nil
}

// PUT /merchants/{id}
func (h *handler) merchantUpdate(w http.ResponseWriter, r *http.Request) {
	cur, err := h.loadMerchant(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var in merchantInput
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if in.Password != nil {
		httpx.Fail(w, r, model.BadRequest("修改登录密码请使用「重置登录密码」"))
		return
	}
	f, err := in.fields(h, r, cur)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if len(f) == 0 {
		httpx.Fail(w, r, model.BadRequest("没有要修改的内容"))
		return
	}
	changed := securityChanges(f, cur)
	if len(changed) > 0 {
		if err := h.requireMerchantSecurity(r, in.AdminPassword); err != nil {
			httpx.Fail(w, r, err)
			return
		}
	}
	keys := make([]string, 0, len(f))
	for k := range f {
		keys = append(keys, k)
	}
	detail := map[string]any{"fields": keys}
	if st, ok := f["status"]; ok {
		detail["status"] = st
	}
	if g, ok := f["group_id"]; ok {
		detail["group_id"] = g
	}
	// 结算信息决定钱打到哪里：审计里记下新旧值（打码），事后能核对是否被人改走
	settleAudit := func(col string, old string) {
		if nv, ok := f[col].(string); ok && nv != old {
			detail[col] = map[string]string{"old": secret.Mask(old, 3), "new": secret.Mask(nv, 3)}
		}
	}
	settleAudit("settle_account", cur.SettleAccount)
	settleAudit("settle_name", cur.SettleName)
	if st, ok := f["settle_type"].(int16); ok && st != cur.SettleType {
		detail["settle_type"] = map[string]int16{"old": cur.SettleType, "new": st}
	}
	// 登录邮箱 / 手机号是找回密码、验证码登录的凭据：同样记下打码后的新旧值
	identityChanged := false
	for _, col := range []struct {
		name string
		old  *string
	}{{"email", cur.Email}, {"phone", cur.Phone}} {
		if slices.Contains(changed, col.name) {
			nv, _ := f[col.name].(string)
			detail[col.name] = map[string]string{"old": secret.Mask(strOr(col.old), 3), "new": secret.Mask(nv, 3)}
			identityChanged = true
		}
	}
	if kt, ok := f["key_type"].(int16); ok && kt != cur.KeyType {
		detail["key_type"] = map[string]int16{"old": cur.KeyType, "new": kt}
	}
	if len(changed) > 0 {
		detail["security_fields"] = changed
	}
	// 改动与审计同一事务：审计写不进去，商户资料也不会被改
	err = db.InTx(r.Context(), h.a.Pool, func(tx pgx.Tx) error {
		if _, err := store.MerchantUpdate(r.Context(), tx, cur.ID, f); err != nil {
			return uniqueErr(err, "邮箱或手机号已被其它商户使用")
		}
		return h.auditTx(r, tx, actMerchantUpdate, idStr(cur.ID), detail)
	})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.a.Trade.InvalidateMerchant(r.Context(), cur.ID)
	// 封禁商户、或由管理员改了登录邮箱 / 手机号：立即下线其全部会话
	// （失败要让操作者知道：改动已生效，但旧会话可能还能用）
	banned := false
	if st, ok := f["status"].(int16); ok {
		banned = st == model.MerchantBanned && cur.Status != model.MerchantBanned
	}
	if banned || identityChanged {
		if _, err := h.a.Auth.RevokeAll(r.Context(), auth.KindMerchant, cur.ID); err != nil {
			h.audit(r, actMerchantUpdate, idStr(cur.ID), map[string]any{"fields": keys, "revoke_failed": true})
			if banned {
				httpx.Fail(w, r, fmt.Errorf("admin: 商户已封禁，但下线其会话失败：%w", err))
			} else {
				httpx.Fail(w, r, fmt.Errorf("admin: 商户登录邮箱 / 手机号已修改，但下线其会话失败：%w", err))
			}
			return
		}
	}
	if on, ok := f["transfer_enabled"].(bool); ok && on && !cur.TransferEnabled {
		h.securityAlert(r, "开启商户代付", cur.ID, "商户的代付 API 已开启，可用签名请求从商户余额向外付款")
	}
	if identityChanged {
		h.securityAlert(r, "修改商户登录邮箱 / 手机号", cur.ID, "管理员修改了商户的登录邮箱或手机号（可用于找回密码、验证码登录），该商户的全部会话已下线")
	}
	m, err := store.MerchantGet(r.Context(), h.a.Pool, cur.ID)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	groups, _ := h.groupNames(r)
	httpx.OK(w, toMerchantItem(m, groups))
}

// GET /merchants/{id}
func (h *handler) merchantDetail(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	m, err := h.loadMerchant(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	groups, err := h.groupNames(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	st, err := h.a.Stats.MerchantStats(ctx, m.ID)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	recent, err := h.a.Stats.RecentOrders(ctx, m.ID, 10)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	domains, err := store.DomainsOfMerchant(ctx, h.a.Pool, m.ID)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	pending, err := store.SettlementSumByStatus(ctx, h.a.Pool, m.ID, model.SettlePending)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	out := map[string]any{
		"merchant": toMerchantItem(m, groups), "api_key_masked": h.a.Account.MaskedAPIKey(m),
		"stats": st, "recent_orders": recent, "domains": orEmpty(domains), "pending_settle": pending,
		"pay_code_url": h.a.Trade.PayCodeURL(ctx, m.ID),
	}
	// 资金流水与登录日志分别受各自的权限点控制
	if me(r).HasPerms(model.PermMerchantBalance) {
		records, _, err := store.BalanceRecordList(ctx, h.a.Pool, store.BalanceRecordFilter{MerchantID: m.ID}, store.Page{Page: 1, Size: 10})
		if err != nil {
			httpx.Fail(w, r, err)
			return
		}
		out["balance_records"] = orEmpty(records)
	}
	actor := int16(model.ActorMerchant)
	logs, _, err := store.AuditList(ctx, h.a.Pool, store.AuditFilter{ActorType: &actor, ActorID: m.ID, Action: "login%"}, store.Page{Page: 1, Size: 10})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	out["login_logs"] = orEmpty(logs)
	if sessions, err := h.a.Auth.ListSessions(ctx, auth.KindMerchant, m.ID, ""); err == nil {
		out["session_count"] = len(sessions)
	}
	httpx.OK(w, out)
}

func orEmpty[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// GET /merchants/{id}/logs?kind=login|all
func (h *handler) merchantLogs(w http.ResponseWriter, r *http.Request) {
	m, err := h.loadMerchant(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	actor := int16(model.ActorMerchant)
	f := store.AuditFilter{ActorType: &actor, ActorID: m.ID}
	if httpx.QueryString(r, "kind") != "all" {
		f.Action = "login%"
	}
	p := httpx.ParsePage(r)
	items, total, err := store.AuditList(r.Context(), h.a.Pool, f, p)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.Paged(w, items, total, p)
}

// randomPassword 生成 14 位随机口令（去掉了易混淆字符）。
func randomPassword() (string, error) {
	const alphabet = "abcdefghjkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	buf := make([]byte, 14)
	out := make([]byte, 0, 14)
	for len(out) < 14 {
		if _, err := rand.Read(buf); err != nil {
			return "", err
		}
		for _, b := range buf {
			// 拒绝采样，避免取模偏差
			if int(b) < 256-256%len(alphabet) && len(out) < 14 {
				out = append(out, alphabet[int(b)%len(alphabet)])
			}
		}
	}
	return string(out), nil
}

// unlockMerchant 解除商户各登录方式上的失败锁定。
func (h *handler) unlockMerchant(r *http.Request, m *model.Merchant) {
	accounts := []string{"pid:" + idStr(m.ID), "reauth:" + idStr(m.ID)}
	if m.Email != nil && *m.Email != "" {
		accounts = append(accounts, strings.ToLower(*m.Email))
	}
	if m.Phone != nil && *m.Phone != "" {
		accounts = append(accounts, *m.Phone)
	}
	for _, acct := range accounts {
		if err := h.a.Auth.Unlock(r.Context(), auth.KindMerchant, acct); err != nil {
			h.a.Logger.WarnContext(r.Context(), "admin: 解除商户登录锁定失败", "merchant_id", m.ID, "err", err)
		}
	}
}

// ---------------------------------------------------------------- 商户安全设置（merchant.security）

// securityFields 是属于「商户安全设置」的列：修改它们需要 merchant.security 权限，并再次输入本人登录密码。
// 登录邮箱 / 手机号是找回密码与验证码登录的凭据（改成自己的就能走公开的找回密码流程接管商户），
// 签名方式决定接口认哪种签名（从「仅 RSA」降回「不限」等于重新允许 MD5 密钥签名）；
// 代付开关与密钥登录直接决定「谁能动商户的钱 / 登录商户后台」，结算账户决定钱打到哪里。
var securityFields = []string{"email", "phone", "key_type", "transfer_enabled", "key_login", "settle_type", "settle_account", "settle_name"}

// strOr 取可空字符串列的值，NULL 视为空串。
func strOr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// securityChanges 返回 f 中实际改变了的安全字段。cur 为 nil 表示新建商户：只有打开代付 / 密钥登录算数
// （新商户的邮箱、手机号、结算信息由管理员代填属于正常业务，不存在「接管已有商户」的问题）。
func securityChanges(f store.Fields, cur *model.Merchant) []string {
	var out []string
	for _, col := range securityFields {
		v, ok := f[col]
		if !ok {
			continue
		}
		var changed bool
		if cur == nil {
			b, isBool := v.(bool)
			changed = isBool && b
		} else {
			switch col {
			case "email":
				nv, _ := v.(string)                                // 清空时 v 为 nil
				changed = !strings.EqualFold(nv, strOr(cur.Email)) // 只是大小写规整不算修改
			case "phone":
				nv, _ := v.(string)
				changed = nv != strOr(cur.Phone)
			case "key_type":
				changed = v.(int16) != cur.KeyType
			case "transfer_enabled":
				changed = v.(bool) != cur.TransferEnabled
			case "key_login":
				changed = v.(bool) != cur.KeyLogin
			case "settle_type":
				changed = v.(int16) != cur.SettleType
			case "settle_account":
				changed = v.(string) != cur.SettleAccount
			case "settle_name":
				changed = v.(string) != cur.SettleName
			}
		}
		if changed {
			out = append(out, col)
		}
	}
	return out
}

// requireMerchantSecurity 要求当前管理员拥有 merchant.security 权限，并再次校验其登录密码。
func (h *handler) requireMerchantSecurity(r *http.Request, password string) error {
	if !me(r).HasPerms(model.PermMerchantSecurity) {
		return model.Forbidden("修改登录邮箱 / 手机号、签名方式、代付开关、密钥登录或结算账户需要「商户安全设置」权限")
	}
	_, err := h.verifyMyPassword(r, password)
	return err
}

// reauthBody 读取请求体里的 admin_password（可以没有请求体）并二次验证本人登录密码。
func (h *handler) reauthBody(r *http.Request) error {
	var in struct {
		AdminPassword string `json:"admin_password"`
	}
	if err := bindOptional(r, &in); err != nil {
		return err
	}
	_, err := h.verifyMyPassword(r, in.AdminPassword)
	return err
}

// securityAlert 登记一条「安全告警」管理员通知（只是通知，不影响本次操作）。
func (h *handler) securityAlert(r *http.Request, action string, merchantID int64, detail string) {
	h.a.SecurityAlert(r.Context(), app.SecurityNotice{
		Action: action, Target: "商户 " + idStr(merchantID), Operator: me(r).Name, IP: httpx.ClientIP(r), Detail: detail,
	})
}

// POST /merchants/{id}/reset-password {password?, admin_password}
// 不传 password 时生成随机口令并在响应里返回一次。重置后商户的全部会话失效。
func (h *handler) merchantResetPassword(w http.ResponseWriter, r *http.Request) {
	m, err := h.loadMerchant(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var in struct {
		Password      string `json:"password"`
		AdminPassword string `json:"admin_password"`
	}
	if err := bindOptional(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if _, err := h.verifyMyPassword(r, in.AdminPassword); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	generated := in.Password == ""
	if generated {
		if in.Password, err = randomPassword(); err != nil {
			httpx.Fail(w, r, err)
			return
		}
	} else if err := auth.ValidatePassword(in.Password); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	hash, err := auth.HashPassword(in.Password)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if _, err := store.MerchantUpdate(r.Context(), h.a.Pool, m.ID, store.Fields{"password_hash": hash}); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if _, err := h.a.Auth.RevokeAll(r.Context(), auth.KindMerchant, m.ID); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.unlockMerchant(r, m)
	h.audit(r, actMerchantPassword, idStr(m.ID), map[string]any{"generated": generated})
	out := map[string]any{"generated": generated}
	if generated {
		out["password"] = in.Password
		w.Header().Set("Cache-Control", "no-store")
	}
	httpx.OK(w, out)
}

// POST /merchants/{id}/reset-key {admin_password}
// 重置 API 密钥：新密钥明文只在本次响应里返回一次；旧密钥立即失效。
func (h *handler) merchantResetKey(w http.ResponseWriter, r *http.Request) {
	m, err := h.loadMerchant(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if err := h.reauthBody(r); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	key, err := account.GenerateAPIKey()
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	sealed, err := h.a.Secret.Seal(key)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if _, err := store.MerchantUpdate(r.Context(), h.a.Pool, m.ID, store.Fields{"api_key": sealed}); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.a.Trade.InvalidateMerchant(r.Context(), m.ID)
	// 用旧密钥登录的会话一并失效。吊销失败时密钥已经更换，仍把新密钥返回（否则商户无法再用接口），
	// 但在审计与响应里标明，提示操作者再「强制下线」一次
	revokeFailed := false
	if _, err := h.a.Auth.RevokeAll(r.Context(), auth.KindMerchant, m.ID); err != nil {
		h.a.Logger.ErrorContext(r.Context(), "admin: 重置密钥后吊销会话失败", "merchant_id", m.ID, "err", err)
		revokeFailed = true
	}
	h.audit(r, actMerchantKeyReset, idStr(m.ID), map[string]any{"revoke_failed": revokeFailed})
	w.Header().Set("Cache-Control", "no-store")
	httpx.OK(w, map[string]any{"api_key": key, "revoke_failed": revokeFailed})
}

// PUT /merchants/{id}/public-key {public_key, admin_password}
// 设置 / 清除商户 RSA 公钥（PEM 或 Base64）。签名方式为「仅 RSA」时不能清除。
func (h *handler) merchantSetPublicKey(w http.ResponseWriter, r *http.Request) {
	m, err := h.loadMerchant(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var in struct {
		PublicKey     string `json:"public_key"`
		AdminPassword string `json:"admin_password"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if _, err := h.verifyMyPassword(r, in.AdminPassword); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	pk := strings.TrimSpace(in.PublicKey)
	if len(pk) > 8192 {
		httpx.Fail(w, r, model.BadRequest("公钥内容过长"))
		return
	}
	norm := ""
	if pk != "" {
		if norm, err = sign.NormalizePublicKey(pk); err != nil {
			switch {
			case errors.Is(err, sign.ErrWeakKey):
				httpx.Fail(w, r, model.BadRequest("RSA 公钥长度不足，至少需要 2048 位"))
				return
			case errors.Is(err, sign.ErrKeyTooLarge):
				httpx.Fail(w, r, model.BadRequest("RSA 公钥长度不能超过 4096 位"))
				return
			case errors.Is(err, sign.ErrKeyExponent):
				httpx.Fail(w, r, model.BadRequest("RSA 公钥的公开指数必须是 65537"))
				return
			}
			httpx.Fail(w, r, model.BadRequest("不是合法的 RSA 公钥，请粘贴 PEM 或 Base64 格式的公钥"))
			return
		}
	} else if m.KeyType == model.KeyTypeRSAOnly {
		httpx.Fail(w, r, model.Rejected("该商户的签名方式为「仅 RSA」，不能清除公钥"))
		return
	}
	if _, err := store.MerchantUpdate(r.Context(), h.a.Pool, m.ID, store.Fields{"public_key": norm}); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.a.Trade.InvalidateMerchant(r.Context(), m.ID)
	h.audit(r, actMerchantPublicKey, idStr(m.ID), map[string]any{"cleared": norm == "", "had_key": m.PublicKey != ""})
	if norm != "" && norm != m.PublicKey {
		h.securityAlert(r, "设置商户 RSA 公钥", m.ID, "配置公钥后，持有对应私钥的人可以用 RSA 签名调用该商户的全部 API（含代付）")
	}
	httpx.OK(w, map[string]any{"public_key": norm})
}

// POST /merchants/{id}/balance {direction, amount, remark, allow_negative?, request_id?}
// 调整商户余额：经账本记一笔「后台调账」流水，并写审计日志（含调整前后余额）。
// request_id 是幂等键（前端打开调账弹窗时生成，超时重试沿用）：同一 request_id 只调一次，
// 重复提交返回首次的结果并带 duplicate=true；不传时不做幂等（兼容旧调用方）。
func (h *handler) merchantAdjustBalance(w http.ResponseWriter, r *http.Request) {
	m, err := h.loadMerchant(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var in struct {
		Direction     int16        `json:"direction"` // 1 增加 2 扣减
		Amount        money.Amount `json:"amount"`
		Remark        string       `json:"remark"`
		AllowNegative bool         `json:"allow_negative"` // 扣减时允许把余额扣成负数
		RequestID     string       `json:"request_id"`     // 幂等键
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	in.Remark = strings.TrimSpace(in.Remark)
	var v httpx.Validator
	v.In("调整方向", in.Direction, model.DirIncome, model.DirExpense).
		Check(in.Amount > 0, "调整金额必须大于 0").
		Check(in.Amount <= maxAdjustAmount, "单次调整金额不能超过 "+maxAdjustAmount.String()+" 元").
		Required("调整原因", in.Remark).MaxLen("调整原因", in.Remark, 200)
	in.RequestID = strings.TrimSpace(in.RequestID)
	v.MaxLen("请求号", in.RequestID, 64)
	if err := v.Err(); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	operator := me(r).Name
	rec, dup, err := h.a.Ledger.Adjust(r.Context(), in.RequestID, operator, ledger.ChangeInput{
		MerchantID: m.ID, Direction: in.Direction, Amount: in.Amount, BizType: model.BalAdjust,
		Remark: in.Remark + "（操作人：" + operator + "）", AllowNegative: in.Direction == model.DirExpense && in.AllowNegative,
	})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if !dup {
		h.audit(r, actMerchantBalance, idStr(m.ID), map[string]any{
			"direction": in.Direction, "amount": in.Amount.String(), "remark": in.Remark, "record_id": rec.ID,
			"balance_before": rec.BalanceBefore.String(), "balance_after": rec.BalanceAfter.String(), "allow_negative": in.AllowNegative,
			"request_id": in.RequestID,
		})
	}
	httpx.OK(w, map[string]any{"record": rec, "balance": rec.BalanceAfter, "duplicate": dup})
}

// POST /merchants/{id}/unlock
func (h *handler) merchantUnlock(w http.ResponseWriter, r *http.Request) {
	m, err := h.loadMerchant(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.unlockMerchant(r, m)
	h.audit(r, actMerchantUnlock, idStr(m.ID), nil)
	httpx.OK(w, nil)
}

// POST /merchants/{id}/kick
func (h *handler) merchantKick(w http.ResponseWriter, r *http.Request) {
	m, err := h.loadMerchant(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	n, err := h.a.Auth.RevokeAll(r.Context(), auth.KindMerchant, m.ID)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actMerchantKick, idStr(m.ID), map[string]any{"sessions": n})
	httpx.OK(w, map[string]any{"revoked": n})
}

// POST /merchants/{id}/reset-totp {admin_password}
// 关闭商户的二次验证（商户丢失验证器时使用）。
func (h *handler) merchantResetTOTP(w http.ResponseWriter, r *http.Request) {
	m, err := h.loadMerchant(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if err := h.reauthBody(r); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if _, err := store.MerchantUpdate(r.Context(), h.a.Pool, m.ID, store.Fields{"totp_secret": nil, "totp_enabled": false}); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	// 关闭二次验证后注销该商户的全部会话：之后的登录不再需要动态码，已有会话不能继续沿用。
	// 吊销失败要让操作者知道（审计里标明并返回错误），而不是静默
	n, err := h.a.Auth.RevokeAll(r.Context(), auth.KindMerchant, m.ID)
	if err != nil {
		h.audit(r, actMerchantTOTPReset, idStr(m.ID), map[string]any{"was_enabled": m.TOTPEnabled, "revoke_failed": true})
		httpx.Fail(w, r, fmt.Errorf("admin: 已关闭商户二次验证，但下线其会话失败：%w", err))
		return
	}
	h.audit(r, actMerchantTOTPReset, idStr(m.ID), map[string]any{"was_enabled": m.TOTPEnabled, "sessions_revoked": n})
	httpx.OK(w, map[string]any{"totp_enabled": false})
}

// POST /merchants/{id}/impersonate {password}
// 以商户身份登录商户中心（排查问题用）：仅超级管理员，需二次验证本人登录密码，写强审计。
// 会话 30 分钟无操作或满 1 小时失效，管理员被停用、降权或改密后立即失效；期间的审计都标明该管理员。
// 成功后在浏览器里种下商户会话 Cookie，前端跳转到返回的 redirect。
func (h *handler) merchantImpersonate(w http.ResponseWriter, r *http.Request) {
	m, err := h.loadMerchant(r)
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
	if m.Status != model.MerchantNormal {
		httpx.Fail(w, r, model.Rejected("商户状态不是「正常」，无法登录商户中心"))
		return
	}
	admin := me(r)
	token, _, err := h.a.Auth.CreateSession(r.Context(), auth.Session{
		Kind: auth.KindMerchant, SubjectID: m.ID, Name: account.DisplayName(m), IP: httpx.ClientIP(r), UA: r.UserAgent(),
		Impersonator: &auth.Impersonator{AdminID: admin.SubjectID, Name: admin.Name, Ver: admin.Ver},
	})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actMerchantImpersonate, idStr(m.ID), map[string]any{"admin": admin.Name})
	// 在商户自己的日志里也留一条，商户能看到这次登录来自管理员
	h.a.Auth.AuditAs(r.Context(), model.ActorMerchant, m.ID, httpx.ClientIP(r), auth.ActionLogin, idStr(m.ID), map[string]any{"via": "admin_impersonate", "admin_id": admin.SubjectID})
	h.a.Auth.SetCookie(w, auth.KindMerchant, token)
	httpx.OK(w, map[string]any{"redirect": "/merchant/"})
}
