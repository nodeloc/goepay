package db

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nodeloc/goepay/migrations"
)

// Migration 是一个迁移文件及其执行状态。
type Migration struct {
	Version   string     // 文件名去掉 .sql，如 0001_init
	AppliedAt *time.Time // nil 表示尚未执行
}

// NoTxMarker 是「不包事务执行」迁移的首行标记，用于 CREATE INDEX CONCURRENTLY 等不能在事务内执行的在线 DDL。
//
// 这类文件的约定：
//   - 每条语句以分号结尾，逐条执行，执行失败时已执行的语句不会回滚，因此每条语句都必须可以重复执行
//     （CREATE INDEX CONCURRENTLY IF NOT EXISTS、DROP INDEX CONCURRENTLY IF EXISTS 等）；
//   - CREATE [UNIQUE] INDEX CONCURRENTLY IF NOT EXISTS 失败后会留下 INVALID 索引，IF NOT EXISTS 会把它当作已存在而跳过。
//     重跑前迁移程序会检测同名的 INVALID 索引并先 DROP INDEX CONCURRENTLY，再重新创建；
//   - 表很小（不足 MigrateOptions.ConcurrentMinRows 行，例如全新安装）时直接在事务内建索引（去掉 CONCURRENTLY），瞬间完成；
//   - 不设置 lock_timeout：CONCURRENTLY 只持有不阻塞读写的锁，等待长事务结束是正常现象。
const NoTxMarker = "-- goepay:no-transaction"

// DefaultLockTimeout 是事务内迁移默认的 lock_timeout。
const DefaultLockTimeout = 5 * time.Second

// MigrateOptions 是迁移参数；零值使用默认。
type MigrateOptions struct {
	// LockTimeout 是事务内迁移的 lock_timeout（SET LOCAL）：DDL 等不到表锁时在这个时间后报错，而不是排在队列里把业务读写一起堵住。
	// 0 使用 DefaultLockTimeout；负数表示不限。
	LockTimeout time.Duration
	// ConcurrentMinRows：无事务迁移里的 CREATE INDEX CONCURRENTLY，目标表行数达到该值才并发创建，否则在事务内直接创建。
	// 0 使用默认 10000；负数表示总是并发创建。
	ConcurrentMinRows int64
}

func (o MigrateOptions) lockTimeout() time.Duration {
	if o.LockTimeout == 0 {
		return DefaultLockTimeout
	}
	return o.LockTimeout
}

func (o MigrateOptions) concurrentMinRows() int64 {
	if o.ConcurrentMinRows == 0 {
		return 10000
	}
	return o.ConcurrentMinRows
}

// Migrate 执行内嵌的全部未执行迁移，返回本次新执行的版本列表。
//
// 并发安全：整个过程持有会话级 advisory lock（按当前 schema 区分），多个进程同时启动只有一个在执行，其余等待后发现已执行。
// 普通迁移文件在独立事务内执行并登记到 schema_migrations，失败则整体回滚该文件；
// 首行为 NoTxMarker 的文件逐条语句、不包事务执行（见 NoTxMarker）。
func Migrate(ctx context.Context, pool *pgxpool.Pool) ([]string, error) {
	return MigrateWith(ctx, pool, MigrateOptions{})
}

// MigrateWith 与 Migrate 相同，但可指定参数。
func MigrateWith(ctx context.Context, pool *pgxpool.Pool, opts MigrateOptions) ([]string, error) {
	return MigrateFSWith(ctx, pool, migrations.FS, opts)
}

// MigrateFS 与 Migrate 相同，但迁移文件来自指定文件系统（测试用）。
func MigrateFS(ctx context.Context, pool *pgxpool.Pool, fsys fs.FS) ([]string, error) {
	return MigrateFSWith(ctx, pool, fsys, MigrateOptions{})
}

// migrateLockPoll 是等待迁移锁时的轮询间隔。
const migrateLockPoll = 200 * time.Millisecond

// MigrateFSWith 与 MigrateWith 相同，但迁移文件来自指定文件系统（测试用）。
func MigrateFSWith(ctx context.Context, pool *pgxpool.Pool, fsys fs.FS, opts MigrateOptions) ([]string, error) {
	files, err := migrationFiles(fsys)
	if err != nil {
		return nil, err
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("db: 获取连接失败：%w", err)
	}
	defer conn.Release()

	// advisory lock 是会话级的，必须在同一连接上加锁与解锁。
	// 用 try + 轮询而不是阻塞的 pg_advisory_lock：阻塞等待的语句会一直持有快照，
	// 而持锁方执行的 CREATE INDEX CONCURRENTLY 要等所有更早的快照结束——两者会互相等待（死锁）。
	const tryLockSQL = `SELECT pg_try_advisory_lock(hashtextextended('goepay:migrate:' || current_schema(), 0))`
	const unlockSQL = `SELECT pg_advisory_unlock(hashtextextended('goepay:migrate:' || current_schema(), 0))`
	for {
		var ok bool
		if err := conn.QueryRow(ctx, tryLockSQL).Scan(&ok); err != nil {
			return nil, fmt.Errorf("db: 获取迁移锁失败：%w", err)
		}
		if ok {
			break
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("db: 等待迁移锁失败：%w", ctx.Err())
		case <-time.After(migrateLockPoll):
		}
	}
	defer func() {
		uctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = conn.Exec(uctx, unlockSQL)
	}()

	if _, err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version    TEXT PRIMARY KEY,
		applied_at timestamptz NOT NULL DEFAULT now()
	)`); err != nil {
		return nil, fmt.Errorf("db: 创建 schema_migrations 失败：%w", err)
	}
	applied, err := appliedVersions(ctx, conn)
	if err != nil {
		return nil, err
	}

	var done []string
	for _, name := range files {
		version := strings.TrimSuffix(name, ".sql")
		if _, ok := applied[version]; ok {
			continue
		}
		sqlBytes, err := fs.ReadFile(fsys, name)
		if err != nil {
			return done, fmt.Errorf("db: 读取迁移 %s 失败：%w", name, err)
		}
		src := string(sqlBytes)
		if isNoTx(src) {
			err = runNoTx(ctx, conn.Conn(), src, version, opts)
		} else {
			err = runInTx(ctx, conn.Conn(), src, version, opts.lockTimeout())
		}
		if err != nil {
			return done, fmt.Errorf("db: 执行迁移 %s 失败：%w", name, lockHint(err, opts))
		}
		done = append(done, version)
	}
	return done, nil
}

// runInTx 在一个事务内执行整个迁移文件并登记。
func runInTx(ctx context.Context, conn *pgx.Conn, src, version string, lockTimeout time.Duration) error {
	return InTx(ctx, conn, func(tx pgx.Tx) error {
		if err := setLockTimeout(ctx, tx, lockTimeout, true); err != nil {
			return err
		}
		// 无参数的 Exec 走简单协议，允许一次执行多条语句。
		if _, err := tx.Exec(ctx, src); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO schema_migrations (version) VALUES ($1)`, version)
		return err
	})
}

// runNoTx 逐条执行无事务迁移，全部成功后登记。
func runNoTx(ctx context.Context, conn *pgx.Conn, src, version string, opts MigrateOptions) error {
	for _, stmt := range splitStatements(src) {
		if err := runNoTxStatement(ctx, conn, stmt, opts); err != nil {
			return fmt.Errorf("%w（语句：%s）", err, abbrev(stmt))
		}
	}
	_, err := conn.Exec(ctx, `INSERT INTO schema_migrations (version) VALUES ($1)`, version)
	return err
}

// createIndexConcurrently 匹配 CREATE [UNIQUE] INDEX CONCURRENTLY IF NOT EXISTS <name> ON [ONLY] <table>。
var createIndexConcurrently = regexp.MustCompile(`(?is)^\s*CREATE\s+(?:UNIQUE\s+)?INDEX\s+(CONCURRENTLY)\s+IF\s+NOT\s+EXISTS\s+([A-Za-z_][A-Za-z0-9_]*)\s+ON\s+(?:ONLY\s+)?([A-Za-z_][A-Za-z0-9_]*)\b`)

func runNoTxStatement(ctx context.Context, conn *pgx.Conn, stmt string, opts MigrateOptions) error {
	stmt = trimLeadingComments(stmt)
	m := createIndexConcurrently.FindStringSubmatchIndex(stmt)
	if m == nil {
		// 其它语句（如 DROP INDEX CONCURRENTLY）原样执行
		_, err := conn.Exec(ctx, stmt)
		return err
	}
	index, table := stmt[m[4]:m[5]], stmt[m[6]:m[7]]

	// 上次失败残留的 INVALID 索引：先删掉，否则 IF NOT EXISTS 会把它当作已存在
	var invalid bool
	err := conn.QueryRow(ctx, `
		SELECT NOT i.indisvalid FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid
		WHERE c.relname = $1 AND c.relnamespace = current_schema()::regnamespace`, index).Scan(&invalid)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return err
	case invalid:
		if _, err := conn.Exec(ctx, `DROP INDEX CONCURRENTLY IF EXISTS `+pgx.Identifier{index}.Sanitize()); err != nil {
			return fmt.Errorf("删除残留的无效索引 %s 失败：%w", index, err)
		}
	}

	// 小表直接在事务内创建：省去 CONCURRENTLY 的多轮等待
	if min := opts.concurrentMinRows(); min > 0 {
		var n int64
		err := conn.QueryRow(ctx, `SELECT count(*) FROM (SELECT 1 FROM `+pgx.Identifier{table}.Sanitize()+` LIMIT $1) t`, min).Scan(&n)
		if err != nil {
			return err
		}
		if n < min {
			plain := stmt[:m[2]] + stmt[m[3]:]
			return InTx(ctx, conn, func(tx pgx.Tx) error {
				if err := setLockTimeout(ctx, tx, opts.lockTimeout(), true); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, plain)
				return err
			})
		}
	}
	_, err = conn.Exec(ctx, stmt)
	return err
}

func setLockTimeout(ctx context.Context, q Querier, d time.Duration, local bool) error {
	ms := int64(0)
	if d > 0 {
		ms = max(d.Milliseconds(), 1)
	}
	scope := ""
	if local {
		scope = "LOCAL "
	}
	_, err := q.Exec(ctx, fmt.Sprintf(`SET %slock_timeout = %d`, scope, ms))
	return err
}

// lockHint 给「等锁超时」的错误附上重试提示。
func lockHint(err error, opts MigrateOptions) error {
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "55P03" { // lock_not_available
		return fmt.Errorf("%w。等待表锁超过 %s：有长事务或业务流量正占用相关表，请在业务低峰期重试 `goepay migrate`，或用 --lock-timeout 调大等待时间", err, opts.lockTimeout())
	}
	return err
}

func isNoTx(src string) bool {
	first, _, _ := strings.Cut(strings.TrimLeft(src, "\ufeff \t\r\n"), "\n")
	return strings.TrimSpace(first) == NoTxMarker
}

// splitStatements 按分号拆分 SQL 语句，识别单引号字符串、双引号标识符、美元引用（$$ / $tag$）、行注释与块注释。
// 只含注释或空白的片段会被丢弃。
func splitStatements(src string) []string {
	var (
		out   []string
		start int
	)
	emit := func(end int) {
		s := strings.TrimSpace(src[start:end])
		if s != "" && strings.TrimSpace(stripComments(s)) != "" {
			out = append(out, s)
		}
	}
	for i := 0; i < len(src); i++ {
		switch c := src[i]; {
		case c == '-' && i+1 < len(src) && src[i+1] == '-':
			for i < len(src) && src[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < len(src) && src[i+1] == '*':
			end := strings.Index(src[i+2:], "*/")
			if end < 0 {
				i = len(src)
			} else {
				i += 2 + end + 1
			}
		case c == '\'' || c == '"':
			for i++; i < len(src); i++ {
				if src[i] == c {
					if i+1 < len(src) && src[i+1] == c { // 转义的引号
						i++
						continue
					}
					break
				}
			}
		case c == '$':
			if tag := dollarTag(src[i:]); tag != "" {
				end := strings.Index(src[i+len(tag):], tag)
				if end < 0 {
					i = len(src)
				} else {
					i += len(tag) + end + len(tag) - 1
				}
			}
		case c == ';':
			emit(i)
			start = i + 1
		}
	}
	emit(len(src))
	return out
}

// trimLeadingComments 去掉语句开头的空白与注释（行注释、块注释）。
func trimLeadingComments(s string) string {
	for {
		s = strings.TrimLeft(s, " \t\r\n")
		switch {
		case strings.HasPrefix(s, "--"):
			_, rest, ok := strings.Cut(s, "\n")
			if !ok {
				return ""
			}
			s = rest
		case strings.HasPrefix(s, "/*"):
			_, rest, ok := strings.Cut(s[2:], "*/")
			if !ok {
				return ""
			}
			s = rest
		default:
			return s
		}
	}
}

var dollarTagRe = regexp.MustCompile(`^\$[A-Za-z_]?[A-Za-z0-9_]*\$`)

func dollarTag(s string) string {
	return dollarTagRe.FindString(s)
}

func stripComments(s string) string {
	var b strings.Builder
	for _, line := range strings.Split(s, "\n") {
		if l := strings.TrimSpace(line); !strings.HasPrefix(l, "--") {
			b.WriteString(line)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func abbrev(s string) string {
	s = strings.Join(strings.Fields(stripComments(s)), " ")
	if r := []rune(s); len(r) > 120 {
		s = string(r[:120]) + "…"
	}
	return s
}

// MigrationStatus 列出全部迁移文件及其执行时间。
func MigrationStatus(ctx context.Context, pool *pgxpool.Pool) ([]Migration, error) {
	files, err := migrationFiles(migrations.FS)
	if err != nil {
		return nil, err
	}
	var exists bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('schema_migrations') IS NOT NULL`).Scan(&exists); err != nil {
		return nil, err
	}
	applied := map[string]time.Time{}
	if exists {
		if applied, err = appliedVersions(ctx, pool); err != nil {
			return nil, err
		}
	}
	out := make([]Migration, 0, len(files))
	for _, name := range files {
		m := Migration{Version: strings.TrimSuffix(name, ".sql")}
		if at, ok := applied[m.Version]; ok {
			m.AppliedAt = &at
		}
		out = append(out, m)
	}
	return out, nil
}

func appliedVersions(ctx context.Context, q Querier) (map[string]time.Time, error) {
	rows, err := q.Query(ctx, `SELECT version, applied_at FROM schema_migrations`)
	if err != nil {
		return nil, fmt.Errorf("db: 读取 schema_migrations 失败：%w", err)
	}
	defer rows.Close()
	out := map[string]time.Time{}
	for rows.Next() {
		var v string
		var at time.Time
		if err := rows.Scan(&v, &at); err != nil {
			return nil, err
		}
		out[v] = at
	}
	return out, rows.Err()
}

func migrationFiles(fsys fs.FS) ([]string, error) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return nil, fmt.Errorf("db: 读取迁移目录失败：%w", err)
	}
	var files []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			files = append(files, e.Name())
		}
	}
	sort.Strings(files)
	return files, nil
}
