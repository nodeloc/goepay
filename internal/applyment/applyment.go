// Package applyment 定义商户进件插件的统一接口与注册表。
//
// 进件 = 平台以服务商身份替商户向上游（微信支付、支付宝……）申请收款资质。一个进件插件负责：
//   - 给出进件表单（Form：分步、字段类型、校验规则），前端据此动态渲染；
//   - 把表单数据转换成上游报文并提交（Submit），查询审核进度（Query）；
//   - 可选：银行 / 支行 / 地区字典、渠道级操作（如登记回调地址）、上游回调（管控通知、授权回调）。
//
// 与通道插件（internal/channel）相同的约定：
//   - 插件无状态，不访问数据库；参数经 Env 传入，进件材料经 Files 读取；
//   - 出站请求复用关联支付通道插件的 HTTP 客户端与签名工具；
//   - 返回值三态：(结果, nil) 上游给出明确结论；(nil, *channel.Error) 请求没有被上游受理（参数 / 配置问题或上游明确拒绝），
//     可以让用户修改后重试；(nil, 其它 error) 结果未知——调用方必须保持「已提交」并靠 Query 收敛，绝不能重复提交。
//
// 状态机、收费、子通道创建等业务规则在 service/applyment，本包只定义接口。
package applyment

import (
	"context"
	"sort"
	"sync"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
)

// Info 是进件插件的静态描述。
type Info struct {
	Name           string           `json:"name"`            // 唯一标识，如 wxpay_sp
	Title          string           `json:"title"`           // 如 微信支付特约商户进件
	ChannelPlugins []string         `json:"channel_plugins"` // 关联的支付通道必须使用这些通道插件之一
	Inputs         []channel.Input  `json:"inputs"`          // 进件渠道参数（后台配置，密文存储）
	MchTypes       []channel.Option `json:"mch_types"`       // 可申请的主体类型
	Note           string           `json:"note,omitempty"`
}

// MchTypeLabel 返回主体类型的中文名；未知时返回原值。
func (i Info) MchTypeLabel(v string) string {
	for _, o := range i.MchTypes {
		if o.Value == v {
			return o.Label
		}
	}
	return v
}

// HasMchType 判断主体类型是否受支持。
func (i Info) HasMchType(v string) bool {
	for _, o := range i.MchTypes {
		if o.Value == v {
			return true
		}
	}
	return false
}

// Env 是一次插件调用的环境：进件渠道参数与关联的支付通道（均已解密）。
type Env struct {
	ApplyChannelID int64
	Config         map[string]string // 进件渠道参数
	Channel        *channel.Channel  // 关联的支付通道（服务商自己的参数）
	NotifyURL      string            // 本进件渠道的回调地址：{site}applyment/notify/{apply_channel_id}
	SiteURL        string            // 站点根地址，以 / 结尾

	// State 签发授权回调携带的一次性标识：短时有效、同一张申请只有最近签发的一个有效。
	// 只应在已通过身份验证的操作（提交、Operate）里调用；存不下来时返回错误。
	State func(applyNo string) (string, error)
	// StateTTL 是 State 的有效期，插件据此告诉前端链接何时失效。
	StateTTL time.Duration
	// CheckState 核销回调带回的标识并找回申请单号。每个标识只能核销一次：应当在其它参数都校验过之后再调用。
	CheckState func(state string) (applyNo string, ok bool)
}

// Cfg 读取进件渠道参数。
func (e *Env) Cfg(key string) string {
	if e == nil || e.Config == nil {
		return ""
	}
	return e.Config[key]
}

// Application 是插件可见的一张进件申请。
type Application struct {
	MerchantID int64
	ApplyNo    string // 平台申请单号，作为上游的业务申请编号（幂等键）
	ThirdID    string // 上游申请单号
	MchType    string
	MchName    string
	SubMchID   string
	Status     int16
	Info       map[string]any    // 表单数据（已解密）
	Secrets    map[string]string // 上游下发、需加密保存的凭据（如授权令牌）
	Ext        map[string]any    // 非敏感的上游信息（签约链接、驳回明细……）
}

// Str 读取表单里的字符串值。
func (a *Application) Str(key string) string {
	if a == nil {
		return ""
	}
	return Str(a.Info, key)
}

// File 是一份进件材料（明文内容）。
type File struct {
	ID         string
	Name       string
	Mime       string
	Data       []byte
	UpstreamID string
}

// Files 由调用方提供：按文件 ID 读取当前商户在本进件渠道下上传的材料。
type Files interface {
	Get(ctx context.Context, id string) (*File, error)
	SetUpstream(ctx context.Context, id, upstreamID string) error
}

// SubmitRequest 是提交进件的入参。
type SubmitRequest struct {
	Env   *Env
	App   *Application
	Files Files
}

// Result 是提交 / 查询 / 回调得到的上游状态。零值字段表示「没有变化」。
type Result struct {
	Status   int16  // model.ApplyXxx
	ThirdID  string // 上游申请单号
	SubMchID string // 子商户号 / 授权方标识（不得放令牌）
	SignURL  string // 签约 / 授权 / 验证链接
	Reason   string // 驳回原因
	Ext      map[string]any
	// Secrets 是需要加密保存的上游凭据（如支付宝 app_auth_token），合并进申请的加密区，不会输出给前端。
	Secrets map[string]string
	// SubConfig 是进件完成后创建子通道时覆盖的通道参数（键必须是关联通道插件声明为可由子通道覆盖的参数）。
	SubConfig map[string]string
	// NotFound：上游没有这张申请（提交结果未知后查询得到），调用方可据此回到草稿、允许重新提交。
	NotFound bool
}

// QueryRequest 是查询进度 / 执行操作的入参。
type QueryRequest struct {
	Env *Env
	App *Application
}

// Operation 是详情页上的操作按钮。
type Operation struct {
	Key     string `json:"key"`
	Label   string `json:"label"`
	Type    string `json:"type"`              // link：打开 URL；action：调用 POST /applyments/{id}/op
	URL     string `json:"url,omitempty"`     // type=link
	Confirm string `json:"confirm,omitempty"` // 执行前的确认提示
}

// Plugin 是所有进件插件必须实现的接口。
type Plugin interface {
	Info() Info
	// Form 返回某主体类型的进件表单。
	Form(ctx context.Context, env *Env, mchType string) (*Form, error)
	// Submit 提交（或驳回后重新提交）进件申请。必须以 App.ApplyNo 幂等。
	Submit(ctx context.Context, req *SubmitRequest) (*Result, error)
	// Query 查询进度。上游没有这张申请时返回 Result{NotFound: true}。
	Query(ctx context.Context, req *QueryRequest) (*Result, error)
	// Operations 返回详情页可用的操作按钮。
	Operations(app *Application) []Operation
}

// Directory 可选：银行、支行、地区字典（表单的 bank / branch / region 字段使用）。
type Directory interface {
	Banks(ctx context.Context, env *Env, accountType, keyword string, page int) ([]Option, bool, error)
	Branches(ctx context.Context, env *Env, bank, city, keyword string, page int) ([]Option, bool, error)
	Regions(ctx context.Context, env *Env, parent string) ([]Option, error)
}

// ExtSignURLExpires 是 Ext 里签约链接的失效时间（RFC3339）；过了这个时间链接不再输出。
const ExtSignURLExpires = "sign_url_expires_at"

// Operator 可选：执行 Operations 里 type=action 的操作，返回新的上游状态（可为 nil）与提示语。
// 已完成的申请重新授权时只返回 SignURL：链接直接交给操作者，不写入申请。
type Operator interface {
	Operate(ctx context.Context, req *QueryRequest, op string) (*Result, string, error)
}

// PayStatusSetter 可选：开关支付时通知上游（多数上游不需要，平台只启停子通道）。
type PayStatusSetter interface {
	SetPayStatus(ctx context.Context, req *QueryRequest, enabled bool) error
}

// ChannelAction 是进件渠道级的操作（如向上游登记回调地址）。
type ChannelAction struct {
	Key     string `json:"key"`
	Label   string `json:"label"`
	Confirm string `json:"confirm,omitempty"`
}

// ChannelActioner 可选：进件渠道级操作。
type ChannelActioner interface {
	ChannelActions() []ChannelAction
	RunChannelAction(ctx context.Context, env *Env, key string) (string, error)
}

// NotifyResult 是上游回调的处理结果。
type NotifyResult struct {
	Ack channel.Ack // 原样返回给上游 / 浏览器的应答
	// Risks 是解析出的管控 / 违规记录（写入 mch_risks）。
	Risks []Risk
	// ApplyNo 与 Update：回调属于某张申请（如授权回调），按 Update 更新其状态。
	ApplyNo string
	Update  *Result
	// Reject 生成「结果没有写入申请」时的应答（msg 可直接展示）；为空时返回通用的失败应答。
	Reject func(msg string) channel.Ack
}

// Risk 是一条上游管控 / 违规处置通知。
type Risk struct {
	ThirdID    string
	SubMchID   string
	MchName    string
	RiskType   string
	RiskDesc   string
	PunishType string
	PunishDesc string
	PunishAt   string // RFC3339，可为空
	RecoverWay string
	RecoverURL string
	Raw        []byte // 解密后的原始内容（加密保存）
}

// Notifier 可选：处理 /applyment/notify/{apply_channel_id} 收到的回调（必须验签 / 校验 state）。
type Notifier interface {
	Notify(ctx context.Context, env *Env, req *channel.NotifyRequest) (*NotifyResult, error)
}

// ---------------------------------------------------------------- 注册表

var (
	mu       sync.RWMutex
	registry = map[string]Plugin{}
)

// Register 注册插件；重名会 panic（属于编程错误）。
func Register(p Plugin) {
	name := p.Info().Name
	mu.Lock()
	defer mu.Unlock()
	if _, dup := registry[name]; dup {
		panic("applyment: duplicate plugin " + name)
	}
	registry[name] = p
}

// Get 按名称取插件。
func Get(name string) (Plugin, bool) {
	mu.RLock()
	defer mu.RUnlock()
	p, ok := registry[name]
	return p, ok
}

// All 返回全部已注册插件的描述，按名称排序。
func All() []Info {
	mu.RLock()
	defer mu.RUnlock()
	out := make([]Info, 0, len(registry))
	for _, p := range registry {
		out = append(out, p.Info())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Reset 清空注册表，仅供测试使用。
func Reset() {
	mu.Lock()
	defer mu.Unlock()
	registry = map[string]Plugin{}
}
