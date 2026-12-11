package db_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/testutil"
)

func TestMigrateIsIdempotentAndRecorded(t *testing.T) {
	pool := testutil.NewDB(t) // 内部已执行一次迁移
	ctx := testutil.Ctx(t)

	again, err := db.Migrate(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	if len(again) != 0 {
		t.Fatalf("重复执行不应再有新迁移：%v", again)
	}
	st, err := db.MigrationStatus(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	if len(st) == 0 || st[0].Version != "0001_init" {
		t.Fatalf("迁移状态：%+v", st)
	}
	for _, m := range st {
		if m.AppliedAt == nil {
			t.Errorf("%s 应已执行", m.Version)
		}
	}
	// 初始数据
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM pay_types`).Scan(&n); err != nil || n < 4 {
		t.Fatalf("初始支付方式：n=%d err=%v", n, err)
	}
	var tz string
	if err := pool.QueryRow(ctx, `SHOW timezone`).Scan(&tz); err != nil || tz != "Asia/Shanghai" {
		t.Fatalf("会话时区应为 Asia/Shanghai：%q %v", tz, err)
	}
}

func TestMigrateConcurrentAndFailureRollsBack(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)

	extra := fstest.MapFS{
		"9001_extra.sql": {Data: []byte(`CREATE TABLE zz_extra (id INT PRIMARY KEY); INSERT INTO zz_extra VALUES (1), (2);`)},
	}
	// 多个进程同时启动：advisory lock 保证只有一个真正执行
	var wg sync.WaitGroup
	var mu sync.Mutex
	applied := 0
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			done, err := db.MigrateFS(ctx, pool, extra)
			if err != nil {
				t.Errorf("并发迁移失败：%v", err)
				return
			}
			mu.Lock()
			applied += len(done)
			mu.Unlock()
		}()
	}
	wg.Wait()
	if applied != 1 {
		t.Fatalf("9001_extra 应恰好被执行一次，实际 %d 次", applied)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM zz_extra`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("n=%d err=%v", n, err)
	}

	// 失败的迁移整体回滚且不登记，修复后可重跑
	bad := fstest.MapFS{
		"9002_bad.sql": {Data: []byte(`CREATE TABLE zz_bad (id INT); INSERT INTO zz_no_such_table VALUES (1);`)},
	}
	if _, err := db.MigrateFS(ctx, pool, bad); err == nil {
		t.Fatal("坏迁移应报错")
	}
	var exists bool
	_ = pool.QueryRow(ctx, `SELECT to_regclass('zz_bad') IS NOT NULL`).Scan(&exists)
	if exists {
		t.Fatal("失败的迁移应整体回滚")
	}
	_ = pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE version = '9002_bad')`).Scan(&exists)
	if exists {
		t.Fatal("失败的迁移不应被登记")
	}
}

func TestInTx(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)
	count := func() (n int) {
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM announcements`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	insert := func(q db.Querier, s string) error {
		_, err := q.Exec(ctx, `INSERT INTO announcements (content) VALUES ($1)`, s)
		return err
	}

	// 提交
	if err := db.InTx(ctx, pool, func(tx pgx.Tx) error { return insert(tx, "a") }); err != nil || count() != 1 {
		t.Fatalf("提交：err=%v n=%d", err, count())
	}
	// 返回错误 → 回滚，错误原样返回
	boom := errors.New("boom")
	err := db.InTx(ctx, pool, func(tx pgx.Tx) error {
		if err := insert(tx, "b"); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) || count() != 1 {
		t.Fatalf("回滚：err=%v n=%d", err, count())
	}
	// panic → 回滚并继续向上抛
	func() {
		defer func() {
			if recover() == nil {
				t.Error("panic 应继续向上抛")
			}
		}()
		_ = db.InTx(ctx, pool, func(tx pgx.Tx) error {
			_ = insert(tx, "c")
			panic("oops")
		})
	}()
	if count() != 1 {
		t.Fatalf("panic 后应回滚：n=%d", count())
	}
	// 嵌套（保存点）：内层失败不影响外层
	err = db.InTx(ctx, pool, func(tx pgx.Tx) error {
		if err := insert(tx, "outer"); err != nil {
			return err
		}
		inner := db.InTx(ctx, tx, func(sp pgx.Tx) error {
			_ = insert(sp, "inner")
			return boom
		})
		if !errors.Is(inner, boom) {
			t.Errorf("内层错误：%v", inner)
		}
		return nil
	})
	if err != nil || count() != 2 {
		t.Fatalf("嵌套：err=%v n=%d", err, count())
	}
	// 上下文已取消时回滚仍然执行，连接归还后可继续使用
	cctx, cancel := context.WithCancel(ctx)
	err = db.InTx(cctx, pool, func(tx pgx.Tx) error {
		_ = insert(tx, "cancelled")
		cancel()
		return cctx.Err()
	})
	if err == nil || count() != 2 {
		t.Fatalf("取消：err=%v n=%d", err, count())
	}
}

func TestErrorClassifiers(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)
	_, err := pool.Exec(ctx, `INSERT INTO pay_types (name, show_name, device) VALUES ('alipay', '重复', 0)`)
	if !db.IsUniqueViolation(err) || db.ConstraintName(err) == "" {
		t.Fatalf("应识别为唯一冲突：%v", err)
	}
	_, err = pool.Exec(ctx, `INSERT INTO channels (pay_type_id, plugin, name) VALUES (99999, 'mock', 'x')`)
	if !db.IsForeignKeyViolation(err) {
		t.Fatalf("应识别为外键冲突：%v", err)
	}
	_, err = pool.Exec(ctx, `INSERT INTO channels (pay_type_id, plugin, name, rate_bp) VALUES (1, 'mock', 'x', 10001)`)
	if !db.IsCheckViolation(err) {
		t.Fatalf("应识别为 CHECK 冲突：%v", err)
	}
	var one int
	err = pool.QueryRow(ctx, `SELECT 1 WHERE false`).Scan(&one)
	if !db.IsNoRows(err) {
		t.Fatalf("应识别为无结果：%v", err)
	}
	if db.IsUniqueViolation(errors.New("x")) || db.IsRetryable(nil) || db.ConstraintName(nil) != "" {
		t.Fatal("普通错误不应被误判")
	}
}

func TestOpenRejectsBadDSN(t *testing.T) {
	if _, err := db.Open(context.Background(), "not-a-dsn://", db.Options{}); err == nil {
		t.Fatal("非法连接串应报错")
	}
}
