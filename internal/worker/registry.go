package worker

import (
	"sync"

	"github.com/nodeloc/goepay/internal/app"
)

// Registrar 向调度器注册一组任务。每个任务文件在 init 中用 AddRegistrar 登记自己的 Registrar：
//
//	func init() {
//	    worker.AddRegistrar(func(s *worker.Scheduler, a *app.App) {
//	        s.Register(worker.Job{Name: "order_expire", Title: "关闭超时订单", Interval: time.Minute, Run: func(ctx context.Context) error { ... }})
//	    })
//	}
//
// 这样新增任务只需新增文件，不必改动集中的注册表。任务文件可以放在本包（jobs_xxx.go），
// 也可以放在其它包并在 cmd/goepay 里以空导入引入。
type Registrar func(s *Scheduler, a *app.App)

var (
	regMu      sync.Mutex
	registrars []Registrar
)

// AddRegistrar 登记一个 Registrar。
func AddRegistrar(r Registrar) {
	regMu.Lock()
	defer regMu.Unlock()
	registrars = append(registrars, r)
}

// RegisterAll 依次调用全部已登记的 Registrar，把任务注册到 s。
func RegisterAll(s *Scheduler, a *app.App) {
	regMu.Lock()
	rs := append([]Registrar(nil), registrars...)
	regMu.Unlock()
	for _, r := range rs {
		r(s, a)
	}
}

// NewFromApp 用 App 的依赖创建调度器并注册全部任务。
func NewFromApp(a *app.App) *Scheduler {
	s := New(Deps{Pool: a.Pool, Cache: a.Cache, Logger: a.Logger, Now: a.Now}, Options{})
	RegisterAll(s, a)
	return s
}
