package admin

import (
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/oauthlogin"
	"github.com/nodeloc/goepay/internal/store"
)

// 商户的第三方登录绑定（微信 / 支付宝）与已验证手机号：查看与解除绑定。

// mountOAuth 注册第三方账号绑定的后台路由（在 /admin/api 之下）。
func (h *handler) mountOAuth(r chi.Router) {
	perm := h.a.Auth.RequireAdmin
	r.With(perm(model.PermMerchantView)).Get("/merchants/{id}/identities", h.identityList)
	r.With(perm(model.PermMerchantEdit), h.limit("sensitive", 30, time.Minute)).
		Delete("/merchants/{id}/identities/{provider}", h.identityUnbind)
}

// identityDTO 是一条绑定记录。外部身份标识（openid / user_id）不输出，手机号只输出遮挡值。
type identityDTO struct {
	Provider  string    `json:"provider"` // wechat / alipay / phone
	AppID     string    `json:"app_id"`
	Nickname  string    `json:"nickname"`
	Account   string    `json:"account"` // phone：遮挡后的手机号；其它为空
	CreatedAt time.Time `json:"created_at"`
}

// identityList GET /merchants/{id}/identities。
func (h *handler) identityList(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if _, err := store.MerchantGet(r.Context(), h.a.Pool, id); err != nil {
		httpx.Fail(w, r, notFound(err, "商户不存在"))
		return
	}
	list, err := store.IdentitiesOfMerchant(r.Context(), h.a.Pool, id)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	out := make([]identityDTO, 0, len(list))
	for _, it := range list {
		d := identityDTO{Provider: it.Provider, AppID: it.AppID, Nickname: it.Nickname, CreatedAt: it.CreatedAt}
		if it.Provider == model.IdentityPhone {
			d.Account = maskPhone(it.OpenID)
		}
		out = append(out, d)
	}
	httpx.OK(w, map[string]any{"items": out})
}

func maskPhone(p string) string {
	if len(p) < 7 {
		return "****"
	}
	return p[:3] + "****" + p[len(p)-4:]
}

// identityUnbind DELETE /merchants/{id}/identities/{provider}：解除商户的微信 / 支付宝绑定（写审计）。
func (h *handler) identityUnbind(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	provider := chi.URLParam(r, "provider")
	if err := h.a.OAuth.AdminUnbind(r.Context(), id, provider); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, oauthlogin.ActionAdminUnbind, idStr(id), map[string]any{"merchant_id": id, "provider": provider})
	httpx.OK(w, nil)
}
