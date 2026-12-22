package admin

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/secret"
	"github.com/nodeloc/goepay/internal/service/stats"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/service/trade"
	"github.com/nodeloc/goepay/internal/store"
)

// 通道相关的审计动作名。
const (
	actChannelCreate = "channel.create"
	actChannelUpdate = "channel.update"
	actChannelStatus = "channel.status"
	actChannelCopy   = "channel.copy"
	actChannelDelete = "channel.delete"
	actChannelTest   = "channel.test"
)

// pluginItem 是一个通道插件的描述与能力。
type pluginItem struct {
	channel.Info
	Capabilities channel.Capabilities `json:"capabilities"`
}

func pluginInfo(name string) (pluginItem, bool) {
	p, ok := channel.Get(name)
	if !ok {
		return pluginItem{}, false
	}
	return pluginItem{Info: p.Info(), Capabilities: channel.CapsOf(p)}, true
}

// GET /plugins
func (h *handler) pluginList(w http.ResponseWriter, r *http.Request) {
	infos := channel.All()
	items := make([]pluginItem, 0, len(infos))
	for _, info := range infos {
		if it, ok := pluginInfo(info.Name); ok {
			items = append(items, it)
		}
	}
	httpx.OK(w, map[string]any{"items": items})
}

// channelItem 是通道列表 / 详情里的一行（不含 config）。
type channelItem struct {
	model.Channel
	PayTypeName     string                `json:"pay_type_name"`
	PayTypeShowName string                `json:"pay_type_show_name"`
	PluginTitle     string                `json:"plugin_title"`
	PluginMissing   bool                  `json:"plugin_missing"` // 插件未注册（例如未启用 mock 通道）
	ModeText        string                `json:"mode_text"`
	Capabilities    *channel.Capabilities `json:"capabilities"`
	Today           *stats.Metrics        `json:"today"`           // 今日成交
	Total           *stats.Metrics        `json:"total"`           // 累计成交
	DayUsedAmount   money.Amount          `json:"day_used_amount"` // 今日已用额度（日限额计数）
	DayUsedOrders   int64                 `json:"day_used_orders"`
}

func (h *handler) toChannelItem(ctx context.Context, c *model.Channel, rf *refs, today, total map[int64]stats.Metrics) channelItem {
	it := channelItem{Channel: *c, ModeText: model.ChannelModeName(c.Mode)}
	it.PayTypeName, it.PayTypeShowName = rf.payType(c.PayTypeID)
	if p, ok := pluginInfo(c.Plugin); ok {
		it.PluginTitle, it.Capabilities = p.Title, &p.Capabilities
	} else {
		it.PluginMissing = true
	}
	if m, ok := today[c.ID]; ok {
		it.Today = &m
	} else if today != nil {
		it.Today = &stats.Metrics{SuccessRate: "0.00"}
	}
	if m, ok := total[c.ID]; ok {
		it.Total = &m
	} else if total != nil {
		it.Total = &stats.Metrics{SuccessRate: "0.00"}
	}
	if amount, count, err := h.a.Trade.ChannelDayUsage(ctx, c.ID); err == nil {
		it.DayUsedAmount, it.DayUsedOrders = amount, count
	}
	return it
}

// channelStats 返回各通道的今日与累计成交（累计值缓存 60 秒）。
func (h *handler) channelStats(ctx context.Context) (today, total map[int64]stats.Metrics, err error) {
	day := model.DateOf(h.a.Now())
	conv := func(items []stats.ShareItem) map[int64]stats.Metrics {
		out := make(map[int64]stats.Metrics, len(items))
		for _, it := range items {
			out[it.ID] = it.Metrics
		}
		return out
	}
	t, err := h.a.Stats.Breakdown(ctx, store.StatsFilter{From: day, To: day}, store.StatsDimChannel, 0)
	if err != nil {
		return nil, nil, err
	}
	const key = "admin:channel-total"
	var all []stats.ShareItem
	if ok, cerr := h.a.Cache.GetJSON(ctx, key, &all); cerr != nil || !ok {
		if all, err = h.a.Stats.Breakdown(ctx, store.StatsFilter{}, store.StatsDimChannel, 0); err != nil {
			return nil, nil, err
		}
		_ = h.a.Cache.SetJSON(ctx, key, all, stats.CacheTTL*2)
	}
	return conv(t), conv(all), nil
}

// GET /channels
func (h *handler) channelList(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	f := store.ChannelFilter{
		PayTypeID: httpx.QueryInt(r, "pay_type_id", 0), Plugin: httpx.QueryString(r, "plugin"),
		Status: httpx.QueryInt16Ptr(r, "status"), Mode: httpx.QueryInt16Ptr(r, "mode"),
		Keyword: httpx.QueryString(r, "keyword"), Sort: httpx.QueryString(r, "sort"),
	}
	p := httpx.ParsePage(r)
	list, total, err := store.ChannelList(ctx, h.a.Pool, f, p)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	rf, err := h.loadRefs(ctx, nil)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	today, all, err := h.channelStats(ctx)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	items := make([]channelItem, 0, len(list))
	for i := range list {
		items = append(items, h.toChannelItem(ctx, &list[i], rf, today, all))
	}
	httpx.Paged(w, items, total, p)
}

func (h *handler) loadChannel(r *http.Request) (*model.Channel, error) {
	id, err := pathInt64(r, "id")
	if err != nil {
		return nil, err
	}
	c, err := store.ChannelGet(r.Context(), h.a.Pool, id)
	if err != nil {
		return nil, notFound(err, "通道不存在")
	}
	return c, nil
}

// openConfig 解密通道参数。
func (h *handler) openConfig(c *model.Channel) (map[string]string, error) {
	raw := map[string]any{}
	if err := h.a.Secret.OpenJSON(c.Config, &raw); err != nil {
		h.a.Logger.Error("admin: 通道参数解密失败", "channel_id", c.ID)
		return nil, model.Internal("通道参数无法读取（主密钥可能已更换），请重新填写并保存")
	}
	out := make(map[string]string, len(raw))
	for k, v := range raw {
		switch tv := v.(type) {
		case string:
			out[k] = tv
		case nil:
		default:
			out[k] = fmt.Sprint(tv)
		}
	}
	return out, nil
}

// maskedConfig 返回可以回显的通道参数：密钥类字段置空，另给出掩码与「是否已设置」。
func maskedConfig(info channel.Info, cfg map[string]string) (plain, masked map[string]string, isSet map[string]bool) {
	plain, masked, isSet = map[string]string{}, map[string]string{}, map[string]bool{}
	for _, in := range info.Inputs {
		v := cfg[in.Key]
		isSet[in.Key] = v != ""
		if in.Secret {
			plain[in.Key] = ""
			if v != "" {
				masked[in.Key] = secret.Mask(v, 2)
			}
			continue
		}
		plain[in.Key] = v
	}
	return plain, masked, isSet
}

// writeChannel 输出通道详情（含脱敏后的参数、插件描述、引用情况）。
func (h *handler) writeChannel(w http.ResponseWriter, r *http.Request, c *model.Channel) {
	ctx := r.Context()
	rf, err := h.loadRefs(ctx, nil)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	out := map[string]any{"channel": h.toChannelItem(ctx, c, rf, nil, nil)}
	if p, ok := pluginInfo(c.Plugin); ok {
		out["plugin"] = p
		if p.Info.WebhookByChannel {
			// 只能登记固定 Webhook 地址的上游（Stripe、PayPal）：给出本通道的按通道入口，供复制到上游后台
			out["webhook_url"] = h.a.Trade.ChannelNotifyURL(ctx, c.ID)
		}
		cfg, err := h.openConfig(c)
		if err != nil {
			// 参数读不出来时仍返回通道本身，便于重新填写
			out["config"], out["config_masked"], out["config_set"] = map[string]string{}, map[string]string{}, map[string]bool{}
			out["config_error"] = model.ErrMsg(err, "通道参数无法读取")
		} else {
			out["config"], out["config_masked"], out["config_set"] = maskedConfig(p.Info, cfg)
		}
		// 这些参数（接口地址、验签公钥 / 证书）改动时，已保存的密钥必须在同一次保存里重新填写
		out["trust_inputs"] = trustInputKeys(p.Info.Inputs)
	}
	refsInfo, err := store.ChannelRefsGet(ctx, h.a.Pool, c.ID)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	out["refs"] = refsInfo
	out["in_use"] = refsInfo.InUse()
	w.Header().Set("Cache-Control", "no-store")
	httpx.OK(w, out)
}

// GET /channels/{id}
func (h *handler) channelDetail(w http.ResponseWriter, r *http.Request) {
	c, err := h.loadChannel(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.writeChannel(w, r, c)
}

// channelInput 是新增 / 编辑通道的入参；nil 字段表示不修改。
// config 里密钥类字段留空（或原样提交掩码）表示保持不变——但接口地址、验签公钥 / 证书这类信任类输入
// 发生变化时，已保存的密钥必须在同一次提交里重新填写（见 channel_trust.go）。
type channelInput struct {
	PayTypeID    *int                   `json:"pay_type_id"`
	Plugin       *string                `json:"plugin"`
	Name         *string                `json:"name"`
	Mode         *int16                 `json:"mode"`
	RateBP       *money.BP              `json:"rate_bp"`
	CostBP       *money.BP              `json:"cost_bp"`
	Status       *int16                 `json:"status"`
	AppTypes     *[]string              `json:"app_types"`
	Config       map[string]string      `json:"config"`
	PayMin       optional[money.Amount] `json:"pay_min"`
	PayMax       optional[money.Amount] `json:"pay_max"`
	DayLimit     *money.Amount          `json:"day_limit"`
	DayMaxOrders *int                   `json:"day_max_orders"`
	TimeStart    optional[int16]        `json:"time_start"`
	TimeStop     optional[int16]        `json:"time_stop"`
	WxMPID       optional[int64]        `json:"wx_mp_id"`
	WxMiniID     optional[int64]        `json:"wx_mini_id"`
	// 分账 / 子通道开关：只在新增时生效（编辑请用 PUT /channels/{id}/features）
	channelFeatures
}

// showIfMet 判断表单项的显示条件（形如 "sign_type=1"）在当前参数下是否成立；没有条件视为成立。
func showIfMet(cond string, cfg map[string]string) bool {
	if cond == "" {
		return true
	}
	k, v, ok := strings.Cut(cond, "=")
	if !ok {
		return true
	}
	return cfg[strings.TrimSpace(k)] == strings.TrimSpace(v)
}

// mergeConfig 把提交的参数合并到已有参数上并校验；返回新的参数与发生变化的密钥类字段名。
// 编辑时若信任类输入有变化，已保存的密钥不再默认沿用：当前表单里可见的密钥项必须重新填写（否则报错并列出要填的项），
// 当前不可见（显示条件不成立）的密钥项直接清空，免得它们日后被悄悄带到新的地址上。
func mergeConfig(info channel.Info, old, in map[string]string, create bool) (map[string]string, []string, error) {
	cfg := make(map[string]string, len(info.Inputs))
	var changedSecrets []string
	var trustChanged, reenter []channel.Input
	if !create {
		trustChanged, reenter = secretsToReenter(info.Inputs, storedFromPlain(info.Inputs, old), in)
	}
	for _, def := range info.Inputs {
		cur := old[def.Key]
		v, given := in[def.Key]
		v = strings.TrimSpace(v)
		switch {
		case !given:
			v = cur
			if create && v == "" {
				v = def.Default
			}
		case def.Secret && (v == "" || (cur != "" && v == secret.Mask(cur, 2))):
			v = cur // 密钥类字段留空或原样提交掩码：保持不变
		case def.Secret && v != cur:
			changedSecrets = append(changedSecrets, def.Key)
		}
		if len(v) > 16384 {
			return nil, nil, model.BadRequest("「%s」内容过长", def.Label)
		}
		cfg[def.Key] = v
	}
	if len(reenter) > 0 {
		var visible []channel.Input
		for _, def := range reenter {
			if showIfMet(def.ShowIf, cfg) {
				visible = append(visible, def)
				continue
			}
			cfg[def.Key] = ""
			changedSecrets = append(changedSecrets, def.Key)
		}
		if len(visible) > 0 {
			return nil, nil, reentryError(trustChanged, visible)
		}
	}
	for _, def := range info.Inputs {
		v := cfg[def.Key]
		if !showIfMet(def.ShowIf, cfg) {
			continue
		}
		if def.Required && v == "" {
			return nil, nil, model.BadRequest("请填写「%s」", def.Label)
		}
		if v != "" && (def.Type == channel.InputSelect || def.Type == channel.InputRadio) && len(def.Options) > 0 {
			if !slices.ContainsFunc(def.Options, func(o channel.Option) bool { return o.Value == v }) {
				return nil, nil, model.BadRequest("「%s」的取值不正确", def.Label)
			}
		}
	}
	return cfg, changedSecrets, nil
}

// build 校验入参并得到完整的通道。cur 为 nil 表示新增。返回发生变化的密钥类字段名（写审计用，不含值）。
func (in *channelInput) build(h *handler, r *http.Request, cur *model.Channel) (*model.Channel, []string, error) {
	ctx := r.Context()
	c := &model.Channel{Mode: model.ChannelModePlatform, RateBP: money.FullBP, Status: model.StatusOff}
	if cur != nil {
		cp := *cur
		c = &cp
	}
	var v httpx.Validator
	if cur == nil {
		v.Check(in.PayTypeID != nil, "请选择支付方式").Check(in.Plugin != nil && *in.Plugin != "", "请选择通道插件").Check(in.Name != nil, "请填写通道名称")
		if err := v.Err(); err != nil {
			return nil, nil, err
		}
		c.Plugin = strings.TrimSpace(*in.Plugin)
	} else if in.Plugin != nil && *in.Plugin != cur.Plugin {
		return nil, nil, model.BadRequest("通道插件创建后不能更换，请新建通道")
	}
	p, ok := channel.Get(c.Plugin)
	if !ok {
		return nil, nil, model.BadRequest("通道插件 %s 不存在或未启用", c.Plugin)
	}
	info := p.Info()
	if in.PayTypeID != nil {
		c.PayTypeID = *in.PayTypeID
	}
	pt, err := store.PayTypeGet(ctx, h.a.Pool, c.PayTypeID)
	if err != nil {
		return nil, nil, notFound(err, "支付方式不存在")
	}
	if !slices.Contains(info.PayTypes, pt.Name) {
		return nil, nil, model.BadRequest("插件「%s」不支持支付方式「%s」", info.Title, pt.ShowName)
	}
	if in.Name != nil {
		c.Name = strings.TrimSpace(*in.Name)
	}
	v.Required("通道名称", c.Name).MaxLen("通道名称", c.Name, 64)
	if in.Mode != nil {
		c.Mode = *in.Mode
	}
	v.In("资金模式", c.Mode, model.ChannelModePlatform, model.ChannelModeDirect)
	if in.RateBP != nil {
		c.RateBP = *in.RateBP
	}
	if in.CostBP != nil {
		c.CostBP = *in.CostBP
	}
	v.Check(c.RateBP >= 0 && c.RateBP <= money.FullBP, "分成比例应在 0 ~ 100% 之间")
	v.Check(c.CostBP >= 0 && c.CostBP <= money.FullBP, "通道成本应在 0 ~ 100% 之间")
	if in.Status != nil {
		c.Status = *in.Status
	}
	v.Check(validStatus(c.Status), "通道状态取值不正确")
	if in.AppTypes != nil {
		c.AppTypes = []string{}
		for _, at := range *in.AppTypes {
			if !slices.ContainsFunc(info.AppTypes, func(o channel.Option) bool { return o.Value == at }) {
				return nil, nil, model.BadRequest("插件「%s」没有子产品 %s", info.Title, at)
			}
			if !slices.Contains(c.AppTypes, at) {
				c.AppTypes = append(c.AppTypes, at)
			}
		}
	}
	if c.AppTypes == nil {
		c.AppTypes = []string{}
	}
	if in.PayMin.Set {
		c.PayMin = in.PayMin.ptr()
	}
	if in.PayMax.Set {
		c.PayMax = in.PayMax.ptr()
	}
	v.Check(c.PayMin == nil || *c.PayMin >= 0, "单笔最小金额不能为负数")
	v.Check(c.PayMax == nil || *c.PayMax >= 0, "单笔最大金额不能为负数")
	v.Check(c.PayMin == nil || c.PayMax == nil || *c.PayMax == 0 || *c.PayMin <= *c.PayMax, "单笔最小金额不能大于最大金额")
	if in.DayLimit != nil {
		c.DayLimit = *in.DayLimit
	}
	if in.DayMaxOrders != nil {
		c.DayMaxOrders = *in.DayMaxOrders
	}
	v.Check(c.DayLimit >= 0, "单日限额不能为负数").Check(c.DayMaxOrders >= 0, "单日笔数上限不能为负数")
	if in.TimeStart.Set {
		c.TimeStart = in.TimeStart.ptr()
	}
	if in.TimeStop.Set {
		c.TimeStop = in.TimeStop.ptr()
	}
	for _, t := range []*int16{c.TimeStart, c.TimeStop} {
		v.Check(t == nil || (*t >= 0 && *t <= 23), "可用时段应为 0 ~ 23 点")
	}
	v.Check((c.TimeStart == nil) == (c.TimeStop == nil), "可用时段的开始与结束需要同时填写")
	for _, bind := range []struct {
		opt  optional[int64]
		dst  **int64
		kind int16
		name string
	}{{in.WxMPID, &c.WxMPID, model.WxKindMP, "公众号"}, {in.WxMiniID, &c.WxMiniID, model.WxKindMini, "小程序"}} {
		if !bind.opt.Set {
			continue
		}
		if bind.opt.Null || bind.opt.Val == 0 {
			*bind.dst = nil
			continue
		}
		acc, err := store.WxAccountGet(ctx, h.a.Pool, bind.opt.Val)
		if err != nil || acc.Kind != bind.kind {
			return nil, nil, model.BadRequest("绑定的%s不存在", bind.name)
		}
		*bind.dst = bind.opt.ptr()
	}
	if err := v.Err(); err != nil {
		return nil, nil, err
	}

	// 参数：新增时必须通过必填校验；编辑时只有提交了 config 才合并
	var changed []string
	old := map[string]string{}
	if cur != nil {
		if old, err = h.openConfig(cur); err != nil {
			if in.Config == nil {
				return nil, nil, err
			}
			old = map[string]string{} // 原参数已无法解密：以本次提交为准
		}
	}
	if cur == nil || in.Config != nil {
		cfg, ch, err := mergeConfig(info, old, in.Config, cur == nil)
		if err != nil {
			return nil, nil, err
		}
		if err := checkEndpointValues(info.Inputs, cfg, h.a.Cfg.IsProd()); err != nil {
			return nil, nil, err
		}
		changed = ch
		if c.Config, err = h.a.Secret.SealJSON(cfg); err != nil {
			return nil, nil, err
		}
	}
	return c, changed, nil
}

// POST /channels
func (h *handler) channelCreate(w http.ResponseWriter, r *http.Request) {
	var in channelInput
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	c, _, err := in.build(h, r, nil)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if err := in.check(c); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if err := h.insertChannelWith(r.Context(), c, in.channelFeatures); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.a.Trade.InvalidateChannels(r.Context())
	h.audit(r, actChannelCreate, idStr(c.ID), map[string]any{"name": c.Name, "plugin": c.Plugin, "pay_type_id": c.PayTypeID, "features": featuresAudit(in.channelFeatures)})
	h.writeChannel(w, r, c)
}

// PUT /channels/{id}
func (h *handler) channelUpdate(w http.ResponseWriter, r *http.Request) {
	cur, err := h.loadChannel(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var in channelInput
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	c, changedSecrets, err := in.build(h, r, cur)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if cur.Mode == model.ChannelModeDirect && c.Mode != model.ChannelModeDirect {
		// 进件得到的子通道由上游直接结算给商户：改成平台代收后，同一笔钱还会再计入商户余额
		used, err := store.ChannelUsedByApplyments(r.Context(), h.a.Pool, cur.ID)
		if err != nil {
			httpx.Fail(w, r, err)
			return
		}
		if used {
			httpx.Fail(w, r, model.Rejected("该通道已用于商户进件，不能改为「平台代收」：请另建一条平台代收的通道"))
			return
		}
	}
	f := store.Fields{
		"pay_type_id": c.PayTypeID, "name": c.Name, "mode": c.Mode, "rate_bp": c.RateBP, "cost_bp": c.CostBP, "status": c.Status,
		"app_types": c.AppTypes, "pay_min": c.PayMin, "pay_max": c.PayMax, "day_limit": c.DayLimit, "day_max_orders": c.DayMaxOrders,
		"time_start": c.TimeStart, "time_stop": c.TimeStop, "wx_mp_id": c.WxMPID, "wx_mini_id": c.WxMiniID,
	}
	if in.Config != nil {
		f["config"] = c.Config
	}
	if _, err := store.ChannelUpdate(r.Context(), h.a.Pool, cur.ID, f); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.a.Trade.InvalidateChannels(r.Context())
	h.audit(r, actChannelUpdate, idStr(cur.ID), map[string]any{
		"name": c.Name, "status": c.Status, "rate_bp": c.RateBP.String(), "cost_bp": c.CostBP.String(),
		"config_changed": in.Config != nil, "secrets_changed": changedSecrets, // 只记字段名，不记值
	})
	c, err = store.ChannelGet(r.Context(), h.a.Pool, cur.ID)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.writeChannel(w, r, c)
}

// POST /channels/{id}/status {status}
func (h *handler) channelSetStatus(w http.ResponseWriter, r *http.Request) {
	c, err := h.loadChannel(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var in struct {
		Status int16 `json:"status"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if !validStatus(in.Status) {
		httpx.Fail(w, r, model.BadRequest("通道状态取值不正确"))
		return
	}
	if in.Status == model.StatusOn {
		if _, ok := channel.Get(c.Plugin); !ok {
			httpx.Fail(w, r, model.Rejected("通道插件 %s 未启用，不能开启该通道", c.Plugin))
			return
		}
	}
	if _, err := store.ChannelUpdate(r.Context(), h.a.Pool, c.ID, store.Fields{"status": in.Status}); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.a.Trade.InvalidateChannels(r.Context())
	h.audit(r, actChannelStatus, idStr(c.ID), map[string]any{"status": in.Status})
	httpx.OK(w, map[string]any{"id": c.ID, "status": in.Status})
}

// POST /channels/{id}/copy
// 复制通道（含参数与分账 / 子通道开关），副本默认关闭。
func (h *handler) channelCopy(w http.ResponseWriter, r *http.Request) {
	src, err := h.loadChannel(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	c := *src
	c.ID, c.Status, c.LastPaidAt = 0, model.StatusOff, nil
	c.Name = src.Name + "（副本）"
	c.CreatedAt, c.UpdatedAt = time.Time{}, time.Time{} // 取数据库当前时间
	// 分账 / 子通道开关照抄原通道
	feat := featuresOf(src)
	if err := h.insertChannelWith(r.Context(), &c, feat); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.a.Trade.InvalidateChannels(r.Context())
	h.audit(r, actChannelCopy, idStr(c.ID), map[string]any{"from": src.ID, "features": featuresAudit(feat)})
	h.writeChannel(w, r, &c)
}

// DELETE /channels/{id}
// 有订单 / 代付 / 组规则 / 轮询组引用的通道不能删除（请改为关闭）。
func (h *handler) channelDelete(w http.ResponseWriter, r *http.Request) {
	c, err := h.loadChannel(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	refsInfo, err := store.ChannelRefsGet(r.Context(), h.a.Pool, c.ID)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if refsInfo.InUse() {
		var why []string
		if refsInfo.Orders {
			why = append(why, "已有订单")
		}
		if refsInfo.Transfers {
			why = append(why, "已有代付记录")
		}
		if refsInfo.Rules > 0 {
			why = append(why, "被商户组支付规则指定")
		}
		if refsInfo.Rolls > 0 {
			why = append(why, "在轮询组中")
		}
		httpx.Fail(w, r, model.Rejected("该通道%s，不能删除，可以改为关闭", strings.Join(why, "、")))
		return
	}
	if _, err := store.ChannelDelete(r.Context(), h.a.Pool, c.ID); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.a.Trade.InvalidateChannels(r.Context())
	h.audit(r, actChannelDelete, idStr(c.ID), map[string]any{"name": c.Name, "plugin": c.Plugin})
	httpx.OK(w, nil)
}

// POST /channels/{id}/test {amount, merchant_id?, device?}
// 用指定通道创建一笔测试订单（BizTest），返回买家支付页地址。收款商户固定为系统设置「测试支付收款商户」；
// 没有配置时仅超级管理员可以用 merchant_id 指定。单笔不超过 1000 元。
func (h *handler) channelTest(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	c, err := h.loadChannel(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var in struct {
		Amount     money.Amount `json:"amount"`
		MerchantID int64        `json:"merchant_id"`
		Device     string       `json:"device"`
	}
	if err := bindOptional(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if in.Amount <= 0 {
		in.Amount = 1 // 默认 0.01 元
	}
	if in.Amount > 1000_00 {
		httpx.Fail(w, r, model.BadRequest("测试金额不能超过 1000 元"))
		return
	}
	// 测试订单付成功后会像普通订单一样给收款商户入账，所以收款商户不能随便指定：
	// 配置了「测试支付收款商户」（仅超管可改）时只能记到它名下；没配置时只有超级管理员可以指定商户发起
	testMID := h.a.Conf.GetInt(ctx, sysconf.KeyTestPayMerchantID)
	switch {
	case testMID > 0:
		if in.MerchantID != 0 && in.MerchantID != testMID {
			httpx.Fail(w, r, model.Rejected("测试订单只能记到系统设置里的「测试支付收款商户」（商户 %d）名下", testMID))
			return
		}
		in.MerchantID = testMID
	case !me(r).IsSuper:
		httpx.Fail(w, r, model.Rejected("尚未配置「测试支付收款商户」，请联系超级管理员在系统设置里配置后再测试"))
		return
	case in.MerchantID <= 0:
		httpx.Fail(w, r, model.Rejected("请指定收款商户，或先在系统设置里配置「测试支付收款商户」"))
		return
	}
	switch in.Device {
	case "":
		in.Device = "pc"
	case "pc", "mobile", "wechat", "alipay", "qq":
	default:
		httpx.Fail(w, r, model.BadRequest("设备类型不正确"))
		return
	}
	pt, err := store.PayTypeGet(ctx, h.a.Pool, c.PayTypeID)
	if err != nil {
		httpx.Fail(w, r, notFound(err, "通道的支付方式不存在"))
		return
	}
	o, err := h.a.Trade.CreateOrder(ctx, trade.CreateOrderInput{
		MerchantID: in.MerchantID, BizType: model.BizTest, PayType: pt.Name, OutTradeNo: "TEST" + h.a.IDGen.TradeNo(ctx),
		Name: "通道测试", Amount: in.Amount, SignVersion: model.SignV1, ClientIP: httpx.ClientIP(r), Device: in.Device,
		ChannelID: c.ID, Ext: map[string]any{"source": "admin_channel_test", "admin": me(r).Name},
	})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actChannelTest, idStr(c.ID), map[string]any{"trade_no": o.TradeNo, "amount": o.Amount.String(), "merchant_id": in.MerchantID})
	httpx.OK(w, map[string]any{
		"trade_no": o.TradeNo, "amount": o.Amount, "pay_amount": o.PayAmount,
		"pay_url": h.a.Trade.PageURL(ctx, trade.PageSubmit, o.TradeNo),
	})
}

// GET /channels/{id}/balance
func (h *handler) channelBalance(w http.ResponseWriter, r *http.Request) {
	c, err := h.loadChannel(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	bal, err := h.a.Payout.ChannelBalance(r.Context(), c.ID)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{"channel_id": c.ID, "balance": bal})
}
