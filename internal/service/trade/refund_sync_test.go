package trade_test

import (
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
)

// 修复前失败：每轮总是取创建最早的一批，查不出结果的老退款占满名额后，其它通道的退款永远得不到查询；
// 上游超时也不计入失败，任务一直显示正常。
func TestSyncRefundsRotatesAndIsolatesChannels(t *testing.T) {
	registerScripted()
	e := newEnv(t)
	o := e.paid(1000) // 先下单再建第二条通道：否则随机选路可能选到卡住的那条
	stuck := testutil.NewChannel(t, e.a.Pool, func(c *model.Channel) { c.Plugin = "nqidem" })
	idemPlugin.script(func(int32) (*channel.RefundResult, error) { return nil, errUnknown })
	var olds []string
	for i := range 8 {
		o := testutil.NewOrder(t, e.a.Pool, e.m.ID, func(o *model.Order) {
			o.ChannelID, o.Status, o.Refunded, o.MerchantAmount = stuck.ID, model.OrderPaid, 100, 1000
		})
		rf := testutil.NewRefund(t, e.a.Pool, o, 100, func(r *model.Refund) {
			r.CreatedAt = time.Now().Add(-48*time.Hour + time.Duration(i)*time.Minute)
		})
		olds = append(olds, rf.RefundNo)
	}
	e.exec(`UPDATE channels SET config = $1 WHERE id = $2`, `{"secret":"`+mockSecret+`","refund_result":"processing"}`, e.ch.ID)
	e.a.Trade.InvalidateChannels(e.ctx)
	rf, err := e.refund(o.TradeNo, 1000, "ROT-1")
	if err != nil || rf.Status != model.RefundProcessing {
		t.Fatalf("%v %+v", err, rf)
	}

	st, err := e.a.Trade.SyncRefunds(e.ctx, 0, 4)
	if err != nil || st.Checked != 4 || st.Settled != 1 || st.Failed != 3 {
		t.Fatalf("第一轮：%v %+v", err, st)
	}
	if got, _ := e.a.Trade.FindRefund(e.ctx, e.m.ID, rf.RefundNo, ""); got.Status != model.RefundSuccess {
		t.Fatalf("正常通道的退款应在第一轮就查到结果：%+v", got)
	}
	if e.balance() != 0 {
		t.Fatalf("余额 %s", e.balance())
	}
	// 其余轮次轮转；连续出错 3 次后本轮放弃这个通道
	st, err = e.a.Trade.SyncRefunds(e.ctx, 0, 100)
	if err != nil || st.Checked != 3 || st.Failed != 3 || st.Skipped != 5 {
		t.Fatalf("第二轮：%v %+v", err, st)
	}
	if st, _ = e.a.Trade.SyncRefunds(e.ctx, 0, 100); st.Checked != 3 {
		t.Fatalf("第三轮：%+v", st)
	}
	var n int
	if err := e.a.Pool.QueryRow(e.ctx, `SELECT count(*) FROM refunds WHERE refund_no = ANY($1) AND checked_at IS NOT NULL AND status = 0`, olds).Scan(&n); err != nil || n != 8 {
		t.Fatalf("8 笔都应轮到：%d %v", n, err)
	}
}

// 修复前失败：退款确认先写统计行、再等商户行；入账先锁商户行、再写同一统计行，两者并发时死锁。
// 这里占住商户行，等退款确认排队后写统计行：统计行不应被退款事务占着。
func TestRefundSucceedLocksMerchantBeforeStats(t *testing.T) {
	e := newEnv(t, func(c *model.Channel) {
		c.Mode = model.ChannelModeDirect
		c.RateBP = 9000
	})
	e.setConf(sysconf.KeyRefundFeeType, "0")
	e.exec(`UPDATE channels SET config = $1 WHERE id = $2`, `{"secret":"`+mockSecret+`","refund_result":"processing"}`, e.ch.ID)
	e.a.Trade.InvalidateChannels(e.ctx)
	e.give(1000) // 直清订单的服务费从余额扣
	o := e.paid(1000)
	start := e.balance()
	rf, err := e.refund(o.TradeNo, 1000, "LOCK-1")
	if err != nil || rf.Status != model.RefundProcessing {
		t.Fatalf("%v %+v", err, rf)
	}

	tx, err := e.a.Pool.Begin(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(e.ctx) }()
	if _, err := store.MerchantGetForUpdate(e.ctx, tx, e.m.ID); err != nil {
		t.Fatal(err)
	}
	var pid int
	if err := tx.QueryRow(e.ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := e.a.Trade.RefundSync(e.ctx, rf.RefundNo)
		done <- err
	}()
	for blocked, i := false, 0; !blocked; i++ {
		if i > 500 {
			t.Fatal("退款确认没有等待商户行：用例前提不成立")
		}
		time.Sleep(10 * time.Millisecond)
		if err := e.a.Pool.QueryRow(e.ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid)))`, pid).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
	}
	// lock_timeout 小于 deadlock_timeout（1 秒）：统计行被占着时一定在这里报错
	if _, err := tx.Exec(e.ctx, `SET LOCAL lock_timeout = '300ms'`); err != nil {
		t.Fatal(err)
	}
	if err := store.StatsAddPaidOrder(e.ctx, tx, model.DateOf(time.Now()), o); err != nil {
		t.Fatalf("退款确认在等商户行时占着统计行，会与入账死锁：%v", err)
	}
	if err := tx.Commit(e.ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got, _ := e.a.Trade.FindRefund(e.ctx, e.m.ID, rf.RefundNo, ""); got.Status != model.RefundSuccess {
		t.Fatalf("%+v", got)
	}
	if b := e.balance(); b != start+100 { // 全额退款退回服务费 1.00
		t.Fatalf("余额 %s → %s", start, b)
	}
	var cnt int
	if err := e.a.Pool.QueryRow(e.ctx, `SELECT refund_count FROM stats_daily WHERE merchant_id = $1 AND channel_id = $2`, e.m.ID, e.ch.ID).Scan(&cnt); err != nil || cnt != 1 {
		t.Fatalf("退款统计：%d %v", cnt, err)
	}
	e.verifyLedger()
}
