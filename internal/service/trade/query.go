package trade

import (
	"context"
	"errors"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/store"
)

// 本文件是给 gateway（商户 API）等上层用的只读查询，让接口层不直接接触 store。

// FindOrder 按平台订单号或（商户，商户订单号）查订单；两者都给时以平台订单号为准。
// merchantID 非 0 时订单必须属于该商户。查不到返回 404 业务错误。
func (s *Service) FindOrder(ctx context.Context, merchantID int64, tradeNo, outTradeNo string) (*model.Order, error) {
	var (
		o   *model.Order
		err error
	)
	switch {
	case tradeNo != "":
		o, err = store.OrderGet(ctx, s.d.Pool, tradeNo)
	case outTradeNo != "" && merchantID != 0:
		o, err = store.OrderGetByOutTradeNo(ctx, s.d.Pool, merchantID, outTradeNo)
	default:
		return nil, model.BadRequest("订单号不能为空")
	}
	if errors.Is(err, store.ErrNotFound) {
		return nil, errOrderNotFound
	}
	if err != nil {
		return nil, err
	}
	if merchantID != 0 && o.MerchantID != merchantID {
		return nil, errOrderNotFound
	}
	return o, nil
}

var errOrderNotFound = model.NotFound("当前订单不存在！")

// FindRefund 按平台退款单号或（商户，商户退款单号）查退款单；merchantID 非 0 时必须属于该商户。
func (s *Service) FindRefund(ctx context.Context, merchantID int64, refundNo, outRefundNo string) (*model.Refund, error) {
	var (
		r   *model.Refund
		err error
	)
	switch {
	case refundNo != "":
		r, err = store.RefundGet(ctx, s.d.Pool, refundNo)
	case outRefundNo != "" && merchantID != 0:
		r, err = store.RefundGetByOutRefundNo(ctx, s.d.Pool, merchantID, outRefundNo)
	default:
		return nil, model.BadRequest("退款单号不能为空")
	}
	if errors.Is(err, store.ErrNotFound) {
		return nil, model.NotFound("退款记录不存在")
	}
	if err != nil {
		return nil, err
	}
	if merchantID != 0 && r.MerchantID != merchantID {
		return nil, model.NotFound("退款记录不存在")
	}
	return r, nil
}

// ListOrders 按「偏移 + 条数」返回商户的订单（创建时间倒序）；status 非 nil 时按状态过滤。limit 上限 100。
func (s *Service) ListOrders(ctx context.Context, merchantID int64, status *int16, offset, limit int) ([]model.Order, error) {
	if limit <= 0 {
		limit = 10
	}
	if limit > 100 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}
	return store.OrdersByMerchantOffset(ctx, s.d.Pool, merchantID, status, offset, limit)
}

// ListSettlements 按「偏移 + 条数」返回商户的结算记录（最新在前）。
func (s *Service) ListSettlements(ctx context.Context, merchantID int64, offset, limit int) ([]model.Settlement, error) {
	if limit <= 0 {
		limit = 10
	}
	if limit > 100 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}
	return store.SettlementsByMerchantOffset(ctx, s.d.Pool, merchantID, offset, limit)
}

// MerchantSummary 是商户信息接口需要的汇总数字。
type MerchantSummary struct {
	Balance        money.Amount // 当前余额（实时）
	Orders         int64        // 订单总数
	PaidToday      int64        // 今日成功订单数
	PaidYesterday  int64        // 昨日成功订单数
	MoneyToday     money.Amount // 今日成功订单的金额合计（买家实付口径，与协议的「今日订单收入」一致，不是商户分成）
	MoneyYesterday money.Amount // 昨日成功订单的金额合计
}

// MerchantSummary 返回商户的余额与订单汇总。今日 / 昨日数字来自按日聚合表，不扫订单表。
func (s *Service) MerchantSummary(ctx context.Context, merchantID int64) (*MerchantSummary, error) {
	out := &MerchantSummary{}
	m, err := store.MerchantGet(ctx, s.d.Pool, merchantID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, errMerchantNotFound
		}
		return nil, err
	}
	out.Balance = m.Balance
	if out.Orders, err = store.OrderCountByMerchant(ctx, s.d.Pool, merchantID); err != nil {
		return nil, err
	}
	today := model.DateOf(s.now())
	t, err := store.StatsTotals(ctx, s.d.Pool, store.StatsFilter{From: today, To: today, MerchantID: merchantID})
	if err != nil {
		return nil, err
	}
	out.PaidToday, out.MoneyToday = t.PaidCount, t.PaidAmount
	yd := today.AddDays(-1)
	y, err := store.StatsTotals(ctx, s.d.Pool, store.StatsFilter{From: yd, To: yd, MerchantID: merchantID})
	if err != nil {
		return nil, err
	}
	out.PaidYesterday, out.MoneyYesterday = y.PaidCount, y.PaidAmount
	return out, nil
}

// RefundsOfOrder 返回订单的全部退款单（按创建时间升序）。
func (s *Service) RefundsOfOrder(ctx context.Context, tradeNo string) ([]model.Refund, error) {
	return store.RefundsByTradeNo(ctx, s.d.Pool, tradeNo)
}
