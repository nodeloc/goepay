package worker_test

import (
	"strings"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/testutil"
	"github.com/nodeloc/goepay/internal/testutil/apptest"
	"github.com/nodeloc/goepay/internal/worker"
)

// 修复前失败：退款 / 代付查询全部出错时任务仍记为成功，后台看不出通道已经查不了单。
func TestQueryJobsReportFailures(t *testing.T) {
	a := apptest.New(t)
	ctx := testutil.Ctx(t)
	s := worker.NewFromApp(a)
	for _, job := range []string{"refund_query", "transfer_query"} {
		if err := s.RunNow(ctx, job); err != nil {
			t.Fatalf("%s 没有单据时应成功：%v", job, err)
		}
	}
	m := testutil.NewMerchant(t, a.Pool)
	gone := testutil.NewChannel(t, a.Pool, func(c *model.Channel) { c.Plugin = "not_registered" })
	old := time.Now().Add(-time.Hour)
	testutil.NewTransfer(t, a.Pool, 0, gone.ID, 100, func(x *model.Transfer) { x.CreatedAt, x.CostAmount = old, 0 })
	o := testutil.NewOrder(t, a.Pool, m.ID, func(o *model.Order) { o.ChannelID, o.Status, o.Refunded = gone.ID, model.OrderPaid, 100 })
	testutil.NewRefund(t, a.Pool, o, 100, func(r *model.Refund) { r.CreatedAt = old })
	for _, job := range []string{"refund_query", "transfer_query"} {
		if err := s.RunNow(ctx, job); err == nil || !strings.Contains(err.Error(), "1 笔") {
			t.Fatalf("%s 应报告查询失败的笔数：%v", job, err)
		}
	}
}
