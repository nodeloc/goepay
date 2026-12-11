package store

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
)

// 本文件是管理后台导出（商户、退款）用的流式查询（追加，不改动既有函数）。

// merchantExportWhere 与 MerchantList 的过滤条件一致。
func merchantExportWhere(f MerchantFilter) *where {
	var w where
	if f.ID != 0 {
		w.add("id = ?", f.ID)
	}
	if f.GroupID != nil {
		w.add("group_id = ?", *f.GroupID)
	}
	if f.ParentID != nil {
		w.add("parent_id = ?", *f.ParentID)
	}
	if f.Status != nil {
		w.add("status = ?", *f.Status)
	}
	if kw := strings.TrimSpace(f.Keyword); kw != "" {
		pat := likePattern(kw)
		w.add("(id::text = ? OR email ILIKE ? OR phone ILIKE ? OR qq ILIKE ? OR site_url ILIKE ? OR settle_account ILIKE ? OR remark ILIKE ?)",
			kw, pat, pat, pat, pat, pat, pat)
	}
	w.timeRange("created_at", f.Created)
	return &w
}

// MerchantEach 按 MerchantList 的过滤与排序逐行回调，最多 max 行（max ≤ 0 不限）；fn 返回错误时中止。
func MerchantEach(ctx context.Context, q db.Querier, f MerchantFilter, max int, fn func(*model.Merchant) error) error {
	w := merchantExportWhere(f)
	sql := "SELECT " + cols[model.Merchant]() + " FROM merchants" + w.sql() + orderBy(f.Sort, merchantSorts, "id DESC") + " LIMIT " + w.next(maxLimit(max))
	return eachRow(ctx, q, sql, w.args, fn)
}

// refundExportWhere 与 RefundList 的过滤条件一致。
func refundExportWhere(f RefundFilter) *where {
	var w where
	if f.RefundNo != "" {
		w.add("refund_no = ?", f.RefundNo)
	}
	if f.MerchantID != 0 {
		w.add("merchant_id = ?", f.MerchantID)
	}
	if f.OutRefundNo != "" {
		w.add("out_refund_no = ?", f.OutRefundNo)
	}
	if f.TradeNo != "" {
		w.add("trade_no = ?", f.TradeNo)
	}
	if f.Status != nil {
		w.add("status = ?", *f.Status)
	}
	if len(f.Statuses) > 0 {
		w.add("status = ANY(?)", f.Statuses)
	}
	if f.Source != nil {
		w.add("source = ?", *f.Source)
	}
	w.timeRange("created_at", f.Created)
	return &w
}

// RefundEach 按 RefundList 的过滤与排序逐行回调，最多 max 行（max ≤ 0 不限）；fn 返回错误时中止。
func RefundEach(ctx context.Context, q db.Querier, f RefundFilter, max int, fn func(*model.Refund) error) error {
	w := refundExportWhere(f)
	sql := "SELECT " + cols[model.Refund]() + " FROM refunds" + w.sql() + orderBy(f.Sort, refundSorts, "created_at DESC") + ", refund_no DESC LIMIT " + w.next(maxLimit(max))
	return eachRow(ctx, q, sql, w.args, fn)
}

func eachRow[T any](ctx context.Context, q db.Querier, sql string, args []any, fn func(*T) error) error {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		v, err := pgx.RowToAddrOfStructByName[T](rows)
		if err != nil {
			return err
		}
		if err := fn(v); err != nil {
			return err
		}
	}
	return rows.Err()
}
