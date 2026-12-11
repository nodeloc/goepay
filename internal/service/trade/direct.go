package trade

import (
	"context"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/store"
)

// msgDirectBalance 是商户直清通道余额不足时的提示（文案与易支付一致，买家在收银台 / 支付页上直接看到）。
const msgDirectBalance = "当前商户余额不足，无法完成支付，请商户登录用户中心充值余额"

// checkDirectBalance 在订单选定通道时检查「商户直清」通道的服务费能否收到。
//
// 直清通道的货款直接进商户自己的收款账户，平台的服务费（买家实付 − 商户实收）在支付成功时从商户余额里扣
// （见 MarkPaid，货款已经到了商户手里，所以那一步允许扣成负数）。如果选路时不看余额，商户可以一直用直清通道
// 收款而不充值，欠下的服务费没有上限。与易支付一致（submit / mapi / 收银台选择支付方式时的
// 「商户直清模式判断商户余额」）：服务费 > 商户当前余额就拒绝；余额为负时，即使服务费为 0 也拒绝。
//
// 下单选路（CreateOrder）与收银台选定支付方式（assignRoute）都会调用。这是选路时刻的检查，不预占余额：
// 同时存在多笔未支付的直清订单时，它们各自通过检查后都付款，余额仍可能被扣成负数，但欠费以「同时在途的订单」
// 为限，余额转负后不再接受新的直清订单，直到商户充值。
func (s *Service) checkDirectBalance(ctx context.Context, merchantID int64, r store.OrderRoute) error {
	if r.ChannelMode != model.ChannelModeDirect || s.d.Ledger == nil {
		return nil
	}
	bal, err := s.d.Ledger.Balance(ctx, merchantID)
	if err != nil {
		return err
	}
	if fee := r.PayAmount - r.MerchantAmount; fee > bal {
		s.d.Logger.InfoContext(ctx, "trade: 商户直清通道余额不足以支付服务费，已拒绝下单",
			"merchant_id", merchantID, "channel_id", r.ChannelID, "fee", fee.String(), "balance", bal.String())
		return model.ErrInsufficientBalance.WithMsg(msgDirectBalance)
	}
	return nil
}

// selfTestPay 判断是否为「收款方就是发起商户自己」的测试支付：商户中心发起（ext.from_merchant 为发起商户），
// 且系统没有配置统一的测试收款商户（test_pay_merchant_id），钱按正常费率进了发起商户自己的余额。
// 这样的订单与真实收款没有区别，同样要受商户收款开关与下单风控约束；后台测试通道、计入平台测试商户的测试支付不受影响。
func selfTestPay(in *CreateOrderInput) bool {
	if in.BizType != model.BizTest {
		return false
	}
	switch v := in.Ext["from_merchant"].(type) {
	case int64:
		return v == in.MerchantID
	case int:
		return int64(v) == in.MerchantID
	case float64:
		return int64(v) == in.MerchantID
	}
	return false
}
