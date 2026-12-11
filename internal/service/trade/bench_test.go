package trade_test

import (
	"context"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nodeloc/goepay/internal/app"
	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/service/trade"
	"github.com/nodeloc/goepay/internal/testutil"
	"github.com/nodeloc/goepay/internal/testutil/apptest"
)

// queryCounter 统计发往 PostgreSQL 的语句数（BEGIN / COMMIT 也各算一次往返）。
// 预编译语句的首次 Prepare 不经过这个钩子，因此数字反映的是连接预热后的稳态。
type queryCounter struct{ n atomic.Int64 }

func (c *queryCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	c.n.Add(1)
	return ctx
}

func (c *queryCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// newBenchEnv 装配一个连接池带语句计数的 App（真实 PostgreSQL 的独立 schema + 进程内 miniredis + mock 通道）。
func newBenchEnv(b *testing.B) (*env, *queryCounter) {
	b.Helper()
	registerMock()
	_, schema := testutil.NewDBWithSchema(b) // 建 schema 并迁移；清理由它负责
	cfg, err := pgxpool.ParseConfig(testutil.DSN())
	if err != nil {
		b.Fatal(err)
	}
	counter := &queryCounter{}
	cfg.MaxConns = 16
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	cfg.ConnConfig.RuntimeParams["timezone"] = "Asia/Shanghai"
	cfg.ConnConfig.Tracer = counter
	ctx, cancel := context.WithCancel(context.Background())
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		cancel()
		b.Fatal(err)
	}
	a, err := app.NewWith(ctx, apptest.Config(), app.Options{Pool: pool, Cache: testutil.NewRedis(b)})
	if err != nil {
		cancel()
		pool.Close()
		b.Fatal(err)
	}
	b.Cleanup(func() {
		a.Close()
		cancel()
		pool.Close()
	})
	if err := a.Start(ctx); err != nil {
		b.Fatal(err)
	}
	e := &env{t: b, a: a, ctx: context.Background()}
	e.m = testutil.NewMerchant(b, pool)
	e.ch = e.channel()
	for _, k := range []string{sysconf.KeyOrderLimitPerMinute, sysconf.KeyOrderLimitMerchantPerMinute} {
		e.setConf(k, "0")
	}
	return e, counter
}

var benchSeq atomic.Int64

func benchInput(e *env, prefix string) trade.CreateOrderInput {
	n := benchSeq.Add(1)
	return trade.CreateOrderInput{
		MerchantID: e.m.ID, BizType: model.BizAPI, PayType: "alipay",
		OutTradeNo: prefix + strconv.FormatInt(n, 10), Name: "压测商品", Amount: 1000,
		NotifyURL: "https://merchant.example.com/notify", ReturnURL: "https://merchant.example.com/return",
		SignVersion: model.SignV1, ClientIP: "203.0.113." + strconv.FormatInt(n%250+1, 10), Device: "pc",
	}
}

// runBench 先预热（填充进程内缓存与各连接的预编译语句），再计时，并报告每次操作的 PG 往返数。
func runBench(b *testing.B, parallel bool, e *env, counter *queryCounter, op func(prefix string) error) {
	prefix := "B" + strconv.FormatInt(time.Now().UnixNano(), 36) + "-"
	for i := 0; i < 64; i++ {
		if err := op(prefix + "w"); err != nil {
			b.Fatal(err)
		}
	}
	start := counter.n.Load()
	b.ResetTimer()
	if parallel {
		b.SetParallelism(2) // 2×GOMAXPROCS 个并发下单方，连接池 16
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				if err := op(prefix); err != nil {
					b.Error(err)
					return
				}
			}
		})
	} else {
		for i := 0; i < b.N; i++ {
			if err := op(prefix); err != nil {
				b.Fatal(err)
			}
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(counter.n.Load()-start)/float64(b.N), "pg_roundtrips/op")
	b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "orders/s")
}

// BenchmarkCreateOrder：下单热路径（校验 → 风控 → 路由 → 计费 → 落库），不含向上游发起支付。
func BenchmarkCreateOrder(b *testing.B) {
	for _, mode := range []string{"serial", "parallel"} {
		b.Run(mode, func(b *testing.B) {
			e, counter := newBenchEnv(b)
			runBench(b, mode == "parallel", e, counter, func(prefix string) error {
				_, err := e.a.Trade.CreateOrder(e.ctx, benchInput(e, prefix))
				return err
			})
		})
	}
}

// BenchmarkCreateAndPay：下单 + 向（mock）上游发起支付，对应 /mapi.php 与 /api/pay/create 的完整服务层路径。
func BenchmarkCreateAndPay(b *testing.B) {
	for _, mode := range []string{"serial", "parallel"} {
		b.Run(mode, func(b *testing.B) {
			e, counter := newBenchEnv(b)
			runBench(b, mode == "parallel", e, counter, func(prefix string) error {
				o, err := e.a.Trade.CreateOrder(e.ctx, benchInput(e, prefix))
				if err != nil {
					return err
				}
				_, _, err = e.a.Trade.PayOrder(e.ctx, o, trade.PayInput{Method: channel.MethodWeb, Device: channel.DevicePC})
				return err
			})
		})
	}
}

// BenchmarkOrderPaid：下单 → 支付成功入账（单事务：订单置已支付 + 余额流水 + 日统计 + 回调任务）。
func BenchmarkOrderPaid(b *testing.B) {
	for _, mode := range []string{"serial", "parallel"} {
		b.Run(mode, func(b *testing.B) {
			e, counter := newBenchEnv(b)
			runBench(b, mode == "parallel", e, counter, func(prefix string) error {
				o, err := e.a.Trade.CreateOrder(e.ctx, benchInput(e, prefix))
				if err != nil {
					return err
				}
				_, err = e.a.Trade.MarkPaid(e.ctx, o.TradeNo, channel.PaidInfo{APITradeNo: "API" + o.TradeNo, Buyer: "buyer@example.com", Amount: o.PayAmount})
				return err
			})
		})
	}
}
