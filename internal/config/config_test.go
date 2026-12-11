package config

import (
	"encoding/base64"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func lookupFrom(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

func validEnv() map[string]string {
	return map[string]string{
		"GOEPAY_ENV":          "dev",
		"GOEPAY_DATABASE_URL": "postgres://u:p@127.0.0.1:5546/goepay",
		"GOEPAY_REDIS_URL":    "redis://127.0.0.1:6391/0",
		"GOEPAY_MASTER_KEY":   base64.StdEncoding.EncodeToString(make([]byte, 32)),
	}
}

func TestFromLookupDefaults(t *testing.T) {
	c, err := FromLookup(lookupFrom(validEnv()))
	if err != nil {
		t.Fatal(err)
	}
	if c.Env != EnvDev || c.HTTPAddr != "127.0.0.1:8190" || c.SiteURL != "http://127.0.0.1:8190/" {
		t.Fatalf("默认值不符：%+v", c)
	}
	if c.NotifyWorkers != 16 || c.DBMaxConns != 20 || c.LogLevel != slog.LevelInfo || c.LogFormat != "json" {
		t.Fatalf("默认值不符：%+v", c)
	}
	if c.AllowPrivateNotify || c.EnableMockChannel || c.IsProd() {
		t.Fatalf("开关默认应为 false：%+v", c)
	}
	if len(c.MasterKey) != 32 {
		t.Fatalf("master key 长度 %d", len(c.MasterKey))
	}
}

func TestFromLookupOverrides(t *testing.T) {
	env := validEnv()
	env["GOEPAY_ENV"] = "prod"
	env["GOEPAY_SITE_URL"] = "https://pay.example.com"
	env["GOEPAY_TRUSTED_PROXIES"] = "127.0.0.1, 10.0.0.0/8 ,::1"
	env["GOEPAY_LOG_LEVEL"] = "debug"
	env["GOEPAY_NOTIFY_WORKERS"] = "4"
	c, err := FromLookup(lookupFrom(env))
	if err != nil {
		t.Fatal(err)
	}
	if !c.IsProd() || c.SiteURL != "https://pay.example.com/" || len(c.TrustedProxies) != 3 {
		t.Fatalf("解析不符：%+v", c)
	}
	if c.TrustedProxies[0].String() != "127.0.0.1/32" || c.TrustedProxies[1].String() != "10.0.0.0/8" || c.TrustedProxies[2].String() != "::1/128" {
		t.Fatalf("代理网段不符：%v", c.TrustedProxies)
	}
	if c.EnableMockChannel || c.LogLevel != slog.LevelDebug || c.NotifyWorkers != 4 {
		t.Fatalf("解析不符：%+v", c)
	}

	// 开发测试用的开关只在非生产环境可以打开
	env = validEnv()
	env["GOEPAY_ENABLE_MOCK_CHANNEL"] = "true"
	env["GOEPAY_ALLOW_PRIVATE_NOTIFY"] = "1"
	if c, err = FromLookup(lookupFrom(env)); err != nil || !c.EnableMockChannel || !c.AllowPrivateNotify {
		t.Fatalf("%+v %v", c, err)
	}
}

func TestFromLookupErrors(t *testing.T) {
	cases := []struct {
		name string
		mut  func(map[string]string)
		want string
	}{
		{"缺数据库", func(m map[string]string) { delete(m, "GOEPAY_DATABASE_URL") }, "GOEPAY_DATABASE_URL"},
		{"数据库协议", func(m map[string]string) { m["GOEPAY_DATABASE_URL"] = "mysql://x" }, "postgres://"},
		{"缺 redis", func(m map[string]string) { delete(m, "GOEPAY_REDIS_URL") }, "GOEPAY_REDIS_URL"},
		{"缺主密钥", func(m map[string]string) { delete(m, "GOEPAY_MASTER_KEY") }, "GOEPAY_MASTER_KEY"},
		{"主密钥长度", func(m map[string]string) {
			m["GOEPAY_MASTER_KEY"] = base64.StdEncoding.EncodeToString(make([]byte, 16))
		}, "32 字节"},
		{"主密钥非 base64", func(m map[string]string) { m["GOEPAY_MASTER_KEY"] = "!!!" }, "base64"},
		{"环境", func(m map[string]string) { m["GOEPAY_ENV"] = "staging" }, "GOEPAY_ENV"},
		{"未设置环境", func(m map[string]string) { delete(m, "GOEPAY_ENV") }, "缺少 GOEPAY_ENV"},
		{"环境为空白", func(m map[string]string) { m["GOEPAY_ENV"] = "  " }, "缺少 GOEPAY_ENV"},
		{"监听地址", func(m map[string]string) { m["GOEPAY_HTTP_ADDR"] = "8190" }, "GOEPAY_HTTP_ADDR"},
		{"布尔", func(m map[string]string) { m["GOEPAY_ENABLE_MOCK_CHANNEL"] = "yes please" }, "true 或 false"},
		{"并发范围", func(m map[string]string) { m["GOEPAY_NOTIFY_WORKERS"] = "0" }, "GOEPAY_NOTIFY_WORKERS"},
		{"代理", func(m map[string]string) { m["GOEPAY_TRUSTED_PROXIES"] = "10.0.0.0/99" }, "CIDR"},
		{"生产缺站点", func(m map[string]string) { m["GOEPAY_ENV"] = "prod" }, "GOEPAY_SITE_URL"},
		{"开发联调地址格式", func(m map[string]string) { m["GOEPAY_DEV_SMS_ENDPOINT"] = "127.0.0.1:9" }, "GOEPAY_DEV_SMS_ENDPOINT"},
		{"生产禁止开发联调地址", func(m map[string]string) {
			m["GOEPAY_ENV"] = "prod"
			m["GOEPAY_SITE_URL"] = "https://pay.example.com"
			m["GOEPAY_DEV_WECHAT_API_BASE"] = "http://127.0.0.1:9"
		}, "GOEPAY_DEV_"},
		{"生产 http", func(m map[string]string) { m["GOEPAY_ENV"] = "prod"; m["GOEPAY_SITE_URL"] = "http://pay.example.com" }, "https"},
		{"生产内网回调", func(m map[string]string) {
			m["GOEPAY_ENV"] = "prod"
			m["GOEPAY_SITE_URL"] = "https://pay.example.com"
			m["GOEPAY_ALLOW_PRIVATE_NOTIFY"] = "true"
		}, "GOEPAY_ALLOW_PRIVATE_NOTIFY"},
		{"生产 mock 通道", func(m map[string]string) {
			m["GOEPAY_ENV"] = "prod"
			m["GOEPAY_SITE_URL"] = "https://pay.example.com"
			m["GOEPAY_ENABLE_MOCK_CHANNEL"] = "true"
		}, "GOEPAY_ENABLE_MOCK_CHANNEL"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := validEnv()
			tc.mut(env)
			_, err := FromLookup(lookupFrom(env))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("期望错误包含 %q，实际 %v", tc.want, err)
			}
		})
	}
}

func TestParseDotEnv(t *testing.T) {
	src := "\ufeff# 注释\n" +
		"A=1\n" +
		"export B = hello world  # 行尾注释\n" +
		"C=\"带 # 的\\n值\"\n" +
		"D='原样 \\n $X'\n" +
		"E=\n" +
		"F=a#b\n" +
		"\n"
	got, err := ParseDotEnv(strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"A": "1", "B": "hello world", "C": "带 # 的\n值", "D": `原样 \n $X`, "E": "", "F": "a#b"}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q，期望 %q", k, got[k], v)
		}
	}
	for _, bad := range []string{"NOEQ", "1A=2", "A=\"未闭合", "A='未闭合", "A B=1"} {
		if _, err := ParseDotEnv(strings.NewReader(bad)); err == nil {
			t.Errorf("%q 应当报错", bad)
		}
	}
}

func TestLoadDotEnvDoesNotOverride(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, ".env")
	if err := os.WriteFile(p, []byte("GOEPAY_T_KEEP=file\nGOEPAY_T_NEW=file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOEPAY_T_KEEP", "env")
	t.Cleanup(func() { os.Unsetenv("GOEPAY_T_NEW") })
	if err := LoadDotEnv(p); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("GOEPAY_T_KEEP") != "env" || os.Getenv("GOEPAY_T_NEW") != "file" {
		t.Fatalf("KEEP=%q NEW=%q", os.Getenv("GOEPAY_T_KEEP"), os.Getenv("GOEPAY_T_NEW"))
	}
	if err := LoadDotEnv(filepath.Join(dir, "missing.env")); err != nil {
		t.Fatalf("文件不存在应返回 nil：%v", err)
	}
}

func TestRuntimeResilienceConfig(t *testing.T) {
	c, err := FromLookup(lookupFrom(validEnv()))
	if err != nil {
		t.Fatal(err)
	}
	if c.DBStatementTimeout != 30*time.Second || c.DBIdleTxTimeout != 60*time.Second || c.RequestTimeout != 30*time.Second ||
		c.RedisOpTimeout != 200*time.Millisecond || c.RedisBreakerFails != 5 || c.RedisBreakerCool != 10*time.Second ||
		c.RedisRequired || c.MetricsAddr != "" {
		t.Fatalf("默认值不符：%+v", c)
	}
	env := validEnv()
	env["GOEPAY_DB_STATEMENT_TIMEOUT_SECONDS"] = "0"
	env["GOEPAY_REDIS_OP_TIMEOUT_MS"] = "500"
	env["GOEPAY_REDIS_REQUIRED"] = "true"
	env["GOEPAY_METRICS_ADDR"] = "127.0.0.1:9190"
	if c, err = FromLookup(lookupFrom(env)); err != nil {
		t.Fatal(err)
	}
	if c.DBStatementTimeout != 0 || c.RedisOpTimeout != 500*time.Millisecond || !c.RedisRequired || c.MetricsAddr != "127.0.0.1:9190" {
		t.Fatalf("覆盖值不符：%+v", c)
	}
	for k, v := range map[string]string{
		"GOEPAY_METRICS_ADDR":        "127.0.0.1:8190", // 与业务端口相同
		"GOEPAY_REDIS_OP_TIMEOUT_MS": "1",
	} {
		env := validEnv()
		env[k] = v
		if _, err := FromLookup(lookupFrom(env)); err == nil || !strings.Contains(err.Error(), k) {
			t.Fatalf("%s=%s 应报错：%v", k, v, err)
		}
	}
	env = validEnv()
	env["GOEPAY_METRICS_ADDR"] = "no-port"
	if _, err := FromLookup(lookupFrom(env)); err == nil {
		t.Fatal("非法的指标地址应报错")
	}
}
