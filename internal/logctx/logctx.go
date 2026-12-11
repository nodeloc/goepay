// Package logctx 把请求级的关联字段（request_id、trade_no、merchant_id）放进 context，
// 并提供一个 slog.Handler 包装：用 XxxContext(ctx, …) 记日志时自动带上这些字段。
//
// 用法：
//
//	ctx = logctx.WithRequestID(ctx, id)          // httpx.RequestID 中间件已经做了
//	ctx = logctx.WithTradeNo(ctx, tradeNo)       // 知道订单号之后
//	logger.WarnContext(ctx, "…", "err", err)     // 输出里自动有 request_id / trade_no
//
// 只有 *Context 系列方法会把 ctx 交给 Handler；logger.Warn(...) 拿不到这些字段。
package logctx

import (
	"context"
	"log/slog"
)

type ctxKey struct{}

type fields struct {
	requestID  string
	tradeNo    string
	merchantID int64
}

func from(ctx context.Context) fields {
	if ctx == nil {
		return fields{}
	}
	f, _ := ctx.Value(ctxKey{}).(fields)
	return f
}

// WithRequestID 记录请求号。
func WithRequestID(ctx context.Context, id string) context.Context {
	f := from(ctx)
	f.requestID = id
	return context.WithValue(ctx, ctxKey{}, f)
}

// WithTradeNo 记录平台订单号。
func WithTradeNo(ctx context.Context, tradeNo string) context.Context {
	f := from(ctx)
	if f.tradeNo == tradeNo {
		return ctx
	}
	f.tradeNo = tradeNo
	return context.WithValue(ctx, ctxKey{}, f)
}

// WithMerchantID 记录商户号。
func WithMerchantID(ctx context.Context, id int64) context.Context {
	f := from(ctx)
	if f.merchantID == id {
		return ctx
	}
	f.merchantID = id
	return context.WithValue(ctx, ctxKey{}, f)
}

// RequestID 返回 ctx 中的请求号；没有时返回空串。
func RequestID(ctx context.Context) string { return from(ctx).requestID }

// Handler 包装另一个 slog.Handler，在每条记录上追加 ctx 中的关联字段（记录里已有同名字段时不重复追加）。
type Handler struct{ inner slog.Handler }

// NewHandler 包装 h。
func NewHandler(h slog.Handler) *Handler { return &Handler{inner: h} }

// Enabled 透传。
func (h *Handler) Enabled(ctx context.Context, l slog.Level) bool { return h.inner.Enabled(ctx, l) }

// Handle 追加关联字段后交给内层。
func (h *Handler) Handle(ctx context.Context, r slog.Record) error {
	f := from(ctx)
	if f.requestID == "" && f.tradeNo == "" && f.merchantID == 0 {
		return h.inner.Handle(ctx, r)
	}
	var has map[string]bool
	r.Attrs(func(a slog.Attr) bool {
		switch a.Key {
		case "request_id", "trade_no", "merchant_id":
			if has == nil {
				has = map[string]bool{}
			}
			has[a.Key] = true
		}
		return true
	})
	r = r.Clone()
	if f.requestID != "" && !has["request_id"] {
		r.AddAttrs(slog.String("request_id", f.requestID))
	}
	if f.tradeNo != "" && !has["trade_no"] {
		r.AddAttrs(slog.String("trade_no", f.tradeNo))
	}
	if f.merchantID != 0 && !has["merchant_id"] {
		r.AddAttrs(slog.Int64("merchant_id", f.merchantID))
	}
	return h.inner.Handle(ctx, r)
}

// WithAttrs 透传并保持包装。
func (h *Handler) WithAttrs(as []slog.Attr) slog.Handler {
	return &Handler{inner: h.inner.WithAttrs(as)}
}

// WithGroup 透传并保持包装。
func (h *Handler) WithGroup(name string) slog.Handler {
	return &Handler{inner: h.inner.WithGroup(name)}
}
