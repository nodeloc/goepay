package app_test

import (
	"context"
	"strings"
	"testing"

	"github.com/nodeloc/goepay/internal/app"
	"github.com/nodeloc/goepay/internal/config"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/sign"
	"github.com/nodeloc/goepay/internal/testutil"
	"github.com/nodeloc/goepay/internal/testutil/apptest"
)

func TestNewWiresEverything(t *testing.T) {
	a := apptest.New(t)
	ctx := testutil.Ctx(t)

	if a.Pool == nil || a.Cache == nil || a.Secret == nil || a.IDGen == nil || a.HTTP == nil || a.NotifyHTTP == nil || a.Logger == nil || a.Now == nil {
		t.Fatal("基础依赖未装配完整")
	}
	if a.Conf == nil || a.Auth == nil || a.Ledger == nil || a.Risk == nil || a.Trade == nil || a.Payout == nil || a.Stats == nil || a.Complaint == nil || a.Account == nil {
		t.Fatal("service 未装配完整")
	}
	if err := a.Health(ctx); err != nil {
		t.Fatalf("健康检查：%v", err)
	}
	// Start 已生成平台密钥对
	pub := a.Conf.PlatformPublicKey(ctx)
	if _, err := sign.ParsePublicKey(pub); err != nil {
		t.Fatalf("平台公钥应已生成：%v", err)
	}
	if _, err := a.Conf.PlatformPrivateKey(ctx); err != nil {
		t.Fatal(err)
	}
	if no := a.IDGen.TradeNo(ctx); len(no) != 19 {
		t.Fatalf("单号：%q", no)
	}
	// 站点地址：系统设置优先，其次启动配置
	if a.SiteURL(ctx) != "http://pay.test.example/" {
		t.Fatalf("SiteURL=%q", a.SiteURL(ctx))
	}
	if err := a.Conf.Set(ctx, sysconf.KeySiteURL, "https://pay.example.com"); err != nil {
		t.Fatal(err)
	}
	if a.SiteURL(ctx) != "https://pay.example.com/" {
		t.Fatalf("SiteURL=%q", a.SiteURL(ctx))
	}

	closed := 0
	a.OnClose(func() { closed++ })
	a.Close()
	a.Close() // 可重复调用
	if closed != 1 {
		t.Fatalf("OnClose 回调应恰好执行一次：%d", closed)
	}
	// 注入的连接池由调用方负责关闭：App.Close 之后仍可用
	if err := a.Pool.Ping(ctx); err != nil {
		t.Fatalf("注入的连接池不应被 App 关闭：%v", err)
	}
}

func TestNewFailsFast(t *testing.T) {
	if _, err := app.New(context.Background(), nil); err == nil {
		t.Fatal("缺少配置应报错")
	}
	cfg := apptest.Config()
	cfg.MasterKey = []byte("too-short")
	if _, err := app.New(context.Background(), cfg); err == nil || !strings.Contains(err.Error(), "主密钥") {
		t.Fatalf("主密钥非法应报错：%v", err)
	}
	// 数据库不可达：快速失败并带上下文
	cfg = apptest.Config()
	cfg.DatabaseURL = "postgres://nobody:x@127.0.0.1:1/none?connect_timeout=1"
	if _, err := app.New(context.Background(), cfg); err == nil {
		t.Fatal("数据库不可达应报错")
	}
	// Redis 不可达：默认降级启动（Redis 不是事实来源）；GOEPAY_REDIS_REQUIRED=true 时拒绝启动
	pool := testutil.NewDB(t)
	cfg = apptest.Config()
	cfg.RedisURL = "redis://127.0.0.1:1/0"
	a, err := app.NewWith(context.Background(), cfg, app.Options{Pool: pool})
	if err != nil {
		t.Fatalf("Redis 不可达时默认应降级启动：%v", err)
	}
	if rd := a.Ready(context.Background()); !rd.Ready || rd.Redis == "ok" || rd.Postgres != "ok" {
		t.Fatalf("Redis 不可达时应就绪但报告 Redis 异常：%+v", rd)
	}
	a.Close()
	cfg.RedisRequired = true
	if _, err := app.NewWith(context.Background(), cfg, app.Options{Pool: pool}); err == nil || !strings.Contains(err.Error(), "Redis") {
		t.Fatalf("GOEPAY_REDIS_REQUIRED=true 时 Redis 不可达应报错：%v", err)
	}
	_ = config.EnvTest
}
