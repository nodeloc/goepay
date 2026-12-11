package app

import (
	"github.com/nodeloc/goepay/internal/service/notice"
	"github.com/nodeloc/goepay/internal/service/smssend"
)

// buildMessaging 构造账户与触达相关的服务：
//   - 短信发送（smssend），注入 account 作为验证码短信的发送能力；
//   - 第三方快捷登录（见 ext_oauth.go）；
//   - 消息通知（notice）：入账事务内登记「支付成功 / 大额订单」事件（SAVEPOINT 内的一次轻量插入，失败不影响入账），
//     其余事件由后台任务采集（见 worker/jobs_messaging.go）。出站请求走防 SSRF 的 NotifyHTTP。
func (a *App) buildMessaging() {
	a.SMS = smssend.New(smssend.Deps{
		Pool: a.Pool, Cache: a.Cache, Secret: a.Secret, Conf: a.Conf, Logger: a.Logger, Now: a.Now,
		Cfg: a.Cfg, HTTP: a.HTTP,
	})
	if a.Cfg.DevSMSEndpoint != "" && !a.Cfg.IsProd() {
		a.SMS.SetEndpoint(a.Cfg.DevSMSEndpoint)
		a.Logger.Warn("短信服务商接口已指向开发联调地址（GOEPAY_DEV_SMS_ENDPOINT），仅限开发测试")
	}
	a.Account.SetSMS(a.SMS)
	a.buildOAuth()
	a.Notice = notice.New(notice.Deps{
		Pool: a.Pool, Cache: a.Cache, Secret: a.Secret, Conf: a.Conf, Logger: a.Logger, Now: a.Now,
		Cfg: a.Cfg, HTTP: a.NotifyHTTP, Mail: a.Account.SendNoticeMail,
	})
	a.Trade.OnPaidTx("notice", a.Notice.PaidTx)
}
