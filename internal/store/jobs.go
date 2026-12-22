package store

import (
	"context"
	"errors"
	"time"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
)

// JobList 列出全部任务状态。
func JobList(ctx context.Context, q db.Querier) ([]model.Job, error) {
	return getAll[model.Job](ctx, q, `SELECT `+cols[model.Job]()+` FROM jobs ORDER BY name`)
}

// JobGet 查询单个任务状态。
func JobGet(ctx context.Context, q db.Querier, name string) (*model.Job, error) {
	return getOne[model.Job](ctx, q, `SELECT `+cols[model.Job]()+` FROM jobs WHERE name = $1`, name)
}

// JobEnsure 登记任务：不存在则按默认间隔插入；已存在只同步标题，保留后台改过的开关与间隔。
func JobEnsure(ctx context.Context, q db.Querier, name, title string, intervalSeconds int) error {
	_, err := q.Exec(ctx, `
		INSERT INTO jobs (name, title, interval_seconds) VALUES ($1, $2, $3)
		ON CONFLICT (name) DO UPDATE SET title = EXCLUDED.title`, name, title, intervalSeconds)
	return err
}

// JobClaim 原子地认领一次到期的运行：仅当任务启用且 next_run_at 为空或已到期时命中，
// 并把 next_run_at 推进一个间隔——多个 worker 同时认领只有一个成功。返回认领到的任务行。
//
// 「到期」与「下次运行时间」都用数据库的 now() 判断，而不是调用方进程的时钟：
// 多台 worker 机器之间有时钟偏差时，快的那台不会提前认领、把运行间隔整体压短。
func JobClaim(ctx context.Context, q db.Querier, name string) (*model.Job, bool, error) {
	j, err := getOne[model.Job](ctx, q, `
		UPDATE jobs SET next_run_at = now() + make_interval(secs => interval_seconds)
		WHERE name = $1 AND enabled AND (next_run_at IS NULL OR next_run_at <= now())
		RETURNING `+cols[model.Job](), name)
	if errors.Is(err, ErrNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return j, true, nil
}

// JobPostpone 记录一次没能执行的运行（上一轮的锁还没释放）：把下次运行提前到 delay 之后（不晚于原定时间），
// 并把原因写进 last_error 供后台查看；不改动上次运行的状态与时间。
func JobPostpone(ctx context.Context, q db.Querier, name string, delay time.Duration, reason string) error {
	_, err := q.Exec(ctx, `
		UPDATE jobs SET next_run_at = LEAST(next_run_at, now() + make_interval(secs => $2::float8)), last_error = $3
		WHERE name = $1`, name, delay.Seconds(), reason)
	return err
}

// JobFinish 写回一次运行的结果。
func JobFinish(ctx context.Context, q db.Querier, name string, startedAt time.Time, duration time.Duration, status int16, errMsg string) error {
	if len(errMsg) > 2000 {
		errMsg = errMsg[:2000]
	}
	_, err := q.Exec(ctx, `
		UPDATE jobs SET last_run_at = $2, last_duration_ms = $3, last_status = $4, last_error = $5 WHERE name = $1`,
		name, startedAt, int(duration.Milliseconds()), status, errMsg)
	return err
}

// JobSetEnabled 开关任务，返回是否命中。
func JobSetEnabled(ctx context.Context, q db.Querier, name string, enabled bool) (bool, error) {
	return hit(ctx, q, `UPDATE jobs SET enabled = $2 WHERE name = $1`, name, enabled)
}

// JobSetInterval 修改运行间隔（秒，至少 1），返回是否命中。
func JobSetInterval(ctx context.Context, q db.Querier, name string, seconds int) (bool, error) {
	if seconds < 1 {
		seconds = 1
	}
	return hit(ctx, q, `UPDATE jobs SET interval_seconds = $2 WHERE name = $1`, name, seconds)
}

// JobTrigger 让任务在下一个调度周期立即运行（把 next_run_at 置为当前时间），返回是否命中。
func JobTrigger(ctx context.Context, q db.Querier, name string) (bool, error) {
	return hit(ctx, q, `UPDATE jobs SET next_run_at = now() WHERE name = $1`, name)
}
