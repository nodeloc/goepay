package worker

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nodeloc/goepay/internal/app"
	"github.com/nodeloc/goepay/internal/service/complaint"
)

// 结算、代付、统计、投诉相关的后台任务：
//
//	settle_auto     每日自动结算：到达「自动结算时间」后为余额达标的商户生成结算单（每个业务日一轮）
//	transfer_query  收敛处理中的代付单（含结算打款）
//	stats_rollup    回填按日统计的下单数，并每日校准一次昨日统计
//	complaint_sync  从支持投诉的通道同步交易投诉

func init() {
	AddRegistrar(func(s *Scheduler, a *app.App) {
		s.Register(Job{Name: "settle_auto", Title: "每日自动结算", Interval: 10 * time.Minute, Timeout: 30 * time.Minute,
			Run: func(ctx context.Context) error {
				res, err := a.Payout.AutoSettle(ctx, false)
				if err != nil {
					return err
				}
				if res.Failed > 0 {
					// 失败的商户下一轮会重试（当日完成标记只在全部成功后写入）
					return fmt.Errorf("自动结算有 %d 个商户处理失败，已生成 %d 笔", res.Failed, res.Created)
				}
				return nil
			}})
		s.Register(Job{Name: "transfer_query", Title: "代付结果查询", Interval: time.Minute, Timeout: 10 * time.Minute,
			Run: func(ctx context.Context) error {
				st, err := a.Payout.SyncPending(ctx, 30*time.Second, 100)
				if err != nil {
					return err
				}
				if st.Errors > 0 {
					return fmt.Errorf("有 %d 笔代付查询失败，%d 笔本轮未查（共查询 %d 笔）", st.Errors, st.Skipped, st.Checked)
				}
				return nil
			}})
		s.Register(Job{Name: "stats_rollup", Title: "统计回填与校准", Interval: 10 * time.Minute, Timeout: 10 * time.Minute,
			Run: func(ctx context.Context) error {
				_, err := a.Stats.Rollup(ctx)
				return err
			}})
		s.Register(Job{Name: "complaint_sync", Title: "同步交易投诉", Interval: 30 * time.Minute, Timeout: 15 * time.Minute,
			Run: func(ctx context.Context) error {
				res, err := a.Complaint.Sync(ctx)
				if errors.Is(err, complaint.ErrSyncRunning) {
					return nil // 后台正在手动同步，本轮跳过
				}
				if err != nil {
					return err
				}
				if res.Failed > 0 {
					return fmt.Errorf("有 %d 个通道同步投诉失败：%s", res.Failed, res.Errors[0].Msg)
				}
				return nil
			}})
	})
}
