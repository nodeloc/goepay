package store_test

import (
	"context"
	"errors"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
)

// tableModels 是「表 → 结构体」对照表；新增表时在这里追加一行即可获得一致性校验。
var tableModels = map[string]any{
	"sys_config": model.SysConfig{}, "admin_users": model.AdminUser{}, "audit_logs": model.AuditLog{},
	"announcements": model.Announcement{}, "jobs": model.Job{}, "pay_types": model.PayType{},
	"wx_accounts": model.WxAccount{}, "channels": model.Channel{}, "channel_rolls": model.ChannelRoll{},
	"merchant_groups": model.MerchantGroup{}, "group_pay_rules": model.GroupPayRule{}, "merchants": model.Merchant{},
	"merchant_domains": model.MerchantDomain{}, "invite_codes": model.InviteCode{}, "orders": model.Order{},
	"refunds": model.Refund{}, "notify_tasks": model.NotifyTask{}, "balance_records": model.BalanceRecord{},
	"settle_batches": model.SettleBatch{}, "settlements": model.Settlement{}, "transfers": model.Transfer{},
	"blacklist": model.Blacklist{}, "risk_events": model.RiskEvent{}, "complaints": model.Complaint{},
	"complaint_replies": model.ComplaintReply{}, "stats_daily": model.StatsDaily{},
}

// 结构体字段必须与表的列一一对应，且每张业务表都要有对应结构体。
func TestModelsMatchSchema(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)

	rows, err := pool.Query(ctx, `
		SELECT table_name, column_name FROM information_schema.columns
		WHERE table_schema = current_schema() ORDER BY table_name, ordinal_position`)
	if err != nil {
		t.Fatal(err)
	}
	schema := map[string][]string{}
	for rows.Next() {
		var tbl, col string
		if err := rows.Scan(&tbl, &col); err != nil {
			t.Fatal(err)
		}
		schema[tbl] = append(schema[tbl], col)
	}
	rows.Close()

	for tbl, colsInDB := range schema {
		if tbl == "schema_migrations" {
			continue
		}
		m, ok := tableModels[tbl]
		if !ok {
			// 后续迁移新增的表由各自的测试负责；0001 的表必须全部覆盖
			t.Errorf("表 %s 没有登记对应的 model 结构体", tbl)
			continue
		}
		rt := reflect.TypeOf(m)
		var fields []string
		for i := 0; i < rt.NumField(); i++ {
			fields = append(fields, rt.Field(i).Tag.Get("db"))
		}
		a, b := append([]string(nil), colsInDB...), append([]string(nil), fields...)
		sort.Strings(a)
		sort.Strings(b)
		if strings.Join(a, ",") != strings.Join(b, ",") {
			t.Errorf("表 %s 与 %s 不一致\n  列：%v\n字段：%v", tbl, rt.Name(), a, b)
		}
	}
	for tbl := range tableModels {
		if _, ok := schema[tbl]; !ok {
			t.Errorf("对照表里的 %s 在数据库中不存在", tbl)
		}
	}
}

func TestPageNormalize(t *testing.T) {
	cases := []struct{ in, want store.Page }{
		{store.Page{}, store.Page{Page: 1, Size: 20}},
		{store.Page{Page: -3, Size: 0}, store.Page{Page: 1, Size: 20}},
		{store.Page{Page: 5, Size: 1000}, store.Page{Page: 5, Size: 100}},
		{store.Page{Page: 2, Size: 50}, store.Page{Page: 2, Size: 50}},
	}
	for _, c := range cases {
		if got := c.in.Normalize(); got != c.want {
			t.Errorf("%+v → %+v，期望 %+v", c.in, got, c.want)
		}
	}
}

func ptr[T any](v T) *T { return &v }

func TestMerchantCRUD(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)

	m := testutil.NewMerchant(t, pool, func(m *model.Merchant) {
		m.Email = ptr("Shop.A@Example.com")
		m.Phone = ptr("13800000001")
		m.PayMin = ptr(money.Amount(100))
		m.Remark = "老客户 100%"
	})
	if m.ID < 1000 {
		t.Fatalf("pid 应从 1000 起：%d", m.ID)
	}
	if m.CreatedAt.IsZero() || m.UpdatedAt.IsZero() || m.Balance != 0 || string(m.Settings) != "{}" {
		t.Fatalf("回填不完整：%+v", m)
	}

	got, err := store.MerchantGet(ctx, pool, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.APIKey != testutil.TestAPIKey || *got.Email != "Shop.A@Example.com" || *got.PayMin != 100 || got.PayMax != nil || got.TOTPSecret != nil {
		t.Fatalf("读取不符：%+v", got)
	}
	if _, err := store.MerchantGet(ctx, pool, 999999); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("不存在应返回 ErrNotFound：%v", err)
	}

	// 邮箱不区分大小写；手机号；账号自动识别
	if g, err := store.MerchantGetByEmail(ctx, pool, "shop.a@example.COM"); err != nil || g.ID != m.ID {
		t.Fatalf("按邮箱：%v", err)
	}
	if g, err := store.MerchantGetByAccount(ctx, pool, "13800000001"); err != nil || g.ID != m.ID {
		t.Fatalf("按手机：%v", err)
	}
	if g, err := store.MerchantGetByAccount(ctx, pool, "SHOP.A@example.com"); err != nil || g.ID != m.ID {
		t.Fatalf("按账号(邮箱)：%v", err)
	}
	if _, err := store.MerchantGetByEmail(ctx, pool, ""); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("空邮箱不应命中任何商户：%v", err)
	}

	// 邮箱唯一（大小写不敏感）
	dup := &model.Merchant{APIKey: "k", Email: ptr("shop.a@example.com"), Status: 1, SettleType: 1}
	if err := store.MerchantInsert(ctx, pool, dup); !db.IsUniqueViolation(err) {
		t.Fatalf("重复邮箱应唯一冲突：%v", err)
	}

	// 通用更新：白名单内
	hit, err := store.MerchantUpdate(ctx, pool, m.ID, store.Fields{"status": model.MerchantBanned, "remark": "违规", "pay_max": money.Amount(500000), "email": nil})
	if err != nil || !hit {
		t.Fatalf("更新：hit=%v err=%v", hit, err)
	}
	got, _ = store.MerchantGet(ctx, pool, m.ID)
	if got.Status != model.MerchantBanned || got.Remark != "违规" || *got.PayMax != 500000 || got.Email != nil {
		t.Fatalf("更新未生效：%+v", got)
	}
	if !got.UpdatedAt.After(m.UpdatedAt) && !got.UpdatedAt.Equal(m.UpdatedAt) {
		t.Fatal("updated_at 应刷新")
	}
	// 余额、主键不允许通用更新；未知列（含注入尝试）被拒绝
	for _, bad := range []store.Fields{{"balance": 1}, {"id": 1}, {"created_at": time.Now()}, {"status = 0, balance": 1}, {"no_such": 1}} {
		if _, err := store.MerchantUpdate(ctx, pool, m.ID, bad); err == nil {
			t.Errorf("%v 应被拒绝", bad)
		}
	}
	if hit, err := store.MerchantUpdate(ctx, pool, 999999, store.Fields{"remark": "x"}); err != nil || hit {
		t.Fatalf("不存在的商户：hit=%v err=%v", hit, err)
	}

	// 指定 pid 插入（导入器场景）+ 序列同步
	imp := &model.Merchant{ID: 5000, APIKey: "k", Status: 1, SettleType: 1, CreatedAt: time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)}
	if err := store.MerchantInsert(ctx, pool, imp); err != nil {
		t.Fatal(err)
	}
	if imp.ID != 5000 || !imp.CreatedAt.Equal(time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)) {
		t.Fatalf("应保留指定的 pid 与创建时间：%+v", imp)
	}
	if err := store.SyncIdentity(ctx, pool, "merchants"); err != nil {
		t.Fatal(err)
	}
	next := testutil.NewMerchant(t, pool)
	if next.ID != 5001 {
		t.Fatalf("序列同步后下一个 pid 应为 5001：%d", next.ID)
	}
	if err := store.SyncIdentity(ctx, pool, "orders; DROP TABLE merchants"); err == nil {
		t.Fatal("白名单外的表名应被拒绝")
	}

	if err := store.MerchantTouchLogin(ctx, pool, m.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	if g, _ := store.MerchantGet(ctx, pool, m.ID); g.LastLoginAt == nil {
		t.Fatal("last_login_at 未记录")
	}
}

func TestMerchantListAndLock(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)

	a := testutil.NewMerchant(t, pool, func(m *model.Merchant) { m.Remark = "alpha_shop"; m.QQ = "10001" })
	b := testutil.NewMerchant(t, pool, func(m *model.Merchant) { m.Status = model.MerchantPending; m.SiteURL = "https://b.example.com" })
	c := testutil.NewMerchant(t, pool, func(m *model.Merchant) { m.Remark = "alphaXshop" })

	items, total, err := store.MerchantList(ctx, pool, store.MerchantFilter{}, store.Page{})
	if err != nil || total != 3 || len(items) != 3 || items[0].ID != c.ID {
		t.Fatalf("默认按 id 倒序：total=%d err=%v", total, err)
	}
	items, total, _ = store.MerchantList(ctx, pool, store.MerchantFilter{Sort: "id"}, store.Page{Page: 2, Size: 2})
	if total != 3 || len(items) != 1 || items[0].ID != c.ID {
		t.Fatalf("分页：total=%d len=%d", total, len(items))
	}
	// 排序键不在白名单 → 回落默认排序，不会拼进 SQL
	if _, _, err := store.MerchantList(ctx, pool, store.MerchantFilter{Sort: "id; DROP TABLE merchants"}, store.Page{}); err != nil {
		t.Fatalf("非法排序键应被忽略：%v", err)
	}
	_, total, _ = store.MerchantList(ctx, pool, store.MerchantFilter{Status: ptr(int16(model.MerchantPending))}, store.Page{})
	if total != 1 {
		t.Fatalf("按状态：%d", total)
	}
	// 关键字：_ 与 % 是字面量而非通配符
	_, total, _ = store.MerchantList(ctx, pool, store.MerchantFilter{Keyword: "alpha_shop"}, store.Page{})
	if total != 1 {
		t.Fatalf("下划线应按字面量匹配：%d", total)
	}
	_, total, _ = store.MerchantList(ctx, pool, store.MerchantFilter{Keyword: "%"}, store.Page{})
	if total != 0 {
		t.Fatalf("%% 应按字面量匹配：%d", total)
	}
	_, total, _ = store.MerchantList(ctx, pool, store.MerchantFilter{Keyword: "' OR '1'='1"}, store.Page{})
	if total != 0 {
		t.Fatalf("注入字符串应只是普通关键字：%d", total)
	}
	items, total, _ = store.MerchantList(ctx, pool, store.MerchantFilter{Keyword: "B.EXAMPLE"}, store.Page{})
	if total != 1 || items[0].ID != b.ID {
		t.Fatalf("网址模糊匹配：%d", total)
	}
	items, _, _ = store.MerchantList(ctx, pool, store.MerchantFilter{Keyword: "  " + itoa(a.ID) + " "}, store.Page{})
	if len(items) != 1 || items[0].ID != a.ID {
		t.Fatalf("纯数字关键字应匹配 pid：%d", len(items))
	}
	_, total, _ = store.MerchantList(ctx, pool, store.MerchantFilter{Created: store.TimeRange{From: time.Now().Add(time.Hour)}}, store.Page{})
	if total != 0 {
		t.Fatalf("时间范围：%d", total)
	}
	sum, err := store.MerchantSummary(ctx, pool)
	if err != nil || sum.Count != 3 || sum.BalanceTotal != 0 {
		t.Fatalf("汇总：%+v %v", sum, err)
	}

	// FOR UPDATE：第二个事务在第一个提交前拿不到锁
	tx1, _ := pool.Begin(ctx)
	defer tx1.Rollback(ctx)
	if _, err := store.MerchantGetForUpdate(ctx, tx1, a.ID); err != nil {
		t.Fatal(err)
	}
	blocked := make(chan error, 1)
	go func() {
		blocked <- db.InTx(ctx, pool, func(tx pgx.Tx) error {
			_, err := store.MerchantGetForUpdate(ctx, tx, a.ID)
			return err
		})
	}()
	select {
	case err := <-blocked:
		t.Fatalf("行锁未生效，第二个事务直接返回了：%v", err)
	case <-time.After(200 * time.Millisecond):
	}
	// SetBalance 的防御性校验（before 不符时不命中）
	if hit, _ := store.MerchantSetBalance(ctx, tx1, a.ID, 999, 1000); hit {
		t.Fatal("before 不符不应命中")
	}
	if hit, err := store.MerchantSetBalance(ctx, tx1, a.ID, 0, 1000); err != nil || !hit {
		t.Fatalf("hit=%v err=%v", hit, err)
	}
	if err := tx1.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-blocked; err != nil {
		t.Fatalf("锁释放后第二个事务应成功：%v", err)
	}

	cands, err := store.MerchantSettleCandidates(ctx, pool, 500, 0, 10)
	if err != nil || len(cands) != 1 || cands[0].ID != a.ID {
		t.Fatalf("结算候选：%d %v", len(cands), err)
	}
	if cands, _ := store.MerchantSettleCandidates(ctx, pool, 500, a.ID, 10); len(cands) != 0 {
		t.Fatal("afterID 之后不应再有候选")
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func TestSysConfig(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)

	if all, err := store.SysConfigAll(ctx, pool); err != nil || len(all) != 0 {
		t.Fatalf("初始应为空：%v %v", all, err)
	}
	if err := store.SysConfigSet(ctx, pool, "site_name", "GoePay", false); err != nil {
		t.Fatal(err)
	}
	if err := store.SysConfigSet(ctx, pool, "site_name", "新名称", false); err != nil {
		t.Fatal(err)
	}
	_ = store.SysConfigSet(ctx, pool, "smtp_pass", "enc:v1:xxx", true)
	c, err := store.SysConfigGet(ctx, pool, "site_name")
	if err != nil || c.V != "新名称" || c.IsSecret {
		t.Fatalf("%+v %v", c, err)
	}
	if ok, _ := store.SysConfigSetIfAbsent(ctx, pool, "site_name", "x", false); ok {
		t.Fatal("已存在时不应写入")
	}
	if ok, _ := store.SysConfigSetIfAbsent(ctx, pool, "fresh", "1", false); !ok {
		t.Fatal("不存在时应写入")
	}
	all, _ := store.SysConfigAll(ctx, pool)
	if len(all) != 3 || all[0].K != "fresh" || !all[2].IsSecret {
		t.Fatalf("%+v", all)
	}
	_ = store.SysConfigDelete(ctx, pool, "fresh")
	if _, err := store.SysConfigGet(ctx, pool, "fresh"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("删除后：%v", err)
	}
}

func TestAdminUsers(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)

	root := testutil.NewAdmin(t, pool, func(a *model.AdminUser) { a.Username = "root" })
	op := testutil.NewAdmin(t, pool, func(a *model.AdminUser) {
		a.Username = "operator"
		a.IsSuper = false
		a.Permissions = []string{model.PermOrderView, model.PermOrderRefund}
	})
	if root.ID == 0 || root.Permissions == nil || len(root.Permissions) != 0 {
		t.Fatalf("permissions 应为非 nil 空切片：%+v", root)
	}
	got, err := store.AdminGetByUsername(ctx, pool, "operator")
	if err != nil || got.ID != op.ID || len(got.Permissions) != 2 || got.IsSuper {
		t.Fatalf("%+v %v", got, err)
	}
	if err := store.AdminInsert(ctx, pool, &model.AdminUser{Username: "root", PasswordHash: "x", Status: 1}); !db.IsUniqueViolation(err) {
		t.Fatalf("用户名重复：%v", err)
	}
	secretVal := "enc:v1:abc"
	if hit, err := store.AdminUpdate(ctx, pool, op.ID, store.Fields{"permissions": []string{model.PermOrderView}, "totp_secret": secretVal, "totp_enabled": true}); err != nil || !hit {
		t.Fatalf("hit=%v err=%v", hit, err)
	}
	got, _ = store.AdminGet(ctx, pool, op.ID)
	if len(got.Permissions) != 1 || got.TOTPSecret == nil || *got.TOTPSecret != secretVal || !got.TOTPEnabled {
		t.Fatalf("%+v", got)
	}
	if err := store.AdminTouchLogin(ctx, pool, op.ID, time.Now(), "203.0.113.9"); err != nil {
		t.Fatal(err)
	}
	got, _ = store.AdminGet(ctx, pool, op.ID)
	if got.LastLoginIP == nil || *got.LastLoginIP != "203.0.113.9" || got.LastLoginAt == nil {
		t.Fatalf("%+v", got)
	}
	if n, _ := store.AdminCount(ctx, pool, false); n != 2 {
		t.Fatalf("总数 %d", n)
	}
	if n, _ := store.AdminCount(ctx, pool, true); n != 1 {
		t.Fatalf("超管数 %d", n)
	}
	list, _ := store.AdminList(ctx, pool)
	if len(list) != 2 || list[0].Username != "root" {
		t.Fatalf("%+v", list)
	}
	if hit, _ := store.AdminDelete(ctx, pool, op.ID); !hit {
		t.Fatal("删除应命中")
	}
	if hit, _ := store.AdminDelete(ctx, pool, op.ID); hit {
		t.Fatal("重复删除不应命中")
	}
}

func TestBalanceRecords(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)
	m := testutil.NewMerchant(t, pool)
	other := testutil.NewMerchant(t, pool)

	recs := []model.BalanceRecord{
		{MerchantID: m.ID, Direction: model.DirIncome, Amount: 1000, BalanceBefore: 0, BalanceAfter: 1000, BizType: model.BalOrderIncome, TradeNo: "T1"},
		{MerchantID: m.ID, Direction: model.DirExpense, Amount: 300, BalanceBefore: 1000, BalanceAfter: 700, BizType: model.BalRefund, TradeNo: "T1", Remark: "部分退款"},
		{MerchantID: m.ID, Direction: model.DirIncome, Amount: 50, BalanceBefore: 700, BalanceAfter: 750, BizType: model.BalAdjust},
		{MerchantID: other.ID, Direction: model.DirIncome, Amount: 9, BalanceBefore: 0, BalanceAfter: 9, BizType: model.BalRecharge, TradeNo: "T9"},
	}
	for i := range recs {
		if err := store.BalanceRecordInsert(ctx, pool, &recs[i]); err != nil {
			t.Fatal(err)
		}
		if recs[i].ID == 0 || recs[i].CreatedAt.IsZero() {
			t.Fatal("应回填 ID 与时间")
		}
	}
	items, total, err := store.BalanceRecordList(ctx, pool, store.BalanceRecordFilter{MerchantID: m.ID}, store.Page{})
	if err != nil || total != 3 || items[0].ID != recs[2].ID {
		t.Fatalf("按商户、id 倒序：total=%d err=%v", total, err)
	}
	_, total, _ = store.BalanceRecordList(ctx, pool, store.BalanceRecordFilter{MerchantID: m.ID, Direction: model.DirExpense}, store.Page{})
	if total != 1 {
		t.Fatalf("按方向：%d", total)
	}
	_, total, _ = store.BalanceRecordList(ctx, pool, store.BalanceRecordFilter{BizType: model.BalRecharge, Created: store.TimeRange{From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour)}}, store.Page{})
	if total != 1 {
		t.Fatalf("按类型+时间：%d", total)
	}
	byTrade, _ := store.BalanceRecordsByTradeNo(ctx, pool, "T1")
	if len(byTrade) != 2 || byTrade[0].ID > byTrade[1].ID {
		t.Fatalf("按单号：%d", len(byTrade))
	}
	if none, _ := store.BalanceRecordsByTradeNo(ctx, pool, ""); len(none) != 0 {
		t.Fatal("空单号不应返回无关联的流水")
	}
	all, _ := store.BalanceRecordsOfMerchant(ctx, pool, m.ID)
	if len(all) != 3 || all[2].BalanceAfter != 750 {
		t.Fatalf("%+v", all)
	}
	sum, err := store.BalanceRecordSum(ctx, pool, m.ID, store.TimeRange{})
	if err != nil || sum.Income != 1050 || sum.Expense != 300 {
		t.Fatalf("%+v %v", sum, err)
	}
	if sum, _ := store.BalanceRecordSum(ctx, pool, 424242, store.TimeRange{}); sum.Income != 0 || sum.Expense != 0 {
		t.Fatalf("无流水应为 0：%+v", sum)
	}
	// CHECK 约束：金额不能为负
	bad := model.BalanceRecord{MerchantID: m.ID, Direction: 1, Amount: -1, BizType: "x"}
	if err := store.BalanceRecordInsert(ctx, pool, &bad); !db.IsCheckViolation(err) {
		t.Fatalf("负金额应违反 CHECK：%v", err)
	}
}

func TestJobs(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)
	now := time.Now().Truncate(time.Second)

	if err := store.JobEnsure(ctx, pool, "order_expire", "关闭超时订单", 60); err != nil {
		t.Fatal(err)
	}
	// 再次登记：只同步标题，不覆盖后台改过的间隔与开关
	_, _ = store.JobSetInterval(ctx, pool, "order_expire", 120)
	_ = store.JobEnsure(ctx, pool, "order_expire", "关闭超时未支付订单", 60)
	j, err := store.JobGet(ctx, pool, "order_expire")
	if err != nil || j.Title != "关闭超时未支付订单" || j.IntervalSeconds != 120 || !j.Enabled || j.NextRunAt != nil || j.LastStatus != model.JobNeverRun {
		t.Fatalf("%+v %v", j, err)
	}

	// 认领：首次（next_run_at 为空）命中，并按数据库时钟推进一个间隔
	var dbNow time.Time
	if err := pool.QueryRow(ctx, `SELECT now()`).Scan(&dbNow); err != nil {
		t.Fatal(err)
	}
	got, ok, err := store.JobClaim(ctx, pool, "order_expire")
	if err != nil || !ok || got.NextRunAt == nil || got.NextRunAt.Sub(dbNow) < 119*time.Second || got.NextRunAt.Sub(dbNow) > 125*time.Second {
		t.Fatalf("ok=%v job=%+v err=%v", ok, got, err)
	}
	// 未到期不命中（以数据库时钟为准）；到期后再次命中
	if _, ok, _ := store.JobClaim(ctx, pool, "order_expire"); ok {
		t.Fatal("未到期不应认领")
	}
	if _, err := pool.Exec(ctx, `UPDATE jobs SET next_run_at = now() - interval '1 second' WHERE name = 'order_expire'`); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := store.JobClaim(ctx, pool, "order_expire"); !ok {
		t.Fatal("到期应可认领")
	}
	// 并发认领只有一个成功
	_, _ = store.JobTrigger(ctx, pool, "order_expire")
	wins := make(chan bool, 8)
	for i := 0; i < 8; i++ {
		go func() {
			_, ok, _ := store.JobClaim(ctx, pool, "order_expire")
			wins <- ok
		}()
	}
	n := 0
	for i := 0; i < 8; i++ {
		if <-wins {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("并发认领应恰好一个成功，实际 %d", n)
	}
	// 禁用后不可认领
	_, _ = store.JobSetEnabled(ctx, pool, "order_expire", false)
	_, _ = store.JobTrigger(ctx, pool, "order_expire")
	if _, ok, _ := store.JobClaim(ctx, pool, "order_expire"); ok {
		t.Fatal("禁用的任务不应被认领")
	}
	if _, ok, _ := store.JobClaim(ctx, pool, "no_such_job"); ok {
		t.Fatal("不存在的任务")
	}

	if err := store.JobFinish(ctx, pool, "order_expire", now, 1500*time.Millisecond, model.JobFailed, strings.Repeat("e", 5000)); err != nil {
		t.Fatal(err)
	}
	j, _ = store.JobGet(ctx, pool, "order_expire")
	if j.LastStatus != model.JobFailed || j.LastDurationMs != 1500 || len(j.LastError) != 2000 || j.LastRunAt == nil {
		t.Fatalf("%+v", j)
	}
	_ = store.JobEnsure(ctx, pool, "cleanup", "清理", 3600)
	list, _ := store.JobList(ctx, pool)
	if len(list) != 2 || list[0].Name != "cleanup" {
		t.Fatalf("%+v", list)
	}
	if hit, _ := store.JobSetEnabled(ctx, pool, "nope", true); hit {
		t.Fatal("不存在的任务不应命中")
	}
}

func TestAuditLogs(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := context.Background()

	logs := []model.AuditLog{
		{ActorType: model.ActorAdmin, ActorID: 1, Action: "login", IP: "203.0.113.1"},
		{ActorType: model.ActorAdmin, ActorID: 1, Action: "merchant.update", Target: "1001", Detail: []byte(`{"status":0}`)},
		{ActorType: model.ActorAdmin, ActorID: 2, Action: "merchant.balance", Target: "1001"},
		{ActorType: model.ActorMerchant, ActorID: 1001, Action: "login_fail"},
	}
	for i := range logs {
		if err := store.AuditInsert(ctx, pool, &logs[i]); err != nil {
			t.Fatal(err)
		}
	}
	if logs[0].ID == 0 || string(logs[0].Detail) != "{}" {
		t.Fatalf("空 detail 应写入 {}：%s", logs[0].Detail)
	}
	_, total, err := store.AuditList(ctx, pool, store.AuditFilter{ActorType: ptr(int16(model.ActorAdmin)), ActorID: 1}, store.Page{})
	if err != nil || total != 2 {
		t.Fatalf("按操作者：%d %v", total, err)
	}
	items, total, _ := store.AuditList(ctx, pool, store.AuditFilter{Action: "merchant.%"}, store.Page{})
	if total != 2 || items[0].Action != "merchant.balance" {
		t.Fatalf("前缀匹配：%d", total)
	}
	_, total, _ = store.AuditList(ctx, pool, store.AuditFilter{Action: "login"}, store.Page{})
	if total != 1 {
		t.Fatalf("精确匹配不应带出 login_fail：%d", total)
	}
	_, total, _ = store.AuditList(ctx, pool, store.AuditFilter{Target: "1001", Created: store.TimeRange{From: time.Now().Add(-time.Minute)}}, store.Page{})
	if total != 2 {
		t.Fatalf("按目标：%d", total)
	}
	// 分批清理：每批最多 limit 条
	n, err := store.AuditDeleteBefore(ctx, pool, time.Now().Add(time.Minute), 3)
	if err != nil || n != 3 {
		t.Fatalf("清理第一批应删 3 条：%d %v", n, err)
	}
	n, err = store.AuditDeleteBefore(ctx, pool, time.Now().Add(time.Minute), 3)
	if err != nil || n != 1 {
		t.Fatalf("清理第二批应删剩下的 1 条：%d %v", n, err)
	}
}
