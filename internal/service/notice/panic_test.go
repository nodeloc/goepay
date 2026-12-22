package notice_test

import (
	"context"
	"testing"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/notice"
	"github.com/nodeloc/goepay/internal/testutil"
)

// 一条消息投递时 panic 只算这一条失败（安排重试），错误信息里没有调用栈，进程与其它投递不受影响。
func TestDeliverSurvivesPanic(t *testing.T) {
	e := setup(t)
	m := testutil.NewMerchant(t, e.a.Pool)
	ch := testutil.NewChannel(t, e.a.Pool)
	e.setEmail(m.ID, "ops@example.com")
	em := e.receiver(m.ID, notice.ReceiverInput{Kind: model.NoticeEmail, Name: "邮箱", ReceiverConfig: notice.ReceiverConfig{Email: "ops@example.com"}})
	e.subscribe(m.ID, notice.EventOrderPaid, []int64{em.ID}, nil)
	o := testutil.NewOrder(t, e.a.Pool, m.ID, func(o *model.Order) { o.ChannelID = ch.ID })
	if _, err := e.a.Trade.MarkPaid(e.ctx, o.TradeNo, channel.PaidInfo{APITradeNo: "A", Amount: o.PayAmount}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Dispatch(e.ctx); err != nil {
		t.Fatal(err)
	}
	e.svc.SetMail(func(context.Context, string, string, string) error { panic("发信炸了") })
	st, err := e.svc.Deliver(e.ctx)
	if err != nil || st.Retried != 1 {
		t.Fatalf("panic 应安排重试：%+v %v", st, err)
	}
	var msg string
	if err := e.a.Pool.QueryRow(e.ctx, `SELECT last_error FROM notice_deliveries WHERE receiver_id = $1`, em.ID).Scan(&msg); err != nil || msg != "系统内部错误" {
		t.Fatalf("错误信息应为通用描述：%q %v", msg, err)
	}
}
