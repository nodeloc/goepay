// Package plugins 集中注册内置的通道插件。
//
// 新增通道时：在 internal/channel/<name>/ 下实现插件，然后在 RegisterAll 里加一行注册即可。
package plugins

import (
	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/alipay"
	"github.com/nodeloc/goepay/internal/channel/bepusdt"
	"github.com/nodeloc/goepay/internal/channel/chutil"
	"github.com/nodeloc/goepay/internal/channel/epay"
	"github.com/nodeloc/goepay/internal/channel/mock"
	"github.com/nodeloc/goepay/internal/channel/paypal"
	"github.com/nodeloc/goepay/internal/channel/stripe"
	"github.com/nodeloc/goepay/internal/channel/wxpay"
	"github.com/nodeloc/goepay/internal/channel/wxpayn"
)

// RegisterAll 注册全部内置插件：alipay、wxpay（APIv2）、wxpayn（APIv3）、epay、paypal、stripe、bepusdt；
// enableMock 为 true 时额外注册测试通道 mock。
// mock 通道能在没有真实付款的情况下把订单标记为已支付，生产环境必须保持关闭。
//
// 进程启动时调用一次；重复调用会因插件重名而 panic（与 channel.Register 的约定一致）。
func RegisterAll(deps channel.Deps, enableMock bool) {
	deps = deps.WithDefaults()
	// 生产环境（AllowInsecureHTTP 为 false）：通道参数里覆盖的接口 / 网关地址必须是 https
	chutil.RequireHTTPS(!deps.AllowInsecureHTTP)
	// 通道请求不跟随重定向：带密钥的请求只发往配置的地址
	deps.HTTP = chutil.NoRedirect(deps.HTTP)
	// 每个插件拿到一个按插件名记录上游耗时与错误的客户端（共享同一个连接池）
	channel.Register(alipay.New(deps.WithMetrics("alipay")))
	channel.Register(wxpay.New(deps.WithMetrics("wxpay")))
	channel.Register(wxpayn.New(deps.WithMetrics("wxpayn")))
	channel.Register(epay.New(deps.WithMetrics("epay")))
	channel.Register(paypal.New(deps.WithMetrics("paypal")))
	channel.Register(stripe.New(deps.WithMetrics("stripe")))
	channel.Register(bepusdt.New(deps.WithMetrics("bepusdt")))
	if enableMock {
		channel.Register(mock.New(deps.WithMetrics("mock")))
	}
}
