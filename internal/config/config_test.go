package config

import (
	"crypto/rand"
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
		"GOEPAY_MASTER_KEY":   base64.StdEncoding.EncodeToString(testKey()),
	}
}

// testKey 返回一把「看起来随机」的固定主密钥（32 个互不相同的字节），生产环境的弱密钥检查不会拒绝它。
func testKey() []byte {
	k := make([]byte, 32)
	for i := range k {
		k[i] = byte(i*7 + 3)
	}
	return k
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

// 回归（安全审查 D10）：生产环境下指标端口监听非本机地址必须显式放行；其它环境只告警。
func TestMetricsAddrRemote(t *testing.T) {
	prod := func() map[string]string {
		env := validEnv()
		env["GOEPAY_ENV"] = "prod"
		env["GOEPAY_SITE_URL"] = "https://pay.example.com/"
		env["GOEPAY_TRUSTED_PROXIES"] = "127.0.0.1"
		return env
	}
	env := prod()
	env["GOEPAY_METRICS_ADDR"] = "0.0.0.0:9190"
	if _, err := FromLookup(lookupFrom(env)); err == nil || !strings.Contains(err.Error(), "GOEPAY_METRICS_ALLOW_REMOTE") {
		t.Fatalf("生产环境非本机指标端口应拒绝启动：%v", err)
	}
	env["GOEPAY_METRICS_ALLOW_REMOTE"] = "true"
	c, err := FromLookup(lookupFrom(env))
	if err != nil || !c.MetricsAllowRemote {
		t.Fatalf("显式放行后应能启动：%v", err)
	}
	if len(c.Warnings) != 1 || !strings.Contains(c.Warnings[0], "GOEPAY_METRICS_ADDR") {
		t.Fatalf("放行后仍应告警：%v", c.Warnings)
	}
	for _, addr := range []string{"127.0.0.1:9190", "[::1]:9190", "localhost:9190"} {
		env = prod()
		env["GOEPAY_METRICS_ADDR"] = addr
		if c, err := FromLookup(lookupFrom(env)); err != nil || len(c.Warnings) != 0 {
			t.Fatalf("本机地址 %s 不应拒绝或告警：%v %v", addr, err, c)
		}
	}
	// 非生产环境：不拒绝，只告警
	env = validEnv()
	env["GOEPAY_METRICS_ADDR"] = "10.0.0.5:9190"
	if c, err := FromLookup(lookupFrom(env)); err != nil || len(c.Warnings) != 1 {
		t.Fatalf("开发环境应只告警：%v %+v", err, c)
	}
}

// 回归（安全审查 D10）：生产环境拒绝明显不是随机数的主密钥；随机密钥、以及非生产环境不受影响。
func TestWeakMasterKey(t *testing.T) {
	prod := validEnv()
	prod["GOEPAY_ENV"] = "prod"
	prod["GOEPAY_SITE_URL"] = "https://pay.example.com/"
	prod["GOEPAY_TRUSTED_PROXIES"] = "127.0.0.1"
	for name, key := range map[string][]byte{
		"全 0":  make([]byte, 32),
		"重复字节": []byte(strings.Repeat("A", 32)),
		"短词循环": []byte(strings.Repeat("passw0rd", 4)),
	} {
		prod["GOEPAY_MASTER_KEY"] = base64.StdEncoding.EncodeToString(key)
		if _, err := FromLookup(lookupFrom(prod)); err == nil || !strings.Contains(err.Error(), "不是随机数") {
			t.Errorf("%s：生产环境应拒绝弱主密钥：%v", name, err)
		}
	}
	// 像口令或十六进制文本的密钥：不拒绝（不能让已经这样部署的实例升级后起不来），只告警
	for name, key := range map[string][]byte{
		"十六进制文本": []byte("0123456789abcdef0123456789abcdef"),
		"一句口令":   []byte("correct horse battery staple!!!!"),
	} {
		prod["GOEPAY_MASTER_KEY"] = base64.StdEncoding.EncodeToString(key)
		c, err := FromLookup(lookupFrom(prod))
		if err != nil || len(c.Warnings) != 1 || !strings.Contains(c.Warnings[0], "GOEPAY_MASTER_KEY") {
			t.Errorf("%s：应能启动并告警：%v %+v", name, err, c)
		}
	}
	prod["GOEPAY_MASTER_KEY"] = base64.StdEncoding.EncodeToString(testKey())
	if c, err := FromLookup(lookupFrom(prod)); err != nil || len(c.Warnings) != 0 {
		t.Fatalf("正常密钥应接受且不告警：%v", err)
	}
	dev := validEnv()
	dev["GOEPAY_MASTER_KEY"] = base64.StdEncoding.EncodeToString(make([]byte, 32))
	if _, err := FromLookup(lookupFrom(dev)); err != nil {
		t.Fatalf("非生产环境不做弱密钥检查（测试与本地开发常用固定密钥）：%v", err)
	}
	// 真正随机的密钥永远不会被这条规则拒绝
	for i := 0; i < 2000; i++ {
		k := make([]byte, 32)
		if _, err := rand.Read(k); err != nil {
			t.Fatal(err)
		}
		if distinctBytes(k) < weakKeyWarn {
			t.Fatalf("随机密钥被误判为弱密钥：%x", k)
		}
	}
}

// 回归（安全审查 D10）：启动告警——监听本机却没有可信代理；远程数据库不加密；远程 Redis 没有口令。
func TestConfigWarnings(t *testing.T) {
	prod := func() map[string]string {
		env := validEnv()
		env["GOEPAY_ENV"] = "prod"
		env["GOEPAY_SITE_URL"] = "https://pay.example.com/"
		return env
	}
	has := func(c *Config, sub string) bool {
		for _, w := range c.Warnings {
			if strings.Contains(w, sub) {
				return true
			}
		}
		return false
	}
	// 生产 + 监听本机 + 没有可信代理
	c, err := FromLookup(lookupFrom(prod()))
	if err != nil || !has(c, "GOEPAY_TRUSTED_PROXIES") {
		t.Fatalf("应告警缺少可信代理：%v %v", err, c)
	}
	env := prod()
	env["GOEPAY_TRUSTED_PROXIES"] = "127.0.0.1,::1"
	if c, err = FromLookup(lookupFrom(env)); err != nil || len(c.Warnings) != 0 {
		t.Fatalf("配置完整时不应有告警：%v %v", err, c.Warnings)
	}
	env = prod()
	env["GOEPAY_HTTP_ADDR"] = "0.0.0.0:8190" // 直接对外（或容器内）：不假设有反向代理
	if c, err = FromLookup(lookupFrom(env)); err != nil || has(c, "GOEPAY_TRUSTED_PROXIES") {
		t.Fatalf("非本机监听不应告警可信代理：%v %v", err, c.Warnings)
	}
	// 开发环境不告警（本机直接访问很常见）
	if c, err = FromLookup(lookupFrom(validEnv())); err != nil || len(c.Warnings) != 0 {
		t.Fatalf("开发环境默认配置不应有告警：%v %v", err, c.Warnings)
	}

	// 数据库
	for url, want := range map[string]bool{
		"postgres://u:p@db.example.com:5432/goepay?sslmode=disable":     true,
		"postgres://u:p@10.0.0.9:5432/goepay?sslmode=disable":           true,
		"postgres://u:p@db.example.com:5432/goepay?sslmode=verify-full": false,
		"postgres://u:p@db.example.com:5432/goepay":                     false,
		"postgres://u:p@127.0.0.1:5432/goepay?sslmode=disable":          false,
		"postgres://u:p@localhost/goepay?sslmode=disable":               false,
		"postgres://u:p@postgres:5432/goepay?sslmode=disable":           false, // compose 服务名
		"postgres:///goepay?host=/var/run/postgresql&sslmode=disable":   false,
	} {
		env := validEnv()
		env["GOEPAY_DATABASE_URL"] = url
		c, err := FromLookup(lookupFrom(env))
		if err != nil || has(c, "sslmode=disable") != want {
			t.Errorf("%s：告警=%v 期望 %v（%v）", url, has(c, "sslmode=disable"), want, err)
		}
		// 告警里不得带出连接串里的口令
		for _, w := range c.Warnings {
			if strings.Contains(w, "u:p@") {
				t.Errorf("告警不应包含口令：%s", w)
			}
		}
	}
	// Redis
	for url, want := range map[string]bool{
		"redis://cache.example.com:6379/0":         true,
		"redis://10.0.0.9:6379/0":                  true,
		"redis://:secret@cache.example.com:6379/0": false,
		"redis://127.0.0.1:6379/0":                 false,
		"redis://redis:6379/0":                     false,
	} {
		env := validEnv()
		env["GOEPAY_REDIS_URL"] = url
		c, err := FromLookup(lookupFrom(env))
		if err != nil || has(c, "GOEPAY_REDIS_URL") != want {
			t.Errorf("%s：告警=%v 期望 %v（%v）", url, has(c, "GOEPAY_REDIS_URL"), want, err)
		}
	}
}
