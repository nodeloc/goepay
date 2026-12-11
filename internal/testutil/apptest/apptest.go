// Package apptest 为集成测试装配完整的 app.App（独立 PG schema + miniredis + 测试主密钥）。
//
// 因为 app 依赖全部 service，使用本包的测试必须写成外部测试包（package xxx_test），否则会形成导入环。
package apptest

import (
	"context"
	"testing"

	"github.com/alicebob/miniredis/v2"

	"github.com/nodeloc/goepay/internal/app"
	"github.com/nodeloc/goepay/internal/config"
	"github.com/nodeloc/goepay/internal/testutil"
)

// Config 返回测试用配置：test 环境、允许回调内网地址（便于投递到 httptest 服务器）、开启 mock 通道。
func Config() *config.Config {
	return &config.Config{
		Env:                config.EnvTest,
		HTTPAddr:           "127.0.0.1:0",
		DatabaseURL:        testutil.DSN(),
		RedisURL:           "redis://127.0.0.1:0/0",
		MasterKey:          testutil.MasterKey,
		SiteURL:            "http://pay.test.example/",
		AllowPrivateNotify: true,
		EnableMockChannel:  true,
		LogFormat:          "text",
		DBMaxConns:         8,
		NotifyWorkers:      4,
	}
}

// New 装配一个完整的 App：独立 schema（已迁移）、miniredis，并已执行 Start（生成平台密钥、订阅配置失效）。
// 可用 opts 在装配前修改配置。测试结束自动关闭。数据库不可达时跳过测试。
func New(t testing.TB, opts ...func(*config.Config)) *app.App {
	t.Helper()
	a, _ := NewWithRedis(t, opts...)
	return a
}

// NewWithRedis 与 New 相同，并返回 miniredis 句柄（需要推进 TTL 或模拟 Redis 故障时用）。
func NewWithRedis(t testing.TB, opts ...func(*config.Config)) (*app.App, *miniredis.Miniredis) {
	t.Helper()
	cfg := Config()
	for _, o := range opts {
		o(cfg)
	}
	pool := testutil.NewDB(t)
	c, mr := testutil.NewMiniRedis(t)
	ctx, cancel := context.WithCancel(context.Background())
	a, err := app.NewWith(ctx, cfg, app.Options{Pool: pool, Cache: c})
	if err != nil {
		cancel()
		t.Fatalf("装配 App 失败：%v", err)
	}
	// 先停 App（取消订阅），再由 testutil 的清理函数关闭 Redis 与连接池
	t.Cleanup(func() {
		a.Close()
		cancel()
	})
	if err := a.Start(ctx); err != nil {
		t.Fatalf("启动 App 失败：%v", err)
	}
	return a, mr
}
