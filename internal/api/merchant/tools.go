package merchant

import (
	"net/http"
	"strings"

	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/account"
	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/service/sysconf"
)

// deviceOf 按 User-Agent 粗分买家设备：wechat / alipay / qq / mobile / pc。
func deviceOf(ua string) string {
	l := strings.ToLower(ua)
	switch {
	case strings.Contains(l, "micromessenger"):
		return "wechat"
	case strings.Contains(l, "alipayclient"):
		return "alipay"
	case strings.Contains(l, "qq/"):
		return "qq"
	case strings.Contains(l, "mobile") || strings.Contains(l, "android") || strings.Contains(l, "iphone") || strings.Contains(l, "ipad"):
		return "mobile"
	}
	return "pc"
}

// toolsConfig GET /tools/config：测试支付与余额充值的开关、金额范围与可选支付方式。
func (h *handler) toolsConfig(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	m := current(r)
	open, minAmt, maxAmt := h.a.Account.RechargeLimits(ctx)
	rates, err := h.a.Account.PayRates(ctx, m.ID)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	types := []map[string]any{}
	seen := map[string]bool{}
	for _, pr := range rates {
		if !pr.Available || seen[pr.Name] {
			continue
		}
		seen[pr.Name] = true
		types = append(types, map[string]any{"name": pr.Name, "show_name": pr.ShowName})
	}
	httpx.OK(w, map[string]any{
		"test_pay_open":       h.a.Conf.GetBool(ctx, sysconf.KeyTestPayOpen),
		"test_pay_max_amount": account.TestPayMaxAmount,
		"recharge_open":       open,
		"recharge_min_amount": minAmt,
		"recharge_max_amount": maxAmt, // 0 = 不限
		"pay_types":           types,
		"balance":             m.Balance,
		"active":              m.Status == model.MerchantNormal,
	})
}

type toolOrderReq struct {
	Amount  money.Amount `json:"amount"`
	PayType string       `json:"pay_type"` // 可选；不传进入收银台选择
}

func (h *handler) toolOrder(w http.ResponseWriter, r *http.Request,
	create func(in account.ToolOrderInput) (*account.ToolOrder, error), action string) {
	var in toolOrderReq
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	o, err := create(account.ToolOrderInput{
		Amount: in.Amount, PayType: in.PayType, ClientIP: httpx.ClientIP(r), Device: deviceOf(r.UserAgent()),
	})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.a.Auth.Audit(r, action, o.TradeNo, map[string]any{"amount": o.Amount.String()})
	httpx.OK(w, o)
}

// testPay POST /tools/test-pay：创建测试支付订单，返回 {trade_no, amount, pay_url}。
func (h *handler) testPay(w http.ResponseWriter, r *http.Request) {
	mid := auth.MerchantID(r.Context())
	h.toolOrder(w, r, func(in account.ToolOrderInput) (*account.ToolOrder, error) {
		return h.a.Account.TestPay(r.Context(), mid, in)
	}, "merchant.test_pay")
}

// recharge POST /tools/recharge：创建余额充值订单，返回 {trade_no, amount, pay_url}。
func (h *handler) recharge(w http.ResponseWriter, r *http.Request) {
	mid := auth.MerchantID(r.Context())
	h.toolOrder(w, r, func(in account.ToolOrderInput) (*account.ToolOrder, error) {
		return h.a.Account.Recharge(r.Context(), mid, in)
	}, "merchant.recharge")
}

// payCode GET /tools/paycode：固定收款码地址与二维码（data URL）。
func (h *handler) payCode(w http.ResponseWriter, r *http.Request) {
	url, err := h.a.Account.PayCodeURL(r.Context(), auth.MerchantID(r.Context()))
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	qr, err := account.QRCodeDataURL(url, 360)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{
		"url":        url,
		"qrcode":     qr,                            // data:image/png;base64,...
		"qrcode_url": Prefix + "/tools/paycode.png", // 同一张二维码的 PNG 地址（可加 ?size=120~1024、&download=1）
		"pay_status": current(r).PayStatus,          // 商户收款开关：0 时收款码打开后无法付款
		"site_name":  h.a.Conf.GetString(r.Context(), sysconf.KeySiteName),
	})
}

// payCodePNG GET /tools/paycode.png[?size=&download=1]：收款码二维码图片。
func (h *handler) payCodePNG(w http.ResponseWriter, r *http.Request) {
	url, err := h.a.Account.PayCodeURL(r.Context(), auth.MerchantID(r.Context()))
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	png, err := account.QRCodePNG(url, httpx.QueryInt(r, "size", 360))
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	hd := w.Header()
	hd.Set("Content-Type", "image/png")
	hd.Set("Cache-Control", "private, no-store")
	hd.Set("X-Content-Type-Options", "nosniff")
	if httpx.QueryBool(r, "download", false) {
		hd.Set("Content-Disposition", `attachment; filename="paycode.png"`)
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(png)
}
