package db_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/testutil"
)

func openWithTimeouts(t *testing.T, stmt, idle time.Duration) *db.Options {
	t.Helper()
	return &db.Options{MaxConns: 1, MinConns: -1, StatementTimeout: stmt, IdleTxTimeout: idle}
}

func isQueryCanceled(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "57014"
}

// 修复前连接池没有 statement_timeout：失控的查询可以一直占着连接。
func TestStatementTimeoutDefaultAndOverride(t *testing.T) {
	testutil.NewDB(t) // PG 不可达时跳过
	ctx := testutil.Ctx(t)
	pool, err := db.Open(ctx, testutil.DSN(), *openWithTimeouts(t, 200*time.Millisecond, 0))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	if _, err := pool.Exec(ctx, `SELECT pg_sleep(1)`); !isQueryCanceled(err) {
		t.Fatalf("超过 statement_timeout 的语句应被取消，实际 %v", err)
	}
	// 长任务在自己的 ctx 上放宽（只有一条连接：同一连接先被放宽，再被恢复）
	long := db.WithSessionTimeouts(ctx, 5*time.Second, 0)
	if _, err := pool.Exec(long, `SELECT pg_sleep(0.4)`); err != nil {
		t.Fatalf("放宽后的语句不应被取消：%v", err)
	}
	var v string
	if err := pool.QueryRow(long, `SHOW statement_timeout`).Scan(&v); err != nil || v != "5s" {
		t.Fatalf("放宽后的 statement_timeout = %q（%v）", v, err)
	}
	if err := pool.QueryRow(ctx, `SHOW statement_timeout`).Scan(&v); err != nil || v != "200ms" {
		t.Fatalf("普通请求取用时应恢复默认值，实际 %q（%v）", v, err)
	}
	if _, err := pool.Exec(ctx, `SELECT pg_sleep(1)`); !isQueryCanceled(err) {
		t.Fatalf("恢复后仍应受默认超时约束，实际 %v", err)
	}
}

// 修复前没有 idle_in_transaction_session_timeout：泄漏的事务会一直持有行锁。
func TestIdleInTransactionTimeout(t *testing.T) {
	testutil.NewDB(t)
	ctx := testutil.Ctx(t)
	pool, err := db.Open(ctx, testutil.DSN(), *openWithTimeouts(t, 0, 300*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	err = db.InTx(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT 1`); err != nil {
			return err
		}
		time.Sleep(800 * time.Millisecond) // 事务内空闲超过上限：服务器断开会话
		_, err := tx.Exec(ctx, `SELECT 1`)
		return err
	})
	if err == nil {
		t.Fatal("事务内空闲超时后继续执行应失败")
	}
	// 连接池自动丢弃坏连接，后续请求正常
	if _, err := pool.Exec(context.Background(), `SELECT 1`); err != nil {
		t.Fatalf("坏连接应被丢弃：%v", err)
	}
}
