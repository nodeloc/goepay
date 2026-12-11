package store

import (
	"context"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
)

var payTypeUpdatable = updatable[model.PayType]("id")

// PayTypeGet 按 ID 查询支付方式。
func PayTypeGet(ctx context.Context, q db.Querier, id int) (*model.PayType, error) {
	return getOne[model.PayType](ctx, q, `SELECT `+cols[model.PayType]()+` FROM pay_types WHERE id = $1`, id)
}

// PayTypeGetByName 按调用值（alipay / wxpay …）查询适用于某设备的支付方式。
//
// 匹配规则：device 列为 0（全部设备）或等于传入的 device（1 PC / 2 移动端）；
// 有多条时优先已启用的，其次优先精确匹配设备的。传入 0 只匹配「全部设备」的记录。
// 不过滤 status，调用方需自行判断是否启用。
func PayTypeGetByName(ctx context.Context, q db.Querier, name string, device int16) (*model.PayType, error) {
	return getOne[model.PayType](ctx, q, `
		SELECT `+cols[model.PayType]()+` FROM pay_types
		WHERE name = $1 AND (device = 0 OR device = $2)
		ORDER BY (status = 1) DESC, (device = $2) DESC, id
		LIMIT 1`, name, device)
}

// PayTypeList 列出支付方式（按 sort、id 升序）；onlyEnabled 为 true 时只返回已启用的。
func PayTypeList(ctx context.Context, q db.Querier, onlyEnabled bool) ([]model.PayType, error) {
	sql := `SELECT ` + cols[model.PayType]() + ` FROM pay_types`
	if onlyEnabled {
		sql += ` WHERE status = 1`
	}
	return getAll[model.PayType](ctx, q, sql+` ORDER BY sort, id`)
}

// PayTypeInsert 插入支付方式并回填 p（ID 为 0 时由序列分配）。(name, device) 重复返回唯一冲突错误。
func PayTypeInsert(ctx context.Context, q db.Querier, p *model.PayType) error {
	row, err := getOne[model.PayType](ctx, q, `
		INSERT INTO pay_types (id, name, show_name, device, sort, status)
		VALUES (COALESCE($1, nextval(pg_get_serial_sequence('pay_types', 'id'))), $2, $3, $4, $5, $6)
		RETURNING `+cols[model.PayType](),
		nullID(int64(p.ID)), p.Name, p.ShowName, p.Device, p.Sort, p.Status)
	if err != nil {
		return err
	}
	*p = *row
	return nil
}

// PayTypeUpdate 更新支付方式的若干列。返回是否命中。
func PayTypeUpdate(ctx context.Context, q db.Querier, id int, f Fields) (bool, error) {
	return updateFields(ctx, q, "pay_types", payTypeUpdatable, f, "", "id = ?", id)
}

// PayTypeDelete 删除支付方式，返回是否命中；仍被通道/轮询组引用时返回外键冲突错误。
func PayTypeDelete(ctx context.Context, q db.Querier, id int) (bool, error) {
	return hit(ctx, q, `DELETE FROM pay_types WHERE id = $1`, id)
}
