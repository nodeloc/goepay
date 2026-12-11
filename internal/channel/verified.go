package channel

import (
	"context"
	"sync/atomic"
)

// 验签结果标记：入口限流需要知道一次请求「是否通过了验签」，才能只对验签失败的请求按来源计数
// （上游的真实回调、商户的合法请求不计入，见 api/gateway 的 failGuard）。
//
// 用法：入口中间件用 WithVerifyMark 在 context 里放一个标记，处理链上任何一层在验签通过后调用 MarkVerified；
// 中间件在处理结束后读 Verified。没有放标记的 context 上调用 MarkVerified 什么也不做。

type verifyMarkKey struct{}

// VerifyMark 记录一次请求是否通过了验签。可并发读写。
type VerifyMark struct{ ok atomic.Bool }

// Verified 返回是否已有一层标记了验签通过。
func (m *VerifyMark) Verified() bool { return m != nil && m.ok.Load() }

// WithVerifyMark 返回带验签标记的 context。
func WithVerifyMark(ctx context.Context) (context.Context, *VerifyMark) {
	m := &VerifyMark{}
	return context.WithValue(ctx, verifyMarkKey{}, m), m
}

// MarkVerified 标记本次请求已通过验签（上游通知验签成功、商户请求验签成功时调用）。
func MarkVerified(ctx context.Context) {
	if m, ok := ctx.Value(verifyMarkKey{}).(*VerifyMark); ok {
		m.ok.Store(true)
	}
}
