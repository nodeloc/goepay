package trade_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/model"
)

// 入账钩子 panic 后必须释放商户排队锁，否则该商户在本进程里再也无法入账。
func TestMarkPaidPanicReleasesMerchantLock(t *testing.T) {
	e := newEnv(t)
	var boom atomic.Bool
	boom.Store(true)
	e.a.Trade.OnPaidTx("boom", func(context.Context, pgx.Tx, *model.Order) error {
		if boom.Load() {
			panic("钩子炸了")
		}
		return nil
	})
	o := e.order(1000)
	func() {
		defer func() {
			if recover() == nil {
				t.Error("MarkPaid 应把 panic 抛给上层")
			}
		}()
		_, _ = e.a.Trade.MarkPaid(e.ctx, o.TradeNo, paidInfo(o.PayAmount))
	}()
	boom.Store(false)
	ctx, cancel := context.WithTimeout(e.ctx, 3*time.Second)
	defer cancel()
	if got, err := e.a.Trade.MarkPaid(ctx, o.TradeNo, paidInfo(o.PayAmount)); err != nil || got.Status != model.OrderPaid {
		t.Fatalf("锁应已释放、可以重新入账：%v", err)
	}
}

type panicQuery struct{ channel.Plugin }

func (panicQuery) Info() channel.Info {
	i := mustPlugin("mock").Info()
	i.Name = "panicquery"
	return i
}

func (panicQuery) Query(context.Context, *channel.Channel, *channel.Order) (*channel.PaidInfo, error) {
	panic("查单炸了")
}

func mustPlugin(name string) channel.Plugin { p, _ := channel.Get(name); return p }

// 主动查单的子 goroutine 里 panic 只算那一笔失败。
func TestQueryUnpaidSurvivesPluginPanic(t *testing.T) {
	e := newEnv(t)
	if _, ok := channel.Get("panicquery"); !ok {
		channel.Register(panicQuery{mustPlugin("mock")})
	}
	ch := e.channel(func(c *model.Channel) { c.Plugin = "panicquery" })
	e.unpaidOn(ch, 5*time.Minute)
	st, err := e.a.Trade.QueryUnpaid(e.ctx)
	if err != nil || st.Checked != 1 || st.Failed != 1 {
		t.Fatalf("panic 应计为一笔失败：%+v %v", st, err)
	}
}
