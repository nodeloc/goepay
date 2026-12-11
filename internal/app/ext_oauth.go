package app

import (
	"github.com/nodeloc/goepay/internal/service/oauthlogin"
	"github.com/nodeloc/goepay/internal/wechat"
)

// buildOAuth 构造第三方快捷登录服务，并注入 account 的「登录后绑定」回调（登录请求附带 bind_ticket 时使用）。
func (a *App) buildOAuth() {
	a.OAuth = oauthlogin.New(oauthlogin.Deps{
		Pool: a.Pool, Cache: a.Cache, Secret: a.Secret, Conf: a.Conf, Logger: a.Logger, Now: a.Now,
		Cfg: a.Cfg, HTTP: a.HTTP, Account: a.Account, Auth: a.Auth,
	})
	if (a.Cfg.DevWechatOpenURL != "" || a.Cfg.DevWechatAPIURL != "") && !a.Cfg.IsProd() {
		a.OAuth.SetWechatClient(wechat.Client{OpenBase: a.Cfg.DevWechatOpenURL, APIBase: a.Cfg.DevWechatAPIURL})
		a.Logger.Warn("微信快捷登录接口已指向开发联调地址（GOEPAY_DEV_WECHAT_*），仅限开发测试")
	}
	a.Account.SetLoginBinder(a.OAuth.BindAfterLogin)
}
