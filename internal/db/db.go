// Package db 提供 PostgreSQL 连接池、事务助手与迁移执行器。
//
// 约定：
//   - store 层的所有函数接受 Querier，因此既能直接用连接池，也能用事务；
//   - 事务一律经 InTx 开启，回调返回 error 或 panic 时自动回滚；
//   - 连接会话时区固定为 Asia/Shanghai，保证 CURRENT_DATE 等与业务日一致。
package db

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Querier 是连接池（*pgxpool.Pool）、单连接（*pgxpool.Conn）与事务（pgx.Tx）的公共子集。
type Querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Beginner 能开启事务：*pgxpool.Pool 开启真事务，pgx.Tx 开启保存点（嵌套事务）。
type Beginner interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

var (
	_ Querier  = (*pgxpool.Pool)(nil)
	_ Querier  = (pgx.Tx)(nil)
	_ Beginner = (*pgxpool.Pool)(nil)
	_ Beginner = (pgx.Tx)(nil)
)

// Options 是连接池参数；零值使用默认。
type Options struct {
	MaxConns    int               // 默认 20
	MinConns    int               // 默认 2；负数表示 0（测试用，避免空闲连接占用）
	SearchPath  string            // 非空时设置会话 search_path（测试用独立 schema）
	RuntimeVars map[string]string // 额外的会话参数
}

// Open 创建连接池并 Ping 验证。
func Open(ctx context.Context, dsn string, opts Options) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("db: 解析连接串失败：%w", err)
	}
	if opts.MaxConns <= 0 {
		opts.MaxConns = 20
	}
	if opts.MinConns == 0 {
		opts.MinConns = 2
	} else if opts.MinConns < 0 {
		opts.MinConns = 0
	}
	if opts.MinConns > opts.MaxConns {
		opts.MinConns = opts.MaxConns
	}
	cfg.MaxConns = int32(opts.MaxConns)
	cfg.MinConns = int32(opts.MinConns)
	cfg.MaxConnLifetime = time.Hour
	cfg.MaxConnIdleTime = 10 * time.Minute
	cfg.HealthCheckPeriod = 30 * time.Second
	if cfg.ConnConfig.ConnectTimeout == 0 {
		cfg.ConnConfig.ConnectTimeout = 5 * time.Second
	}
	rp := cfg.ConnConfig.RuntimeParams
	if _, ok := rp["application_name"]; !ok {
		rp["application_name"] = "goepay"
	}
	rp["timezone"] = "Asia/Shanghai"
	if opts.SearchPath != "" {
		rp["search_path"] = opts.SearchPath
	}
	for k, v := range opts.RuntimeVars {
		rp[k] = v
	}

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("db: 创建连接池失败：%w", err)
	}
	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("db: 无法连接数据库：%w", err)
	}
	return pool, nil
}

// InTx 在事务中执行 fn：fn 返回 nil 则提交，返回 error 或 panic 则回滚。
//
// b 传连接池时开启新事务；传 pgx.Tx 时开启保存点，可用于「局部失败不影响外层事务」的场景。
func InTx(ctx context.Context, b Beginner, fn func(tx pgx.Tx) error) (err error) {
	tx, err := b.Begin(ctx)
	if err != nil {
		return fmt.Errorf("db: 开启事务失败：%w", err)
	}
	defer func() {
		if p := recover(); p != nil {
			rollback(tx)
			panic(p)
		}
		if err != nil {
			rollback(tx)
		}
	}()
	if err = fn(tx); err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return fmt.Errorf("db: 提交事务失败：%w", err)
	}
	return nil
}

// InTxOpts 与 InTx 相同，但可指定隔离级别等事务选项（仅连接池可用）。
func InTxOpts(ctx context.Context, pool *pgxpool.Pool, opts pgx.TxOptions, fn func(tx pgx.Tx) error) (err error) {
	tx, err := pool.BeginTx(ctx, opts)
	if err != nil {
		return fmt.Errorf("db: 开启事务失败：%w", err)
	}
	defer func() {
		if p := recover(); p != nil {
			rollback(tx)
			panic(p)
		}
		if err != nil {
			rollback(tx)
		}
	}()
	if err = fn(tx); err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return fmt.Errorf("db: 提交事务失败：%w", err)
	}
	return nil
}

// rollback 使用独立的超时上下文回滚，避免调用方 ctx 已取消导致回滚发不出去。
func rollback(tx pgx.Tx) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = tx.Rollback(ctx)
}

// PostgreSQL 错误码。
const (
	codeUniqueViolation      = "23505"
	codeForeignKeyViolation  = "23503"
	codeCheckViolation       = "23514"
	codeSerializationFailure = "40001"
	codeDeadlockDetected     = "40P01"
)

func pgCode(err error) (*pgconn.PgError, bool) {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return pe, true
	}
	return nil, false
}

// IsNoRows 判断是否「查询无结果」。
func IsNoRows(err error) bool { return errors.Is(err, pgx.ErrNoRows) }

// IsUniqueViolation 判断是否唯一约束冲突。
func IsUniqueViolation(err error) bool {
	pe, ok := pgCode(err)
	return ok && pe.Code == codeUniqueViolation
}

// ConstraintName 返回违反的约束/唯一索引名（如 orders_merchant_out_uq）；不是约束错误时返回空串。
func ConstraintName(err error) string {
	if pe, ok := pgCode(err); ok {
		return pe.ConstraintName
	}
	return ""
}

// IsForeignKeyViolation 判断是否外键约束冲突（如删除仍被引用的通道）。
func IsForeignKeyViolation(err error) bool {
	pe, ok := pgCode(err)
	return ok && pe.Code == codeForeignKeyViolation
}

// IsCheckViolation 判断是否 CHECK 约束冲突。
func IsCheckViolation(err error) bool {
	pe, ok := pgCode(err)
	return ok && pe.Code == codeCheckViolation
}

// IsRetryable 判断是否可重试的并发错误（序列化失败 / 死锁）。
func IsRetryable(err error) bool {
	pe, ok := pgCode(err)
	return ok && (pe.Code == codeSerializationFailure || pe.Code == codeDeadlockDetected)
}
