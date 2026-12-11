package gateway

import (
	"errors"
	"net"
	"net/http"
	"regexp"
	"strconv"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/trade"
	"github.com/nodeloc/goepay/internal/sign"
)

var outTradeNoRe = regexp.MustCompile(`^[a-zA-Z0-9._\-|]+$`)

// orderParams 是下单类接口共有的参数。
type orderParams struct {
	Type       string
	OutTradeNo string
	NotifyURL  string
	ReturnURL  string
	Name       string
	Param      string
	Amount     money.Amount
	FeeMode    *int16
}

// parseOrderParams 校验下单参数的必填与格式（文案与易支付一致）。
// 四个下单入口（/submit.php、/mapi.php、/api/pay/submit、/api/pay/create）都经过这里，
// 因此待签名串歧义的检查（resplitRisk）也放在这里。
func parseOrderParams(p map[string]string, needType, needReturn bool) (*orderParams, string) {
	if msg := resplitRisk(p); msg != "" {
		return nil, msg
	}
	o := &orderParams{
		Type:       trim(p, "type"),
		OutTradeNo: trim(p, "out_trade_no"),
		NotifyURL:  trim(p, "notify_url"),
		ReturnURL:  trim(p, "return_url"),
		Name:       trim(p, "name"),
		Param:      p["param"],
	}
	moneyStr := trim(p, "money")
	switch {
	case needType && o.Type == "":
		return nil, "支付方式(type)不能为空"
	case o.OutTradeNo == "":
		return nil, "订单号(out_trade_no)不能为空"
	case o.NotifyURL == "":
		return nil, "通知地址(notify_url)不能为空"
	case needReturn && o.ReturnURL == "":
		return nil, "回调地址(return_url)不能为空"
	case o.Name == "":
		return nil, "商品名称(name)不能为空"
	case moneyStr == "":
		return nil, "金额(money)不能为空"
	case !outTradeNoRe.MatchString(o.OutTradeNo) || len(o.OutTradeNo) > 64:
		return nil, "订单号(out_trade_no)格式不正确"
	case !httpx.IsHTTPURL(o.NotifyURL):
		return nil, "通知地址(notify_url)格式不正确"
	case o.ReturnURL != "" && !httpx.IsHTTPURL(o.ReturnURL):
		return nil, "回调地址(return_url)格式不正确"
	}
	amt, err := money.Parse(moneyStr)
	if err != nil || amt <= 0 {
		return nil, "金额不合法"
	}
	o.Amount = amt
	if fm := trim(p, "fee_mode"); fm != "" {
		switch fm {
		case "0":
			v := int16(model.FeeModeMerchant)
			o.FeeMode = &v
		case "1":
			v := int16(model.FeeModeBuyer)
			o.FeeMode = &v
		default:
			return nil, "手续费承担方(fee_mode)取值不正确"
		}
	}
	return o, ""
}

// ---------------------------------------------------------------- 页面跳转支付

func (h *handler) v1Submit(w http.ResponseWriter, r *http.Request) { h.submit(w, r, sign.TypeMD5) }
func (h *handler) v2Submit(w http.ResponseWriter, r *http.Request) { h.submit(w, r, sign.TypeRSA) }

// submit 处理 /submit.php 与 /api/pay/submit：验签 → 建单 → 302 到平台支付页（未传 type 时为收银台）。
// 出错时渲染中文提示页（买家浏览器直接看到）。
func (h *handler) submit(w http.ResponseWriter, r *http.Request, defaultType string) {
	p, err := readParams(w, r, false)
	if err != nil {
		h.page(w, http.StatusOK, model.ErrMsg(err, msgInternal))
		return
	}
	if trim(p, "pid") == "" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("你还未配置支付接口商户！"))
		return
	}
	v, aerr := h.verify(r, p, defaultType, false)
	if aerr != nil {
		h.page(w, http.StatusOK, aerr.Msg)
		return
	}
	op, msg := parseOrderParams(p, false, true)
	if msg != "" {
		h.page(w, http.StatusOK, msg)
		return
	}
	o, err := h.a.Trade.CreateOrder(r.Context(), trade.CreateOrderInput{
		MerchantID: v.PID, BizType: model.BizAPI, PayType: op.Type, OutTradeNo: op.OutTradeNo, Name: op.Name,
		Amount: op.Amount, NotifyURL: op.NotifyURL, ReturnURL: op.ReturnURL, Param: op.Param,
		SignVersion: v.SignVersion, ClientIP: httpx.ClientIP(r), Device: deviceFromUA(r.UserAgent()), FeeMode: op.FeeMode,
	})
	if err != nil {
		_, msg := h.errInfo(r, err)
		h.page(w, http.StatusOK, msg)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, h.a.Trade.PageURL(r.Context(), trade.PageSubmit, o.TradeNo), http.StatusFound)
}

// ---------------------------------------------------------------- API 接口支付

// v1MAPI 处理 POST /mapi.php：成功返回 code=1、trade_no，以及 payurl / qrcode / urlscheme 三者之一。
func (h *handler) v1MAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		fail(w, -4, "未传入任何参数")
		return
	}
	p, err := readParams(w, r, false)
	if err != nil {
		fail(w, -1, model.ErrMsg(err, msgInternal))
		return
	}
	v, aerr := h.verify(r, p, sign.TypeMD5, false)
	if aerr != nil {
		fail(w, aerr.Code, aerr.Msg)
		return
	}
	op, msg := parseOrderParams(p, true, false)
	if msg != "" {
		fail(w, -1, msg)
		return
	}
	clientIP := trim(p, "clientip")
	if clientIP == "" {
		fail(w, -1, "用户IP地址(clientip)不能为空")
		return
	}
	if net.ParseIP(clientIP) == nil {
		fail(w, -1, "用户IP地址不合法")
		return
	}
	rawDevice := trim(p, "device")
	device := normalizeDevice(rawDevice)

	ctx := r.Context()
	o, err := h.a.Trade.CreateOrder(ctx, trade.CreateOrderInput{
		MerchantID: v.PID, BizType: model.BizAPI, PayType: op.Type, OutTradeNo: op.OutTradeNo, Name: op.Name,
		Amount: op.Amount, NotifyURL: op.NotifyURL, ReturnURL: op.ReturnURL, Param: op.Param,
		SignVersion: v.SignVersion, ClientIP: clientIP, Device: device, FeeMode: op.FeeMode,
	})
	if err != nil {
		h.failErr(w, r, err)
		return
	}
	pageURL := h.a.Trade.PageURL(ctx, trade.PageSubmit, o.TradeNo)
	out := obj{{"code", 1}, {"trade_no", o.TradeNo}}

	// device=jump：只要跳转地址，交给平台支付页去发起
	if rawDevice == "jump" {
		writeJSON(w, http.StatusOK, append(out, kv{"payurl", pageURL}))
		return
	}
	_, res, err := h.a.Trade.PayOrder(ctx, o, trade.PayInput{Method: channel.MethodWeb, Device: channel.Device(device)})
	switch {
	case errors.Is(err, channel.ErrNeedOpenID), errors.Is(err, channel.ErrNotSupported):
		// 需要网页授权或换环境才能支付：让买家打开平台支付页完成
		out = append(out, kv{"payurl", pageURL})
	case err != nil:
		h.failErr(w, r, err)
		return
	default:
		switch res.Type {
		case channel.ResultJump:
			out = append(out, kv{"payurl", res.URL})
		case channel.ResultQRCode:
			out = append(out, kv{"qrcode", res.QRCode})
		case channel.ResultURLScheme:
			out = append(out, kv{"urlscheme", res.URL})
		default:
			// 表单、JSAPI 等无法用这三个字段表达的结果：同样交给平台支付页
			out = append(out, kv{"payurl", pageURL})
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// ---------------------------------------------------------------- /api.php

// v1API 处理 /api.php?act=...（pid + key 明文凭据）。
func (h *handler) v1API(w http.ResponseWriter, r *http.Request) {
	p, err := readParams(w, r, true)
	if err != nil {
		fail(w, -1, model.ErrMsg(err, msgInternal))
		return
	}
	act := trim(p, "act")
	switch act {
	case "query", "settle", "order", "orders", "refund":
	default:
		fail(w, -5, "No Act!")
		return
	}
	cred, aerr := h.checkKey(r, p)
	if aerr != nil {
		fail(w, aerr.Code, aerr.Msg)
		return
	}
	switch act {
	case "query":
		h.v1Query(w, r, cred, p)
	case "settle":
		h.v1Settle(w, r, cred, p)
	case "order":
		h.v1Order(w, r, cred, p)
	case "orders":
		h.v1Orders(w, r, cred, p)
	case "refund":
		h.v1Refund(w, r, cred, p)
	}
}

func (h *handler) v1Query(w http.ResponseWriter, r *http.Request, cred *trade.MerchantCred, p map[string]string) {
	m := cred.Merchant
	sum, err := h.a.Trade.MerchantSummary(r.Context(), m.ID)
	if err != nil {
		h.failErr(w, r, err)
		return
	}
	active := 0
	if m.Status == model.MerchantNormal {
		active = 1
	}
	writeJSON(w, http.StatusOK, obj{
		{"code", 1},
		{"pid", m.ID},
		{"key", p["key"]}, // 回显的是调用方自己提交、且已校验通过的密钥
		{"active", active},
		{"money", sum.Balance.String()},
		{"type", int(m.SettleType)},
		{"account", m.SettleAccount},
		{"username", m.SettleName},
		{"orders", sum.Orders},
		{"orders_today", sum.PaidToday},
		{"orders_lastday", sum.PaidYesterday},
	})
}

// pageArgs 解析 limit / page（或 offset）。limit 默认 def、上限 max。
func pageArgs(p map[string]string, def, max int) (limit, offset int) {
	limit = def
	if n, err := strconv.Atoi(trim(p, "limit")); err == nil && n > 0 {
		limit = n
	}
	if limit > max {
		limit = max
	}
	if n, err := strconv.Atoi(trim(p, "offset")); err == nil && n > 0 {
		offset = n
	} else if pg, err := strconv.Atoi(trim(p, "page")); err == nil && pg > 1 {
		offset = (pg - 1) * limit
	}
	if offset > 1_000_000 {
		offset = 1_000_000
	}
	return limit, offset
}

func (h *handler) v1Settle(w http.ResponseWriter, r *http.Request, cred *trade.MerchantCred, p map[string]string) {
	limit, offset := pageArgs(p, 10, 50)
	list, err := h.a.Trade.ListSettlements(r.Context(), cred.Merchant.ID, offset, limit)
	if err != nil {
		h.failErr(w, r, err)
		return
	}
	if len(list) == 0 {
		// 与易支付一致：没有结算记录时返回失败码
		fail(w, -1, "查询结算记录失败！")
		return
	}
	rows := make([]obj, 0, len(list))
	for i := range list {
		s := &list[i]
		var end any
		if s.FinishedAt != nil {
			end = trade.FormatTime(*s.FinishedAt)
		}
		rows = append(rows, obj{
			{"id", s.ID},
			{"pid", s.MerchantID},
			{"batch", nullable(s.BatchNo)},
			{"type", int(s.SettleType)},
			{"account", s.Account},
			{"username", s.Name},
			{"money", s.Amount.String()},
			{"realmoney", s.RealAmount.String()},
			{"addtime", trade.FormatTime(s.CreatedAt)},
			{"endtime", end},
			{"status", int(s.Status)},
			{"result", nullable(s.Result)},
		})
	}
	writeJSON(w, http.StatusOK, obj{{"code", 1}, {"msg", "查询结算记录成功！"}, {"data", rows}})
}

func (h *handler) v1Order(w http.ResponseWriter, r *http.Request, cred *trade.MerchantCred, p map[string]string) {
	tradeNo, outTradeNo := trim(p, "trade_no"), trim(p, "out_trade_no")
	if tradeNo == "" && outTradeNo == "" {
		fail(w, -4, "订单号不能为空")
		return
	}
	o, err := h.a.Trade.FindOrder(r.Context(), cred.Merchant.ID, tradeNo, outTradeNo)
	if err != nil {
		if be, ok := model.AsBizError(err); ok && be.HTTPStatus == http.StatusNotFound {
			fail(w, -1, "订单号不存在")
			return
		}
		h.failErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, append(obj{{"code", 1}, {"msg", "succ"}}, h.orderV1(r.Context(), o)...))
}

func (h *handler) v1Orders(w http.ResponseWriter, r *http.Request, cred *trade.MerchantCred, p map[string]string) {
	limit, offset := pageArgs(p, 10, 50)
	list, err := h.a.Trade.ListOrders(r.Context(), cred.Merchant.ID, nil, offset, limit)
	if err != nil {
		h.failErr(w, r, err)
		return
	}
	rows := make([]obj, 0, len(list))
	for i := range list {
		rows = append(rows, h.orderRowV1(r.Context(), &list[i]))
	}
	writeJSON(w, http.StatusOK, obj{{"code", 1}, {"msg", "查询订单记录成功！"}, {"count", len(rows)}, {"data", rows}})
}

// v1Refund 处理 act=refund。成功码是 0（与易支付一致，这个接口的成功码与其它 V1 接口不同）。
//
// V1 退款没有商户退款单号，无法幂等重试；因此上游仍在处理中时也返回成功码并在 msg 里说明，
// 避免商户把「处理中」当失败而重复提交造成多退。
func (h *handler) v1Refund(w http.ResponseWriter, r *http.Request, cred *trade.MerchantCred, p map[string]string) {
	if r.Method != http.MethodPost {
		fail(w, -1, "请使用POST方式提交")
		return
	}
	if !cred.Merchant.RefundEnabled {
		fail(w, -2, "商户未开启订单退款API接口")
		return
	}
	tradeNo, outTradeNo := trim(p, "trade_no"), trim(p, "out_trade_no")
	if tradeNo == "" && outTradeNo == "" {
		fail(w, -4, "订单号不能为空")
		return
	}
	amt, err := money.Parse(trim(p, "money"))
	if err != nil || amt <= 0 {
		fail(w, -1, "金额输入错误")
		return
	}
	rf, err := h.a.Trade.Refund(r.Context(), trade.RefundInput{
		MerchantID: cred.Merchant.ID, TradeNo: tradeNo, OutTradeNo: outTradeNo,
		Amount: amt, Source: model.RefundSourceAPI,
	})
	if err != nil {
		h.failErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, obj{{"code", 0}, {"msg", refundMsg(rf)}})
}

func refundMsg(rf *model.Refund) string {
	if model.RefundPublicStatus(rf.Status) == model.RefundProcessing { // 含异常待人工（对外按处理中）
		return "退款已受理，正在处理中，退款金额¥" + rf.Amount.String()
	}
	return "退款成功！退款金额¥" + rf.Amount.String()
}
