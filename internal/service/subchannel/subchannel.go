// Package subchannel 管理子通道：商户挂在某个平台通道下的自有通道参数（自己的商户号、密钥、收款账号等）。
//
// 规则：
//   - 子通道只能保存通道插件声明为「可由子通道覆盖」（channel.Input.Sub）的输入项；留空的项沿用平台通道的值；
//   - 平台代收通道下的子通道（不论谁添加）只能覆盖其中不改变收款方的「标识类」项（channel.Input.SubIdent 且不是
//     SubPayee，如子商户 AppID）。子商户号、商户授权令牌会让钱直接进商户账户，而平台又要给商户记余额；商户号、密钥、证书、验签公钥等凭证只有商户直清通道的子通道才能覆盖。
//     平台代收的订单支付成功后要给商户记余额，验签用的凭证必须是平台通道自己的——否则有权编辑子通道的人
//     可以换上自己的密钥、伪造支付成功通知。交易核心在载入与使用子通道时按同一规则再查一遍（trade/sub.go）；
//   - 收款凭证必须成套覆盖：换了其中一项，其余必填的也要一起填写，不能沿用平台通道的（checkConfig）；
//   - 参数整体加密存储（与 channels.config 同一种方式），接口只回显非密钥项与密钥项的掩码；
//   - 管理员可以为任意商户添加、修改、启停、删除子通道；商户自助添加需要同时满足：系统设置开启了自助添加、
//     通道开启了「允许商户自助添加子通道」且是商户直清通道（平台代收通道的钱必须进平台账户，
//     让商户填自己的收款参数会造成「钱进了商户账户、余额又记了一遍」）；
//   - 开启审核时，商户新增、修改参数、重新启用的子通道先进入待审核，管理员通过后才参与收款；
//   - 有订单用过的子通道不能删除（之后的退款、查单还要用它的参数），只能停用；
//   - 任何变更之后都使交易的路由缓存失效（trade.InvalidateSubChannels）。
//
// 选路与参数叠加在交易核心里（service/trade 的 sub.go），本包只负责数据维护。
package subchannel

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nodeloc/goepay/internal/cache"
	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/secret"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/service/trade"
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

	Trade *trade.Service // 变更后使路由缓存失效
}

// Service 是子通道服务，可并发使用。
type Service struct {
	d Deps
}

// New 创建子通道服务。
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
	maxRemarkRunes = 200
	maxValueLen    = 16384
	maxPerMerchant = 50 // 单个商户在同一通道下的子通道数量上限
)

// Input 是新增 / 修改子通道的入参；指针字段为 nil 表示不修改（新增时取默认值）。
type Input struct {
	ChannelID  int64             // 仅新增时使用
	MerchantID int64             // 仅新增时使用
	Name       *string           //
	Status     *int16            // 仅管理员可指定：SubChannelOff / SubChannelOn
	Weight     *int              // 0–10000，默认 1；0 = 不参与自动选择（仍可用 channel_id 指定）
	PayMin     *money.Amount     // 适用金额下限；ClearPayMin 为 true 时清空
	PayMax     *money.Amount     //
	ClearMin   bool              //
	ClearMax   bool              //
	Config     map[string]string // 覆盖项；nil = 不修改。密钥类字段留空或原样提交掩码表示保持不变
	Remark     *string           //
}

// View 是子通道对外展示的形状：参数已脱敏。
type View struct {
	model.SubChannel
	StatusText   string            `json:"status_text"`
	Config       map[string]string `json:"config"`        // 非密钥项的值；密钥项恒为空串
	ConfigMasked map[string]string `json:"config_masked"` // 密钥项的掩码（已设置时）
	ConfigSet    map[string]bool   `json:"config_set"`    // 各项是否已填写
	ConfigError  string            `json:"config_error,omitempty"`
}

// pluginOf 返回通道插件及其子通道可以覆盖的输入项：商户直清通道是插件声明的全部可覆盖项，
// 平台代收通道只有不改变收款方的标识类参数（见包注释）。
func pluginOf(c *model.Channel) (channel.Plugin, []channel.Input, error) {
	p, ok := channel.Get(c.Plugin)
	if !ok {
		return nil, nil, model.Rejected("该通道的插件未启用")
	}
	info := p.Info()
	if len(info.SubInputs()) == 0 {
		return nil, nil, model.Rejected("该通道的插件不支持子通道")
	}
	subs := info.SubInputsFor(c.Mode == model.ChannelModeDirect)
	if len(subs) == 0 {
		return nil, nil, model.Rejected("平台代收通道的款项必须进入平台账户，子通道不能更换收款方或收款凭证，该通道的插件没有其它可以由子通道填写的参数；需要让商户用自己的账户收款时，请使用商户直清通道")
	}
	return p, subs, nil
}

// credentialKeys 返回一份覆盖项里不能用在该通道上的凭证类参数名：商户直清通道恒为空。
func credentialKeys(c *model.Channel, p channel.Plugin, cfg map[string]string) []string {
	if c.Mode == model.ChannelModeDirect {
		return nil
	}
	return p.Info().SubCredentialKeys(cfg)
}

func labels(p channel.Plugin, keys []string) string {
	var out []string
	for _, in := range p.Info().Inputs {
		if slices.Contains(keys, in.Key) {
			out = append(out, "「"+in.Label+"」")
		}
	}
	return strings.Join(out, "、")
}

// baseConfig 解密平台通道自身的参数；读不出来时返回 nil。
func (s *Service) baseConfig(c *model.Channel) map[string]string {
	if c.Config == "" {
		return nil
	}
	raw := map[string]any{}
	if s.d.Secret.OpenJSON(c.Config, &raw) != nil {
		return nil
	}
	out := make(map[string]string, len(raw))
	for k, v := range raw {
		if t, ok := v.(string); ok {
			out[k] = t
		}
	}
	return out
}

// checkConfig 判断一份覆盖项能否用在该通道上，不能时返回说明了具体参数的业务错误。
// 交易核心在选路时按同样的规则再查一遍（trade/sub.go 的 subProblem）。
func (s *Service) checkConfig(c *model.Channel, p channel.Plugin, cfg map[string]string) error {
	info, base := p.Info(), s.baseConfig(c)
	if bad := credentialKeys(c, p, cfg); len(bad) > 0 {
		return model.BadRequest("平台代收通道下的子通道不能覆盖收款凭证（%s），请清除这些参数，或把通道改为商户直清", labels(p, bad))
	}
	if c.Mode != model.ChannelModeDirect {
		if bad := info.SubPayeeKeys(base, cfg); len(bad) > 0 {
			return model.BadRequest("平台代收通道下的子通道不能设置%s：款项会直接进入商户账户，而平台又会给商户记余额。请改用商户直清通道", labels(p, bad))
		}
	}
	if missing := info.SubMissingCredentials(base, cfg); len(missing) > 0 {
		keys := make([]string, len(missing))
		for i := range missing {
			keys[i] = missing[i].Key
		}
		return model.BadRequest("收款凭证必须成套填写，不能与平台通道的混用，还缺少：%s", labels(p, keys))
	}
	return nil
}

// checkStored 在启用、审核通过之前检查库里已有的参数。插件未启用、参数解不开的不在这里判断。
func (s *Service) checkStored(ctx context.Context, sc *model.SubChannel) error {
	c, err := store.ChannelGet(ctx, s.d.Pool, sc.ChannelID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return model.NotFound("通道不存在")
		}
		return err
	}
	p, ok := channel.Get(c.Plugin)
	if !ok {
		return nil
	}
	cfg, err := s.openConfig(sc)
	if err != nil {
		return nil
	}
	return s.checkConfig(c, p, cfg)
}

// SubInputs 返回某通道可由子通道覆盖的输入项（供表单渲染）；通道不支持子通道时返回业务错误。
// 平台代收通道只返回不改变收款方的标识类输入项（见包注释）。
func (s *Service) SubInputs(ctx context.Context, channelID int64) (*model.Channel, []channel.Input, error) {
	c, _, subs, err := s.subInputs(ctx, channelID)
	return c, subs, err
}

func (s *Service) subInputs(ctx context.Context, channelID int64) (*model.Channel, channel.Plugin, []channel.Input, error) {
	c, err := store.ChannelGet(ctx, s.d.Pool, channelID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, nil, nil, model.NotFound("通道不存在")
		}
		return nil, nil, nil, err
	}
	p, subs, err := pluginOf(c)
	if err != nil {
		return nil, nil, nil, err
	}
	return c, p, s.resolveShowIf(c, p.Info().Inputs, subs), nil
}

// resolveShowIf 处理「显示条件引用的是平台通道参数」的可覆盖项（例如 wxpayn 的 sub_mchid 以 sp_mode=1 为条件，
// 而 sp_mode 不能由子通道设置）：子通道表单里没有被引用的那一项，前端无从判断，所以在这里按平台通道的取值求值——
// 条件成立的去掉 ShowIf 照常显示，不成立的不出现在表单里，也不允许保存。引用另一个可覆盖项的条件原样保留给前端。
// 通道参数读不出来时不做过滤（只去掉无法在前端求值的条件），以免挡住管理员修正配置。
func (s *Service) resolveShowIf(c *model.Channel, all, subs []channel.Input) []channel.Input {
	isSub := make(map[string]bool, len(subs))
	for _, in := range subs {
		isSub[in.Key] = true
	}
	var base map[string]string
	baseOK := false
	out := make([]channel.Input, 0, len(subs))
	for _, in := range subs {
		k, want, ok := strings.Cut(in.ShowIf, "=")
		k = strings.TrimSpace(k)
		if !ok || isSub[k] {
			out = append(out, in)
			continue
		}
		if base == nil {
			base = map[string]string{}
			baseOK = c.Config == "" || s.d.Secret.OpenJSON(c.Config, &base) == nil
		}
		in.ShowIf = ""
		if baseOK {
			cur := strings.TrimSpace(base[k])
			if cur == "" {
				if i := slices.IndexFunc(all, func(d channel.Input) bool { return d.Key == k }); i >= 0 {
					cur = all[i].Default
				}
			}
			if !slices.Contains(strings.Split(strings.TrimSpace(want), "|"), cur) {
				continue
			}
		}
		out = append(out, in)
	}
	return out
}

// SelfServiceOpen 返回系统是否开启了商户自助添加子通道。
func (s *Service) SelfServiceOpen(ctx context.Context) bool {
	return s.d.Conf != nil && s.d.Conf.GetBool(ctx, sysconf.KeySubChannelSelfService)
}

func (s *Service) reviewOn(ctx context.Context) bool {
	return s.d.Conf == nil || s.d.Conf.GetBool(ctx, sysconf.KeySubChannelReview)
}

// selfServiceChannel 判断通道是否允许商户自助添加子通道。
func selfServiceChannel(c *model.Channel) bool {
	if c == nil || !c.SubSelfService || c.Mode != model.ChannelModeDirect || c.Status != model.StatusOn {
		return false
	}
	_, _, err := pluginOf(c)
	return err == nil
}

// SelfServiceChannels 返回商户可以自助添加子通道的通道（系统开关关闭时为空）。
func (s *Service) SelfServiceChannels(ctx context.Context) ([]model.Channel, error) {
	if !s.SelfServiceOpen(ctx) {
		return []model.Channel{}, nil
	}
	all, err := store.ChannelsAll(ctx, s.d.Pool)
	if err != nil {
		return nil, err
	}
	out := make([]model.Channel, 0, len(all))
	for i := range all {
		if selfServiceChannel(&all[i]) {
			out = append(out, all[i])
		}
	}
	return out, nil
}

// Get 读取一个子通道。merchantID 非 0 时它必须属于该商户，否则按不存在处理。
func (s *Service) Get(ctx context.Context, id, merchantID int64) (*model.SubChannel, error) {
	sc, err := store.SubChannelGet(ctx, s.d.Pool, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, model.NotFound("子通道不存在")
		}
		return nil, err
	}
	if merchantID != 0 && sc.MerchantID != merchantID {
		return nil, model.NotFound("子通道不存在")
	}
	return sc, nil
}

// openConfig 解密子通道的覆盖项。
func (s *Service) openConfig(sc *model.SubChannel) (map[string]string, error) {
	cfg := map[string]string{}
	if sc.Config == "" {
		return cfg, nil
	}
	if err := s.d.Secret.OpenJSON(sc.Config, &cfg); err != nil {
		return nil, err
	}
	return cfg, nil
}

// View 组装可以对外展示的子通道（参数脱敏）。inputs 为所属通道的可覆盖输入项；为 nil 时自动读取。
func (s *Service) View(ctx context.Context, sc *model.SubChannel, inputs []channel.Input) View {
	v := View{SubChannel: *sc, StatusText: model.SubChannelStatusName(sc.Status),
		Config: map[string]string{}, ConfigMasked: map[string]string{}, ConfigSet: map[string]bool{}}
	if inputs == nil {
		if _, in, err := s.SubInputs(ctx, sc.ChannelID); err == nil {
			inputs = in
		}
	}
	cfg, err := s.openConfig(sc)
	if err != nil {
		s.d.Logger.ErrorContext(ctx, "subchannel: 子通道参数解密失败", "sub_channel_id", sc.ID)
		v.ConfigError = "子通道参数无法读取（主密钥可能已更换），请重新填写并保存"
		return v
	}
	// 库里已有的子通道不符合现在的规则（规则收紧之前保存的，或通道事后从直清改成了代收）：
	// 交易核心已不再用它收款，这里把原因告诉管理员
	if c, err := store.ChannelGet(ctx, s.d.Pool, sc.ChannelID); err == nil {
		if p, ok := channel.Get(c.Plugin); ok {
			if err := s.checkConfig(c, p, cfg); err != nil {
				v.ConfigError = "该子通道已停止收款。" + err.Error()
			}
		}
	}
	for _, in := range inputs {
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

// mergeConfig 把提交的覆盖项合并到已有值上并校验。返回新的覆盖项、是否有变化、发生变化的密钥类字段名。
//
// inputs 是该通道的子通道此刻可以覆盖的输入项（平台代收通道只有标识类的）；all 是插件的全部输入项，只用来给出
// 更明确的错误提示。已有值里不在 inputs 之内的键（如规则收紧之前保存的凭证）不会带进新的覆盖项，并视为有变化——
// 管理员重新保存一次即可把它们清掉。
func mergeConfig(inputs, all []channel.Input, old, in map[string]string) (cfg map[string]string, changed bool, changedSecrets []string, err error) {
	allowed := make(map[string]bool, len(inputs))
	for _, def := range inputs {
		allowed[def.Key] = true
	}
	for k, v := range in {
		if allowed[k] {
			continue
		}
		if i := slices.IndexFunc(all, func(d channel.Input) bool { return d.Key == k }); i >= 0 && all[i].Sub {
			if strings.TrimSpace(v) == "" {
				continue // 表单原样带回的空值：忽略
			}
			if all[i].SubPayee {
				return nil, false, nil, model.BadRequest("该通道下的子通道不能设置「%s」：平台代收通道的款项必须进入平台账户（改变收款方请使用商户直清通道），服务商模式的参数还需要平台通道先开启服务商模式", all[i].Label)
			}
			return nil, false, nil, model.BadRequest("平台代收通道下的子通道不能设置「%s」：商户号、密钥、证书等收款凭证只有商户直清通道的子通道才能覆盖", all[i].Label)
		}
		return nil, false, nil, model.BadRequest("参数「%s」不能由子通道设置", k)
	}
	for k, v := range old {
		if v != "" && !allowed[k] {
			changed = true
		}
	}
	cfg = make(map[string]string, len(inputs))
	filled := 0
	for _, def := range inputs {
		cur := old[def.Key]
		v, given := in[def.Key]
		v = strings.TrimSpace(v)
		switch {
		case !given:
			v = cur
		case def.Secret && (v == "" || (cur != "" && v == secret.Mask(cur, 2))):
			v = cur // 密钥类字段留空或原样提交掩码：保持不变
		}
		if len(v) > maxValueLen {
			return nil, false, nil, model.BadRequest("「%s」内容过长", def.Label)
		}
		if v != "" && (def.Type == channel.InputSelect || def.Type == channel.InputRadio) && len(def.Options) > 0 {
			if !slices.ContainsFunc(def.Options, func(o channel.Option) bool { return o.Value == v }) {
				return nil, false, nil, model.BadRequest("「%s」的取值不正确", def.Label)
			}
		}
		if v != cur {
			changed = true
			if def.Secret {
				changedSecrets = append(changedSecrets, def.Key)
			}
		}
		if v != "" {
			cfg[def.Key] = v
			filled++
		}
	}
	if filled == 0 {
		return nil, false, nil, model.BadRequest("请至少填写一项子通道参数")
	}
	return cfg, changed, changedSecrets, nil
}

func checkRange(min, max *money.Amount) error {
	if (min != nil && *min < 0) || (max != nil && *max < 0) {
		return model.BadRequest("金额区间不正确")
	}
	if min != nil && max != nil && *max > 0 && *min > *max {
		return model.BadRequest("金额下限不能大于上限")
	}
	return nil
}

func checkText(name, remark string) error {
	if name == "" {
		return model.BadRequest("请填写子通道名称")
	}
	if utf8.RuneCountInString(name) > maxNameRunes {
		return model.BadRequest("子通道名称过长（最多 %d 个字）", maxNameRunes)
	}
	if utf8.RuneCountInString(remark) > maxRemarkRunes {
		return model.BadRequest("备注过长（最多 %d 个字）", maxRemarkRunes)
	}
	return nil
}

func nameConflict(err error) error {
	if db.IsUniqueViolation(err) {
		return model.Conflict("该商户在此通道下已有同名的子通道")
	}
	return err
}

// Create 新增子通道。byMerchant 为 true 表示商户自助添加（校验自助条件，状态由审核开关决定）。
func (s *Service) Create(ctx context.Context, in Input, byMerchant bool) (*model.SubChannel, error) {
	c, p, inputs, err := s.subInputs(ctx, in.ChannelID)
	if err != nil {
		return nil, err
	}
	if byMerchant {
		if !s.SelfServiceOpen(ctx) || !selfServiceChannel(c) {
			return nil, model.Rejected("该通道不支持自助添加子通道，请联系平台")
		}
	}
	if _, err := store.MerchantGet(ctx, s.d.Pool, in.MerchantID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, model.BadRequest("商户不存在")
		}
		return nil, err
	}
	sc := &model.SubChannel{ChannelID: c.ID, MerchantID: in.MerchantID, Weight: 1, Status: model.SubChannelOn, Source: model.SubSourceAdmin}
	if in.Name != nil {
		sc.Name = strings.TrimSpace(*in.Name)
	}
	if in.Remark != nil {
		sc.Remark = strings.TrimSpace(*in.Remark)
	}
	if err := checkText(sc.Name, sc.Remark); err != nil {
		return nil, err
	}
	if in.Weight != nil {
		sc.Weight = *in.Weight
	}
	if sc.Weight < 0 || sc.Weight > 10000 {
		return nil, model.BadRequest("权重应在 0 到 10000 之间")
	}
	sc.PayMin, sc.PayMax = in.PayMin, in.PayMax
	if err := checkRange(sc.PayMin, sc.PayMax); err != nil {
		return nil, err
	}
	cfg, _, _, err := mergeConfig(inputs, p.Info().Inputs, nil, in.Config)
	if err != nil {
		return nil, err
	}
	if err := s.checkConfig(c, p, cfg); err != nil {
		return nil, err
	}
	if sc.Config, err = s.d.Secret.SealJSON(cfg); err != nil {
		return nil, err
	}
	switch {
	case byMerchant:
		sc.Source = model.SubSourceMerchant
		if s.reviewOn(ctx) {
			sc.Status = model.SubChannelPending
		}
	case in.Status != nil:
		if *in.Status != model.SubChannelOff && *in.Status != model.SubChannelOn {
			return nil, model.BadRequest("状态取值不正确")
		}
		sc.Status = *in.Status
	}
	mine, err := store.SubChannelsByMerchant(ctx, s.d.Pool, in.MerchantID)
	if err != nil {
		return nil, err
	}
	n := 0
	for i := range mine {
		if mine[i].ChannelID == c.ID {
			n++
		}
	}
	if n >= maxPerMerchant {
		return nil, model.Rejected("该商户在此通道下的子通道数量已达上限（%d 个）", maxPerMerchant)
	}
	if err := store.SubChannelInsert(ctx, s.d.Pool, sc); err != nil {
		return nil, nameConflict(err)
	}
	s.invalidate(ctx)
	return sc, nil
}

// Update 修改子通道。merchantID 非 0 表示商户本人操作：只能改自己的，改了参数后在开启审核时回到待审核。
// 返回修改后的子通道与发生变化的密钥类字段名（写审计用，不含值）。
func (s *Service) Update(ctx context.Context, id int64, in Input, merchantID int64) (*model.SubChannel, []string, error) {
	sc, err := s.Get(ctx, id, merchantID)
	if err != nil {
		return nil, nil, err
	}
	c, p, inputs, err := s.subInputs(ctx, sc.ChannelID)
	if err != nil {
		return nil, nil, err
	}
	byMerchant := merchantID != 0
	if byMerchant && sc.Source != model.SubSourceMerchant {
		return nil, nil, errPlatformSub
	}
	if byMerchant && (!s.SelfServiceOpen(ctx) || !selfServiceChannel(c)) {
		return nil, nil, model.Rejected("该通道不支持自助修改子通道，请联系平台")
	}
	f := store.Fields{}
	name, remark := sc.Name, sc.Remark
	if in.Name != nil {
		name = strings.TrimSpace(*in.Name)
		f["name"] = name
	}
	if in.Remark != nil {
		remark = strings.TrimSpace(*in.Remark)
		f["remark"] = remark
	}
	if err := checkText(name, remark); err != nil {
		return nil, nil, err
	}
	if in.Weight != nil {
		if *in.Weight < 0 || *in.Weight > 10000 {
			return nil, nil, model.BadRequest("权重应在 0 到 10000 之间")
		}
		f["weight"] = *in.Weight
	}
	min, max := sc.PayMin, sc.PayMax
	if in.ClearMin {
		min = nil
		f["pay_min"] = nil
	} else if in.PayMin != nil {
		min = in.PayMin
		f["pay_min"] = *in.PayMin
	}
	if in.ClearMax {
		max = nil
		f["pay_max"] = nil
	} else if in.PayMax != nil {
		max = in.PayMax
		f["pay_max"] = *in.PayMax
	}
	if err := checkRange(min, max); err != nil {
		return nil, nil, err
	}
	var changedSecrets []string
	cfgChanged := false
	if in.Config != nil {
		old, err := s.openConfig(sc)
		if err != nil {
			// 旧参数读不出来（主密钥更换过）：当作全新填写
			s.d.Logger.ErrorContext(ctx, "subchannel: 子通道参数解密失败，按重新填写处理", "sub_channel_id", sc.ID)
			old = map[string]string{}
		}
		cfg, changed, secrets, err := mergeConfig(inputs, p.Info().Inputs, old, in.Config)
		if err != nil {
			return nil, nil, err
		}
		if err := s.checkConfig(c, p, cfg); err != nil {
			return nil, nil, err
		}
		if changed {
			sealed, err := s.d.Secret.SealJSON(cfg)
			if err != nil {
				return nil, nil, err
			}
			f["config"] = sealed
			cfgChanged, changedSecrets = true, secrets
		}
	}
	switch {
	case byMerchant:
		// 商户改了参数，或在被驳回后重新提交：按审核开关决定新状态。被平台停用的保持停用。
		if (cfgChanged || sc.Status == model.SubChannelRejected) && !sc.AdminLocked {
			if s.reviewOn(ctx) {
				f["status"] = model.SubChannelPending
			} else if sc.Status != model.SubChannelOff {
				f["status"] = model.SubChannelOn
			}
			f["review_note"] = ""
		}
	case in.Status != nil:
		if *in.Status != model.SubChannelOff && *in.Status != model.SubChannelOn {
			return nil, nil, model.BadRequest("状态取值不正确")
		}
		if *in.Status == model.SubChannelOn && in.Config == nil {
			if err := s.checkStored(ctx, sc); err != nil {
				return nil, nil, err
			}
		}
		f["status"] = *in.Status
		f["admin_locked"] = *in.Status == model.SubChannelOff
	}
	if len(f) == 0 {
		return sc, nil, nil
	}
	if _, err := store.SubChannelUpdate(ctx, s.d.Pool, id, f); err != nil {
		return nil, nil, nameConflict(err)
	}
	s.invalidate(ctx)
	out, err := s.Get(ctx, id, 0)
	return out, changedSecrets, err
}

// errPlatformSub 表示商户试图修改 / 启停平台添加的子通道。
var errPlatformSub = model.Rejected("平台添加的子通道请联系平台处理")

// SetStatus 启用 / 停用子通道。管理员（merchantID 为 0）可直接启停，停用时记下「被平台停用」；
// 商户本人只能启用自己自助添加的（平台添加的只能停用），被平台停用的不能自行启用，重新启用时在开启审核的情况下回到待审核；
// 被驳回的需要先修改再提交。
func (s *Service) SetStatus(ctx context.Context, id int64, enable bool, merchantID int64) (*model.SubChannel, error) {
	sc, err := s.Get(ctx, id, merchantID)
	if err != nil {
		return nil, err
	}
	if merchantID != 0 && sc.Source != model.SubSourceMerchant && enable {
		// 平台添加的子通道商户可以停用（自己的收款参数，出问题时能先止损），但不能自行启用
		return nil, errPlatformSub
	}
	to := int16(model.SubChannelOff)
	if enable {
		to = model.SubChannelOn
		if merchantID != 0 {
			if sc.AdminLocked {
				return nil, model.Rejected("该子通道已被平台停用，请联系平台")
			}
			c, _, err := s.SubInputs(ctx, sc.ChannelID)
			if err != nil {
				return nil, err
			}
			if !s.SelfServiceOpen(ctx) || !selfServiceChannel(c) {
				return nil, model.Rejected("该通道不支持自助启用子通道，请联系平台")
			}
			switch sc.Status {
			case model.SubChannelRejected:
				return nil, model.Rejected("该子通道已被驳回，请修改参数后重新提交")
			case model.SubChannelPending:
				return nil, model.Rejected("该子通道正在等待审核")
			}
			if s.reviewOn(ctx) && sc.Status != model.SubChannelOn {
				to = model.SubChannelPending
			}
		}
	}
	if enable {
		if err := s.checkStored(ctx, sc); err != nil {
			return nil, err
		}
	}
	f := store.Fields{"status": to}
	if merchantID == 0 {
		f["admin_locked"] = !enable
	}
	if sc.Status == to && (merchantID != 0 || sc.AdminLocked == !enable) {
		return sc, nil
	}
	if _, err := store.SubChannelUpdate(ctx, s.d.Pool, id, f); err != nil {
		return nil, err
	}
	s.invalidate(ctx)
	return s.Get(ctx, id, 0)
}

// Review 审核待审核的子通道：通过后启用，驳回时记录原因。
func (s *Service) Review(ctx context.Context, id int64, approve bool, note string) (*model.SubChannel, error) {
	sc, err := s.Get(ctx, id, 0)
	if err != nil {
		return nil, err
	}
	if sc.Status != model.SubChannelPending {
		return nil, model.Rejected("该子通道不在待审核状态")
	}
	note = strings.TrimSpace(note)
	if utf8.RuneCountInString(note) > maxRemarkRunes {
		return nil, model.BadRequest("审核意见过长（最多 %d 个字）", maxRemarkRunes)
	}
	to := int16(model.SubChannelOn)
	if !approve {
		if note == "" {
			return nil, model.BadRequest("请填写驳回原因")
		}
		to = model.SubChannelRejected
	} else if err := s.checkStored(ctx, sc); err != nil {
		return nil, err
	}
	if _, err := store.SubChannelUpdate(ctx, s.d.Pool, id, store.Fields{"status": to, "review_note": note}); err != nil {
		return nil, err
	}
	s.invalidate(ctx)
	return s.Get(ctx, id, 0)
}

// Delete 删除子通道。有订单用过的不能删除（之后的退款、查单还需要它的参数），请改为停用。
func (s *Service) Delete(ctx context.Context, id, merchantID int64) (*model.SubChannel, error) {
	sc, err := s.Get(ctx, id, merchantID)
	if err != nil {
		return nil, err
	}
	used, err := store.SubChannelInUse(ctx, s.d.Pool, id)
	if err != nil {
		return nil, err
	}
	if used {
		return nil, model.Rejected("已有订单使用过该子通道，不能删除，请改为停用")
	}
	if _, err := store.SubChannelDelete(ctx, s.d.Pool, id); err != nil {
		return nil, err
	}
	s.invalidate(ctx)
	return sc, nil
}

// Features 是通道上与分账、子通道有关的开关；nil 表示不修改。
type Features struct {
	ProfitSharing  *bool
	SubRequired    *bool
	SubSelfService *bool
}

// SetChannelFeatures 修改通道的分账 / 子通道开关并使通道缓存失效。
//
//   - 开启分账要求插件支持分账；
//   - 开启「必须使用子通道」「允许商户自助添加子通道」要求插件声明了可覆盖的输入项；
//   - 「允许商户自助添加子通道」只能在商户直清通道上开启。
func (s *Service) SetChannelFeatures(ctx context.Context, channelID int64, f Features) (*model.Channel, error) {
	c, err := store.ChannelGet(ctx, s.d.Pool, channelID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, model.NotFound("通道不存在")
		}
		return nil, err
	}
	p, ok := channel.Get(c.Plugin)
	if f.ProfitSharing != nil && *f.ProfitSharing {
		if !ok {
			return nil, model.Rejected("该通道的插件未启用")
		}
		if _, can := p.(channel.ProfitSharer); !can {
			return nil, model.Rejected("该通道的插件不支持分账")
		}
	}
	wantSub := (f.SubRequired != nil && *f.SubRequired) || (f.SubSelfService != nil && *f.SubSelfService)
	if wantSub {
		if _, _, err := pluginOf(c); err != nil {
			return nil, err
		}
	}
	if f.SubSelfService != nil && *f.SubSelfService && c.Mode != model.ChannelModeDirect {
		return nil, model.Rejected("只有商户直清通道才能允许商户自助添加子通道（平台代收通道的款项必须进入平台账户）")
	}
	if f.ProfitSharing == nil && f.SubRequired == nil && f.SubSelfService == nil {
		return c, nil
	}
	if _, err := store.ChannelSetFeatures(ctx, s.d.Pool, channelID, f.ProfitSharing, f.SubRequired, f.SubSelfService); err != nil {
		return nil, err
	}
	if s.d.Trade != nil {
		s.d.Trade.InvalidateChannels(ctx)
	}
	return store.ChannelGet(ctx, s.d.Pool, channelID)
}

func (s *Service) invalidate(ctx context.Context) {
	if s.d.Trade != nil {
		s.d.Trade.InvalidateSubChannels(ctx)
	}
}
