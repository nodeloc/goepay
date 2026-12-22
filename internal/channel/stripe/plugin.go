// Package stripe 实现 Stripe 通道（Checkout Session：跳转到 Stripe 托管的收银页完成付款）。
//
// 只使用标准库。插件无状态，每次调用从 *channel.Channel 解析密钥，不做任何缓存。
//
// 文件组织（各通道插件保持一致）：
//
//	plugin.go   插件结构体、New、Info（参数表单定义）
//	client.go   通道参数解析、货币与金额换算、与上游的 HTTP 往来及错误分类
//	submit.go   Submit：创建 Checkout Session 并跳转
//	notify.go   Notify：Webhook 验签（Stripe-Signature）与事件解析
//	query.go    Query / Close
//	refund.go   Refund / RefundQuery
//
// 上游单号的约定：
//   - Submit 把 Checkout Session 的 id（cs_ 开头）放进 PayResult.APITradeNo，网关保存后经 Order.APITradeNo
//     传回给 Query / Close；网关没有保存时，两者各有一条无状态的兜底路径（见 query.go）。
//   - 支付成功后 PaidInfo.APITradeNo 是 PaymentIntent 的 id（pi_ 开头），退款按它发起。
//
// 外币收款：通道货币不是人民币时，按通道参数 exchange_rate 把订单金额换算成外币
// （外币金额 = 人民币金额 ÷ 汇率，四舍五入到最小货币单位，全程定点运算，见 chutil.Rate）。
// 下单时经 PayResult.FX 报告币种与外币金额，由网关存进订单；通知 / 查单经 PaidInfo.Currency / ForeignAmount
// 回报上游实收，网关按下单时的外币金额严格核对；退款按网关给出的 RefundRequest.ForeignAmount（下单时的比例）发起。
//
// Webhook：Stripe 的 Webhook 端点是固定地址，插件声明 Info.WebhookByChannel，网关为每条通道提供
// /pay/notify/ch/{channel_id}，订单号取自会话的 metadata.trade_no。
//
// 退款的返回约定（各通道插件一致）：
//   - (Result{Status: Success|Processing|Failed}, nil)：上游给出了明确结论；
//   - (nil, *channel.Error)：请求未发出（参数/配置问题），可直接按失败处理；
//   - (nil, 其它 error)：网络超时、HTTP 5xx、限流、幂等键冲突等，**结果未知**，
//     调用方应保持「处理中」，用原单号查询或重试，不能当作失败。
package stripe

import (
	"github.com/nodeloc/goepay/internal/channel"
)

// Plugin 是 Stripe 通道插件。
type Plugin struct {
	deps channel.Deps
}

// New 创建插件。
func New(deps channel.Deps) *Plugin {
	return &Plugin{deps: deps.WithDefaults()}
}

// 编译期确认实现了全部约定的可选能力。
var (
	_ channel.Plugin        = (*Plugin)(nil)
	_ channel.Querier       = (*Plugin)(nil)
	_ channel.Closer        = (*Plugin)(nil)
	_ channel.Refunder      = (*Plugin)(nil)
	_ channel.RefundQuerier = (*Plugin)(nil)
)

// Info 返回插件描述。
func (p *Plugin) Info() channel.Info {
	return channel.Info{
		Name:     "stripe",
		Title:    "Stripe",
		PayTypes: []string{"alipay", "wxpay", "bank", "stripe"},
		Inputs: []channel.Input{
			{Key: "secret_key", Label: "API 密钥（Secret key）", Type: channel.InputText, Required: true, Secret: true,
				Note: "sk_live_ 或 sk_test_ 开头；也可以使用只开放 Checkout、PaymentIntent、Refund 权限的受限密钥"},
			{Key: "webhook_secret", Label: "Webhook 签名密钥", Type: channel.InputText, Secret: true,
				Note: "whsec_ 开头。在 Stripe 后台添加 Webhook 端点（地址为本通道的 Webhook 地址 {站点}/pay/notify/ch/{通道ID}，保存通道后在编辑页可以复制），订阅 checkout.session.completed、checkout.session.async_payment_succeeded、checkout.session.async_payment_failed 事件后获得；不填写则无法验证异步通知，订单只能靠主动查单入账"},
			{Key: "currency", Label: "结算货币", Type: channel.InputText, Default: defaultCurrency,
				Note: "三位字母的货币代码，如 cny、usd、hkd、jpy；暂不支持三位小数货币"},
			{Key: "payment_method_types", Label: "支付方式", Type: channel.InputText,
				Note: "仅对支付方式「stripe」生效：逗号分隔，如 card,alipay,wechat_pay；留空由 Stripe 后台的动态支付方式决定。通道的支付方式为支付宝 / 微信 / 银行卡时固定使用 alipay / wechat_pay / card"},
			{Key: "exchange_rate", Label: "汇率", Type: channel.InputText,
				Note: "1 单位外币 = 多少元人民币（如美元填 7.2）。外币金额 = 人民币金额 ÷ 汇率，四舍五入到最小货币单位；留空按 1:1"},
			{Key: "api_base", Label: "接口地址", Type: channel.InputText,
				Note: "可留空，默认 " + defaultAPIBase},
		},
		Note: "买家会跳转到 Stripe 托管的收银页付款。请在 Stripe 后台把 Webhook 端点指向本通道的 Webhook 地址（/pay/notify/ch/{通道ID}）；" +
			"所选支付方式需已在 Stripe 账户中开通，且支持所填的结算货币。",
		ReportsAmount:    true,
		WebhookByChannel: true,
		GlobalTradeNo:    true,
	}
}
