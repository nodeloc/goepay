package trade_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nodeloc/goepay/internal/config"
	"github.com/nodeloc/goepay/internal/geoip"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/trade"
	"github.com/nodeloc/goepay/internal/testutil"
	"github.com/nodeloc/goepay/internal/testutil/apptest"
)

// 下单时按买家 IP 写入省份；入账与退款在同一事务内累加地区统计。
func TestOrderProvinceAndRegionStats(t *testing.T) {
	registerMock()
	v4, err := geoip.Build(4, []geoip.Segment{{From: "203.0.113.0", To: "203.0.113.255", Region: "中国|浙江省|杭州市|电信|CN"}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "v4.xdb")
	if err := os.WriteFile(path, v4, 0o600); err != nil {
		t.Fatal(err)
	}
	a := apptest.New(t, func(c *config.Config) { c.IP2RegionV4, c.IP2RegionV6 = path, "" })
	e := &env{t: t, a: a, ctx: testutil.Ctx(t)}
	e.m = testutil.NewMerchant(t, a.Pool)
	e.ch = e.channel()

	zj := e.paid(1000) // 203.0.113.10
	if zj.Province != 33 {
		t.Fatalf("浙江 IP 的订单省份应为 33，实际 %d", zj.Province)
	}
	other := e.paid(500, func(in *trade.CreateOrderInput) { in.ClientIP = "198.51.100.1" })
	if other.Province != 0 {
		t.Fatalf("查不到归属地的订单省份应为 0，实际 %d", other.Province)
	}
	if _, err := e.refund(zj.TradeNo, 300, "RF-REGION"); err != nil {
		t.Fatal(err)
	}

	type row struct {
		province                       int16
		paidCount, refundCount         int
		paidAmount, refundAmount, prof int64
	}
	rows, err := a.Pool.Query(e.ctx, `SELECT province, paid_count, refund_count, paid_amount, refund_amount, profit
		FROM stats_region_daily WHERE merchant_id = $1 ORDER BY province`, e.m.ID)
	if err != nil {
		t.Fatal(err)
	}
	var got []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.province, &r.paidCount, &r.refundCount, &r.paidAmount, &r.refundAmount, &r.prof); err != nil {
			t.Fatal(err)
		}
		got = append(got, r)
	}
	if rows.Err() != nil {
		t.Fatal(rows.Err())
	}
	if len(got) != 2 || got[0].province != 0 || got[0].paidCount != 1 || got[0].paidAmount != 500 ||
		got[1].province != 33 || got[1].paidCount != 1 || got[1].paidAmount != 1000 || got[1].refundCount != 1 || got[1].refundAmount != 300 {
		t.Fatalf("地区统计不对：%+v", got)
	}
	// 与 stats_daily 的合计一致
	var paid, refunded int64
	if err := a.Pool.QueryRow(e.ctx, `SELECT sum(paid_amount), sum(refund_amount) FROM stats_daily WHERE merchant_id = $1`, e.m.ID).Scan(&paid, &refunded); err != nil {
		t.Fatal(err)
	}
	if paid != 1500 || refunded != 300 {
		t.Fatalf("stats_daily 合计不对：%d %d", paid, refunded)
	}
	if o := e.getOrder(zj.TradeNo); o.Province != 33 || o.Status != model.OrderRefunded {
		t.Fatalf("订单省份应保持：%+v", o)
	}
}
