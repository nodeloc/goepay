package importer

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// Row 是源库的一行：列名 → 文本值，nil 表示 NULL。
//
// 导入器只按列名取值，源库缺少的列一律当作 NULL 处理，因此同一套映射逻辑可以兼容易支付不同版本的表结构。
type Row map[string]*string

// Has 判断该行是否带有某列（区分「列不存在」与「列为 NULL」）。
func (r Row) Has(col string) bool { _, ok := r[col]; return ok }

// IsNull 列不存在或为 NULL。
func (r Row) IsNull(col string) bool { return r[col] == nil }

// Str 返回列的文本值；NULL 或列不存在时返回空串。
func (r Row) Str(col string) string {
	if v := r[col]; v != nil {
		return *v
	}
	return ""
}

// Trim 返回去掉首尾空白的文本值。
func (r Row) Trim(col string) string { return strings.TrimSpace(r.Str(col)) }

// Int 把列解析为整数；NULL、空串或非数字返回 0。
func (r Row) Int(col string) int64 {
	n, _ := strconv.ParseInt(strings.TrimSpace(r.Str(col)), 10, 64)
	return n
}

// IntOr 与 Int 相同，但列不存在或为 NULL 时返回 def。
func (r Row) IntOr(col string, def int64) int64 {
	if r.IsNull(col) {
		return def
	}
	n, err := strconv.ParseInt(strings.TrimSpace(r.Str(col)), 10, 64)
	if err != nil {
		return def
	}
	return n
}

// Source 抽象「读取源数据」：导入逻辑只依赖这个接口，测试用内存实现驱动，线上用 MySQL 实现。
// table 一律是不带前缀的表名（如 "order"、"user"）。
type Source interface {
	// HasTable 判断源库是否存在某张表。
	HasTable(ctx context.Context, table string) (bool, error)
	// Each 按 orderBy（逗号分隔的列名，升序）逐行回调；回调返回错误时中止并原样返回。
	Each(ctx context.Context, table, orderBy string, fn func(Row) error) error
	// Tables 返回源库中带有约定前缀的全部表（去掉前缀）及其行数，用于报告「未迁移的表」。
	Tables(ctx context.Context) (map[string]int64, error)
	Close() error
}

// MemSource 是内存中的源数据：表名（不带前缀）→ 行。用于测试，也可用于把别处整理好的数据交给导入器。
// Each 会按 orderBy 排序（数值列按数值比较），不要求调用方预先排好。
type MemSource map[string][]Row

// RowOf 用「列名, 值, 列名, 值…」构造一行；值为 nil 表示 NULL，其它值按 fmt.Sprint 转成文本。
func RowOf(pairs ...any) Row {
	if len(pairs)%2 != 0 {
		panic("importer: RowOf 需要成对的列名与值")
	}
	r := make(Row, len(pairs)/2)
	for i := 0; i < len(pairs); i += 2 {
		col, ok := pairs[i].(string)
		if !ok {
			panic("importer: RowOf 的列名必须是字符串")
		}
		if pairs[i+1] == nil {
			r[col] = nil
			continue
		}
		s := fmt.Sprint(pairs[i+1])
		r[col] = &s
	}
	return r
}

// HasTable 实现 Source。
func (m MemSource) HasTable(_ context.Context, table string) (bool, error) {
	_, ok := m[table]
	return ok, nil
}

// Each 实现 Source。
func (m MemSource) Each(ctx context.Context, table, orderBy string, fn func(Row) error) error {
	rows, ok := m[table]
	if !ok {
		return fmt.Errorf("源数据中没有表 %s", table)
	}
	sorted := append([]Row(nil), rows...)
	if cols := splitCSV(orderBy); len(cols) > 0 {
		sort.SliceStable(sorted, func(i, j int) bool {
			for _, c := range cols {
				a, b := sorted[i].Str(c), sorted[j].Str(c)
				if a == b {
					continue
				}
				an, aerr := strconv.ParseInt(a, 10, 64)
				bn, berr := strconv.ParseInt(b, 10, 64)
				if aerr == nil && berr == nil {
					return an < bn
				}
				return a < b
			}
			return false
		})
	}
	for _, r := range sorted {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := fn(r); err != nil {
			return err
		}
	}
	return nil
}

// Tables 实现 Source。
func (m MemSource) Tables(_ context.Context) (map[string]int64, error) {
	out := make(map[string]int64, len(m))
	for t, rows := range m {
		out[t] = int64(len(rows))
	}
	return out, nil
}

// Close 实现 Source。
func (m MemSource) Close() error { return nil }
