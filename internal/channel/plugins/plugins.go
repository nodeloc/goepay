// Package plugins 集中注册内置的通道插件。
//
// 新增通道时：在 internal/channel/<name>/ 下实现插件，然后在 RegisterAll 里加一行注册即可。
package plugins

import (
	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/alipay"
	"github.com/nodeloc/goepay/internal/channel/epay"
	"github.com/nodeloc/goepay/internal/channel/mock"
	"github.com/nodeloc/goepay/internal/channel/paypal"
	"github.com/nodeloc/goepay/internal/channel/stripe"
	"github.com/nodeloc/goepay/internal/channel/wxpay"
	"github.com/nodeloc/goepay/internal/channel/wxpayn"
)

// RegisterAll 注册全部内置插件：alipay、wxpay（APIv2）、wxpayn（APIv3）、epay、paypal、stripe；
// enableMock 为 true 时额外注册测试通道 mock。
// mock 通道能在没有真实付款的情况下把订单标记为已支付，生产环境必须保持关闭。
//
// 进程启动时调用一次；重复调用会因插件重名而 panic（与 channel.Register 的约定一致）。
func RegisterAll(deps channel.Deps, enableMock bool) {
	deps = deps.WithDefaults()
	channel.Register(alipay.New(deps))
	channel.Register(wxpay.New(deps))
	channel.Register(wxpayn.New(deps))
	channel.Register(epay.New(deps))
	channel.Register(paypal.New(deps))
	channel.Register(stripe.New(deps))
	if enableMock {
		channel.Register(mock.New(deps))
	}
}
