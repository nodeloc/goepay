package merchant

import (
	"encoding/csv"
	"errors"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/account"
	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/store"
)

// orderFilter 解析订单列表 / 合计 / 导出共用的过滤条件。merchant_id 只取自会话。
//
// 查询参数：created_from、created_to、trade_no、out_trade_no、api_trade_no、pay_type_id、status、biz_type、
// closed（1 仅已关闭 / 0 仅未关闭）、name（商品名关键字）、buyer、amount_min、amount_max、sort。
func (h *handler) orderFilter(r *http.Request) (store.OrderFilterEx, error) {
	var f store.OrderFilterEx
	var err error
	f.MerchantID = auth.MerchantID(r.Context())
	if f.MerchantID == 0 {
		return f, model.ErrUnauthorized
	}
	if f.TradeNo, err = queryNo(r, "trade_no"); err != nil {
		return f, err
	}
	if f.OutTradeNo, err = queryNo(r, "out_trade_no"); err != nil {
		return f, err
	}
	if f.APITradeNo, err = queryNo(r, "api_trade_no"); err != nil {
		return f, err
	}
	if f.PayTypeID, err = queryInt(r, "pay_type_id"); err != nil {
		return f, err
	}
	if f.Status, err = queryInt16(r, "status"); err != nil {
		return f, err
	}
	if f.BizType, err = queryInt16(r, "biz_type"); err != nil {
		return f, err
	}
	if s := httpx.QueryString(r, "closed"); s != "" {
		v := httpx.QueryBool(r, "closed", false)
		f.Closed = &v
	}
	f.Name = httpx.QueryString(r, "name")
	f.Buyer = httpx.QueryString(r, "buyer")
	if len(f.Name) > 100 || len(f.Buyer) > 100 {
		return f, model.BadRequest("搜索关键字过长")
	}
	if f.AmountMin, err = queryAmount(r, "amount_min"); err != nil {
		return f, err
	}
	if f.AmountMax, err = queryAmount(r, "amount_max"); err != nil {
		return f, err
	}
	if f.AmountMin != nil && f.AmountMax != nil && *f.AmountMin > *f.AmountMax {
		return f, model.BadRequest("金额区间不正确")
	}
	tr, err := queryTimeRange(r, "created_from", "created_to")
	if err != nil {
		return f, err
	}
	exact := f.TradeNo != "" || f.OutTradeNo != ""
	if f.Created, err = boundedRange(tr, h.a.Now(), exact); err != nil {
		return f, err
	}
	f.Sort = httpx.QueryString(r, "sort")
	return f, nil
}

// orderList GET /orders：订单列表 + 合计（summary）。
func (h *handler) orderList(w http.ResponseWriter, r *http.Request) {
	f, err := h.orderFilter(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	p := httpx.ParsePage(r)
	items, total, err := store.OrderListEx(r.Context(), h.a.Pool, f, p)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	sums, err := store.OrderSumEx(r.Context(), h.a.Pool, f)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	types, _, err := h.payTypes(r.Context())
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	pagedWith(w, toOrders(items, types), total, p, map[string]any{"summary": sums})
}

// orderDetail GET /orders/{trade_no}：订单详情 + 回调状态 + 退款记录。非本人订单返回 404。
func (h *handler) orderDetail(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	m := current(r)
	o, err := h.a.Account.OrderOf(ctx, m.ID, chi.URLParam(r, "trade_no"))
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	types, _, err := h.payTypes(ctx)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	refunds, err := store.RefundsByTradeNo(ctx, h.a.Pool, o.TradeNo)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	// 订单属于当前商户，它的退款单必然也是；这里再过滤一次作纵深防御
	own := refunds[:0]
	for _, rf := range refunds {
		if rf.MerchantID == m.ID {
			own = append(own, rf)
		}
	}
	var notify *notifyDTO
	nt, err := store.NotifyTaskGetByTradeNo(ctx, h.a.Pool, o.TradeNo)
	switch {
	case err == nil && nt.MerchantID == m.ID:
		d := toNotify(nt)
		notify = &d
	case err != nil && !errors.Is(err, store.ErrNotFound):
		httpx.Fail(w, r, err)
		return
	}
	refundOpen, refundReason := h.a.Account.RefundOpen(ctx, m)
	refundable := money.Amount(0)
	if o.Status == model.OrderPaid || o.Status == model.OrderRefunded {
		refundable = o.Refundable()
	}
	canRefund := refundOpen && refundable > 0
	if !canRefund && refundReason == "" {
		refundReason = "订单当前状态不能退款"
	}
	if canRefund {
		refundReason = ""
	}
	httpx.OK(w, map[string]any{
		"order":                  toOrder(o, types),
		"fee_amount":             feeOf(o),
		"notify":                 notify,
		"refunds":                toRefunds(own),
		"refundable":             refundable,
		"can_refund":             canRefund,
		"refund_disabled_reason": refundReason,
		"can_renotify":           o.PaidAt != nil && o.Status != model.OrderUnpaid && o.NotifyURL != "",
	})
}

// feeOf 返回订单的手续费（买家实付 − 商户应得）。
func feeOf(o *model.Order) money.Amount {
	if o.PayAmount > o.MerchantAmount {
		return o.PayAmount - o.MerchantAmount
	}
	return 0
}

type refundReq struct {
	Amount      *money.Amount `json:"amount"` // 不传或 0 = 全额退剩余可退金额
	Reason      string        `json:"reason"`
	OutRefundNo string        `json:"out_refund_no"`
	Password    string        `json:"password"`
}

// orderRefund POST /orders/{trade_no}/refund：发起退款（二次验证登录密码）。
func (h *handler) orderRefund(w http.ResponseWriter, r *http.Request) {
	var in refundReq
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var amount money.Amount
	if in.Amount != nil {
		amount = *in.Amount
	}
	rf, err := h.a.Account.RefundOrder(r.Context(), auth.MerchantID(r.Context()), account.RefundOrderInput{
		TradeNo: chi.URLParam(r, "trade_no"), Amount: amount, Reason: in.Reason, OutRefundNo: in.OutRefundNo,
		Password: in.Password, IP: httpx.ClientIP(r),
	})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, toRefund(rf))
}

// orderRenotify POST /orders/{trade_no}/renotify：重发异步通知。
func (h *handler) orderRenotify(w http.ResponseWriter, r *http.Request) {
	if err := h.a.Account.RenotifyOrder(r.Context(), auth.MerchantID(r.Context()), chi.URLParam(r, "trade_no"), httpx.ClientIP(r)); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, nil)
}

// ---------------------------------------------------------------- CSV 导出

// exportMaxRows 是单次导出的最大行数。
const exportMaxRows = 50000

// csvCell 防 CSV 注入：以 = + - @ 或制表符 / 回车开头的单元格前面加单引号，避免被表格软件当作公式执行。
func csvCell(s string) string {
	if s == "" {
		return s
	}
	switch s[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + s
	}
	return s
}

// orderExport GET /orders/export：按与列表相同的过滤条件流式导出 CSV（UTF-8 带 BOM，最多 5 万行）。
func (h *handler) orderExport(w http.ResponseWriter, r *http.Request) {
	f, err := h.orderFilter(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	types, _, err := h.payTypes(r.Context())
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	hd := w.Header()
	hd.Set("Content-Type", "text/csv; charset=utf-8")
	hd.Set("Content-Disposition", `attachment; filename="orders-`+h.a.Now().In(model.Location).Format("20060102-150405")+`.csv"`)
	hd.Set("Cache-Control", "no-store")
	hd.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte{0xEF, 0xBB, 0xBF})
	cw := csv.NewWriter(w)
	_ = cw.Write([]string{"平台订单号", "商户订单号", "上游交易号", "支付方式", "商品名称", "订单金额", "实付金额", "商户应得",
		"已退款", "状态", "买家账号", "创建时间", "支付时间", "业务参数"})
	rc := http.NewResponseController(w)
	const layout = "2006-01-02 15:04:05"
	n := 0
	err = store.OrderEachEx(r.Context(), h.a.Pool, f, exportMaxRows, func(o *model.Order) error {
		status := model.OrderStatusName(o.Status)
		if o.IsClosed() {
			status = "已关闭"
		}
		paid := ""
		if o.PaidAt != nil {
			paid = o.PaidAt.In(model.Location).Format(layout)
		}
		if err := cw.Write([]string{
			o.TradeNo, csvCell(o.OutTradeNo), csvCell(o.APITradeNo), csvCell(types[o.PayTypeID].ShowName), csvCell(o.Name),
			o.Amount.String(), o.PayAmount.String(), o.MerchantAmount.String(), o.Refunded.String(), status,
			csvCell(o.Buyer), o.CreatedAt.In(model.Location).Format(layout), paid, csvCell(o.Param),
		}); err != nil {
			return err
		}
		n++
		if n%500 == 0 {
			cw.Flush()
			if err := cw.Error(); err != nil {
				return err
			}
			_ = rc.Flush()
		}
		return nil
	})
	cw.Flush()
	if err != nil {
		// 响应头已发出，无法再改状态码：只记日志，客户端会得到一个被截断的文件
		h.a.Logger.WarnContext(r.Context(), "merchant: 订单导出中断", "merchant_id", f.MerchantID, "rows", n, "err", err)
		return
	}
	h.a.Auth.Audit(r, "merchant.order.export", strconv.Itoa(n), map[string]any{"rows": n})
}

// ---------------------------------------------------------------- 退款 / 资金明细 / 通知记录

// refundList GET /refunds：退款记录。参数：created_from、created_to、refund_no、out_refund_no、trade_no、status、sort。
func (h *handler) refundList(w http.ResponseWriter, r *http.Request) {
	f := store.RefundFilter{MerchantID: auth.MerchantID(r.Context())}
	var err error
	if f.RefundNo, err = queryNo(r, "refund_no"); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if f.OutRefundNo, err = queryNo(r, "out_refund_no"); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if f.TradeNo, err = queryNo(r, "trade_no"); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if f.Status, err = queryInt16(r, "status"); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if f.Status != nil {
		switch *f.Status {
		case model.RefundProcessing: // 对商户而言「处理中」包含平台内部的异常待人工
			f.Status, f.Statuses = nil, []int16{model.RefundProcessing, model.RefundAbnormal}
		case model.RefundAbnormal:
			f.Statuses = []int16{-1} // 该状态不对商户公开
		}
	}
	tr, err := queryTimeRange(r, "created_from", "created_to")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if f.Created, err = boundedRange(tr, h.a.Now(), f.RefundNo != "" || f.OutRefundNo != "" || f.TradeNo != ""); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	f.Sort = httpx.QueryString(r, "sort")
	p := httpx.ParsePage(r)
	items, total, err := store.RefundList(r.Context(), h.a.Pool, f, p)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	httpx.Paged(w, toRefunds(items), total, p)
}

// refundDetail GET /refunds/{refund_no}：退款详情（含所属订单摘要）。非本人退款单返回 404。
func (h *handler) refundDetail(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	mid := auth.MerchantID(ctx)
	rf, err := h.a.Account.RefundOf(ctx, mid, chi.URLParam(r, "refund_no"))
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	out := map[string]any{"refund": toRefund(rf), "order": nil}
	if o, err := h.a.Account.OrderOf(ctx, mid, rf.TradeNo); err == nil {
		if types, _, terr := h.payTypes(ctx); terr == nil {
			out["order"] = toOrder(o, types)
		}
	}
	httpx.OK(w, out)
}

var balanceBizTypes = []string{
	model.BalOrderIncome, model.BalOrderFee, model.BalRefund, model.BalRefundFeeReturn, model.BalSettle,
	model.BalSettleReturn, model.BalTransfer, model.BalTransferReturn, model.BalRecharge, model.BalAdjust,
}

// balanceRecordList GET /balance-records：资金明细 + 区间收支合计。
// 参数：created_from、created_to、biz_type、direction（1 收入 2 支出）、trade_no。
func (h *handler) balanceRecordList(w http.ResponseWriter, r *http.Request) {
	f := store.BalanceRecordFilter{MerchantID: auth.MerchantID(r.Context())}
	var err error
	if f.TradeNo, err = queryNo(r, "trade_no"); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	f.BizType = httpx.QueryString(r, "biz_type")
	if len(f.BizType) > 32 {
		httpx.Fail(w, r, model.BadRequest("参数 biz_type 不正确"))
		return
	}
	dir, err := queryInt16(r, "direction")
	if err != nil || (dir != nil && *dir != model.DirIncome && *dir != model.DirExpense) {
		httpx.Fail(w, r, model.BadRequest("参数 direction 不正确"))
		return
	}
	if dir != nil {
		f.Direction = *dir
	}
	tr, err := queryTimeRange(r, "created_from", "created_to")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if f.Created, err = boundedRange(tr, h.a.Now(), false); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	p := httpx.ParsePage(r)
	items, total, err := store.BalanceRecordList(r.Context(), h.a.Pool, f, p)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	sums, err := store.BalanceRecordSum(r.Context(), h.a.Pool, f.MerchantID, f.Created)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	pagedWith(w, toBalanceRecords(items), total, p, map[string]any{"summary": sums})
}

// notifyTaskList GET /notify-tasks：通知（回调）记录。参数：created_from、created_to、trade_no、status。
func (h *handler) notifyTaskList(w http.ResponseWriter, r *http.Request) {
	f := store.NotifyTaskFilter{MerchantID: auth.MerchantID(r.Context())}
	var err error
	if f.TradeNo, err = queryNo(r, "trade_no"); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if f.Status, err = queryInt16(r, "status"); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	tr, err := queryTimeRange(r, "created_from", "created_to")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if f.Created, err = boundedRange(tr, h.a.Now(), f.TradeNo != ""); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	p := httpx.ParsePage(r)
	items, total, err := store.NotifyTaskList(r.Context(), h.a.Pool, f, p)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	out := make([]notifyDTO, len(items))
	for i := range items {
		out[i] = toNotify(&items[i])
	}
	httpx.Paged(w, out, total, p)
}
