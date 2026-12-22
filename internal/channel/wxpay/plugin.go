// Package wxpay 实现微信支付官方通道（APIv2：XML 报文 + MD5 签名，资金类接口使用双向 TLS）。
//
// 只使用标准库。插件无状态，每次调用从 *channel.Channel 解析密钥与证书，不做任何缓存。
//
// 文件组织（各通道插件保持一致）：
//
//	plugin.go    插件结构体、New、Info（参数表单与子产品定义）
//	client.go    通道参数解析、签名/验签、与上游的 HTTP 往来
//	submit.go    Submit：按 Method × Device × 子产品选择支付场景
//	scanpay.go   付款码支付：结果未知时的查单与撤销
//	notify.go    Notify：异步通知的验签解析
//	query.go     Query / Close
//	refund.go    Refund / RefundQuery
//	transfer.go     Transfer / TransferQuery / Balance
//	profitshare.go  分账：接收方、请求分账、查询、回退、完结
//
// 服务商模式：通道参数（一般由子通道覆盖）填写了子商户号 sub_mch_id 时启用。appid / mch_id / 密钥 / 证书是服务商的，
// 下单、查单、关单、付款码、退款、分账都在公共参数里加上 sub_mch_id 与可选的 sub_appid；JSAPI 的 openid 属于子商户
// AppID 时改用 sub_openid。没有子商户号时所有请求与原来完全一致。企业付款始终以服务商商户号进行。
//
// 退款 / 代付 / 分账的返回约定：
//   - (Result{Status: Success|Processing|Failed}, nil)：上游给出了明确结论；
//   - (nil, *channel.Error)：请求未发出（参数/配置问题，如未配置证书），可直接按失败处理；
//   - (nil, 其它 error)：网络超时、验签失败、上游系统异常等，**结果未知**，
//     调用方应保持「处理中」，用原单号查询或重试，不能当作失败。
package wxpay

import (
	"context"
	"io"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
)

// 子产品（Channel.AppTypes）取值，沿用易支付的编号，便于导入既有通道配置。
const (
	appNative = "1" // Native 扫码支付
	appJSAPI  = "2" // JSAPI 支付（公众号 / 小程序）
	appH5     = "3" // H5 支付
	appAPP    = "5" // APP 支付
)

// Plugin 是微信支付官方通道插件。
type Plugin struct {
	deps  channel.Deps
	nonce func() string

	// 付款码支付结果未知（用户输入密码中、系统超时、应答丢失）时的查单与撤销参数，见 scanPay。
	scanFirstWait   time.Duration // USERPAYING 后首次查单前的等待
	scanInterval    time.Duration // 查单间隔
	scanAttempts    int           // 查单次数上限
	scanTimeout     time.Duration // 从提交付款码起算的查单总时长上限
	reverseAttempts int           // 撤销次数上限（应答 recall=Y 或结果未知时重试）
	reverseInterval time.Duration // 撤销重试间隔
	reverseTimeout  time.Duration // 撤销阶段总时长上限（不受原请求取消影响）
	sleep           func(ctx context.Context, d time.Duration) error
}

// Option 调整插件的可注入依赖。
type Option func(*Plugin)

// WithRand 指定随机串的随机源（默认 crypto/rand），测试用它得到可重复的 nonce_str。
func WithRand(r io.Reader) Option {
	return func(p *Plugin) { p.nonce = chutil.NewNonce(r) }
}

// New 创建插件。
func New(deps channel.Deps, opts ...Option) *Plugin {
	p := &Plugin{
		deps:  deps.WithDefaults(),
		nonce: chutil.NewNonce(nil),
		// 官方建议：USERPAYING 等待 5 秒后查单；结果未知时轮询查单，累计约 30 秒仍无结论则撤销
		// （「付款码支付」业务流程图与错误码说明）。总时长取 30 秒也是为了让「提交 + 查单 + 撤销」
		// 落在网关 HTTP 写超时（60 秒）之内。
		scanFirstWait:   5 * time.Second,
		scanInterval:    5 * time.Second,
		scanAttempts:    10,
		scanTimeout:     30 * time.Second,
		reverseAttempts: 3,
		reverseInterval: 2 * time.Second,
		reverseTimeout:  20 * time.Second,
		sleep:           chutil.Sleep,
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
)

// Info 返回插件描述。
func (p *Plugin) Info() channel.Info {
	return channel.Info{
		Name:       "wxpay",
		Title:      "微信官方支付",
		PayTypes:   []string{"wxpay"},
		TransTypes: []string{"wxpay"},
		Inputs: []channel.Input{
			{Key: "appid", Sub: true, Label: "服务号/小程序/开放平台AppID", Type: channel.InputText, Required: true},
			{Key: "appmchid", Sub: true, Label: "商户号", Type: channel.InputText, Required: true},
			{Key: "appkey", Sub: true, Label: "商户API密钥", Type: channel.InputText, Required: true, Secret: true, Note: "APIv2 密钥（32 位）"},
			{Key: "sslcert", Sub: true, Label: "商户证书", Type: channel.InputTextarea, Secret: true,
				Note: "粘贴 apiclient_cert.pem 的全部内容；仅退款、付款码撤销、企业付款需要"},
			{Key: "sslkey", Sub: true, Label: "商户证书私钥", Type: channel.InputTextarea, Secret: true,
				Note: "粘贴 apiclient_key.pem 的全部内容"},
			{Key: "sub_mch_id", Sub: true, SubIdent: true, SubPayee: true, Label: "子商户号", Type: channel.InputText,
				Note: "服务商模式：填写后以上 AppID、商户号、密钥与证书均为服务商的，平台以服务商身份替该特约商户（sub_mch_id）收款。" +
					"普通商户留空；一般在子通道中为每个商户分别填写"},
			{Key: "sub_appid", Sub: true, SubIdent: true, Label: "子商户AppID", Type: channel.InputText,
				Note: "可选，仅服务商模式：子商户的公众号/小程序/移动应用 AppID（sub_appid），须已与子商户号绑定"},
			{Key: "api_base", Label: "接口地址", Type: channel.InputText,
				Note: "可留空，默认 " + defaultAPIBase},
		},
		AppTypes: []channel.Option{
			{Value: appNative, Label: "Native支付"},
			{Value: appJSAPI, Label: "JSAPI支付"},
			{Value: appH5, Label: "H5支付"},
			{Value: appAPP, Label: "APP支付"},
		},
		Note:       "AppID 填写已认证的服务号/小程序/开放平台应用皆可，需要在微信支付商户平台关联该 AppID。JSAPI 支付需为通道绑定公众号或小程序；退款、企业付款、分账等资金操作需要填写 API 证书。",
		NeedWxMP:   true,
		NeedWxMini: true,
		// 支付结果通知、查单、付款码应答都带 total_fee（缺失或为 0 时插件直接报错）：网关把没有金额的支付结果视为不一致
		ReportsAmount: true,
		GlobalTradeNo: true,
	}
}
