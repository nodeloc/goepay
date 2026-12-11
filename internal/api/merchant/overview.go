package merchant

import (
	"net/http"

	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/payout"
	"github.com/nodeloc/goepay/internal/store"
)

// overview GET /overview[?days=7|30]：概览。统计部分按商户缓存 30 秒，余额与账户提醒实时读取。
func (h *handler) overview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	m := current(r)
	ov, err := h.a.Account.Overview(ctx, m.ID, httpx.QueryInt(r, "days", 7))
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	types, _, err := h.payTypes(ctx)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{
		"balance":       m.Balance,
		"status":        m.Status,
		"today":         ov.Today,
		"yesterday":     ov.Yesterday,
		"last_7_days":   ov.Last7Days,
		"trend":         ov.Trend,
		"pay_types":     ov.PayTypes,
		"recent_orders": toOrders(ov.RecentOrders, types),
		"announcements": toAnnouncements(ov.Announcements),
		"todo": map[string]any{
			"complaints_pending":    ov.Todo.ComplaintsPending,
			"settle_pending_count":  ov.Todo.SettlePending,
			"settle_pending_amount": ov.Todo.SettlePendingAmt,
			"domains_pending":       ov.Todo.DomainsPending,
			"notify_abandoned":      ov.Todo.NotifyAbandoned,
			// 账户完善度提醒（实时）
			"need_password":       m.PasswordHash == "",
			"need_settle_account": m.SettleAccount == "",
			"need_email":          m.Email == nil || *m.Email == "",
			"totp_disabled":       !m.TOTPEnabled,
			"pending_review":      m.Status == model.MerchantPending,
		},
		"generated_at": ov.GeneratedAt,
	})
}

// announcements GET /announcements：已启用的公告。
func (h *handler) announcements(w http.ResponseWriter, r *http.Request) {
	list, err := store.AnnouncementListActive(r.Context(), h.a.Pool)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{"items": toAnnouncements(list)})
}

func opts(pairs ...any) []option {
	out := make([]option, 0, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		out = append(out, option{Value: pairs[i], Label: pairs[i+1].(string)})
	}
	return out
}

// dict GET /dict：前端下拉与状态标签用的枚举字典 + 支付方式表。
func (h *handler) dict(w http.ResponseWriter, r *http.Request) {
	_, list, err := h.payTypes(r.Context())
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	payTypes := make([]map[string]any, 0, len(list))
	for _, t := range list {
		payTypes = append(payTypes, map[string]any{
			"id": t.ID, "name": t.Name, "show_name": t.ShowName, "device": t.Device, "status": t.Status,
		})
	}
	bal := make([]option, 0, len(balanceBizTypes))
	for _, b := range balanceBizTypes {
		bal = append(bal, option{Value: b, Label: model.BalanceBizName(b)})
	}
	n := func(f func(int16) string, vals ...int16) []option {
		out := make([]option, 0, len(vals))
		for _, v := range vals {
			out = append(out, option{Value: v, Label: f(v)})
		}
		return out
	}
	w.Header().Set("Cache-Control", "private, max-age=60")
	httpx.OK(w, map[string]any{
		"order_status":      n(model.OrderStatusName, model.OrderUnpaid, model.OrderPaid, model.OrderRefunded, model.OrderFrozen),
		"biz_type":          n(model.BizTypeName, model.BizAPI, model.BizRecharge, model.BizQRCode, model.BizTest),
		"refund_status":     n(model.RefundStatusName, model.RefundProcessing, model.RefundSuccess, model.RefundFailed),
		"refund_source":     n(model.RefundSourceName, model.RefundSourceAPI, model.RefundSourceMerchant, model.RefundSourceAdmin, model.RefundSourceSystem),
		"notify_status":     n(model.NotifyStatusName, model.NotifyPending, model.NotifySuccess, model.NotifyAbandoned),
		"merchant_status":   n(model.MerchantStatusName, model.MerchantBanned, model.MerchantNormal, model.MerchantPending),
		"settle_type":       n(model.SettleTypeName, model.SettleAlipay, model.SettleWxpay, model.SettleQQ, model.SettleBank),
		"settle_status":     n(model.SettleStatusName, model.SettlePending, model.SettleDone, model.SettleProcessing, model.SettleRejected),
		"transfer_status":   n(model.TransferStatusName, model.TransferProcessing, model.TransferSuccess, model.TransferFailed),
		"transfer_source":   n(model.TransferSourceName, model.TransferSourceAPI, model.TransferSourceMerchant, model.TransferSourceAdmin, model.TransferSourceSettle),
		"complaint_status":  n(model.ComplaintStatusName, model.ComplaintPending, model.ComplaintProcessing, model.ComplaintDone),
		"domain_status":     n(model.DomainStatusName, model.DomainPending, model.DomainApproved, model.DomainRejected),
		"fee_mode":          n(model.FeeModeName, model.FeeModeMerchant, model.FeeModeBuyer),
		"direction":         n(model.DirectionName, model.DirIncome, model.DirExpense),
		"key_type":          opts(int16(model.KeyTypeAny), "MD5 与 RSA 均可", int16(model.KeyTypeRSAOnly), "仅 RSA"),
		"balance_biz_type":  bal,
		"transfer_pay_type": opts(payout.TransferAlipay, "支付宝", payout.TransferWxpay, "微信", payout.TransferQQ, "QQ 钱包", payout.TransferBank, "银行卡"),
		"pay_device":        opts(int16(model.PayDeviceAll), "全部设备", int16(model.PayDevicePC), "电脑端", int16(model.PayDeviceMobile), "移动端"),
		"pay_types":         payTypes,
	})
}
