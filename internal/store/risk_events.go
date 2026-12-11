package store

import (
	"context"
	"time"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
)

// RiskEventInsert 写入一条风控事件并回填 e。content / url 过长时截断。
func RiskEventInsert(ctx context.Context, q db.Querier, e *model.RiskEvent) error {
	row, err := getOne[model.RiskEvent](ctx, q, `
		INSERT INTO risk_events (merchant_id, kind, content, url, created_at)
		VALUES ($1, $2, $3, $4, COALESCE($5, now()))
		RETURNING `+cols[model.RiskEvent](),
		e.MerchantID, e.Kind, truncate(e.Content, 1000), truncate(e.URL, 1000), nullTime(e.CreatedAt))
	if err != nil {
		return err
	}
	*e = *row
	return nil
}

// RiskEventFilter 是风控记录的过滤条件；请尽量带 Created 时间范围（命中 risk_events_created_idx）。
type RiskEventFilter struct {
	MerchantID int64
	Kind       string
	Created    TimeRange
}

// RiskEventList 分页查询风控事件，按创建时间倒序。
func RiskEventList(ctx context.Context, q db.Querier, f RiskEventFilter, p Page) ([]model.RiskEvent, int64, error) {
	var w where
	if f.MerchantID != 0 {
		w.add("merchant_id = ?", f.MerchantID)
	}
	if f.Kind != "" {
		w.add("kind = ?", f.Kind)
	}
	w.timeRange("created_at", f.Created)
	return listPage[model.RiskEvent](ctx, q, cols[model.RiskEvent](), "risk_events", &w, " ORDER BY created_at DESC, id DESC", p)
}

// RiskEventsDeleteBefore 删除某时间之前的风控事件（cleanup 任务用），返回删除行数。
func RiskEventsDeleteBefore(ctx context.Context, q db.Querier, before time.Time) (int64, error) {
	return execN(ctx, q, `DELETE FROM risk_events WHERE created_at < $1`, before)
}
