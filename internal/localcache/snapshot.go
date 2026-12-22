// Package localcache 提供「整表快照」式的进程内缓存：过期后仍返回旧值，并在后台异步刷新。
//
// 为什么不在读取路径上同步加载：这些快照（系统配置、黑名单、通知订阅……）会在入账事务内被读取。
// 如果过期时由读取方同步向连接池另取一个连接去加载，而连接池恰好被一批同样卡在这一步的事务占满，
// 它们就会互相等待，直到请求超时——连接池锁死。改成后台刷新后，读取永远不在调用方路径上取连接。
//
// 规则：
//   - Get：有值就立即返回（过期或已失效时顺带触发一次后台刷新，同一时刻最多一个刷新在跑）；
//     从未加载过（冷启动）时同步加载一次，使用独立的超时 context。server / worker 在启动阶段调用 Reload 预热，
//     因此运行期间不会走到冷启动路径；冷启动只发生在 CLI 一次性命令与测试里；
//   - Invalidate：失效版本 +1 并触发后台刷新（收到其它进程的失效广播时用）；
//   - Reload：失效版本 +1 并同步重新加载（本进程刚改完数据时用，保证「改完立即读到新值」）；
//   - 版本号：加载开始时记下版本，写入时版本变了（加载期间又发生了失效）就丢弃结果，避免把旧数据写回。
package localcache

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nodeloc/goepay/internal/metrics"
	"github.com/nodeloc/goepay/internal/safego"
)

var (
	mRefresh = metrics.NewCounter("goepay_localcache_refresh_total",
		"进程内快照的加载次数（result: ok / error / discarded；mode: cold / background / reload）。", "cache", "mode", "result")
	mAge = metrics.NewGauge("goepay_localcache_loaded_timestamp_seconds",
		"进程内快照最近一次成功加载的时间（Unix 秒）。", "cache")
)

// DefaultTimeout 是单次加载的默认超时。
const DefaultTimeout = 5 * time.Second

// failBackoff 是加载失败后再次尝试后台刷新的最短间隔（数据库故障时不要每次读取都去打库）。
const failBackoff = time.Second

// Options 是快照参数。
type Options struct {
	Name    string        // 用于日志与指标，如 sysconf
	TTL     time.Duration // 有效期，过后在后台刷新
	Timeout time.Duration // 单次加载超时，默认 DefaultTimeout
	Logger  *slog.Logger
	Now     func() time.Time // 判断是否过期用的时钟（测试可注入）
}

// Snapshot 是一个可并发读取的快照。零值不可用，请用 New。
type Snapshot[T any] struct {
	o    Options
	load func(ctx context.Context) (T, error)

	mu       sync.RWMutex
	val      T
	has      bool
	at       time.Time // 当前值的加载时间（o.Now）
	ver      uint64    // 失效版本
	valVer   uint64    // 当前值加载开始时的版本
	failedAt time.Time // 最近一次后台加载失败的时间（time.Now）

	refreshing atomic.Bool
	coldMu     sync.Mutex
	wg         sync.WaitGroup // 进行中的后台刷新（测试等待用）
}

// New 创建快照。load 只应读取数据库，不要在里面访问别的快照。
func New[T any](o Options, load func(ctx context.Context) (T, error)) *Snapshot[T] {
	if o.Timeout <= 0 {
		o.Timeout = DefaultTimeout
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Snapshot[T]{o: o, load: load}
}

// Get 返回当前值；ok=false 表示从未成功加载过（冷启动加载也失败了），此时 v 为零值，调用方应回落到默认行为。
// 除冷启动外绝不同步访问数据库。
func (s *Snapshot[T]) Get(ctx context.Context) (v T, ok bool) {
	s.mu.RLock()
	v, has, stale := s.val, s.has, s.staleLocked()
	s.mu.RUnlock()
	if has {
		if stale {
			s.refreshAsync()
		}
		return v, true
	}
	return s.cold(ctx)
}

// Peek 返回当前值但不触发任何加载（没有值时 ok=false）。
func (s *Snapshot[T]) Peek() (v T, ok bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.val, s.has
}

func (s *Snapshot[T]) staleLocked() bool {
	return s.valVer != s.ver || s.o.Now().Sub(s.at) >= s.o.TTL || s.o.Now().Before(s.at)
}

// cold 在从未加载过时同步加载一次（串行化，避免冷启动瞬间并发打库）。
func (s *Snapshot[T]) cold(ctx context.Context) (T, bool) {
	s.coldMu.Lock()
	defer s.coldMu.Unlock()
	s.mu.RLock()
	v, has, failedAt := s.val, s.has, s.failedAt
	s.mu.RUnlock()
	if has {
		return v, true
	}
	if !failedAt.IsZero() && time.Since(failedAt) < failBackoff {
		return v, false // 刚失败过：不要让每次读取都去打一个已经挂掉的库
	}
	if err := s.reload(ctx, "cold", false); err != nil {
		var zero T
		return zero, false
	}
	return s.Peek()
}

// Invalidate 使当前值失效并在后台刷新；刷新完成前读取方继续拿到旧值。
func (s *Snapshot[T]) Invalidate() {
	s.mu.Lock()
	s.ver++
	s.failedAt = time.Time{}
	has := s.has
	s.mu.Unlock()
	if has {
		s.refreshAsync()
	}
}

// Reload 使当前值失效并同步重新加载（使用独立的超时 context，不受 ctx 取消影响）。
// 失败时保留旧值（标记为已失效，后续读取会在后台重试）并返回错误。
func (s *Snapshot[T]) Reload(ctx context.Context) error {
	return s.reload(ctx, "reload", true)
}

func (s *Snapshot[T]) reload(ctx context.Context, mode string, bump bool) error {
	s.mu.Lock()
	if bump {
		s.ver++
	}
	ver := s.ver
	s.mu.Unlock()

	lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.o.Timeout)
	defer cancel()
	v, err := s.loadSafe(lctx)
	if err != nil {
		mRefresh.Inc(s.o.Name, mode, "error")
		s.o.Logger.ErrorContext(ctx, "localcache: 加载失败，继续使用旧值", "cache", s.o.Name, "err", err)
		s.mu.Lock()
		s.failedAt = time.Now()
		s.mu.Unlock()
		return err
	}
	if !s.store(v, ver) {
		mRefresh.Inc(s.o.Name, mode, "discarded")
		return nil
	}
	mRefresh.Inc(s.o.Name, mode, "ok")
	return nil
}

// loadSafe 调用加载函数，并把 panic 转成错误：后台刷新里的 panic 不能带走整个进程，按一次加载失败处理（继续用旧值）。
func (s *Snapshot[T]) loadSafe(ctx context.Context) (v T, err error) {
	err = safego.Do(func() (e error) {
		v, e = s.load(ctx)
		return e
	})
	return v, err
}

// store 在版本未变时写入，返回是否写入。
func (s *Snapshot[T]) store(v T, ver uint64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ver != ver {
		return false // 加载期间发生了失效：这份数据可能是旧的
	}
	s.val, s.has, s.at, s.valVer, s.failedAt = v, true, s.o.Now(), ver, time.Time{}
	mAge.Set(float64(time.Now().Unix()), s.o.Name)
	return true
}

// refreshAsync 启动一次后台刷新（已有刷新在跑、或刚失败过时不启动）。
func (s *Snapshot[T]) refreshAsync() {
	s.mu.RLock()
	recentFail := !s.failedAt.IsZero() && time.Since(s.failedAt) < failBackoff
	s.mu.RUnlock()
	if recentFail || !s.refreshing.CompareAndSwap(false, true) {
		return
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer s.refreshing.Store(false)
		// 加载期间又失效了就再来一次；最多 3 轮，剩下的交给下一次读取
		for i := 0; i < 3; i++ {
			s.mu.RLock()
			ver := s.ver
			s.mu.RUnlock()
			lctx, cancel := context.WithTimeout(context.Background(), s.o.Timeout)
			v, err := s.loadSafe(lctx)
			cancel()
			if err != nil {
				mRefresh.Inc(s.o.Name, "background", "error")
				s.o.Logger.Error("localcache: 后台刷新失败，继续使用旧值", "cache", s.o.Name, "err", err)
				s.mu.Lock()
				s.failedAt = time.Now()
				s.mu.Unlock()
				return
			}
			if s.store(v, ver) {
				mRefresh.Inc(s.o.Name, "background", "ok")
				return
			}
			mRefresh.Inc(s.o.Name, "background", "discarded")
		}
	}()
}

// Wait 等待进行中的后台刷新结束（测试用）。
func (s *Snapshot[T]) Wait() { s.wg.Wait() }
