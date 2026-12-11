package store_test

import "github.com/nodeloc/goepay/internal/model"

// 0010_refund_safety.sql 新增的表。
func init() {
	tableModels["trade_locks"] = model.TradeLock{}
	tableModels["ps_refund_adjusts"] = model.PSRefundAdjust{}
	tableModels["balance_adjust_requests"] = model.BalanceAdjustRequest{}
}
