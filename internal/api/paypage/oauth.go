package paypage

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"net/http"
	"regexp"
	"time"

	"github.com/nodeloc/goepay/internal/service/trade"
	"github.com/nodeloc/goepay/internal/store"
)

// 公众号网页授权：
//
//	submit ──ErrNeedOpenID──▶ oauthStart ──302──▶ 微信授权页 ──302──▶ oauthCallback ──302──▶ submit（带缓存的 openid）
//
// state 防 CSRF：随机值写入 Redis（短 TTL，绑定 trade_no，用后即删），同时写进仅本路径可见的 HttpOnly Cookie，
// 回调时两者都要与参数一致——既防止把别人的授权结果嫁接到本订单，也防止跨浏览器重放回调地址。
// 换到的 openid 缓存在 Redis（绑定 trade_no），不出现在 URL 与页面里。
const (
	oauthStateTTL  = 10 * time.Minute
	oauthOpenIDTTL = 2 * time.Hour
	oauthCookie    = "gp_oauth"
)

var oauthStateRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

func oauthStateKey(state string) string    { return "paypage:oauth:state:" + state }
func oauthOpenIDKey(tradeNo string) string { return "paypage:oauth:openid:" + tradeNo }

// openID 是缓存的授权结果。
type openID struct {
	OpenID string `json:"openid"`
	AppID  string `json:"appid"`
}

func (h *Handler) cachedOpenID(ctx context.Context, tradeNo string) (openID, bool) {
	var id openID
	ok, err := h.a.Cache.GetJSON(ctx, oauthOpenIDKey(tradeNo), &id)
	return id, err == nil && ok && id.OpenID != ""
}

// orderMP 返回订单所用通道绑定的公众号（appid 与解密后的 appsecret）。
func (h *Handler) orderMP(ctx context.Context, tradeNo string) (appID, appSecret string, err error) {
	o, err := store.OrderGet(ctx, h.a.Pool, tradeNo)
	if err != nil {
		return "", "", err
	}
	if o.ChannelID <= 0 {
		return "", "", store.ErrNotFound
	}
	mc, err := store.ChannelGet(ctx, h.a.Pool, o.ChannelID)
	if err != nil {
		return "", "", err
	}
	acc, err := h.wxAccount(ctx, mc.WxMPID)
	if err != nil {
		return "", "", err
	}
	return acc.AppID, acc.AppSecret, nil
}

func (h *Handler) noMP(w http.ResponseWriter, r *http.Request) {
	h.message(w, r, http.StatusUnprocessableEntity, "error", "无法在微信内支付",
		"该支付通道尚未绑定可用的公众号，请改用其它方式支付或联系商户。")
}

// oauthStart 跳转到公众号授权页（静默授权，只取 openid）。
func (h *Handler) oauthStart(w http.ResponseWriter, r *http.Request, tradeNo string) {
	ctx := r.Context()
	appID, _, err := h.orderMP(ctx, tradeNo)
	if errors.Is(err, store.ErrNotFound) {
		h.noMP(w, r)
		return
	}
	if err != nil {
		h.internal(w, r, "读取公众号配置失败", err)
		return
	}
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		h.internal(w, r, "生成授权 state 失败", err)
		return
	}
	state := hex.EncodeToString(b[:])
	if err := h.a.Cache.Set(ctx, oauthStateKey(state), tradeNo, oauthStateTTL); err != nil {
		h.internal(w, r, "保存授权 state 失败", err)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: oauthCookie, Value: state, Path: "/pay/oauth/", MaxAge: int(oauthStateTTL.Seconds()),
		HttpOnly: true, Secure: h.a.Cfg.IsProd(), SameSite: http.SameSiteLaxMode,
	})
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, h.wx.AuthorizeURL(appID, h.trade.PageURL(ctx, trade.PageOAuth, tradeNo), state), http.StatusFound)
}

// oauthCallback 是公众号授权回调：校验 state，用 code 换 openid，然后回到 submit 重新发起支付。
func (h *Handler) oauthCallback(w http.ResponseWriter, r *http.Request) {
	o := h.loadOrder(w, r)
	if o == nil {
		return
	}
	ctx := r.Context()
	retry := link{Text: "重新发起支付", Href: h.pagePath(trade.PageSubmit, o.TradeNo), Primary: true}
	if isPaid(o) {
		http.Redirect(w, r, h.pagePath(trade.PageResult, o.TradeNo), http.StatusFound)
		return
	}

	q := r.URL.Query()
	state, code := q.Get("state"), q.Get("code")
	ck, _ := r.Cookie(oauthCookie)
	http.SetCookie(w, &http.Cookie{Name: oauthCookie, Value: "", Path: "/pay/oauth/", MaxAge: -1,
		HttpOnly: true, Secure: h.a.Cfg.IsProd(), SameSite: http.SameSiteLaxMode})

	valid := oauthStateRe.MatchString(state) && ck != nil &&
		subtle.ConstantTimeCompare([]byte(ck.Value), []byte(state)) == 1
	if valid {
		bound, ok, err := h.a.Cache.Get(ctx, oauthStateKey(state))
		if err != nil {
			h.internal(w, r, "读取授权 state 失败", err)
			return
		}
		_ = h.a.Cache.Del(ctx, oauthStateKey(state)) // 一次性
		valid = ok && bound == o.TradeNo
	}
	if !valid {
		h.message(w, r, http.StatusForbidden, "error", "授权已失效", "微信授权校验未通过或已过期，请重新发起支付。", retry)
		return
	}
	if code == "" || len(code) > 256 {
		h.message(w, r, http.StatusBadRequest, "warn", "未完成微信授权", "需要授权后才能在微信内支付，请重试。", retry)
		return
	}

	appID, secret, err := h.orderMP(ctx, o.TradeNo)
	if errors.Is(err, store.ErrNotFound) {
		h.noMP(w, r)
		return
	}
	if err != nil {
		h.internal(w, r, "读取公众号配置失败", err)
		return
	}
	oid, err := h.wx.CodeToOpenID(ctx, h.a.HTTP, appID, secret, code)
	if err != nil {
		// wechat 包保证错误信息不含 appsecret
		h.log.Warn("paypage: 换取 openid 失败", "trade_no", o.TradeNo, "err", err)
		h.message(w, r, http.StatusBadGateway, "error", "微信授权失败", "暂时无法完成微信授权，请稍后重试。", retry)
		return
	}
	if err := h.a.Cache.SetJSON(ctx, oauthOpenIDKey(o.TradeNo), openID{OpenID: oid, AppID: appID}, oauthOpenIDTTL); err != nil {
		h.internal(w, r, "保存授权结果失败", err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, h.pagePath(trade.PageSubmit, o.TradeNo), http.StatusFound)
}
