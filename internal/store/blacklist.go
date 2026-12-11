package store

import (
	"context"
	"strings"
	"time"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
)

// BlacklistAdd 加入黑名单并回填 b；(kind, content) 已存在时覆盖备注与过期时间。ExpireAt 为 nil 表示永久。
func BlacklistAdd(ctx context.Context, q db.Querier, b *model.Blacklist) error {
	row, err := getOne[model.Blacklist](ctx, q, `
		INSERT INTO blacklist (kind, content, remark, expire_at) VALUES ($1, $2, $3, $4)
		ON CONFLICT (kind, content) DO UPDATE SET remark = EXCLUDED.remark, expire_at = EXCLUDED.expire_at
		RETURNING `+cols[model.Blacklist](), b.Kind, b.Content, b.Remark, b.ExpireAt)
	if err != nil {
		return err
	}
	*b = *row
	return nil
}

// BlacklistExists 判断 (kind, content) 是否在黑名单内且未过期（命中唯一索引）。
func BlacklistExists(ctx context.Context, q db.Querier, kind int16, content string, now time.Time) (bool, error) {
	if content == "" {
		return false, nil
	}
	return scalar[bool](ctx, q, `
		SELECT EXISTS (
			SELECT 1 FROM blacklist WHERE kind = $1 AND content = $2 AND (expire_at IS NULL OR expire_at > $3)
		)`, kind, content, now)
}

// BlacklistAllActive 返回全部未过期的黑名单（供进程内缓存加载）。
func BlacklistAllActive(ctx context.Context, q db.Querier, now time.Time) ([]model.Blacklist, error) {
	return getAll[model.Blacklist](ctx, q,
		`SELECT `+cols[model.Blacklist]()+` FROM blacklist WHERE expire_at IS NULL OR expire_at > $1 ORDER BY id`, now)
}

// BlacklistFilter 是黑名单列表的过滤条件。
type BlacklistFilter struct {
	Kind    *int16
	Keyword string // 模糊匹配内容或备注
}

// BlacklistList 分页查询黑名单，按 id 倒序。
func BlacklistList(ctx context.Context, q db.Querier, f BlacklistFilter, p Page) ([]model.Blacklist, int64, error) {
	var w where
	if f.Kind != nil {
		w.add("kind = ?", *f.Kind)
	}
	if kw := strings.TrimSpace(f.Keyword); kw != "" {
		pat := likePattern(kw)
		w.add("(content ILIKE ? OR remark ILIKE ?)", pat, pat)
	}
	return listPage[model.Blacklist](ctx, q, cols[model.Blacklist](), "blacklist", &w, " ORDER BY id DESC", p)
}

// BlacklistDelete 按 ID 移出黑名单，返回是否命中。
func BlacklistDelete(ctx context.Context, q db.Querier, id int64) (bool, error) {
	return hit(ctx, q, `DELETE FROM blacklist WHERE id = $1`, id)
}

// BlacklistDeleteExpired 清理已过期的黑名单（cleanup 任务用），返回删除行数。
func BlacklistDeleteExpired(ctx context.Context, q db.Querier, now time.Time) (int64, error) {
	return execN(ctx, q, `DELETE FROM blacklist WHERE expire_at IS NOT NULL AND expire_at <= $1`, now)
}
