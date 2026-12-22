package admin

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/account"
	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
)

// 本文件的审计动作名。登录 / 退出 / 改密沿用 auth.ActionXxx。
const (
	actTOTPEnable  = "admin.totp.enable"
	actTOTPDisable = "admin.totp.disable"
	actSessionKick = "admin.session.revoke"
	actReauthFail  = "admin.reauth.fail" // 敏感操作前的二次验证密码错误
)

// msgBadTOTP 是 auth.AdminLogin 在动态码错误时返回的文案。
const msgBadTOTP = "动态验证码错误"

// sessionData 是 GET /auth/session 与登录成功的响应体。
func (h *handler) sessionData(r *http.Request, sess *auth.Session) (map[string]any, error) {
	admin, err := store.AdminGet(r.Context(), h.a.Pool, sess.SubjectID)
	if err != nil {
		return nil, notFound(err, "管理员不存在")
	}
	perms := sess.Perms
	if sess.IsSuper {
		perms = perms[:0:0]
		for _, d := range model.AllPerms() {
			perms = append(perms, d.Key)
		}
	}
	if perms == nil {
		perms = []string{}
	}
	return map[string]any{
		"user": map[string]any{
			"id": admin.ID, "username": admin.Username, "is_super": sess.IsSuper, "totp_enabled": admin.TOTPEnabled,
			"last_login_at": admin.LastLoginAt, "last_login_ip": admin.LastLoginIP,
		},
		"is_super":    sess.IsSuper,
		"permissions": perms,
		"csrf_token":  sess.CSRF,
		"expires_at":  sess.ExpiresAt,
		"site_name":   h.a.Conf.GetString(r.Context(), sysconf.KeySiteName),
	}, nil
}

// POST /auth/login
func (h *handler) login(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Username string `json:"username"`
		Password string `json:"password"`
		TOTPCode string `json:"totp_code"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	token, sess, err := h.a.Auth.AdminLogin(r.Context(), auth.AdminLoginInput{
		Username: in.Username, Password: in.Password, TOTPCode: strings.TrimSpace(in.TOTPCode),
		IP: httpx.ClientIP(r), UA: r.UserAgent(),
	})
	if err != nil {
		// 需要二次验证（未带动态码，或动态码不正确）：在失败信封里带上 totp_required，前端据此展示动态码输入框
		// （auth.AdminLogin 对动态码错误没有单独的业务码，这里按其固定文案识别）
		if be, ok := model.AsBizError(err); ok && (errors.Is(err, model.ErrNeedTOTP) || be.Msg == msgBadTOTP) {
			httpx.JSON(w, be.HTTPStatus, httpx.Envelope{Code: be.Code, Msg: be.Msg, Data: map[string]any{"totp_required": true}})
			return
		}
		httpx.Fail(w, r, err)
		return
	}
	h.a.Auth.SetCookie(w, auth.KindAdmin, token)
	// 刚用密码（及动态码）登录：视为已通过二次验证，开始一段宽限期（见 reauth.go）
	h.markReauth(r.Context(), token, sess)
	data, err := h.sessionData(r, sess)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, data)
}

// POST /auth/logout
func (h *handler) logout(w http.ResponseWriter, r *http.Request) {
	// 退出不要求 CSRF：最坏情况只是被动下线。带着有效会话时记一条审计
	if token := auth.TokenFromRequest(r, auth.KindAdmin); token != "" {
		if sess, err := h.a.Auth.GetSession(r.Context(), auth.KindAdmin, token); err == nil {
			h.a.Auth.AuditAs(r.Context(), model.ActorAdmin, sess.SubjectID, httpx.ClientIP(r), auth.ActionLogout, sess.Name, nil)
		}
		h.clearReauth(r.Context(), token)
	}
	h.a.Auth.Logout(w, r, auth.KindAdmin)
	httpx.OK(w, nil)
}

// GET /auth/session
func (h *handler) session(w http.ResponseWriter, r *http.Request) {
	data, err := h.sessionData(r, me(r))
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, data)
}

// verifyMyTOTP 校验当前管理员的动态码：失败写审计并计入动态码锁定（与登录同一套）。
func (h *handler) verifyMyTOTP(r *http.Request, admin *model.AdminUser, code string) error {
	ctx := r.Context()
	if code = strings.TrimSpace(code); code == "" {
		return model.ErrReauthFailed.WithMsg("请输入动态验证码")
	}
	if d := h.a.Auth.TOTPLocked(ctx, auth.KindAdmin, admin.ID); d > 0 {
		return auth.TOTPLockedErr(d)
	}
	if h.a.Auth.TOTPVerifySealed(ctx, auth.KindAdmin, admin.ID, admin.TOTPSecret, code) {
		return nil
	}
	h.audit(r, actReauthFail, admin.Username, map[string]any{"path": r.URL.Path, "reason": "bad_totp"})
	if d := h.a.Auth.TOTPLocked(ctx, auth.KindAdmin, admin.ID); d > 0 {
		return auth.TOTPLockedErr(d)
	}
	return model.ErrReauthFailed.WithMsg("动态验证码不正确")
}

// POST /profile/password {old_password, new_password, totp_code?}
// 原密码与其它敏感操作的二次验证共用锁定与审计（否则拿到会话的人可以在这里无限次猜密码）；开启了二次验证时还要动态码。
func (h *handler) changePassword(w http.ResponseWriter, r *http.Request) {
	var in struct {
		OldPassword string `json:"old_password"`
		NewPassword string `json:"new_password"`
		TOTPCode    string `json:"totp_code"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	// 先检查新密码：格式不对时不消耗动态码（每个只能用一次）
	if err := auth.ValidatePassword(in.NewPassword); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	admin, err := h.verifyMyPassword(r, in.OldPassword)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if admin.TOTPEnabled {
		if err := h.verifyMyTOTP(r, admin, in.TOTPCode); err != nil {
			httpx.FailData(w, r, err, map[string]any{"totp_required": true})
			return
		}
	}
	sess := me(r)
	if err := h.a.Auth.AdminChangePassword(r.Context(), sess.SubjectID, in.OldPassword, in.NewPassword); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, auth.ActionPasswordChange, sess.Name, nil)
	// 改密会吊销全部会话（含当前会话）：清掉 Cookie，前端回到登录页
	h.a.Auth.ClearCookie(w, auth.KindAdmin)
	httpx.OK(w, map[string]any{"relogin": true})
}

// verifyMyPassword 二次验证当前管理员的登录密码（敏感操作前调用）。
// 失败计入登录限速（账号维度为 "reauth:<管理员 ID>"，与登录同一套阶梯锁定），锁定期间返回 429；
// 密码未填或错误返回 422 + 业务码 model.CodeReauthFailed（不用 401，以免前端当作会话失效）。
// 校验通过后本会话进入二次验证宽限期（见 reauth.go）。
func (h *handler) verifyMyPassword(r *http.Request, password string) (*model.AdminUser, error) {
	ctx := r.Context()
	sess := me(r)
	acct, ip := "reauth:"+idStr(sess.SubjectID), httpx.ClientIP(r)
	if err := h.a.Auth.CheckLogin(ctx, auth.KindAdmin, acct, ip); err != nil {
		return nil, err
	}
	admin, err := store.AdminGet(ctx, h.a.Pool, sess.SubjectID)
	if err != nil {
		return nil, notFound(err, "管理员不存在")
	}
	if password == "" {
		return nil, model.ErrReauthFailed.WithMsg("请输入你的登录密码")
	}
	if ok, _ := auth.VerifyPassword(admin.PasswordHash, password, ""); !ok {
		res, ferr := h.a.Auth.LoginFailed(ctx, auth.KindAdmin, acct, ip)
		if ferr != nil {
			h.a.Logger.Warn("admin: 登记二次验证失败次数出错", "admin_id", admin.ID, "err", ferr)
		}
		h.audit(r, actReauthFail, admin.Username, map[string]any{"path": r.URL.Path, "fails": res.Fails})
		if res.LockedFor > 0 {
			return nil, model.ErrLoginLocked.WithMsg("密码错误次数过多，请 %d 分钟后再试", max(1, int(res.LockedFor/time.Minute)))
		}
		return nil, model.ErrReauthFailed
	}
	if err := h.a.Auth.LoginSucceededFrom(ctx, auth.KindAdmin, acct, ip); err != nil {
		h.a.Logger.Warn("admin: 清除二次验证失败次数出错", "admin_id", admin.ID, "err", err)
	}
	h.markReauth(ctx, auth.TokenFromRequest(r, auth.KindAdmin), sess)
	return admin, nil
}

func totpSetupKey(adminID int64) string { return "admin:totp:setup:" + idStr(adminID) }

// POST /profile/totp/setup
// 生成待绑定的密钥（10 分钟内有效），返回密钥、otpauth 地址与二维码；提交动态码确认后才真正启用。
func (h *handler) totpSetup(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Password string `json:"password"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	admin, err := h.verifyMyPassword(r, in.Password)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if admin.TOTPEnabled {
		httpx.Fail(w, r, model.Conflict("已开启二次验证，如需更换请先关闭"))
		return
	}
	issuer := h.a.Conf.GetString(r.Context(), sysconf.KeySiteName)
	if issuer == "" {
		issuer = "GoePay"
	}
	secretB32, otpauthURL, err := auth.TOTPGenerate(issuer+" 管理后台", admin.Username)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	sealed, err := h.a.Secret.Seal(secretB32)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if err := h.a.Cache.Set(r.Context(), totpSetupKey(admin.ID), sealed, 10*time.Minute); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	qr, err := account.QRCodeDataURL(otpauthURL, 240)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.OK(w, map[string]any{"secret": secretB32, "otpauth_url": otpauthURL, "qr_data_url": qr, "expires_in": 600})
}

// POST /profile/totp/enable
func (h *handler) totpEnable(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Code string `json:"code"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	sess := me(r)
	sealed, ok, err := h.a.Cache.Get(r.Context(), totpSetupKey(sess.SubjectID))
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if !ok {
		httpx.Fail(w, r, model.Rejected("绑定已过期，请重新生成二维码"))
		return
	}
	secretB32, err := h.a.Secret.Open(sealed)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if !h.a.Auth.TOTPVerify(r.Context(), auth.KindAdmin, sess.SubjectID, secretB32, strings.TrimSpace(in.Code)) {
		httpx.Fail(w, r, model.Rejected("动态验证码不正确"))
		return
	}
	if _, err := store.AdminUpdate(r.Context(), h.a.Pool, sess.SubjectID, store.Fields{"totp_secret": sealed, "totp_enabled": true}); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	_ = h.a.Cache.Del(r.Context(), totpSetupKey(sess.SubjectID))
	// 当前会话保留，其它设备下线
	if _, err := h.a.Auth.RevokeOthers(r.Context(), auth.KindAdmin, sess.SubjectID, auth.TokenFromRequest(r, auth.KindAdmin)); err != nil {
		h.a.Logger.WarnContext(r.Context(), "admin: 开启二次验证后吊销其它会话失败", "admin_id", sess.SubjectID, "err", err)
	}
	h.audit(r, actTOTPEnable, sess.Name, nil)
	httpx.OK(w, map[string]any{"totp_enabled": true})
}

// POST /profile/totp/disable
func (h *handler) totpDisable(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Password string `json:"password"`
		Code     string `json:"code"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	admin, err := h.verifyMyPassword(r, in.Password)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if !admin.TOTPEnabled {
		httpx.OK(w, map[string]any{"totp_enabled": false})
		return
	}
	if !h.a.Auth.TOTPVerifySealed(r.Context(), auth.KindAdmin, admin.ID, admin.TOTPSecret, strings.TrimSpace(in.Code)) {
		httpx.Fail(w, r, model.Rejected("动态验证码不正确"))
		return
	}
	if _, err := store.AdminUpdate(r.Context(), h.a.Pool, admin.ID, store.Fields{"totp_secret": nil, "totp_enabled": false}); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actTOTPDisable, admin.Username, nil)
	httpx.OK(w, map[string]any{"totp_enabled": false})
}

// GET /profile/login-logs
func (h *handler) myLoginLogs(w http.ResponseWriter, r *http.Request) {
	p := httpx.ParsePage(r)
	actor := int16(model.ActorAdmin)
	items, total, err := store.AuditList(r.Context(), h.a.Pool, store.AuditFilter{ActorType: &actor, ActorID: me(r).SubjectID, Action: "login%"}, p)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.Paged(w, items, total, p)
}

// GET /profile/sessions
func (h *handler) mySessions(w http.ResponseWriter, r *http.Request) {
	list, err := h.a.Auth.ListSessions(r.Context(), auth.KindAdmin, me(r).SubjectID, auth.TokenFromRequest(r, auth.KindAdmin))
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if list == nil {
		list = []auth.SessionInfo{}
	}
	httpx.OK(w, map[string]any{"items": list})
}

// DELETE /profile/sessions/{id}
func (h *handler) revokeMySession(w http.ResponseWriter, r *http.Request) {
	sess := me(r)
	hit, err := h.a.Auth.RevokeSession(r.Context(), auth.KindAdmin, sess.SubjectID, chi.URLParam(r, "id"))
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if !hit {
		httpx.Fail(w, r, model.NotFound("会话不存在或已失效"))
		return
	}
	h.audit(r, actSessionKick, sess.Name, nil)
	httpx.OK(w, nil)
}
