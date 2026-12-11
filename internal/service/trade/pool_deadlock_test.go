package trade_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/app"
	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/service/trade"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
	"github.com/nodeloc/goepay/internal/testutil/apptest"
)

// 修复前：入账事务内读系统配置（Conf.GetBool 等），快照过期时由读取方持 loadMu 向连接池「另取」一个连接加载。
// 连接池很小、几个商户同时入账时，所有连接都被事务占着，加载者等连接、其余事务等 loadMu，互相等待直到超时。
// 修复后：过期快照在后台刷新，事务内读取立即返回旧值，入账不受影响。
func TestMarkPaidDoesNotDeadlockSmallPoolOnExpiredCache(t *testing.T) {
	registerMock()
	big, schema := testutil.NewDBWithSchema(t)
	ctx := testutil.Ctx(t)
	small, err := db.Open(ctx, testutil.DSN(), db.Options{MaxConns: 2, MinConns: -1, SearchPath: schema})
	if err != nil {
		t.Fatal(err)
	}
	defer small.Close()
	c, _ := testutil.NewMiniRedis(t)
	clock := testutil.NewClock(time.Now())
	a, err := app.NewWith(ctx, apptest.Config(), app.Options{Pool: small, Cache: c, Now: clock.Now})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if err := a.Start(ctx); err != nil {
		t.Fatal(err)
	}

	testutil.NewChannel(t, big, func(ch *model.Channel) { ch.Config = `{"secret":"` + mockSecret + `"}` })
	a.Trade.InvalidateChannels(ctx)
	const n = 6
	orders := make([]*model.Order, n)
	for i := range orders {
		m := testutil.NewMerchant(t, big) // 不同商户：进程内排队锁不会把它们串行化
		o, err := a.Trade.CreateOrder(ctx, trade.CreateOrderInput{
			MerchantID: m.ID, BizType: model.BizAPI, PayType: "alipay", OutTradeNo: "OUT" + testutil.NewNo(),
			Name: "测试商品", Amount: 1000, NotifyURL: "https://merchant.example.com/notify",
			SignVersion: model.SignV1, ClientIP: "203.0.113.10", Device: "pc",
		})
		if err != nil {
			t.Fatal(err)
		}
		orders[i] = o
	}

	// 配置快照过期：修复前下一次读取会在事务内同步加载
	clock.Advance(sysconf.CacheTTL + time.Second)

	pctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	start := make(chan struct{})
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i, o := range orders {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, errs[i] = a.Trade.MarkPaid(pctx, o.TradeNo, channel.PaidInfo{
				APITradeNo: "API" + o.TradeNo, Buyer: "buyer@example.com", Amount: o.PayAmount,
			})
		}()
	}
	t0 := time.Now()
	close(start)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("第 %d 笔入账失败（连接池锁死？耗时 %v）：%v", i, time.Since(t0), err)
		}
	}
	for _, o := range orders {
		got, err := store.OrderGet(ctx, big, o.TradeNo)
		if err != nil || got.Status != model.OrderPaid {
			t.Fatalf("订单应已支付：%+v %v", got, err)
		}
	}
	testutil.AssertLedger(t, big)
}
