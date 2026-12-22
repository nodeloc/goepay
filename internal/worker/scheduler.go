// Package worker 是后台任务调度框架：周期任务（Job）与常驻循环（Loop）。
//
// 周期任务：
//   - 任务在代码里注册（Register），开关、间隔与运行结果存 jobs 表，后台可改；
//   - 每次运行先在 PostgreSQL 里原子认领（store.JobClaim：推进 next_run_at），再取 Redis 锁防止上一轮尚未结束时重入，
//     因此多个 worker 实例同时运行时每个周期只有一个实例执行；Redis 不可用时仅靠 PG 认领（仍然每周期一次，只是失去长任务防重入）；
//   - 运行结果（耗时、成功/失败、错误信息）写回 jobs 表；任务 panic 会被捕获并记为失败（任务自己启动的 goroutine 要用 safego 包住）；
//   - 后台「立即运行」= store.JobTrigger + 向 cache.ChanJobWake 发布任务名。
//
// 常驻循环（如商户回调投递）：Run 应一直阻塞到 ctx 取消；异常返回或 panic 后按退避自动重启。
// Singleton 为 true 的循环同一时刻只在一个实例上运行（Redis 锁 + 续期）。
//
// 注册方式：各任务文件在 init 里调用 AddRegistrar，装配时由 RegisterAll 统一注册（见 registry.go），
// 新增任务不需要改动本文件。
package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nodeloc/goepay/internal/cache"
	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/metrics"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/safego"
	"github.com/nodeloc/goepay/internal/store"
)

// Job 是一个周期任务。
type Job struct {
	Name     string        // 唯一标识（jobs.name），如 order_expire
	Title    string        // 中文名，显示在后台
	Interval time.Duration // 默认运行间隔（首次登记时写入 jobs 表，之后以表中为准）
	Timeout  time.Duration // 单次运行超时，默认 10 分钟
	Run      func(ctx context.Context) error
}

// Loop 是一个常驻循环任务。
type Loop struct {
	Name      string
	Title     string
	Singleton bool // true：全局只在一个实例上运行
	Run       func(ctx context.Context) error
}

// Deps 是调度器依赖。Cache 可为 nil（单实例部署，不做分布式锁与唤醒）。
type Deps struct {
	Pool   *pgxpool.Pool
	Cache  *cache.Cache
	Logger *slog.Logger
	Now    func() time.Time
}

// Options 是调度参数；零值使用默认。
type Options struct {
	Tick        time.Duration // 调度循环的轮询间隔，默认 1 秒
	Refresh     time.Duration // 重新读取 jobs 表（开关/间隔/下次运行时间）的间隔，默认 5 秒
	LockTTL     time.Duration // 任务与单例循环的 Redis 锁有效期，运行期间自动续期，默认 30 秒
	LoopBackoff time.Duration // 常驻循环异常退出后的初始重启间隔，默认 1 秒（指数退避，上限 1 分钟）
}

// Scheduler 是任务调度器。
type Scheduler struct {
	d    Deps
	opts Options

	mu      sync.Mutex
	jobs    map[string]Job
	loops   map[string]Loop
	running map[string]bool      // 本进程内正在运行的任务
	state   map[string]model.Job // jobs 表的本地快照
	skew    time.Duration        // 数据库时钟 − 本机时钟（refresh 时测得），dispatch 用它判断是否到期
	started bool

	heartbeat atomic.Int64 // 调度循环最近一次运转的时间（UnixNano），供 Alive 判断进程是否卡死

	wg sync.WaitGroup
}

var (
	mJobRuns = metrics.NewCounter("goepay_worker_job_runs_total",
		"后台周期任务的执行次数（result: ok / error / skipped，skipped 表示上一轮的锁未释放而推迟）。", "job", "result")
	mJobDuration = metrics.NewHistogram("goepay_worker_job_duration_seconds",
		"后台周期任务单次执行耗时（秒）。", []float64{0.01, 0.05, 0.1, 0.5, 1, 5, 10, 30, 60, 300, 600}, "job")
	mLoopRestarts = metrics.NewCounter("goepay_worker_loop_restarts_total",
		"常驻循环异常退出后被重启的次数。", "loop")
)

// Alive 报告调度循环在 maxAge 内是否运转过（尚未启动时为 false）。用于 worker 的 /livez。
func (s *Scheduler) Alive(maxAge time.Duration) bool {
	ns := s.heartbeat.Load()
	return ns != 0 && time.Since(time.Unix(0, ns)) <= maxAge
}

// New 创建调度器。
func New(d Deps, opts Options) *Scheduler {
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if opts.Tick <= 0 {
		opts.Tick = time.Second
	}
	if opts.Refresh <= 0 {
		opts.Refresh = 5 * time.Second
	}
	if opts.LockTTL <= 0 {
		opts.LockTTL = defaultLockTTL
	}
	if opts.LoopBackoff <= 0 {
		opts.LoopBackoff = time.Second
	}
	return &Scheduler{
		d: d, opts: opts,
		jobs: map[string]Job{}, loops: map[string]Loop{}, running: map[string]bool{}, state: map[string]model.Job{},
	}
}

// Register 注册周期任务；重名或定义不完整会 panic（属于编程错误）。必须在 Run 之前调用。
func (s *Scheduler) Register(j Job) {
	if j.Name == "" || j.Run == nil || j.Interval < time.Second {
		panic(fmt.Sprintf("worker: 任务定义不完整：%+v", j.Name))
	}
	if j.Timeout <= 0 {
		j.Timeout = 10 * time.Minute
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started {
		panic("worker: 调度器启动后不能再注册任务")
	}
	if _, dup := s.jobs[j.Name]; dup {
		panic("worker: 重复的任务 " + j.Name)
	}
	if _, dup := s.loops[j.Name]; dup {
		panic("worker: 任务名与常驻循环重名 " + j.Name)
	}
	s.jobs[j.Name] = j
}

// RegisterLoop 注册常驻循环；规则同 Register。
func (s *Scheduler) RegisterLoop(l Loop) {
	if l.Name == "" || l.Run == nil {
		panic("worker: 常驻循环定义不完整")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started {
		panic("worker: 调度器启动后不能再注册任务")
	}
	if _, dup := s.loops[l.Name]; dup {
		panic("worker: 重复的常驻循环 " + l.Name)
	}
	if _, dup := s.jobs[l.Name]; dup {
		panic("worker: 常驻循环与任务重名 " + l.Name)
	}
	s.loops[l.Name] = l
}

// Jobs 返回已注册的周期任务（按名称排序）。
func (s *Scheduler) Jobs() []Job {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Job, 0, len(s.jobs))
	for _, j := range s.jobs {
		out = append(out, j)
	}
	sort.Slice(out, func(i, k int) bool { return out[i].Name < out[k].Name })
	return out
}

// Loops 返回已注册的常驻循环（按名称排序）。
func (s *Scheduler) Loops() []Loop {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Loop, 0, len(s.loops))
	for _, l := range s.loops {
		out = append(out, l)
	}
	sort.Slice(out, func(i, k int) bool { return out[i].Name < out[k].Name })
	return out
}

// Run 启动调度并阻塞，直到 ctx 取消；返回前等待所有正在运行的任务与循环结束（它们会收到取消信号）。
func (s *Scheduler) Run(ctx context.Context) error {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return errors.New("worker: 调度器已启动")
	}
	s.started = true
	jobs := make([]Job, 0, len(s.jobs))
	for _, j := range s.jobs {
		jobs = append(jobs, j)
	}
	loops := make([]Loop, 0, len(s.loops))
	for _, l := range s.loops {
		loops = append(loops, l)
	}
	s.mu.Unlock()

	for _, j := range jobs {
		if err := store.JobEnsure(ctx, s.d.Pool, j.Name, j.Title, int(j.Interval/time.Second)); err != nil {
			// 启动途中收到退出信号属于正常关闭，不算错误
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("worker: 登记任务 %s 失败：%w", j.Name, err)
		}
	}
	s.refresh(ctx)

	wake := make(chan struct{}, 1)
	if s.d.Cache != nil {
		stop := s.d.Cache.Subscribe(ctx, cache.ChanJobWake, func(string) {
			select {
			case wake <- struct{}{}:
			default:
			}
		})
		defer stop()
	}

	for _, l := range loops {
		s.wg.Add(1)
		safego.Go(s.d.Logger, "worker: 常驻循环 "+l.Name, func() { s.superviseLoop(ctx, l) })
	}
	s.d.Logger.InfoContext(ctx, "worker: 调度器已启动", "jobs", len(jobs), "loops", len(loops))

	ticker := time.NewTicker(s.opts.Tick)
	defer ticker.Stop()
	lastRefresh := time.Now()
	s.heartbeat.Store(time.Now().UnixNano())
	defer s.heartbeat.Store(0)
	for {
		select {
		case <-ctx.Done():
			s.wg.Wait()
			s.d.Logger.InfoContext(ctx, "worker: 调度器已停止")
			return nil
		case <-wake:
			s.refresh(ctx)
			lastRefresh = time.Now()
		case <-ticker.C:
			if time.Since(lastRefresh) >= s.opts.Refresh {
				s.refresh(ctx)
				lastRefresh = time.Now()
			}
		}
		s.dispatch(ctx)
		s.heartbeat.Store(time.Now().UnixNano())
	}
}

// refresh 把 jobs 表读入本地快照。失败时沿用旧快照。
func (s *Scheduler) refresh(ctx context.Context) {
	rows, err := store.JobList(ctx, s.d.Pool)
	if err != nil {
		if ctx.Err() == nil {
			s.d.Logger.WarnContext(ctx, "worker: 读取任务状态失败", "err", err)
		}
		return
	}
	next := make(map[string]model.Job, len(rows))
	for _, r := range rows {
		next[r.Name] = r
	}
	// 测一下数据库与本机的时钟差：next_run_at 是按数据库时钟算的，本机时钟慢时不至于迟迟不去认领
	var dbNow time.Time
	t0 := s.d.Now()
	skewOK := s.d.Pool.QueryRow(ctx, `SELECT now()`).Scan(&dbNow) == nil
	s.mu.Lock()
	s.state = next
	if skewOK {
		s.skew = dbNow.Sub(t0)
	}
	s.mu.Unlock()
}

// dispatch 找出到期的任务并各自启动一个 goroutine 去认领、运行。
func (s *Scheduler) dispatch(ctx context.Context) {
	var due []Job
	s.mu.Lock()
	now := s.d.Now().Add(s.skew)
	for name, j := range s.jobs {
		st, ok := s.state[name]
		if !ok || !st.Enabled || s.running[name] {
			continue
		}
		if st.NextRunAt != nil && st.NextRunAt.After(now) {
			continue
		}
		s.running[name] = true
		due = append(due, j)
	}
	s.mu.Unlock()

	for _, j := range due {
		s.wg.Add(1)
		safego.Go(s.d.Logger, "worker: 任务 "+j.Name, func() {
			defer s.wg.Done()
			defer func() {
				s.mu.Lock()
				delete(s.running, j.Name)
				s.mu.Unlock()
			}()
			s.claimAndRun(ctx, j)
		})
	}
}

// claimAndRun 认领一次到期的运行并执行。
func (s *Scheduler) claimAndRun(ctx context.Context, j Job) {
	// 到期判断以数据库时钟为准（本机时钟只用于决定何时去尝试认领）
	row, ok, err := store.JobClaim(ctx, s.d.Pool, j.Name)
	if err != nil {
		if ctx.Err() == nil {
			s.d.Logger.WarnContext(ctx, "worker: 认领任务失败", "job", j.Name, "err", err)
		}
		return
	}
	if !ok {
		// 被其它实例认领、被禁用或尚未到期：同步一下本地快照，避免每个 tick 都来抢
		if cur, gerr := store.JobGet(ctx, s.d.Pool, j.Name); gerr == nil {
			s.mu.Lock()
			s.state[j.Name] = *cur
			s.mu.Unlock()
		}
		return
	}
	s.mu.Lock()
	s.state[j.Name] = *row
	s.mu.Unlock()

	// Redis 锁：防止上一轮（可能在别的实例上）尚未结束时重入。有效期很短、运行期间续期：
	// 进程异常退出时锁最多留存一个有效期，不会把之后的运行挡住很久。
	if s.d.Cache != nil {
		l, lerr := s.d.Cache.TryLock(ctx, "job:"+j.Name, s.opts.LockTTL)
		switch {
		case lerr == nil:
			runCtx, release := s.holdLock(ctx, l, "job:"+j.Name)
			defer release()
			ctx = runCtx
		case errors.Is(lerr, cache.ErrLockNotAcquired):
			s.postpone(ctx, j)
			return
		default:
			s.d.Logger.WarnContext(ctx, "worker: Redis 锁不可用，仅依赖数据库认领", "job", j.Name, "err", lerr)
		}
	}
	_ = s.execute(ctx, j)
}

// postpone 处理「上一轮的锁还在」：别的实例仍在运行，或上一个进程刚异常退出、锁还没过期。
// 记下原因并在一个锁有效期之后重试，而不是等到下一个周期。
func (s *Scheduler) postpone(ctx context.Context, j Job) {
	delay := s.opts.LockTTL
	mJobRuns.Inc(j.Name, "skipped")
	s.d.Logger.WarnContext(ctx, "worker: 上一轮仍在运行（或刚异常退出、锁未过期），稍后重试", "job", j.Name, "retry_in", delay.String())
	reason := fmt.Sprintf("上一轮仍在运行（或刚异常退出），约 %d 秒后重试", int(math.Ceil(delay.Seconds())))
	if err := store.JobPostpone(ctx, s.d.Pool, j.Name, delay, reason); err != nil {
		if ctx.Err() == nil {
			s.d.Logger.WarnContext(ctx, "worker: 推迟任务失败", "job", j.Name, "err", err)
		}
		return
	}
	if cur, err := store.JobGet(ctx, s.d.Pool, j.Name); err == nil {
		s.mu.Lock()
		s.state[j.Name] = *cur
		s.mu.Unlock()
	}
}

// defaultLockTTL 是任务锁与单例循环锁的默认有效期。
const defaultLockTTL = 30 * time.Second

var errLockLost = errors.New("worker: 运行锁已丢失，为避免与其它实例重复运行已中止")

// holdLock 在后台为 lock 续期，返回运行用的 ctx 与释放函数。
//
// 锁已被别人获得，或 Redis 持续故障、在锁到期之前一直没能续期时，取消返回的 ctx（原因为 errLockLost）：
// 此后别的实例可能获得同一把锁，继续跑就会重叠。偶尔一两次续期失败不影响运行。
func (s *Scheduler) holdLock(ctx context.Context, lock *cache.Lock, what string) (context.Context, func()) {
	ttl := s.opts.LockTTL
	runCtx, cancel := context.WithCancelCause(ctx)
	done := make(chan struct{})
	renewed := time.Now()
	safego.Go(s.d.Logger, "worker: 续期 "+what, func() {
		defer close(done)
		defer cancel(errLockLost) // 正常释放时 ctx 已先取消，这里不起作用；续期 goroutine 异常退出时必须停下任务
		t := time.NewTicker(ttl / 6)
		defer t.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-t.C:
			}
			start := time.Now()
			err := lock.Extend(runCtx, ttl)
			if err == nil {
				renewed = start
				continue
			}
			if runCtx.Err() != nil {
				return
			}
			if errors.Is(err, cache.ErrLockLost) || time.Since(renewed) >= ttl*2/3 {
				s.d.Logger.WarnContext(ctx, "worker: 运行锁续期失败，中止本次运行", "lock", what, "err", err)
				return
			}
		}
	})
	return runCtx, func() {
		cancel(nil)
		<-done
		uctx, ucancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer ucancel()
		_ = lock.Unlock(uctx)
	}
}

// execute 运行任务并写回结果。
func (s *Scheduler) execute(ctx context.Context, j Job) error {
	started := s.d.Now()
	t0 := time.Now()
	runCtx, cancel := context.WithTimeout(ctx, j.Timeout)
	// 后台任务的单条语句可能远超在线请求的上限（统计汇总、清理、对账）：会话超时放宽到任务自身的超时
	runCtx = db.WithSessionTimeouts(runCtx, j.Timeout, j.Timeout)
	err := safeRun(runCtx, j.Run)
	cancel()
	if err != nil && errors.Is(context.Cause(ctx), errLockLost) {
		err = fmt.Errorf("%w（%v）", errLockLost, err)
	}
	dur := time.Since(t0)
	mJobDuration.Observe(dur.Seconds(), j.Name)
	if err != nil {
		mJobRuns.Inc(j.Name, "error")
	} else {
		mJobRuns.Inc(j.Name, "ok")
	}

	status, msg := int16(model.JobSuccess), ""
	if err != nil {
		status, msg = model.JobFailed, err.Error()
		s.d.Logger.ErrorContext(ctx, "worker: 任务失败", "job", j.Name, "duration_ms", dur.Milliseconds(), "err", err)
	} else {
		s.d.Logger.DebugContext(ctx, "worker: 任务完成", "job", j.Name, "duration_ms", dur.Milliseconds())
	}
	// 即使正在关停也要把结果写回
	wctx, wcancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer wcancel()
	if werr := store.JobFinish(wctx, s.d.Pool, j.Name, started, dur, status, msg); werr != nil {
		s.d.Logger.WarnContext(ctx, "worker: 写回任务结果失败", "job", j.Name, "err", werr)
	}
	return err
}

// RunNow 在当前进程立即同步执行一次任务（忽略开关与到期时间，仍写回结果）。CLI 与测试使用；
// 后台的「立即运行」请用 store.JobTrigger + 发布 cache.ChanJobWake，让 worker 进程去执行。
func (s *Scheduler) RunNow(ctx context.Context, name string) error {
	s.mu.Lock()
	j, ok := s.jobs[name]
	s.mu.Unlock()
	if !ok {
		return model.NotFound("任务不存在：%s", name)
	}
	if err := store.JobEnsure(ctx, s.d.Pool, j.Name, j.Title, int(j.Interval/time.Second)); err != nil {
		return err
	}
	return s.execute(ctx, j)
}

// safeRun 执行 fn 并把 panic 转成 error。
func safeRun(ctx context.Context, fn func(context.Context) error) error {
	return safego.Do(func() error { return fn(ctx) })
}

// superviseLoop 运行常驻循环，异常退出后按指数退避重启，直到 ctx 取消。
func (s *Scheduler) superviseLoop(ctx context.Context, l Loop) {
	defer s.wg.Done()
	backoff := s.opts.LoopBackoff
	for ctx.Err() == nil {
		t0 := time.Now()
		err := s.runLoopOnce(ctx, l)
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, errNotLeader) {
			// 别的实例持有该循环：稍后再试，不算故障
			sleepCtx(ctx, 5*s.opts.LoopBackoff)
			continue
		}
		if time.Since(t0) > time.Minute {
			backoff = s.opts.LoopBackoff // 稳定运行过一段时间，重置退避
		}
		mLoopRestarts.Inc(l.Name)
		if err != nil {
			s.d.Logger.ErrorContext(ctx, "worker: 常驻循环异常退出，稍后重启", "loop", l.Name, "backoff", backoff.String(), "err", err)
		} else {
			s.d.Logger.WarnContext(ctx, "worker: 常驻循环提前返回，稍后重启", "loop", l.Name, "backoff", backoff.String())
		}
		sleepCtx(ctx, backoff)
		if backoff *= 2; backoff > time.Minute {
			backoff = time.Minute
		}
	}
}

var errNotLeader = errors.New("worker: 其它实例正在运行该循环")

func (s *Scheduler) runLoopOnce(ctx context.Context, l Loop) error {
	if !l.Singleton || s.d.Cache == nil {
		return safeRun(ctx, l.Run)
	}
	lock, err := s.d.Cache.TryLock(ctx, "loop:"+l.Name, s.opts.LockTTL)
	if errors.Is(err, cache.ErrLockNotAcquired) {
		return errNotLeader
	}
	if err != nil {
		return fmt.Errorf("获取循环锁失败：%w", err)
	}
	runCtx, release := s.holdLock(ctx, lock, "loop:"+l.Name)
	defer release()
	return safeRun(runCtx, l.Run)
}

func sleepCtx(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}
