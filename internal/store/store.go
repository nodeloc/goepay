// Package store 是全部表的 SQL 访问层，按聚合分文件（merchants.go、orders.go …）。
//
// 约定（新增表/新增查询请保持一致）：
//
//   - 所有函数是包级函数，第二个参数是 db.Querier：传连接池即自动提交，传 pgx.Tx 即参与事务；
//   - 命名：<聚合><动作>，如 MerchantGet / MerchantGetForUpdate / OrderInsert / OrderList / RefundMarkSuccess；
//   - 查不到返回 ErrNotFound（errors.Is 判断）；唯一冲突原样返回 pg 错误，用 db.IsUniqueViolation 判断；
//   - XxxGetForUpdate 必须在事务内调用（行锁随事务结束释放）；
//   - 状态迁移类更新（XxxMarkYyy）都带「原状态」条件，返回 hit=false 表示条件不满足（已被并发处理），由 service 决定如何处理；
//   - 通用更新 XxxUpdate(ctx, q, id, Fields{...}) 只允许白名单列；余额、主键、创建时间等不在白名单内；
//   - 列表查询 XxxList(ctx, q, XxxFilter, Page) 返回 (items, total, err)：WHERE 全部参数化，排序字段走白名单，
//     过滤条件与 migrations 里的索引对应；数据量大的表（orders / refunds / balance_records / audit_logs …）
//     请由调用方传入时间范围；
//   - 密文列（merchants.api_key、channels.config、*.totp_secret、wx_accounts.appsecret、sys_config 的 is_secret 项）
//     在本层只存取原值，加解密由 service 层用 secret.Box 完成；
//   - 本层不写业务规则，不调用其它 service。
//
// 结构体与列的映射靠 model 上的 `db` tag：列清单由反射生成（cols[T]()），扫描用 pgx.RowToStructByName，
// 因此给表加列时只需改迁移 + model 结构体。store_test 里有「结构体字段 == 表的列」的一致性测试。
package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/db"
)

// ErrNotFound 表示按键查询无结果。
var ErrNotFound = errors.New("store: 记录不存在")

// 分页默认值。
const (
	DefaultPageSize = 20
	MaxPageSize     = 100
)

// Page 是列表分页参数；零值等价于第 1 页、每页 20 条。
type Page struct {
	Page int // 从 1 起
	Size int // 最大 100
}

// Normalize 返回修正后的分页参数。
func (p Page) Normalize() Page {
	if p.Page < 1 {
		p.Page = 1
	}
	if p.Size < 1 {
		p.Size = DefaultPageSize
	}
	if p.Size > MaxPageSize {
		p.Size = MaxPageSize
	}
	return p
}

func (p Page) limitOffset() (limit, offset int) {
	p = p.Normalize()
	return p.Size, (p.Page - 1) * p.Size
}

// TimeRange 是半开区间 [From, To)；零值的一端表示不限。
type TimeRange struct {
	From time.Time
	To   time.Time
}

// Fields 是通用更新的「列名 → 新值」表；列名必须在对应表的可更新白名单内。
type Fields map[string]any

// ---------------------------------------------------------------- 列清单（反射 + 缓存）

var colCache sync.Map // reflect.Type -> []string

// columns 返回结构体 T 的全部列名（按字段顺序）。
func columns[T any]() []string {
	rt := reflect.TypeFor[T]()
	if v, ok := colCache.Load(rt); ok {
		return v.([]string)
	}
	var out []string
	for i := 0; i < rt.NumField(); i++ {
		tag := rt.Field(i).Tag.Get("db")
		if tag == "" || tag == "-" {
			continue
		}
		out = append(out, tag)
	}
	colCache.Store(rt, out)
	return out
}

// cols 返回 "a, b, c" 形式的列清单，用于 SELECT / RETURNING。
func cols[T any]() string { return strings.Join(columns[T](), ", ") }

// colsAs 返回带表别名的列清单："o.a, o.b"。
func colsAs[T any](alias string) string {
	cs := columns[T]()
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = alias + "." + c
	}
	return strings.Join(out, ", ")
}

// updatable 由列清单去掉不可更新的列，得到通用更新白名单。
func updatable[T any](deny ...string) map[string]bool {
	m := map[string]bool{}
	for _, c := range columns[T]() {
		m[c] = true
	}
	for _, d := range deny {
		delete(m, d)
	}
	return m
}

// ---------------------------------------------------------------- 查询助手

// getOne 查询单行并扫描到 *T；无结果返回 ErrNotFound。
func getOne[T any](ctx context.Context, q db.Querier, sql string, args ...any) (*T, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	v, err := pgx.CollectExactlyOneRow(rows, pgx.RowToAddrOfStructByName[T])
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return v, nil
}

// getAll 查询多行；无结果返回空切片（非 nil，便于 JSON 输出 []）。
func getAll[T any](ctx context.Context, q db.Querier, sql string, args ...any) ([]T, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByName[T])
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = []T{}
	}
	return out, nil
}

// execN 执行写语句并返回受影响行数。
func execN(ctx context.Context, q db.Querier, sql string, args ...any) (int64, error) {
	tag, err := q.Exec(ctx, sql, args...)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// hit 执行写语句并返回是否命中至少一行。
func hit(ctx context.Context, q db.Querier, sql string, args ...any) (bool, error) {
	n, err := execN(ctx, q, sql, args...)
	return n > 0, err
}

// scalar 查询单个标量；无结果返回 ErrNotFound。
func scalar[T any](ctx context.Context, q db.Querier, sql string, args ...any) (T, error) {
	var v T
	err := q.QueryRow(ctx, sql, args...).Scan(&v)
	if errors.Is(err, pgx.ErrNoRows) {
		return v, ErrNotFound
	}
	return v, err
}

// optional 把 ErrNotFound 转成 (nil, nil)，用于「可能不存在」的查询。
func optional[T any](v *T, err error) (*T, error) {
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	return v, err
}

// ---------------------------------------------------------------- 动态 WHERE

// where 累积 AND 条件与参数。条件里用 ? 作占位符，由 add 依次替换成 $n，
// 因此条件文本中不得出现字面量问号（如 jsonb 的 ? 运算符）。
type where struct {
	conds []string
	args  []any
}

// add 追加一个条件：w.add("merchant_id = ?", id)；w.add("(a ILIKE ? OR b ILIKE ?)", kw, kw)。
func (w *where) add(cond string, args ...any) {
	var b strings.Builder
	n := 0
	for i := 0; i < len(cond); i++ {
		if cond[i] == '?' {
			if n >= len(args) {
				panic("store: 占位符数量多于参数：" + cond)
			}
			w.args = append(w.args, args[n])
			n++
			b.WriteByte('$')
			b.WriteString(strconv.Itoa(len(w.args)))
			continue
		}
		b.WriteByte(cond[i])
	}
	if n != len(args) {
		panic("store: 参数数量多于占位符：" + cond)
	}
	w.conds = append(w.conds, b.String())
}

// timeRange 追加时间范围条件（半开区间）。
func (w *where) timeRange(col string, r TimeRange) {
	if !r.From.IsZero() {
		w.add(col+" >= ?", r.From)
	}
	if !r.To.IsZero() {
		w.add(col+" < ?", r.To)
	}
}

// sql 返回 " WHERE a AND b"；没有条件时返回空串。
func (w *where) sql() string {
	if len(w.conds) == 0 {
		return ""
	}
	return " WHERE " + strings.Join(w.conds, " AND ")
}

// next 追加一个参数并返回它的占位符（$n），用于 LIMIT / OFFSET 等。
func (w *where) next(arg any) string {
	w.args = append(w.args, arg)
	return "$" + strconv.Itoa(len(w.args))
}

// likePattern 把用户输入转成 ILIKE 的「包含」模式，并转义 % _ \。
func likePattern(kw string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(kw) + "%"
}

// orderBy 把调用方传入的排序键映射为白名单内的 ORDER BY 表达式。
// key 形如 "created_at" 或 "-created_at"（前缀 - 表示降序）；不在白名单内则用 def。
func orderBy(key string, allowed map[string]string, def string) string {
	desc := strings.HasPrefix(key, "-")
	expr, ok := allowed[strings.TrimPrefix(key, "-")]
	if !ok {
		return " ORDER BY " + def
	}
	if desc {
		return " ORDER BY " + expr + " DESC"
	}
	return " ORDER BY " + expr + " ASC"
}

// listPage 执行「总数 + 当前页」两条查询。from 形如 "orders" 或 "orders o JOIN ..."；selectCols 为列清单。
func listPage[T any](ctx context.Context, q db.Querier, selectCols, from string, w *where, order string, p Page) ([]T, int64, error) {
	total, err := scalar[int64](ctx, q, "SELECT count(*) FROM "+from+w.sql(), w.args...)
	if err != nil {
		return nil, 0, err
	}
	if total == 0 {
		return []T{}, 0, nil
	}
	limit, offset := p.limitOffset()
	// 复制一份，避免污染调用方的 where（count 之后再追加分页参数）
	pw := where{conds: w.conds, args: append([]any(nil), w.args...)}
	sql := "SELECT " + selectCols + " FROM " + from + pw.sql() + order +
		" LIMIT " + pw.next(limit) + " OFFSET " + pw.next(offset)
	items, err := getAll[T](ctx, q, sql, pw.args...)
	if err != nil {
		return nil, 0, err
	}
	return items, total, nil
}

// ---------------------------------------------------------------- 通用更新

// updateFields 生成并执行 UPDATE table SET ... WHERE <cond>；列名必须在 allowed 内。
// touch 非空时同时把该列置为 now()（通常是 updated_at）。返回是否命中。
func updateFields(ctx context.Context, q db.Querier, table string, allowed map[string]bool, f Fields, touch string, cond string, condArgs ...any) (bool, error) {
	if len(f) == 0 && touch == "" {
		return false, errors.New("store: 没有要更新的字段")
	}
	keys := make([]string, 0, len(f))
	for k := range f {
		if !allowed[k] {
			return false, fmt.Errorf("store: %s.%s 不允许通过通用更新修改", table, k)
		}
		keys = append(keys, k)
	}
	sort.Strings(keys) // 固定顺序，SQL 文本稳定，便于语句缓存
	var w where
	sets := make([]string, 0, len(keys)+1)
	for _, k := range keys {
		sets = append(sets, k+" = "+w.next(f[k]))
	}
	if touch != "" {
		if _, dup := f[touch]; !dup {
			sets = append(sets, touch+" = now()")
		}
	}
	w.add(cond, condArgs...)
	return hit(ctx, q, "UPDATE "+table+" SET "+strings.Join(sets, ", ")+w.sql(), w.args...)
}

// ---------------------------------------------------------------- 小工具

// nullTime 把零值时间转成 NULL（配合 COALESCE($n, now()) 使用列默认值）。
func nullTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// nullID 把 0 转成 NULL（配合 COALESCE($n, nextval(...)) 使用自增主键）。
func nullID(id int64) *int64 {
	if id == 0 {
		return nil
	}
	return &id
}

// jsonOr 保证写入 JSONB 的内容非空：空值用 def（如 "{}"、"[]"）。
func jsonOr(raw json.RawMessage, def string) string {
	if len(raw) == 0 {
		return def
	}
	return string(raw)
}

// strsOr 保证写入 TEXT[] 的切片非 nil。
func strsOr(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// identityTables 是允许 SyncIdentity 处理的「表 → 自增列」白名单。
var identityTables = map[string]string{
	"admin_users": "id", "pay_types": "id", "wx_accounts": "id", "channels": "id",
	"channel_rolls": "id", "merchant_groups": "id", "merchants": "id",
}

// RegisterIdentityTable 把新表加入 SyncIdentity 的白名单（后续迁移新增「可指定主键」的表时调用）。
func RegisterIdentityTable(table, column string) { identityTables[table] = column }

// SyncIdentity 把自增序列推进到当前最大主键之后。导入器按原主键写入数据后必须调用，否则后续插入会主键冲突。
// merchants 的序列不会低于 1000（pid 起始值）。
func SyncIdentity(ctx context.Context, q db.Querier, table string) error {
	col, ok := identityTables[table]
	if !ok {
		return fmt.Errorf("store: 表 %s 不支持 SyncIdentity", table)
	}
	floor := 0
	if table == "merchants" {
		floor = 999
	}
	// 表名/列名来自白名单，可安全拼接
	sql := fmt.Sprintf(`SELECT setval(pg_get_serial_sequence('%s', '%s'), GREATEST((SELECT COALESCE(max(%s), 0) FROM %s), %d, 1))`,
		table, col, col, table, floor)
	_, err := q.Exec(ctx, sql)
	return err
}
