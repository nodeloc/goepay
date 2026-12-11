package store

import (
	"context"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
)

var announcementUpdatable = updatable[model.Announcement]("id", "created_at")

// AnnouncementGet 按 ID 查询公告。
func AnnouncementGet(ctx context.Context, q db.Querier, id int64) (*model.Announcement, error) {
	return getOne[model.Announcement](ctx, q, `SELECT `+cols[model.Announcement]()+` FROM announcements WHERE id = $1`, id)
}

// AnnouncementList 列出全部公告（后台用，数量很少不分页），按 sort 升序、id 倒序。
func AnnouncementList(ctx context.Context, q db.Querier) ([]model.Announcement, error) {
	return getAll[model.Announcement](ctx, q, `SELECT `+cols[model.Announcement]()+` FROM announcements ORDER BY sort, id DESC`)
}

// AnnouncementListActive 列出已启用的公告（商户中心展示用）。
func AnnouncementListActive(ctx context.Context, q db.Querier) ([]model.Announcement, error) {
	return getAll[model.Announcement](ctx, q,
		`SELECT `+cols[model.Announcement]()+` FROM announcements WHERE status = 1 ORDER BY sort, id DESC`)
}

// AnnouncementInsert 新增公告并回填 a。
func AnnouncementInsert(ctx context.Context, q db.Querier, a *model.Announcement) error {
	row, err := getOne[model.Announcement](ctx, q, `
		INSERT INTO announcements (content, color, sort, status, created_at)
		VALUES ($1, $2, $3, $4, COALESCE($5, now()))
		RETURNING `+cols[model.Announcement](), a.Content, a.Color, a.Sort, a.Status, nullTime(a.CreatedAt))
	if err != nil {
		return err
	}
	*a = *row
	return nil
}

// AnnouncementUpdate 更新公告的若干列（content / color / sort / status）。返回是否命中。
func AnnouncementUpdate(ctx context.Context, q db.Querier, id int64, f Fields) (bool, error) {
	return updateFields(ctx, q, "announcements", announcementUpdatable, f, "", "id = ?", id)
}

// AnnouncementDelete 删除公告，返回是否命中。
func AnnouncementDelete(ctx context.Context, q db.Querier, id int64) (bool, error) {
	return hit(ctx, q, `DELETE FROM announcements WHERE id = $1`, id)
}
