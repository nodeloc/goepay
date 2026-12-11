package store

import (
	"context"
	"strings"
	"time"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
)

var channelUpdatable = updatable[model.Channel]("id", "created_at", "updated_at", "last_paid_at")

// ChannelGet 按 ID 查询通道。Config 为密文原值。
func ChannelGet(ctx context.Context, q db.Querier, id int64) (*model.Channel, error) {
	return getOne[model.Channel](ctx, q, `SELECT `+cols[model.Channel]()+` FROM channels WHERE id = $1`, id)
}

// ChannelsAll 返回全部通道（整表，供进程内缓存加载），按 id 升序。
func ChannelsAll(ctx context.Context, q db.Querier) ([]model.Channel, error) {
	return getAll[model.Channel](ctx, q, `SELECT `+cols[model.Channel]()+` FROM channels ORDER BY id`)
}

// ChannelsByPayType 返回某支付方式下的通道（命中 channels_type_idx），按 id 升序；onlyEnabled 为 true 时只返回已开启的。
func ChannelsByPayType(ctx context.Context, q db.Querier, payTypeID int, onlyEnabled bool) ([]model.Channel, error) {
	sql := `SELECT ` + cols[model.Channel]() + ` FROM channels WHERE pay_type_id = $1`
	if onlyEnabled {
		sql += ` AND status = 1`
	}
	return getAll[model.Channel](ctx, q, sql+` ORDER BY id`, payTypeID)
}

// ChannelInsert 插入通道并回填 c（ID 为 0 时由序列分配）。Config 原样写入（应已是密文）。
func ChannelInsert(ctx context.Context, q db.Querier, c *model.Channel) error {
	row, err := getOne[model.Channel](ctx, q, `
		INSERT INTO channels (
			id, pay_type_id, plugin, name, mode, rate_bp, cost_bp, status, app_types, config,
			pay_min, pay_max, day_limit, day_max_orders, time_start, time_stop, wx_mp_id, wx_mini_id,
			last_paid_at, created_at, updated_at
		) VALUES (
			COALESCE($1, nextval(pg_get_serial_sequence('channels', 'id'))), $2, $3, $4, $5, $6, $7, $8, $9, $10,
			$11, $12, $13, $14, $15, $16, $17, $18,
			$19, COALESCE($20, now()), COALESCE($20, now())
		) RETURNING `+cols[model.Channel](),
		nullID(c.ID), c.PayTypeID, c.Plugin, c.Name, c.Mode, c.RateBP, c.CostBP, c.Status, strsOr(c.AppTypes), c.Config,
		c.PayMin, c.PayMax, c.DayLimit, c.DayMaxOrders, c.TimeStart, c.TimeStop, c.WxMPID, c.WxMiniID,
		c.LastPaidAt, nullTime(c.CreatedAt))
	if err != nil {
		return err
	}
	*c = *row
	return nil
}

// ChannelUpdate 更新通道的若干列，同时刷新 updated_at。返回是否命中。
func ChannelUpdate(ctx context.Context, q db.Querier, id int64, f Fields) (bool, error) {
	return updateFields(ctx, q, "channels", channelUpdatable, f, "updated_at", "id = ?", id)
}

// ChannelTouchPaid 记录通道最近一次成功收款时间。
func ChannelTouchPaid(ctx context.Context, q db.Querier, id int64, at time.Time) error {
	_, err := q.Exec(ctx, `UPDATE channels SET last_paid_at = $2 WHERE id = $1`, id, at)
	return err
}

// ChannelDelete 删除通道，返回是否命中。
// 组规则中引用它的 channel_id 会被置空（ON DELETE SET NULL）；数据库层没有阻止删除「已有订单」的通道，
// 是否允许由 service 判断。
func ChannelDelete(ctx context.Context, q db.Querier, id int64) (bool, error) {
	return hit(ctx, q, `DELETE FROM channels WHERE id = $1`, id)
}

// ChannelFilter 是通道列表的过滤条件；零值字段不参与过滤。
type ChannelFilter struct {
	PayTypeID int
	Plugin    string
	Status    *int16
	Mode      *int16
	Keyword   string // 模糊匹配名称；纯数字时同时精确匹配 ID
	Sort      string // id / pay_type_id / last_paid_at / created_at，前缀 - 为降序；默认 id 升序
}

var channelSorts = map[string]string{"id": "id", "pay_type_id": "pay_type_id", "last_paid_at": "last_paid_at", "created_at": "created_at"}

// ChannelList 分页查询通道。
func ChannelList(ctx context.Context, q db.Querier, f ChannelFilter, p Page) ([]model.Channel, int64, error) {
	var w where
	if f.PayTypeID != 0 {
		w.add("pay_type_id = ?", f.PayTypeID)
	}
	if f.Plugin != "" {
		w.add("plugin = ?", f.Plugin)
	}
	if f.Status != nil {
		w.add("status = ?", *f.Status)
	}
	if f.Mode != nil {
		w.add("mode = ?", *f.Mode)
	}
	if kw := strings.TrimSpace(f.Keyword); kw != "" {
		w.add("(id::text = ? OR name ILIKE ?)", kw, likePattern(kw))
	}
	return listPage[model.Channel](ctx, q, cols[model.Channel](), "channels", &w, orderBy(f.Sort, channelSorts, "id ASC"), p)
}
