package store

import (
	"context"
	"time"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
)

// AuditInsert 写入一条审计日志并回填 ID 与时间。Detail 为空时写入 {}。
// 注意：Detail 中不得包含密钥、口令、完整签名串等敏感内容。
func AuditInsert(ctx context.Context, q db.Querier, a *model.AuditLog) error {
	row, err := getOne[model.AuditLog](ctx, q, `
		INSERT INTO audit_logs (actor_type, actor_id, action, target, detail, ip)
		VALUES ($1, $2, $3, $4, $5::jsonb, $6)
		RETURNING `+cols[model.AuditLog](),
		a.ActorType, a.ActorID, a.Action, a.Target, jsonOr(a.Detail, "{}"), a.IP)
	if err != nil {
		return err
	}
	*a = *row
	return nil
}

// AuditFilter 是操作日志的过滤条件。
type AuditFilter struct {
	ActorType *int16 // 与 ActorID 一起命中 audit_logs_actor_idx
	ActorID   int64
	Action    string    // 精确匹配；以 % 结尾时按前缀匹配（如 "merchant.%"）
	Target    string    // 精确匹配
	Created   TimeRange // 不指定操作者时请带时间范围（命中 audit_logs_created_idx）
}

// AuditList 分页查询审计日志，按 id 倒序。
func AuditList(ctx context.Context, q db.Querier, f AuditFilter, p Page) ([]model.AuditLog, int64, error) {
	var w where
	if f.ActorType != nil {
		w.add("actor_type = ?", *f.ActorType)
		if f.ActorID != 0 {
			w.add("actor_id = ?", f.ActorID)
		}
	}
	if f.Action != "" {
		if n := len(f.Action); f.Action[n-1] == '%' {
			w.add("action LIKE ?", likePattern(f.Action[:n-1])[1:]) // 去掉开头的 %，变成前缀匹配
		} else {
			w.add("action = ?", f.Action)
		}
	}
	if f.Target != "" {
		w.add("target = ?", f.Target)
	}
	w.timeRange("created_at", f.Created)
	return listPage[model.AuditLog](ctx, q, cols[model.AuditLog](), "audit_logs", &w, " ORDER BY id DESC", p)
}

// AuditDeleteBefore 删除某时间之前的审计日志（cleanup 任务用），返回删除行数。
// 每次最多删除 limit 条（走 audit_logs_created_idx），调用方循环直到返回 0。
func AuditDeleteBefore(ctx context.Context, q db.Querier, before time.Time, limit int) (int64, error) {
	return execN(ctx, q, `
		WITH picked AS MATERIALIZED (
			SELECT id FROM audit_logs WHERE created_at < $1
			ORDER BY created_at LIMIT $2
			FOR UPDATE SKIP LOCKED
		)
		DELETE FROM audit_logs d USING picked WHERE d.id = picked.id`, before, maxLimit(limit))
}
