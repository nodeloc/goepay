package model

import (
	"errors"
	"fmt"
	"net/http"
)

// BizError 是可以直接展示给调用方的业务错误。
//
// 控制台 API：httpx.Fail 按 HTTPStatus 返回状态码，响应体 {"code":Code,"msg":Msg}。
// 商户 API（gateway）：只取 Msg，按 epay 的 code/msg 形状自行输出。
// 非 BizError 的 error 一律视为内部错误，对外只显示「系统繁忙」，细节写日志。
type BizError struct {
	Code       int    // 业务码，非 0；通用错误与 HTTP 状态码相同，特定业务错误见下方常量
	Msg        string // 可展示的中文消息
	HTTPStatus int    // 对应的 HTTP 状态码
}

func (e *BizError) Error() string { return e.Msg }

// Is 让 errors.Is(err, model.ErrXxx) 按业务码匹配（忽略消息差异）。
func (e *BizError) Is(target error) bool {
	t, ok := target.(*BizError)
	return ok && t.Code == e.Code
}

// WithMsg 返回消息不同、业务码相同的副本。
func (e *BizError) WithMsg(format string, args ...any) *BizError {
	c := *e
	if len(args) > 0 {
		c.Msg = fmt.Sprintf(format, args...)
	} else {
		c.Msg = format
	}
	return &c
}

// 特定业务码（1000 起），前端/调用方可据此做分支。
const (
	CodeInsufficientBalance = 1001 // 余额不足
	CodeNeedTOTP            = 1002 // 需要二次验证码
	CodeLoginLocked         = 1003 // 登录被临时锁定
	CodeOrderPaid           = 1004 // 订单已支付
	CodeCSRF                = 1005 // CSRF 令牌缺失或不匹配（HTTP 403）：前端应重新取会话拿新令牌后重试一次
	CodeReauthRequired      = 1006 // 管理后台敏感操作需要二次验证（HTTP 403）：请求体带上 admin_password（及 admin_totp）后重试
	CodeReauthFailed        = 1007 // 管理后台二次验证未通过（HTTP 422）：登录密码或动态验证码不正确
	CodeNotImplemented      = 1999 // 功能尚未实现
)

// NewBizError 构造业务错误。
func NewBizError(code, httpStatus int, msg string) *BizError {
	return &BizError{Code: code, Msg: msg, HTTPStatus: httpStatus}
}

func newf(status int, format string, args []any) *BizError {
	msg := format
	if len(args) > 0 {
		msg = fmt.Sprintf(format, args...)
	}
	return &BizError{Code: status, Msg: msg, HTTPStatus: status}
}

// BadRequest 参数错误（400）。
func BadRequest(format string, args ...any) *BizError {
	return newf(http.StatusBadRequest, format, args)
}

// Unauthorized 未登录或登录失效（401）。
func Unauthorized(format string, args ...any) *BizError {
	return newf(http.StatusUnauthorized, format, args)
}

// Forbidden 无权限 / CSRF 校验失败（403）。
func Forbidden(format string, args ...any) *BizError {
	return newf(http.StatusForbidden, format, args)
}

// NotFound 资源不存在（404）。
func NotFound(format string, args ...any) *BizError {
	return newf(http.StatusNotFound, format, args)
}

// Conflict 状态冲突 / 重复提交（409）。
func Conflict(format string, args ...any) *BizError {
	return newf(http.StatusConflict, format, args)
}

// Rejected 业务规则拒绝（422）。
func Rejected(format string, args ...any) *BizError {
	return newf(http.StatusUnprocessableEntity, format, args)
}

// TooMany 触发限速（429）。
func TooMany(format string, args ...any) *BizError {
	return newf(http.StatusTooManyRequests, format, args)
}

// Internal 可展示的内部错误（500）；一般直接返回原始 error 即可，仅在需要自定义文案时使用。
func Internal(format string, args ...any) *BizError {
	return newf(http.StatusInternalServerError, format, args)
}

// 常用错误值；可用 errors.Is 判断，可用 WithMsg 换文案。
var (
	ErrNotImplemented      = &BizError{Code: CodeNotImplemented, Msg: "功能尚未实现", HTTPStatus: http.StatusNotImplemented}
	ErrInsufficientBalance = &BizError{Code: CodeInsufficientBalance, Msg: "商户余额不足", HTTPStatus: http.StatusUnprocessableEntity}
	ErrNeedTOTP            = &BizError{Code: CodeNeedTOTP, Msg: "请输入二次验证码", HTTPStatus: http.StatusUnauthorized}
	ErrLoginLocked         = &BizError{Code: CodeLoginLocked, Msg: "登录失败次数过多，请稍后再试", HTTPStatus: http.StatusTooManyRequests}
	ErrOrderPaid           = &BizError{Code: CodeOrderPaid, Msg: "订单已支付", HTTPStatus: http.StatusConflict}
	ErrUnauthorized        = Unauthorized("请先登录")
	ErrForbidden           = Forbidden("没有操作权限")
	ErrCSRF                = &BizError{Code: CodeCSRF, Msg: "页面已过期，请刷新后重试", HTTPStatus: http.StatusForbidden}
)

// AsBizError 从错误链中取出 *BizError。
func AsBizError(err error) (*BizError, bool) {
	var be *BizError
	if errors.As(err, &be) {
		return be, true
	}
	return nil, false
}

// ErrMsg 返回可展示的消息：BizError 取其 Msg，其它错误返回 fallback（避免泄露内部细节）。
func ErrMsg(err error, fallback string) string {
	if be, ok := AsBizError(err); ok {
		return be.Msg
	}
	return fallback
}

// 管理后台敏感操作的二次验证（见 docs/CONSOLE_API_ADMIN.md 1.9 节）。
// 业务码不能与交易核心的 1101–1105、账户服务的 1101–1103 等重叠：前端只凭 CodeReauthRequired 决定是否弹密码框。
var (
	ErrReauthRequired = &BizError{Code: CodeReauthRequired, Msg: "该操作需要验证你的登录密码", HTTPStatus: http.StatusForbidden}
	ErrReauthFailed   = &BizError{Code: CodeReauthFailed, Msg: "登录密码不正确", HTTPStatus: http.StatusUnprocessableEntity}
)
