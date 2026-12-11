package store

import (
	"context"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
)

var wxAccountUpdatable = updatable[model.WxAccount]("id", "created_at")

// WxAccountGet 按 ID 查询公众号/小程序。AppSecret 为密文原值。
func WxAccountGet(ctx context.Context, q db.Querier, id int64) (*model.WxAccount, error) {
	return getOne[model.WxAccount](ctx, q, `SELECT `+cols[model.WxAccount]()+` FROM wx_accounts WHERE id = $1`, id)
}

// WxAccountGetByAppID 按 appid 查询（同一 appid 登记多条时取 id 最小的）。
func WxAccountGetByAppID(ctx context.Context, q db.Querier, appID string) (*model.WxAccount, error) {
	return getOne[model.WxAccount](ctx, q,
		`SELECT `+cols[model.WxAccount]()+` FROM wx_accounts WHERE appid = $1 ORDER BY id LIMIT 1`, appID)
}

// WxAccountList 列出公众号/小程序（数量很少，不分页）；kind 非 nil 时按类型过滤（0 公众号 1 小程序）。
func WxAccountList(ctx context.Context, q db.Querier, kind *int16) ([]model.WxAccount, error) {
	if kind != nil {
		return getAll[model.WxAccount](ctx, q,
			`SELECT `+cols[model.WxAccount]()+` FROM wx_accounts WHERE kind = $1 ORDER BY id`, *kind)
	}
	return getAll[model.WxAccount](ctx, q, `SELECT `+cols[model.WxAccount]()+` FROM wx_accounts ORDER BY id`)
}

// WxAccountInsert 插入公众号/小程序并回填 a（ID 为 0 时由序列分配）。AppSecret 原样写入（应已是密文）。
func WxAccountInsert(ctx context.Context, q db.Querier, a *model.WxAccount) error {
	row, err := getOne[model.WxAccount](ctx, q, `
		INSERT INTO wx_accounts (id, kind, name, appid, appsecret, status, created_at)
		VALUES (COALESCE($1, nextval(pg_get_serial_sequence('wx_accounts', 'id'))), $2, $3, $4, $5, $6, COALESCE($7, now()))
		RETURNING `+cols[model.WxAccount](),
		nullID(a.ID), a.Kind, a.Name, a.AppID, a.AppSecret, a.Status, nullTime(a.CreatedAt))
	if err != nil {
		return err
	}
	*a = *row
	return nil
}

// WxAccountUpdate 更新若干列。返回是否命中。
func WxAccountUpdate(ctx context.Context, q db.Querier, id int64, f Fields) (bool, error) {
	return updateFields(ctx, q, "wx_accounts", wxAccountUpdatable, f, "", "id = ?", id)
}

// WxAccountDelete 删除公众号/小程序，返回是否命中；仍被通道绑定时返回外键冲突错误。
func WxAccountDelete(ctx context.Context, q db.Querier, id int64) (bool, error) {
	return hit(ctx, q, `DELETE FROM wx_accounts WHERE id = $1`, id)
}
