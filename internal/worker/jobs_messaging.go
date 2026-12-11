package worker

import (
	"context"
	"time"

	"github.com/nodeloc/goepay/internal/app"
)

// 账户与触达相关的后台任务：
//
//	notice_collect   消息事件采集：扫描结算 / 退款 / 代付结果、新投诉、登录、审核结果、余额、通道状态，登记事件
//	notice_deliver   消息分发与投递：把事件按订阅展开为投递任务并发送，失败按退避重试
//	messaging_clean  消息与短信记录清理：按 notice_keep_days 删除过期的事件、投递记录与短信发送记录

func init() {
	AddRegistrar(func(s *Scheduler, a *app.App) {
		s.Register(Job{Name: "notice_collect", Title: "消息事件采集", Interval: time.Minute, Timeout: 5 * time.Minute,
			Run: func(ctx context.Context) error {
				_, err := a.Notice.Collect(ctx)
				return err
			}})
		s.Register(Job{Name: "notice_deliver", Title: "消息分发与投递", Interval: 10 * time.Second, Timeout: 5 * time.Minute,
			Run: func(ctx context.Context) error {
				if _, err := a.Notice.Dispatch(ctx); err != nil {
					return err
				}
				_, err := a.Notice.Deliver(ctx)
				return err
			}})
		s.Register(Job{Name: "messaging_clean", Title: "消息与短信记录清理", Interval: 6 * time.Hour, Timeout: 30 * time.Minute,
			Run: func(ctx context.Context) error {
				if _, err := a.Notice.Cleanup(ctx); err != nil {
					return err
				}
				_, err := a.SMS.Cleanup(ctx, a.Notice.KeepBefore(ctx))
				return err
			}})
	})
}
