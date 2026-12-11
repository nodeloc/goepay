package worker

import (
	"context"
	"fmt"
	"time"

	"github.com/nodeloc/goepay/internal/app"
)

// 商户进件相关的后台任务：
//
//	applyment_refresh  进件进度刷新：向上游查询审核中 / 待验证 / 待签约、以及提交结果未知的申请，
//	                   更新状态；进件完成时自动创建子通道。同一张申请两次刷新至少间隔 9 分钟。

// applymentRefreshGap 是同一张申请两次自动刷新的最小间隔（略小于任务周期，避免恰好错过一轮）。
const applymentRefreshGap = 9 * time.Minute

func init() {
	AddRegistrar(func(s *Scheduler, a *app.App) {
		if a.Applyment == nil {
			return
		}
		s.Register(Job{Name: "applyment_refresh", Title: "进件进度刷新", Interval: 10 * time.Minute, Timeout: 10 * time.Minute,
			Run: func(ctx context.Context) error {
				st, err := a.Applyment.RunRefresh(ctx, applymentRefreshGap, 200)
				if err != nil {
					return err
				}
				if st.Failed > 0 {
					// 失败的申请下一轮继续查询；这里只让任务记录为失败，便于后台看到
					return fmt.Errorf("进件进度刷新：%d 张中有 %d 张查询失败", st.Total, st.Failed)
				}
				return nil
			}})
	})
}
