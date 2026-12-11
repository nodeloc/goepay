package trade_test

import (
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
)

// BenchmarkMarkPaid 只对「支付成功入账」计时（订单在计时外预先建好）：订单置已支付 + 余额 + 记账凭证 + 日统计 + 回调任务。
// 通道费率 98%，每笔都会记「借 通道待清算 / 贷 商户可用余额 / 贷 订单手续费收入」三行分录。
//
//	1merchant：同一商户的入账（被商户行锁串行化）；
//	8merchants：8 个商户并发入账，所有入账都会引用同一个通道科目与手续费收入科目（平台科目热点）。
//
// 建议用固定次数运行，例如：go test -run '^$' -bench BenchmarkMarkPaid -benchtime 3000x ./internal/service/trade
func BenchmarkMarkPaid(b *testing.B) {
	for _, n := range []int{1, 8} {
		b.Run(strconv.Itoa(n)+"merchants", func(b *testing.B) {
			e, counter := newBenchEnv(b)
			if _, err := store.ChannelUpdate(e.ctx, e.a.Pool, e.ch.ID, store.Fields{"rate_bp": money.BP(9800)}); err != nil {
				b.Fatal(err)
			}
			e.a.Trade.InvalidateChannels(e.ctx)
			merchants := []*model.Merchant{e.m}
			for len(merchants) < n {
				merchants = append(merchants, testutil.NewMerchant(b, e.a.Pool))
			}
			prefix := "P" + strconv.FormatInt(time.Now().UnixNano(), 36) + "-"
			mk := func(i int) *model.Order {
				in := benchInput(e, prefix)
				in.MerchantID = merchants[i%len(merchants)].ID
				o, err := e.a.Trade.CreateOrder(e.ctx, in)
				if err != nil {
					b.Fatal(err)
				}
				return o
			}
			pay := func(o *model.Order) error {
				_, err := e.a.Trade.MarkPaid(e.ctx, o.TradeNo, channel.PaidInfo{APITradeNo: "API" + o.TradeNo, Buyer: "buyer@example.com", Amount: o.PayAmount})
				return err
			}
			for i := 0; i < 64; i++ { // 预热：进程内缓存、各连接的预编译语句、科目缓存
				if err := pay(mk(i)); err != nil {
					b.Fatal(err)
				}
			}
			orders := make([]*model.Order, b.N)
			for i := range orders {
				orders[i] = mk(i)
			}
			var next atomic.Int64
			start := counter.n.Load()
			b.ResetTimer()
			b.SetParallelism(2)
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					o := orders[next.Add(1)-1]
					if err := pay(o); err != nil {
						b.Error(err)
						return
					}
				}
			})
			b.StopTimer()
			b.ReportMetric(float64(counter.n.Load()-start)/float64(b.N), "pg_roundtrips/op")
			b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "paid/s")
		})
	}
}
