package merchant

import (
	"html/template"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/account"
	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/service/oauthlogin"
	"github.com/nodeloc/goepay/internal/service/sysconf"
)

// 第三方快捷登录（微信 / 支付宝）与第三方账号绑定。流程与安全设计见 internal/service/oauthlogin 的包注释，
// 接口说明见 docs/CONSOLE_API_MERCHANT.md「第三方快捷登录」。

const (
	// oauthCookie 保存发起授权的浏览器 nonce：只在 /merchant/api/auth/oauth 下发送，脚本不可读。
	oauthCookie     = "gp_oauth"
	oauthCookiePath = Prefix + "/auth/oauth"
	// oauthSPAPath 是前端处理授权结果的页面（SPA 路由）。
	oauthSPAPath = "/merchant/oauth/callback"
)

// mountOAuthAuth 注册未登录可访问的第三方快捷登录路由（/auth 之下）。
func (h *handler) mountOAuthAuth(r chi.Router) {
	r.With(h.limitIP("oauth-start", 30, time.Minute)).Post("/oauth/{provider}/start", h.oauthStart)
	r.With(h.limitIP("oauth-callback", 60, time.Minute)).Get("/oauth/{provider}/callback", h.oauthCallback)
	r.With(h.limitIP("oauth-confirm", 30, time.Minute)).Post("/oauth/{provider}/confirm", h.oauthConfirm)
	r.With(h.limitIP("oauth-finish", 120, time.Minute)).Post("/oauth/finish", h.oauthFinish)
	r.With(h.limitIP("register", 10, time.Hour)).Post("/oauth/register", h.oauthRegister)
}

// mountOAuthAccount 注册已登录商户的第三方账号绑定路由。
func (h *handler) mountOAuthAccount(r chi.Router) {
	r.Get("/account/oauth", h.oauthBindings)
	r.Group(func(r chi.Router) {
		r.Use(h.limit("sensitive", 30, time.Minute))
		r.Post("/account/oauth/{provider}/bind", h.oauthBindStart)
		r.Delete("/account/oauth/{provider}", h.oauthUnbind)
	})
}

func (h *handler) setOAuthCookie(w http.ResponseWriter, nonce string) {
	http.SetCookie(w, &http.Cookie{
		Name: oauthCookie, Value: nonce, Path: oauthCookiePath, MaxAge: 600,
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: h.a.Cfg != nil && h.a.Cfg.IsProd(),
	})
}

func (h *handler) clearOAuthCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name: oauthCookie, Value: "", Path: oauthCookiePath, MaxAge: -1,
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: h.a.Cfg != nil && h.a.Cfg.IsProd(),
	})
}

func oauthNonce(r *http.Request) string {
	if c, err := r.Cookie(oauthCookie); err == nil {
		return c.Value
	}
	return ""
}

type oauthStartReq struct {
	Next string `json:"next"` // 可选：登录后跳转的站内路径（只接受 /merchant/ 开头）
}

// oauthStart POST /auth/oauth/{provider}/start：发起快捷登录，返回 {state,authorize_url,qrcode,expires_in}。
func (h *handler) oauthStart(w http.ResponseWriter, r *http.Request) {
	var in oauthStartReq
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	res, err := h.a.OAuth.Start(r.Context(), oauthlogin.StartInput{
		Provider: chi.URLParam(r, "provider"), Purpose: oauthlogin.PurposeLogin, Next: in.Next,
		IP: httpx.ClientIP(r), UA: r.UserAgent(),
	})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.setOAuthCookie(w, res.Nonce)
	httpx.OK(w, res)
}

// oauthCallback GET /auth/oauth/{provider}/callback：第三方授权回调（微信 code、支付宝 auth_code，均带 state）。
// 同一设备：302 到前端 /merchant/oauth/callback?state=…；跨设备（扫码）：输出确认页；失败时同一设备 302 带 error，
// 跨设备输出错误页。
func (h *handler) oauthCallback(w http.ResponseWriter, r *http.Request) {
	provider := chi.URLParam(r, "provider")
	q := r.URL.Query()
	code := q.Get("code")
	if provider == oauthlogin.ProviderAlipay {
		code = q.Get("auth_code")
	}
	state := q.Get("state")
	nonce := oauthNonce(r)
	res, err := h.a.OAuth.Callback(r.Context(), oauthlogin.CallbackInput{Provider: provider, State: state, Code: code, Nonce: nonce})
	if err != nil {
		msg := "授权失败，请重新发起"
		if be, ok := model.AsBizError(err); ok {
			msg = be.Msg
		} else {
			h.a.Logger.WarnContext(r.Context(), "merchant: 第三方授权回调处理失败", "provider", provider, "err", err)
		}
		if nonce == "" {
			h.oauthPage(w, r, http.StatusBadRequest, "授权未完成", msg, nil)
			return
		}
		// 只把固定的错误代号带给前端（文案由前端按代号查表）：地址栏里的内容任何人都能伪造，
		// 前端不能把它当作提示原样显示出来
		v := url.Values{"error": {oauthErrorCode(err)}}
		if state != "" && len(state) <= 64 {
			v.Set("state", state)
		}
		http.Redirect(w, r, oauthSPAPath+"?"+v.Encode(), http.StatusFound)
		return
	}
	if res.NeedConfirm {
		title := "确认登录"
		if res.Purpose == oauthlogin.PurposeBind {
			title = "确认绑定"
		}
		h.oauthPage(w, r, http.StatusOK, title, "", &confirmView{
			Action:   Prefix + "/auth/oauth/" + res.Provider + "/confirm",
			State:    res.State,
			Token:    res.ConfirmToken,
			Provider: providerName(res.Provider),
			Bind:     res.Purpose == oauthlogin.PurposeBind,
			IP:       res.InitiatorIP,
			At:       res.StartedAt.In(model.Location).Format("2006-01-02 15:04:05"),
		})
		return
	}
	http.Redirect(w, r, oauthSPAPath+"?"+url.Values{"state": {res.State}}.Encode(), http.StatusFound)
}

// oauthErrorCode 把回调失败的原因归为几个固定代号（前端 OAuthCallback 页据此显示文案）。
func oauthErrorCode(err error) string {
	be, ok := model.AsBizError(err)
	if !ok {
		return "failed"
	}
	switch {
	case be.Code == oauthlogin.CodeStateInvalid:
		return "state"
	case be.Code == oauthlogin.CodeDisabled:
		return "closed"
	case be.HTTPStatus == http.StatusBadGateway:
		return "upstream"
	case be.HTTPStatus == http.StatusNotFound:
		return "provider"
	}
	return "failed"
}

// oauthConfirm POST /auth/oauth/{provider}/confirm：确认页表单提交（state、token、action=confirm|cancel），输出结果页。
func (h *handler) oauthConfirm(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := r.ParseForm(); err != nil {
		h.oauthPage(w, r, http.StatusBadRequest, "操作失败", "请求格式不正确", nil)
		return
	}
	approve := r.PostForm.Get("action") != "cancel"
	if err := h.a.OAuth.Confirm(r.Context(), r.PostForm.Get("state"), r.PostForm.Get("token"), approve); err != nil {
		msg := "确认已失效，请在电脑上重新发起"
		if be, ok := model.AsBizError(err); ok {
			msg = be.Msg
		}
		h.oauthPage(w, r, http.StatusBadRequest, "操作失败", msg, nil)
		return
	}
	if approve {
		h.oauthPage(w, r, http.StatusOK, "已确认", "请回到电脑上继续操作，本页面可以关闭。", nil)
		return
	}
	h.oauthPage(w, r, http.StatusOK, "已取消", "本次登录已取消，本页面可以关闭。", nil)
}

type oauthFinishReq struct {
	State string `json:"state"`
}

// oauthFinish POST /auth/oauth/finish：凭 state 与 nonce Cookie 兑换授权结果（微信扫码时轮询）。
// data.status：pending / login / totp / unbound / bound / canceled。
func (h *handler) oauthFinish(w http.ResponseWriter, r *http.Request) {
	var in oauthFinishReq
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	// 发起绑定的商户：只认有效会话 + CSRF 令牌（/auth/* 不经过 RequireMerchant）
	var merchantID int64
	if token := auth.TokenFromRequest(r, auth.KindMerchant); token != "" {
		if sess, err := h.a.Auth.GetSession(r.Context(), auth.KindMerchant, token); err == nil && auth.CheckCSRF(r, sess) {
			merchantID = sess.SubjectID
		}
	}
	res, err := h.a.OAuth.Finish(r.Context(), oauthlogin.FinishInput{
		State: strings.TrimSpace(in.State), Nonce: oauthNonce(r), MerchantID: merchantID,
		IP: httpx.ClientIP(r), UA: r.UserAgent(),
	})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	data := map[string]any{"status": res.Status, "provider": res.Provider, "purpose": res.Purpose}
	if res.Next != "" {
		data["next"] = res.Next
	}
	switch res.Status {
	case oauthlogin.FinishPending:
		httpx.OK(w, data)
		return
	case oauthlogin.FinishLogin:
		h.a.Auth.SetCookie(w, auth.KindMerchant, res.Login.Token)
		for k, v := range loginData(res.Login) {
			data[k] = v
		}
	case oauthlogin.FinishTOTP:
		data["login_ticket"] = res.LoginTicket
	case oauthlogin.FinishUnbound:
		data["bind_ticket"] = res.BindTicket
		data["nickname"] = res.Nickname
		data["can_register"] = res.CanRegister
		data["expires_in"] = 600
	case oauthlogin.FinishBound:
		data["nickname"] = res.Nickname
	case oauthlogin.FinishCanceled:
		data["message"] = res.Message
	}
	h.clearOAuthCookie(w)
	httpx.OK(w, data)
}

type oauthRegisterReq struct {
	BindTicket string `json:"bind_ticket"`
	Password   string `json:"password"`
	InviteCode string `json:"invite_code"`
}

// oauthRegister POST /auth/oauth/register：用未绑定的第三方账号注册新商户并登录（需系统允许）。
func (h *handler) oauthRegister(w http.ResponseWriter, r *http.Request) {
	var in oauthRegisterReq
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	res, err := h.a.OAuth.Register(r.Context(), oauthlogin.RegisterInput{
		BindTicket: in.BindTicket, Password: in.Password, InviteCode: in.InviteCode,
		IP: httpx.ClientIP(r), UA: r.UserAgent(),
	})
	if err != nil {
		if t := account.LoginTicketOf(err); t != "" {
			failData(w, r, err, map[string]any{"totp_required": true, "login_ticket": t})
			return
		}
		httpx.Fail(w, r, err)
		return
	}
	h.a.Auth.SetCookie(w, auth.KindMerchant, res.Token)
	httpx.OK(w, loginData(res))
}

// oauthBindings GET /account/oauth：各第三方登录方式的开放与绑定情况。
func (h *handler) oauthBindings(w http.ResponseWriter, r *http.Request) {
	list, err := h.a.OAuth.Bindings(r.Context(), current(r).ID)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{"items": list})
}

type oauthBindReq struct {
	Password string `json:"password"`
	Next     string `json:"next"`
}

// oauthBindStart POST /account/oauth/{provider}/bind：二次验证密码后发起绑定，返回同 /auth/oauth/{provider}/start。
func (h *handler) oauthBindStart(w http.ResponseWriter, r *http.Request) {
	var in oauthBindReq
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	res, err := h.a.OAuth.Start(r.Context(), oauthlogin.StartInput{
		Provider: chi.URLParam(r, "provider"), Purpose: oauthlogin.PurposeBind, MerchantID: current(r).ID,
		Password: in.Password, Next: in.Next, IP: httpx.ClientIP(r), UA: r.UserAgent(),
	})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.setOAuthCookie(w, res.Nonce)
	httpx.OK(w, res)
}

type oauthUnbindReq struct {
	Password string `json:"password"`
}

// oauthUnbind DELETE /account/oauth/{provider}：二次验证密码后解除绑定。
func (h *handler) oauthUnbind(w http.ResponseWriter, r *http.Request) {
	var in oauthUnbindReq
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if err := h.a.OAuth.Unbind(r.Context(), current(r).ID, chi.URLParam(r, "provider"), in.Password, httpx.ClientIP(r)); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, nil)
}

// ---------------------------------------------------------------- 回调设备上的页面

func providerName(p string) string {
	switch p {
	case oauthlogin.ProviderWechat:
		return "微信"
	case oauthlogin.ProviderAlipay:
		return "支付宝"
	}
	return p
}

type confirmView struct {
	Action, State, Token, Provider, IP, At string
	Bind                                   bool
}

type oauthPageView struct {
	Site, Title, Message string
	Confirm              *confirmView
}

// 页面不含脚本；样式内联，由本 handler 设置的 CSP 放行。
var oauthPageTmpl = template.Must(template.New("oauth").Parse(`<!DOCTYPE html>
<html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<meta name="referrer" content="no-referrer"><title>{{.Title}} - {{.Site}}</title>
<style>body{font-family:-apple-system,"PingFang SC","Microsoft YaHei",sans-serif;margin:0;background:#f5f6f8;color:#1f2329}
.box{max-width:420px;margin:12vh auto 0;background:#fff;border-radius:12px;padding:28px 24px;box-shadow:0 2px 12px rgba(0,0,0,.06)}
h1{font-size:20px;margin:0 0 12px}p{line-height:1.7;color:#4e5969;margin:8px 0}.warn{color:#c2410c}
.meta{font-size:13px;color:#86909c}button{width:100%;padding:12px;border:0;border-radius:8px;font-size:16px;margin-top:12px}
.ok{background:#16a34a;color:#fff}.no{background:#f2f3f5;color:#4e5969}</style></head>
<body><div class="box"><h1>{{.Title}}</h1>
{{if .Confirm}}{{with .Confirm}}
<p>你正在用{{.Provider}}{{if .Bind}}为 {{$.Site}} 商户账号绑定第三方登录{{else}}登录 {{$.Site}} 商户中心{{end}}，{{if .Bind}}绑定{{else}}登录{{end}}将在发起请求的另一台设备上生效。</p>
<p class="warn">如果不是你本人刚刚在电脑上发起的操作，请点击「取消」，切勿确认。</p>
<p class="meta">发起时间：{{.At}}{{if .IP}}<br>发起设备 IP：{{.IP}}{{end}}</p>
<form method="post" action="{{.Action}}"><input type="hidden" name="state" value="{{.State}}"><input type="hidden" name="token" value="{{.Token}}">
<button class="ok" type="submit" name="action" value="confirm">确认{{if .Bind}}绑定{{else}}登录{{end}}</button>
<button class="no" type="submit" name="action" value="cancel">取消</button></form>
{{end}}{{else}}<p>{{.Message}}</p>{{end}}
</div></body></html>`))

func (h *handler) oauthPage(w http.ResponseWriter, r *http.Request, status int, title, msg string, cv *confirmView) {
	site := h.a.Conf.GetString(r.Context(), sysconf.KeySiteName)
	if site == "" {
		site = "GoePay"
	}
	hd := w.Header()
	hd.Set("Content-Type", "text/html; charset=utf-8")
	hd.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
	w.WriteHeader(status)
	_ = oauthPageTmpl.Execute(w, oauthPageView{Site: site, Title: title, Message: msg, Confirm: cv})
}
