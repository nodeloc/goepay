// Package paypage 是买家侧页面（html/template 服务端渲染，模板与静态资源经 embed 打包，不依赖任何外部 CDN）。
//
// 路由（{trade_no}/{token} 中的 token 由 trade.PageToken 生成，校验失败一律按「页面不存在」处理，
// 不区分订单不存在与令牌错误）：
//
//	GET      /pay/submit/{trade_no}/{token}   买家入口：收银台 / 发起支付并按 PayResult 渲染
//	GET      /pay/oauth/{trade_no}/{token}    公众号网页授权回调（换 openid 后回到 submit）
//	GET      /pay/status/{trade_no}/{token}   支付状态轮询（JSON，限速，no-store）
//	ANY      /pay/return/{trade_no}/{token}   上游同步跳转落地（验签或查库，绝不凭参数直接判定成功）
//	GET      /pay/result/{trade_no}/{token}   支付结果页
//	GET|POST /pay/mock/{trade_no}/{token}     mock 通道的模拟收银页（仅当 mock 插件已注册）
//	GET      /pay/mock/{trade_no}             mock 插件生成的不带 token 的地址，302 到带 token 的地址
//	GET|POST /paypage/{merchant_id}/{token}   商户收款码
//	GET      /、/doc、/doc/{page}、/agreement  首页、开发文档、服务协议
//	GET      /static/pay/*                    静态资源（长缓存 + 版本查询串）
//
// 安全约定：
//   - 全部输出经 html/template 自动转义；传给前端脚本的数据由模板在 JS 上下文里做 JSON 编码；
//   - 每个页面下发独立的严格 CSP（script-src 'self' + 一次性 nonce，无 unsafe-inline），
//     只有承载上游表单的页面放宽 form-action；
//   - 跳转目标只有三类：本站相对路径、trade.MerchantReturnURL 生成的商户地址、通道返回的支付地址（协议白名单）；
//   - 内部错误、通道配置、密钥不会出现在页面上。
package paypage

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/nodeloc/goepay/internal/app"
	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/trade"
	"github.com/nodeloc/goepay/internal/wechat"
)

// TradeService 是本包用到的交易核心能力；*trade.Service 满足该接口，测试可注入替身。
type TradeService interface {
	PageToken(tradeNo string) string
	VerifyPageToken(tradeNo, token string) bool
	PageURL(ctx context.Context, action, tradeNo string) string
	VerifyPayCodeToken(merchantID int64, token string) bool
	PayTypesFor(ctx context.Context, merchantID int64, amountCents int64, device string) ([]model.PayType, error)
	CreateOrder(ctx context.Context, in trade.CreateOrderInput) (*model.Order, error)
	Pay(ctx context.Context, in trade.PayInput) (*model.Order, *channel.PayResult, error)
	MarkPaid(ctx context.Context, tradeNo string, paid channel.PaidInfo) (*model.Order, error)
	HandleUpstreamNotify(ctx context.Context, in trade.UpstreamNotify) channel.Ack
	SyncUpstream(ctx context.Context, tradeNo string) (*model.Order, error)
	MerchantReturnURL(ctx context.Context, o *model.Order) (string, error)
}

var _ TradeService = (*trade.Service)(nil)

// Options 是可选依赖，零值即生产配置。
type Options struct {
	Trade  TradeService  // 为空使用 a.Trade
	Wechat wechat.Client // 微信接口地址，零值指向官方地址（测试时指向假服务器）
}

// Handler 持有买家侧页面的全部处理函数。
type Handler struct {
	a     *app.App
	trade TradeService
	wx    wechat.Client
	log   *slog.Logger
	tpl   *templates
}

// New 创建 Handler。
func New(a *app.App, opts Options) *Handler {
	h := &Handler{a: a, trade: opts.Trade, wx: opts.Wechat, log: a.Logger, tpl: loadTemplates()}
	if h.trade == nil {
		h.trade = a.Trade
	}
	if h.log == nil {
		h.log = slog.Default()
	}
	return h
}

// Mount 把买家侧页面路由挂到 r 上。
func Mount(r chi.Router, a *app.App) {
	New(a, Options{}).Routes(r)
}

// 限速参数。状态轮询每 2 秒一次（每分钟 30 次），留出多开标签页的余量。
const (
	statusLimitPerMinute = 90
	submitLimitPerMinute = 40
	payCodeLimitPerMin   = 12

	returnConfirmPerMinute = 10 // 同一订单每分钟最多处理几次带参数的同步跳转
)

// Routes 注册全部路由。
func (h *Handler) Routes(r chi.Router) {
	// 站点页面
	r.Get("/", h.home)
	r.Get("/doc", h.doc)
	r.Get("/doc/{page}", h.doc)
	r.Get("/agreement", h.agreement)
	r.Get("/static/pay/*", h.static)
	r.Head("/static/pay/*", h.static)
	r.NotFound(h.notFound)

	// 支付流程
	r.Get("/pay/submit/{trade_no}/{token}", h.submit)
	r.Get("/pay/oauth/{trade_no}/{token}", h.oauthCallback)
	r.With(httpx.RateLimit(h.a.Cache, httpx.RateLimitOptions{
		Name:   "pay_status",
		Limit:  statusLimitPerMinute,
		Window: time.Minute,
		Key: func(r *http.Request) string {
			return httpx.ClientKey(r) + "|" + chi.URLParam(r, "trade_no")
		},
	})).Get("/pay/status/{trade_no}/{token}", h.status)
	r.HandleFunc("/pay/return/{trade_no}/{token}", h.returnLanding)
	r.Get("/pay/result/{trade_no}/{token}", h.result)

	// mock 通道的模拟收银页：只有显式开启了测试通道才存在
	if _, ok := channel.Get(mockPlugin); ok {
		r.Get("/pay/mock/{trade_no}", h.mockEntry)
		r.Get("/pay/mock/{trade_no}/{token}", h.mockPage)
		r.Post("/pay/mock/{trade_no}/{token}", h.mockPay)
	}

	// 商户收款码
	r.Get("/paypage/{merchant_id}/{token}", h.payCodePage)
	r.Post("/paypage/{merchant_id}/{token}", h.payCodeSubmit)
}

// pagePath 返回买家页面的站内相对路径（站内跳转一律用相对路径，不依赖站点地址配置）。
func (h *Handler) pagePath(action, tradeNo string) string {
	return "/pay/" + action + "/" + tradeNo + "/" + h.trade.PageToken(tradeNo)
}

// allow 是页面内的限速检查（返回 HTML 错误页而不是 JSON）；Redis 故障时放行。
func (h *Handler) allow(r *http.Request, name, key string, limit int) bool {
	res, err := h.a.Cache.AllowFixed(r.Context(), "paypage:"+name+":"+key, limit, time.Minute)
	if err != nil {
		return true
	}
	return res.Allowed
}
