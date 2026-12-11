package model

import (
	"time"

	"github.com/nodeloc/goepay/internal/money"
)

// 退款资金正确性追加的常量与结构体（migrations/0010_refund_safety.sql；追加式：不改动 enums.go 的既有定义）。

// RefundAbnormal 是退款状态（refunds.status）的补充：异常待人工。
//
// 上游已从商户号扣款但没有退到买家（微信 V3 ABNORMAL / V2 CHANGE），或通道不支持退款查询、结果未知、
// 又不能安全重发。此状态不补偿、保留对商户余额的扣款，不再自动查询，等管理员到上游核实后人工处理：
// 标记成功，或确认失败并补偿。对商户与 API 一律按「处理中」展示（见 RefundPublicStatus）。
const RefundAbnormal = 3

// RiskRefundManual 是风控事件类型（risk_events.kind）的补充：退款需要人工处理。
const RiskRefundManual = "refund_manual"

func init() {
	refundStatusNames[RefundAbnormal] = "异常待人工"
}

// RefundPublicStatus 返回退款对商户 / API 展示的状态：异常待人工按处理中展示。
func RefundPublicStatus(st int16) int16 {
	if st == RefundAbnormal {
		return RefundProcessing
	}
	return st
}

// RefundUnsettled 报告退款是否还没有最终结果（处理中或异常待人工）：金额仍占用、余额仍扣着。
func RefundUnsettled(st int16) bool { return st == RefundProcessing || st == RefundAbnormal }

// PSRefundAdjust 对应 ps_refund_adjusts：退款事务 A 对待分账 / 失败待处理的分账明细所做的调低。
type PSRefundAdjust struct {
	RefundNo   string       `db:"refund_no" json:"refund_no"`
	ItemID     int64        `db:"item_id" json:"item_id"`
	ShareNo    string       `db:"share_no" json:"share_no"`
	Amount     money.Amount `db:"amount" json:"amount"`
	Reserved   money.Amount `db:"reserved" json:"reserved"`
	ItemStatus int16        `db:"item_status" json:"item_status"`
	PSStatus   int16        `db:"ps_status" json:"ps_status"`
	Restored   bool         `db:"restored" json:"restored"`
}

// BalanceAdjustRequest 对应 balance_adjust_requests：后台调账的幂等记录。
type BalanceAdjustRequest struct {
	RequestID  string       `db:"request_id" json:"request_id"`
	MerchantID int64        `db:"merchant_id" json:"merchant_id"`
	Direction  int16        `db:"direction" json:"direction"`
	Amount     money.Amount `db:"amount" json:"amount"`
	RecordID   int64        `db:"record_id" json:"record_id"`
	Operator   string       `db:"operator" json:"operator"`
	CreatedAt  time.Time    `db:"created_at" json:"created_at"`
}

// TradeLock 对应 trade_locks：交易串行锁的租约（同一订单的退款串行执行，见 trade.lockRefund）。
type TradeLock struct {
	LockKey   string    `db:"lock_key" json:"lock_key"`
	Owner     string    `db:"owner" json:"owner"`
	ExpiresAt time.Time `db:"expires_at" json:"expires_at"`
}
