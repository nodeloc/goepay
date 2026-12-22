// Package alipay 实现支付宝官方通道（OpenAPI，RSA2 密钥/证书两种加签方式）。
//
// 只使用标准库实现请求构造、签名、验签与证书序列号算法。
// 每次调用从 *channel.Channel 解析密钥，不缓存任何商户密钥；唯一的进程内状态是证书模式下
// 校验通过的「轮换后的支付宝公钥证书」（公开信息，见 certrotate.go）。
//
// 文件组织（各通道插件保持一致，便于对照着新增通道）：
//
//	plugin.go       插件结构体、New、Info（参数表单与子产品定义）
//	client.go       通道参数解析、签名/验签、与上游的 HTTP 往来
//	cert.go         证书模式的序列号算法（本通道特有）
//	certrotate.go   证书模式下支付宝公钥证书轮换：下载、校验签发链、缓存
//	submit.go       Submit：按 Method × Device × 子产品选择支付场景
//	scanpay.go      付款码支付：结果未知时的查单与撤销
//	notify.go       Notify / Return：异步通知与同步跳转的验签解析
//	query.go        Query / Close
//	refund.go       Refund / RefundQuery
//	transfer.go     Transfer / TransferQuery / Balance
//	profitshare.go  分账：接收方绑定 / 分账 / 查询 / 回退 / 完结
//	complaint.go    交易投诉：列表 / 回复 / 提交处理结果
//
// 服务商模式（第三方应用代商户收款）：通道参数 app_auth_token（一般由子通道覆盖）非空时，每个请求都带上这个公共参数，
// 应用 APPID 与密钥是第三方应用的；异步通知里的 app_id 仍是第三方应用的 APPID（auth_app_id 才是商户的），校验规则不变。
// 没有填写时请求与原来完全一致。
//
// 退款 / 代付的返回约定（三个通道插件一致）：
//   - (Result{Status: Success|Processing|Failed}, nil)：上游给出了明确结论；
//   - (nil, *channel.Error)：请求未发出（参数/配置问题），可直接按失败处理；
//   - (nil, 其它 error)：网络超时、验签失败、上游系统异常等，**结果未知**，
//     调用方应保持「处理中」，用原单号查询或重试，不能当作失败。
package alipay

import (
	"context"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
)

// 子产品（Channel.AppTypes）取值，沿用易支付的编号，便于导入既有通道配置。
const (
	appPC    = "1" // 电脑网站支付
	appWAP   = "2" // 手机网站支付
	appQR    = "3" // 当面付扫码
	appAPP   = "6" // APP 支付
	appJSAPI = "7" // JSAPI 支付
)

// Plugin 是支付宝官方通道插件。
type Plugin struct {
	deps channel.Deps

	// alipayCerts 缓存轮换后、已通过根证书校验的支付宝公钥证书（键含信任范围与序列号，限容量；见 certrotate.go）。
	alipayCerts *certCache

	// 付款码支付结果未知（等待买家付款、系统异常、应答丢失）时的查单与撤销参数，见 scanPay。
	scanFirstWait  time.Duration // 10003（等待买家付款）后首次查单前的等待
	scanInterval   time.Duration // 查单间隔
	scanAttempts   int           // 查单次数上限
	scanTimeout    time.Duration // 从提交付款码起算的查单总时长上限
	cancelAttempts int           // 撤销次数上限（retry_flag=Y 或结果未知时重试）
	cancelInterval time.Duration // 撤销重试间隔
	cancelTimeout  time.Duration // 撤销阶段总时长上限（不受原请求取消影响）
	sleep          func(ctx context.Context, d time.Duration) error
}

// New 创建插件。
func New(deps channel.Deps) *Plugin {
	return &Plugin{
		deps:        deps.WithDefaults(),
		alipayCerts: newCertCache(),
		// 等待买家付款时每 5 秒查一次，累计约 30 秒仍无结论则撤销；撤销按 retry_flag 重试。
		// 总时长取 30 秒也是为了让「提交 + 查单 + 撤销」落在网关 HTTP 写超时（60 秒）之内。
		scanFirstWait:  5 * time.Second,
		scanInterval:   5 * time.Second,
		scanAttempts:   10,
		scanTimeout:    30 * time.Second,
		cancelAttempts: 3,
		cancelInterval: 2 * time.Second,
		cancelTimeout:  20 * time.Second,
		sleep:          chutil.Sleep,
	}
}

// 编译期确认实现了全部约定的可选能力。
var (
	_ channel.Plugin        = (*Plugin)(nil)
	_ channel.Returner      = (*Plugin)(nil)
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
		Name:       "alipay",
		Title:      "支付宝官方支付",
		PayTypes:   []string{"alipay"},
		TransTypes: []string{"alipay", "bank"},
		Inputs: []channel.Input{
			{Key: "sign_type", Sub: true, Label: "接口加签方式", Type: channel.InputRadio, Required: true, Default: "0",
				Options: []channel.Option{{Value: "0", Label: "RSA2密钥"}, {Value: "1", Label: "RSA2证书"}}},
			{Key: "appid", Sub: true, Label: "应用APPID", Type: channel.InputText, Required: true},
			{Key: "appsecret", Sub: true, Label: "应用私钥", Type: channel.InputTextarea, Required: true, Secret: true,
				Note: "PKCS#1 或 PKCS#8 均可，带不带 PEM 头尾、换行均可"},
			{Key: "appkey", Sub: true, Label: "支付宝公钥", Type: channel.InputTextarea, Required: true, ShowIf: "sign_type=0",
				Note: "注意是「支付宝公钥」而不是应用公钥；填错可以发起支付但无法验签回调"},
			{Key: "app_cert", Sub: true, Label: "应用公钥证书", Type: channel.InputTextarea, Required: true, ShowIf: "sign_type=1",
				Note: "粘贴 appCertPublicKey_*.crt 的全部内容"},
			{Key: "alipay_cert", Sub: true, Label: "支付宝公钥证书", Type: channel.InputTextarea, Required: true, ShowIf: "sign_type=1",
				Note: "粘贴 alipayCertPublicKey_RSA2.crt 的全部内容"},
			{Key: "root_cert", Sub: true, Label: "支付宝根证书", Type: channel.InputTextarea, Required: true, ShowIf: "sign_type=1",
				Note: "粘贴 alipayRootCert.crt 的全部内容"},
			{Key: "appmchid", Sub: true, SubIdent: true, SubPayee: true, Label: "卖家支付宝用户ID", Type: channel.InputText,
				Note: "2088 开头，可留空（默认为商户签约账号）；查询账户余额时必填"},
			{Key: "app_auth_token", Sub: true, SubIdent: true, SubPayee: true, Label: "商户授权令牌", Type: channel.InputText, Secret: true,
				Note: "服务商（第三方应用）代商户收款时填写：商户授权给本应用后得到的 app_auth_token，" +
					"填写后所有接口请求都以该商户的身份发起（资金进该商户账户），以上 APPID 与密钥为第三方应用的。普通商户留空；一般在子通道中填写"},
			{Key: "gateway_url", Label: "网关地址", Type: channel.InputText,
				Note: "可留空，默认 " + defaultGateway + "；沙箱环境填沙箱网关"},
		},
		AppTypes: []channel.Option{
			{Value: appPC, Label: "电脑网站支付"},
			{Value: appWAP, Label: "手机网站支付"},
			{Value: appQR, Label: "当面付扫码"},
			{Value: appAPP, Label: "APP支付"},
			{Value: appJSAPI, Label: "JSAPI支付"},
		},
		Note: "选择可用的接口，只能选择已经签约的产品，否则会无法支付！转账到支付宝/银行卡要求使用「RSA2证书」加签方式。",
		// 异步通知、查单、付款码应答都带 total_amount（缺失或为 0 时插件直接报错）：网关把没有金额的支付结果视为不一致
		ReportsAmount: true,
		GlobalTradeNo: true,
	}
}
