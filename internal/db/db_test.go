package db_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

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

// 首行标记 goepay:no-transaction 的迁移逐条、不包事务执行，CREATE INDEX CONCURRENTLY 可以在线建索引。
// 修复前所有迁移都包在事务里，这个迁移会报「cannot run inside a transaction block」。
func TestMigrateNoTransactionConcurrentIndex(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)
	if _, err := pool.Exec(ctx, `CREATE TABLE zz_big (id INT PRIMARY KEY, v INT); INSERT INTO zz_big SELECT g, g % 7 FROM generate_series(1, 50) g`); err != nil {
		t.Fatal(err)
	}
	files := fstest.MapFS{
		"9101_online.sql": {Data: []byte(db.NoTxMarker + `
-- 在线建索引；注释里的分号; 不应拆开语句
CREATE INDEX CONCURRENTLY IF NOT EXISTS zz_big_v_idx ON zz_big (v) WHERE v <> 0;
CREATE INDEX CONCURRENTLY IF NOT EXISTS zz_big_v2_idx
    ON zz_big (id) WHERE v = 0;
`)},
	}
	done, err := db.MigrateFSWith(ctx, pool, files, db.MigrateOptions{ConcurrentMinRows: -1})
	if err != nil || len(done) != 1 {
		t.Fatalf("无事务迁移应成功：%v %v", done, err)
	}
	for _, idx := range []string{"zz_big_v_idx", "zz_big_v2_idx"} {
		if !indexValid(t, pool, idx) {
			t.Fatalf("索引 %s 应存在且有效", idx)
		}
	}
	// 小表走事务内直接建索引的快速路径，结果相同
	small := fstest.MapFS{"9102_small.sql": {Data: []byte(db.NoTxMarker + "\nCREATE INDEX CONCURRENTLY IF NOT EXISTS zz_big_small_idx ON zz_big (v, id);\n")}}
	if _, err := db.MigrateFS(ctx, pool, small); err != nil || !indexValid(t, pool, "zz_big_small_idx") {
		t.Fatalf("小表快速路径：%v", err)
	}
}

// CREATE UNIQUE INDEX CONCURRENTLY 失败会留下 INVALID 索引；修好数据后重跑迁移应先删掉残留再重建，而不是被 IF NOT EXISTS 跳过。
func TestMigrateNoTransactionRecoversInvalidIndex(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)
	if _, err := pool.Exec(ctx, `CREATE TABLE zz_dup (id INT PRIMARY KEY, v INT); INSERT INTO zz_dup VALUES (1, 1), (2, 1), (3, 2)`); err != nil {
		t.Fatal(err)
	}
	files := fstest.MapFS{"9103_uq.sql": {Data: []byte(db.NoTxMarker + "\nCREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS zz_dup_v_uq ON zz_dup (v);\n")}}
	opts := db.MigrateOptions{ConcurrentMinRows: -1}
	if _, err := db.MigrateFSWith(ctx, pool, files, opts); err == nil {
		t.Fatal("有重复值时唯一索引应创建失败")
	}
	if indexValid(t, pool, "zz_dup_v_uq") {
		t.Fatal("失败后残留的索引应为 INVALID")
	}
	var recorded bool
	_ = pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE version = '9103_uq')`).Scan(&recorded)
	if recorded {
		t.Fatal("失败的迁移不应被登记")
	}
	if _, err := pool.Exec(ctx, `DELETE FROM zz_dup WHERE id = 2`); err != nil {
		t.Fatal(err)
	}
	if done, err := db.MigrateFSWith(ctx, pool, files, opts); err != nil || len(done) != 1 {
		t.Fatalf("修好数据后重跑应成功：%v %v", done, err)
	}
	if !indexValid(t, pool, "zz_dup_v_uq") {
		t.Fatal("重跑后索引应有效")
	}
	if _, err := pool.Exec(ctx, `INSERT INTO zz_dup VALUES (4, 1)`); !db.IsUniqueViolation(err) {
		t.Fatalf("重建的唯一索引应生效：%v", err)
	}
}

// 事务内迁移统一设置 lock_timeout：等不到表锁时很快报错并提示重试，而不是无限排队、把业务读写一起堵住。
// 修复前没有 lock_timeout，这里会一直等到 ctx 超时。
func TestMigrateLockTimeout(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)
	if _, err := pool.Exec(ctx, `CREATE TABLE zz_busy (id INT PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	// 一个长事务持有表上的 ACCESS SHARE 锁
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(ctx, `SELECT * FROM zz_busy`); err != nil {
		t.Fatal(err)
	}
	files := fstest.MapFS{"9104_alter.sql": {Data: []byte(`ALTER TABLE zz_busy ADD COLUMN note TEXT;`)}}
	mctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	start := time.Now()
	_, err = db.MigrateFSWith(mctx, pool, files, db.MigrateOptions{LockTimeout: 300 * time.Millisecond})
	if err == nil || !strings.Contains(err.Error(), "--lock-timeout") {
		t.Fatalf("应因 lock_timeout 失败并提示重试：%v", err)
	}
	if d := time.Since(start); d > 4*time.Second {
		t.Fatalf("应在 lock_timeout 后很快失败，用了 %v", d)
	}
	_ = holder.Rollback(ctx)
	if done, err := db.MigrateFSWith(ctx, pool, files, db.MigrateOptions{LockTimeout: 300 * time.Millisecond}); err != nil || len(done) != 1 {
		t.Fatalf("锁释放后重试应成功：%v %v", done, err)
	}
}

func indexValid(t *testing.T, pool interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, name string) bool {
	t.Helper()
	var valid bool
	err := pool.QueryRow(context.Background(), `
		SELECT i.indisvalid FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid
		WHERE c.relname = $1 AND c.relnamespace = current_schema()::regnamespace`, name).Scan(&valid)
	if errors.Is(err, pgx.ErrNoRows) {
		return false
	}
	if err != nil {
		t.Fatal(err)
	}
	return valid
}
