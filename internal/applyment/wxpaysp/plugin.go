// Package wxpaysp 实现微信支付服务商「特约商户进件」（APIv3 applyment4sub）。
//
// 平台作为微信支付服务商，替商户提交进件资料；审核通过、商户签约后得到特约商户号 sub_mchid，
// 平台随即为商户创建子通道（sub_mchid 覆盖到服务商模式的 wxpayn 通道上），之后以服务商身份替其收款。
//
// 接口（均以关联的 wxpayn 通道——服务商自己的商户号——签名）：
//
//	提交申请单   POST /v3/applyment4sub/applyment/
//	查询申请单   GET  /v3/applyment4sub/applyment/business_code/{business_code}
//	图片上传     POST /v3/merchant/media/upload
//	银行 / 支行  GET  /v3/capital/capitallhh/banks/{personal,corporate}-banking、…/search-banks-by-bank-account、
//	             …/banks/{bank_alias_code}/branches；城市 …/areas/provinces、…/provinces/{code}/cities
//	违规通知     POST/GET/PUT /v3/merchant-risk-manage/violation-notifications（登记回调地址），回调事件 VIOLATION.*
//
// 敏感字段（姓名、证件号、证件地址、银行户名与账号、手机号、邮箱）用微信支付公钥 / 平台证书 RSA-OAEP 加密，
// 请求头 Wechatpay-Serial 声明所用公钥；签名、验签、加密全部复用 internal/channel/wxpayn。
//
// 支持的主体：个体工商户、企业（经营者证件为中国大陆居民身份证）。政府机关、事业单位、其它组织、小微商户、
// 最终受益人信息、特殊行业资质与优惠费率活动不在本插件范围内（可在上游商户平台补充）。
package wxpaysp

import (
	"context"
	"sync"
	"time"

	"github.com/nodeloc/goepay/internal/applyment"
	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/wxpayn"
)

// 主体类型（subject_type）。
const (
	SubjectIndividual = "SUBJECT_TYPE_INDIVIDUAL"
	SubjectEnterprise = "SUBJECT_TYPE_ENTERPRISE"
)

// 结算账户类型（bank_account_type）。
const (
	AccountCorporate = "BANK_ACCOUNT_TYPE_CORPORATE"
	AccountPersonal  = "BANK_ACCOUNT_TYPE_PERSONAL"
)

// Plugin 是微信支付特约商户进件插件。
type Plugin struct {
	wx   *wxpayn.Plugin
	deps channel.Deps

	mu    sync.Mutex
	cache map[string]cacheEntry // 银行列表、城市列表等公开字典（不含任何商户数据）
}

type cacheEntry struct {
	at   time.Time
	data any
}

// New 创建插件。wx 为空时用 deps 新建一个 wxpayn 实例（复用其签名、验签、证书与加密工具）。
func New(deps channel.Deps, wx *wxpayn.Plugin) *Plugin {
	deps = deps.WithDefaults()
	if wx == nil {
		wx = wxpayn.New(deps)
	}
	return &Plugin{wx: wx, deps: deps, cache: map[string]cacheEntry{}}
}

var (
	_ applyment.Plugin          = (*Plugin)(nil)
	_ applyment.Directory       = (*Plugin)(nil)
	_ applyment.Notifier        = (*Plugin)(nil)
	_ applyment.ChannelActioner = (*Plugin)(nil)
)

// Info 返回插件描述。
func (p *Plugin) Info() applyment.Info {
	return applyment.Info{
		Name:           "wxpay_sp",
		Title:          "微信支付特约商户进件",
		ChannelPlugins: []string{"wxpayn"},
		Inputs: []channel.Input{
			{Key: "settlement_id_individual", Label: "个体工商户结算规则ID", Type: channel.InputText, Required: true,
				Note: "入驻结算规则 ID（settlement_id），按商户所属行业与费率在微信支付《费率结算规则对照表》中查询"},
			{Key: "settlement_id_enterprise", Label: "企业结算规则ID", Type: channel.InputText, Required: true,
				Note: "同上，企业主体使用"},
			{Key: "qualification_type", Label: "所属行业", Type: channel.InputText, Required: true,
				Note: "与结算规则对应的行业名称（qualification_type），例如：餐饮、零售批发"},
		},
		MchTypes: []channel.Option{
			{Value: SubjectIndividual, Label: "个体工商户"},
			{Value: SubjectEnterprise, Label: "企业"},
		},
		Note: "关联的支付通道必须是开启了服务商模式的「微信官方支付V3」通道，使用服务商自己的商户号与 API 证书。" +
			"审核通过后需商户超级管理员扫码签约，签约完成即自动创建子通道。" +
			"如需接收商户违规处置通知，请在进件渠道详情中执行「登记违规通知地址」（站点地址须为 https）。",
	}
}

// api 以关联的服务商通道创建 APIv3 调用器。
func (p *Plugin) api(env *applyment.Env) (*wxpayn.API, error) {
	if env == nil || env.Channel == nil {
		return nil, channel.NewError("", "进件渠道未关联支付通道")
	}
	return p.wx.API(env.Channel)
}

// cached 读取 / 写入进程内的公开字典缓存。
func (p *Plugin) cached(key string, ttl time.Duration, load func() (any, error)) (any, error) {
	now := p.deps.Now()
	p.mu.Lock()
	if e, ok := p.cache[key]; ok && now.Sub(e.at) < ttl && now.Sub(e.at) >= 0 {
		p.mu.Unlock()
		return e.data, nil
	}
	p.mu.Unlock()
	v, err := load()
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	p.cache[key] = cacheEntry{at: now, data: v}
	p.mu.Unlock()
	return v, nil
}

// Operations 返回详情页的操作按钮：待验证时的验证链接、待签约时的签约链接。
func (p *Plugin) Operations(app *applyment.Application) []applyment.Operation {
	var ops []applyment.Operation
	if app == nil {
		return ops
	}
	if u, _ := app.Ext["legal_validation_url"].(string); u != "" && app.Status == 2 {
		ops = append(ops, applyment.Operation{Key: "legal_validation", Label: "法人验证", Type: "link", URL: u})
	}
	if u, _ := app.Ext["sign_url"].(string); u != "" && app.Status == 3 {
		ops = append(ops, applyment.Operation{Key: "sign", Label: "去签约", Type: "link", URL: u})
	}
	return ops
}

// Form 返回进件表单。
func (p *Plugin) Form(_ context.Context, _ *applyment.Env, mchType string) (*applyment.Form, error) {
	if mchType != SubjectIndividual && mchType != SubjectEnterprise {
		return nil, channel.NewError("", "不支持的主体类型")
	}
	return buildForm(mchType), nil
}
