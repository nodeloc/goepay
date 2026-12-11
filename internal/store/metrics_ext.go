package store

import (
	"context"

	"github.com/nodeloc/goepay/internal/db"
)

// NotifyQueueStats 是商户回调队列的积压情况（/metrics 用）。
type NotifyQueueStats struct {
	Pending       int64   // 待投递（status = 0）的任务数
	OldestSeconds float64 // 最老的待投递任务自创建以来的秒数；没有待投递任务时为 0
	DueCount      int64   // 已到投递时间（next_at <= now）但仍未投递的任务数
	MaxDueSeconds float64 // 已到期任务中最久的逾期秒数（投递循环跟不上时会持续增长）
}

// NotifyQueueStatsGet 统计待投递的商户回调。只扫 status = 0 的行（走部分索引 notify_tasks_due_idx）。
func NotifyQueueStatsGet(ctx context.Context, q db.Querier) (NotifyQueueStats, error) {
	var s NotifyQueueStats
	err := q.QueryRow(ctx, `
		SELECT count(*),
		       COALESCE(EXTRACT(EPOCH FROM now() - min(created_at)), 0)::float8,
		       count(*) FILTER (WHERE next_at <= now()),
		       COALESCE(EXTRACT(EPOCH FROM now() - min(next_at) FILTER (WHERE next_at <= now())), 0)::float8
		  FROM notify_tasks WHERE status = 0`).Scan(&s.Pending, &s.OldestSeconds, &s.DueCount, &s.MaxDueSeconds)
	return s, err
}
