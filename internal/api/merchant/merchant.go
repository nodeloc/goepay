// Package merchant 是商户中心的 JSON API（前缀 /merchant/api）。完整的接口清单见 docs/CONSOLE_API_MERCHANT.md。
//
// 约定：
//   - 响应一律用 httpx 信封（OK / Paged / Fail）；字段 snake_case，金额为元字符串，费率为百分比字符串，时间 RFC3339；
//   - 除 /auth/* 的登录、注册、找回密码外，全部路由都经过 a.Auth.RequireMerchant（含 CSRF 校验）与 withMerchant
//     （每次请求重新读取商户行：被停用的账号立即失效，不依赖会话快照；待审核的账号只放行 pendingAllowed 白名单）；
//   - 数据范围只认会话里的商户 ID（auth.MerchantID），绝不信任请求里传来的商户 ID；按单号 / ID 访问的接口都经
//     account.XxxOf 做归属校验，越权访问与记录不存在一样返回 404；
//   - 对外一律输出本包自己组装的 DTO，不直接序列化 model 结构体，避免把内部字段（利润、通道、密文等）带出去；
//   - 业务规则在 service 层（account / trade / payout / complaint），本包只做参数解析、校验与序列化。
//
// 静态页面（SPA）由 cmd/goepay 挂在 /merchant/ 下，本包只注册 /merchant/api/*。
package merchant

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/nodeloc/goepay/internal/app"
	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/store"
)

// Prefix 是商户中心 API 的路由前缀。
const Prefix = "/merchant/api"

type handler struct {
	a *app.App

	ptMu   sync.Mutex
	ptAt   time.Time
	ptByID map[int]model.PayType
	ptList []model.PayType
}

// Mount 把商户中心 API 路由挂到 r 上（只在 /merchant/api 之下注册）。
func Mount(r chi.Router, a *app.App) {
	h := &handler{a: a}
	r.Route(Prefix, func(r chi.Router) {
		r.Use(noStore, withRequester)
		r.NotFound(func(w http.ResponseWriter, r *http.Request) {
			httpx.Fail(w, r, model.NotFound("接口不存在"))
		})
		r.MethodNotAllowed(func(w http.ResponseWriter, r *http.Request) {
			httpx.Fail(w, r, model.NewBizError(http.StatusMethodNotAllowed, http.StatusMethodNotAllowed, "不支持的请求方法"))
		})

		// ---------------------------------------------------------------- 未登录可访问
		r.Route("/auth", func(r chi.Router) {
			r.Get("/config", h.authConfig)
			r.With(h.limitIP("login", 30, time.Minute)).Post("/login", h.login)
			r.Post("/logout", h.logout)
			r.With(h.limitIP("send-code", 10, 10*time.Minute)).Post("/send-code", h.sendCode)
			r.With(h.limitIP("register", 10, time.Hour)).Post("/register", h.register)
			r.With(h.limitIP("reset-password", 10, time.Hour)).Post("/reset-password", h.resetPassword)
			r.With(a.Auth.RequireMerchant, h.withMerchant).Get("/session", h.session)
			h.mountMessagingAuth(r) // 账户与触达：第三方快捷登录（ext_messaging.go）
		})

		// ---------------------------------------------------------------- 需要登录
		r.Group(func(r chi.Router) {
			r.Use(a.Auth.RequireMerchant, h.withMerchant)

			// 概览与字典
			r.Get("/overview", h.overview)
			r.Get("/announcements", h.announcements)
			r.Get("/dict", h.dict)

			// 订单
			r.Get("/orders", h.orderList)
			r.With(h.limit("export", 6, time.Minute)).Get("/orders/export", h.orderExport)
			r.Get("/orders/{trade_no}", h.orderDetail)
			r.With(h.limit("refund", 20, time.Minute)).Post("/orders/{trade_no}/refund", h.orderRefund)
			r.With(h.limit("renotify", 30, time.Minute)).Post("/orders/{trade_no}/renotify", h.orderRenotify)

			// 退款 / 资金明细 / 通知记录
			r.Get("/refunds", h.refundList)
			r.Get("/refunds/{refund_no}", h.refundDetail)
			r.Get("/balance-records", h.balanceRecordList)
			r.Get("/notify-tasks", h.notifyTaskList)

			// 结算
			r.Get("/settle/config", h.settleConfig)
			r.With(h.limit("sensitive", 30, time.Minute)).Put("/settle/account", h.settleAccount)
			r.With(h.limit("settle-apply", 6, time.Minute)).Post("/settle/apply", h.settleApply)
			r.Get("/settlements", h.settlementList)
			r.Get("/settlements/{id}", h.settlementDetail)

			// 代付转账
			r.Get("/transfers/config", h.transferConfig)
			r.Get("/transfers", h.transferList)
			r.With(h.limit("transfer", 10, time.Minute)).Post("/transfers", h.transferCreate)
			r.Get("/transfers/{biz_no}", h.transferDetail)
			r.With(h.limit("transfer-query", 30, time.Minute)).Post("/transfers/{biz_no}/query", h.transferQuery)

			// 投诉
			r.Get("/complaints", h.complaintList)
			r.Get("/complaints/{id}", h.complaintDetail)
			r.With(h.limit("complaint", 20, time.Minute)).Post("/complaints/{id}/reply", h.complaintReply)
			r.With(h.limit("complaint", 20, time.Minute)).Post("/complaints/{id}/finish", h.complaintFinish)

			// API 接入
			r.Get("/developer/info", h.developerInfo)
			r.Get("/developer/pay-types", h.developerPayTypes)
			r.Group(func(r chi.Router) {
				r.Use(h.limit("sensitive", 30, time.Minute))
				r.Post("/developer/key/reveal", h.keyReveal)
				r.Post("/developer/key/reset", h.keyReset)
				r.Put("/developer/key-type", h.keyType)
				r.Put("/developer/public-key", h.publicKey)
				r.Put("/developer/key-login", h.keyLogin)
			})
			r.Get("/developer/domains", h.domainList)
			r.With(h.limit("domain", 20, time.Minute)).Post("/developer/domains", h.domainAdd)
			r.Delete("/developer/domains/{id}", h.domainDelete)

			// 收款工具
			r.Get("/tools/config", h.toolsConfig)
			r.With(h.limit("tool-order", 10, time.Minute)).Post("/tools/test-pay", h.testPay)
			r.With(h.limit("tool-order", 10, time.Minute)).Post("/tools/recharge", h.recharge)
			r.Get("/tools/paycode", h.payCode)
			r.Get("/tools/paycode.png", h.payCodePNG)

			// 账户设置
			r.Get("/account/profile", h.profile)
			r.Put("/account/profile", h.profileUpdate)
			r.Group(func(r chi.Router) {
				r.Use(h.limit("sensitive", 30, time.Minute))
				r.Post("/account/email", h.emailChange)
				r.Post("/account/password", h.passwordChange)
				r.Post("/account/totp/setup", h.totpSetup)
				r.Post("/account/totp/enable", h.totpEnable)
				r.Post("/account/totp/disable", h.totpDisable)
			})
			r.Get("/account/login-logs", h.loginLogs)
			r.Get("/account/sessions", h.sessionList)
			r.Delete("/account/sessions/{id}", h.sessionRevoke)
			r.Post("/account/sessions/revoke-others", h.sessionRevokeOthers)

			h.mountMessaging(r)   // 账户与触达：手机号、第三方账号绑定、消息通知（ext_messaging.go）
			h.mountGrowth(r)      // 商户增值：站内转账、用户组购买、保证金、邀请返利、实名认证（ext_growth.go）
			h.mountSubChannels(r) // 子通道（ext_subchannel.go）
			h.mountProfitShare(r) // 分账（ext_profitshare.go）
			h.mountStats(r)       // 交易统计：每日、地区（ext_stats.go）
			h.mountApplyments(r)  // 商户进件：进件申请、材料、管控记录（ext_applyment.go）
		})
	})
}

// ---------------------------------------------------------------- 中间件

// noStore 禁止浏览器与中间代理缓存接口响应（响应里有余额、密钥等账户数据）。
func noStore(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

type merchantCtxKey struct{}

// withMerchant 在 RequireMerchant 之后重新读取商户行并放进 context。
// 商户已被删除或停用时吊销其全部会话并返回 401——不依赖登录时的会话快照。
func (h *handler) withMerchant(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := auth.MerchantID(r.Context())
		if id == 0 {
			httpx.Fail(w, r, model.ErrUnauthorized)
			return
		}
		m, err := h.a.Account.Merchant(r.Context(), id)
		if err != nil {
			if be, ok := model.AsBizError(err); !ok || be.HTTPStatus != http.StatusNotFound {
				httpx.Fail(w, r, err)
				return
			}
			m = nil
		}
		if m == nil || m.Status == model.MerchantBanned {
			if _, err := h.a.Auth.RevokeAll(r.Context(), auth.KindMerchant, id); err != nil {
				h.a.Logger.WarnContext(r.Context(), "merchant: 吊销已停用商户的会话失败", "merchant_id", id, "err", err)
			}
			h.a.Auth.ClearCookie(w, auth.KindMerchant)
			httpx.Fail(w, r, model.Unauthorized("账号已被停用，如有疑问请联系平台"))
			return
		}
		// 待审核商户只能查看审核状态、维护自己的账号与实名资料：其余接口（密钥、域名、邀请码、进件材料、
		// 通知地址、资金操作等）一律拒绝，避免未经审核的账号占用平台资源或提前铺设收款 / 触达配置
		if m.Status == model.MerchantPending && !pendingAllowed(r.Method, routePath(r)) {
			httpx.Fail(w, r, errPendingReview)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), merchantCtxKey{}, m)))
	})
}

// errPendingReview 待审核商户访问白名单之外的接口（与 account/tools.go 的提示一致）。
var errPendingReview = model.Forbidden("账号正在审核中，审核通过后才能使用该功能")

// routePath 返回本次请求命中的路由模板（相对 Prefix，如 /orders/{trade_no}）。按路由模板而不是原始路径判断，
// 不受路径编码 / 归一化差异影响；取不到（不经 chi 调用）时返回空串，即一律不放行。
func routePath(r *http.Request) string {
	rc := chi.RouteContext(r.Context())
	if rc == nil {
		return ""
	}
	return strings.TrimPrefix(rc.RoutePattern(), Prefix)
}

// pendingAllowed 报告待审核商户能否访问路由 path（相对 Prefix 的路由模板）。白名单按「审核期间确实需要」收到最小：
// 会话、概览 / 公告 / 字典（控制台首页显示审核状态）、账户资料与安全设置（改密码、二次验证、换绑邮箱手机、
// 第三方账号、会话管理）、实名认证（审核所需资料）；结算配置只读（资料页展示用）。
func pendingAllowed(method, path string) bool {
	switch {
	case strings.HasPrefix(path, "/auth/"):
		return true
	case path == "/account" || strings.HasPrefix(path, "/account/"):
		return true
	case path == "/realname" || strings.HasPrefix(path, "/realname/"):
		return true
	}
	if method != http.MethodGet && method != http.MethodHead {
		return false
	}
	switch path {
	case "/overview", "/announcements", "/dict", "/settle/config":
		return true
	}
	return false
}

// current 返回 withMerchant 放进 context 的商户（本次请求开始时读取的最新值）。
func current(r *http.Request) *model.Merchant {
	m, _ := r.Context().Value(merchantCtxKey{}).(*model.Merchant)
	return m
}

func merchantKey(r *http.Request) string {
	if id := auth.MerchantID(r.Context()); id != 0 {
		return "m" + strconv.FormatInt(id, 10)
	}
	return httpx.ClientKey(r)
}

// limit 按商户限速（登录后的接口）。
func (h *handler) limit(name string, n int, window time.Duration) func(http.Handler) http.Handler {
	return httpx.RateLimit(h.a.Cache, httpx.RateLimitOptions{Name: "mc:" + name, Limit: n, Window: window, Key: merchantKey})
}

// limitIP 按来源 IP 限速（未登录的接口）。
func (h *handler) limitIP(name string, n int, window time.Duration) func(http.Handler) http.Handler {
	return httpx.RateLimit(h.a.Cache, httpx.RateLimitOptions{Name: "mc:" + name, Limit: n, Window: window})
}

// ---------------------------------------------------------------- 小工具

// failData 输出带 data 的失败信封（登录需要二次验证时带 totp_required）。非业务错误退回 httpx.Fail。
func failData(w http.ResponseWriter, r *http.Request, err error, data any) {
	be, ok := model.AsBizError(err)
	if !ok || be.HTTPStatus < 400 || be.HTTPStatus > 499 {
		httpx.Fail(w, r, err)
		return
	}
	httpx.JSON(w, be.HTTPStatus, httpx.Envelope{Code: be.Code, Msg: be.Msg, Data: data})
}

// pagedWith 输出带附加字段（如 summary）的列表信封：data 为 {"items","total","page","page_size",...extra}。
func pagedWith(w http.ResponseWriter, items any, total int64, p store.Page, extra map[string]any) {
	p = p.Normalize()
	data := map[string]any{"items": items, "total": total, "page": p.Page, "page_size": p.Size}
	for k, v := range extra {
		data[k] = v
	}
	httpx.OK(w, data)
}

// payTypes 返回支付方式表（进程内缓存 30 秒；数据量极小）。
func (h *handler) payTypes(ctx context.Context) (map[int]model.PayType, []model.PayType, error) {
	h.ptMu.Lock()
	defer h.ptMu.Unlock()
	if h.ptByID != nil && time.Since(h.ptAt) < 30*time.Second {
		return h.ptByID, h.ptList, nil
	}
	list, err := store.PayTypeList(ctx, h.a.Pool, false)
	if err != nil {
		if h.ptByID != nil {
			return h.ptByID, h.ptList, nil // 读库失败时继续用旧值
		}
		return nil, nil, err
	}
	byID := make(map[int]model.PayType, len(list))
	for _, t := range list {
		byID[t.ID] = t
	}
	h.ptByID, h.ptList, h.ptAt = byID, list, time.Now()
	return byID, list, nil
}

// pathID 解析路径里的正整数 ID；非法返回 0（调用方按 404 处理）。
func pathID(r *http.Request, name string) int64 {
	s := chi.URLParam(r, name)
	if len(s) == 0 || len(s) > 18 {
		return 0
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}
