package paypage

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/service/trade"
	"github.com/nodeloc/goepay/internal/store"
)

// 商户收款码：买家扫商户的固定二维码，自己输入金额付款。
//
// 防滥用：令牌（trade.VerifyPayCodeToken）保证地址不可枚举；下单按 IP 限速；
// 表单带一次性随机数，同一张表单重复提交（连点、刷新、后退再提交）只会得到同一笔订单。
const (
	payCodeFormTTL   = 15 * time.Minute
	payCodeRemarkMax = 30
	payCodeName      = "收款码付款"
)

var formIDRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

func payCodeFormKey(merchantID int64, id string) string {
	return "paypage:code:" + strconv.FormatInt(merchantID, 10) + ":" + id
}

type payCodeView struct {
	MerchantID   int64
	MerchantName string // 已脱敏
	Types        []cashierType
	Selected     string
	FormID       string
	Amount       string // 回填
	Remark       string // 回填
	Error        string
	Min, Max     string // 金额范围提示；Max 为空表示不限
}

// payCodeMerchant 校验令牌并读出可收款的商户；失败时已输出页面。
func (h *Handler) payCodeMerchant(w http.ResponseWriter, r *http.Request) *model.Merchant {
	id, err := strconv.ParseInt(chi.URLParam(r, "merchant_id"), 10, 64)
	if err != nil || id <= 0 || !h.trade.VerifyPayCodeToken(id, chi.URLParam(r, "token")) {
		h.gone(w, r)
		return nil
	}
	m, err := store.MerchantGet(r.Context(), h.a.Pool, id)
	if errors.Is(err, store.ErrNotFound) {
		h.gone(w, r)
		return nil
	}
	if err != nil {
		h.internal(w, r, "读取商户失败", err)
		return nil
	}
	if m.Status != model.MerchantNormal || m.PayStatus != model.StatusOn {
		h.message(w, r, http.StatusForbidden, "warn", "暂时无法收款", "该商户当前无法收款，请联系商户确认。")
		return nil
	}
	return m
}

// amountRange 返回该商户收款码的金额范围（全站与商户设置取交集）；max 为 0 表示不限。
func (h *Handler) amountRange(ctx context.Context, m *model.Merchant) (min, max money.Amount) {
	min = h.a.Conf.GetAmount(ctx, sysconf.KeyPayMinAmount)
	max = h.a.Conf.GetAmount(ctx, sysconf.KeyPayMaxAmount)
	if min < 1 {
		min = 1
	}
	if m.PayMin != nil && *m.PayMin > min {
		min = *m.PayMin
	}
	if m.PayMax != nil && *m.PayMax > 0 && (max <= 0 || *m.PayMax < max) {
		max = *m.PayMax
	}
	return min, max
}

func (h *Handler) payCodeForm(w http.ResponseWriter, r *http.Request, status int, m *model.Merchant, d payCodeView) {
	ctx := r.Context()
	dev := DetectDevice(r.UserAgent())
	d.MerchantID = m.ID
	d.MerchantName = maskName(m.SettleName)
	min, max := h.amountRange(ctx, m)
	d.Min = min.String()
	if max > 0 {
		d.Max = max.String()
	}
	// 金额未知，传 0 表示不按金额过滤；取不到列表时不展示选择器，下单后由收银台按实际金额列出
	if types, err := h.trade.PayTypesFor(ctx, m.ID, 0, string(dev)); err == nil {
		for _, t := range types {
			d.Types = append(d.Types, cashierType{Name: t.Name, ShowName: t.ShowName})
		}
	}
	if d.Selected == "" {
		// 在微信 / 支付宝里打开时默认选中对应的支付方式
		want := map[string]string{"wechat": "wxpay", "alipay": "alipay", "qq": "qqpay"}[string(dev)]
		for _, t := range d.Types {
			if t.Name == want {
				d.Selected = want
			}
		}
		if d.Selected == "" && len(d.Types) > 0 {
			d.Selected = d.Types[0].Name
		}
	}
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		h.internal(w, r, "生成表单编号失败", err)
		return
	}
	d.FormID = hex.EncodeToString(b[:])
	h.page(w, r, status, "paycode", &view{Title: "向商户付款", NoIndex: true, D: d})
}

// payCodePage 展示收款码页面。
func (h *Handler) payCodePage(w http.ResponseWriter, r *http.Request) {
	if m := h.payCodeMerchant(w, r); m != nil {
		h.payCodeForm(w, r, http.StatusOK, m, payCodeView{})
	}
}

// payCodeSubmit 创建收款码订单并进入支付流程。
func (h *Handler) payCodeSubmit(w http.ResponseWriter, r *http.Request) {
	m := h.payCodeMerchant(w, r)
	if m == nil {
		return
	}
	ctx := r.Context()
	if err := r.ParseForm(); err != nil {
		h.message(w, r, http.StatusBadRequest, "error", "请求不正确", "请返回上一页重新提交。")
		return
	}
	d := payCodeView{
		Amount:   strings.TrimSpace(r.PostForm.Get("money")),
		Remark:   cleanRemark(r.PostForm.Get("remark")),
		Selected: r.PostForm.Get("type"),
	}
	if d.Selected != "" && !payTypeRe.MatchString(d.Selected) {
		d.Selected = ""
	}
	reject := func(status int, msg string) {
		d.Error = msg
		h.payCodeForm(w, r, status, m, d)
	}

	amount, err := money.Parse(d.Amount)
	min, max := h.amountRange(ctx, m)
	switch {
	case d.Amount == "":
		reject(http.StatusUnprocessableEntity, "请输入付款金额")
		return
	case err != nil || amount <= 0:
		reject(http.StatusUnprocessableEntity, "金额格式不正确，最多两位小数")
		return
	case amount < min:
		reject(http.StatusUnprocessableEntity, "金额不能低于 "+min.String()+" 元")
		return
	case max > 0 && amount > max:
		reject(http.StatusUnprocessableEntity, "金额不能超过 "+max.String()+" 元")
		return
	}

	formID := r.PostForm.Get("form_id")
	if !formIDRe.MatchString(formID) {
		reject(http.StatusBadRequest, "页面已过期，请重新提交")
		return
	}
	if !h.allow(r, "paycode", httpx.ClientKey(r), payCodeLimitPerMin) {
		reject(http.StatusTooManyRequests, "操作过于频繁，请稍后再试")
		return
	}

	// 防重复提交：同一张表单只创建一笔订单
	key := payCodeFormKey(m.ID, formID)
	first, err := h.a.Cache.SetNX(ctx, key, "pending", payCodeFormTTL)
	if err != nil {
		h.internal(w, r, "防重复提交检查失败", err)
		return
	}
	if !first {
		prev, _, _ := h.a.Cache.Get(ctx, key)
		if tradeNoRe.MatchString(prev) && prev != "pending" {
			h.forward(w, r, "info", "订单已创建", "正在前往支付…", h.pagePath(trade.PageSubmit, prev))
			return
		}
		h.message(w, r, http.StatusConflict, "warn", "订单正在创建", "请勿重复提交，稍候片刻后刷新页面。")
		return
	}

	name := payCodeName
	if d.Remark != "" {
		name += "（" + d.Remark + "）"
	}
	o, err := h.trade.CreateOrder(ctx, trade.CreateOrderInput{
		MerchantID:  m.ID,
		BizType:     model.BizQRCode,
		PayType:     d.Selected,
		OutTradeNo:  "", // 收款码订单没有商户订单号：留空由交易核心取平台订单号
		Name:        name,
		Amount:      amount,
		SignVersion: model.SignV1,
		ClientIP:    httpx.ClientIP(r),
		Device:      string(DetectDevice(r.UserAgent())),
	})
	if err != nil {
		_ = h.a.Cache.Del(ctx, key) // 下单失败：允许修改后用新表单重试
		if be, ok := model.AsBizError(err); ok {
			status := be.HTTPStatus
			if status < 400 || status > 599 {
				status = http.StatusUnprocessableEntity
			}
			reject(status, be.Msg)
			return
		}
		h.internal(w, r, "创建收款码订单失败", err)
		return
	}
	if err := h.a.Cache.Set(ctx, key, o.TradeNo, payCodeFormTTL); err != nil {
		h.log.Warn("paypage: 记录收款码表单状态失败", "err", err)
	}
	h.forward(w, r, "info", "订单已创建", "正在前往支付…", h.pagePath(trade.PageSubmit, o.TradeNo))
}

// cleanRemark 清理买家填写的备注：去掉控制字符，压缩空白，限制长度。
func cleanRemark(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > payCodeRemarkMax {
		s = string([]rune(s)[:payCodeRemarkMax])
	}
	return s
}

// maskName 对商户的收款人姓名做脱敏：只保留最后一个字（较长的名称保留首尾），其余用 * 代替。
// 买家据此确认「付给了对的人」，又不会暴露完整的实名信息。
func maskName(name string) string {
	rs := []rune(strings.TrimSpace(name))
	switch n := len(rs); {
	case n == 0:
		return ""
	case n == 1:
		return "*"
	case n <= 3:
		return strings.Repeat("*", n-1) + string(rs[n-1:])
	case n <= 6:
		return string(rs[:1]) + strings.Repeat("*", n-2) + string(rs[n-1:])
	default:
		return string(rs[:2]) + "**" + string(rs[len(rs)-2:])
	}
}
