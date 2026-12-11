package worker

import (
	"context"
	"fmt"
	"time"

	"github.com/nodeloc/goepay/internal/app"
	"github.com/nodeloc/goepay/internal/service/ledger"
)

// 复式账本的后台任务：
//
//	ledger_rollup  日结：把已结束的业务日（次日 00:10 之后）的分录按科目汇总进 ledger_daily，缺的日子自动补齐
//	ledger_verify  对账：全局借贷、凭证平衡、商户余额与账本、余额流水衔接、日结（每天一次，见 Reconcile）

func init() {
	AddRegistrar(func(s *Scheduler, a *app.App) {
		s.Register(Job{Name: "ledger_rollup", Title: "账本日结", Interval: 10 * time.Minute, Timeout: 30 * time.Minute,
			Run: func(ctx context.Context) error {
				_, err := a.Ledger.Rollup(ctx)
				return err
			}})
		s.Register(Job{Name: "ledger_verify", Title: "账本对账", Interval: 24 * time.Hour, Timeout: 30 * time.Minute,
			Run: func(ctx context.Context) error {
				c, err := a.Ledger.Reconcile(ctx, "job", "")
				if err != nil {
					return err
				}
				if !c.OK {
					// 管理员通知由账本服务在对账不通过时登记（见 app/ext_ledger.go）
					return fmt.Errorf("账本对账发现不一致（对账记录 #%d）：%s", c.ID, ledger.Summary(c))
				}
				return nil
			}})
	})
}
