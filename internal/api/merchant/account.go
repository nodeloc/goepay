package merchant

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/account"
	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/store"
)

func (h *handler) groupName(r *http.Request, groupID int64) string {
	g, err := store.GroupGet(r.Context(), h.a.Pool, groupID)
	if err != nil {
		return ""
	}
	return g.Name
}

// profile GET /account/profile：商户资料。
func (h *handler) profile(w http.ResponseWriter, r *http.Request) {
	m := current(r)
	httpx.OK(w, toProfile(m, h.groupName(r, m.GroupID)))
}

type profileReq struct {
	Phone    *string `json:"phone"`
	QQ       *string `json:"qq"`
	SiteURL  *string `json:"site_url"`
	Password string  `json:"password"` // 仅清空手机号时需要
}

// profileUpdate PUT /account/profile：修改 QQ / 站点地址（只改传了的字段）。手机号只能清空（需要登录密码），
// 换号走 POST /account/phone（短信验证）；传入与当前相同的手机号会被忽略。
func (h *handler) profileUpdate(w http.ResponseWriter, r *http.Request) {
	var in profileReq
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	m, err := h.a.Account.UpdateProfile(r.Context(), auth.MerchantID(r.Context()), account.ProfileInput{
		Phone: in.Phone, QQ: in.QQ, SiteURL: in.SiteURL, Password: in.Password, IP: httpx.ClientIP(r),
	})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, toProfile(m, h.groupName(r, m.GroupID)))
}

type emailReq struct {
	Email     string `json:"email"`
	EmailCode string `json:"email_code"`
	Password  string `json:"password"`
}

// emailChange POST /account/email：绑定 / 更换邮箱（登录密码 + 新邮箱验证码，验证码经 /auth/send-code scene=bind 获取）。
func (h *handler) emailChange(w http.ResponseWriter, r *http.Request) {
	var in emailReq
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if err := h.a.Account.ChangeEmail(r.Context(), auth.MerchantID(r.Context()), account.ChangeEmailInput{
		Email: in.Email, EmailCode: in.EmailCode, Password: in.Password, IP: httpx.ClientIP(r),
		KeepToken: auth.TokenFromRequest(r, auth.KindMerchant),
	}); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, nil)
}

type passwordChangeReq struct {
	OldPassword string `json:"old_password"`
	NewPassword string `json:"new_password"`
	// 仅「尚未设置登录密码」的账号首次设置时使用：发往账号绑定邮箱 / 已验证手机号的验证码
	// （经 /auth/send-code scene=reset 获取），二选一
	EmailCode string `json:"email_code"`
	SMSCode   string `json:"sms_code"`
	// 已停用：早期版本用商户密钥作为首次设置的凭据。字段保留只为让旧前端得到明确的提示而不是「未知字段」
	Key string `json:"key"`
}

// passwordChange POST /account/password：修改登录密码，成功后其它会话下线、当前会话保留。
// 账号尚未设置密码时为首次设置：{new_password, email_code | sms_code}，不再接受商户密钥（key）。
func (h *handler) passwordChange(w http.ResponseWriter, r *http.Request) {
	var in passwordChangeReq
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if err := h.a.Account.ChangePassword(r.Context(), auth.MerchantID(r.Context()), account.ChangePasswordInput{
		OldPassword: in.OldPassword, NewPassword: in.NewPassword, EmailCode: in.EmailCode, SMSCode: in.SMSCode, IP: httpx.ClientIP(r),
		KeepToken: auth.TokenFromRequest(r, auth.KindMerchant),
	}); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, nil)
}

// totpSetup POST /account/totp/setup：{password} → {secret, otpauth_url, qrcode}。密钥在确认前不生效。
func (h *handler) totpSetup(w http.ResponseWriter, r *http.Request) {
	var in passwordReq
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	res, err := h.a.Account.TOTPSetup(r.Context(), auth.MerchantID(r.Context()), in.Password, httpx.ClientIP(r))
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	qr, err := account.QRCodeDataURL(res.URL, 240)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{"secret": res.Secret, "otpauth_url": res.URL, "qrcode": qr, "expires_in": 600})
}

type totpCodeReq struct {
	Code     string `json:"code"`
	Password string `json:"password"`
}

// totpEnable POST /account/totp/enable：{code} 确认绑定。
func (h *handler) totpEnable(w http.ResponseWriter, r *http.Request) {
	var in totpCodeReq
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if err := h.a.Account.TOTPEnable(r.Context(), auth.MerchantID(r.Context()), in.Code, httpx.ClientIP(r),
		auth.TokenFromRequest(r, auth.KindMerchant)); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{"totp_enabled": true})
}

// totpDisable POST /account/totp/disable：{password, code} 关闭二次验证。
func (h *handler) totpDisable(w http.ResponseWriter, r *http.Request) {
	var in totpCodeReq
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if err := h.a.Account.TOTPDisable(r.Context(), auth.MerchantID(r.Context()), in.Password, in.Code, httpx.ClientIP(r),
		auth.TokenFromRequest(r, auth.KindMerchant)); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{"totp_enabled": false})
}

// ---------------------------------------------------------------- 登录日志与会话

type loginLogDTO struct {
	ID        int64     `json:"id"`
	Action    string    `json:"action"`  // login / login_fail / logout
	Success   bool      `json:"success"` // 是否为成功的登录
	Method    string    `json:"method"`  // password / key（成功登录时）
	Reason    string    `json:"reason"`  // 失败原因代码：bad_password / bad_totp / bad_key / banned / key_login_disabled
	IP        string    `json:"ip"`
	CreatedAt time.Time `json:"created_at"`
}

// loginLogs GET /account/login-logs：本商户的登录记录（成功、失败、退出），来自审计日志。
func (h *handler) loginLogs(w http.ResponseWriter, r *http.Request) {
	actor := int16(model.ActorMerchant)
	f := store.AuditFilter{ActorType: &actor, ActorID: auth.MerchantID(r.Context()), Action: "login%"}
	if a := httpx.QueryString(r, "action"); a != "" {
		switch a {
		case auth.ActionLogin, auth.ActionLoginFail:
			f.Action = a
		default:
			httpx.Fail(w, r, model.BadRequest("参数 action 不正确"))
			return
		}
	}
	p := httpx.ParsePage(r)
	items, total, err := store.AuditList(r.Context(), h.a.Pool, f, p)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	out := make([]loginLogDTO, 0, len(items))
	for _, it := range items {
		if it.ActorID != f.ActorID || it.ActorType != actor { // 纵深防御
			continue
		}
		var d struct {
			Reason string `json:"reason"`
			Method string `json:"method"`
		}
		_ = json.Unmarshal(it.Detail, &d)
		out = append(out, loginLogDTO{
			ID: it.ID, Action: it.Action, Success: it.Action == auth.ActionLogin, Method: d.Method, Reason: d.Reason,
			IP: it.IP, CreatedAt: it.CreatedAt,
		})
	}
	httpx.Paged(w, out, total, p)
}

// sessionList GET /account/sessions：当前有效的登录会话。
func (h *handler) sessionList(w http.ResponseWriter, r *http.Request) {
	list, err := h.a.Auth.ListSessions(r.Context(), auth.KindMerchant, auth.MerchantID(r.Context()),
		auth.TokenFromRequest(r, auth.KindMerchant))
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{"items": list})
}

// sessionRevoke DELETE /account/sessions/{id}：下线指定会话（只能是自己的；不能下线当前会话，请用退出登录）。
func (h *handler) sessionRevoke(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	mid := auth.MerchantID(r.Context())
	if id == auth.SessionID(auth.TokenFromRequest(r, auth.KindMerchant)) {
		httpx.Fail(w, r, model.Rejected("不能下线当前会话，如需退出请使用「退出登录」"))
		return
	}
	hit, err := h.a.Auth.RevokeSession(r.Context(), auth.KindMerchant, mid, id)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if !hit {
		httpx.Fail(w, r, model.NotFound("会话不存在或已失效"))
		return
	}
	h.a.Auth.Audit(r, account.ActionSessionRevoke, id, nil)
	httpx.OK(w, nil)
}

// sessionRevokeOthers POST /account/sessions/revoke-others：下线除当前会话外的全部会话。
func (h *handler) sessionRevokeOthers(w http.ResponseWriter, r *http.Request) {
	n, err := h.a.Auth.RevokeOthers(r.Context(), auth.KindMerchant, auth.MerchantID(r.Context()),
		auth.TokenFromRequest(r, auth.KindMerchant))
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.a.Auth.Audit(r, account.ActionSessionRevoke, "others", map[string]any{"revoked": n})
	httpx.OK(w, map[string]any{"revoked": n})
}
