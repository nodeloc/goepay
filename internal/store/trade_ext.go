package store

import (
	"context"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
)

// 交易核心与商户 API 追加的查询（追加式：不改动既有函数）。

// OrderCountByMerchant 返回某商户的订单总数（走 orders_merchant_created_idx 的索引扫描）。
func OrderCountByMerchant(ctx context.Context, q db.Querier, merchantID int64) (int64, error) {
	return scalar[int64](ctx, q, `SELECT count(*) FROM orders WHERE merchant_id = $1`, merchantID)
}

// OrdersByMerchantOffset 按「偏移 + 条数」返回某商户的订单（商户 API 的批量查询用），按创建时间倒序。
// status 非 nil 时按状态过滤；limit 上限由调用方控制，offset 不得为负。
func OrdersByMerchantOffset(ctx context.Context, q db.Querier, merchantID int64, status *int16, offset, limit int) ([]model.Order, error) {
	if offset < 0 {
		offset = 0
	}
	var w where
	w.add("merchant_id = ?", merchantID)
	if status != nil {
		w.add("status = ?", *status)
	}
	sql := `SELECT ` + cols[model.Order]() + ` FROM orders` + w.sql() +
		` ORDER BY created_at DESC, trade_no DESC LIMIT ` + w.next(maxLimit(limit)) + ` OFFSET ` + w.next(offset)
	return getAll[model.Order](ctx, q, sql, w.args...)
}

// SettlementsByMerchantOffset 按「偏移 + 条数」返回某商户的结算记录（商户 API 用），按 id 倒序。
func SettlementsByMerchantOffset(ctx context.Context, q db.Querier, merchantID int64, offset, limit int) ([]model.Settlement, error) {
	if offset < 0 {
		offset = 0
	}
	return getAll[model.Settlement](ctx, q, `
		SELECT `+cols[model.Settlement]()+` FROM settlements WHERE merchant_id = $1
		ORDER BY id DESC LIMIT $2 OFFSET $3`, merchantID, maxLimit(limit), offset)
}

// RefundProcessingCount 返回某订单还没有最终结果（处理中 / 异常待人工）的退款笔数
// （冻结 / 解冻前的检查、全额退款收尾，命中 refunds_trade_no_idx）。
func RefundProcessingCount(ctx context.Context, q db.Querier, tradeNo string) (int64, error) {
	return scalar[int64](ctx, q, `SELECT count(*) FROM refunds WHERE trade_no = $1 AND status IN (0, 3)`, tradeNo)
}

// OrderReopenClosed 把「已关闭但被上游确认支付」的订单的 closed_at 清空（仅已支付状态命中），使其按普通已支付订单展示。
func OrderReopenClosed(ctx context.Context, q db.Querier, tradeNo string) (bool, error) {
	return hit(ctx, q, `UPDATE orders SET closed_at = NULL WHERE trade_no = $1 AND status = 1 AND closed_at IS NOT NULL`, tradeNo)
}

// BalanceRecordSumByTrade 返回某业务单号下指定业务类型的流水金额合计（如某订单已扣的服务费、已退回的服务费）。
func BalanceRecordSumByTrade(ctx context.Context, q db.Querier, tradeNo, bizType string) (money.Amount, error) {
	if tradeNo == "" {
		return 0, nil
	}
	return scalar[money.Amount](ctx, q, `
		SELECT COALESCE(sum(amount), 0)::bigint FROM balance_records
		WHERE trade_no = $1 AND trade_no <> '' AND biz_type = $2`, tradeNo, bizType)
}
