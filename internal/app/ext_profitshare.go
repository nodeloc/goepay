package app

import (
	"github.com/nodeloc/goepay/internal/service/profitshare"
	"github.com/nodeloc/goepay/internal/service/subchannel"
)

// buildProfitShare 构造子通道与分账服务，并把分账接到交易核心的钩子上：
//   - 选路完成：命中分账规则的订单打上 profit_sharing 标记并写入规则快照；
//   - 入账事务内：生成分账单（平台代收通道且由商户承担的部分同时从商户余额预扣）；
//   - 退款前（trade 的前置校验通过之后）：回退已分出的资金；退款事务 A 内：调低尚未发起的分账；
//   - 退款成功事务内：按剩余金额校正分账单，全额退款时取消；
//   - 退款失败补偿事务内：恢复事务 A 对分账的调低，冲回为这笔退款做的分账回退。
//
// 子通道的选路与参数叠加在交易核心内部（trade/sub.go），这里只装配维护用的服务。
func (a *App) buildProfitShare() {
	a.SubChannel = subchannel.New(subchannel.Deps{
		Pool: a.Pool, Cache: a.Cache, Secret: a.Secret, Conf: a.Conf, Logger: a.Logger, Now: a.Now, Trade: a.Trade,
	})
	a.ProfitShare = profitshare.New(profitshare.Deps{
		Pool: a.Pool, Cache: a.Cache, Secret: a.Secret, Conf: a.Conf, Logger: a.Logger, Now: a.Now,
		Ledger: a.Ledger, Risk: a.Risk, Trade: a.Trade,
	})
	if a.Growth != nil {
		// 商户自建分账接收方等同于转出资金：与站内转账共用结算门禁（buildGrowth 先于本函数执行）
		a.ProfitShare.SetOutflowGate(a.Growth.CheckOutflow)
	}
	a.Trade.OnRouted("profitshare", a.ProfitShare.Routed)
	a.Trade.OnPaidTx("profitshare", a.ProfitShare.PaidTx)
	a.Trade.OnRefundCredit("profitshare", a.ProfitShare.RefundCredit)
	a.Trade.OnRefundBefore("profitshare", a.ProfitShare.RefundBefore)
	a.Trade.OnRefundPrepareTx("profitshare", a.ProfitShare.RefundPrepareTx)
	// 退款最终失败时恢复事务 A 的调低、冲回为退款做的回退（加锁顺序同上：订单 → 分账单 → 商户）
	a.Trade.OnRefundFailTx("profitshare", a.ProfitShare.RefundFailTx)
	// 排在其它退款成功钩子之前：保持「订单 → 分账单 → 商户」的加锁顺序（见 trade.OnRefundTxFirst）
	a.Trade.OnRefundTxFirst("profitshare", a.ProfitShare.RefundTx)
}
