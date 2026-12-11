package app

import (
	"context"
	"strconv"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/ledger"
	"github.com/nodeloc/goepay/internal/service/notice"
)

// buildLedger 接上账本对账的告警：对账不通过时登记「账本对账异常」管理员通知（同一对账记录只登记一次）。
// 需在消息通知服务构造之后调用。
func (a *App) buildLedger() {
	a.Ledger.SetAlert(func(ctx context.Context, c *model.LedgerCheck) {
		if a.Notice == nil {
			return
		}
		id := strconv.FormatInt(c.ID, 10)
		if err := a.Notice.Emit(ctx, notice.EventAdminLedger, 0, "admin_ledger:"+id, map[string]string{
			"check_id": id, "count": strconv.Itoa(ledger.ProblemCount(c)), "summary": ledger.Summary(c),
		}); err != nil {
			a.Logger.WarnContext(ctx, "app: 登记账本对账异常通知失败", "check_id", c.ID, "err", err)
		}
	})
}
