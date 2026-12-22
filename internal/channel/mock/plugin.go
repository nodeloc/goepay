// Package mock 是测试通道：不连接任何上游，用通道参数里的开关模拟各种支付、退款、代付结果，
// 是资金流程端到端测试的基石。它只应在显式开启时注册，生产环境默认关闭。
//
// 文件组织（各通道插件保持一致）：
//
//	plugin.go       插件结构体、New、Info
//	client.go       通道参数读取、通知签名（SignNotify）与验签
//	submit.go       Submit：按 Method × Device 返回不同类型，覆盖网关的所有分支
//	notify.go       Notify
//	query.go        Query / Close
//	refund.go       Refund / RefundQuery
//	transfer.go     Transfer / TransferQuery / Balance
//	complaint.go    ListComplaints / ReplyComplaint / CompleteComplaint
//	profitshare.go  分账：接收方 / 分账 / 查询 / 回退 / 完结
//
// 模拟支付的流程：Submit 返回 {SiteURL}pay/mock/{trade_no}（二维码或跳转）；买家页上点「模拟支付成功」时，
// 平台用通道的 secret 调用 SignNotify 生成带签名的参数并 POST 到订单的 NotifyURL，Notify 验签后返回支付结果。
package mock

import (
	"sync"

	"github.com/nodeloc/goepay/internal/channel"
)

// Plugin 是测试通道插件。
type Plugin struct {
	deps channel.Deps

	// 投诉的处理记录与分账记录保存在进程内存中。这是「插件无状态」约定的唯一例外：
	// 真实通道的投诉、分账状态存在上游，而 mock 没有上游，只能自己记住这些操作；
	// 这里不保存任何密钥，进程重启后恢复为初始样例。
	mu         sync.Mutex
	complaints map[complaintKey]*complaintState
	share      shareState
}

// New 创建插件。
func New(deps channel.Deps) *Plugin {
	return &Plugin{deps: deps.WithDefaults(), complaints: map[complaintKey]*complaintState{}, share: newShareState()}
}

// 编译期确认实现了全部可选能力。
var (
	_ channel.Plugin        = (*Plugin)(nil)
	_ channel.Querier       = (*Plugin)(nil)
	_ channel.Closer        = (*Plugin)(nil)
	_ channel.Refunder      = (*Plugin)(nil)
	_ channel.RefundQuerier = (*Plugin)(nil)
	_ channel.Transferer    = (*Plugin)(nil)
	_ channel.Complainer    = (*Plugin)(nil)
	_ channel.ProfitSharer  = (*Plugin)(nil)
)

var resultOptions = []channel.Option{
	{Value: "success", Label: "成功"},
	{Value: "processing", Label: "处理中"},
	{Value: "fail", Label: "失败"},
}

// refundResultOptions 是退款结果的选项：比通用结果多一个「异常」（资金已扣出但没退到买家，转人工）。
var refundResultOptions = append(append([]channel.Option{}, resultOptions...), channel.Option{Value: "abnormal", Label: "异常（转人工）"})

// refundQueryOptions 是退款查询结果的选项：另有「查不到」（与明确失败区分，见 channel.RefundResult.NotFound）。
var refundQueryOptions = append(append([]channel.Option{}, refundResultOptions...), channel.Option{Value: "notfound", Label: "查不到"})

var yesNo = []channel.Option{{Value: "0", Label: "否"}, {Value: "1", Label: "是"}}

// Info 返回插件描述。
func (p *Plugin) Info() channel.Info {
	return channel.Info{
		Name:       "mock",
		Title:      "测试通道（模拟支付）",
		PayTypes:   []string{"alipay", "wxpay", "qqpay", "bank"},
		TransTypes: []string{"alipay", "wxpay", "bank"},
		Inputs: []channel.Input{
			{Key: "secret", Sub: true, Label: "通知签名密钥", Type: channel.InputText, Required: true, Secret: true,
				Note: "模拟支付通知使用的 HMAC-SHA256 密钥，随意填写一段足够长的随机字符串"},
			{Key: "submit_result", Label: "下单结果", Type: channel.InputSelect, Default: "",
				Options: []channel.Option{
					{Value: "", Label: "自动（按接口类型与设备）"},
					{Value: "qrcode", Label: "固定返回二维码"},
					{Value: "jump", Label: "固定返回跳转"},
					{Value: "html", Label: "固定返回表单"},
					{Value: "error", Label: "下单失败"},
				}},
			{Key: "need_openid", Label: "微信内要求 openid", Type: channel.InputRadio, Default: "0", Options: yesNo,
				Note: "开启后，微信内未带 openid 的下单返回「需要授权」，用于测试公众号授权流程"},
			{Key: "query_paid", Label: "查单结果为已支付", Type: channel.InputRadio, Default: "0", Options: yesNo},
			{Key: "refund_result", Sub: true, SubIdent: true, Label: "退款结果", Type: channel.InputSelect, Default: "success", Options: refundResultOptions},
			{Key: "refund_query_result", Label: "退款查询结果", Type: channel.InputSelect, Default: "success", Options: refundQueryOptions,
				Note: "退款结果为「处理中」时，后续查询返回的状态"},
			{Key: "transfer_result", Label: "代付结果", Type: channel.InputSelect, Default: "success", Options: resultOptions,
				Note: "收款账号以 fail 开头固定失败；以 pending 开头先处理中、查询时成功；pendingfail 开头查询时失败；pendingforever 开头一直处理中"},
			{Key: "balance", Label: "账户余额", Type: channel.InputText, Default: defaultBalance, Note: "余额查询返回的金额（元）"},
			{Key: "sub_mchid", Sub: true, SubIdent: true, SubPayee: true, Label: "子商户号（模拟）", Type: channel.InputText,
				Note: "模拟服务商模式：填写后原样回显在下单结果中（二维码/跳转地址的查询串、JSAPI/APP 调起参数），用于验证子商户参数是否送达上游"},
			{Key: "app_auth_token", Sub: true, SubIdent: true, SubPayee: true, Label: "商户授权令牌（模拟）", Type: channel.InputText,
				Note: "模拟支付宝第三方应用授权：同上原样回显。测试通道不会把它发往任何地方，请勿填写真实令牌"},
			{Key: "complaints", Label: "投诉数据", Type: channel.InputTextarea,
				Note: "JSON 数组，留空使用内置样例。字段：third_id、trade_no、kind、title、content、phone、amount、status、created_at"},
		},
		Note: "仅用于开发与测试：不会产生真实资金流动。请勿在生产环境启用。" +
			"分账结果由接收方账号前缀控制：fail 失败、pending 先处理中后成功、pendingfail 先处理中后失败、returnfail 回退失败。",
		NeedWxMP:   true,
		NeedWxMini: true,
	}
}
