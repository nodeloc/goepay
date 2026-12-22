// Package paypal 实现 PayPal 通道（REST API：Orders v2 建单与扣款、Payments v2 退款、Webhook 通知）。
//
// 只使用标准库。插件不缓存商户密钥，每次调用从 *channel.Channel 解析通道参数；
// 唯一的进程内状态是 OAuth2 access token 的短缓存（见 client.go 的 tokenCache），
// 它缓存的是上游签发的临时凭证而不是商户密钥，到期前自动刷新。
//
// 文件组织（各通道插件保持一致）：
//
//	plugin.go   插件结构体、New、Info（参数表单）
//	client.go   通道参数解析、OAuth2 token、与上游的 HTTP 往来、金额换算
//	submit.go   Submit：创建 PayPal 订单并跳转到买家确认页
//	notify.go   Notify（Webhook）/ Return（买家回跳后扣款）
//	query.go    Query
//	refund.go   Refund / RefundQuery
//
// 支付流程：PayPal 的订单要经过「买家确认(approve) → 商户扣款(capture)」两步才算支付成功。
// 扣款发生在三个入口，任何一个先到都能完成支付，彼此幂等：
//   - Return：买家确认后跳回平台，插件立即扣款；
//   - Notify：收到 CHECKOUT.ORDER.APPROVED 事件时扣款（买家确认后没有跳回的情况），
//     收到 PAYMENT.CAPTURE.COMPLETED 事件时直接确认支付结果；
//   - Query：网关补单时发现订单已确认未扣款，代为扣款。
//
// PayPal 不能按商户订单号反查订单：Submit 会把 PayPal 订单号放进 PayResult.APITradeNo，
// 网关需保存它并在 Query 时经 Order.APITradeNo 传回；支付成功后的上游单号是扣款单号（capture id），退款按它发起。
//
// 外币：平台订单金额是人民币，通道以配置的货币收款。外币金额 = 人民币金额 ÷ 汇率，
// 对最小货币单位四舍五入（见 chutil.Rate）；汇率留空按 1:1 处理。下单时经 PayResult.FX 报告外币报价，
// 网关存进订单；扣款结果经 PaidInfo.Currency / ForeignAmount 回报，网关按下单时的外币金额严格核对；
// 部分退款使用网关按下单时报价折算好的 RefundRequest.ForeignAmount。
//
// Webhook：PayPal 应用只能登记固定的 Webhook 地址，插件声明 Info.WebhookByChannel，网关为每条通道提供
// /pay/notify/ch/{channel_id}，订单号取自 custom_id（下单时写入的平台订单号）。
//
// 退款的返回约定（各通道插件一致）：
//   - (Result{Status: Success|Processing|Failed}, nil)：上游给出了明确结论；
//   - (nil, *channel.Error)：请求未发出（参数/配置问题），可直接按失败处理；
//   - (nil, 其它 error)：网络超时、5xx、限流、鉴权反复失败等，**结果未知**，
//     调用方应保持「处理中」，用原单号查询或重试，不能当作失败。
//
// RefundQuery 的实现方式比较特别：PayPal 不支持按商户退款单号查询，而退款接口以
// PayPal-Request-Id（= RefundNo）幂等，所以查询就是用相同的 Request-Id 与相同的请求体重放退款请求，
// 上游返回原退款单的最新状态，等价于「用原单号重试」。
package paypal

import (
	"github.com/nodeloc/goepay/internal/channel"
)

const (
	liveAPIBase    = "https://api-m.paypal.com"
	sandboxAPIBase = "https://api-m.sandbox.paypal.com"
)

// Plugin 是 PayPal 通道插件。
type Plugin struct {
	deps   channel.Deps
	tokens *tokenCache
}

// New 创建插件。
func New(deps channel.Deps) *Plugin {
	return &Plugin{deps: deps.WithDefaults(), tokens: newTokenCache()}
}

// 编译期确认实现了全部约定的可选能力。
var (
	_ channel.Plugin        = (*Plugin)(nil)
	_ channel.Returner      = (*Plugin)(nil)
	_ channel.Querier       = (*Plugin)(nil)
	_ channel.Refunder      = (*Plugin)(nil)
	_ channel.RefundQuerier = (*Plugin)(nil)
)

// currencies 是可选的收款货币及其小数位数。PayPal 对匈牙利福林、日元、新台币不接受小数金额。
var currencies = []struct {
	code     string
	label    string
	decimals int
}{
	{"USD", "美元 (USD)", 2},
	{"EUR", "欧元 (EUR)", 2},
	{"GBP", "英镑 (GBP)", 2},
	{"HKD", "港币 (HKD)", 2},
	{"JPY", "日元 (JPY)", 0},
	{"CNY", "人民币 (CNY)", 2},
	{"AUD", "澳元 (AUD)", 2},
	{"CAD", "加拿大元 (CAD)", 2},
	{"SGD", "新加坡元 (SGD)", 2},
	{"TWD", "新台币 (TWD)", 0},
	{"NZD", "新西兰元 (NZD)", 2},
	{"CHF", "瑞士法郎 (CHF)", 2},
	{"SEK", "瑞典克朗 (SEK)", 2},
	{"NOK", "挪威克朗 (NOK)", 2},
	{"DKK", "丹麦克朗 (DKK)", 2},
	{"PLN", "波兰兹罗提 (PLN)", 2},
	{"CZK", "捷克克朗 (CZK)", 2},
	{"HUF", "匈牙利福林 (HUF)", 0},
	{"ILS", "以色列新谢克尔 (ILS)", 2},
	{"MXN", "墨西哥比索 (MXN)", 2},
	{"BRL", "巴西雷亚尔 (BRL)", 2},
	{"MYR", "马来西亚林吉特 (MYR)", 2},
	{"PHP", "菲律宾比索 (PHP)", 2},
	{"THB", "泰铢 (THB)", 2},
}

// currencyDecimals 返回货币的小数位数；不在支持列表内时 ok=false。
func currencyDecimals(code string) (decimals int, ok bool) {
	for _, c := range currencies {
		if c.code == code {
			return c.decimals, true
		}
	}
	return 0, false
}

// Info 返回插件描述。
func (p *Plugin) Info() channel.Info {
	opts := make([]channel.Option, 0, len(currencies))
	for _, c := range currencies {
		opts = append(opts, channel.Option{Value: c.code, Label: c.label})
	}
	return channel.Info{
		Name:     "paypal",
		Title:    "PayPal",
		PayTypes: []string{"paypal"},
		Inputs: []channel.Input{
			{Key: "client_id", Label: "Client ID", Type: channel.InputText, Required: true,
				Note: "PayPal 开发者后台 REST 应用的 Client ID"},
			{Key: "client_secret", Label: "Client Secret", Type: channel.InputText, Required: true, Secret: true},
			{Key: "mode", Label: "运行环境", Type: channel.InputSelect, Required: true, Default: "live",
				Options: []channel.Option{{Value: "live", Label: "正式环境"}, {Value: "sandbox", Label: "沙箱环境"}}},
			{Key: "currency", Label: "收款货币", Type: channel.InputSelect, Required: true, Default: "USD", Options: opts},
			{Key: "exchange_rate", Label: "汇率", Type: channel.InputText,
				Note: "1 单位外币 = 多少元人民币，如美元填 7.2、日元填 0.047。外币金额 = 人民币金额 ÷ 汇率，四舍五入到该货币的最小单位；留空按 1:1 处理"},
			{Key: "webhook_id", Label: "Webhook ID", Type: channel.InputText,
				Note: "在 PayPal 应用里添加 Webhook（地址为本通道的 Webhook 地址 {站点}/pay/notify/ch/{通道ID}，保存通道后在编辑页可以复制；至少订阅 PAYMENT.CAPTURE.COMPLETED 与 CHECKOUT.ORDER.APPROVED）后得到的 ID；不填则无法验证 Webhook，只能依赖买家回跳完成支付"},
			{Key: "api_base", Label: "接口地址", Type: channel.InputText,
				Note: "可留空，默认按运行环境取 " + liveAPIBase + " 或 " + sandboxAPIBase},
		},
		Note:             "买家在 PayPal 页面确认付款后跳回本站完成扣款；建议同时配置 Webhook（地址为 /pay/notify/ch/{通道ID}），避免买家付款后未跳回导致掉单。订单金额按上方汇率从人民币换算为收款货币。",
		ReportsAmount:    true,
		WebhookByChannel: true,
		GlobalTradeNo:    true,
	}
}
