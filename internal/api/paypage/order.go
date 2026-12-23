package paypage

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
)

var (
	tradeNoRe = regexp.MustCompile(`^[0-9A-Za-z_-]{8,40}$`)
	payTypeRe = regexp.MustCompile(`^[a-z0-9_]{1,24}$`)
)

// loadOrder 校验路径里的令牌并读出订单。失败时已输出「页面不存在」（或内部错误）并返回 nil。
func (h *Handler) loadOrder(w http.ResponseWriter, r *http.Request) *model.Order {
	o, err := h.lookupOrder(r)
	switch {
	case err == nil:
		return o
	case errors.Is(err, store.ErrNotFound):
		h.gone(w, r)
	default:
		h.internal(w, r, "读取订单失败", err)
	}
	return nil
}

// lookupOrder 校验令牌并读出订单；令牌错误与订单不存在都返回 store.ErrNotFound。
func (h *Handler) lookupOrder(r *http.Request) (*model.Order, error) {
	tradeNo, token := chi.URLParam(r, "trade_no"), chi.URLParam(r, "token")
	if !tradeNoRe.MatchString(tradeNo) || !h.trade.VerifyPageToken(tradeNo, token) {
		return nil, store.ErrNotFound
	}
	return store.OrderGet(r.Context(), h.a.Pool, tradeNo)
}

// isPaid 订单是否已完成支付（已退款、已冻结的订单对买家而言同样是「已支付过」）。
func isPaid(o *model.Order) bool { return o.Status != model.OrderUnpaid }

// expireAt 返回订单的支付截止时间：优先订单自带的 expire_at，否则按系统设置的有效期推算。
func (h *Handler) expireAt(ctx context.Context, o *model.Order) time.Time {
	if o.ExpireAt != nil {
		return *o.ExpireAt
	}
	mins := h.a.Conf.GetInt(ctx, sysconf.KeyOrderExpireMinutes)
	if mins <= 0 {
		mins = 30
	}
	return o.CreatedAt.Add(time.Duration(mins) * time.Minute)
}

// isExpired 未支付订单是否已关闭或超过支付截止时间。
func (h *Handler) isExpired(ctx context.Context, o *model.Order) bool {
	if isPaid(o) {
		return false
	}
	return o.IsClosed() || !h.a.Now().Before(h.expireAt(ctx, o))
}

// orderView 是页面上展示的订单信息（不含任何商户或通道的内部字段）。
type orderView struct {
	TradeNo     string
	Name        string
	Amount      money.Amount // 买家应付金额
	PayType     string       // 支付方式调用值；未选择时为空
	PayTypeName string       // 支付方式显示名
	CreatedAt   string
	PaidAt      string
}

func (h *Handler) orderView(ctx context.Context, o *model.Order) orderView {
	v := orderView{TradeNo: o.TradeNo, Name: o.Name, Amount: o.PayAmount, CreatedAt: fmtTime(o.CreatedAt)}
	if v.Amount <= 0 {
		v.Amount = o.Amount // 尚未选路时实付金额还没算出来
	}
	if o.PaidAt != nil {
		v.PaidAt = fmtTime(*o.PaidAt)
	}
	if o.PayTypeID > 0 {
		if pt, err := store.PayTypeGet(ctx, h.a.Pool, o.PayTypeID); err == nil {
			v.PayType, v.PayTypeName = pt.Name, pt.ShowName
		}
	}
	return v
}

// payIcons 是内置的支付方式图标（static/icons 下的文件名），未知支付方式用通用图标。
var payIcons = map[string]bool{
	"alipay": true, "wxpay": true, "qqpay": true, "bank": true, "jdpay": true, "paypal": true, "douyinpay": true, "stripe": true, "usdt": true,
}

func payIconURL(name string) string {
	if !payIcons[name] {
		// 「币种.网络」形式的调用值（如 usdt.trc20）按币种取图标
		if base, _, ok := strings.Cut(name, "."); ok && payIcons[base] {
			name = base
		} else {
			name = "generic"
		}
	}
	return assetURL("icons/" + name + ".svg")
}

// merchantReturn 返回带签名参数的商户同步跳转地址；订单没有 return_url、地址不是 http(s) 或生成失败时返回空串。
// 这是本包唯一会跳往站外商户地址的来源：地址只取自订单自身，不接受任何请求参数。
func (h *Handler) merchantReturn(ctx context.Context, o *model.Order) string {
	if o.ReturnURL == "" || !isPaid(o) {
		return ""
	}
	u, err := h.trade.MerchantReturnURL(ctx, o)
	if err != nil {
		if !errors.Is(err, model.ErrNotImplemented) {
			h.log.Warn("paypage: 生成商户跳转地址失败", "trade_no", o.TradeNo, "err", err)
		}
		return ""
	}
	if !isHTTPURL(u) {
		return ""
	}
	return u
}

// afterPaid 返回支付成功后的去向：商户 return_url（带签名参数），没有则是平台结果页。
func (h *Handler) afterPaid(ctx context.Context, o *model.Order) string {
	if u := h.merchantReturn(ctx, o); u != "" {
		return u
	}
	return h.pagePath("result", o.TradeNo)
}

// isHTTPURL 判断是否为带主机名的 http / https 绝对地址。
func isHTTPURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

// appSchemes 是允许从支付页拉起的 App 协议（通道返回的 urlscheme / 跳转地址只能是这些或 http、https）。
var appSchemes = map[string]bool{
	"weixin": true, "alipays": true, "alipay": true, "mqqapi": true, "mqqwallet": true,
	"upwallet": true, "uppaywallet": true, "openapp.jdmobile": true,
}

// isAppURL 判断是否为白名单内的 App 拉起地址。
func isAppURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && appSchemes[strings.ToLower(u.Scheme)]
}

// channelOf 读出订单所用的通道，并解密出插件可用的 channel.Channel（同步跳转验签、mock 支付页需要）。
// 订单尚未选路时返回 store.ErrNotFound。
//
// 直接复用交易核心的通道解析（走路由缓存，并叠加订单所用子通道的覆盖项），
// 保证这里验签用的参数与下单、退款时发给上游的完全一致。
func (h *Handler) channelOf(ctx context.Context, o *model.Order) (*model.Channel, *channel.Channel, error) {
	return h.a.Trade.OrderChannel(ctx, o)
}

// wxAccount 读出并解密一个公众号 / 小程序；未绑定或已停用返回 store.ErrNotFound。
func (h *Handler) wxAccount(ctx context.Context, id *int64) (*channel.WxAccount, error) {
	if id == nil || *id <= 0 {
		return nil, store.ErrNotFound
	}
	acc, err := store.WxAccountGet(ctx, h.a.Pool, *id)
	if err != nil {
		return nil, err
	}
	if acc.Status != model.StatusOn {
		return nil, store.ErrNotFound
	}
	secret, err := h.a.Secret.Open(acc.AppSecret)
	if err != nil {
		return nil, fmt.Errorf("解密公众号密钥失败：%w", err)
	}
	return &channel.WxAccount{AppID: acc.AppID, AppSecret: secret}, nil
}
