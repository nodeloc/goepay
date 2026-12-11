package store

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/db"
)

// truncate 按字符（而非字节）截断字符串，用于写入错误信息等不定长文本。
func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

// strList 查询单列字符串；无结果返回空切片。
func strList(ctx context.Context, q db.Querier, sql string, args ...any) ([]string, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = []string{}
	}
	return out, nil
}

// maxLimit 把 <=0 的 limit 视为「不限」（用一个足够大的数代替，避免拼接不同的 SQL）。
func maxLimit(limit int) int {
	if limit <= 0 {
		return 1 << 30
	}
	return limit
}
