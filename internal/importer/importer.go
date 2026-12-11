// Package importer 把易支付（epay，MySQL / MariaDB）的数据迁移到 GoePay。
//
// 设计要点：
//
//   - 「读取源数据」抽象为 Source 接口：线上用 MySQLSource，测试用 MemSource；映射逻辑只按列名取值，
//     源库缺少的列按 NULL 处理，因此能兼容不同版本的表结构；
//   - 整个导入在目标库的单个事务内完成：任何一步失败、或导入后的校验（行数、金额合计、商户余额）对不上，
//     全部回滚；--dry-run 走完全相同的流程，最后主动回滚；
//   - 默认拒绝导入到已有业务数据的库；Truncate 只清空业务表，系统配置按 key 覆盖，管理员按用户名合并；
//   - 历史数据原样带入：订单 / 退款 / 流水 / 余额不经过交易核心重算，也不会重发历史回调；
//   - 报告只包含计数、金额合计、记录标识与参数名，不包含任何密钥、口令或配置值。
//
// 导入器直接向目标表批量写入（见 target.go）：历史记录需要保留原主键、原时间与原状态，
// 而 store 层的写入函数是为在线业务设计的（状态从初始值开始、时间取当前）。余额也因此不经 ledger.Change——
// 流水按源库原样导入，再用 ledger.Verify 校验每个商户的账本是否自洽，并把结果如实写进报告；
// 复式账本则在导入完成后按业务表补记期初凭证（store.LedgerSyncOpening）。
package importer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/nodeloc/goepay/internal/app"
	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/secret"
	"github.com/nodeloc/goepay/internal/service/ledger"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
)

// Options 是导入参数。
type Options struct {
	MySQLDSN    string   // 源库连接串，如 user:pass@tcp(127.0.0.1:3306)/epay
	TablePrefix string   // 源库表前缀，默认 pay_
	CertDir     string   // 易支付的证书目录：通道参数里保存的是该目录下的文件名，导入时读出文件内容
	DryRun      bool     // 演练：完整执行并校验，最后回滚，不写入任何数据
	Truncate    bool     // 导入前清空目标库的业务表（需要 Yes 确认；演练时不需要）
	Yes         bool     // 对 Truncate 的二次确认
	Only        []string // 只导入指定的数据（见 StepNames）；空表示全部
	SkipSiteURL bool     // 不带入源站的站点地址（并行验证阶段使用）
	// 所有通道导入为关闭状态（参数照常带入）。用于演练 / 并行验证环境：新系统在正式切换前不会向上游发起新的交易
	DisableChannels bool

	Out     io.Writer      // 报告输出，默认标准输出
	Plugins []channel.Info // GoePay 可用的通道插件；nil 时取已注册的全部插件
}

// Deps 是导入所需的依赖。
type Deps struct {
	Pool   *pgxpool.Pool
	Secret *secret.Box
	Ledger *ledger.Service
	Logger *slog.Logger
	Now    func() time.Time
}

// ErrVerifyFailed 表示导入后的校验没有通过，事务已回滚。
var ErrVerifyFailed = errors.New("导入校验未通过，已全部回滚")

// errDryRun 用于让演练的事务回滚。
var errDryRun = errors.New("dry run")

// Run 连接源库、执行导入并把校验报告写到 opts.Out。
func Run(ctx context.Context, a *app.App, opts Options) error {
	if opts.Out == nil {
		opts.Out = os.Stdout
	}
	if err := checkOptions(opts); err != nil {
		return err
	}
	src, err := OpenMySQL(ctx, opts.MySQLDSN, opts.TablePrefix)
	if err != nil {
		return err
	}
	defer src.Close()

	rep, err := Import(ctx, Deps{Pool: a.Pool, Secret: a.Secret, Ledger: a.Ledger, Logger: a.Logger, Now: a.Now}, src, opts)
	if rep != nil && len(rep.Tables) > 0 {
		// 还没开始读数据就被拒绝（如目标库非空）时没有可报告的内容，只返回错误
		rep.WriteText(opts.Out)
	}
	if err == nil && rep != nil && rep.Committed {
		// 系统配置已变更：让本进程与其它实例的配置缓存失效
		a.Conf.Invalidate(ctx)
	}
	return err
}

func checkOptions(opts Options) error {
	if opts.Truncate && !opts.Yes && !opts.DryRun {
		return model.BadRequest("--truncate 会清空目标库的业务数据（商户、订单、退款、流水、通道等），确认无误后请加上 --yes")
	}
	if opts.CertDir != "" {
		st, err := os.Stat(opts.CertDir)
		if err != nil || !st.IsDir() {
			return model.BadRequest("--cert-dir 指向的目录不存在或不可读")
		}
	}
	_, err := selectSteps(opts.Only)
	return err
}

// importer 持有一次导入的全部状态。
type importer struct {
	d    Deps
	src  Source
	opts Options
	tx   pgx.Tx
	w    *batcher
	rep  *Report
	now  time.Time

	plugins  map[string]channel.Info
	readCert certReader
	selected map[string]bool

	// 目标库中已存在（或本次导入写入）的被引用对象
	payTypes   map[int]bool
	wxAccounts map[int64]bool
	channels   map[int64]channelState
	rolls      map[int64]bool
	groups     map[int64]bool
	merchants  map[int64]bool
	adminIDs   map[int64]int64 // 源管理员 uid → 目标 admin_users.id

	srcBalances map[int64]money.Amount // 本次导入的商户 → 源余额
	created     map[int64]time.Time    // 本次导入的商户 → 创建时间
	sums        map[string]*MoneyCheck
	sumOrder    []string
}

// step 是导入的一个阶段。
type step struct {
	name    string
	aliases []string // --only 里可以使用的其它写法（源表名等）
	targets []targetTable
	run     func(im *importer, ctx context.Context) error
}

// targetTable 是一张目标业务表；where 非空时只统计 / 清空满足条件的行。
type targetTable struct {
	name  string
	where string
}

// steps 按依赖顺序排列；清空时按相反顺序进行。
var steps = []step{
	{name: "config", aliases: []string{"sys_config"}, run: (*importer).stepConfig},
	{name: "admins", aliases: []string{"adminuser", "admin_users", "admin"}, run: (*importer).stepAdmins},
	{name: "types", aliases: []string{"type", "pay_types"}, run: (*importer).stepPayTypes},
	{name: "weixin", aliases: []string{"wx_accounts"}, targets: []targetTable{{"wx_accounts", ""}}, run: (*importer).stepWeixin},
	{name: "channels", aliases: []string{"channel"}, targets: []targetTable{{"channels", ""}}, run: (*importer).stepChannels},
	{name: "rolls", aliases: []string{"roll", "channel_rolls"}, targets: []targetTable{{"channel_rolls", ""}}, run: (*importer).stepRolls},
	{name: "groups", aliases: []string{"group", "merchant_groups"},
		targets: []targetTable{{"merchant_groups", "id <> 0"}, {"group_pay_rules", ""}}, run: (*importer).stepGroups},
	{name: "merchants", aliases: []string{"user", "users", "merchant"}, targets: []targetTable{{"merchants", ""}}, run: (*importer).stepMerchants},
	{name: "domains", aliases: []string{"domain", "merchant_domains"}, targets: []targetTable{{"merchant_domains", ""}}, run: (*importer).stepDomains},
	{name: "invites", aliases: []string{"invitecode", "invite_codes"}, targets: []targetTable{{"invite_codes", ""}}, run: (*importer).stepInvites},
	{name: "orders", aliases: []string{"order"},
		targets: []targetTable{{"orders", ""}, {"notify_tasks", ""}, {"stats_daily", ""}, {"stats_region_daily", ""}}, run: (*importer).stepOrders},
	{name: "refunds", aliases: []string{"refundorder", "refund"}, targets: []targetTable{{"refunds", ""}}, run: (*importer).stepRefunds},
	{name: "records", aliases: []string{"record", "balance_records"}, targets: []targetTable{{"balance_records", ""}}, run: (*importer).stepRecords},
	{name: "settles", aliases: []string{"settle", "batch", "settlements"},
		targets: []targetTable{{"settle_batches", ""}, {"settlements", ""}}, run: (*importer).stepSettles},
	{name: "transfers", aliases: []string{"transfer"}, targets: []targetTable{{"transfers", ""}}, run: (*importer).stepTransfers},
	{name: "blacklist", targets: []targetTable{{"blacklist", ""}}, run: (*importer).stepBlacklist},
	{name: "risk", aliases: []string{"risk_events"}, targets: []targetTable{{"risk_events", ""}}, run: (*importer).stepRisk},
	{name: "announcements", aliases: []string{"anounce", "announce"}, targets: []targetTable{{"announcements", ""}}, run: (*importer).stepAnnouncements},
	{name: "logs", aliases: []string{"log", "audit_logs"},
		targets: []targetTable{{"audit_logs", "detail->>'source' = 'epay'"}}, run: (*importer).stepLogs},
	{name: "complaints", aliases: []string{"complain"},
		targets: []targetTable{{"complaints", ""}, {"complaint_replies", ""}}, run: (*importer).stepComplaints},
}

// StepNames 返回 --only 可用的名字（按导入顺序）。
func StepNames() []string {
	out := make([]string, len(steps))
	for i, s := range steps {
		out[i] = s.name
	}
	return out
}

// selectSteps 把 --only 的取值解析成要执行的阶段集合；空表示全部。
func selectSteps(only []string) (map[string]bool, error) {
	sel := map[string]bool{}
	if len(only) == 0 {
		for _, s := range steps {
			sel[s.name] = true
		}
		return sel, nil
	}
	alias := map[string]string{}
	for _, s := range steps {
		alias[s.name] = s.name
		for _, a := range s.aliases {
			alias[a] = s.name
		}
	}
	for _, o := range only {
		key := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(o)), "pay_")
		if key == "" {
			continue
		}
		name, ok := alias[key]
		if !ok {
			return nil, model.BadRequest("--only 不认识 %q；可用：%s", o, strings.Join(StepNames(), ", "))
		}
		sel[name] = true
	}
	if len(sel) == 0 {
		return nil, model.BadRequest("--only 没有指定任何数据；可用：%s", strings.Join(StepNames(), ", "))
	}
	return sel, nil
}

// importLockKey 是导入用的事务级咨询锁，防止两个导入同时进行。
const importLockKey = 0x676f65706179 // "goepay"

// Import 从 src 读取数据并导入目标库，返回校验报告。
//
// 返回的报告在出错时也尽量给出（便于看到进行到哪一步）；校验未通过返回 ErrVerifyFailed。
func Import(ctx context.Context, d Deps, src Source, opts Options) (*Report, error) {
	if d.Pool == nil || d.Secret == nil || d.Ledger == nil {
		return nil, errors.New("importer: 缺少依赖（Pool / Secret / Ledger）")
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	if err := checkOptions(opts); err != nil {
		return nil, err
	}
	selected, _ := selectSteps(opts.Only)

	infos := opts.Plugins
	if infos == nil {
		infos = channel.All()
	}
	im := &importer{
		d: d, src: src, opts: opts, now: d.Now(), selected: selected,
		rep:      newReport(d.Now(), opts.DryRun),
		plugins:  map[string]channel.Info{},
		readCert: dirCertReader(opts.CertDir),
		payTypes: map[int]bool{}, wxAccounts: map[int64]bool{}, channels: map[int64]channelState{},
		rolls: map[int64]bool{}, groups: map[int64]bool{}, merchants: map[int64]bool{}, adminIDs: map[int64]int64{},
		srcBalances: map[int64]money.Amount{}, created: map[int64]time.Time{}, sums: map[string]*MoneyCheck{},
	}
	for _, in := range infos {
		im.plugins[in.Name] = in
	}

	start := time.Now()
	verified := false
	err := db.InTx(ctx, d.Pool, func(tx pgx.Tx) error {
		im.tx = tx
		im.w = newBatcher(tx)
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(importLockKey)); err != nil {
			return fmt.Errorf("获取导入锁失败：%w", err)
		}
		if err := im.prepareTarget(ctx); err != nil {
			return err
		}
		for _, st := range steps {
			if !selected[st.name] {
				continue
			}
			if err := st.run(im, ctx); err != nil {
				return fmt.Errorf("导入 %s 失败：%w", st.name, err)
			}
			if err := im.w.flush(ctx); err != nil {
				return fmt.Errorf("导入 %s 失败：%w", st.name, err)
			}
		}
		if selected["orders"] || selected["refunds"] {
			if err := im.rebuildStats(ctx); err != nil {
				return fmt.Errorf("重建统计失败：%w", err)
			}
		}
		// 复式账本：为导入的余额、保证金、冻结订单、在途结算 / 代付生成期初凭证（对方科目「期初余额」），
		// 使账本与导入后的业务表一致（导入的历史流水不经账本，没有对应凭证）
		n, err := store.LedgerSyncOpening(ctx, tx, model.JournalOpening, "导入期初：易支付迁移")
		if err != nil {
			return fmt.Errorf("生成期初凭证失败：%w", err)
		}
		if n > 0 {
			im.rep.Counters["生成的期初凭证张数"] = int64(n)
		}
		if err := im.verify(ctx); err != nil {
			return fmt.Errorf("校验失败：%w", err)
		}
		verified = true
		if len(im.rep.Problems()) > 0 {
			return ErrVerifyFailed
		}
		if opts.DryRun {
			return errDryRun
		}
		// 按原主键写入的表：把自增序列推进到最大主键之后（setval 不随事务回滚，所以放在最后、且演练时不做）
		return im.syncIdentities(ctx)
	})
	im.rep.Duration = time.Since(start)
	if verified {
		// 中途失败时报告是不完整的，不去列「没有迁移的表」，以免误导
		im.notMigratedTables(ctx)
	}

	switch {
	case err == nil:
		im.rep.Committed = true
		return im.rep, nil
	case errors.Is(err, errDryRun):
		return im.rep, nil
	default:
		return im.rep, err
	}
}

// ---------------------------------------------------------------- 目标库准备

func (im *importer) selectedTargets() []targetTable {
	var out []targetTable
	for _, st := range steps {
		if im.selected[st.name] {
			out = append(out, st.targets...)
		}
	}
	return out
}

func countSQL(t targetTable) string {
	q := "SELECT count(*) FROM " + t.name
	if t.where != "" {
		q += " WHERE " + t.where
	}
	return q
}

// prepareTarget 清空（Truncate）或检查目标业务表为空，并载入已存在的被引用对象。
func (im *importer) prepareTarget(ctx context.Context) error {
	targets := im.selectedTargets()
	if im.opts.Truncate {
		// 按依赖的相反顺序删除。用 DELETE 而不是 TRUNCATE … CASCADE：
		// 如果后续迁移新增的表还引用着这些数据，这里会报外键错误并整体回滚，而不是悄悄把不认识的表也清掉。
		for i := len(targets) - 1; i >= 0; i-- {
			t := targets[i]
			q := "DELETE FROM " + t.name
			if t.where != "" {
				q += " WHERE " + t.where
			}
			if _, err := im.tx.Exec(ctx, q); err != nil {
				return fmt.Errorf("清空目标表 %s 失败（可能仍被其它表引用）：%w", t.name, err)
			}
		}
	} else {
		var busy []string
		for _, t := range targets {
			var n int64
			if err := im.tx.QueryRow(ctx, countSQL(t)).Scan(&n); err != nil {
				return fmt.Errorf("检查目标表 %s 失败（是否已执行 goepay migrate？）：%w", t.name, err)
			}
			if n > 0 {
				busy = append(busy, fmt.Sprintf("%s（%d 行）", t.name, n))
			}
		}
		if len(busy) > 0 {
			return model.Conflict("目标库已有业务数据：%s。导入只能在空库上进行；如确认要覆盖，请使用 --truncate --yes 先清空业务表", strings.Join(busy, "、"))
		}
	}
	return im.loadTargetState(ctx)
}

// loadTargetState 载入目标库里已存在的被引用对象（使用 --only 分批导入时，前面批次的数据已经在库里）。
func (im *importer) loadTargetState(ctx context.Context) error {
	loadIDs := func(sql string, fn func(id int64)) error {
		rows, err := im.tx.Query(ctx, sql)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				return err
			}
			fn(id)
		}
		return rows.Err()
	}
	if err := loadIDs(`SELECT id FROM pay_types`, func(id int64) { im.payTypes[int(id)] = true }); err != nil {
		return err
	}
	if err := loadIDs(`SELECT id FROM wx_accounts`, func(id int64) { im.wxAccounts[id] = true }); err != nil {
		return err
	}
	if err := loadIDs(`SELECT id FROM channel_rolls`, func(id int64) { im.rolls[id] = true }); err != nil {
		return err
	}
	if err := loadIDs(`SELECT id FROM merchant_groups`, func(id int64) { im.groups[id] = true }); err != nil {
		return err
	}
	if err := loadIDs(`SELECT id FROM merchants`, func(id int64) { im.merchants[id] = true }); err != nil {
		return err
	}
	rows, err := im.tx.Query(ctx, `SELECT id, rate_bp, mode FROM channels`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			id   int64
			rate int32
			mode int16
		)
		if err := rows.Scan(&id, &rate, &mode); err != nil {
			return err
		}
		im.channels[id] = channelState{RateBP: money.BP(rate), Mode: mode}
	}
	return rows.Err()
}

// ---------------------------------------------------------------- 小工具

// each 遍历一张源表并统计行数；源库没有这张表时返回 present=false，不算错误。
func (im *importer) each(ctx context.Context, table, orderBy string, st *TableStat, fn func(Row) error) (present bool, err error) {
	ok, err := im.src.HasTable(ctx, table)
	if err != nil {
		return false, err
	}
	if !ok {
		return false, nil
	}
	if st != nil {
		st.Present = true
	}
	err = im.src.Each(ctx, table, orderBy, func(r Row) error {
		if st != nil {
			st.Read++
		}
		return fn(r)
	})
	return true, err
}

// skipRow 记录一行被跳过。
func (im *importer) skipRow(st *TableStat, key, msg string) {
	st.Skipped++
	im.rep.skip(st.Source, key, msg)
}

// sum 取（或登记）一项金额合计。
func (im *importer) sum(name string) *MoneyCheck {
	if s, ok := im.sums[name]; ok {
		return s
	}
	s := &MoneyCheck{Name: name}
	im.sums[name] = s
	im.sumOrder = append(im.sumOrder, name)
	return s
}

func (im *importer) seal(plain string) (string, error) { return im.d.Secret.Seal(plain) }

// expireWindow 返回订单有效期（取目标库的系统设置，未设置时用注册表默认值）。
func (im *importer) expireWindow(ctx context.Context) time.Duration {
	return time.Duration(im.confInt(ctx, sysconf.KeyOrderExpireMinutes, 30)) * time.Minute
}

// confInt 读取目标库里一个整数型系统配置的当前值（未设置时取注册的默认值，再不行取 fallback）。
func (im *importer) confInt(ctx context.Context, key string, fallback int64) int64 {
	d, ok := sysconf.Lookup(key)
	if !ok {
		return fallback
	}
	var v string
	_ = im.tx.QueryRow(ctx, `SELECT v FROM sys_config WHERE k = $1`, key).Scan(&v)
	if v == "" {
		v = d.Default
	}
	var n int64
	if _, err := fmt.Sscan(v, &n); err == nil && n > 0 {
		return n
	}
	return fallback
}

// notMigratedTables 把源库里不迁移但有数据的表写进报告（失败时忽略，不影响导入结果）。
func (im *importer) notMigratedTables(ctx context.Context) {
	if len(im.opts.Only) > 0 {
		return
	}
	all, err := im.src.Tables(ctx)
	if err != nil {
		return
	}
	handled := map[string]bool{}
	for _, t := range im.rep.Tables {
		handled[t.Source] = true
	}
	names := make([]string, 0, len(all))
	for n := range all {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if !handled[n] && all[n] > 0 {
			im.rep.NotMigratedTable[n] = all[n]
		}
	}
}
