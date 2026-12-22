// Package applyment 是商户进件的业务服务：进件渠道配置、进件申请的状态机、进件费、材料加密存储、
// 上游回调与进度刷新、进件完成后自动创建子通道。
//
// 状态机（model.ApplyXxx）：
//
//	草稿 0 ──提交──▶ 审核中 1 ──▶ 待账户验证 2 ──▶ 待签约 3 ──▶ 已完成 4
//	   ▲               │                                   │
//	   └──修改── 已驳回 5 ◀┘                 （后台）已取消 6 / 已冻结 7
//
// 提交的三态约定（与退款、代付相同）：
//   - 插件返回结果：按结果更新状态；
//   - 插件返回 *channel.Error（请求没有被上游受理）：回到提交前的状态并记录原因，本次扣的进件费退回；
//   - 其它错误（结果未知）：保持「审核中 + submitting」，由刷新任务按申请单号查询收敛，期间拒绝再次提交，避免重复进件。
//
// 进件费：首次提交时在事务内从商户余额扣除（余额不足直接拒绝），上游明确不受理时退回；之后驳回重提不再收费。
//
// 敏感数据：表单数据整体加密存储（info），材料文件 AES-GCM 加密后存库；输出时敏感字段脱敏，令牌等上游凭据从不输出。
package applyment

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgxpool"

	ap "github.com/nodeloc/goepay/internal/applyment"
	"github.com/nodeloc/goepay/internal/cache"
	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/idgen"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/secret"
	"github.com/nodeloc/goepay/internal/service/ledger"
	"github.com/nodeloc/goepay/internal/service/subchannel"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
)

// Deps 是服务依赖。
type Deps struct {
	Pool   *pgxpool.Pool
	Cache  *cache.Cache
	Secret *secret.Box
	Conf   *sysconf.Service
	Logger *slog.Logger
	Now    func() time.Time

	IDGen      *idgen.Generator
	Ledger     *ledger.Service
	SubChannel *subchannel.Service
	SiteURL    func(ctx context.Context) string // 站点根地址（以 / 结尾），用于生成回调地址
}

// Service 是进件服务，可并发使用。
type Service struct {
	d Deps
}

// New 创建进件服务。
func New(d Deps) *Service {
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	return &Service{d: d}
}

const (
	maxNameRunes   = 30
	maxDescRunes   = 500
	maxRemarkRunes = 200
	maxValueLen    = 16384
	maxInfoBytes   = 128 << 10 // 表单数据序列化后的上限
)

// ---------------------------------------------------------------- 插件

// Plugins 返回全部已注册的进件插件。
func (s *Service) Plugins() []ap.Info { return ap.All() }

func pluginOf(name string) (ap.Plugin, error) {
	p, ok := ap.Get(name)
	if !ok {
		return nil, model.Rejected("进件插件 %s 未启用", name)
	}
	return p, nil
}

// ---------------------------------------------------------------- 进件渠道

// ChannelInput 是新增 / 修改进件渠道的入参；指针为 nil 表示不修改。
type ChannelInput struct {
	Plugin      string // 仅新增
	ChannelID   *int64
	Name        *string
	Description *string
	Price       *money.Amount
	Sort        *int
	GroupIDs    []int64 // nil = 不修改
	Status      *int16
	Config      map[string]string // nil = 不修改；密钥项留空或原样提交掩码 = 不修改
}

// ChannelView 是进件渠道的展示形状（参数脱敏）。
type ChannelView struct {
	Channel      *model.ApplyChannel `json:"apply_channel"`
	Inputs       []channel.Input     `json:"inputs"`
	Config       map[string]string   `json:"config"`
	ConfigMasked map[string]string   `json:"config_masked"`
	ConfigSet    map[string]bool     `json:"config_set"`
	ConfigError  string              `json:"config_error,omitempty"`
	Actions      []ap.ChannelAction  `json:"actions"`
	NotifyURL    string              `json:"notify_url"`
	PluginOK     bool                `json:"plugin_ok"`
	MchTypes     []channel.Option    `json:"mch_types"`
}

// GetChannel 读取进件渠道。
func (s *Service) GetChannel(ctx context.Context, id int64) (*model.ApplyChannel, error) {
	c, err := store.ApplyChannelGet(ctx, s.d.Pool, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, model.NotFound("进件渠道不存在")
		}
		return nil, err
	}
	return c, nil
}

// Channels 返回全部进件渠道。
func (s *Service) Channels(ctx context.Context) ([]model.ApplyChannel, error) {
	return store.ApplyChannelsAll(ctx, s.d.Pool)
}

// NotifyURL 返回进件渠道的回调地址。
func (s *Service) NotifyURL(ctx context.Context, id int64) string {
	site := ""
	if s.d.SiteURL != nil {
		site = s.d.SiteURL(ctx)
	}
	if site == "" {
		return ""
	}
	if !strings.HasSuffix(site, "/") {
		site += "/"
	}
	return site + "applyment/notify/" + strconv.FormatInt(id, 10)
}

func (s *Service) openConfig(c *model.ApplyChannel) (map[string]string, error) {
	cfg := map[string]string{}
	if c.Config == "" {
		return cfg, nil
	}
	if err := s.d.Secret.OpenJSON(c.Config, &cfg); err != nil {
		return nil, err
	}
	return cfg, nil
}

// ViewChannel 组装进件渠道详情（参数脱敏）。
func (s *Service) ViewChannel(ctx context.Context, c *model.ApplyChannel) *ChannelView {
	v := &ChannelView{Channel: c, Config: map[string]string{}, ConfigMasked: map[string]string{}, ConfigSet: map[string]bool{},
		Actions: []ap.ChannelAction{}, Inputs: []channel.Input{}, MchTypes: []channel.Option{}, NotifyURL: s.NotifyURL(ctx, c.ID)}
	p, ok := ap.Get(c.Plugin)
	if !ok {
		return v
	}
	v.PluginOK = true
	info := p.Info()
	v.Inputs, v.MchTypes = info.Inputs, info.MchTypes
	if a, ok := p.(ap.ChannelActioner); ok {
		v.Actions = a.ChannelActions()
	}
	cfg, err := s.openConfig(c)
	if err != nil {
		s.d.Logger.ErrorContext(ctx, "applyment: 进件渠道参数解密失败", "apply_channel_id", c.ID)
		v.ConfigError = "渠道参数无法读取（主密钥可能已更换），请重新填写并保存"
		return v
	}
	for _, in := range info.Inputs {
		val := cfg[in.Key]
		v.ConfigSet[in.Key] = val != ""
		if in.Secret {
			v.Config[in.Key] = ""
			if val != "" {
				v.ConfigMasked[in.Key] = secret.Mask(val, 2)
			}
			continue
		}
		v.Config[in.Key] = val
	}
	return v
}

// mergeChannelConfig 合并并校验渠道参数，返回新参数与变化了的密钥字段名。
func mergeChannelConfig(inputs []channel.Input, old, in map[string]string) (map[string]string, []string, error) {
	allowed := map[string]bool{}
	for _, d := range inputs {
		allowed[d.Key] = true
	}
	for k := range in {
		if !allowed[k] {
			return nil, nil, model.BadRequest("未知的渠道参数「%s」", k)
		}
	}
	out := map[string]string{}
	var changed []string
	for _, d := range inputs {
		cur := old[d.Key]
		v, given := in[d.Key]
		v = strings.TrimSpace(v)
		switch {
		case !given:
			v = cur
		case d.Secret && (v == "" || (cur != "" && v == secret.Mask(cur, 2))):
			v = cur
		}
		if v == "" {
			v = d.Default
		}
		if len(v) > maxValueLen {
			return nil, nil, model.BadRequest("「%s」内容过长", d.Label)
		}
		if v != "" && (d.Type == channel.InputSelect || d.Type == channel.InputRadio) && len(d.Options) > 0 &&
			!slices.ContainsFunc(d.Options, func(o channel.Option) bool { return o.Value == v }) {
			return nil, nil, model.BadRequest("「%s」的取值不正确", d.Label)
		}
		if d.Secret && v != cur {
			changed = append(changed, d.Key)
		}
		if v != "" {
			out[d.Key] = v
		}
	}
	return out, changed, nil
}

func checkChannelText(name, desc string) error {
	if name == "" {
		return model.BadRequest("请填写渠道名称")
	}
	if utf8.RuneCountInString(name) > maxNameRunes {
		return model.BadRequest("渠道名称过长（最多 %d 个字）", maxNameRunes)
	}
	if utf8.RuneCountInString(desc) > maxDescRunes {
		return model.BadRequest("渠道说明过长（最多 %d 个字）", maxDescRunes)
	}
	return nil
}

// checkLinked 校验关联的支付通道：存在、插件匹配，且为商户直清。
//
// 进件得到的子通道让上游把钱直接结算给商户；通道若是平台代收，同一笔钱还会再计入商户余额，等于付两次。
func (s *Service) checkLinked(ctx context.Context, info ap.Info, channelID int64) error {
	mc, err := store.ChannelGet(ctx, s.d.Pool, channelID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return model.BadRequest("关联的支付通道不存在")
		}
		return err
	}
	if !slices.Contains(info.ChannelPlugins, mc.Plugin) {
		return model.BadRequest("「%s」需要关联 %s 插件的支付通道", info.Title, strings.Join(info.ChannelPlugins, " / "))
	}
	if mc.Mode != model.ChannelModeDirect {
		return errNotDirect
	}
	return nil
}

var errNotDirect = model.Rejected("进件需要关联「商户直清」模式的支付通道：平台代收的通道会把同一笔款项重复计入商户余额")

// requireDirect 确认支付通道仍是商户直清（创建、重新启用进件子通道与提交之前都要再查一次）。
func (s *Service) requireDirect(ctx context.Context, channelID int64) error {
	mc, err := store.ChannelGet(ctx, s.d.Pool, channelID)
	if errors.Is(err, store.ErrNotFound) {
		return model.Rejected("进件渠道关联的支付通道不存在")
	}
	if err != nil {
		return err
	}
	if mc.Mode != model.ChannelModeDirect {
		return errNotDirect
	}
	return nil
}

func normGroups(ids []int64) []int64 {
	out := []int64{}
	for _, id := range ids {
		if id > 0 && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

// CreateChannel 新增进件渠道。返回渠道与设置了的密钥字段名（审计用）。
func (s *Service) CreateChannel(ctx context.Context, in ChannelInput) (*model.ApplyChannel, []string, error) {
	p, err := pluginOf(in.Plugin)
	if err != nil {
		return nil, nil, err
	}
	info := p.Info()
	c := &model.ApplyChannel{Plugin: info.Name, Status: model.ApplyChannelOff, GroupIDs: []int64{}}
	if in.ChannelID == nil {
		return nil, nil, model.BadRequest("请选择关联的支付通道")
	}
	c.ChannelID = *in.ChannelID
	if err := s.checkLinked(ctx, info, c.ChannelID); err != nil {
		return nil, nil, err
	}
	if in.Name != nil {
		c.Name = strings.TrimSpace(*in.Name)
	}
	if in.Description != nil {
		c.Description = strings.TrimSpace(*in.Description)
	}
	if err := checkChannelText(c.Name, c.Description); err != nil {
		return nil, nil, err
	}
	if in.Price != nil {
		c.Price = *in.Price
	}
	if c.Price < 0 || c.Price > money.MaxAmount {
		return nil, nil, model.BadRequest("进件费不正确")
	}
	if in.Sort != nil {
		c.Sort = *in.Sort
	}
	if in.GroupIDs != nil {
		c.GroupIDs = normGroups(in.GroupIDs)
	}
	if in.Status != nil {
		if *in.Status != model.ApplyChannelOff && *in.Status != model.ApplyChannelOn {
			return nil, nil, model.BadRequest("状态取值不正确")
		}
		c.Status = *in.Status
	}
	cfg, changed, err := mergeChannelConfig(info.Inputs, map[string]string{}, in.Config)
	if err != nil {
		return nil, nil, err
	}
	if c.Config, err = s.d.Secret.SealJSON(cfg); err != nil {
		return nil, nil, err
	}
	if err := store.ApplyChannelInsert(ctx, s.d.Pool, c); err != nil {
		return nil, nil, err
	}
	return c, changed, nil
}

// UpdateChannel 修改进件渠道（插件不可改）。
func (s *Service) UpdateChannel(ctx context.Context, id int64, in ChannelInput) (*model.ApplyChannel, []string, error) {
	c, err := s.GetChannel(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	p, err := pluginOf(c.Plugin)
	if err != nil {
		return nil, nil, err
	}
	info := p.Info()
	f := store.Fields{}
	name, desc := c.Name, c.Description
	if in.Name != nil {
		name = strings.TrimSpace(*in.Name)
		f["name"] = name
	}
	if in.Description != nil {
		desc = strings.TrimSpace(*in.Description)
		f["description"] = desc
	}
	if err := checkChannelText(name, desc); err != nil {
		return nil, nil, err
	}
	if in.ChannelID != nil && *in.ChannelID != c.ChannelID {
		if err := s.checkLinked(ctx, info, *in.ChannelID); err != nil {
			return nil, nil, err
		}
		f["channel_id"] = *in.ChannelID
	}
	if in.Price != nil {
		if *in.Price < 0 || *in.Price > money.MaxAmount {
			return nil, nil, model.BadRequest("进件费不正确")
		}
		f["price"] = *in.Price
	}
	if in.Sort != nil {
		f["sort"] = *in.Sort
	}
	if in.GroupIDs != nil {
		f["group_ids"] = normGroups(in.GroupIDs)
	}
	if in.Status != nil {
		if *in.Status != model.ApplyChannelOff && *in.Status != model.ApplyChannelOn {
			return nil, nil, model.BadRequest("状态取值不正确")
		}
		if _, relinked := f["channel_id"]; *in.Status == model.ApplyChannelOn && c.Status != model.ApplyChannelOn && !relinked {
			if err := s.checkLinked(ctx, info, c.ChannelID); err != nil {
				return nil, nil, err
			}
		}
		f["status"] = *in.Status
	}
	var changed []string
	if in.Config != nil {
		old, err := s.openConfig(c)
		if err != nil {
			old = map[string]string{}
		}
		cfg, ch, err := mergeChannelConfig(info.Inputs, old, in.Config)
		if err != nil {
			return nil, nil, err
		}
		sealed, err := s.d.Secret.SealJSON(cfg)
		if err != nil {
			return nil, nil, err
		}
		f["config"], changed = sealed, ch
	}
	if len(f) > 0 {
		if _, err := store.ApplyChannelUpdate(ctx, s.d.Pool, id, f); err != nil {
			return nil, nil, err
		}
	}
	c, err = s.GetChannel(ctx, id)
	return c, changed, err
}

// SetChannelStatus 启用 / 停用进件渠道。停用后商户看不到、也不能再提交，已有申请照常刷新进度。
func (s *Service) SetChannelStatus(ctx context.Context, id int64, enabled bool) (*model.ApplyChannel, error) {
	st := int16(model.ApplyChannelOff)
	if enabled {
		st = model.ApplyChannelOn
	}
	c, _, err := s.UpdateChannel(ctx, id, ChannelInput{Status: &st})
	return c, err
}

// DeleteChannel 删除进件渠道。已有进件申请的不能删除（改为停用）。
func (s *Service) DeleteChannel(ctx context.Context, id int64) (*model.ApplyChannel, error) {
	c, err := s.GetChannel(ctx, id)
	if err != nil {
		return nil, err
	}
	used, err := store.ApplyChannelInUse(ctx, s.d.Pool, id)
	if err != nil {
		return nil, err
	}
	if used {
		return nil, model.Rejected("该渠道下已有进件申请，不能删除，请改为停用")
	}
	if _, err := store.ApplyChannelDelete(ctx, s.d.Pool, id); err != nil {
		if db.IsForeignKeyViolation(err) {
			return nil, model.Rejected("该渠道下已有进件申请，不能删除，请改为停用")
		}
		return nil, err
	}
	return c, nil
}

// RunChannelAction 执行渠道级插件操作。
func (s *Service) RunChannelAction(ctx context.Context, id int64, key string) (string, error) {
	c, err := s.GetChannel(ctx, id)
	if err != nil {
		return "", err
	}
	p, err := pluginOf(c.Plugin)
	if err != nil {
		return "", err
	}
	a, ok := p.(ap.ChannelActioner)
	if !ok || !slices.ContainsFunc(a.ChannelActions(), func(x ap.ChannelAction) bool { return x.Key == key }) {
		return "", model.BadRequest("不支持的操作")
	}
	env, err := s.env(ctx, c)
	if err != nil {
		return "", err
	}
	msg, err := a.RunChannelAction(ctx, env, key)
	if err != nil {
		return "", upstreamErr(err)
	}
	return msg, nil
}

// VisibleChannels 返回商户可以申请的进件渠道（已启用、插件可用、对其商户组可见）。
func (s *Service) VisibleChannels(ctx context.Context, m *model.Merchant) ([]model.ApplyChannel, error) {
	all, err := store.ApplyChannelsAll(ctx, s.d.Pool)
	if err != nil {
		return nil, err
	}
	out := make([]model.ApplyChannel, 0, len(all))
	for i := range all {
		if s.visibleTo(&all[i], m) {
			out = append(out, all[i])
		}
	}
	return out, nil
}

func (s *Service) visibleTo(c *model.ApplyChannel, m *model.Merchant) bool {
	if c.Status != model.ApplyChannelOn || m == nil {
		return false
	}
	if _, ok := ap.Get(c.Plugin); !ok {
		return false
	}
	return c.VisibleTo(m.GroupID)
}

// ChannelFor 读取商户可以使用的进件渠道；merchant 为 nil 表示管理员（不检查启用与可见性）。
func (s *Service) ChannelFor(ctx context.Context, id int64, m *model.Merchant) (*model.ApplyChannel, error) {
	c, err := s.GetChannel(ctx, id)
	if err != nil {
		return nil, err
	}
	if m != nil && !s.visibleTo(c, m) {
		return nil, model.NotFound("进件渠道不存在或已停用")
	}
	return c, nil
}

// ---------------------------------------------------------------- 插件环境

// env 组装插件调用环境：解密渠道参数与关联通道参数。
func (s *Service) env(ctx context.Context, c *model.ApplyChannel) (*ap.Env, error) {
	cfg, err := s.openConfig(c)
	if err != nil {
		s.d.Logger.ErrorContext(ctx, "applyment: 进件渠道参数解密失败", "apply_channel_id", c.ID)
		return nil, model.Internal("进件渠道参数无法读取，请在后台重新保存该渠道")
	}
	mc, err := store.ChannelGet(ctx, s.d.Pool, c.ChannelID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, model.Rejected("进件渠道关联的支付通道不存在")
		}
		return nil, err
	}
	raw := map[string]any{}
	if err := s.d.Secret.OpenJSON(mc.Config, &raw); err != nil {
		s.d.Logger.ErrorContext(ctx, "applyment: 关联通道参数解密失败", "channel_id", mc.ID)
		return nil, model.Internal("关联通道的参数无法读取，请在后台重新保存该通道")
	}
	chCfg := make(map[string]string, len(raw))
	for k, v := range raw {
		switch tv := v.(type) {
		case string:
			chCfg[k] = tv
		case nil:
		default:
			chCfg[k] = fmt.Sprint(tv)
		}
	}
	site := ""
	if s.d.SiteURL != nil {
		site = s.d.SiteURL(ctx)
	}
	return &ap.Env{
		ApplyChannelID: c.ID,
		Config:         cfg,
		Channel:        &channel.Channel{ID: mc.ID, Plugin: mc.Plugin, AppTypes: mc.AppTypes, Config: chCfg},
		NotifyURL:      s.NotifyURL(ctx, c.ID),
		SiteURL:        site,
		State:          func(applyNo string) (string, error) { return s.issueState(ctx, applyNo) },
		StateTTL:       stateTTL,
		CheckState: func(state string) (string, bool) {
			g := s.takeState(ctx, state)
			if g == nil {
				return "", false
			}
			return g.ApplyNo, true
		},
	}, nil
}

// upstreamErr 把插件错误转成可展示的业务错误：*channel.Error 原样展示，其它错误不泄露细节。
func upstreamErr(err error) error {
	var ce *channel.Error
	if errors.As(err, &ce) {
		return model.Rejected("%s", ce.Error())
	}
	var be *model.BizError
	if errors.As(err, &be) {
		return be
	}
	return model.NewBizError(502, 502, "上游暂时无法访问，请稍后重试")
}
