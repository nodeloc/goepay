// Package plugins 集中注册内置的进件插件。
package plugins

import (
	"github.com/nodeloc/goepay/internal/applyment"
	"github.com/nodeloc/goepay/internal/applyment/alipayauth"
	"github.com/nodeloc/goepay/internal/applyment/mock"
	"github.com/nodeloc/goepay/internal/applyment/wxpaysp"
	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
)

// RegisterAll 注册内置进件插件：wxpay_sp（微信支付特约商户进件）、alipay_auth（支付宝第三方应用授权）；
// enableMock 为 true（开启了测试通道）时额外注册测试插件 mock。进程启动时调用一次，重复调用会 panic。
func RegisterAll(deps channel.Deps, enableMock bool) {
	deps = deps.WithDefaults()
	deps.HTTP = chutil.NoRedirect(deps.HTTP) // 与支付通道一致：带凭据的请求不跟随重定向
	applyment.Register(wxpaysp.New(deps.WithMetrics("applyment_wxpaysp"), nil))
	applyment.Register(alipayauth.New(deps.WithMetrics("applyment_alipayauth"), nil))
	if enableMock {
		applyment.Register(mock.New())
	}
}
