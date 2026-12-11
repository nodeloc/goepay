// Package admin 是管理后台的 JSON API（前缀 /admin/api）。
//
// 约定（见 docs/architecture.md 7.2 与 docs/CONSOLE_API_ADMIN.md）：
//   - 响应一律用 httpx.OK / httpx.Paged / httpx.Fail；
//   - 每条路由用 a.Auth.RequireAdmin(model.PermXxx) 做权限校验（内含登录与 CSRF 校验）；
//     管理员管理、重新生成平台密钥、以商户身份登录用 a.Auth.RequireSuper；
//   - 敏感操作（调余额、改通道密钥、退款、打款、改商户密钥等）写审计日志；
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
		r.With(perm(), requireAny(
			model.PermMerchantView, model.PermOrderView, model.PermMerchantBalance, model.PermSettleView,
			model.PermTransferView, model.PermComplaintView, model.PermDashboardView, model.PermRiskManage,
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
			r.Post("/orders/{trade_no}/refund", h.orderRefund)
			r.Post("/refunds/{refund_no}/sync", h.refundSync)
			r.Post("/refunds/{refund_no}/resolve", h.refundResolve)
		})
		r.Group(func(r chi.Router) {
			r.Use(perm(model.PermOrderOperate), h.limit("order-op", 120, time.Minute))
			r.Post("/orders/{trade_no}/sync", h.orderOp(actOrderSync, func(ctx context.Context, no string) error {
				_, err := a.Trade.SyncUpstream(ctx, no)
				return err
			}))
			r.Post("/orders/{trade_no}/renotify", h.orderOp(actOrderRenotify, a.Trade.Renotify))
			r.Post("/orders/{trade_no}/freeze", h.orderOp(actOrderFreeze, a.Trade.Freeze))
			r.Post("/orders/{trade_no}/unfreeze", h.orderOp(actOrderUnfreeze, a.Trade.Unfreeze))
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
			// 新增 / 编辑：改动代付开关、密钥登录、结算账户时另需 merchant.security + 本人密码（见 securityChanges）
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
			r.With(h.limit("balance-adjust", 30, time.Minute)).Post("/merchants/{id}/balance", h.merchantAdjustBalance)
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
			r.Post("/channels", h.channelCreate)
			r.Put("/channels/{id}", h.channelUpdate)
			r.Post("/channels/{id}/status", h.channelSetStatus)
			r.Post("/channels/{id}/copy", h.channelCopy)
			r.Delete("/channels/{id}", h.channelDelete)
			r.With(h.limit("channel-test", 30, time.Minute)).Post("/channels/{id}/test", h.channelTest)

			r.Post("/pay-types", h.payTypeCreate)
			r.Put("/pay-types/{id}", h.payTypeUpdate)
			r.Delete("/pay-types/{id}", h.payTypeDelete)

			r.Post("/rolls", h.rollCreate)
			r.Put("/rolls/{id}", h.rollUpdate)
			r.Delete("/rolls/{id}", h.rollDelete)

			r.Post("/wx-accounts", h.wxCreate)
			r.Put("/wx-accounts/{id}", h.wxUpdate)
			r.Delete("/wx-accounts/{id}", h.wxDelete)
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
			r.Post("/settlements", h.settlementCreate)
			r.With(h.limit("settle-auto", 6, time.Minute)).Post("/settlements/auto-run", h.settlementAutoRun)
			r.Post("/settlements/{id}/complete", h.settlementComplete)
			r.Post("/settlements/{id}/reject", h.settlementReject)
			r.Post("/settlements/{id}/pay", h.settlementPay)
			r.Post("/settle-batches", h.batchCreate)
			r.Post("/settle-batches/{batch_no}/complete", h.batchComplete)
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
			r.Post("/transfers", h.transferCreate)
			r.Post("/transfers/{biz_no}/sync", h.transferSync)
			r.Post("/transfers/{biz_no}/fail", h.transferFail)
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
			r.Put("/settings", h.settingSave)
			r.Delete("/settings/{key}", h.settingClear)
			r.Get("/platform-key", h.platformKey)

			r.Get("/announcements", h.announcementList)
			r.Post("/announcements", h.announcementCreate)
			r.Put("/announcements/{id}", h.announcementUpdate)
			r.Delete("/announcements/{id}", h.announcementDelete)

			r.Get("/jobs", h.jobList)
			r.Put("/jobs/{name}", h.jobUpdate)
			r.With(h.limit("job-run", 30, time.Minute)).Post("/jobs/{name}/run", h.jobRun)

			r.Get("/system/info", h.systemInfo)
		})
		r.With(super, h.limit("platform-key", 5, time.Hour)).Post("/platform-key/regenerate", h.platformKeyRegenerate)
		r.With(perm(model.PermSystemLog)).Get("/audit-logs", h.auditList)

		r.Group(func(r chi.Router) {
			r.Use(super)
			r.Get("/admins", h.adminList)
			r.Post("/admins", h.adminCreate)
			r.Put("/admins/{id}", h.adminUpdate)
			r.Delete("/admins/{id}", h.adminDelete)
			r.Post("/admins/{id}/reset-password", h.adminResetPassword)
			r.Post("/admins/{id}/kick", h.adminKick)
			r.Post("/admins/{id}/reset-totp", h.adminResetTOTP)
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
