package app

import (
	"context"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/account"
	"github.com/nodeloc/goepay/internal/service/growth"
)

// buildGrowth 构造商户增值服务并把它接到交易核心的钩子上：
//   - 入账事务内：保证金划转、登记邀请返利（待入账）；
//   - 入账提交后：尝试入账到期的返利（入账延迟至少 1 天，实际由后台任务完成）；
//   - 退款成功事务内：按比例冲回邀请返利；
//   - 商户注册成功后：按邀请码 / 推广码建立邀请关系，并让新商户立即受实名 / 保证金门禁约束。
func (a *App) buildGrowth() {
	a.Growth = growth.New(growth.Deps{
		Pool: a.Pool, Cache: a.Cache, Secret: a.Secret, Conf: a.Conf, Logger: a.Logger, Now: a.Now,
		Cfg: a.Cfg, IDGen: a.IDGen, Ledger: a.Ledger, Auth: a.Auth, Invalidator: a.Trade, Risk: a.Risk,
	})
	// 商户发起的代付等同于转出资金：与站内转账共用结算门禁（a.Payout 先于本函数构造）
	a.Payout.SetOutflowGate(a.Growth.CheckOutflow)
	a.Trade.OnPaidTx("growth", a.Growth.PaidTx)
	a.Trade.OnPaidAfter("growth", a.Growth.PaidAfter)
	a.Trade.OnRefundTx("growth", a.Growth.RefundTx)
	a.Account.OnRegistered(func(ctx context.Context, m *model.Merchant, in account.RegisterInput) {
		a.Growth.OnRegistered(ctx, m.ID, in.InviteCode, in.Ref)
	})
}
