// Package epay 对接另一套「易支付」协议的上游（V1 接口：表单参数 + MD5 签名）。
//
// 文件组织（各通道插件保持一致）：
//
//	plugin.go  插件结构体、New、Info
//	client.go  通道参数解析、签名/验签、与上游的 HTTP 往来
//	submit.go  Submit：服务端下单（mapi.php）或跳转到上游收银台（submit.php）
//	notify.go  Notify / Return
//	query.go   Query
//	refund.go  Refund
//
// 协议局限：V1 的退款接口没有「商户退款单号」参数，也没有退款查询接口，
// 因此本插件的退款幂等性取决于上游实现（见 Refund 的说明），也不实现 RefundQuerier。
package epay

import (
	"github.com/nodeloc/goepay/internal/channel"
)

// Plugin 是易支付上游通道插件。
type Plugin struct {
	deps channel.Deps
}

// New 创建插件。
func New(deps channel.Deps) *Plugin {
	return &Plugin{deps: deps.WithDefaults()}
}

// 编译期确认实现了全部约定的可选能力。
var (
	_ channel.Plugin   = (*Plugin)(nil)
	_ channel.Returner = (*Plugin)(nil)
	_ channel.Querier  = (*Plugin)(nil)
	_ channel.Refunder = (*Plugin)(nil)
)

// Info 返回插件描述。
func (p *Plugin) Info() channel.Info {
	return channel.Info{
		Name:     "epay",
		Title:    "易支付上游",
		PayTypes: []string{"alipay", "wxpay", "qqpay", "bank"},
		Inputs: []channel.Input{
			{Key: "apiurl", Label: "接口地址", Type: channel.InputText, Required: true,
				Note: "上游站点根地址，必须以 https:// 开头（仅非生产环境允许 http://）"},
			{Key: "pid", Label: "商户ID", Type: channel.InputText, Required: true},
			{Key: "key", Label: "商户密钥", Type: channel.InputText, Required: true, Secret: true},
		},
		Note: "对接使用易支付 V1（MD5）协议的上游平台。优先调用上游的 mapi.php 直接取得二维码/跳转地址；上游不提供该接口时自动改为跳转到上游收银台。",
		// 通知与查单都带 money（缺失或为 0 时插件直接报错）：网关把没有金额的支付结果视为不一致
		ReportsAmount: true,
	}
}
