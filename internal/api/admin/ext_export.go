package admin

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/growth"
	"github.com/nodeloc/goepay/internal/store"
)

// 商户导出、退款导出（CSV）。

// PermMerchantExport 允许导出商户列表。商户资料含联系方式，单独授权，不随 merchant.view 自动获得。
const PermMerchantExport = "merchant.export"

func init() {
	model.RegisterPerms(model.PermDef{Key: PermMerchantExport, Group: "商户", Title: "导出商户列表（不含密钥、结算账号等敏感字段）"})
}

// 导出的审计动作与行数上限。
const (
	actMerchantExport = "merchant.export"
	actRefundExport   = "refund.export"

	maxMerchantExportRows = 50000
	maxRefundExportRows   = maxExportRows
)

// mountExports 注册导出路由（与其它导出共用「每管理员 10 次 / 分钟」的限速）。
func (h *handler) mountExports(r chi.Router) {
	perm := h.a.Auth.RequireAdmin
	exportLimit := h.limit("export", 10, time.Minute)
	r.With(perm(model.PermMerchantView, PermMerchantExport), exportLimit).Get("/merchants/export", h.merchantExport)
	r.With(perm(model.PermOrderView), exportLimit).Get("/refunds/export", h.refundExport)
}

// GET /merchants/export：参数同 GET /merchants。
// 不导出密钥、口令、二次验证、RSA 公钥、结算账号与收款人、QQ；邮箱与手机号遮挡。
func (h *handler) merchantExport(w http.ResponseWriter, r *http.Request) {
	f := merchantFilterOf(r)
	groups, err := h.groupNames(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actMerchantExport, "", map[string]any{
		"status": f.Status, "group_id": f.GroupID, "keyword": f.Keyword != "",
		"from": timeOrNil(f.Created.From), "to": timeOrNil(f.Created.To), "max_rows": maxMerchantExportRows,
	})
	c := newCSV(w, exportName("merchants", h.a.Now()), []string{
		"商户号", "用户组", "状态", "邮箱", "手机号", "网站", "可用余额", "结算方式", "收款", "结算", "API 退款", "代付",
		"手续费承担", "上级商户", "备注", "注册时间", "最近登录",
	})
	onOff := func(on bool) string {
		if on {
			return "开启"
		}
		return "关闭"
	}
	err = store.MerchantEach(r.Context(), h.a.Pool, f, maxMerchantExportRows, func(m *model.Merchant) error {
		email, phone := "", ""
		if m.Email != nil && *m.Email != "" {
			email = growth.MaskEmail(*m.Email)
		}
		if m.Phone != nil && *m.Phone != "" {
			phone = growth.MaskPhone(*m.Phone)
		}
		parent := ""
		if m.ParentID != 0 {
			parent = idStr(m.ParentID)
		}
		return c.row(idStr(m.ID), groups[m.GroupID], model.MerchantStatusName(m.Status), email, phone, m.SiteURL,
			m.Balance.String(), model.SettleTypeName(m.SettleType), onOff(m.PayStatus == model.StatusOn), onOff(m.SettleStatus == model.StatusOn),
			onOff(m.RefundEnabled), onOff(m.TransferEnabled), model.FeeModeName(m.FeeMode), parent, m.Remark,
			csvTime(m.CreatedAt), csvTimePtr(m.LastLoginAt))
	})
	c.flush()
	if err != nil && !errors.Is(err, context.Canceled) {
		h.a.Logger.ErrorContext(r.Context(), "admin: 导出商户中断", "err", err)
	}
}

// GET /refunds/export：参数同 GET /refunds（未给退款单号 / 订单号时默认最近 30 天）。
func (h *handler) refundExport(w http.ResponseWriter, r *http.Request) {
	f := store.RefundFilter{
		MerchantID: httpx.QueryInt64(r, "merchant_id", 0), RefundNo: httpx.QueryString(r, "refund_no"),
		OutRefundNo: httpx.QueryString(r, "out_refund_no"), TradeNo: httpx.QueryString(r, "trade_no"),
		Status: httpx.QueryInt16Ptr(r, "status"), Source: httpx.QueryInt16Ptr(r, "source"),
		Created: httpx.QueryTimeRange(r, "from", "to"), Sort: httpx.QueryString(r, "sort"),
	}
	if f.RefundNo == "" && f.TradeNo == "" {
		f.Created = h.defaultRange(f.Created, 30)
	}
	h.audit(r, actRefundExport, "", map[string]any{
		"merchant_id": f.MerchantID, "status": f.Status, "source": f.Source,
		"from": timeOrNil(f.Created.From), "to": timeOrNil(f.Created.To), "max_rows": maxRefundExportRows,
	})
	c := newCSV(w, exportName("refunds", h.a.Now()), []string{
		"退款单号", "商户退款单号", "平台订单号", "商户号", "退款金额", "扣商户余额", "状态", "来源", "上游退款单号", "操作人", "失败原因", "创建时间", "完成时间",
	})
	err := store.RefundEach(r.Context(), h.a.Pool, f, maxRefundExportRows, func(rd *model.Refund) error {
		return c.row(rd.RefundNo, rd.OutRefundNo, rd.TradeNo, idStr(rd.MerchantID), rd.Amount.String(), rd.DeductAmount.String(),
			model.RefundStatusName(rd.Status), model.RefundSourceName(rd.Source), rd.APIRefundNo, rd.Operator, rd.ErrMsg,
			csvTime(rd.CreatedAt), csvTimePtr(rd.FinishedAt))
	})
	c.flush()
	if err != nil && !errors.Is(err, context.Canceled) {
		h.a.Logger.ErrorContext(r.Context(), "admin: 导出退款中断", "err", err)
	}
}
