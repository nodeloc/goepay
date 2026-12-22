package admin

import (
	"net/http"

	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/store"
)

const actOrderSettleForeign = "order.settle_foreign"

// POST /orders/{trade_no}/settle-foreign {currency, foreign_amount}
// 人工处理没有外币报价的旧订单：上游查单确认已支付、且实收与填写的完全一致才入账（见 trade.SettleForeign）。
func (h *handler) orderSettleForeign(w http.ResponseWriter, r *http.Request) {
	no, err := pathNo(r, "trade_no")
	if err != nil {
		httpx.Fail(w, r, notFound(err, "订单不存在"))
		return
	}
	var in struct {
		Currency      string `json:"currency"`
		ForeignAmount int64  `json:"foreign_amount"` // 最小货币单位（美元为美分）
	}
	if err := httpx.BindJSON(r, &in); err != nil {
		httpx.Fail(w, r, err)
		return
	}
	if _, err := h.a.Trade.SettleForeign(r.Context(), no, in.Currency, in.ForeignAmount); err != nil {
		httpx.Fail(w, r, notFound(err, "订单不存在"))
		return
	}
	h.audit(r, actOrderSettleForeign, no, map[string]any{"currency": in.Currency, "foreign_amount": in.ForeignAmount})
	o, err := store.OrderGet(r.Context(), h.a.Pool, no)
	if err != nil {
		httpx.Fail(w, r, notFound(err, "订单不存在"))
		return
	}
	h.writeOrderDetail(w, r, o)
}
