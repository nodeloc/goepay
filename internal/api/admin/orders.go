package admin

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/stats"
	"github.com/nodeloc/goepay/internal/service/trade"
	"github.com/nodeloc/goepay/internal/store"
)

// 订单相关的审计动作名。
const (
	actOrderRefund   = "order.refund"
	actOrderSync     = "order.sync"
	actOrderRenotify = "order.renotify"
	actOrderFreeze   = "order.freeze"
	actOrderUnfreeze = "order.unfreeze"
	actOrderClose    = "order.close"
	actOrderChannel  = "order.channel"
	actRefundSync    = "refund.sync"
	actRefundResolve = "refund.resolve"
	actNotifyBatch   = "notify.resend_failed"
)

// orderItem 是订单列表 / 详情里的一行：订单全部字段 + 关联名称。
type orderItem struct {
	model.Order
	Closed          bool         `json:"closed"`
	StatusText      string       `json:"status_text"`
	Refundable      money.Amount `json:"refundable"`
	MerchantName    string       `json:"merchant_name"`
	PayTypeName     string       `json:"pay_type_name"`
	PayTypeShowName string       `json:"pay_type_show_name"`
	ChannelName     string       `json:"channel_name"`
	Plugin          string       `json:"plugin"`
}

func toOrderItem(o *model.Order, rf *refs) orderItem {
	it := orderItem{Order: *o, Closed: o.IsClosed(), StatusText: model.OrderStatusName(o.Status)}
	if it.Closed {
		it.StatusText = "已关闭"
	}
	if o.Status != model.OrderUnpaid {
		if left := o.Refundable(); left > 0 {
			it.Refundable = left
		}
	}
	if rf != nil {
		it.MerchantName = rf.merchantName(o.MerchantID)
		it.PayTypeName, it.PayTypeShowName = rf.payType(o.PayTypeID)
		it.ChannelName, it.Plugin = rf.channelName(o.ChannelID), rf.plugin(o.ChannelID)
	}
	return it
}

// orderFilter 解析订单列表 / 导出的过滤参数。
//
// 单号类条件（trade_no / api_trade_no，或 q 命中了这两者）走唯一 / 普通索引，不强加时间范围；
// 其余查询在没有给出 from / to / paid_from / paid_to 时默认只看最近 7 天（按创建时间）。
// 只给了支付时间时自动补上创建时间条件（见 paidCreatedRange），让查询走创建时间索引而不是扫全表。
func (h *handler) orderFilter(r *http.Request) (store.OrderFilterEx, error) {
	var f store.OrderFilterEx
	f.TradeNo = httpx.QueryString(r, "trade_no")
	f.OutTradeNo = httpx.QueryString(r, "out_trade_no")
	f.APITradeNo = httpx.QueryString(r, "api_trade_no")
	f.MerchantID = httpx.QueryInt64(r, "merchant_id", 0)
	f.ChannelID = httpx.QueryInt64(r, "channel_id", 0)
	f.PayTypeID = httpx.QueryInt(r, "pay_type_id", 0)
	f.Status = httpx.QueryInt16Ptr(r, "status")
	f.BizType = httpx.QueryInt16Ptr(r, "biz_type")
	if r.URL.Query().Has("closed") {
		v := httpx.QueryBool(r, "closed", false)
		f.Closed = &v
	}
	f.Buyer = httpx.QueryString(r, "buyer")
	f.Name = httpx.QueryString(r, "name")
	f.Sort = httpx.QueryString(r, "sort")
	f.Created = httpx.QueryTimeRange(r, "from", "to")
	f.Paid = httpx.QueryTimeRange(r, "paid_from", "paid_to")
	var err error
	if f.AmountMin, err = queryAmount(r, "amount_min"); err != nil {
		return f, err
	}
	if f.AmountMax, err = queryAmount(r, "amount_max"); err != nil {
		return f, err
	}
	// q：不确定是哪种单号时的统一搜索框，依次按平台订单号、上游交易号、商户订单号匹配
	if q := httpx.QueryString(r, "q"); q != "" && f.TradeNo == "" && f.APITradeNo == "" && f.OutTradeNo == "" {
		if len(q) > 64 {
			return f, model.BadRequest("单号过长")
		}
		if _, err := store.OrderGet(r.Context(), h.a.Pool, q); err == nil {
			f.TradeNo = q
		} else if _, err := store.OrderGetByAPITradeNo(r.Context(), h.a.Pool, q); err == nil {
			f.APITradeNo = q
		} else {
			f.OutTradeNo = q
		}
	}
	switch {
	case f.TradeNo != "" || f.APITradeNo != "":
	case f.Paid.From.IsZero() && f.Paid.To.IsZero():
		f.Created = h.defaultRange(f.Created, 7)
	case f.Created.From.IsZero() && f.Created.To.IsZero():
		f.Paid, f.Created = paidCreatedRange(f.Paid)
	}
	return f, nil
}

// paidCreatedSlack 是订单从创建到支付的最长跨度（订单有效期上限 1 天）。
const paidCreatedSlack = 24 * time.Hour

// paidCreatedRange 由支付时间范围推出创建时间范围：订单创建不早于「支付起点 − 1 天」、不晚于支付终点。
// 只给了 paid_to 时支付起点取 paid_to 前 7 天（与默认时间范围一致）。
func paidCreatedRange(paid store.TimeRange) (store.TimeRange, store.TimeRange) {
	if paid.From.IsZero() {
		paid.From = paid.To.AddDate(0, 0, -7)
	}
	return paid, store.TimeRange{From: paid.From.Add(-paidCreatedSlack), To: paid.To}
}

// GET /orders
func (h *handler) orderList(w http.ResponseWriter, r *http.Request) {
	f, err := h.orderFilter(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	p := httpx.ParsePage(r)
	// 总数最多数到 orderCountCap：超过时 total = orderCountCap 并标记 total_capped，合计只在明确要求（summary=1）时才算，
	// 避免大时间范围下每翻一页都对全部命中行做 count(*) 与求和
	n, err := store.OrderCountCapped(r.Context(), h.a.Pool, f, int(orderCountCap))
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	total, capped := n, n > orderCountCap
	if capped {
		total = orderCountCap
	}
	var sums *store.OrderSums
	if !capped || httpx.QueryBool(r, "summary", false) {
		if sums, err = store.OrderSumEx(r.Context(), h.a.Pool, f); err != nil {
			httpx.Fail(w, r, err)
			return
		}
	}
	var orders []model.Order
	if total > 0 {
		if orders, err = store.OrderPageEx(r.Context(), h.a.Pool, f, p); err != nil {
			httpx.Fail(w, r, err)
			return
		}
	}
	ids := make([]int64, 0, len(orders))
	for i := range orders {
		ids = append(ids, orders[i].MerchantID)
	}
	rf, err := h.loadRefs(r.Context(), ids)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	items := make([]orderItem, 0, len(orders))
	for i := range orders {
		items = append(items, toOrderItem(&orders[i], rf))
	}
	pagedWith(w, items, total, p, map[string]any{
		"summary":      sums,
		"total_capped": capped,
		"range":        map[string]any{"from": timeOrNil(f.Created.From), "to": timeOrNil(f.Created.To)},
		"paid_range":   map[string]any{"from": timeOrNil(f.Paid.From), "to": timeOrNil(f.Paid.To)},
	})
}

// orderCountCap 是订单列表计数的上限（测试可调小）。
var orderCountCap int64 = 10000

func timeOrNil(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t
}

// GET /orders/export
func (h *handler) orderExport(w http.ResponseWriter, r *http.Request) {
	f, err := h.orderFilter(r)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	rf, err := h.loadRefs(r.Context(), nil)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, "order.export", "", map[string]any{"merchant_id": f.MerchantID, "from": timeOrNil(f.Created.From), "to": timeOrNil(f.Created.To)})
	c := newCSV(w, exportName("orders", h.a.Now()), []string{
		"平台订单号", "商户订单号", "上游交易号", "商户号", "商品名称", "订单金额", "实付金额", "商户实收", "平台利润", "已退款",
		"支付方式", "通道", "状态", "业务类型", "买家", "客户端IP", "创建时间", "支付时间",
	})
	err = store.OrderEachEx(r.Context(), h.a.Pool, f, maxExportRows, func(o *model.Order) error {
		_, show := rf.payType(o.PayTypeID)
		status := model.OrderStatusName(o.Status)
		if o.IsClosed() {
			status = "已关闭"
		}
		return c.row(o.TradeNo, o.OutTradeNo, o.APITradeNo, idStr(o.MerchantID), o.Name,
			o.Amount.String(), o.PayAmount.String(), o.MerchantAmount.String(), o.Profit.String(), o.Refunded.String(),
			show, rf.channelName(o.ChannelID), status, model.BizTypeName(o.BizType), o.Buyer, o.ClientIP,
			csvTime(o.CreatedAt), csvTimePtr(o.PaidAt))
	})
	c.flush()
	if err != nil && !errors.Is(err, context.Canceled) {
		// 响应头已经发出，无法再改状态码：只能记日志并截断输出
		h.a.Logger.ErrorContext(r.Context(), "admin: 导出订单中断", "err", err)
	}
}

// timelineEvent 是订单时间线上的一个节点。
type timelineEvent struct {
	At     time.Time `json:"at"`
	Kind   string    `json:"kind"` // created / paid / closed / refund / notify / operate
	Title  string    `json:"title"`
	Detail string    `json:"detail"`
}

// channelChanger 是交易核心「更换未支付订单的通道」的可选能力（重新选路与计费属于交易核心的规则）。
type channelChanger interface {
	ChangeChannel(ctx context.Context, tradeNo string, channelID int64) (*model.Order, error)
}

// GET /orders/{trade_no}
func (h *handler) orderDetail(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	no, err := pathNo(r, "trade_no")
	if err == nil {
		var o *model.Order
		if o, err = store.OrderGet(ctx, h.a.Pool, no); err == nil {
			h.writeOrderDetail(w, r, o)
			return
		}
	}
	httpx.Fail(w, r, notFound(err, "订单不存在"))
}

func (h *handler) writeOrderDetail(w http.ResponseWriter, r *http.Request, o *model.Order) {
	ctx := r.Context()
	rf, err := h.loadRefs(ctx, []int64{o.MerchantID})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	refunds, err := store.RefundsByTradeNo(ctx, h.a.Pool, o.TradeNo)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	records, err := store.BalanceRecordsByTradeNo(ctx, h.a.Pool, o.TradeNo)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var notify *model.NotifyTask
	if t, err := store.NotifyTaskGetByTradeNo(ctx, h.a.Pool, o.TradeNo); err == nil {
		notify = t
	} else if !errors.Is(err, store.ErrNotFound) {
		httpx.Fail(w, r, err)
		return
	}
	logs, _, err := store.AuditList(ctx, h.a.Pool, store.AuditFilter{Target: o.TradeNo, Created: store.TimeRange{From: o.CreatedAt.Add(-time.Minute)}}, store.Page{Page: 1, Size: 100})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}

	// 时间线
	tl := []timelineEvent{{At: o.CreatedAt, Kind: "created", Title: "创建订单", Detail: "金额 " + o.Amount.String() + " 元"}}
	if o.PaidAt != nil {
		tl = append(tl, timelineEvent{At: *o.PaidAt, Kind: "paid", Title: "支付成功", Detail: "实付 " + o.PayAmount.String() + " 元"})
	}
	if o.ClosedAt != nil {
		tl = append(tl, timelineEvent{At: *o.ClosedAt, Kind: "closed", Title: "订单关闭"})
	}
	for _, rd := range refunds {
		tl = append(tl, timelineEvent{At: rd.CreatedAt, Kind: "refund", Title: "发起退款", Detail: rd.Amount.String() + " 元（" + model.RefundSourceName(rd.Source) + "）"})
		if rd.FinishedAt != nil {
			detail := rd.Amount.String() + " 元"
			if rd.Status == model.RefundFailed && rd.ErrMsg != "" {
				detail += "：" + rd.ErrMsg
			}
			tl = append(tl, timelineEvent{At: *rd.FinishedAt, Kind: "refund", Title: model.RefundStatusName(rd.Status), Detail: detail})
		} else if rd.Status == model.RefundAbnormal {
			// 异常待人工没有结束时间：挂在发起时间上提示
			tl = append(tl, timelineEvent{At: rd.CreatedAt, Kind: "refund", Title: model.RefundStatusName(rd.Status), Detail: rd.Amount.String() + " 元：" + rd.ErrMsg})
		}
	}
	if notify != nil && notify.LastAt != nil {
		detail := "第 " + strconv.Itoa(notify.Attempts) + " 次，HTTP " + strconv.Itoa(notify.LastCode)
		if notify.LastError != "" {
			detail += "，" + notify.LastError
		}
		tl = append(tl, timelineEvent{At: *notify.LastAt, Kind: "notify", Title: "商户回调：" + model.NotifyStatusName(notify.Status), Detail: detail})
	}
	for _, l := range logs {
		if strings.HasPrefix(l.Action, "order.") || strings.HasPrefix(l.Action, "merchant.order.") {
			tl = append(tl, timelineEvent{At: l.CreatedAt, Kind: "operate", Title: orderActionTitle(l.Action), Detail: model.ActorTypeName(l.ActorType) + " #" + idStr(l.ActorID)})
		}
	}
	sort.SliceStable(tl, func(i, j int) bool { return tl[i].At.Before(tl[j].At) })

	it := toOrderItem(o, rf)
	var merchant any
	if m, ok := rf.merchants[o.MerchantID]; ok {
		merchant = map[string]any{
			"id": m.ID, "name": stats.MerchantLabel(&m), "email": m.Email, "phone": m.Phone, "group_id": m.GroupID,
			"status": m.Status, "balance": m.Balance,
		}
	}
	var ch any
	if c, ok := rf.channels[o.ChannelID]; ok {
		ch = map[string]any{"id": c.ID, "name": c.Name, "plugin": c.Plugin, "mode": c.Mode, "status": c.Status, "rate_bp": c.RateBP, "cost_bp": c.CostBP}
	}
	unpaidOpen := o.Status == model.OrderUnpaid && o.ClosedAt == nil
	_, canChange := any(h.a.Trade).(channelChanger)
	actions := map[string]bool{
		"refund":         it.Refundable > 0,
		"sync":           o.Status == model.OrderUnpaid && o.ChannelID != 0 && h.a.Trade.SupportsQuery(ctx, o.ChannelID),
		"renotify":       o.Status != model.OrderUnpaid && o.NotifyURL != "",
		"freeze":         o.Status == model.OrderPaid && o.ChannelMode == model.ChannelModePlatform,
		"unfreeze":       o.Status == model.OrderFrozen,
		"close":          unpaidOpen,
		"change_channel": unpaidOpen && canChange,
	}
	payURL := ""
	if unpaidOpen {
		payURL = h.a.Trade.PageURL(ctx, trade.PageSubmit, o.TradeNo)
	}
	if refunds == nil {
		refunds = []model.Refund{}
	}
	if records == nil {
		records = []model.BalanceRecord{}
	}
	httpx.OK(w, map[string]any{
		"order": it, "merchant": merchant, "channel": ch, "notify": notify, "refunds": refunds,
		"balance_records": records, "timeline": tl, "actions": actions, "pay_url": payURL,
	})
}

func orderActionTitle(action string) string {
	switch strings.TrimPrefix(action, "merchant.") {
	case actOrderRefund:
		return "发起退款"
	case actOrderSync:
		return "手动补单"
	case actOrderSettleForeign:
		return "核对外币实收后入账"
	case actOrderRenotify:
		return "重发回调"
	case actOrderFreeze:
		return "冻结订单"
	case actOrderUnfreeze:
		return "解冻订单"
	case actOrderClose:
		return "关闭订单"
	case actOrderChannel:
		return "更换通道"
	}
	return action
}

// orderOp 执行一个只需要订单号的订单操作，成功后写审计并返回最新的订单详情。
func (h *handler) orderOp(action string, fn func(ctx context.Context, tradeNo string) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		no, err := pathNo(r, "trade_no")
		if err != nil {
			httpx.Fail(w, r, notFound(err, "订单不存在"))
			return
		}
		if err := fn(r.Context(), no); err != nil {
			httpx.Fail(w, r, notFound(err, "订单不存在"))
			return
		}
		h.audit(r, action, no, nil)
		o, err := store.OrderGet(r.Context(), h.a.Pool, no)
		if err != nil {
			httpx.Fail(w, r, notFound(err, "订单不存在"))
			return
		}
		h.writeOrderDetail(w, r, o)
	}
}

// POST /orders/{trade_no}/refund {amount?, reason?, no_deduct?, out_refund_no?}
func (h *handler) orderRefund(w http.ResponseWriter, r *http.Request) {
	no, err := pathNo(r, "trade_no")
	if err != nil {
		httpx.Fail(w, r, notFound(err, "订单不存在"))
		return
	}
	var in struct {
		Amount      money.Amount `json:"amount"` // 0 或不传 = 剩余可退金额全额
		Reason      string       `json:"reason"`
		NoDeduct    bool         `json:"no_deduct"`
		OutRefundNo string       `json:"out_refund_no"`
	}
	if err := bindOptional(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var v httpx.Validator
	v.Check(in.Amount >= 0, "退款金额不能为负数").MaxLen("退款原因", in.Reason, 200).MaxLen("退款单号", in.OutRefundNo, 64)
	if err := v.Err(); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if in.NoDeduct {
		// 交易核心的退款入参尚无「不扣商户余额」选项；在 API 层事后补记余额会破坏退款失败补偿的幂等，因此明确拒绝
		httpx.Fail(w, r, model.Rejected("当前版本暂不支持「不扣商户余额」的退款，请先退款后用余额调整补回"))
		return
	}
	rf, err := h.a.Trade.Refund(r.Context(), trade.RefundInput{
		TradeNo: no, OutRefundNo: strings.TrimSpace(in.OutRefundNo), Amount: in.Amount,
		Source: model.RefundSourceAdmin, Operator: me(r).Name, Reason: strings.TrimSpace(in.Reason),
	})
	if rf != nil {
		h.audit(r, actOrderRefund, no, map[string]any{
			"refund_no": rf.RefundNo, "amount": rf.Amount.String(), "deduct_amount": rf.DeductAmount.String(),
			"status": rf.Status, "reason": in.Reason,
		})
	}
	if err != nil {
		// 上游明确拒绝：退款单已生成并置为失败，随错误一起返回，便于页面展示
		if be, ok := model.AsBizError(err); ok && rf != nil {
			httpx.JSON(w, be.HTTPStatus, httpx.Envelope{Code: be.Code, Msg: be.Msg, Data: map[string]any{"refund": rf}})
			return
		}
		httpx.Fail(w, r, notFound(err, "订单不存在"))
		return
	}
	httpx.OK(w, map[string]any{"refund": rf})
}

// POST /orders/{trade_no}/channel {channel_id}
func (h *handler) orderChangeChannel(w http.ResponseWriter, r *http.Request) {
	no, err := pathNo(r, "trade_no")
	if err != nil {
		httpx.Fail(w, r, notFound(err, "订单不存在"))
		return
	}
	var in struct {
		ChannelID int64 `json:"channel_id"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if in.ChannelID <= 0 {
		httpx.Fail(w, r, model.BadRequest("请选择通道"))
		return
	}
	cc, ok := any(h.a.Trade).(channelChanger)
	if !ok {
		httpx.Fail(w, r, model.NewBizError(model.CodeNotImplemented, http.StatusNotImplemented, "当前版本暂不支持更换未支付订单的通道"))
		return
	}
	before, err := store.OrderGet(r.Context(), h.a.Pool, no)
	if err != nil {
		httpx.Fail(w, r, notFound(err, "订单不存在"))
		return
	}
	o, err := cc.ChangeChannel(r.Context(), no, in.ChannelID)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actOrderChannel, no, map[string]any{"from": before.ChannelID, "to": in.ChannelID})
	h.writeOrderDetail(w, r, o)
}

// ---------------------------------------------------------------- 退款记录

type refundItem struct {
	model.Refund
	StatusText   string `json:"status_text"`
	SourceText   string `json:"source_text"`
	MerchantName string `json:"merchant_name"`
}

func toRefundItem(rd *model.Refund, rf *refs) refundItem {
	return refundItem{Refund: *rd, StatusText: model.RefundStatusName(rd.Status), SourceText: model.RefundSourceName(rd.Source), MerchantName: rf.merchantName(rd.MerchantID)}
}

// GET /refunds
func (h *handler) refundList(w http.ResponseWriter, r *http.Request) {
	f := store.RefundFilter{
		MerchantID: httpx.QueryInt64(r, "merchant_id", 0), RefundNo: httpx.QueryString(r, "refund_no"),
		OutRefundNo: httpx.QueryString(r, "out_refund_no"), TradeNo: httpx.QueryString(r, "trade_no"),
		Status: httpx.QueryInt16Ptr(r, "status"), Source: httpx.QueryInt16Ptr(r, "source"),
		Created: httpx.QueryTimeRange(r, "from", "to"), Sort: httpx.QueryString(r, "sort"),
	}
	if f.RefundNo == "" && f.TradeNo == "" {
		f.Created = h.defaultRange(f.Created, 30)
	}
	p := httpx.ParsePage(r)
	list, total, err := store.RefundList(r.Context(), h.a.Pool, f, p)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	sums, err := store.RefundSum(r.Context(), h.a.Pool, f)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	ids := make([]int64, 0, len(list))
	for i := range list {
		ids = append(ids, list[i].MerchantID)
	}
	rf, err := h.loadRefs(r.Context(), ids)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	items := make([]refundItem, 0, len(list))
	for i := range list {
		items = append(items, toRefundItem(&list[i], rf))
	}
	pagedWith(w, items, total, p, map[string]any{"summary": sums})
}

func (h *handler) writeRefund(w http.ResponseWriter, r *http.Request, rd *model.Refund) {
	ctx := r.Context()
	rf, err := h.loadRefs(ctx, []int64{rd.MerchantID})
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	var order any
	if o, err := store.OrderGet(ctx, h.a.Pool, rd.TradeNo); err == nil {
		order = toOrderItem(o, rf)
	} else if !errors.Is(err, store.ErrNotFound) {
		httpx.Fail(w, r, err)
		return
	}
	httpx.OK(w, map[string]any{"refund": toRefundItem(rd, rf), "order": order,
		"can_sync": rd.Status == model.RefundProcessing, "can_resolve": rd.Status == model.RefundAbnormal})
}

// GET /refunds/{refund_no}
func (h *handler) refundDetail(w http.ResponseWriter, r *http.Request) {
	no, err := pathNo(r, "refund_no")
	if err == nil {
		var rd *model.Refund
		if rd, err = store.RefundGet(r.Context(), h.a.Pool, no); err == nil {
			h.writeRefund(w, r, rd)
			return
		}
	}
	httpx.Fail(w, r, notFound(err, "退款单不存在"))
}

// POST /refunds/{refund_no}/sync
func (h *handler) refundSync(w http.ResponseWriter, r *http.Request) {
	no, err := pathNo(r, "refund_no")
	if err != nil {
		httpx.Fail(w, r, notFound(err, "退款单不存在"))
		return
	}
	rd, err := h.a.Trade.RefundSync(r.Context(), no)
	if err != nil && rd == nil {
		httpx.Fail(w, r, notFound(err, "退款单不存在"))
		return
	}
	h.audit(r, actRefundSync, no, map[string]any{"status": rd.Status})
	h.writeRefund(w, r, rd)
}

// POST /refunds/{refund_no}/resolve {result: success|fail, note}
// 人工处理「异常待人工」的退款（到上游核实之后）：success 标记成功；fail 确认失败并补偿（退回商户扣款、回滚已退金额）。
func (h *handler) refundResolve(w http.ResponseWriter, r *http.Request) {
	no, err := pathNo(r, "refund_no")
	if err != nil {
		httpx.Fail(w, r, notFound(err, "退款单不存在"))
		return
	}
	var in struct {
		Result string `json:"result"`
		Note   string `json:"note"`
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	in.Note = strings.TrimSpace(in.Note)
	var v httpx.Validator
	v.Check(in.Result == "success" || in.Result == "fail", "处理结果只能是 success 或 fail").
		Required("处理说明", in.Note).MaxLen("处理说明", in.Note, 200)
	if err := v.Err(); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	before, err := store.RefundGet(r.Context(), h.a.Pool, no)
	if err != nil {
		httpx.Fail(w, r, notFound(err, "退款单不存在"))
		return
	}
	rd, err := h.a.Trade.RefundResolve(r.Context(), no, in.Result == "success", in.Note+"（操作人："+me(r).Name+"）")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actRefundResolve, no, map[string]any{
		"result": in.Result, "note": in.Note, "trade_no": rd.TradeNo, "amount": rd.Amount.String(),
		"deduct_amount": rd.DeductAmount.String(), "from": before.Status, "status": rd.Status, "reason": before.ErrMsg,
	})
	h.writeRefund(w, r, rd)
}

// ---------------------------------------------------------------- 通知记录

type notifyItem struct {
	model.NotifyTask
	StatusText   string `json:"status_text"`
	MerchantName string `json:"merchant_name"`
}

// GET /notify-tasks
func (h *handler) notifyList(w http.ResponseWriter, r *http.Request) {
	f := store.NotifyTaskFilter{
		MerchantID: httpx.QueryInt64(r, "merchant_id", 0), TradeNo: httpx.QueryString(r, "trade_no"),
		Status: httpx.QueryInt16Ptr(r, "status"), Created: httpx.QueryTimeRange(r, "from", "to"),
	}
	if f.TradeNo == "" {
		f.Created = h.defaultRange(f.Created, 7)
	}
	p := httpx.ParsePage(r)
	list, total, err := store.NotifyTaskList(r.Context(), h.a.Pool, f, p)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	ids := make([]int64, 0, len(list))
	for i := range list {
		ids = append(ids, list[i].MerchantID)
	}
	rf, err := h.loadRefs(r.Context(), ids)
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	items := make([]notifyItem, 0, len(list))
	for i := range list {
		items = append(items, notifyItem{NotifyTask: list[i], StatusText: model.NotifyStatusName(list[i].Status), MerchantName: rf.merchantName(list[i].MerchantID)})
	}
	httpx.Paged(w, items, total, p)
}

// POST /notify-tasks/{id}/resend
func (h *handler) notifyResend(w http.ResponseWriter, r *http.Request) {
	id, err := pathInt64(r, "id")
	if err != nil {
		httpx.Fail(w, r, err)
		return
	}
	t, err := store.NotifyTaskGet(r.Context(), h.a.Pool, id)
	if err != nil {
		httpx.Fail(w, r, notFound(err, "通知记录不存在"))
		return
	}
	if err := h.a.Trade.Renotify(r.Context(), t.TradeNo); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	h.audit(r, actOrderRenotify, t.TradeNo, map[string]any{"task_id": id})
	httpx.OK(w, nil)
}

// POST /notify-tasks/resend-failed {merchant_id?, from?, to?, limit?}
// 批量重发「已放弃」的通知（默认最近 3 天、最多 200 条，上限 500）。
func (h *handler) notifyResendFailed(w http.ResponseWriter, r *http.Request) {
	var in struct {
		MerchantID int64  `json:"merchant_id"`
		From       string `json:"from"`
		To         string `json:"to"`
		Limit      int    `json:"limit"`
	}
	if err := bindOptional(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if in.Limit <= 0 {
		in.Limit = 200
	}
	if in.Limit > 500 {
		in.Limit = 500
	}
	abandoned := int16(model.NotifyAbandoned)
	f := store.NotifyTaskFilter{MerchantID: in.MerchantID, Status: &abandoned}
	for _, x := range []struct {
		raw string
		dst *time.Time
		end bool
	}{{in.From, &f.Created.From, false}, {in.To, &f.Created.To, true}} {
		if x.raw == "" {
			continue
		}
		d, err := model.ParseDate(x.raw)
		if err != nil {
			httpx.Fail(w, r, model.BadRequest("日期应为 YYYY-MM-DD"))
			return
		}
		if x.end {
			d = d.AddDays(1)
		}
		*x.dst = d.Time()
	}
	f.Created = h.defaultRange(f.Created, 3)

	// 先收集单号再逐个重发：重发会把任务改回「待投递」，边翻页边改会漏行
	var nos []string
	for page := 1; len(nos) < in.Limit; page++ {
		list, _, err := store.NotifyTaskList(r.Context(), h.a.Pool, f, store.Page{Page: page, Size: 100})
		if err != nil {
			httpx.Fail(w, r, err)
			return
		}
		for _, t := range list {
			if len(nos) < in.Limit {
				nos = append(nos, t.TradeNo)
			}
		}
		if len(list) < 100 {
			break
		}
	}
	var done, failed int
	for _, no := range nos {
		if err := h.a.Trade.Renotify(r.Context(), no); err != nil {
			failed++
			continue
		}
		done++
	}
	h.audit(r, actNotifyBatch, "", map[string]any{"merchant_id": in.MerchantID, "resent": done, "failed": failed})
	httpx.OK(w, map[string]any{"resent": done, "failed": failed})
}
