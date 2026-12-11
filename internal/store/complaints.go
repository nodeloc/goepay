package store

import (
	"context"
	"time"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
)

// complaintRow 在 Complaint 之外多带一个「是否新插入」标记。
type complaintRow struct {
	model.Complaint
	Inserted bool `db:"inserted"`
}

// ComplaintUpsert 按（通道，上游投诉单号）写入投诉并回填 c，返回是否为新建。
//
// 已存在时只同步上游会变化的内容：status、detail、updated_at；merchant_id / trade_no 仅在原值为空时补上
// （首次同步时可能还关联不到订单）。其余字段保持首次写入的值。
func ComplaintUpsert(ctx context.Context, q db.Querier, c *model.Complaint) (created bool, err error) {
	row, err := getOne[complaintRow](ctx, q, `
		INSERT INTO complaints (
			channel_id, merchant_id, trade_no, third_id, kind, title, content, phone, amount, status, detail, created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11::jsonb, COALESCE($12, now()), now())
		ON CONFLICT (channel_id, third_id) DO UPDATE SET
			status = EXCLUDED.status,
			detail = EXCLUDED.detail,
			merchant_id = CASE WHEN complaints.merchant_id = 0 THEN EXCLUDED.merchant_id ELSE complaints.merchant_id END,
			trade_no = CASE WHEN complaints.trade_no = '' THEN EXCLUDED.trade_no ELSE complaints.trade_no END,
			updated_at = now()
		RETURNING `+cols[model.Complaint]()+`, (xmax = 0) AS inserted`,
		c.ChannelID, c.MerchantID, c.TradeNo, c.ThirdID, c.Kind, c.Title, c.Content, c.Phone, c.Amount, c.Status,
		jsonOr(c.Detail, "{}"), nullTime(c.CreatedAt))
	if err != nil {
		return false, err
	}
	*c = row.Complaint
	return row.Inserted, nil
}

// ComplaintGet 按 ID 查询投诉。
func ComplaintGet(ctx context.Context, q db.Querier, id int64) (*model.Complaint, error) {
	return getOne[model.Complaint](ctx, q, `SELECT `+cols[model.Complaint]()+` FROM complaints WHERE id = $1`, id)
}

// ComplaintGetByThirdID 按（通道，上游投诉单号）查询。
func ComplaintGetByThirdID(ctx context.Context, q db.Querier, channelID int64, thirdID string) (*model.Complaint, error) {
	return getOne[model.Complaint](ctx, q,
		`SELECT `+cols[model.Complaint]()+` FROM complaints WHERE channel_id = $1 AND third_id = $2`, channelID, thirdID)
}

// ComplaintSetStatus 更新投诉状态并刷新 updated_at。返回是否命中。
func ComplaintSetStatus(ctx context.Context, q db.Querier, id int64, status int16) (bool, error) {
	return hit(ctx, q, `UPDATE complaints SET status = $2, updated_at = now() WHERE id = $1`, id, status)
}

// ComplaintFilter 是投诉列表的过滤条件；零值字段不参与过滤。
// MerchantID 命中 complaints_merchant_idx；Status 命中 complaints_status_idx。
type ComplaintFilter struct {
	MerchantID int64
	ChannelID  int64
	Status     *int16
	TradeNo    string
	ThirdID    string
	Created    TimeRange
	Sort       string // created_at（投诉时间）/ id，前缀 - 为降序；空串为 -id（兼容旧行为）
}

var complaintSorts = map[string]string{"created_at": "created_at", "id": "id"}

// ComplaintList 分页查询投诉，默认按 id 倒序（f.Sort 可改为按投诉时间排序，同一时间再按 id 倒序）。
func ComplaintList(ctx context.Context, q db.Querier, f ComplaintFilter, p Page) ([]model.Complaint, int64, error) {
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
	if f.TradeNo != "" {
		w.add("trade_no = ?", f.TradeNo)
	}
	if f.ThirdID != "" {
		w.add("third_id = ?", f.ThirdID)
	}
	w.timeRange("created_at", f.Created)
	return listPage[model.Complaint](ctx, q, cols[model.Complaint](), "complaints", &w, orderBy(f.Sort, complaintSorts, "id DESC")+", id DESC", p)
}

// ComplaintCountByStatus 返回某状态的投诉数量（merchantID 为 0 表示全部商户；仪表盘「待处理投诉」角标用）。
func ComplaintCountByStatus(ctx context.Context, q db.Querier, merchantID int64, status int16) (int64, error) {
	if merchantID != 0 {
		return scalar[int64](ctx, q, `SELECT count(*) FROM complaints WHERE merchant_id = $1 AND status = $2`, merchantID, status)
	}
	return scalar[int64](ctx, q, `SELECT count(*) FROM complaints WHERE status = $1`, status)
}

// ---------------------------------------------------------------- complaint_replies

// ComplaintReplyInsert 写入一条投诉回复并回填 r。Images 为空时写入 []。
func ComplaintReplyInsert(ctx context.Context, q db.Querier, r *model.ComplaintReply) error {
	row, err := getOne[model.ComplaintReply](ctx, q, `
		INSERT INTO complaint_replies (complaint_id, author_type, author, content, images, created_at)
		VALUES ($1, $2, $3, $4, $5::jsonb, COALESCE($6, now()))
		RETURNING `+cols[model.ComplaintReply](),
		r.ComplaintID, r.AuthorType, r.Author, r.Content, jsonOr(r.Images, "[]"), nullTime(r.CreatedAt))
	if err != nil {
		return err
	}
	*r = *row
	return nil
}

// ComplaintRepliesList 返回某投诉的全部回复（命中 complaint_replies_cid_idx），按 id 升序。
func ComplaintRepliesList(ctx context.Context, q db.Querier, complaintID int64) ([]model.ComplaintReply, error) {
	return getAll[model.ComplaintReply](ctx, q,
		`SELECT `+cols[model.ComplaintReply]()+` FROM complaint_replies WHERE complaint_id = $1 ORDER BY id`, complaintID)
}

// ComplaintsOpenSince 返回 since 之后更新过、尚未完成的投诉（同步任务用来回查上游状态），按 id 升序。
func ComplaintsOpenSince(ctx context.Context, q db.Querier, since time.Time, limit int) ([]model.Complaint, error) {
	return getAll[model.Complaint](ctx, q, `
		SELECT `+cols[model.Complaint]()+` FROM complaints
		WHERE status IN (0, 1) AND updated_at >= $1
		ORDER BY id LIMIT $2`, since, maxLimit(limit))
}
