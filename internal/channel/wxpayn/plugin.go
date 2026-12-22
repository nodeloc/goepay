// Package wxpayn 实现微信支付官方通道的 APIv3 版本（JSON 报文 + RSA 签名，新开通的商户号默认使用）。
//
// 只使用标准库。插件不缓存任何商户密钥：每次调用都从 *channel.Channel 解析 APIv3 密钥与商户私钥。
// 唯一的进程内缓存是「微信支付平台证书」的公钥（见 cert.go）——那是上游公开下发、用来验证微信签名的公钥，
// 不属于商户机密；使用「微信支付公钥」模式的通道完全不经过这份缓存。
//
// 文件组织（各通道插件保持一致）：
//
//	plugin.go       插件结构体、New、Info（参数表单与子产品定义）
//	client.go       通道参数解析、请求签名、应答验签、敏感字段加解密、与上游的 HTTP 往来
//	cert.go         平台证书的下载、解密与短期缓存（本通道特有）
//	submit.go       Submit：按 Method × Device × 子产品选择支付场景
//	notify.go       Notify：回调验签与 resource 解密
//	query.go        Query / Close
//	refund.go       Refund / RefundQuery
//	transfer.go     Transfer / TransferQuery / Balance（商家转账）
//	profitshare.go  分账：接收方、请求分账、查询、回退、解冻
//	complaint.go    消费者投诉：列表、回复、完结
//	partner.go      服务商模式：partner 接口的路径与身份字段（本通道特有）
//
// 服务商模式（通道参数 sp_mode=1）：appid / appmchid / 密钥是服务商自己的，子商户号 sub_mchid（及可选的 sub_appid）
// 一般由子通道覆盖。下单、查单、关单走 /v3/pay/partner/transactions/…，退款与分账沿用同一路径但带 sub_mchid，
// 回调解密方式不变，只是改为核对 sp_mchid 与 sub_mchid。没有开启服务商模式时，所有请求与原来逐字节一致；
// 开启了却没有子商户号时，支付类操作返回 *channel.Error（请求不发出）。商家转账与投诉始终以服务商商户号进行。
//
// 退款 / 代付 / 分账的返回约定（各通道插件一致）：
//   - (Result{Status: Success|Processing|Failed}, nil)：上游给出了明确结论；
//   - (nil, *channel.Error)：请求未发出（参数/配置问题），可直接按失败处理；
//   - (nil, 其它 error)：网络超时、HTTP 5xx、被限频、应答验签失败等，**结果未知**，
//     调用方应保持「处理中」，用原单号查询或重试，不能当作失败。
package wxpayn

import (
	"io"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
)

// 子产品（Channel.AppTypes）取值，与 APIv2 通道（wxpay）一致，便于迁移通道配置。
const (
	appNative = "1" // Native 扫码支付
	appJSAPI  = "2" // JSAPI 支付（公众号 / 小程序）
	appH5     = "3" // H5 支付
	appAPP    = "5" // APP 支付
)

// Plugin 是微信支付 APIv3 通道插件。
type Plugin struct {
	deps  channel.Deps
	nonce func() string
	certs *certStore
}

// Option 调整插件的可注入依赖。
type Option func(*Plugin)

// WithRand 指定请求随机串的随机源（默认 crypto/rand），测试用它得到可重复的 nonce。
// 敏感字段的 RSA-OAEP 加密始终使用 crypto/rand，不受此选项影响。
func WithRand(r io.Reader) Option {
	return func(p *Plugin) { p.nonce = chutil.NewNonce(r) }
}

// New 创建插件。
func New(deps channel.Deps, opts ...Option) *Plugin {
	p := &Plugin{
		deps:  deps.WithDefaults(),
		nonce: chutil.NewNonce(nil),
		certs: newCertStore(),
	}
	for _, o := range opts {
		o(p)
	}
	return p
}

// 编译期确认实现了全部约定的可选能力。
var (
	_ channel.Plugin        = (*Plugin)(nil)
	_ channel.Querier       = (*Plugin)(nil)
	_ channel.Closer        = (*Plugin)(nil)
	_ channel.Refunder      = (*Plugin)(nil)
	_ channel.RefundQuerier = (*Plugin)(nil)
	_ channel.Transferer    = (*Plugin)(nil)
	_ channel.ProfitSharer  = (*Plugin)(nil)
	_ channel.Complainer    = (*Plugin)(nil)
)

// Info 返回插件描述。
func (p *Plugin) Info() channel.Info {
	return channel.Info{
		Name:       "wxpayn",
		Title:      "微信官方支付V3",
		PayTypes:   []string{"wxpay"},
		TransTypes: []string{"wxpay"},
		Inputs: []channel.Input{
			{Key: "appid", Sub: true, Label: "服务号/小程序/开放平台AppID", Type: channel.InputText, Required: true},
			{Key: "appmchid", Sub: true, Label: "商户号", Type: channel.InputText, Required: true},
			{Key: "apiv3_key", Sub: true, Label: "商户APIv3密钥", Type: channel.InputText, Required: true, Secret: true,
				Note: "在商户平台「API安全」中设置的 32 位密钥，用于解密回调与平台证书"},
			{Key: "mch_serial_no", Sub: true, Label: "商户API证书序列号", Type: channel.InputText, Required: true,
				Note: "商户平台「API安全 → 管理证书」中显示的证书序列号"},
			{Key: "mch_private_key", Sub: true, Label: "商户API私钥", Type: channel.InputTextarea, Required: true, Secret: true,
				Note: "粘贴 apiclient_key.pem 的全部内容"},
			{Key: "wechatpay_public_key_id", Sub: true, Label: "微信支付公钥ID", Type: channel.InputText,
				Note: "以 PUB_KEY_ID_ 开头。新商户号使用「微信支付公钥」验签时填写；留空则使用平台证书模式（自动下载平台证书）"},
			{Key: "wechatpay_public_key", Sub: true, Label: "微信支付公钥", Type: channel.InputTextarea,
				Note: "粘贴 pub_key.pem 的全部内容；填写了公钥ID时必填"},
			{Key: "sp_mode", Label: "服务商模式", Type: channel.InputRadio, Default: "0",
				Options: []channel.Option{{Value: "0", Label: "关闭（普通商户）"}, {Value: "1", Label: "开启（服务商）"}},
				Note: "开启后以上 AppID、商户号与密钥填写服务商自己的，平台以服务商身份通过 partner 接口替子商户下单、退款、分账；" +
					"子商户号通常在子通道中为每个商户分别填写（进件完成后自动填入）"},
			{Key: "sub_mchid", Sub: true, SubIdent: true, SubPayee: true, Label: "子商户号", Type: channel.InputText, ShowIf: "sp_mode=1",
				Note: "服务商模式必填：特约商户的商户号（sub_mchid），纯数字。一般留空，在子通道中填写"},
			{Key: "sub_appid", Sub: true, SubIdent: true, Label: "子商户AppID", Type: channel.InputText, ShowIf: "sp_mode=1",
				Note: "可选：子商户的公众号/小程序/移动应用 AppID（sub_appid），须已与子商户号绑定。" +
					"用子商户公众号或小程序的 openid 下单、APP 支付使用子商户的应用时需要填写"},
			{Key: "transfer_scene_id", Label: "转账场景ID", Type: channel.InputText,
				Note: "仅商家转账需要：商户平台「商家转账」产品中已开通的场景编号，如 1005"},
			{Key: "transfer_scene_report", Label: "转账场景报备信息", Type: channel.InputTextarea,
				Note: "仅商家转账需要：每行一项，格式为「信息类型=信息内容」，须与所选场景要求的报备项一致，例如：岗位类型=推广员"},
			{Key: "api_base", Label: "接口地址", Type: channel.InputText,
				Note: "可留空，默认 " + defaultAPIBase},
		},
		AppTypes: []channel.Option{
			{Value: appNative, Label: "Native支付"},
			{Value: appJSAPI, Label: "JSAPI支付"},
			{Value: appH5, Label: "H5支付"},
			{Value: appAPP, Label: "APP支付"},
		},
		Note: "AppID 填写已认证的服务号/小程序/开放平台应用皆可，需要在微信支付商户平台关联该 AppID。JSAPI 支付需为通道绑定公众号或小程序。" +
			"APIv3 不提供付款码支付。商家转账采用需收款用户确认的新版接口：发起后为处理中，收款用户在微信内确认后才到账。" +
			"服务商模式下商家转账、投诉处理仍以服务商商户号进行。",
		NeedWxMP:   true,
		NeedWxMini: true,
		// 支付回调与查单的交易对象都带 amount.total（缺失或为 0 时插件直接报错）：网关把没有金额的支付结果视为不一致
		ReportsAmount: true,
		GlobalTradeNo: true,
	}
}
