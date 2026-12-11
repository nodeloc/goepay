package admin

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/payout"
	"github.com/nodeloc/goepay/internal/store"
)

// 商户组与资金明细相关的审计动作名。
const (
	actGroupCreate = "group.create"
	actGroupUpdate = "group.update"
	actGroupDelete = "group.delete"
	actGroupRules  = "group.rules.update"
)

type groupItem struct {
	model.MerchantGroup
	MerchantCount int64 `json:"merchant_count"`
	IsDefault     bool  `json:"is_default"`
}

// GET /groups
func (h *handler) groupList(w http.ResponseWriter, r *http.Request) {
	groups, err := store.GroupList(r.Context(), h.a.Pool)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	counts, err := store.CountBy(r.Context(), h.a.Pool, "merchants", "group_id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	items := make([]groupItem, 0, len(groups))
	for _, g := range groups {
		items = append(items, groupItem{MerchantGroup: g, MerchantCount: counts[g.ID], IsDefault: g.ID == 0})
	}
	httpx.OK(w, map[string]any{"items": items})
}

// ruleItem 是商户组的一条支付规则，带关联名称；没有落库记录的支付方式以「自动」补齐。
type ruleItem struct {
	PayTypeID   int       `json:"pay_type_id"`
	PayTypeName string    `json:"pay_type_name"`
	PayTypeShow string    `json:"pay_type_show_name"`
	Mode        int16     `json:"mode"`
	ModeText    string    `json:"mode_text"`
	ChannelID   *int64    `json:"channel_id"`
	ChannelName string    `json:"channel_name"`
	RollID      *int64    `json:"roll_id"`
	RollName    string    `json:"roll_name"`
	RateBP      *money.BP `json:"rate_bp"` // null = 使用通道费率
	Explicit    bool      `json:"explicit"`
}

func (h *handler) groupRules(r *http.Request, groupID int64) ([]ruleItem, error) {
	ctx := r.Context()
	rules, err := store.GroupRulesList(ctx, h.a.Pool, groupID)
	if err != nil {
		return nil, err
	}
	rf, err := h.loadRefs(ctx, nil)
	if err != nil {
		return nil, err
	}
	rolls, err := store.RollsAll(ctx, h.a.Pool)
	if err != nil {
		return nil, err
	}
	rollNames := make(map[int64]string, len(rolls))
	for _, ro := range rolls {
		rollNames[ro.ID] = ro.Name
	}
	byType := make(map[int]model.GroupPayRule, len(rules))
	for _, ru := range rules {
		byType[ru.PayTypeID] = ru
	}
	pts, err := store.PayTypeList(ctx, h.a.Pool, false)
	if err != nil {
		return nil, err
	}
	out := make([]ruleItem, 0, len(pts))
	for _, pt := range pts {
		it := ruleItem{PayTypeID: pt.ID, PayTypeName: pt.Name, PayTypeShow: pt.ShowName, Mode: model.RuleAuto}
		if ru, ok := byType[pt.ID]; ok {
			it.Mode, it.ChannelID, it.RollID, it.RateBP, it.Explicit = ru.Mode, ru.ChannelID, ru.RollID, ru.RateBP, true
			if ru.ChannelID != nil {
				it.ChannelName = rf.channelName(*ru.ChannelID)
			}
			if ru.RollID != nil {
				it.RollName = rollNames[*ru.RollID]
			}
		}
		it.ModeText = model.RuleModeName(it.Mode)
		out = append(out, it)
	}
	return out, nil
}

func (h *handler) loadGroup(r *http.Request) (*model.MerchantGroup, error) {
	id, err := pathInt64(r, "id")
	if err != nil {
		return nil, err
	}
	g, err := store.GroupGet(r.Context(), h.a.Pool, id)
	if err != nil {
		return nil, notFound(err, "商户组不存在")
	}
	return g, nil
}

// GET /groups/{id}
func (h *handler) groupDetail(w http.ResponseWriter, r *http.Request) {
	g, err := h.loadGroup(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	rules, err := h.groupRules(r, g.ID)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{"group": groupItem{MerchantGroup: *g, IsDefault: g.ID == 0}, "rules": rules})
}

// groupInput 是新增 / 编辑商户组的入参。settings 为组级配置覆盖（JSON 对象），识别的键见 payout.GroupSettings：
// settle_rate_bp / settle_fee_min / settle_fee_max / settle_min_amount / transfer_rate_bp / transfer_fee_min。
type groupInput struct {
	Name     *string         `json:"name"`
	Remark   *string         `json:"remark"`
	Sort     *int            `json:"sort"`
	Settings json.RawMessage `json:"settings"`
}

func (in *groupInput) fields(create bool) (store.Fields, error) {
	f := store.Fields{}
	var v httpx.Validator
	if in.Name != nil || create {
		name := ""
		if in.Name != nil {
			name = strings.TrimSpace(*in.Name)
		}
		v.Required("组名称", name).MaxLen("组名称", name, 64)
		f["name"] = name
	}
	if in.Remark != nil {
		s := strings.TrimSpace(*in.Remark)
		v.MaxLen("备注", s, 200)
		f["remark"] = s
	}
	if in.Sort != nil {
		f["sort"] = *in.Sort
	}
	if len(in.Settings) > 0 && string(in.Settings) != "null" {
		var obj map[string]any
		if len(in.Settings) > 4096 || json.Unmarshal(in.Settings, &obj) != nil {
			return nil, model.BadRequest("组设置必须是 JSON 对象")
		}
		// 空串的键视为「沿用系统设置」，不落库
		for k, val := range obj {
			if s, ok := val.(string); ok && strings.TrimSpace(s) == "" || val == nil {
				delete(obj, k)
			}
		}
		clean, err := json.Marshal(obj)
		if err != nil {
			return nil, err
		}
		gs, err := payout.ParseGroupSettings(clean)
		if err != nil {
			return nil, model.BadRequest("组设置里的金额或费率格式不正确")
		}
		for _, bp := range []*money.BP{gs.SettleRateBP, gs.TransferRateBP} {
			v.Check(bp == nil || (*bp >= 0 && *bp <= money.FullBP), "费率应在 0 ~ 100% 之间")
		}
		for _, a := range []*money.Amount{gs.SettleFeeMin, gs.SettleFeeMax, gs.SettleMinAmount, gs.TransferFeeMin} {
			v.Check(a == nil || *a >= 0, "金额不能为负数")
		}
		f["settings"] = string(clean)
	}
	return f, v.Err()
}

// POST /groups
func (h *handler) groupCreate(w http.ResponseWriter, r *http.Request) {
	var in groupInput
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	f, err := in.fields(true)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	g := &model.MerchantGroup{Name: f["name"].(string)}
	if s, ok := f["remark"].(string); ok {
		g.Remark = s
	}
	if n, ok := f["sort"].(int); ok {
		g.Sort = n
	}
	if s, ok := f["settings"].(string); ok {
		g.Settings = json.RawMessage(s)
	}
	if err := store.GroupInsert(r.Context(), h.a.Pool, g); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actGroupCreate, idStr(g.ID), map[string]any{"name": g.Name})
	httpx.OK(w, groupItem{MerchantGroup: *g})
}

// PUT /groups/{id}
func (h *handler) groupUpdate(w http.ResponseWriter, r *http.Request) {
	g, err := h.loadGroup(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var in groupInput
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	f, err := in.fields(false)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if len(f) == 0 {
		httpx.Fail(w, r, model.BadRequest("没有要修改的内容"))
		return
	}
	if _, err := store.GroupUpdate(r.Context(), h.a.Pool, g.ID, f); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.a.Trade.InvalidateGroupRules(r.Context())
	h.audit(r, actGroupUpdate, idStr(g.ID), map[string]any{"settings_changed": f["settings"] != nil})
	g, err = store.GroupGet(r.Context(), h.a.Pool, g.ID)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, groupItem{MerchantGroup: *g, IsDefault: g.ID == 0})
}

// DELETE /groups/{id}
func (h *handler) groupDelete(w http.ResponseWriter, r *http.Request) {
	g, err := h.loadGroup(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if g.ID == 0 {
		httpx.Fail(w, r, model.Rejected("默认组不能删除"))
		return
	}
	if _, err := store.GroupDelete(r.Context(), h.a.Pool, g.ID); err != nil {
		if db.IsForeignKeyViolation(err) {
			httpx.Fail(w, r, model.Rejected("该组下还有商户，请先把商户移到其它组"))
			return
		}
		httpx.Fail(w, r, err)
		return
	}
	h.a.Trade.InvalidateGroupRules(r.Context())
	h.audit(r, actGroupDelete, idStr(g.ID), map[string]any{"name": g.Name})
	httpx.OK(w, nil)
}

// PUT /groups/{id}/rules {rules:[{pay_type_id, mode, channel_id?, roll_id?, rate_bp?}]}
// 整体替换该组的支付规则：未出现在 rules 里的支付方式恢复为「自动 + 通道费率」。
func (h *handler) groupSetRules(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	g, err := h.loadGroup(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var in struct {
		Rules []struct {
			PayTypeID int                `json:"pay_type_id"`
			Mode      int16              `json:"mode"`
			ChannelID *int64             `json:"channel_id"`
			RollID    *int64             `json:"roll_id"`
			RateBP    optional[money.BP] `json:"rate_bp"`
		} `json:"rules"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	rf, err := h.loadRefs(ctx, nil)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	rolls, err := store.RollsAll(ctx, h.a.Pool)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	rollByID := make(map[int64]model.ChannelRoll, len(rolls))
	for _, ro := range rolls {
		rollByID[ro.ID] = ro
	}
	seen := map[int]bool{}
	rules := make([]model.GroupPayRule, 0, len(in.Rules))
	for _, x := range in.Rules {
		pt, ok := rf.payTypes[x.PayTypeID]
		if !ok {
			httpx.Fail(w, r, model.BadRequest("支付方式 %d 不存在", x.PayTypeID))
			return
		}
		if seen[x.PayTypeID] {
			httpx.Fail(w, r, model.BadRequest("支付方式「%s」出现了多次", pt.ShowName))
			return
		}
		seen[x.PayTypeID] = true
		ru := model.GroupPayRule{GroupID: g.ID, PayTypeID: x.PayTypeID, Mode: x.Mode}
		switch x.Mode {
		case model.RuleOff, model.RuleAuto:
		case model.RuleChannel:
			if x.ChannelID == nil {
				httpx.Fail(w, r, model.BadRequest("「%s」选择了指定通道，但没有选通道", pt.ShowName))
				return
			}
			c, ok := rf.channels[*x.ChannelID]
			if !ok || c.PayTypeID != x.PayTypeID {
				httpx.Fail(w, r, model.BadRequest("「%s」指定的通道不存在或不属于该支付方式", pt.ShowName))
				return
			}
			ru.ChannelID = x.ChannelID
		case model.RuleRoll:
			if x.RollID == nil {
				httpx.Fail(w, r, model.BadRequest("「%s」选择了轮询组，但没有选轮询组", pt.ShowName))
				return
			}
			ro, ok := rollByID[*x.RollID]
			if !ok || ro.PayTypeID != x.PayTypeID {
				httpx.Fail(w, r, model.BadRequest("「%s」指定的轮询组不存在或不属于该支付方式", pt.ShowName))
				return
			}
			ru.RollID = x.RollID
		default:
			httpx.Fail(w, r, model.BadRequest("「%s」的规则类型不正确", pt.ShowName))
			return
		}
		if x.RateBP.Set && !x.RateBP.Null {
			if x.RateBP.Val < 0 || x.RateBP.Val > money.FullBP {
				httpx.Fail(w, r, model.BadRequest("「%s」的分成比例应在 0 ~ 100%% 之间", pt.ShowName))
				return
			}
			ru.RateBP = x.RateBP.ptr()
		}
		rules = append(rules, ru)
	}
	err = db.InTx(ctx, h.a.Pool, func(tx pgx.Tx) error {
		old, err := store.GroupRulesList(ctx, tx, g.ID)
		if err != nil {
			return err
		}
		for _, o := range old {
			if !seen[o.PayTypeID] {
				if _, err := store.GroupRuleDelete(ctx, tx, g.ID, o.PayTypeID); err != nil {
					return err
				}
			}
		}
		for i := range rules {
			if err := store.GroupRuleUpsert(ctx, tx, &rules[i]); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.a.Trade.InvalidateGroupRules(ctx)
	h.audit(r, actGroupRules, idStr(g.ID), map[string]any{"rules": rules})
	out, err := h.groupRules(r, g.ID)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{"rules": out})
}

// ---------------------------------------------------------------- 资金明细

type balanceItem struct {
	model.BalanceRecord
	BizTypeText  string `json:"biz_type_text"`
	MerchantName string `json:"merchant_name"`
}

func balanceFilter(r *http.Request) store.BalanceRecordFilter {
	dir := httpx.QueryInt(r, "direction", 0)
	return store.BalanceRecordFilter{
		MerchantID: httpx.QueryInt64(r, "merchant_id", 0), TradeNo: httpx.QueryString(r, "trade_no"),
		BizType: httpx.QueryString(r, "biz_type"), Direction: int16(dir), Created: httpx.QueryTimeRange(r, "from", "to"),
	}
}

// GET /balance-records
func (h *handler) balanceList(w http.ResponseWriter, r *http.Request) {
	f := balanceFilter(r)
	if f.MerchantID == 0 && f.TradeNo == "" {
		f.Created = h.defaultRange(f.Created, 7)
	}
	p := httpx.ParsePage(r)
	list, total, err := store.BalanceRecordList(r.Context(), h.a.Pool, f, p)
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
	items := make([]balanceItem, 0, len(list))
	for i := range list {
		items = append(items, balanceItem{BalanceRecord: list[i], BizTypeText: model.BalanceBizName(list[i].BizType), MerchantName: rf.merchantName(list[i].MerchantID)})
	}
	extra := map[string]any{}
	// 指定了商户时附带区间内的收支合计
	if f.MerchantID != 0 {
		sums, err := store.BalanceRecordSum(r.Context(), h.a.Pool, f.MerchantID, f.Created)
		if err != nil {
			httpx.Fail(w, r, err)
			return
		}
		extra["summary"] = sums
	}
	pagedWith(w, items, total, p, extra)
}

// GET /balance-records/export
func (h *handler) balanceExport(w http.ResponseWriter, r *http.Request) {
	f := balanceFilter(r)
	if f.MerchantID == 0 && f.TradeNo == "" {
		f.Created = h.defaultRange(f.Created, 7)
	}
	h.audit(r, "balance.export", idStr(f.MerchantID), map[string]any{"from": timeOrNil(f.Created.From), "to": timeOrNil(f.Created.To)})
	c := newCSV(w, exportName("balance-records", h.a.Now()), []string{
		"流水号", "商户号", "方向", "金额", "变更前余额", "变更后余额", "业务类型", "关联单号", "备注", "时间",
	})
	err := store.BalanceRecordEach(r.Context(), h.a.Pool, f, maxExportRows, func(b *model.BalanceRecord) error {
		return c.row(idStr(b.ID), idStr(b.MerchantID), model.DirectionName(b.Direction), b.Amount.String(),
			b.BalanceBefore.String(), b.BalanceAfter.String(), model.BalanceBizName(b.BizType), b.TradeNo, b.Remark, csvTime(b.CreatedAt))
	})
	c.flush()
	if err != nil {
		h.a.Logger.ErrorContext(r.Context(), "admin: 导出资金明细中断", "err", err)
	}
}
