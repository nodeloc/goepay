// Package bepusdt 对接 BEpusdt（自建的加密货币收款网关，USDT / USDC / TRX 等）。
//
// 只使用标准库。插件无状态，每次调用从 *channel.Channel 解析参数，不做任何缓存。
//
// 文件组织（各通道插件保持一致）：
//
//	plugin.go  插件结构体、New、Info（参数表单定义）
//	client.go  通道参数解析、签名 / 验签、与上游的 HTTP 往来
//	submit.go  Submit：创建交易并跳转到 BEpusdt 收银台
//	notify.go  Notify：回调验签与解析
//	query.go   Query / Close
//
// 协议（BEpusdt 的 Epusdt 兼容接口，JSON + MD5 签名）：
//
//	POST /api/v1/order/create-transaction  创建交易，返回收银台地址（签名）
//	POST /api/v1/order/cancel-transaction  取消交易（签名）
//	POST /api/v1/pay/info                  按交易 ID 查询订单状态（无签名，见 query.go）
//	回调：BEpusdt 向 notify_url POST 一段带签名的 JSON，status=2 表示支付成功
//
// 以上接口与报文已在 BEpusdt v1.24.4 上实测；查询订单接口是较新的版本才有的，旧版本上查单与关单不可用（回调不受影响）。
//
// 金额：订单金额以法币（默认人民币）原样交给 BEpusdt，由它按自己的汇率换算成加密货币数量并锁定收款地址；
// 回调 / 查单里的法币金额与订单金额核对一致才入账。加密货币数量由 BEpusdt 决定（同一地址上金额相同的订单会被
// 错开一个最小单位），所以插件不向网关报告外币报价（PayResult.FX），只在日志里记录实付数量与链上交易哈希。
//
// 上游单号：Submit 把 BEpusdt 的交易 ID（trade_id）放进 PayResult.APITradeNo，网关保存后经 Order.APITradeNo
// 传回给 Query / Close；支付成功后 PaidInfo.APITradeNo 仍是这个交易 ID（回调与查单两条路径一致）。
//
// 加密货币收款不可撤销，BEpusdt 也没有退款接口：本插件不实现 Refunder，退款只能线下处理。
package bepusdt

import (
	"github.com/nodeloc/goepay/internal/channel"
)

// Plugin 是 BEpusdt 通道插件。
type Plugin struct {
	deps channel.Deps
}

// New 创建插件。
func New(deps channel.Deps) *Plugin {
	return &Plugin{deps: deps.WithDefaults()}
}

// 编译期确认实现了全部约定的可选能力。
var (
	_ channel.Plugin  = (*Plugin)(nil)
	_ channel.Querier = (*Plugin)(nil)
	_ channel.Closer  = (*Plugin)(nil)
)

// defaultTradeType 是没有指定交易类型时使用的类型（与 BEpusdt 的默认值一致）。
const defaultTradeType = "usdt.trc20"

// tradeTypes 是 BEpusdt 支持的交易类型（币种.网络）。易支付的 BEpusdt 插件直接把它们用作支付方式的调用值，
// 这里同样登记为可绑定的支付方式，从易支付迁移过来的通道不用改动。
var tradeTypes = []string{
	"usdt.trc20", "usdt.erc20", "usdt.bep20", "usdt.polygon", "usdt.arbitrum", "usdt.solana",
	"usdt.aptos", "usdt.xlayer", "usdt.plasma", "usdt.ton",
	"usdc.trc20", "usdc.erc20", "usdc.bep20", "usdc.polygon", "usdc.arbitrum", "usdc.solana",
	"usdc.aptos", "usdc.xlayer", "usdc.base",
	"tron.trx", "ethereum.eth", "bsc.bnb", "ton.gram",
}

// fiats 是 BEpusdt 支持的计价法币。
var fiats = []channel.Option{
	{Value: "CNY", Label: "人民币 (CNY)"},
	{Value: "USD", Label: "美元 (USD)"},
	{Value: "EUR", Label: "欧元 (EUR)"},
	{Value: "GBP", Label: "英镑 (GBP)"},
	{Value: "JPY", Label: "日元 (JPY)"},
}

// Info 返回插件描述。
func (p *Plugin) Info() channel.Info {
	return channel.Info{
		Name:     "bepusdt",
		Title:    "BEpusdt（USDT 等加密货币）",
		PayTypes: append([]string{"usdt", "usdc"}, tradeTypes...),
		Inputs: []channel.Input{
			{Key: "apiurl", Label: "接口地址", Type: channel.InputText, Required: true,
				Note: "BEpusdt 的站点根地址，必须以 https:// 开头（仅非生产环境允许 http://）"},
			{Key: "token", Label: "对接令牌", Type: channel.InputText, Required: true, Secret: true,
				Note: "BEpusdt 后台「系统管理 - 基本设置 - API 设置」里的对接令牌"},
			{Key: "trade_type", Label: "交易类型", Type: channel.InputText,
				Note: "币种.网络，如 usdt.trc20、usdt.bep20、usdc.polygon、tron.trx，完整列表见 BEpusdt 文档。" +
					"留空时：通道的支付方式调用值本身就是交易类型（如 usdt.trc20）则使用它，否则使用 " + defaultTradeType},
			{Key: "fiat", Label: "计价法币", Type: channel.InputSelect, Default: "CNY", Options: fiats,
				Note: "订单金额按哪种法币交给 BEpusdt 换算。平台订单金额是人民币，一般保持人民币"},
			{Key: "rate", Label: "订单汇率", Type: channel.InputText,
				Note: "可留空，使用 BEpusdt 自己的汇率。固定汇率填数字（如 7.4）；在最新汇率上浮动：~1.02 上浮 2%、~0.97 下浮 3%、+0.3 加 0.3、-0.2 减 0.2"},
			{Key: "address", Label: "指定收款钱包", Type: channel.InputText,
				Note: "可留空，由 BEpusdt 从已添加的钱包里自动分配。填写时必须是 BEpusdt 支持的该网络的钱包，填错无法追回"},
			{Key: "timeout", Label: "支付超时（秒）", Type: channel.InputText,
				Note: "可留空，使用 BEpusdt 的默认值。取值 " + timeoutRange + "，超出范围按边界值处理；订单自身的过期时间更早时以订单为准"},
		},
		Note: "买家会跳转到 BEpusdt 的收银台，向页面上的地址转入指定数量的加密货币，链上确认后 BEpusdt 回调本站入账。" +
			"收银台地址由 BEpusdt 返回，请在它的后台正确设置对外访问地址。加密货币收款不可撤销，不支持原路退款。",
		// 回调与查单都带法币金额（缺失或不合法时插件直接报错）：网关把没有金额的支付结果视为不一致
		ReportsAmount: true,
	}
}
