package model

import "github.com/nodeloc/goepay/internal/money"

// StatsRegionDaily 对应 stats_region_daily（0009）：按「业务日 × 商户 × 省份」聚合的交易统计，列的口径与 StatsDaily 相同。
// Province 为 GB/T 2260 省级两位代码，0 = 未知（见 internal/geoip）。
type StatsRegionDaily struct {
	Day            Date         `db:"day" json:"day"`
	MerchantID     int64        `db:"merchant_id" json:"merchant_id"`
	Province       int16        `db:"province" json:"province"`
	OrderCount     int          `db:"order_count" json:"order_count"`
	PaidCount      int          `db:"paid_count" json:"paid_count"`
	PaidAmount     money.Amount `db:"paid_amount" json:"paid_amount"`
	MerchantAmount money.Amount `db:"merchant_amount" json:"merchant_amount"`
	Profit         money.Amount `db:"profit" json:"profit"`
	RefundCount    int          `db:"refund_count" json:"refund_count"`
	RefundAmount   money.Amount `db:"refund_amount" json:"refund_amount"`
}
