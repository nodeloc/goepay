package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/nodeloc/goepay/internal/app"
	"github.com/nodeloc/goepay/internal/config"
	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/importer"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/secret"
	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/sign"
	"github.com/nodeloc/goepay/internal/store"
)

// openApp 为一次性命令装配 App（不启动后台订阅，不注册通道插件）。
// 一次性命令（导入旧库、批量操作）的单条语句可能很长：不使用在线服务的会话超时。
func openApp(ctx context.Context) (*app.App, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, err
	}
	cfg.DBStatementTimeout, cfg.DBIdleTxTimeout = 0, 0
	return app.New(ctx, cfg)
}

// ---------------------------------------------------------------- migrate

func cmdMigrate(ctx context.Context, std stdio, args []string) error {
	fs := newFlagSet(std, "migrate", "migrate [--status] [--lock-timeout 5s]")
	status := fs.Bool("status", false, "只列出迁移及其执行时间，不做任何改动")
	lockTimeout := fs.Duration("lock-timeout", db.DefaultLockTimeout, "事务内迁移等待表锁的上限（lock_timeout），超时报错，可稍后重试；0 表示不限")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	// 迁移用小连接池即可
	pool, err := db.Open(ctx, cfg.DatabaseURL, db.Options{MaxConns: 2})
	if err != nil {
		return err
	}
	defer pool.Close()

	if *status {
		ms, err := db.MigrationStatus(ctx, pool)
		if err != nil {
			return err
		}
		tw := tabwriter.NewWriter(std.out, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "迁移\t状态")
		for _, m := range ms {
			state := "未执行"
			if m.AppliedAt != nil {
				state = "已执行 " + m.AppliedAt.In(model.Location).Format("2006-01-02 15:04:05")
			}
			fmt.Fprintf(tw, "%s\t%s\n", m.Version, state)
		}
		return tw.Flush()
	}

	lt := *lockTimeout
	if lt == 0 {
		lt = -1 // MigrateOptions 里 0 表示默认值，负数表示不限
	}
	done, err := db.MigrateWith(ctx, pool, db.MigrateOptions{LockTimeout: lt})
	for _, v := range done {
		fmt.Fprintln(std.out, "已执行迁移：", v)
	}
	if err != nil {
		return err
	}
	if len(done) == 0 {
		fmt.Fprintln(std.out, "数据库已是最新，无需迁移")
	}
	return nil
}

// ---------------------------------------------------------------- admin

const adminUsage = `用法：goepay admin <子命令> [参数]

子命令：
  create --username <用户名> [--super | --perms a,b,c] [--password-stdin | --generate]
         创建管理员。系统里还没有超级管理员时默认创建超级管理员
  passwd --username <用户名> [--password-stdin | --generate] [--reset-totp]
         重置口令并吊销该管理员的全部会话；--reset-totp 同时关闭两步验证
  list   列出管理员
  rehash-legacy
         把从易支付导入、仍以旧 MD5 格式保存的商户登录口令哈希再包一层 argon2id（商户口令不变，可重复执行）

口令的三种给法：在终端里交互输入（默认）；--password-stdin 从标准输入读取一行；--generate 随机生成并只显示一次。
不提供通过命令行参数传入口令的方式（会留在 shell 历史和进程列表里）。
`

func cmdAdmin(ctx context.Context, std stdio, args []string) error {
	if len(args) == 0 {
		fmt.Fprint(std.err, adminUsage)
		return errUsage
	}
	switch args[0] {
	case "create":
		return cmdAdminCreate(ctx, std, args[1:])
	case "passwd":
		return cmdAdminPasswd(ctx, std, args[1:])
	case "list":
		return cmdAdminList(ctx, std, args[1:])
	case "rehash-legacy":
		return cmdAdminRehashLegacy(ctx, std, args[1:])
	case "help", "--help", "-h":
		fmt.Fprint(std.out, adminUsage)
		return nil
	}
	fmt.Fprintf(std.err, "未知的 admin 子命令：%s\n\n%s", args[0], adminUsage)
	return errUsage
}

// validUsername 限制后台用户名：3–32 位字母、数字、下划线、点、连字符。
func validUsername(s string) bool {
	if len(s) < 3 || len(s) > 32 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '.' || c == '-') {
			return false
		}
	}
	return true
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func cmdAdminCreate(ctx context.Context, std stdio, args []string) error {
	fs := newFlagSet(std, "admin create", "admin create --username <用户名> [--super | --perms a,b,c] [--password-stdin | --generate]")
	username := fs.String("username", "", "用户名（3–32 位字母、数字、下划线、点、连字符）")
	super := fs.Bool("super", false, "创建超级管理员（拥有全部权限）")
	perms := fs.String("perms", "", "普通管理员的权限点，逗号分隔（如 order.view,merchant.view）")
	pwStdin := fs.Bool("password-stdin", false, "从标准输入读取口令（一行）")
	generate := fs.Bool("generate", false, "随机生成口令并显示一次")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	name := strings.TrimSpace(*username)
	if !validUsername(name) {
		return model.BadRequest("用户名需为 3–32 位字母、数字、下划线、点或连字符（--username）")
	}
	permList := splitList(*perms)
	if *super && len(permList) > 0 {
		return model.BadRequest("--super 与 --perms 不能同时使用")
	}
	if bad := model.InvalidPerms(permList); len(bad) > 0 {
		return model.BadRequest("未知的权限点：%s（可用：%s）", strings.Join(bad, ", "), strings.Join(permKeys(), ", "))
	}

	a, err := openApp(ctx)
	if err != nil {
		return err
	}
	defer a.Close()

	isSuper := *super
	if !isSuper && len(permList) == 0 {
		n, err := store.AdminCount(ctx, a.Pool, true)
		if err != nil {
			return fmt.Errorf("查询管理员失败（是否已执行 goepay migrate？）：%w", err)
		}
		if n > 0 {
			return model.BadRequest("已存在超级管理员，请用 --super 或 --perms 明确指定新管理员的权限")
		}
		isSuper = true // 第一个管理员必须是超级管理员，否则没人能管理账号
	}
	if _, err := store.AdminGetByUsername(ctx, a.Pool, name); err == nil {
		return model.Conflict("管理员 %s 已存在（重置口令请用 goepay admin passwd）", name)
	} else if !errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("查询管理员失败（是否已执行 goepay migrate？）：%w", err)
	}

	pw, generated, err := obtainPassword(std, *pwStdin, *generate)
	if err != nil {
		return err
	}
	hash, err := auth.HashPassword(pw)
	if err != nil {
		return err
	}
	admin := &model.AdminUser{Username: name, PasswordHash: hash, IsSuper: isSuper, Permissions: permList, Status: model.StatusOn}
	if err := store.AdminInsert(ctx, a.Pool, admin); err != nil {
		if db.IsUniqueViolation(err) {
			return model.Conflict("管理员 %s 已存在", name)
		}
		return fmt.Errorf("创建管理员失败：%w", err)
	}
	a.Auth.AuditAs(ctx, model.ActorSystem, 0, "", "admin.create", name, map[string]any{"via": "cli", "is_super": isSuper, "permissions": permList})

	role := "普通管理员"
	if isSuper {
		role = "超级管理员"
	}
	fmt.Fprintf(std.out, "已创建%s：%s（ID %d）\n", role, admin.Username, admin.ID)
	if generated {
		fmt.Fprintf(std.out, "初始口令（只显示这一次，请登录后立即修改并开启两步验证）：%s\n", pw)
	}
	return nil
}

func cmdAdminPasswd(ctx context.Context, std stdio, args []string) error {
	fs := newFlagSet(std, "admin passwd", "admin passwd --username <用户名> [--password-stdin | --generate] [--reset-totp]")
	username := fs.String("username", "", "用户名")
	pwStdin := fs.Bool("password-stdin", false, "从标准输入读取口令（一行）")
	generate := fs.Bool("generate", false, "随机生成口令并显示一次")
	resetTOTP := fs.Bool("reset-totp", false, "同时关闭两步验证（验证器丢失时使用）")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	name := strings.TrimSpace(*username)
	if name == "" {
		return model.BadRequest("请用 --username 指定管理员")
	}
	a, err := openApp(ctx)
	if err != nil {
		return err
	}
	defer a.Close()

	admin, err := store.AdminGetByUsername(ctx, a.Pool, name)
	if errors.Is(err, store.ErrNotFound) {
		return model.NotFound("管理员 %s 不存在", name)
	}
	if err != nil {
		return fmt.Errorf("查询管理员失败（是否已执行 goepay migrate？）：%w", err)
	}
	pw, generated, err := obtainPassword(std, *pwStdin, *generate)
	if err != nil {
		return err
	}
	if *resetTOTP {
		if _, err := store.AdminUpdate(ctx, a.Pool, admin.ID, store.Fields{"totp_enabled": false, "totp_secret": nil}); err != nil {
			return fmt.Errorf("关闭两步验证失败：%w", err)
		}
	}
	if err := a.Auth.AdminSetPassword(ctx, admin.ID, pw); err != nil {
		return err
	}
	// 口令重置通常是因为账号被锁或忘记口令：一并解除登录锁定
	if err := a.Auth.UnlockSubject(ctx, auth.LoginSubject(auth.KindAdmin, admin.Username)); err != nil {
		a.Logger.Warn("解除登录锁定失败", "err", err)
	}
	// 二次验证（敏感操作前再输一次密码）的失败计数是另一套，也一并清除
	if err := a.Auth.UnlockSubject(ctx, auth.ReauthSubject(auth.KindAdmin, admin.ID)); err != nil {
		a.Logger.Warn("解除二次验证锁定失败", "err", err)
	}
	a.Auth.AuditAs(ctx, model.ActorSystem, 0, "", "admin.passwd", name, map[string]any{"via": "cli", "reset_totp": *resetTOTP})

	fmt.Fprintf(std.out, "已重置 %s 的口令，其全部登录会话已失效\n", admin.Username)
	if *resetTOTP {
		fmt.Fprintln(std.out, "两步验证已关闭，请登录后重新绑定")
	}
	if generated {
		fmt.Fprintf(std.out, "新口令（只显示这一次）：%s\n", pw)
	}
	return nil
}

func cmdAdminList(ctx context.Context, std stdio, args []string) error {
	fs := newFlagSet(std, "admin list", "admin list")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	a, err := openApp(ctx)
	if err != nil {
		return err
	}
	defer a.Close()
	list, err := store.AdminList(ctx, a.Pool)
	if err != nil {
		return fmt.Errorf("查询管理员失败（是否已执行 goepay migrate？）：%w", err)
	}
	if len(list) == 0 {
		fmt.Fprintln(std.out, "还没有管理员，请运行：goepay admin create --username <用户名>")
		return nil
	}
	tw := tabwriter.NewWriter(std.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\t用户名\t角色\t状态\t两步验证\t最近登录")
	for _, u := range list {
		role, state, totp, last := "普通", "启用", "未开启", "-"
		if u.IsSuper {
			role = "超级管理员"
		}
		if u.Status != model.StatusOn {
			state = "停用"
		}
		if u.TOTPEnabled {
			totp = "已开启"
		}
		if u.LastLoginAt != nil {
			last = u.LastLoginAt.In(model.Location).Format("2006-01-02 15:04:05")
		}
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\n", u.ID, u.Username, role, state, totp, last)
	}
	return tw.Flush()
}

func cmdAdminRehashLegacy(ctx context.Context, std stdio, args []string) error {
	fs := newFlagSet(std, "admin rehash-legacy", "admin rehash-legacy")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	a, err := openApp(ctx)
	if err != nil {
		return err
	}
	defer a.Close()
	n, err := a.Account.RehashLegacyPasswords(ctx, func(done int) {
		fmt.Fprintf(std.out, "已处理 %d 个商户…\n", done)
	})
	if n > 0 {
		a.Auth.AuditAs(ctx, model.ActorSystem, 0, "", "merchant.password.rehash_legacy", "", map[string]any{"via": "cli", "count": n})
	}
	if err != nil {
		return err
	}
	if n == 0 {
		fmt.Fprintln(std.out, "没有需要处理的旧口令哈希")
		return nil
	}
	fmt.Fprintf(std.out, "已包装 %d 个商户的旧口令哈希（商户登录口令不变）\n", n)
	return nil
}

func permKeys() []string {
	defs := model.AllPerms()
	out := make([]string, 0, len(defs))
	for _, d := range defs {
		out = append(out, d.Key)
	}
	return out
}

// ---------------------------------------------------------------- keygen

func cmdKeygen(ctx context.Context, std stdio, args []string) error {
	fs := newFlagSet(std, "keygen", "keygen [--platform [--force]]")
	platform := fs.Bool("platform", false, "生成平台 RSA 密钥对并写入数据库（已存在则只显示公钥）")
	force := fs.Bool("force", false, "与 --platform 合用：覆盖已有的平台密钥对（商户需要同步更换平台公钥）")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if !*platform {
		if *force {
			return model.BadRequest("--force 只能与 --platform 一起使用")
		}
		key, err := secret.GenerateKey()
		if err != nil {
			return err
		}
		// 密钥写到标准输出，说明写到标准错误：便于 `goepay keygen >> .env`
		fmt.Fprintf(std.out, "GOEPAY_MASTER_KEY=%s\n", key)
		fmt.Fprintln(std.err, "请把上面这一行写入 .env 或部署环境变量，并妥善备份。")
		fmt.Fprintln(std.err, "主密钥用于加密数据库中的商户密钥、通道参数等敏感字段：丢失后这些数据无法恢复，泄露后等同于明文。")
		return nil
	}

	a, err := openApp(ctx)
	if err != nil {
		return err
	}
	defer a.Close()
	if *force {
		priv, pub, err := sign.GenerateKeyPair(2048)
		if err != nil {
			return err
		}
		if err := a.Conf.SetPlatformKeys(ctx, priv, pub); err != nil {
			return fmt.Errorf("写入平台密钥对失败（是否已执行 goepay migrate？）：%w", err)
		}
		a.Auth.AuditAs(ctx, model.ActorSystem, 0, "", "platform_keys.rotate", "", map[string]any{"via": "cli"})
		fmt.Fprintln(std.err, "已更换平台密钥对。使用 RSA 验签的商户需要更新平台公钥，否则会验签失败。")
	} else if err := a.Conf.EnsurePlatformKeys(ctx); err != nil {
		return fmt.Errorf("初始化平台密钥对失败（是否已执行 goepay migrate？）：%w", err)
	}
	a.Conf.Invalidate(ctx)
	fmt.Fprintln(std.err, "平台公钥（提供给商户用于验证回调签名）：")
	fmt.Fprintln(std.out, a.Conf.PlatformPublicKey(ctx))
	return nil
}

// ---------------------------------------------------------------- import-epay

// envImportDSN 可以代替 --mysql，避免连接串（含密码）出现在进程列表与 shell 历史里。
const envImportDSN = "GOEPAY_IMPORT_MYSQL_DSN"

func cmdImport(ctx context.Context, std stdio, args []string) error {
	fs := newFlagSet(std, "import-epay",
		"import-epay --mysql 'user:pass@tcp(127.0.0.1:3306)/epay' [--prefix pay_] [--cert-dir 目录] [--dry-run] [--truncate --yes] [--only 数据,…] [--skip-site-url] [--disable-channels]")
	dsn := fs.String("mysql", "", "源库 MySQL 连接串；也可以用环境变量 "+envImportDSN+" 提供")
	prefix := fs.String("prefix", "pay_", "源库表前缀")
	certDir := fs.String("cert-dir", "", "易支付的证书目录：通道参数里保存的证书文件名会从这里读出内容并写入通道配置")
	dryRun := fs.Bool("dry-run", false, "演练：完整执行并输出校验报告，最后回滚，不写入任何数据")
	truncate := fs.Bool("truncate", false, "导入前清空目标库的业务表（商户、订单、退款、流水、通道等；不动管理员与未涉及的系统配置），需配合 --yes")
	yes := fs.Bool("yes", false, "确认执行 --truncate")
	only := fs.String("only", "", "只导入指定的数据，逗号分隔（"+strings.Join(importer.StepNames(), "、")+"）；默认全部")
	skipSiteURL := fs.Bool("skip-site-url", false, "不带入源站的站点地址（并行验证阶段使用，新站继续用 GOEPAY_SITE_URL）")
	disableChannels := fs.Bool("disable-channels", false, "所有通道导入为关闭状态（演练 / 并行验证环境使用，正式切换时再在后台开启）")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if *dsn == "" {
		*dsn = os.Getenv(envImportDSN)
	}
	if *dsn == "" {
		return model.BadRequest("请用 --mysql 或环境变量 %s 提供源库连接串", envImportDSN)
	}
	a, err := openApp(ctx)
	if err != nil {
		return err
	}
	defer a.Close()
	if err := requireMigrated(ctx, a); err != nil {
		return err
	}
	// 导入通道时需要知道 GoePay 有哪些插件、各自需要哪些参数
	registerPlugins(a)
	return importer.Run(ctx, a, importer.Options{
		MySQLDSN: *dsn, TablePrefix: *prefix, CertDir: *certDir,
		DryRun: *dryRun, Truncate: *truncate, Yes: *yes, Only: splitList(*only), SkipSiteURL: *skipSiteURL,
		DisableChannels: *disableChannels, Out: std.out,
	})
}
