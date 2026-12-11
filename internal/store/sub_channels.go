package store

import (
	"context"
	"strings"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
)

// 子通道（sub_channels）：商户挂在平台通道下的自有参数。Config 为密文原值，加解密在 service 层。

var subChannelUpdatable = updatable[model.SubChannel]("id", "channel_id", "merchant_id", "source", "created_at", "updated_at")

// SubChannelGet 按 ID 查询子通道。
func SubChannelGet(ctx context.Context, q db.Querier, id int64) (*model.SubChannel, error) {
	return getOne[model.SubChannel](ctx, q, `SELECT `+cols[model.SubChannel]()+` FROM sub_channels WHERE id = $1`, id)
}

// SubChannelsEnabled 返回全部已启用的子通道（供交易的路由缓存整表加载），按 id 升序。
func SubChannelsEnabled(ctx context.Context, q db.Querier) ([]model.SubChannel, error) {
	return getAll[model.SubChannel](ctx, q,
		`SELECT `+cols[model.SubChannel]()+` FROM sub_channels WHERE status = 1 ORDER BY id`)
}

// SubChannelsByMerchant 返回某商户的全部子通道，按 id 升序。
func SubChannelsByMerchant(ctx context.Context, q db.Querier, merchantID int64) ([]model.SubChannel, error) {
	return getAll[model.SubChannel](ctx, q,
		`SELECT `+cols[model.SubChannel]()+` FROM sub_channels WHERE merchant_id = $1 ORDER BY id`, merchantID)
}

// SubChannelInsert 插入子通道并回填 s。(merchant_id, channel_id, name) 重复时原样返回唯一冲突错误。
func SubChannelInsert(ctx context.Context, q db.Querier, s *model.SubChannel) error {
	row, err := getOne[model.SubChannel](ctx, q, `
		INSERT INTO sub_channels (
			channel_id, merchant_id, name, status, weight, pay_min, pay_max, config, source, remark, review_note,
			created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, COALESCE($12, now()), COALESCE($12, now()))
		RETURNING `+cols[model.SubChannel](),
		s.ChannelID, s.MerchantID, s.Name, s.Status, s.Weight, s.PayMin, s.PayMax, s.Config, s.Source, s.Remark, s.ReviewNote,
		nullTime(s.CreatedAt))
	if err != nil {
		return err
	}
	*s = *row
	return nil
}

// SubChannelUpdate 更新子通道的若干列并刷新 updated_at。返回是否命中。
func SubChannelUpdate(ctx context.Context, q db.Querier, id int64, f Fields) (bool, error) {
	return updateFields(ctx, q, "sub_channels", subChannelUpdatable, f, "updated_at", "id = ?", id)
}

// SubChannelDelete 删除子通道，返回是否命中。是否允许删除（有没有订单用过它）由 service 判断。
func SubChannelDelete(ctx context.Context, q db.Querier, id int64) (bool, error) {
	return hit(ctx, q, `DELETE FROM sub_channels WHERE id = $1`, id)
}

// SubChannelInUse 判断是否有订单使用过该子通道（命中 orders_sub_channel_idx）。
func SubChannelInUse(ctx context.Context, q db.Querier, id int64) (bool, error) {
	return scalar[bool](ctx, q, `SELECT EXISTS (SELECT 1 FROM orders WHERE sub_channel_id = $1)`, id)
}

// SubChannelFilter 是子通道列表的过滤条件；零值字段不参与过滤。
type SubChannelFilter struct {
	MerchantID int64
	ChannelID  int64
	Status     *int16
	Source     *int16
	Keyword    string // 模糊匹配名称；纯数字时同时精确匹配 ID
}

// SubChannelList 分页查询子通道，按 id 倒序。
func SubChannelList(ctx context.Context, q db.Querier, f SubChannelFilter, p Page) ([]model.SubChannel, int64, error) {
	var w where
	if f.MerchantID != 0 {
		w.add("merchant_id = ?", f.MerchantID)
	}
	if f.ChannelID != 0 {
		w.add("channel_id = ?", f.ChannelID)
	}
	if f.Status != nil {
		w.add("status = ?", *f.Status)
	}
	if f.Source != nil {
		w.add("source = ?", *f.Source)
	}
	if kw := strings.TrimSpace(f.Keyword); kw != "" {
		w.add("(id::text = ? OR name ILIKE ?)", kw, likePattern(kw))
	}
	return listPage[model.SubChannel](ctx, q, cols[model.SubChannel](), "sub_channels", &w, " ORDER BY id DESC", p)
}

// SubChannelPendingCount 返回待审核的子通道数量（后台角标用）。
func SubChannelPendingCount(ctx context.Context, q db.Querier) (int64, error) {
	return scalar[int64](ctx, q, `SELECT count(*) FROM sub_channels WHERE status = 2`)
}

// ChannelSetFeatures 更新通道的分账 / 子通道开关（0003 追加的三列）并刷新 updated_at；nil 表示不修改。返回是否命中。
func ChannelSetFeatures(ctx context.Context, q db.Querier, id int64, profitSharing, subRequired, subSelfService *bool) (bool, error) {
	f := Fields{}
	if profitSharing != nil {
		f["profit_sharing"] = *profitSharing
	}
	if subRequired != nil {
		f["sub_required"] = *subRequired
	}
	if subSelfService != nil {
		f["sub_self_service"] = *subSelfService
	}
	return updateFields(ctx, q, "channels", channelUpdatable, f, "updated_at", "id = ?", id)
}
