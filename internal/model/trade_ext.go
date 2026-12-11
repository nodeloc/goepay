package model

import "net/http"

// 交易核心追加的常量与错误值（追加式：不改动 enums.go / errors.go 的既有定义）。

// 余额流水业务类型（balance_records.biz_type）补充：订单冻结 / 解冻。
const (
	BalOrderFreeze   = "order_freeze"   // 订单冻结：扣回已入账的商户金额
	BalOrderUnfreeze = "order_unfreeze" // 订单解冻：退回冻结时扣回的金额
)

// 风控事件类型（risk_events.kind）补充。
const (
	RiskClosedPaid = "closed_paid" // 已关闭的订单被上游确认支付成功（已入账，需人工关注）
)

// 交易相关的特定业务码（1100 段）。
const (
	CodeOrderClosed  = 1101 // 订单已关闭
	CodeOrderExpired = 1102 // 订单已超时
	CodeNoChannel    = 1103 // 没有可用的支付通道 / 支付方式不可用
	CodeUpstream     = 1104 // 上游通道返回的业务错误
	CodeRiskBlocked  = 1105 // 被风控拦截
)

// 交易相关的常用错误值；可用 errors.Is 判断，可用 WithMsg 换文案。
var (
	ErrOrderClosed  = &BizError{Code: CodeOrderClosed, Msg: "订单已关闭，请重新发起支付", HTTPStatus: http.StatusConflict}
	ErrOrderExpired = &BizError{Code: CodeOrderExpired, Msg: "订单已超时，请重新发起支付", HTTPStatus: http.StatusConflict}
	ErrNoChannel    = &BizError{Code: CodeNoChannel, Msg: "当前支付方式暂不可用，请选择其他支付方式", HTTPStatus: http.StatusUnprocessableEntity}
	ErrUpstream     = &BizError{Code: CodeUpstream, Msg: "支付通道返回错误", HTTPStatus: http.StatusUnprocessableEntity}
	ErrRiskBlocked  = &BizError{Code: CodeRiskBlocked, Msg: "系统异常无法完成付款", HTTPStatus: http.StatusForbidden}
)

func init() {
	balBizNames[BalOrderFreeze] = "订单冻结"
	balBizNames[BalOrderUnfreeze] = "订单解冻"
}
