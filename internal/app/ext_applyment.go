package app

import "github.com/nodeloc/goepay/internal/service/applyment"

// buildApplyment 构造商户进件服务。进件完成后通过子通道服务自动创建子通道，
// 因此需在 buildProfitShare 之后调用。进件插件在 cmd/goepay 的 registerPlugins 中注册。
func (a *App) buildApplyment() {
	a.Applyment = applyment.New(applyment.Deps{
		Pool: a.Pool, Cache: a.Cache, Secret: a.Secret, Conf: a.Conf, Logger: a.Logger, Now: a.Now,
		IDGen: a.IDGen, Ledger: a.Ledger, SubChannel: a.SubChannel, SiteURL: a.SiteURL,
	})
}
