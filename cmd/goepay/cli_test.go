package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/sign"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
)

// cliEnv 把 GOEPAY_* 环境变量指向一个独立的测试 schema 与 miniredis，返回可直接查询该 schema 的连接池。
func cliEnv(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, schema := testutil.NewDBWithSchema(t)
	_, mr := testutil.NewMiniRedis(t)
	dsn := testutil.DSN()
	if strings.Contains(dsn, "?") {
		dsn += "&search_path=" + schema
	} else {
		dsn += "?search_path=" + schema
	}
	t.Setenv("GOEPAY_ENV", "test")
	t.Setenv("GOEPAY_DATABASE_URL", dsn)
	t.Setenv("GOEPAY_REDIS_URL", "redis://"+mr.Addr()+"/0")
	t.Setenv("GOEPAY_MASTER_KEY", base64.StdEncoding.EncodeToString(testutil.MasterKey))
	t.Setenv("GOEPAY_SITE_URL", "http://pay.test.example/")
	t.Setenv("GOEPAY_LOG_LEVEL", "error")
	return pool
}

// goepay 运行一条命令，返回退出码与输出。
func goepay(t *testing.T, stdin string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errb bytes.Buffer
	code = run(context.Background(), args, stdio{in: strings.NewReader(stdin), out: &out, err: &errb})
	return code, out.String(), errb.String()
}

func TestUsageAndUnknownCommand(t *testing.T) {
	if code, _, errs := goepay(t, ""); code != 2 || !strings.Contains(errs, "用法") {
		t.Fatalf("无参数：%d %q", code, errs)
	}
	if code, _, errs := goepay(t, "", "frobnicate"); code != 2 || !strings.Contains(errs, "未知命令") {
		t.Fatalf("未知命令：%d %q", code, errs)
	}
	if code, out, _ := goepay(t, "", "help"); code != 0 || !strings.Contains(out, "import-epay") {
		t.Fatalf("help：%d %q", code, out)
	}
	if code, out, _ := goepay(t, "", "version"); code != 0 || !strings.HasPrefix(out, "goepay ") {
		t.Fatalf("version：%d %q", code, out)
	}
	if code, _, errs := goepay(t, "", "migrate", "--no-such-flag"); code != 2 || !strings.Contains(errs, "用法") {
		t.Fatalf("未知参数：%d %q", code, errs)
	}
	if code, _, _ := goepay(t, "", "server", "--help"); code != 0 {
		t.Fatalf("--help 应返回 0：%d", code)
	}
	if code, _, errs := goepay(t, "", "worker", "extra"); code != 2 || !strings.Contains(errs, "多余的参数") {
		t.Fatalf("多余参数：%d %q", code, errs)
	}
	if code, _, errs := goepay(t, "", "admin"); code != 2 || !strings.Contains(errs, "create") {
		t.Fatalf("admin 无子命令：%d %q", code, errs)
	}
}

// 默认配置必须安全：没有主密钥时拒绝启动，并告诉用户怎么生成。
func TestMissingMasterKeyRefusesToStart(t *testing.T) {
	cliEnv(t)
	t.Setenv("GOEPAY_MASTER_KEY", "")
	for _, args := range [][]string{{"server"}, {"worker"}, {"migrate"}, {"admin", "list"}} {
		code, _, errs := goepay(t, "", args...)
		if code != 1 || !strings.Contains(errs, "GOEPAY_MASTER_KEY") || !strings.Contains(errs, "goepay keygen") {
			t.Fatalf("%v：%d %q", args, code, errs)
		}
	}
}

func TestKeygenMasterKey(t *testing.T) {
	code, out, errs := goepay(t, "", "keygen")
	if code != 0 {
		t.Fatalf("%d %q", code, errs)
	}
	line := strings.TrimSpace(out)
	val, ok := strings.CutPrefix(line, "GOEPAY_MASTER_KEY=")
	if !ok || strings.Contains(line, "\n") {
		t.Fatalf("标准输出应只有一行 KEY=VALUE：%q", out)
	}
	if raw, err := base64.StdEncoding.DecodeString(val); err != nil || len(raw) != 32 {
		t.Fatalf("主密钥应为 32 字节的 base64：%v", err)
	}
	_, out2, _ := goepay(t, "", "keygen")
	if out2 == out {
		t.Fatal("每次生成的主密钥应不同")
	}
	if code, _, _ := goepay(t, "", "keygen", "--force"); code != 1 {
		t.Fatalf("--force 必须与 --platform 合用：%d", code)
	}
}

func TestKeygenPlatform(t *testing.T) {
	cliEnv(t)
	code, pub1, errs := goepay(t, "", "keygen", "--platform")
	if code != 0 {
		t.Fatalf("%d %q", code, errs)
	}
	if _, err := sign.ParsePublicKey(strings.TrimSpace(pub1)); err != nil {
		t.Fatalf("应输出平台公钥：%v", err)
	}
	// 已存在：不覆盖
	if _, pub2, _ := goepay(t, "", "keygen", "--platform"); pub2 != pub1 {
		t.Fatal("已有密钥对时不应重新生成")
	}
	// --force：更换
	code, pub3, errs := goepay(t, "", "keygen", "--platform", "--force")
	if code != 0 || pub3 == pub1 {
		t.Fatalf("--force 应更换密钥对：%d %q", code, errs)
	}
	if _, err := sign.ParsePublicKey(strings.TrimSpace(pub3)); err != nil {
		t.Fatal(err)
	}
}

func TestMigrateCommand(t *testing.T) {
	cliEnv(t) // schema 已由 testutil 迁移完毕
	code, out, errs := goepay(t, "", "migrate")
	if code != 0 || !strings.Contains(out, "无需迁移") {
		t.Fatalf("%d %q %q", code, out, errs)
	}
	code, out, errs = goepay(t, "", "migrate", "--status")
	if code != 0 || !strings.Contains(out, "0001_init") || !strings.Contains(out, "已执行") || strings.Contains(out, "未执行") {
		t.Fatalf("%d %q %q", code, out, errs)
	}
}

func TestAdminCreatePasswdList(t *testing.T) {
	pool := cliEnv(t)
	ctx := testutil.Ctx(t)

	if code, out, _ := goepay(t, "", "admin", "list"); code != 0 || !strings.Contains(out, "还没有管理员") {
		t.Fatalf("空列表：%d %q", code, out)
	}

	// 没有任何默认口令：非终端下必须显式给出口令来源
	if code, _, errs := goepay(t, "", "admin", "create", "--username", "root"); code != 1 || !strings.Contains(errs, "--password-stdin") {
		t.Fatalf("应要求指定口令来源：%d %q", code, errs)
	}
	if code, _, errs := goepay(t, "short\n", "admin", "create", "--username", "root", "--password-stdin"); code != 1 || errs == "" {
		t.Fatalf("弱口令应被拒绝：%d %q", code, errs)
	}
	if code, _, _ := goepay(t, "x\n", "admin", "create", "--username", "a b", "--password-stdin"); code != 1 {
		t.Fatal("非法用户名应被拒绝")
	}
	if n, _ := store.AdminCount(ctx, pool, false); n != 0 {
		t.Fatalf("失败的创建不应留下记录：%d", n)
	}

	// 第一个管理员：默认超级管理员
	const pw = "correct horse battery"
	code, out, errs := goepay(t, pw+"\n", "admin", "create", "--username", "root", "--password-stdin")
	if code != 0 || !strings.Contains(out, "超级管理员") {
		t.Fatalf("%d %q %q", code, out, errs)
	}
	if strings.Contains(out+errs, pw) {
		t.Fatal("自行提供的口令不应被回显")
	}
	root, err := store.AdminGetByUsername(ctx, pool, "root")
	if err != nil || !root.IsSuper || root.Status != model.StatusOn || root.TOTPEnabled {
		t.Fatalf("%+v %v", root, err)
	}
	if !strings.HasPrefix(root.PasswordHash, "$argon2id$") {
		t.Fatalf("口令应以 argon2id 存储：%q", root.PasswordHash[:10])
	}
	if ok, _ := auth.VerifyPassword(root.PasswordHash, pw, ""); !ok {
		t.Fatal("口令校验失败")
	}

	// 重名；已有超管后必须明确权限
	if code, _, errs := goepay(t, pw+"\n", "admin", "create", "--username", "root", "--password-stdin", "--super"); code != 1 || !strings.Contains(errs, "已存在") {
		t.Fatalf("重名：%d %q", code, errs)
	}
	if code, _, errs := goepay(t, "", "admin", "create", "--username", "ops", "--generate"); code != 1 || !strings.Contains(errs, "--perms") {
		t.Fatalf("应要求明确权限：%d %q", code, errs)
	}
	if code, _, errs := goepay(t, "", "admin", "create", "--username", "ops", "--generate", "--perms", "order.view,no.such"); code != 1 || !strings.Contains(errs, "no.such") {
		t.Fatalf("未知权限点：%d %q", code, errs)
	}
	if code, _, _ := goepay(t, "", "admin", "create", "--username", "ops", "--generate", "--super", "--perms", "order.view"); code != 1 {
		t.Fatal("--super 与 --perms 互斥")
	}

	// 普通管理员 + 随机口令（只显示一次）
	code, out, errs = goepay(t, "", "admin", "create", "--username", "ops", "--generate", "--perms", "order.view, merchant.view")
	if code != 0 {
		t.Fatalf("%d %q", code, errs)
	}
	gen := out[strings.LastIndex(out, "：")+len("："):]
	gen = strings.TrimSpace(gen)
	ops, err := store.AdminGetByUsername(ctx, pool, "ops")
	if err != nil || ops.IsSuper || len(ops.Permissions) != 2 || ops.Permissions[1] != model.PermMerchantView {
		t.Fatalf("%+v %v", ops, err)
	}
	if ok, _ := auth.VerifyPassword(ops.PasswordHash, gen, ""); !ok || len(gen) != 20 {
		t.Fatalf("随机口令应能登录：%q", gen)
	}

	// passwd：改口令 + 关闭两步验证
	sealed := "enc:v1:placeholder"
	if _, err := store.AdminUpdate(ctx, pool, ops.ID, store.Fields{"totp_enabled": true, "totp_secret": &sealed}); err != nil {
		t.Fatal(err)
	}
	const pw2 = "another long passphrase"
	code, out, errs = goepay(t, pw2+"\n", "admin", "passwd", "--username", "ops", "--password-stdin", "--reset-totp")
	if code != 0 || !strings.Contains(out, "已重置") {
		t.Fatalf("%d %q %q", code, out, errs)
	}
	ops, _ = store.AdminGetByUsername(ctx, pool, "ops")
	if ok, _ := auth.VerifyPassword(ops.PasswordHash, pw2, ""); !ok {
		t.Fatal("新口令未生效")
	}
	if ok, _ := auth.VerifyPassword(ops.PasswordHash, gen, ""); ok {
		t.Fatal("旧口令应失效")
	}
	if ops.TOTPEnabled || ops.TOTPSecret != nil {
		t.Fatalf("--reset-totp 应关闭两步验证：%+v", ops)
	}
	if code, _, errs := goepay(t, pw2+"\n", "admin", "passwd", "--username", "ghost", "--password-stdin"); code != 1 || !strings.Contains(errs, "不存在") {
		t.Fatalf("不存在的管理员：%d %q", code, errs)
	}

	code, out, _ = goepay(t, "", "admin", "list")
	if code != 0 || !strings.Contains(out, "root") || !strings.Contains(out, "ops") || !strings.Contains(out, "超级管理员") {
		t.Fatalf("list：%d %q", code, out)
	}
	// 操作留有审计记录，且不含口令
	var n int
	var leaked bool
	if err := pool.QueryRow(ctx, `SELECT count(*), COALESCE(bool_or(detail::text LIKE '%passphrase%' OR detail::text LIKE '%battery%'), false) FROM audit_logs`).Scan(&n, &leaked); err != nil {
		t.Fatal(err)
	}
	if n != 3 || leaked {
		t.Fatalf("应有 3 条审计记录且不含口令：n=%d leaked=%v", n, leaked)
	}
}

func TestImportEpayArguments(t *testing.T) {
	cliEnv(t)
	if code, _, errs := goepay(t, "", "import-epay"); code != 1 || !strings.Contains(errs, "--mysql") {
		t.Fatalf("缺少连接串：%d %q", code, errs)
	}
	// 危险参数与非法参数在连接源库之前就被拒绝
	const dsn = "user:pass@tcp(127.0.0.1:1)/epay"
	if code, _, errs := goepay(t, "", "import-epay", "--mysql", dsn, "--truncate"); code != 1 || !strings.Contains(errs, "--yes") {
		t.Fatalf("--truncate 应要求二次确认：%d %q", code, errs)
	}
	if code, _, errs := goepay(t, "", "import-epay", "--mysql", dsn, "--only", "nonsense"); code != 1 || !strings.Contains(errs, "--only") {
		t.Fatalf("不认识的 --only 应报错：%d %q", code, errs)
	}
	if code, _, errs := goepay(t, "", "import-epay", "--mysql", dsn, "--cert-dir", "/nonexistent/cert"); code != 1 || !strings.Contains(errs, "--cert-dir") {
		t.Fatalf("证书目录不存在应报错：%d %q", code, errs)
	}
	// 源库连不上：报错，且错误信息不回显连接串里的账号口令
	code, out, errs := goepay(t, "", "import-epay", "--mysql", dsn, "--dry-run")
	if code != 1 || !strings.Contains(errs, "源库") {
		t.Fatalf("源库不可达应报错：%d %q", code, errs)
	}
	if strings.Contains(errs+out, "user:pass") || strings.Contains(errs+out, "pass@") {
		t.Fatal("错误信息不应回显连接串")
	}
	if code, _, errs := goepay(t, "", "import-epay", "--mysql", "not a dsn"); code != 1 || strings.Contains(errs, "not a dsn") {
		t.Fatalf("连接串格式错误应报错且不回显：%d %q", code, errs)
	}
}
