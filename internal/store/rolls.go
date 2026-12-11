package store

import (
	"context"
	"encoding/json"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
)

var rollUpdatable = updatable[model.ChannelRoll]("id")

// rollItemsJSON 把轮询项序列化为 JSONB 文本；nil 写入 []。
func rollItemsJSON(items []model.RollItem) (string, error) {
	if len(items) == 0 {
		return "[]", nil
	}
	b, err := json.Marshal(items)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// RollGet 按 ID 查询轮询组。
func RollGet(ctx context.Context, q db.Querier, id int64) (*model.ChannelRoll, error) {
	return getOne[model.ChannelRoll](ctx, q, `SELECT `+cols[model.ChannelRoll]()+` FROM channel_rolls WHERE id = $1`, id)
}

// RollsAll 返回全部轮询组（整表，供进程内缓存加载），按 id 升序。
func RollsAll(ctx context.Context, q db.Querier) ([]model.ChannelRoll, error) {
	return getAll[model.ChannelRoll](ctx, q, `SELECT `+cols[model.ChannelRoll]()+` FROM channel_rolls ORDER BY id`)
}

// RollList 列出轮询组；payTypeID 非 0 时只返回该支付方式下的。
func RollList(ctx context.Context, q db.Querier, payTypeID int) ([]model.ChannelRoll, error) {
	if payTypeID != 0 {
		return getAll[model.ChannelRoll](ctx, q,
			`SELECT `+cols[model.ChannelRoll]()+` FROM channel_rolls WHERE pay_type_id = $1 ORDER BY id`, payTypeID)
	}
	return RollsAll(ctx, q)
}

// RollInsert 插入轮询组并回填 r（ID 为 0 时由序列分配）。
func RollInsert(ctx context.Context, q db.Querier, r *model.ChannelRoll) error {
	items, err := rollItemsJSON(r.Items)
	if err != nil {
		return err
	}
	row, err := getOne[model.ChannelRoll](ctx, q, `
		INSERT INTO channel_rolls (id, pay_type_id, name, kind, items, status)
		VALUES (COALESCE($1, nextval(pg_get_serial_sequence('channel_rolls', 'id'))), $2, $3, $4, $5::jsonb, $6)
		RETURNING `+cols[model.ChannelRoll](),
		nullID(r.ID), r.PayTypeID, r.Name, r.Kind, items, r.Status)
	if err != nil {
		return err
	}
	*r = *row
	return nil
}

// RollUpdate 更新轮询组的若干列。items 可传 []model.RollItem（自动序列化）或 JSON 文本。返回是否命中。
func RollUpdate(ctx context.Context, q db.Querier, id int64, f Fields) (bool, error) {
	if v, ok := f["items"]; ok {
		if items, isItems := v.([]model.RollItem); isItems || v == nil {
			s, err := rollItemsJSON(items)
			if err != nil {
				return false, err
			}
			nf := make(Fields, len(f))
			for k, val := range f {
				nf[k] = val
			}
			nf["items"] = s
			f = nf
		}
	}
	return updateFields(ctx, q, "channel_rolls", rollUpdatable, f, "", "id = ?", id)
}

// RollDelete 删除轮询组，返回是否命中；组规则中引用它的 roll_id 会被置空。
func RollDelete(ctx context.Context, q db.Querier, id int64) (bool, error) {
	return hit(ctx, q, `DELETE FROM channel_rolls WHERE id = $1`, id)
}
