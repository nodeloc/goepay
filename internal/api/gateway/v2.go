package gateway

import (
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/payout"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/service/trade"
	"github.com/nodeloc/goepay/internal/sign"
)

// v2Func 是 V2 接口的业务处理函数：返回成功响应的字段（不含 code / timestamp / sign），或错误。
type v2Func func(r *http.Request, v *verified) (obj, error)

// v2 包装 V2 接口的公共流程：读参数（表单或 JSON）→ 验签 → 处理 → 成功响应附加平台 RSA 签名。
func (h *handler) v2(fn v2Func) http.HandlerFunc { return h.v2With(fn, v2Opt{}) }

// v2Once 与 v2 相同，另加写操作的防重放：同一签名再次到达时原样返回首次的响应（见 onceBegin）。
func (h *handler) v2Once(fn v2Func) http.HandlerFunc { return h.v2With(fn, v2Opt{once: true}) }

// v2OnceOrder 用于下单接口：与 v2Once 相同，但接受下单参数（其它接口见到下单参数一律拒绝，见 foreignOrderParams）。
func (h *handler) v2OnceOrder(fn v2Func) http.HandlerFunc {
	return h.v2With(fn, v2Opt{once: true, order: true})
}

// v2Funds / v2OnceFunds 用于资金接口（退款、代付）：默认只接受 RSA 签名（见 fundsForceRSA）。
func (h *handler) v2Funds(fn v2Func) http.HandlerFunc { return h.v2With(fn, v2Opt{funds: true}) }
func (h *handler) v2OnceFunds(fn v2Func) http.HandlerFunc {
	return h.v2With(fn, v2Opt{once: true, funds: true})
}

type v2Opt struct{ once, funds, order bool }

func (h *handler) v2With(fn v2Func, opt v2Opt) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			// 与易支付一致：这些接口只读 POST 参数，其它方法等同于没有传参
			fail(w, -4, "未传入任何参数")
			return
		}
		p, err := readParams(w, r, false)
		if err != nil {
			fail(w, -1, model.ErrMsg(err, msgInternal))
			return
		}
		v, aerr := h.verify(r, p, verifyOpt{
			DefaultType: sign.TypeRSA, ForceRSA: opt.funds && h.fundsForceRSA(r.Context()), Order: opt.order,
		})
		if aerr != nil {
			fail(w, aerr.Code, aerr.Msg)
			return
		}
		out := w
		transient := false
		if opt.once {
			bw, done := h.onceBegin(w, r, v)
			if done {
				return
			}
			if bw != nil {
				out = bw
				defer func() { h.onceFinish(w, r, v, bw, transient) }()
			}
		}
		res, err := fn(r, v)
		if err != nil {
			var ae *apiError
			if errors.As(err, &ae) {
				fail(out, ae.Code, ae.Msg)
				return
			}
			// 内部错误（非业务错误）：业务未必执行完，不缓存响应，允许原样重试
			if be, ok := model.AsBizError(err); !ok || (be.HTTPStatus >= 500 && be.Code != model.CodeNotImplemented) {
				transient = true
			}
			h.failErr(out, r, err)
			return
		}
		h.okV2(out, r, res)
	}
}

// okV2 输出 V2 成功响应：code=0 + 业务字段 + timestamp / sign_type=RSA / sign（平台私钥签名，数组与空值不参与）。
func (h *handler) okV2(w http.ResponseWriter, r *http.Request, fields obj) {
	res := append(obj{{"code", 0}}, fields...)
	ts := strconv.FormatInt(h.a.Now().Unix(), 10)
	m := res.signMap()
	m["timestamp"] = ts
	if !signableResponse(m) {
		h.log().WarnContext(r.Context(), "gateway: 响应内容带有支付通知的字段名，拒绝签名", "path", r.URL.Path)
		fail(w, -1, "返回内容中含有「&trade_status=」，会造成签名歧义，无法返回")
		return
	}
	priv, err := h.a.Conf.PlatformPrivateKey(r.Context())
	if err != nil {
		h.log().ErrorContext(r.Context(), "gateway: 读取平台私钥失败", "err", err)
		fail(w, -1, msgInternal)
		return
	}
	sig, err := sign.RSA(m, priv)
	if err != nil {
		h.log().ErrorContext(r.Context(), "gateway: 响应签名失败", "err", err)
		fail(w, -1, msgInternal)
		return
	}
	res = append(res, kv{"timestamp", ts}, kv{"sign_type", sign.TypeRSA}, kv{"sign", sig})
	writeJSON(w, http.StatusOK, res)
}

// ---------------------------------------------------------------- 统一下单

// scanPayType 根据付款码前缀判断支付方式（付款码支付可以不传 type）。
func scanPayType(authCode string) string {
	if len(authCode) < 2 {
		return ""
	}
	switch n, _ := strconv.Atoi(authCode[:2]); {
	case n >= 25 && n <= 30:
		return "alipay"
	case n >= 10 && n <= 15:
		return "wxpay"
	case n == 91:
		return "qqpay"
	case n == 62:
		return "bank"
	}
	return ""
}

func (h *handler) v2Create(r *http.Request, v *verified) (obj, error) {
	p := v.Params
	method := channel.Method(strings.ToLower(trim(p, "method")))
	switch method {
	case "":
		return nil, apiErr(-1, "接口类型(method)不能为空")
	case channel.MethodWeb, channel.MethodJump, channel.MethodJSAPI, channel.MethodApp, channel.MethodScan, channel.MethodApplet:
	default:
		return nil, apiErr(-1, "接口类型(method)不正确")
	}
	authCode := trim(p, "auth_code")
	if method == channel.MethodScan {
		if authCode == "" {
			return nil, apiErr(-1, "付款码支付时授权码(auth_code)不能为空")
		}
		if trim(p, "type") == "" {
			t := scanPayType(authCode)
			if t == "" {
				return nil, apiErr(-1, "未知的付款码类型")
			}
			p["type"] = t
		}
	}
	op, msg := parseOrderParams(p, true, false)
	if msg != "" {
		return nil, apiErr(-1, msg)
	}
	clientIP := trim(p, "clientip")
	if clientIP == "" {
		return nil, apiErr(-1, "用户IP地址(clientip)不能为空")
	}
	if net.ParseIP(clientIP) == nil {
		return nil, apiErr(-1, "用户IP地址不合法")
	}
	subOpenID := trim(p, "sub_openid")
	if method == channel.MethodJSAPI && subOpenID == "" {
		return nil, apiErr(-1, "jsapi支付时参数(sub_openid)不能为空")
	}
	device := normalizeDevice(trim(p, "device"))

	ctx := r.Context()
	o, err := h.a.Trade.CreateOrder(ctx, trade.CreateOrderInput{
		MerchantID: v.PID, BizType: model.BizAPI, PayType: op.Type, OutTradeNo: op.OutTradeNo, Name: op.Name,
		Amount: op.Amount, NotifyURL: op.NotifyURL, ReturnURL: op.ReturnURL, Param: op.Param,
		SignVersion: v.SignVersion, ClientIP: clientIP, ClientIPReported: true, Device: device, FeeMode: op.FeeMode,
	})
	if err != nil {
		return nil, err
	}
	pageURL := h.a.Trade.PageURL(ctx, trade.PageSubmit, o.TradeNo)
	jump := func() (obj, error) {
		return obj{{"trade_no", o.TradeNo}, {"pay_type", string(channel.ResultJump)}, {"pay_info", pageURL}}, nil
	}
	// method=jump：只返回跳转地址，由平台支付页按买家实际环境发起
	if method == channel.MethodJump {
		return jump()
	}

	paid, res, err := h.a.Trade.PayOrder(ctx, o, trade.PayInput{
		Method: method, Device: channel.Device(device), AuthCode: authCode,
		SubOpenID: subOpenID, SubAppID: trim(p, "sub_appid"), IsApplet: trim(p, "is_applet") == "1",
	})
	if err != nil {
		needPage := errors.Is(err, channel.ErrNeedOpenID) || errors.Is(err, channel.ErrNotSupported)
		switch {
		case needPage && method == channel.MethodWeb:
			return jump() // 需要网页授权或换环境：交给平台支付页
		case errors.Is(err, channel.ErrNeedOpenID):
			return nil, apiErr(-1, "该支付方式需要传入用户标识(sub_openid)")
		case errors.Is(err, channel.ErrNotSupported):
			return nil, apiErr(-1, "当前支付通道不支持该接口类型")
		}
		return nil, err
	}

	out := obj{{"trade_no", o.TradeNo}, {"pay_type", string(res.Type)}}
	switch res.Type {
	case channel.ResultJump, channel.ResultURLScheme:
		out = append(out, kv{"pay_info", res.URL})
	case channel.ResultHTML:
		// 与易支付一致：接口下单不把上游表单 HTML 交给商户（易支付各插件的 mapi 在这种场景返回
		// pay/submit 页面地址），由平台支付页渲染表单。不少商户端只认 jump / qrcode 等类型。
		return jump()
	case channel.ResultQRCode:
		out = append(out, kv{"pay_info", res.QRCode})
	case channel.ResultScan:
		info := obj{
			{"type", h.a.Trade.PayTypeName(ctx, paid.PayTypeID)},
			{"trade_no", paid.TradeNo},
			{"api_trade_no", paid.APITradeNo},
			{"buyer", paid.Buyer},
			{"money", paid.Amount.String()},
		}
		out = append(out, kv{"pay_info", jsonString(info)})
	case channel.ResultApp:
		if res.Data == nil && res.URL != "" {
			out = append(out, kv{"pay_info", res.URL})
		} else {
			out = append(out, kv{"pay_info", jsonString(res.Data)})
		}
	case channel.ResultJSAPI:
		if method == channel.MethodWeb {
			return jump() // 通用网页支付拿到 JSAPI 参数没法直接用：交给平台支付页调起
		}
		out = append(out, kv{"pay_info", jsonString(res.Data)})
	default:
		if res.Data != nil {
			out = append(out, kv{"pay_info", jsonString(res.Data)})
		} else {
			return jump()
		}
	}
	return out, nil
}

// ---------------------------------------------------------------- 查询 / 退款 / 关闭

func orderNos(p map[string]string) (tradeNo, outTradeNo string, err error) {
	tradeNo, outTradeNo = trim(p, "trade_no"), trim(p, "out_trade_no")
	if tradeNo == "" && outTradeNo == "" {
		return "", "", apiErr(-1, "订单号不能为空")
	}
	return tradeNo, outTradeNo, nil
}

func (h *handler) findOrder(r *http.Request, v *verified) (*model.Order, error) {
	tradeNo, outTradeNo, err := orderNos(v.Params)
	if err != nil {
		return nil, err
	}
	o, err := h.a.Trade.FindOrder(r.Context(), v.PID, tradeNo, outTradeNo)
	if err != nil {
		if be, ok := model.AsBizError(err); ok && be.HTTPStatus == http.StatusNotFound {
			return nil, apiErr(-1, "订单号不存在")
		}
		return nil, err
	}
	return o, nil
}

func (h *handler) v2Query(r *http.Request, v *verified) (obj, error) {
	o, err := h.findOrder(r, v)
	if err != nil {
		return nil, err
	}
	return h.orderV2(r.Context(), o), nil
}

func (h *handler) v2Refund(r *http.Request, v *verified) (obj, error) {
	if !v.Cred.Merchant.RefundEnabled {
		return nil, apiErr(-1, "商户未开启订单退款API接口")
	}
	tradeNo, outTradeNo, err := orderNos(v.Params)
	if err != nil {
		return nil, err
	}
	amt, perr := money.Parse(trim(v.Params, "money"))
	if perr != nil || amt <= 0 {
		return nil, apiErr(-1, "金额输入错误")
	}
	// V2 强制商户退款单号：重试（含网络超时后的重发）才能按单号幂等，不会退两次
	outRefundNo := trim(v.Params, "out_refund_no")
	if outRefundNo == "" {
		return nil, apiErr(-1, "商户退款单号(out_refund_no)不能为空")
	}
	// 退款单号会原样出现在平台签名的响应里，字符集与商户订单号一致（见 signableResponse）
	if !outTradeNoRe.MatchString(outRefundNo) || len(outRefundNo) > 64 {
		return nil, apiErr(-1, "商户退款单号(out_refund_no)格式不正确")
	}
	rf, err := h.a.Trade.Refund(r.Context(), trade.RefundInput{
		MerchantID: v.PID, TradeNo: tradeNo, OutTradeNo: outTradeNo,
		OutRefundNo: outRefundNo, Amount: amt, Source: model.RefundSourceAPI,
	})
	if err != nil {
		return nil, err
	}
	if rf.Status == model.RefundFailed {
		// 用相同的商户退款单号重试一笔已失败的退款
		return nil, apiErr(-1, "退款失败："+rf.ErrMsg+"（如需重新退款请更换商户退款单号）")
	}
	return append(obj{{"msg", refundMsg(rf)}}, refundFields(rf)...), nil
}

func (h *handler) v2RefundQuery(r *http.Request, v *verified) (obj, error) {
	refundNo, outRefundNo := trim(v.Params, "refund_no"), trim(v.Params, "out_refund_no")
	if refundNo == "" && outRefundNo == "" {
		return nil, apiErr(-1, "退款单号不能为空")
	}
	rf, err := h.a.Trade.FindRefund(r.Context(), v.PID, refundNo, outRefundNo)
	if err != nil {
		if be, ok := model.AsBizError(err); ok && be.HTTPStatus == http.StatusNotFound {
			return nil, apiErr(-1, "退款记录不存在")
		}
		return nil, err
	}
	outTradeNo := ""
	if o, err := h.a.Trade.FindOrder(r.Context(), v.PID, rf.TradeNo, ""); err == nil {
		outTradeNo = o.OutTradeNo
	}
	// 协议里退款状态只有 0 / 1：成功为 1，处理中与失败都是 0，用 msg 区分
	status, msg := 0, "退款处理中"
	switch rf.Status {
	case model.RefundSuccess:
		status, msg = 1, "退款成功"
	case model.RefundFailed:
		msg = "退款失败：" + rf.ErrMsg
	}
	return obj{
		{"msg", msg},
		{"refund_no", rf.RefundNo},
		{"out_refund_no", rf.OutRefundNo},
		{"trade_no", rf.TradeNo},
		{"out_trade_no", outTradeNo},
		{"money", rf.Amount.String()},
		{"reducemoney", rf.DeductAmount.String()},
		{"status", status},
		{"addtime", trade.FormatTime(rf.CreatedAt)},
	}, nil
}

func (h *handler) v2Close(r *http.Request, v *verified) (obj, error) {
	o, err := h.findOrder(r, v)
	if err != nil {
		return nil, err
	}
	if err := h.a.Trade.Close(r.Context(), v.PID, o.TradeNo); err != nil {
		return nil, err
	}
	return obj{{"msg", "订单关闭成功"}}, nil
}

// ---------------------------------------------------------------- 商户信息

func (h *handler) v2MerchantInfo(r *http.Request, v *verified) (obj, error) {
	m := v.Cred.Merchant
	sum, err := h.a.Trade.MerchantSummary(r.Context(), m.ID)
	if err != nil {
		return nil, err
	}
	return obj{
		{"pid", m.ID},
		{"status", int(m.Status)},
		{"pay_status", int(m.PayStatus)},
		{"settle_status", int(m.SettleStatus)},
		{"money", sum.Balance.String()},
		{"settle_type", int(m.SettleType)},
		{"settle_account", m.SettleAccount},
		{"settle_name", m.SettleName},
		{"order_num", sum.Orders},
		{"order_num_today", sum.PaidToday},
		{"order_num_lastday", sum.PaidYesterday},
		{"order_money_today", sum.MoneyToday.String()},
		{"order_money_lastday", sum.MoneyYesterday.String()},
	}, nil
}

func (h *handler) v2MerchantOrders(r *http.Request, v *verified) (obj, error) {
	limit, offset := pageArgs(v.Params, 10, 50)
	var status *int16
	if s := trim(v.Params, "status"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 || n > 3 {
			return nil, apiErr(-1, "订单状态(status)取值不正确")
		}
		st := int16(n)
		status = &st
	}
	list, err := h.a.Trade.ListOrders(r.Context(), v.PID, status, offset, limit)
	if err != nil {
		return nil, err
	}
	rows := make([]obj, 0, len(list))
	for i := range list {
		rows = append(rows, h.orderV2(r.Context(), &list[i]))
	}
	return obj{{"data", rows}}, nil
}

// ---------------------------------------------------------------- 代付

func (h *handler) transferGuard(r *http.Request, v *verified) error {
	if !h.a.Conf.GetBool(r.Context(), sysconf.KeyTransferOpen) {
		return apiErr(-1, "管理员未开启代付功能")
	}
	if !v.Cred.Merchant.TransferEnabled {
		return apiErr(-1, "商户未开启代付API接口")
	}
	return nil
}

func transferFields(t *model.Transfer) obj {
	var paid any
	if t.PaidAt != nil {
		paid = trade.FormatTime(*t.PaidAt)
	}
	out := obj{
		{"biz_no", t.BizNo},
		{"out_biz_no", t.OutBizNo},
		{"orderid", nullable(t.APIOrderNo)},
		{"status", int(t.Status)},
		{"amount", t.Amount.String()},
		{"cost_money", t.CostAmount.String()},
		{"paydate", paid},
		{"remark", t.Remark},
	}
	if t.ConfirmPackage != "" {
		// 微信商家转账：收款人要在微信内确认收款，商户用它调起确认页（requestMerchantTransfer）
		out = append(out, kv{"confirm_package", t.ConfirmPackage})
	}
	return out
}

func (h *handler) v2TransferSubmit(r *http.Request, v *verified) (obj, error) {
	if err := h.transferGuard(r, v); err != nil {
		return nil, err
	}
	p := v.Params
	typ, account, moneyStr := trim(p, "type"), trim(p, "account"), trim(p, "money")
	outBizNo := trim(p, "out_biz_no")
	switch {
	case typ == "":
		return nil, apiErr(-1, "代付方式(type)不能为空")
	case account == "":
		return nil, apiErr(-1, "收款人账号(account)不能为空")
	case moneyStr == "":
		return nil, apiErr(-1, "转账金额(money)不能为空")
	case outBizNo == "":
		// V2 强制商户代付单号：重试（含网络超时后的重发）才能按单号幂等，不会付两次
		return nil, apiErr(-1, "商户代付单号(out_biz_no)不能为空")
	case !outTradeNoRe.MatchString(outBizNo) || len(outBizNo) > 64:
		return nil, apiErr(-1, "交易号输入不规范")
	case !payout.ValidTransferType(typ):
		return nil, apiErr(-1, "type参数错误")
	case len([]rune(p["remark"])) > 32:
		return nil, apiErr(-1, "转账备注最多32个字")
	}
	amt, err := money.Parse(moneyStr)
	if err != nil || amt <= 0 {
		return nil, apiErr(-1, "转账金额输入不规范")
	}
	t, err := h.a.Payout.CreateTransfer(r.Context(), payout.TransferInput{
		MerchantID: v.PID, OutBizNo: outBizNo, PayType: typ, Account: account, Name: trim(p, "name"),
		Amount: amt, Remark: trim(p, "remark"), Source: model.TransferSourceAPI,
	})
	if err != nil {
		return nil, err
	}
	if t.Status == model.TransferFailed {
		reason := t.Result
		if reason == "" {
			reason = "原因未知"
		}
		return nil, apiErr(-1, "转账失败："+reason)
	}
	msg := "转账处理中"
	if t.Status == model.TransferSuccess {
		msg = "转账成功！"
	}
	return append(obj{{"msg", msg}}, transferFields(t)...), nil
}

func (h *handler) v2TransferQuery(r *http.Request, v *verified) (obj, error) {
	if err := h.transferGuard(r, v); err != nil {
		return nil, err
	}
	bizNo, outBizNo := trim(v.Params, "biz_no"), trim(v.Params, "out_biz_no")
	if bizNo == "" && outBizNo == "" {
		return nil, apiErr(-1, "转账交易号不能为空")
	}
	t, err := h.a.Payout.QueryTransfer(r.Context(), v.PID, bizNo, outBizNo)
	if err != nil {
		if be, ok := model.AsBizError(err); ok && be.HTTPStatus == http.StatusNotFound {
			return nil, apiErr(-1, "转账交易号不存在")
		}
		if t == nil {
			return nil, err
		}
		// 向上游查询失败但本地记录存在：返回本地状态
	}
	out := obj{}
	switch t.Status {
	case model.TransferSuccess:
		out = append(out, kv{"msg", "转账成功！"})
	case model.TransferFailed:
		reason := t.Result
		if reason == "" {
			reason = "原因未知"
		}
		out = append(out, kv{"msg", "转账失败：" + reason})
		return append(append(out, transferFields(t)...), kv{"errmsg", reason}), nil
	default:
		out = append(out, kv{"msg", "转账处理中"})
	}
	return append(out, transferFields(t)...), nil
}

func (h *handler) v2TransferBalance(r *http.Request, v *verified) (obj, error) {
	if err := h.transferGuard(r, v); err != nil {
		return nil, err
	}
	bal, err := h.a.Ledger.Balance(r.Context(), v.PID)
	if err != nil {
		return nil, err
	}
	if bal < 0 {
		bal = 0
	}
	return obj{
		{"available_money", bal.String()},
		{"transfer_rate", h.a.Conf.GetBP(r.Context(), sysconf.KeyTransferRateBP).String()},
	}, nil
}
