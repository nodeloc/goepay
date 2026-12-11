package goepay

import (
	"errors"
	"fmt"
)

// 可用 errors.Is 判断的错误类别。
var (
	// ErrConfig：客户端配置不完整或不正确（缺少密钥、地址格式不对等）。
	ErrConfig = errors.New("goepay: 配置错误")
	// ErrInvalidParam：请求参数在发出前就被 SDK 拒绝（例如金额不是两位小数以内的字符串）。
	ErrInvalidParam = errors.New("goepay: 参数错误")
	// ErrSignature：平台响应的签名校验失败，或时间戳超出允许范围。不要信任这份响应。
	ErrSignature = errors.New("goepay: 平台响应验签失败")
)

// APIError 表示平台明确返回了失败（code 不是成功码）。Msg 可直接展示，但不要拿它的文字做程序判断。
type APIError struct {
	Code       int    // 协议错误码（负数）
	Msg        string // 平台返回的提示
	HTTPStatus int    // HTTP 状态码（限速时为 429）
	RetryAfter int    // 响应头 Retry-After 的秒数，没有则为 0
	Response   Result // 完整的响应
}

func (e *APIError) Error() string {
	return fmt.Sprintf("goepay: 接口返回失败（code=%d）：%s", e.Code, e.Msg)
}

// ResponseError 表示响应不是预期的 JSON（网关错误页、被截断等）。
// 结果未知：下单、退款、转账请用原单号重试或查询。
type ResponseError struct {
	HTTPStatus int
	Body       string // 响应体开头的一小段，便于排查
}

func (e *ResponseError) Error() string {
	return fmt.Sprintf("goepay: 返回了无法解析的响应（HTTP %d）", e.HTTPStatus)
}
