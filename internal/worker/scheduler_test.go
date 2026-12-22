package worker_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nodeloc/goepay/internal/cache"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
	"github.com/nodeloc/goepay/internal/worker"
)

var fastOpts = worker.Options{Tick: 10 * time.Millisecond, Refresh: 30 * time.Millisecond, LoopBackoff: 10 * time.Millisecond}

func newSched(t *testing.T, pool *pgxpool.Pool, c *cache.Cache) *worker.Scheduler {
	t.Helper()
	return worker.New(worker.Deps{Pool: pool, Cache: c}, fastOpts)
}

// start 在后台运行调度器，返回停止函数（等待 Run 返回）。
func start(t *testing.T, s *worker.Scheduler) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("Run 返回错误：%v", err)
				}
			case <-time.After(10 * time.Second):
				t.Error("调度器未能在 10 秒内停止")
			}
		})
	}
	t.Cleanup(stop)
	return stop
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("等待超时：%s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestJobRunsOnScheduleAndRecordsResult(t *testing.T) {
	pool, c := testutil.NewDB(t), testutil.NewRedis(t)
	ctx := testutil.Ctx(t)
	var okRuns, failRuns, panicRuns atomic.Int32
	s := newSched(t, pool, c)
	s.Register(worker.Job{Name: "ok_job", Title: "成功任务", Interval: time.Second, Run: func(context.Context) error { okRuns.Add(1); return nil }})
	s.Register(worker.Job{Name: "fail_job", Title: "失败任务", Interval: time.Hour, Run: func(context.Context) error { failRuns.Add(1); return errors.New("上游超时") }})
	s.Register(worker.Job{Name: "panic_job", Title: "崩溃任务", Interval: time.Hour, Run: func(context.Context) error { panicRuns.Add(1); panic("空指针") }})
	stop := start(t, s)

	// 首次（next_run_at 为空）立即运行；1 秒间隔的任务会再跑第二次
	waitFor(t, "ok_job 运行两次", func() bool { return okRuns.Load() >= 2 })
	waitFor(t, "fail_job 与 panic_job 各运行一次", func() bool { return failRuns.Load() >= 1 && panicRuns.Load() >= 1 })
	stop()

	if failRuns.Load() != 1 || panicRuns.Load() != 1 {
		t.Fatalf("间隔 1 小时的任务只应运行一次：fail=%d panic=%d", failRuns.Load(), panicRuns.Load())
	}
	j, err := store.JobGet(ctx, pool, "ok_job")
	if err != nil || j.Title != "成功任务" || j.IntervalSeconds != 1 || j.LastStatus != model.JobSuccess || j.LastRunAt == nil || j.NextRunAt == nil || j.LastError != "" {
		t.Fatalf("%+v %v", j, err)
	}
	j, _ = store.JobGet(ctx, pool, "fail_job")
	if j.LastStatus != model.JobFailed || j.LastError != "上游超时" {
		t.Fatalf("失败任务应记录错误：%+v", j)
	}
	j, _ = store.JobGet(ctx, pool, "panic_job")
	if j.LastStatus != model.JobFailed || !strings.Contains(j.LastError, "panic: 空指针") {
		t.Fatalf("panic 应被捕获并记为失败：%+v", j)
	}
}

func TestDisabledJobAndTrigger(t *testing.T) {
	pool, c := testutil.NewDB(t), testutil.NewRedis(t)
	ctx := testutil.Ctx(t)
	var runs atomic.Int32
	// 预先登记并禁用（模拟后台关闭了该任务）
	_ = store.JobEnsure(ctx, pool, "cleanup", "清理", 3600)
	_, _ = store.JobSetEnabled(ctx, pool, "cleanup", false)

	s := newSched(t, pool, c)
	s.Register(worker.Job{Name: "cleanup", Title: "数据清理", Interval: time.Hour, Run: func(context.Context) error { runs.Add(1); return nil }})
	start(t, s)

	time.Sleep(150 * time.Millisecond)
	if runs.Load() != 0 {
		t.Fatal("被禁用的任务不应运行")
	}
	if j, _ := store.JobGet(ctx, pool, "cleanup"); j.Enabled || j.Title != "数据清理" {
		t.Fatalf("重新登记只同步标题、不应改动开关：%+v", j)
	}
	// 后台启用：下个刷新周期生效（首次运行）
	_, _ = store.JobSetEnabled(ctx, pool, "cleanup", true)
	waitFor(t, "启用后运行", func() bool { return runs.Load() == 1 })
	time.Sleep(100 * time.Millisecond)
	if runs.Load() != 1 {
		t.Fatalf("间隔 1 小时内不应再次运行：%d", runs.Load())
	}
	// 「立即运行」：JobTrigger + 唤醒广播
	_, _ = store.JobTrigger(ctx, pool, "cleanup")
	_ = c.Publish(ctx, cache.ChanJobWake, "cleanup")
	waitFor(t, "触发后立即运行", func() bool { return runs.Load() == 2 })
}

// 多个 worker 实例：每个周期只有一个实例执行。
func TestSingleExecutionAcrossInstances(t *testing.T) {
	pool, c := testutil.NewDB(t), testutil.NewRedis(t)
	var runs, concurrent, maxConcurrent atomic.Int32
	run := func(context.Context) error {
		n := concurrent.Add(1)
		for {
			m := maxConcurrent.Load()
			if n <= m || maxConcurrent.CompareAndSwap(m, n) {
				break
			}
		}
		runs.Add(1)
		time.Sleep(80 * time.Millisecond)
		concurrent.Add(-1)
		return nil
	}
	for i := 0; i < 4; i++ {
		s := newSched(t, pool, c)
		s.Register(worker.Job{Name: "settle_auto", Title: "自动结算", Interval: time.Hour, Run: run})
		start(t, s)
	}
	waitFor(t, "任务运行", func() bool { return runs.Load() >= 1 })
	time.Sleep(300 * time.Millisecond)
	if runs.Load() != 1 || maxConcurrent.Load() != 1 {
		t.Fatalf("4 个实例应只执行一次：runs=%d maxConcurrent=%d", runs.Load(), maxConcurrent.Load())
	}
}

// 上一轮还没结束时到期：不重入。
func TestNoOverlapWhenRunExceedsInterval(t *testing.T) {
	pool, c := testutil.NewDB(t), testutil.NewRedis(t)
	var concurrent, maxConcurrent, runs atomic.Int32
	run := func(ctx context.Context) error {
		n := concurrent.Add(1)
		if n > maxConcurrent.Load() {
			maxConcurrent.Store(n)
		}
		runs.Add(1)
		select {
		case <-time.After(1500 * time.Millisecond): // 超过 1 秒的间隔
		case <-ctx.Done():
		}
		concurrent.Add(-1)
		return nil
	}
	for i := 0; i < 2; i++ {
		s := newSched(t, pool, c)
		s.Register(worker.Job{Name: "slow", Title: "慢任务", Interval: time.Second, Run: run})
		start(t, s)
	}
	waitFor(t, "至少运行两轮", func() bool { return runs.Load() >= 2 })
	if maxConcurrent.Load() != 1 {
		t.Fatalf("慢任务不应重入：maxConcurrent=%d", maxConcurrent.Load())
	}
}

func TestWorksWithoutRedis(t *testing.T) {
	pool := testutil.NewDB(t)
	var runs atomic.Int32
	for i := 0; i < 3; i++ {
		s := newSched(t, pool, nil)
		s.Register(worker.Job{Name: "pg_only", Title: "仅 PG 认领", Interval: time.Hour, Run: func(context.Context) error { runs.Add(1); return nil }})
		start(t, s)
	}
	waitFor(t, "运行", func() bool { return runs.Load() >= 1 })
	time.Sleep(200 * time.Millisecond)
	if runs.Load() != 1 {
		t.Fatalf("没有 Redis 时仍应每周期只执行一次：%d", runs.Load())
	}

	// Redis 故障（而不是未配置）：降级为仅 PG 认领，任务照常运行
	c, mr := testutil.NewMiniRedis(t)
	mr.Close()
	var runs2 atomic.Int32
	s := newSched(t, pool, c)
	s.Register(worker.Job{Name: "redis_down", Title: "Redis 故障", Interval: time.Hour, Run: func(context.Context) error { runs2.Add(1); return nil }})
	start(t, s)
	waitFor(t, "Redis 故障时仍运行", func() bool { return runs2.Load() == 1 })
}

func TestJobTimeoutAndGracefulShutdown(t *testing.T) {
	pool, c := testutil.NewDB(t), testutil.NewRedis(t)
	ctx := testutil.Ctx(t)
	started := make(chan struct{})
	var cancelled atomic.Bool
	s := newSched(t, pool, c)
	s.Register(worker.Job{Name: "timeout_job", Title: "超时任务", Interval: time.Hour, Timeout: 50 * time.Millisecond, Run: func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}})
	s.Register(worker.Job{Name: "long_job", Title: "长任务", Interval: time.Hour, Run: func(ctx context.Context) error {
		close(started)
		<-ctx.Done() // 关停时收到取消
		cancelled.Store(true)
		time.Sleep(50 * time.Millisecond) // 收尾
		return ctx.Err()
	}})
	stop := start(t, s)
	<-started
	waitFor(t, "超时任务写回结果", func() bool {
		j, err := store.JobGet(ctx, pool, "timeout_job")
		return err == nil && j.LastStatus == model.JobFailed
	})
	stop() // Run 必须等长任务收尾后才返回
	if !cancelled.Load() {
		t.Fatal("关停时任务应收到取消信号")
	}
	j, _ := store.JobGet(ctx, pool, "long_job")
	if j.LastStatus != model.JobFailed || j.LastRunAt == nil {
		t.Fatalf("关停后仍应写回结果：%+v", j)
	}
	if err := s.Run(context.Background()); err == nil {
		t.Fatal("调度器不能重复启动")
	}
}

func TestLoopRestartsAndStops(t *testing.T) {
	pool, c := testutil.NewDB(t), testutil.NewRedis(t)
	var starts atomic.Int32
	var stopped atomic.Bool
	s := newSched(t, pool, c)
	s.RegisterLoop(worker.Loop{Name: "notify", Title: "商户回调投递", Run: func(ctx context.Context) error {
		switch starts.Add(1) {
		case 1:
			return errors.New("数据库闪断")
		case 2:
			panic("意外 panic")
		}
		<-ctx.Done()
		stopped.Store(true)
		return nil
	}})
	stop := start(t, s)
	waitFor(t, "循环在出错与 panic 后被重启", func() bool { return starts.Load() >= 3 })
	stop()
	if !stopped.Load() {
		t.Fatal("关停时循环应收到取消并正常退出")
	}
	if n := starts.Load(); n != 3 {
		t.Fatalf("稳定运行后不应再重启：%d", n)
	}
}

func TestSingletonLoopRunsOnOneInstance(t *testing.T) {
	pool, c := testutil.NewDB(t), testutil.NewRedis(t)
	var active, maxActive, leader atomic.Int32
	leader.Store(-1)
	var stops []func()
	for i := 0; i < 3; i++ {
		id := int32(i)
		s := newSched(t, pool, c)
		s.RegisterLoop(worker.Loop{Name: "leader_only", Title: "单例循环", Singleton: true, Run: func(ctx context.Context) error {
			n := active.Add(1)
			if n > maxActive.Load() {
				maxActive.Store(n)
			}
			leader.Store(id)
			<-ctx.Done()
			leader.CompareAndSwap(id, -1)
			active.Add(-1)
			return nil
		}})
		stops = append(stops, start(t, s))
	}
	waitFor(t, "有实例成为主", func() bool { return leader.Load() >= 0 })
	time.Sleep(150 * time.Millisecond)
	if maxActive.Load() != 1 || active.Load() != 1 {
		t.Fatalf("单例循环同一时刻只应在一个实例上运行：active=%d max=%d", active.Load(), maxActive.Load())
	}
	// 主实例退出（释放锁）后，其它实例接管
	first := leader.Load()
	stops[first]()
	waitFor(t, "其它实例接管", func() bool { l := leader.Load(); return l >= 0 && l != first })
	if maxActive.Load() != 1 {
		t.Fatalf("接管过程中也不应出现两个实例同时运行：%d", maxActive.Load())
	}
}

func TestRegisterValidationAndRunNow(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)
	s := newSched(t, pool, nil)
	noop := func(context.Context) error { return nil }
	s.Register(worker.Job{Name: "b_job", Title: "B", Interval: time.Minute, Run: noop})
	s.Register(worker.Job{Name: "a_job", Title: "A", Interval: time.Minute, Run: func(context.Context) error { return errors.New("boom") }})
	s.RegisterLoop(worker.Loop{Name: "a_loop", Run: noop})
	if js := s.Jobs(); len(js) != 2 || js[0].Name != "a_job" || js[0].Timeout != 10*time.Minute {
		t.Fatalf("%+v", js)
	}
	if ls := s.Loops(); len(ls) != 1 || ls[0].Name != "a_loop" {
		t.Fatalf("%+v", ls)
	}
	for name, fn := range map[string]func(){
		"重名任务":    func() { s.Register(worker.Job{Name: "a_job", Interval: time.Minute, Run: noop}) },
		"缺少 Run":  func() { s.Register(worker.Job{Name: "x", Interval: time.Minute}) },
		"间隔过短":    func() { s.Register(worker.Job{Name: "y", Interval: time.Millisecond, Run: noop}) },
		"与循环重名":   func() { s.Register(worker.Job{Name: "a_loop", Interval: time.Minute, Run: noop}) },
		"重名循环":    func() { s.RegisterLoop(worker.Loop{Name: "a_loop", Run: noop}) },
		"循环与任务重名": func() { s.RegisterLoop(worker.Loop{Name: "a_job", Run: noop}) },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s 应 panic", name)
				}
			}()
			fn()
		}()
	}

	// RunNow：同步执行并写回结果
	if err := s.RunNow(ctx, "b_job"); err != nil {
		t.Fatal(err)
	}
	if j, err := store.JobGet(ctx, pool, "b_job"); err != nil || j.LastStatus != model.JobSuccess {
		t.Fatalf("%+v %v", j, err)
	}
	if err := s.RunNow(ctx, "a_job"); err == nil || err.Error() != "boom" {
		t.Fatalf("RunNow 应返回任务错误：%v", err)
	}
	if j, _ := store.JobGet(ctx, pool, "a_job"); j.LastStatus != model.JobFailed || j.LastError != "boom" {
		t.Fatalf("%+v", j)
	}
	if err := s.RunNow(ctx, "nope"); err == nil {
		t.Fatal("不存在的任务")
	}
}

// 本机时钟比数据库快（多台 worker 之间有时钟偏差）：任务仍按数据库时钟到期，不会被提前认领执行。
// 修复前 JobClaim 用调用方传入的本机时间判断到期，这里的任务会被提前运行。
func TestSchedulerUsesDatabaseClock(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)
	skewed := func() time.Time { return time.Now().Add(time.Hour) }
	s := worker.New(worker.Deps{Pool: pool, Now: skewed}, fastOpts)
	var runs atomic.Int32
	s.Register(worker.Job{Name: "skew_job", Title: "时钟偏差", Interval: time.Minute, Run: func(context.Context) error {
		runs.Add(1)
		return nil
	}})
	if err := store.JobEnsure(ctx, pool, "skew_job", "时钟偏差", 60); err != nil {
		t.Fatal(err)
	}
	// 按数据库时钟 10 分钟后才到期
	if _, err := pool.Exec(ctx, `UPDATE jobs SET next_run_at = now() + interval '10 minutes' WHERE name = 'skew_job'`); err != nil {
		t.Fatal(err)
	}
	stop := start(t, s)
	time.Sleep(300 * time.Millisecond)
	if n := runs.Load(); n != 0 {
		t.Fatalf("按数据库时钟尚未到期，不应运行（运行了 %d 次）", n)
	}
	// 数据库时钟到期后照常运行
	if _, err := store.JobTrigger(ctx, pool, "skew_job"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "到期后运行", func() bool { return runs.Load() == 1 })
	stop()
	j, err := store.JobGet(ctx, pool, "skew_job")
	if err != nil || j.NextRunAt == nil || time.Until(*j.NextRunAt) > 2*time.Minute {
		t.Fatalf("下次运行时间应按数据库时钟推进一个间隔：%+v %v", j, err)
	}
}

// 本机时钟比数据库慢：按数据库时钟已到期的任务照常运行，不会等本机时钟追上来。
func TestSchedulerSlowLocalClock(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)
	slow := func() time.Time { return time.Now().Add(-time.Hour) }
	s := worker.New(worker.Deps{Pool: pool, Now: slow}, fastOpts)
	var runs atomic.Int32
	s.Register(worker.Job{Name: "slow_clock_job", Title: "本机时钟慢", Interval: time.Hour, Run: func(context.Context) error {
		runs.Add(1)
		return nil
	}})
	if err := store.JobEnsure(ctx, pool, "slow_clock_job", "本机时钟慢", 3600); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE jobs SET next_run_at = now() - interval '1 second' WHERE name = 'slow_clock_job'`); err != nil {
		t.Fatal(err)
	}
	start(t, s)
	waitFor(t, "按数据库时钟到期的任务应运行", func() bool { return runs.Load() == 1 })
}

// 上一个进程异常退出后留下的锁：记下原因并很快重试，锁过期后恢复运行，而不是等到下一个周期。
func TestStaleJobLockIsVisibleAndRetriedSoon(t *testing.T) {
	pool := testutil.NewDB(t)
	c, mr := testutil.NewMiniRedis(t)
	ctx := testutil.Ctx(t)
	if _, err := c.TryLock(ctx, "job:j", 30*time.Second); err != nil {
		t.Fatal(err)
	}
	opts := fastOpts
	opts.LockTTL = 300 * time.Millisecond
	s := worker.New(worker.Deps{Pool: pool, Cache: c}, opts)
	var runs atomic.Int32
	s.Register(worker.Job{Name: "j", Title: "任务", Interval: time.Hour, Run: func(context.Context) error { runs.Add(1); return nil }})
	start(t, s)
	waitFor(t, "冲突写入任务状态", func() bool {
		j, err := store.JobGet(ctx, pool, "j")
		return err == nil && strings.Contains(j.LastError, "上一轮仍在运行") && j.NextRunAt != nil && time.Until(*j.NextRunAt) < time.Minute
	})
	if runs.Load() != 0 {
		t.Fatal("锁未释放时不应运行")
	}
	mr.FastForward(31 * time.Second)
	waitFor(t, "锁过期后重试成功", func() bool {
		j, err := store.JobGet(ctx, pool, "j")
		return err == nil && runs.Load() == 1 && j.LastStatus == model.JobSuccess && j.LastError == ""
	})
}

// 锁的有效期很短，但运行期间一直续期；锁丢失时中止运行，避免与别的实例重叠。
func TestJobLockRenewedAndLossAborts(t *testing.T) {
	pool := testutil.NewDB(t)
	c, mr := testutil.NewMiniRedis(t)
	ctx := testutil.Ctx(t)
	opts := fastOpts
	opts.LockTTL = 600 * time.Millisecond
	s := worker.New(worker.Deps{Pool: pool, Cache: c}, opts)
	started := make(chan struct{})
	s.Register(worker.Job{Name: "j", Title: "任务", Interval: time.Hour, Run: func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}})
	start(t, s)
	<-started
	key := c.Key("lock:job:j")
	for i := 0; i < 4; i++ { // 累计推进超过一个有效期：没有续期的话锁已经没了
		mr.FastForward(300 * time.Millisecond)
		waitFor(t, "续期", func() bool { return mr.TTL(key) > 500*time.Millisecond })
	}
	if err := mr.Set(key, "别的实例"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "锁丢失后中止", func() bool {
		j, err := store.JobGet(ctx, pool, "j")
		return err == nil && j.LastStatus == model.JobFailed && strings.Contains(j.LastError, "运行锁已丢失")
	})
	if v, _ := mr.Get(key); v != "别的实例" {
		t.Fatalf("不应删除别人的锁：%q", v)
	}
}
