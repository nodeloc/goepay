package worker_test

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/metrics"
	"github.com/nodeloc/goepay/internal/testutil"
	"github.com/nodeloc/goepay/internal/worker"
)

// 在线请求的 statement_timeout 不应误杀后台长任务：任务运行时会话超时放宽到任务自身的超时。
func TestJobsRunWithRelaxedStatementTimeout(t *testing.T) {
	_, schema := testutil.NewDBWithSchema(t)
	ctx := testutil.Ctx(t)
	pool, err := db.Open(ctx, testutil.DSN(), db.Options{MaxConns: 2, MinConns: -1, SearchPath: schema,
		StatementTimeout: 100 * time.Millisecond, IdleTxTimeout: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Exec(ctx, `SELECT pg_sleep(0.3)`); err == nil {
		t.Fatal("前提：普通请求应受 100ms 的 statement_timeout 约束")
	}

	s := worker.New(worker.Deps{Pool: pool}, fastOpts)
	var setting string
	s.Register(worker.Job{Name: "slow_job", Title: "慢任务", Interval: time.Hour, Timeout: time.Minute,
		Run: func(ctx context.Context) error {
			if _, err := pool.Exec(ctx, `SELECT pg_sleep(0.3)`); err != nil {
				return err
			}
			return pool.QueryRow(ctx, `SHOW statement_timeout`).Scan(&setting)
		}})
	if err := s.RunNow(ctx, "slow_job"); err != nil {
		t.Fatalf("后台任务不应被在线请求的 statement_timeout 取消：%v", err)
	}
	if setting != "1min" {
		t.Fatalf("任务内的 statement_timeout 应为任务超时，实际 %q", setting)
	}
	var buf bytes.Buffer
	_ = metrics.WriteAll(&buf)
	if !strings.Contains(buf.String(), `goepay_worker_job_runs_total{job="slow_job",result="ok"} 1`) ||
		!strings.Contains(buf.String(), `goepay_worker_job_duration_seconds_count{job="slow_job"} 1`) {
		t.Fatal("任务执行次数与耗时应记入指标")
	}
	// 任务结束后连接回到池里，普通请求取用时恢复默认值
	for i := 0; i < 2; i++ {
		if _, err := pool.Exec(ctx, `SELECT pg_sleep(0.3)`); err == nil {
			t.Fatal("任务之后的普通请求应恢复默认超时")
		}
	}
}

// worker 的 /livez 依赖调度循环心跳。
func TestSchedulerAlive(t *testing.T) {
	pool := testutil.NewDB(t)
	s := newSched(t, pool, nil)
	if s.Alive(time.Minute) {
		t.Fatal("启动前不应报告存活")
	}
	stop := start(t, s)
	deadline := time.Now().Add(5 * time.Second)
	for !s.Alive(time.Second) {
		if time.Now().After(deadline) {
			t.Fatal("调度器运行后应报告存活")
		}
		time.Sleep(10 * time.Millisecond)
	}
	stop()
	if s.Alive(time.Minute) {
		t.Fatal("停止后不应报告存活")
	}
}
