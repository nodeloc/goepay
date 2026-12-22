package merchant

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/account"
	"github.com/nodeloc/goepay/internal/service/auth"
)

// authConfig GET /auth/config：登录 / 注册页用到的公开开关。
func (h *handler) authConfig(w http.ResponseWriter, r *http.Request) {
	httpx.OK(w, h.a.Account.PublicConfig(r.Context()))
}

// flexInt64 接受 JSON 数字或数字字符串（前端表单里的商户 ID 可能是字符串）。
type flexInt64 int64

func (f *flexInt64) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(strings.Trim(string(b), `"`))
	if s == "" || s == "null" {
		*f = 0
		return nil
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 {
		return model.BadRequest("商户 ID 格式不正确")
	}
	*f = flexInt64(n)
	return nil
}

type loginReq struct {
	Account  string    `json:"account"`
	Password string    `json:"password"`
	PID      flexInt64 `json:"pid"`
	Key      string    `json:"key"`
	TOTPCode string    `json:"totp_code"`

	// 以下为账户与触达扩展新增的可选字段（见 docs/CONSOLE_API_MERCHANT.md「短信与快捷登录」）
	Phone       string `json:"phone"`        // 短信登录：手机号
	SMSCode     string `json:"sms_code"`     // 短信登录：验证码（scene=login）
	LoginTicket string `json:"login_ticket"` // 短信 / 第三方登录需要二次验证时签发的票据，配合 totp_code 使用
	BindTicket  string `json:"bind_ticket"`  // 第三方账号未绑定时签发的待绑定票据：账号密码登录成功后自动绑定
}

// login POST /auth/login：{account,password,totp_code?} 或 {pid,key,totp_code?}；
// 扩展：{phone,sms_code} 短信登录、{login_ticket,totp_code} 凭票据完成二次验证，可附带 bind_ticket（只有账号密码登录会绑定）。
// 需要二次验证（或动态码错误）时返回 401，code=1002，data.totp_required=true（短信 / 票据登录另带 data.login_ticket）。
func (h *handler) login(w http.ResponseWriter, r *http.Request) {
	var in loginReq
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	res, err := h.a.Account.Login(r.Context(), account.LoginInput{
		Account: in.Account, Password: in.Password, PID: int64(in.PID), Key: strings.TrimSpace(in.Key),
		TOTPCode: in.TOTPCode, IP: httpx.ClientIP(r), UA: r.UserAgent(),
		Phone: strings.TrimSpace(in.Phone), SMSCode: strings.TrimSpace(in.SMSCode),
		LoginTicket: strings.TrimSpace(in.LoginTicket), BindTicket: strings.TrimSpace(in.BindTicket),
	})
	if err != nil {
		if errors.Is(err, model.ErrNeedTOTP) {
			data := map[string]any{"totp_required": true}
			if t := account.LoginTicketOf(err); t != "" {
				data["login_ticket"] = t
			}
			failData(w, r, err, data)
			return
		}
		httpx.Fail(w, r, err)
		return
	}
	h.a.Auth.SetCookie(w, auth.KindMerchant, res.Token)
	httpx.OK(w, loginData(res))
}

// loginData 是登录成功的响应：会话信息，外加附带 bind_ticket 时的绑定结果（bound / bind_error）。
func loginData(res *account.LoginResult) map[string]any {
	data := sessionData(res.Merchant, res.Session)
	if res.Bound != "" {
		data["bound"] = res.Bound
	}
	if res.BindErr != nil {
		msg := "第三方账号绑定失败，请登录后在「安全设置」中重新绑定"
		if be, ok := model.AsBizError(res.BindErr); ok {
			msg = be.Msg
		}
		data["bind_error"] = msg
	}
	return data
}

func sessionData(m *model.Merchant, sess *auth.Session) map[string]any {
	return map[string]any{
		"merchant":    toSessionMerchant(m),
		"permissions": []string{},
		"csrf_token":  sess.CSRF,
	}
}

// session GET /auth/session：当前商户信息与 CSRF 令牌。未登录返回 401。
func (h *handler) session(w http.ResponseWriter, r *http.Request) {
	httpx.OK(w, sessionData(current(r), auth.MerchantFrom(r.Context())))
}

// logout POST /auth/logout：注销当前会话。会话已失效时同样返回成功（只清 Cookie）；会话有效时校验 CSRF。
func (h *handler) logout(w http.ResponseWriter, r *http.Request) {
	token := auth.TokenFromRequest(r, auth.KindMerchant)
	if token != "" {
		sess, err := h.a.Auth.GetSession(r.Context(), auth.KindMerchant, token)
		if err == nil {
			if !auth.CheckCSRF(r, sess) {
				httpx.Fail(w, r, model.ErrCSRF)
				return
			}
			h.a.Auth.AuditAs(auth.WithSession(r.Context(), sess), model.ActorMerchant, sess.SubjectID, httpx.ClientIP(r), auth.ActionLogout, sess.Name, nil)
		}
	}
	h.a.Auth.Logout(w, r, auth.KindMerchant)
	httpx.OK(w, nil)
}

// 验证码申请者标识：发码时种下的随机 Cookie，之后只有带着它的浏览器能使用那个验证码（见 account.Requester）。
const (
	requesterCookie    = "gp_code"
	requesterCookieAge = 24 * time.Hour
)

func validRequesterNonce(v string) bool {
	if len(v) != 48 {
		return false
	}
	_, err := hex.DecodeString(v)
	return err == nil
}

// withRequester 把验证码申请者（Cookie 与来源地址）放进 context。
func withRequester(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rq := account.Requester{IP: httpx.ClientIP(r)}
		if c, err := r.Cookie(requesterCookie); err == nil && validRequesterNonce(c.Value) {
			rq.Nonce = c.Value
		}
		next.ServeHTTP(w, r.WithContext(account.WithRequester(r.Context(), rq)))
	})
}

// ensureRequester 返回带申请者标识的 context：浏览器还没有标识时生成一个，并（重新）写入 Cookie。
func (h *handler) ensureRequester(w http.ResponseWriter, r *http.Request) (context.Context, error) {
	rq := account.Requester{IP: httpx.ClientIP(r)}
	if c, err := r.Cookie(requesterCookie); err == nil && validRequesterNonce(c.Value) {
		rq.Nonce = c.Value
	} else {
		b := make([]byte, 24)
		if _, err := rand.Read(b); err != nil {
			return nil, err
		}
		rq.Nonce = hex.EncodeToString(b)
	}
	http.SetCookie(w, &http.Cookie{
		Name: requesterCookie, Value: rq.Nonce, Path: Prefix, MaxAge: int(requesterCookieAge.Seconds()),
		HttpOnly: true, Secure: h.a.Auth.CookieSecure(), SameSite: http.SameSiteLaxMode,
	})
	return account.WithRequester(r.Context(), rq), nil
}

type sendCodeReq struct {
	Email string `json:"email"`
	Phone string `json:"phone"` // 扩展：填手机号时发送短信验证码（与 email 二选一）
	Scene string `json:"scene"`
}

// sendCode POST /auth/send-code：{email,scene}，scene 为 register | reset | bind；
// 扩展：{phone,scene} 发送短信验证码，scene 另支持 login（短信登录）。
// bind（已登录商户绑定 / 更换邮箱或手机号）需要有效会话与 CSRF 令牌。
func (h *handler) sendCode(w http.ResponseWriter, r *http.Request) {
	var in sendCodeReq
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	req := account.SendCodeInput{Email: in.Email, Phone: in.Phone, Scene: strings.TrimSpace(in.Scene), IP: httpx.ClientIP(r)}
	if req.Scene == account.SceneBind {
		sess, err := h.a.Auth.GetSession(r.Context(), auth.KindMerchant, auth.TokenFromRequest(r, auth.KindMerchant))
		if err != nil {
			if errors.Is(err, auth.ErrNoSession) {
				err = model.ErrUnauthorized
			}
			httpx.Fail(w, r, err)
			return
		}
		if !auth.CheckCSRF(r, sess) {
			httpx.Fail(w, r, model.ErrCSRF)
			return
		}
		req.MerchantID = sess.SubjectID
	}
	ctx, err := h.ensureRequester(w, r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	ttl, err := h.a.Account.SendCode(ctx, req)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{"expires_in": ttl})
}

type registerReq struct {
	Email      string `json:"email"`
	EmailCode  string `json:"email_code"`
	Password   string `json:"password"`
	InviteCode string `json:"invite_code"`
	Phone      string `json:"phone"`    // 扩展：手机号注册（与 email 二选一）
	SMSCode    string `json:"sms_code"` // 扩展：手机号注册的短信验证码（scene=register）
	Ref        string `json:"ref"`      // 扩展：邀请链接里的推广码（商户增值，可空）
}

// register POST /auth/register。成功返回 {id,status}；不会自动登录。
func (h *handler) register(w http.ResponseWriter, r *http.Request) {
	var in registerReq
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	m, err := h.a.Account.Register(r.Context(), account.RegisterInput{
		Email: in.Email, EmailCode: in.EmailCode, Password: in.Password, InviteCode: in.InviteCode, IP: httpx.ClientIP(r),
		Phone: in.Phone, SMSCode: in.SMSCode, Ref: in.Ref,
	})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{"id": m.ID, "status": m.Status})
}

type resetPasswordReq struct {
	Email     string `json:"email"`
	EmailCode string `json:"email_code"`
	Password  string `json:"password"`
	Phone     string `json:"phone"`    // 扩展：用已验证的手机号找回（与 email 二选一）
	SMSCode   string `json:"sms_code"` // 扩展：短信验证码（scene=reset）
}

// resetPassword POST /auth/reset-password：邮箱验证码 + 新密码（扩展：或手机号 + 短信验证码）。成功后该商户的全部会话被吊销。
func (h *handler) resetPassword(w http.ResponseWriter, r *http.Request) {
	var in resetPasswordReq
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	res, err := h.a.Account.ResetPasswordResult(r.Context(), account.ResetPasswordInput{
		Email: in.Email, EmailCode: in.EmailCode, Password: in.Password, IP: httpx.ClientIP(r),
		Phone: in.Phone, SMSCode: in.SMSCode,
	})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.a.Auth.ClearCookie(w, auth.KindMerchant)
	// 重置密码不会解除第三方登录绑定、也不会关闭密钥登录：告诉刚证明了邮箱 / 手机号归属的人还有哪些登录方式仍然有效
	bindings := res.Bindings
	if bindings == nil {
		bindings = []string{}
	}
	httpx.OK(w, map[string]any{"bindings": bindings, "key_login": res.KeyLogin, "reclaimed": res.Reclaimed})
}

var _ json.Unmarshaler = (*flexInt64)(nil)
