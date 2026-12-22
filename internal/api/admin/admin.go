// Package admin 是管理后台的 JSON API（前缀 /admin/api）。
//
// 约定（见 docs/architecture.md 7.2 与 docs/CONSOLE_API_ADMIN.md）：
//   - 响应一律用 httpx.OK / httpx.Paged / httpx.Fail；
//   - 每条路由用 a.Auth.RequireAdmin(model.PermXxx) 做权限校验（内含登录与 CSRF 校验）；
//     管理员管理、重新生成平台密钥、以商户身份登录用 a.Auth.RequireSuper；
//   - 敏感操作（调余额、改通道密钥、退款、打款、改商户密钥等）写审计日志；
//   - 动钱、改收款去向、改通道与系统关键配置的路由另挂 h.reauth（二次验证登录密码，带宽限期），
//     管理员账号管理挂 h.reauthAlways（每次都要密码 + 动态码），见 reauth.go；
//   - 处理函数不写 SQL、不写业务规则：业务动作调 service，简单的增删改查调 store。
//
// 静态页面（SPA）由 cmd/goepay 挂在 /admin/ 下，本包只注册 /admin/api/*。
package admin

import (
	"context"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/nodeloc/goepay/internal/app"
	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
)

// Prefix 是管理后台 API 的路由前缀。
const Prefix = "/admin/api"

// Mount 把管理后台 API 路由挂到 r 上。
func Mount(r chi.Router, a *app.App) {
	h := &handler{a: a}
	perm := a.Auth.RequireAdmin // perm() 只要求已登录；perm(p...) 还要求拥有全部权限点
	super := a.Auth.RequireSuper

	r.Route(Prefix, func(r chi.Router) {
		r.Use(noStore)
		r.NotFound(func(w http.ResponseWriter, r *http.Request) {
			httpx.Fail(w, r, model.NotFound("接口不存在"))
		})
		r.MethodNotAllowed(func(w http.ResponseWriter, r *http.Request) {
			httpx.Fail(w, r, model.NewBizError(http.StatusMethodNotAllowed, http.StatusMethodNotAllowed, "不支持的请求方法"))
		})

		// ---------------------------------------------------------------- 1 认证与个人
		loginLimit := httpx.RateLimit(a.Cache, httpx.RateLimitOptions{Name: "admin-login", Limit: 30, Window: time.Minute})
		r.With(loginLimit).Post("/auth/login", h.login)
		r.Post("/auth/logout", h.logout)
		r.With(perm()).Get("/auth/session", h.session)

		r.Route("/profile", func(r chi.Router) {
			r.Use(perm())
			sensitive := h.limit("profile", 20, time.Minute)
			r.With(sensitive).Post("/password", h.changePassword)
			r.With(sensitive).Post("/totp/setup", h.totpSetup)
			r.With(sensitive).Post("/totp/enable", h.totpEnable)
			r.With(sensitive).Post("/totp/disable", h.totpDisable)
			r.Get("/login-logs", h.myLoginLogs)
			r.Get("/sessions", h.mySessions)
			r.Delete("/sessions/{id}", h.revokeMySession)
		})

		// ---------------------------------------------------------------- 17 通用字典
		r.With(perm()).Get("/dict", h.dict)
		r.With(perm()).Get("/dict/enums", h.dictEnums)
		r.With(perm()).Get("/dict/pay-types", h.dictPayTypes)
		r.With(perm()).Get("/dict/channels", h.dictChannels)
		r.With(perm()).Get("/dict/groups", h.dictGroups)
		// 商户搜索能按邮箱 / 手机号片段枚举全站商户：只给本来就要按商户查账、查单的权限点，
		// 风控、投诉、仪表盘这类不需要挑选商户的权限点不在其列
		r.With(perm(), requireAny(
			model.PermMerchantView, model.PermOrderView, model.PermMerchantBalance, model.PermSettleView, model.PermTransferView,
		)).Get("/dict/merchants", h.dictMerchants)
		r.With(perm()).Get("/perms", h.permList)
		r.With(perm()).Get("/badges", h.badges)

		// ---------------------------------------------------------------- 2 仪表盘 / 5 交易统计
		r.Group(func(r chi.Router) {
			r.Use(perm(model.PermDashboardView))
			r.Get("/dashboard", h.dashboard)
			r.Get("/dashboard/trend", h.dashboardTrend)
			r.Get("/stats/report", h.statsReport)
			r.Get("/stats/overview", h.statsOverview)
			r.Get("/stats/trend", h.statsTrend)
			r.With(h.limit("export", 10, time.Minute)).Get("/stats/report/export", h.statsExport)
		})
		r.With(perm(model.PermSystemConfig), h.limit("stats-recalc", 10, time.Minute)).Post("/stats/recalc", h.statsRecalc)

		// ---------------------------------------------------------------- 3 订单 / 4 退款 / 6 通知
		r.Group(func(r chi.Router) {
			r.Use(perm(model.PermOrderView))
			r.Get("/orders", h.orderList)
			r.With(h.limit("export", 10, time.Minute)).Get("/orders/export", h.orderExport)
			r.Get("/orders/{trade_no}", h.orderDetail)
			r.Get("/refunds", h.refundList)
			r.Get("/refunds/{refund_no}", h.refundDetail)
			r.Get("/notify-tasks", h.notifyList)
		})
		r.Group(func(r chi.Router) {
			r.Use(perm(model.PermOrderRefund), h.limit("refund", 60, time.Minute))
			r.With(h.reauth).Post("/orders/{trade_no}/refund", h.orderRefund)
			r.Post("/refunds/{refund_no}/sync", h.refundSync)
			r.With(h.reauth).Post("/refunds/{refund_no}/resolve", h.refundResolve)
		})
		r.Group(func(r chi.Router) {
			r.Use(perm(model.PermOrderOperate), h.limit("order-op", 120, time.Minute))
			r.Post("/orders/{trade_no}/sync", h.orderOp(actOrderSync, func(ctx context.Context, no string) error {
				_, err := a.Trade.SyncUpstream(ctx, no)
				return err
			}))
			r.With(h.reauth).Post("/orders/{trade_no}/settle-foreign", h.orderSettleForeign)
			r.Post("/orders/{trade_no}/renotify", h.orderOp(actOrderRenotify, a.Trade.Renotify))
			r.Post("/orders/{trade_no}/freeze", h.orderOp(actOrderFreeze, a.Trade.Freeze))
			// 解冻把冻结的货款加回商户余额（冻结是保护性操作，不需要）
			r.With(h.reauth).Post("/orders/{trade_no}/unfreeze", h.orderOp(actOrderUnfreeze, a.Trade.Unfreeze))
			r.Post("/orders/{trade_no}/close", h.orderOp(actOrderClose, func(ctx context.Context, no string) error {
				return a.Trade.Close(ctx, 0, no) // merchantID 0：管理员操作，不做归属校验
			}))
			r.Post("/orders/{trade_no}/channel", h.orderChangeChannel)
			r.Post("/notify-tasks/{id}/resend", h.notifyResend)
			r.With(h.limit("notify-batch", 6, time.Minute)).Post("/notify-tasks/resend-failed", h.notifyResendFailed)
		})

		// ---------------------------------------------------------------- 7 商户 / 8 商户组 / 域名 / 邀请码
		r.Group(func(r chi.Router) {
			r.Use(perm(model.PermMerchantView))
			r.Get("/merchants", h.merchantList)
			r.Get("/merchants/{id}", h.merchantDetail)
			r.Get("/merchants/{id}/logs", h.merchantLogs)
			r.Get("/groups", h.groupList)
			r.Get("/groups/{id}", h.groupDetail)
			r.Get("/domains", h.domainList)
			r.Get("/invite-codes", h.inviteList)
		})
		r.Group(func(r chi.Router) {
			r.Use(perm(model.PermMerchantEdit))
			// 新增 / 编辑：改动登录邮箱 / 手机号、签名方式、代付开关、密钥登录、结算账户时另需
			// merchant.security + 本人密码（见 securityChanges）
			r.Post("/merchants", h.merchantCreate)
			r.Put("/merchants/{id}", h.merchantUpdate)
			r.Post("/merchants/{id}/unlock", h.merchantUnlock)
			r.Post("/merchants/{id}/kick", h.merchantKick)

			r.Post("/groups", h.groupCreate)
			r.Put("/groups/{id}", h.groupUpdate)
			r.Delete("/groups/{id}", h.groupDelete)
			r.Put("/groups/{id}/rules", h.groupSetRules)

			r.Post("/domains", h.domainAdd)
			r.Post("/domains/{id}/approve", h.domainReview(model.DomainApproved))
			r.Post("/domains/{id}/reject", h.domainReview(model.DomainRejected))
			r.Delete("/domains/{id}", h.domainDelete)

			r.Post("/invite-codes", h.inviteCreate)
			r.Delete("/invite-codes/{id}", h.inviteDelete)
		})
		// 商户安全设置（高危，可接管商户）：独立权限点，且每次都要再次输入本人登录密码（失败计入限速），写审计
		r.Group(func(r chi.Router) {
			r.Use(perm(model.PermMerchantSecurity), h.limit("merchant-security", 30, time.Minute))
			r.Post("/merchants/{id}/reset-password", h.merchantResetPassword)
			r.Post("/merchants/{id}/reset-key", h.merchantResetKey)
			r.Put("/merchants/{id}/public-key", h.merchantSetPublicKey)
			r.Post("/merchants/{id}/reset-totp", h.merchantResetTOTP)
		})
		r.With(super, h.limit("impersonate", 10, time.Minute)).Post("/merchants/{id}/impersonate", h.merchantImpersonate)

		// ---------------------------------------------------------------- 9 资金明细 / 调账
		r.Group(func(r chi.Router) {
			r.Use(perm(model.PermMerchantBalance))
			r.With(h.limit("balance-adjust", 30, time.Minute), h.reauth).Post("/merchants/{id}/balance", h.merchantAdjustBalance)
			r.Get("/balance-records", h.balanceList)
			r.With(h.limit("export", 10, time.Minute)).Get("/balance-records/export", h.balanceExport)
		})

		// ---------------------------------------------------------------- 10 支付通道 / 11 支付方式、轮询组、公众号·小程序
		r.Group(func(r chi.Router) {
			r.Use(perm(model.PermChannelView))
			r.Get("/plugins", h.pluginList)
			r.Get("/channels", h.channelList)
			r.Get("/channels/{id}", h.channelDetail)
			r.Get("/pay-types", h.payTypeList)
			r.Get("/rolls", h.rollList)
			r.Get("/wx-accounts", h.wxList)
		})
		r.Group(func(r chi.Router) {
			r.Use(perm(model.PermChannelEdit))
			// 通道决定钱收进哪个上游账户、密钥发往哪个地址：写操作与测试下单都要二次验证
			r.With(h.reauth).Post("/channels", h.channelCreate)
			r.With(h.reauth).Put("/channels/{id}", h.channelUpdate)
			r.With(h.reauth).Post("/channels/{id}/status", h.channelSetStatus)
			r.With(h.reauth).Post("/channels/{id}/copy", h.channelCopy)
			r.With(h.reauth).Delete("/channels/{id}", h.channelDelete)
			r.With(h.limit("channel-test", 30, time.Minute), h.reauth).Post("/channels/{id}/test", h.channelTest)

			r.Post("/pay-types", h.payTypeCreate)
			r.Put("/pay-types/{id}", h.payTypeUpdate)
			r.Delete("/pay-types/{id}", h.payTypeDelete)

			r.Post("/rolls", h.rollCreate)
			r.Put("/rolls/{id}", h.rollUpdate)
			r.Delete("/rolls/{id}", h.rollDelete)

			r.With(h.reauth).Post("/wx-accounts", h.wxCreate)
			r.With(h.reauth).Put("/wx-accounts/{id}", h.wxUpdate)
			r.With(h.reauth).Delete("/wx-accounts/{id}", h.wxDelete)
		})
		r.With(perm(model.PermTransferOperate), h.limit("channel-balance", 30, time.Minute)).Get("/channels/{id}/balance", h.channelBalance)

		// ---------------------------------------------------------------- 12 结算
		r.Group(func(r chi.Router) {
			r.Use(perm(model.PermSettleView))
			r.Get("/settlements", h.settlementList)
			r.With(h.limit("export", 10, time.Minute)).Get("/settlements/export", h.settlementExport)
			r.Get("/settlements/{id}", h.settlementDetail)
			r.Get("/settle-batches", h.batchList)
			r.Get("/settle-batches/{batch_no}", h.batchDetail)
			r.With(h.limit("export", 10, time.Minute)).Get("/settle-batches/{batch_no}/export", h.batchExport)
		})
		r.Group(func(r chi.Router) {
			r.Use(perm(model.PermSettleOperate), h.limit("settle-op", 120, time.Minute))
			// 生成结算单（扣商户余额）、标记完成、打款都要二次验证；驳回（钱退回商户余额）与归批（只是分组）不用
			r.With(h.reauth).Post("/settlements", h.settlementCreate)
			r.With(h.limit("settle-auto", 6, time.Minute), h.reauth).Post("/settlements/auto-run", h.settlementAutoRun)
			r.With(h.reauth).Post("/settlements/{id}/complete", h.settlementComplete)
			r.Post("/settlements/{id}/reject", h.settlementReject)
			r.With(h.reauth).Post("/settlements/{id}/pay", h.settlementPay)
			r.Post("/settle-batches", h.batchCreate)
			r.With(h.reauth).Post("/settle-batches/{batch_no}/complete", h.batchComplete)
		})

		// ---------------------------------------------------------------- 13 转账付款
		r.Group(func(r chi.Router) {
			r.Use(perm(model.PermTransferView))
			r.Get("/transfers", h.transferList)
			r.Get("/transfers/channels", h.transferChannels)
			r.Get("/transfers/{biz_no}", h.transferDetail)
		})
		r.Group(func(r chi.Router) {
			r.Use(perm(model.PermTransferOperate), h.limit("transfer-op", 60, time.Minute))
			// 发起转账（merchant_id 为 0 时由平台出资）与作废退款（把扣款退回商户）要二次验证；同步只是查询上游
			r.With(h.reauth).Post("/transfers", h.transferCreate)
			r.Post("/transfers/{biz_no}/sync", h.transferSync)
			r.With(h.reauth).Post("/transfers/{biz_no}/fail", h.transferFail)
		})

		// ---------------------------------------------------------------- 14 投诉
		r.Group(func(r chi.Router) {
			r.Use(perm(model.PermComplaintView))
			r.Get("/complaints", h.complaintList)
			r.Get("/complaints/{id}", h.complaintDetail)
		})
		r.Group(func(r chi.Router) {
			r.Use(perm(model.PermComplaintOperate))
			r.Post("/complaints/{id}/reply", h.complaintReply)
			r.Post("/complaints/{id}/complete", h.complaintComplete)
			r.With(h.limit("complaint-sync", 6, time.Minute)).Post("/complaints/sync", h.complaintSync)
		})

		// ---------------------------------------------------------------- 15 风控
		r.Group(func(r chi.Router) {
			r.Use(perm(model.PermRiskManage))
			r.Get("/blacklist", h.blacklistList)
			r.Post("/blacklist", h.blacklistAdd)
			r.Delete("/blacklist/{id}", h.blacklistRemove)
			r.Get("/risk-events", h.riskEventList)
		})

		// ---------------------------------------------------------------- 16 系统
		r.Group(func(r chi.Router) {
			r.Use(perm(model.PermSystemConfig))
			r.Get("/settings", h.settingList)
			r.With(h.reauth).Put("/settings", h.settingSave)
			r.With(h.reauth).Delete("/settings/{key}", h.settingClear)
			r.Get("/platform-key", h.platformKey)

			r.Get("/announcements", h.announcementList)
			r.Post("/announcements", h.announcementCreate)
			r.Put("/announcements/{id}", h.announcementUpdate)
			r.Delete("/announcements/{id}", h.announcementDelete)

			r.Get("/jobs", h.jobList)
			// 手动运行：清理类任务（会删数据）仅超管 + 二次验证，见 destructiveJobGuard
			r.With(h.limit("job-run", 30, time.Minute), h.destructiveJobGuard).Post("/jobs/{name}/run", h.jobRun)

			r.Get("/system/info", h.systemInfo)
		})
		// 启停任务、改运行间隔：停掉对账 / 查单 / 清理任务等于关掉平台的自检，仅超管 + 二次验证
		r.With(super, h.reauth).Put("/jobs/{name}", h.jobUpdate)
		r.With(super, h.limit("platform-key", 5, time.Hour)).Post("/platform-key/regenerate", h.platformKeyRegenerate)
		r.With(perm(model.PermSystemLog)).Get("/audit-logs", h.auditList)

		r.Group(func(r chi.Router) {
			r.Use(super)
			r.Get("/admins", h.adminList)
			// 管理员账号管理：每次都要本人密码（开启了二次验证的还要动态码），没有宽限期；失败计入阶梯锁定
			sensitive := h.limit("admin-manage", 30, time.Minute)
			r.With(sensitive, h.reauthAlways).Post("/admins", h.adminCreate)
			r.With(sensitive, h.reauthAlways).Put("/admins/{id}", h.adminUpdate)
			r.With(sensitive, h.reauthAlways).Delete("/admins/{id}", h.adminDelete)
			r.With(sensitive, h.reauthAlways).Post("/admins/{id}/reset-password", h.adminResetPassword)
			r.Post("/admins/{id}/kick", h.adminKick)
			r.With(sensitive, h.reauthAlways).Post("/admins/{id}/reset-totp", h.adminResetTOTP)
		})

		h.mountMessaging(r)   // 账户与触达：短信、消息通知、第三方账号绑定（ext_messaging.go）
		h.mountGrowth(r)      // 商户增值：站内转账、用户组购买、保证金、邀请返利、实名认证（ext_growth.go）
		h.mountSubChannels(r) // 子通道（ext_subchannel.go）
		h.mountProfitShare(r) // 分账（ext_profitshare.go）
		h.mountExports(r)     // 商户导出、退款导出（ext_export.go）
		h.mountLedger(r)      // 财务 / 总账：科目余额表、记账凭证、对账（ext_ledger.go）
		h.mountStatsExt(r)    // 统计补充：地区、支付用户、代付、投诉（ext_stats.go）
		h.mountApplyments(r)  // 商户进件：进件渠道、进件申请、商户管控记录（ext_applyment.go）
	})
}

// noStore 让所有 API 响应都不被浏览器或中间代理缓存。
func noStore(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}
