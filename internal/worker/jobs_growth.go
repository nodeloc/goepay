package worker

import (
	"context"
	"fmt"
	"time"

	"github.com/nodeloc/goepay/internal/app"
)

// 商户增值相关的后台任务：
//
//	group_expire   用户组到期回落：把到期的商户移回购买前的用户组（幂等）
//	invite_rebate  邀请返利入账：把到期的待入账返利记入邀请人余额，并扣回因退款产生的冲回金额
//	growth_gate    功能门禁对账：按「未实名 / 保证金未缴足」的规则维护商户的收款、结算、代付开关

func init() {
	AddRegistrar(func(s *Scheduler, a *app.App) {
		s.Register(Job{Name: "group_expire", Title: "用户组到期回落", Interval: 5 * time.Minute, Timeout: 10 * time.Minute,
			Run: func(ctx context.Context) error {
				_, err := a.Growth.ExpireGroups(ctx, 500)
				return err
			}})
		s.Register(Job{Name: "invite_rebate", Title: "邀请返利入账", Interval: time.Minute, Timeout: 10 * time.Minute,
			Run: func(ctx context.Context) error {
				st, err := a.Growth.SettleRebates(ctx, 500)
				if err != nil {
					return err
				}
				if st.Failed > 0 {
					return fmt.Errorf("有 %d 条返利处理失败，下一轮重试", st.Failed)
				}
				return nil
			}})
		s.Register(Job{Name: "growth_gate", Title: "实名与保证金门禁对账", Interval: time.Minute, Timeout: 10 * time.Minute,
			Run: func(ctx context.Context) error {
				_, err := a.Growth.ReconcileGates(ctx, 0)
				return err
			}})
	})
}
