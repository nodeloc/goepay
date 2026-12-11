package worker

import (
	"context"
	"fmt"
	"time"

	"github.com/nodeloc/goepay/internal/app"
)

// 分账相关的后台任务：
//
//	ps_submit  发起分账：把到期（入账时间 + 分账延迟）的待分账单提交给上游
//	ps_query   分账收敛：查询处理中的分账单、同步处理中的分账回退、重试待解冻的剩余资金
//	ps_alarm   分账告警：分账 / 回退 / 解冻长时间没有结果时记风控事件（每张单只告警一次）

func init() {
	AddRegistrar(func(s *Scheduler, a *app.App) {
		s.Register(Job{Name: "ps_submit", Title: "发起分账", Interval: time.Minute, Timeout: 10 * time.Minute,
			Run: func(ctx context.Context) error {
				st, err := a.ProfitShare.RunDue(ctx, 200)
				if err != nil {
					return err
				}
				if st.Failed > 0 {
					return fmt.Errorf("有 %d 张分账单发起出错，下一轮重试", st.Failed)
				}
				return nil
			}})
		s.Register(Job{Name: "ps_query", Title: "分账结果查询", Interval: time.Minute, Timeout: 10 * time.Minute,
			Run: func(ctx context.Context) error {
				st, err := a.ProfitShare.RunQuery(ctx, time.Minute, 200)
				if err != nil {
					return err
				}
				if st.Failed > 0 {
					return fmt.Errorf("有 %d 条分账 / 回退 / 解冻处理出错，下一轮重试", st.Failed)
				}
				return nil
			}})
		s.Register(Job{Name: "ps_alarm", Title: "分账超时告警", Interval: 10 * time.Minute, Timeout: 5 * time.Minute,
			Run: func(ctx context.Context) error {
				_, err := a.ProfitShare.RunAlarm(ctx, 200)
				return err
			}})
	})
}
