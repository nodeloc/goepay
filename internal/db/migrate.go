package db

import (
	"context"
	"fmt"
	"io/fs"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nodeloc/goepay/migrations"
)

// Migration 是一个迁移文件及其执行状态。
type Migration struct {
	Version   string     // 文件名去掉 .sql，如 0001_init
	AppliedAt *time.Time // nil 表示尚未执行
}

// Migrate 执行内嵌的全部未执行迁移，返回本次新执行的版本列表。
//
// 并发安全：整个过程持有会话级 advisory lock（按当前 schema 区分），多个进程同时启动只有一个在执行，其余等待后发现已执行。
// 每个迁移文件在独立事务内执行并登记到 schema_migrations，失败则整体回滚该文件。
func Migrate(ctx context.Context, pool *pgxpool.Pool) ([]string, error) {
	return MigrateFS(ctx, pool, migrations.FS)
}

// MigrateFS 与 Migrate 相同，但迁移文件来自指定文件系统（测试用）。
func MigrateFS(ctx context.Context, pool *pgxpool.Pool, fsys fs.FS) ([]string, error) {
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
	const lockSQL = `SELECT pg_advisory_lock(hashtextextended('goepay:migrate:' || current_schema(), 0))`
	const unlockSQL = `SELECT pg_advisory_unlock(hashtextextended('goepay:migrate:' || current_schema(), 0))`
	if _, err := conn.Exec(ctx, lockSQL); err != nil {
		return nil, fmt.Errorf("db: 获取迁移锁失败：%w", err)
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
		err = InTx(ctx, conn, func(tx pgx.Tx) error {
			// 无参数的 Exec 走简单协议，允许一次执行多条语句。
			if _, err := tx.Exec(ctx, string(sqlBytes)); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `INSERT INTO schema_migrations (version) VALUES ($1)`, version)
			return err
		})
		if err != nil {
			return done, fmt.Errorf("db: 执行迁移 %s 失败：%w", name, err)
		}
		done = append(done, version)
	}
	return done, nil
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
