package merchant

import (
	"net/http"

	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/account"
	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/service/sysconf"
)

// developerInfo GET /developer/info：API 接入信息。密钥只给掩码，完整值需经 /developer/key/reveal 二次验证后查看。
func (h *handler) developerInfo(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	m := current(r)
	site := h.a.SiteURL(ctx)
	platB64, platPEM := h.a.Account.PlatformPublicKey(ctx)
	httpx.OK(w, map[string]any{
		"merchant_id": m.ID,
		"api_url":     site, // 接口根地址（以 / 结尾）
		"endpoints": map[string]string{ // 常用接口地址，便于直接复制
			"submit":    site + "submit.php",
			"mapi":      site + "mapi.php",
			"api":       site + "api.php",
			"v2_submit": site + "api/pay/submit",
			"v2_create": site + "api/pay/create",
			"v2_query":  site + "api/pay/query",
			"v2_refund": site + "api/pay/refund",
		},
		"key_type":                m.KeyType, // 0 允许 MD5 与 RSA；1 仅 RSA
		"api_key_masked":          h.a.Account.MaskedAPIKey(m),
		"public_key":              m.PublicKey, // 商户自己的 RSA 公钥（base64 DER）；未配置为空串
		"has_public_key":          m.PublicKey != "",
		"platform_public_key":     platB64, // 平台 RSA 公钥（base64 DER）
		"platform_public_key_pem": platPEM,
		"key_login":               m.KeyLogin,
		"key_login_open":          h.a.Conf.GetBool(ctx, sysconf.KeyKeyLoginOpen),
		"refund_enabled":          m.RefundEnabled,
		"transfer_enabled":        m.TransferEnabled,
		"fee_mode":                m.FeeMode,
		"pay_min":                 m.PayMin,
		"pay_max":                 m.PayMax,
		"has_password":            m.PasswordHash != "",
		"domain_check":            h.a.Account.DomainCheckEnabled(ctx),
	})
}

// developerPayTypes GET /developer/pay-types：可用支付方式与费率。
func (h *handler) developerPayTypes(w http.ResponseWriter, r *http.Request) {
	rates, err := h.a.Account.PayRates(r.Context(), auth.MerchantID(r.Context()))
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{"items": rates, "fee_mode": current(r).FeeMode})
}

type passwordReq struct {
	Password string `json:"password"`
}

// keyReveal POST /developer/key/reveal：二次验证登录密码后查看 MD5 密钥（写审计）。
func (h *handler) keyReveal(w http.ResponseWriter, r *http.Request) {
	var in passwordReq
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	key, err := h.a.Account.RevealAPIKey(r.Context(), auth.MerchantID(r.Context()), in.Password, httpx.ClientIP(r))
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{"api_key": key})
}

// keyReset POST /developer/key/reset：二次验证登录密码后重置 MD5 密钥；旧密钥立即失效，新密钥仅本次返回。
func (h *handler) keyReset(w http.ResponseWriter, r *http.Request) {
	var in passwordReq
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	key, err := h.a.Account.ResetAPIKey(r.Context(), auth.MerchantID(r.Context()), in.Password, httpx.ClientIP(r),
		auth.TokenFromRequest(r, auth.KindMerchant))
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{"api_key": key})
}

type keyTypeReq struct {
	KeyType  *int16 `json:"key_type"`
	Password string `json:"password"`
}

// keyType PUT /developer/key-type：切换签名方式（0 允许 MD5 与 RSA；1 仅 RSA，需已配置公钥）。
func (h *handler) keyType(w http.ResponseWriter, r *http.Request) {
	var in keyTypeReq
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if in.KeyType == nil {
		httpx.Fail(w, r, model.BadRequest("请选择签名方式"))
		return
	}
	m, err := h.a.Account.SetKeyType(r.Context(), auth.MerchantID(r.Context()), *in.KeyType, in.Password, httpx.ClientIP(r))
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{"key_type": m.KeyType})
}

type publicKeyReq struct {
	PublicKey string `json:"public_key"`
	Password  string `json:"password"`
}

// publicKey PUT /developer/public-key：设置 / 更换商户 RSA 公钥（PEM 或 base64，≥2048 位）；空串为清除。
func (h *handler) publicKey(w http.ResponseWriter, r *http.Request) {
	var in publicKeyReq
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	m, err := h.a.Account.SetPublicKey(r.Context(), auth.MerchantID(r.Context()), in.PublicKey, in.Password, httpx.ClientIP(r))
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{"public_key": m.PublicKey, "has_public_key": m.PublicKey != ""})
}

type keyLoginReq struct {
	Enabled  *bool  `json:"enabled"`
	Password string `json:"password"`
}

// keyLogin PUT /developer/key-login：开启 / 关闭「商户 ID + 密钥」登录。
func (h *handler) keyLogin(w http.ResponseWriter, r *http.Request) {
	var in keyLoginReq
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if in.Enabled == nil {
		httpx.Fail(w, r, model.BadRequest("缺少参数 enabled"))
		return
	}
	m, err := h.a.Account.SetKeyLogin(r.Context(), auth.MerchantID(r.Context()), *in.Enabled, in.Password, httpx.ClientIP(r))
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{"key_login": m.KeyLogin})
}

// ---------------------------------------------------------------- 授权域名

// domainList GET /developer/domains：授权域名列表（不分页，数量上限很小）。
func (h *handler) domainList(w http.ResponseWriter, r *http.Request) {
	list, err := h.a.Account.Domains(r.Context(), auth.MerchantID(r.Context()))
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{
		"items":        toDomains(list),
		"max":          account.MaxDomains,
		"domain_check": h.a.Account.DomainCheckEnabled(r.Context()),
	})
}

type domainReq struct {
	Domain string `json:"domain"`
}

// domainAdd POST /developer/domains：提交授权域名（待审核）。
func (h *handler) domainAdd(w http.ResponseWriter, r *http.Request) {
	var in domainReq
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	d, err := h.a.Account.AddDomain(r.Context(), auth.MerchantID(r.Context()), in.Domain, httpx.ClientIP(r))
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, domainDTO{ID: d.ID, Domain: d.Domain, Status: d.Status, CreatedAt: d.CreatedAt})
}

// domainDelete DELETE /developer/domains/{id}。非本人域名返回 404。
func (h *handler) domainDelete(w http.ResponseWriter, r *http.Request) {
	if err := h.a.Account.DeleteDomain(r.Context(), auth.MerchantID(r.Context()), pathID(r, "id"), httpx.ClientIP(r)); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, nil)
}
