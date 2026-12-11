// Package testutil 提供测试助手：每个测试独立的 PG schema、miniredis、加密 Box、造数函数与模拟商户服务器。
//
// 用法：
//
//	pool := testutil.NewDB(t)          // 独立 schema，已跑完全部迁移；测试结束自动删除；PG 不可达则 t.Skip
//	c := testutil.NewRedis(t)          // miniredis 支撑的 *cache.Cache
//	box := testutil.NewSecret(t)
//	m := testutil.NewMerchant(t, pool) // 更多造数函数见 fixtures*.go
//
// 注意：本包引用了 store / db / cache，因此这些包自己的测试若要用它，必须写成外部测试包（package xxx_test）。
// 需要完整 App 的集成测试请用 internal/testutil/apptest。
package testutil

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/nodeloc/goepay/internal/cache"
	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/secret"
)

// DefaultDSN 是本地开发数据库（deploy/docker-compose.dev.yml）。可用 GOEPAY_TEST_DATABASE_URL 覆盖。
const DefaultDSN = "postgres://goepay:goepay_dev@127.0.0.1:5546/goepay"

// DSN 返回测试用的数据库连接串。
func DSN() string {
	if v := os.Getenv("GOEPAY_TEST_DATABASE_URL"); v != "" {
		return v
	}
	return DefaultDSN
}

func randHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// NewDB 在测试库上创建一个随机 schema，跑完全部迁移，返回 search_path 指向它的连接池。
// 测试结束时关闭连接池并删除 schema。数据库不可达时跳过测试。
func NewDB(t testing.TB) *pgxpool.Pool {
	t.Helper()
	pool, _ := NewDBWithSchema(t)
	return pool
}

// NewDBWithSchema 与 NewDB 相同，并返回 schema 名（需要另开连接池时用）。
func NewDBWithSchema(t testing.TB) (*pgxpool.Pool, string) {
	t.Helper()
	dsn := DSN()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Skipf("测试数据库不可达，跳过（%v）。请先执行 make dev-up", err)
	}
	schema := "t_" + randHex(8)
	if _, err := admin.Exec(ctx, `CREATE SCHEMA `+pgx.Identifier{schema}.Sanitize()); err != nil {
		_ = admin.Close(ctx)
		t.Fatalf("创建测试 schema 失败：%v", err)
	}
	_ = admin.Close(ctx)

	drop := func() {
		dctx, dcancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer dcancel()
		conn, err := pgx.Connect(dctx, dsn)
		if err != nil {
			t.Logf("清理 schema %s 失败：%v", schema, err)
			return
		}
		defer conn.Close(dctx)
		release, err := acquireDDLSlot(dctx, conn)
		if err != nil {
			t.Logf("清理 schema %s 失败：%v", schema, err)
			return
		}
		defer release()
		if _, err := conn.Exec(dctx, `DROP SCHEMA IF EXISTS `+pgx.Identifier{schema}.Sanitize()+` CASCADE`); err != nil {
			t.Logf("清理 schema %s 失败：%v", schema, err)
		}
	}

	pool, err := db.Open(ctx, dsn, db.Options{MaxConns: 8, MinConns: -1, SearchPath: schema})
	if err != nil {
		drop()
		t.Fatalf("连接测试数据库失败：%v", err)
	}
	t.Cleanup(func() {
		pool.Close()
		drop()
	})
	if err := migrateLimited(ctx, dsn, pool); err != nil {
		t.Fatalf("执行迁移失败：%v", err)
	}
	return pool, schema
}

// ddlSlots 是全部测试进程共享的「建表/删表」并发上限。
// go test ./... 会并行运行多个包，每次迁移或 DROP SCHEMA CASCADE 都要在一个事务里锁住数百个对象，
// 同时进行太多会耗尽 PostgreSQL 的共享锁表（out of shared memory, SQLSTATE 53200）。
const ddlSlots = 4

// ddlLockBase 是测试专用的 advisory lock 键段，避免与业务代码使用的键冲突。
const ddlLockBase = 0x60e9a7_0000

// acquireDDLSlot 在 conn 上占用一个跨进程的 DDL 名额，返回释放函数。
func acquireDDLSlot(ctx context.Context, conn *pgx.Conn) (func(), error) {
	for {
		for i := int64(0); i < ddlSlots; i++ {
			key := int64(ddlLockBase) + i
			var ok bool
			if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, key).Scan(&ok); err != nil {
				return nil, err
			}
			if ok {
				return func() {
					rctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					defer cancel()
					_, _ = conn.Exec(rctx, `SELECT pg_advisory_unlock($1)`, key)
				}, nil
			}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// migrateLimited 在占用 DDL 名额期间执行迁移。
func migrateLimited(_ context.Context, dsn string, pool *pgxpool.Pool) error {
	// 排队等名额可能较久，不沿用调用方 30 秒的超时
	mctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	conn, err := pgx.Connect(mctx, dsn)
	if err != nil {
		return err
	}
	defer conn.Close(context.Background())
	release, err := acquireDDLSlot(mctx, conn)
	if err != nil {
		return err
	}
	defer release()
	_, err = db.Migrate(mctx, pool)
	return err
}

// NewRedis 返回由 miniredis 支撑的缓存。
func NewRedis(t testing.TB) *cache.Cache {
	t.Helper()
	c, _ := NewMiniRedis(t)
	return c
}

// NewMiniRedis 返回缓存与 miniredis 句柄（需要 FastForward 推进时间或模拟故障时用）。
func NewMiniRedis(t testing.TB) (*cache.Cache, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	c := cache.NewFromClient(redis.NewClient(&redis.Options{Addr: mr.Addr()}))
	t.Cleanup(func() { _ = c.Close() })
	return c, mr
}

// MasterKey 是测试固定使用的主密钥（32 字节）。
var MasterKey = []byte("goepay-test-master-key-32-bytes!")

// NewSecret 返回使用固定测试主密钥的 Box。
func NewSecret(t testing.TB) *secret.Box {
	t.Helper()
	b, err := secret.New(MasterKey)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

var seq atomic.Int64

// Seq 返回进程内递增的序号，用于生成不重复的测试数据。
func Seq() int64 { return seq.Add(1) }

// Ctx 返回带超时的上下文，测试结束自动取消。
func Ctx(t testing.TB) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// Clock 是可手动推进的时钟，传给 service 的 Now 依赖。
type Clock struct {
	now atomic.Pointer[time.Time]
}

// NewClock 创建从 t 开始的时钟。
func NewClock(t time.Time) *Clock {
	c := &Clock{}
	c.now.Store(&t)
	return c
}

// Now 返回当前时刻。
func (c *Clock) Now() time.Time { return *c.now.Load() }

// Set 设置当前时刻。
func (c *Clock) Set(t time.Time) { c.now.Store(&t) }

// Advance 把时钟向前拨 d。
func (c *Clock) Advance(d time.Duration) {
	t := c.Now().Add(d)
	c.now.Store(&t)
}
