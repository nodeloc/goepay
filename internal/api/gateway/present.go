package gateway

import (
	"context"
	"encoding/json"
	"html/template"
	"net/http"
	"strconv"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/trade"
)

// nullable 把空串输出为 JSON null（易支付里这些列可为 NULL：api_trade_no、param、endtime 等）。
func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func endTime(o *model.Order) any {
	if o.PaidAt == nil {
		return nil
	}
	return trade.FormatTime(*o.PaidAt)
}

// orderV1 是 V1「查询单个订单」的字段（不含 code / msg）。
func (h *handler) orderV1(ctx context.Context, o *model.Order) obj {
	return obj{
		{"trade_no", o.TradeNo},
		{"out_trade_no", o.OutTradeNo},
		{"api_trade_no", nullable(o.APITradeNo)},
		{"bill_trade_no", nil},
		{"type", h.a.Trade.PayTypeName(ctx, o.PayTypeID)},
		{"pid", o.MerchantID},
		{"addtime", trade.FormatTime(o.CreatedAt)},
		{"endtime", endTime(o)},
		{"name", o.Name},
		{"money", o.Amount.String()},
		{"param", nullable(o.Param)},
		{"buyer", o.Buyer},
		{"status", int(o.Status)},
		{"payurl", nil},
	}
}

// orderRowV1 是 V1「批量查询订单」里每一行的字段。
func (h *handler) orderRowV1(ctx context.Context, o *model.Order) obj {
	return obj{
		{"trade_no", o.TradeNo},
		{"out_trade_no", o.OutTradeNo},
		{"type", h.a.Trade.PayTypeName(ctx, o.PayTypeID)},
		{"pid", o.MerchantID},
		{"addtime", trade.FormatTime(o.CreatedAt)},
		{"endtime", endTime(o)},
		{"name", o.Name},
		{"money", o.Amount.String()},
		{"param", nullable(o.Param)},
		{"buyer", o.Buyer},
		{"status", int(o.Status)},
	}
}

// orderV2 是 V2「订单查询」的字段（不含 code）。
func (h *handler) orderV2(ctx context.Context, o *model.Order) obj {
	out := obj{
		{"trade_no", o.TradeNo},
		{"out_trade_no", o.OutTradeNo},
		{"api_trade_no", nullable(o.APITradeNo)},
		{"type", h.a.Trade.PayTypeName(ctx, o.PayTypeID)},
		{"status", int(o.Status)},
		{"pid", o.MerchantID},
		{"addtime", trade.FormatTime(o.CreatedAt)},
		{"endtime", endTime(o)},
		{"name", o.Name},
		{"money", o.Amount.String()},
	}
	if o.Refunded > 0 && o.Refunded < o.PayAmount {
		out = append(out, kv{"refundmoney", o.Refunded.String()}) // 仅部分退款才返回
	}
	return append(out,
		kv{"param", nullable(o.Param)},
		kv{"buyer", o.Buyer},
		kv{"clientip", o.ClientIP},
	)
}

func refundFields(rf *model.Refund) obj {
	return obj{
		{"refund_no", rf.RefundNo},
		{"out_refund_no", rf.OutRefundNo},
		{"trade_no", rf.TradeNo},
		{"money", rf.Amount.String()},
		{"reducemoney", rf.DeductAmount.String()},
	}
}

// jsonString 把调起参数序列化成 JSON 字符串（V2 的 pay_info 是字符串）。
func jsonString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	b, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// ---------------------------------------------------------------- 错误提示页

var msgPage = template.Must(template.New("msg").Parse(`<!DOCTYPE html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="robots" content="noindex">
<title>支付提示</title>
<style>
body{margin:0;background:#f4f6f8;font-family:-apple-system,"PingFang SC","Microsoft YaHei",sans-serif;color:#1f2937}
.box{max-width:420px;margin:12vh auto 0;padding:32px 28px;background:#fff;border-radius:12px;box-shadow:0 2px 12px rgba(15,23,42,.08)}
h1{margin:0 0 14px;font-size:18px}
p{margin:0;line-height:1.7;font-size:15px;word-break:break-all}
small{display:block;margin-top:20px;color:#9ca3af;font-size:12px}
</style>
</head>
<body>
<div class="box">
<h1>无法发起支付</h1>
<p>{{.Msg}}</p>
<small>如有疑问，请联系商户或返回上一页重试。</small>
</div>
</body>
</html>
`))

// page 输出一个简单的中文提示页（页面跳转类接口出错时用）。
func (h *handler) page(w http.ResponseWriter, status int, msg string) {
	hd := w.Header()
	hd.Set("Content-Type", "text/html; charset=utf-8")
	hd.Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := msgPage.Execute(w, struct{ Msg string }{msg}); err != nil {
		h.log().Warn("gateway: 渲染提示页失败", "err", err)
	}
}

func (h *handler) pageLimited(w http.ResponseWriter, r *http.Request) {
	h.page(w, http.StatusTooManyRequests, msgTooMany)
}
