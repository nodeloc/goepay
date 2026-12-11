package worker_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/app"
	"github.com/nodeloc/goepay/internal/testutil/apptest"
	"github.com/nodeloc/goepay/internal/worker"
)

// 注册表是进程级的：测试重复运行（-count）时也只登记一次。
var (
	registerOnce sync.Once
	gotApp       atomic.Pointer[app.App]
)

func TestRegistrarsAreAppliedFromApp(t *testing.T) {
	registerOnce.Do(func() {
		worker.AddRegistrar(func(s *worker.Scheduler, a *app.App) {
			gotApp.Store(a)
			s.Register(worker.Job{Name: "zz_registry_test", Title: "注册表测试", Interval: time.Minute, Run: func(context.Context) error { return nil }})
		})
	})
	a := apptest.New(t)
	s := worker.NewFromApp(a)
	if gotApp.Load() != a {
		t.Fatal("Registrar 应收到 App")
	}
	found := false
	for _, j := range s.Jobs() {
		if j.Name == "zz_registry_test" {
			found = true
		}
	}
	if !found {
		t.Fatal("通过 AddRegistrar 登记的任务应被注册")
	}
}
