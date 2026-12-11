package store_test

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
)

func TestNotifyTaskLifecycle(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)
	m := testutil.NewMerchant(t, pool)
	o := testutil.NewPaidOrder(t, pool, m.ID)
	now := time.Now().Truncate(time.Millisecond)

	// 每个订单只有一个任务
	if ok, err := store.NotifyTaskInsert(ctx, pool, o.TradeNo, m.ID, time.Time{}); err != nil || !ok {
		t.Fatalf("首次插入：%v %v", ok, err)
	}
	if ok, err := store.NotifyTaskInsert(ctx, pool, o.TradeNo, m.ID, time.Time{}); err != nil || ok {
		t.Fatalf("重复插入应返回 false：%v %v", ok, err)
	}
	task, err := store.NotifyTaskGetByTradeNo(ctx, pool, o.TradeNo)
	if err != nil || task.Status != model.NotifyPending || task.Attempts != 0 || task.MerchantID != m.ID || task.LastAt != nil {
		t.Fatalf("%+v %v", task, err)
	}
	if _, err := store.NotifyTaskGetByTradeNo(ctx, pool, "nope"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("%v", err)
	}

	// 领取：next_at 被推迟到租约到期，租约内不可重复领取
	lease := 30 * time.Second
	due, err := store.NotifyTasksClaimDue(ctx, pool, now.Add(time.Second), 10, lease)
	if err != nil || len(due) != 1 || due[0].ID != task.ID || !due[0].NextAt.Equal(now.Add(time.Second).Add(lease)) {
		t.Fatalf("%+v %v", due, err)
	}
	if again, _ := store.NotifyTasksClaimDue(ctx, pool, now.Add(2*time.Second), 10, lease); len(again) != 0 {
		t.Fatal("租约内不应被重复领取")
	}
	// worker 崩溃：租约到期后可重新领取
	if again, _ := store.NotifyTasksClaimDue(ctx, pool, now.Add(time.Minute), 10, lease); len(again) != 1 {
		t.Fatal("租约到期后应可重新领取")
	}

	// 失败 → 重试
	next := now.Add(time.Minute)
	if hit, err := store.NotifyTaskRetry(ctx, pool, task.ID, now, 500, strings.Repeat("超时", 400), next); err != nil || !hit {
		t.Fatalf("hit=%v err=%v", hit, err)
	}
	task, _ = store.NotifyTaskGet(ctx, pool, task.ID)
	if task.Status != model.NotifyPending || task.Attempts != 1 || task.LastCode != 500 || !task.NextAt.Equal(next) ||
		task.LastAt == nil || len([]rune(task.LastError)) != 500 {
		t.Fatalf("%+v", task)
	}
	if early, _ := store.NotifyTasksClaimDue(ctx, pool, now.Add(30*time.Second), 10, lease); len(early) != 0 {
		t.Fatal("未到重试时间不应领取")
	}
	// 成功
	if hit, _ := store.NotifyTaskSuccess(ctx, pool, task.ID, now.Add(time.Minute), 200); !hit {
		t.Fatal("应命中")
	}
	task, _ = store.NotifyTaskGet(ctx, pool, task.ID)
	if task.Status != model.NotifySuccess || task.Attempts != 2 || task.LastCode != 200 || task.LastError != "" {
		t.Fatalf("%+v", task)
	}
	// 已结束的任务：再写结果不命中、不会被领取
	if hit, _ := store.NotifyTaskRetry(ctx, pool, task.ID, now, 500, "x", next); hit {
		t.Fatal("已成功的任务不应再被改写")
	}
	if hit, _ := store.NotifyTaskAbandon(ctx, pool, task.ID, now, 500, "x"); hit {
		t.Fatal("已成功的任务不应被放弃")
	}
	if due, _ := store.NotifyTasksClaimDue(ctx, pool, now.Add(24*time.Hour), 10, lease); len(due) != 0 {
		t.Fatal("已成功的任务不应被领取")
	}

	// 手动重发：重新置为待投递，保留累计次数
	if hit, _ := store.NotifyTaskReset(ctx, pool, o.TradeNo, now); !hit {
		t.Fatal("重发应命中")
	}
	task, _ = store.NotifyTaskGet(ctx, pool, task.ID)
	if task.Status != model.NotifyPending || task.Attempts != 2 || !task.NextAt.Equal(now) {
		t.Fatalf("%+v", task)
	}
	if hit, _ := store.NotifyTaskReset(ctx, pool, "nope", now); hit {
		t.Fatal("不存在的任务不应命中")
	}
	// 放弃
	if hit, _ := store.NotifyTaskAbandon(ctx, pool, task.ID, now, 0, "连接被拒绝"); !hit {
		t.Fatal("应命中")
	}
	task, _ = store.NotifyTaskGet(ctx, pool, task.ID)
	if task.Status != model.NotifyAbandoned || task.Attempts != 3 || task.LastError != "连接被拒绝" {
		t.Fatalf("%+v", task)
	}

	// 列表
	o2 := testutil.NewPaidOrder(t, pool, m.ID)
	_, _ = store.NotifyTaskInsert(ctx, pool, o2.TradeNo, m.ID, now.Add(time.Hour))
	items, total, err := store.NotifyTaskList(ctx, pool, store.NotifyTaskFilter{MerchantID: m.ID}, store.Page{})
	if err != nil || total != 2 || items[0].TradeNo != o2.TradeNo {
		t.Fatalf("按 id 倒序：%d %v", total, err)
	}
	_, total, _ = store.NotifyTaskList(ctx, pool, store.NotifyTaskFilter{Status: ptr(int16(model.NotifyAbandoned))}, store.Page{})
	if total != 1 {
		t.Fatalf("按状态：%d", total)
	}
	_, total, _ = store.NotifyTaskList(ctx, pool, store.NotifyTaskFilter{TradeNo: o2.TradeNo, Created: store.TimeRange{From: time.Now().Add(-time.Minute)}}, store.Page{})
	if total != 1 {
		t.Fatalf("按订单号+时间：%d", total)
	}
	// 清理：只删已结束的
	n, err := store.NotifyTasksDeleteBefore(ctx, pool, time.Now().Add(time.Minute))
	if err != nil || n != 1 {
		t.Fatalf("应只清理已放弃的那条：%d %v", n, err)
	}
	if _, err := store.NotifyTaskGetByTradeNo(ctx, pool, o2.TradeNo); err != nil {
		t.Fatalf("待投递的任务不应被清理：%v", err)
	}
}

// 多个 worker（各自的事务）并发领取：每个任务恰好被领取一次，且不会互相阻塞等待。
func TestNotifyTasksClaimDueConcurrent(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)
	m := testutil.NewMerchant(t, pool)
	now := time.Now()

	const tasks = 40
	for i := 0; i < tasks; i++ {
		o := testutil.NewPaidOrder(t, pool, m.ID)
		// next_at 各不相同，验证按到期时间先后领取
		if _, err := store.NotifyTaskInsert(ctx, pool, o.TradeNo, m.ID, now.Add(-time.Duration(tasks-i)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	// 未到期的任务不参与
	future := testutil.NewPaidOrder(t, pool, m.ID)
	_, _ = store.NotifyTaskInsert(ctx, pool, future.TradeNo, m.ID, now.Add(time.Hour))

	// 两个事务同时持有各自领取到的行锁：第二个事务必须跳过第一个锁住的行，而不是等待
	tx1, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx1.Rollback(ctx)
	first, err := store.NotifyTasksClaimDue(ctx, tx1, now, 5, time.Minute)
	if err != nil || len(first) != 5 {
		t.Fatalf("%d %v", len(first), err)
	}
	tx2, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx2.Rollback(ctx)
	secondCh := make(chan []model.NotifyTask, 1)
	go func() {
		s, err := store.NotifyTasksClaimDue(ctx, tx2, now, 5, time.Minute)
		if err != nil {
			t.Errorf("tx2 领取失败：%v", err)
		}
		secondCh <- s
	}()
	var second []model.NotifyTask
	select {
	case second = <-secondCh:
	case <-time.After(3 * time.Second):
		t.Fatal("第二个事务被第一个事务的行锁阻塞了（应 SKIP LOCKED）")
	}
	if len(second) != 5 {
		t.Fatalf("第二个事务应领取到另外 5 个：%d", len(second))
	}
	claimed := map[int64]int{}
	for _, tk := range append(first, second...) {
		claimed[tk.ID]++
	}
	if len(claimed) != 10 {
		t.Fatalf("两个并发事务领取到了重复任务：%v", claimed)
	}
	if err := tx1.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := tx2.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	// 8 个 worker 把剩余任务抢完：总数正确、无重复
	var mu sync.Mutex
	var wg sync.WaitGroup
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				var got []model.NotifyTask
				err := db.InTx(ctx, pool, func(tx pgx.Tx) error {
					var err error
					got, err = store.NotifyTasksClaimDue(ctx, tx, now, 3, time.Minute)
					return err
				})
				if err != nil {
					t.Errorf("领取失败：%v", err)
					return
				}
				if len(got) == 0 {
					return
				}
				mu.Lock()
				for _, tk := range got {
					claimed[tk.ID]++
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if len(claimed) != tasks {
		t.Fatalf("应领取 %d 个任务，实际 %d", tasks, len(claimed))
	}
	for id, n := range claimed {
		if n != 1 {
			t.Errorf("任务 %d 被领取了 %d 次", id, n)
		}
	}
	if ft, _ := store.NotifyTaskGetByTradeNo(ctx, pool, future.TradeNo); !ft.NextAt.After(now.Add(30 * time.Minute)) {
		t.Fatal("未到期的任务不应被领取或改动")
	}
}
