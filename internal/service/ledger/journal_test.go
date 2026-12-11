package ledger_test

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/ledger"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
)

// 每张凭证都由 Change / Post 生成：可用余额行自动生成，默认对方科目按业务类型映射，流水回填凭证 ID。
func TestJournalChangeAndPost(t *testing.T) {
	l, pool, ctx := setup(t)
	m := testutil.NewMerchant(t, pool)

	rec, err := l.ChangeAuto(ctx, ledger.ChangeInput{MerchantID: m.ID, Direction: model.DirIncome, Amount: 1000, BizType: model.BalAdjust, TradeNo: "A1"})
	if err != nil {
		t.Fatal(err)
	}
	if rec.EntryID == nil || *rec.EntryID == 0 {
		t.Fatalf("流水应回填凭证 ID：%+v", rec)
	}
	d, err := l.Entry(ctx, "")
	if err == nil {
		t.Fatal("空凭证号应报错")
	}
	d, err = l.Entry(ctx, itoa(*rec.EntryID))
	if err != nil {
		t.Fatal(err)
	}
	if d.BizType != model.BalAdjust || d.BizNo != "A1" || d.Amount != 1000 || d.MerchantID != m.ID || len(d.Lines) != 2 {
		t.Fatalf("凭证不符：%+v", d)
	}
	byCode := map[string]store.JournalLineView{}
	for _, ln := range d.Lines {
		byCode[ln.AccountCode] = ln
	}
	if byCode[ledger.Avail(m.ID)].Credit != 1000 || byCode[model.AcctExpAdjust].Debit != 1000 {
		t.Fatalf("分录不符：%+v", d.Lines)
	}
	if d2, err := l.Entry(ctx, d.EntryNo); err != nil || d2.ID != d.ID {
		t.Fatalf("按凭证号查询：%+v %v", d2, err)
	}

	post := func(e ledger.Entry) error {
		return db.InTx(ctx, pool, func(tx pgx.Tx) error {
			_, err := l.Post(ctx, tx, e)
			return err
		})
	}
	// 借贷不平
	err = post(ledger.Entry{BizType: "test", Lines: []ledger.Line{ledger.Dr(ledger.Clearing(1), 100), ledger.Cr(model.AcctIncOrderFee, 99)}})
	if !errors.Is(err, ledger.ErrUnbalanced) {
		t.Fatalf("借贷不平应拒绝：%v", err)
	}
	// 可用余额只能经 Change
	if err := post(ledger.Entry{BizType: "test", Lines: []ledger.Line{ledger.Dr(ledger.Avail(m.ID), 100), ledger.Cr(model.AcctIncOrderFee, 100)}}); err == nil {
		t.Fatal("Post 不能动可用余额")
	}
	// 全为 0：什么都不记
	if err := post(ledger.Entry{BizType: "test", Lines: []ledger.Line{ledger.Dr(ledger.Clearing(1), 0)}}); err != nil {
		t.Fatal(err)
	}
	// 平台凭证：自动建通道科目
	if err := post(ledger.Entry{BizType: model.JournalSettleDone, BizNo: "S1", Lines: []ledger.Line{ledger.Dr(ledger.Clearing(7), 300), ledger.Cr(model.AcctIncOrderFee, 300)}}); err != nil {
		t.Fatal(err)
	}
	if a, err := store.LedgerAccountByCode(ctx, pool, ledger.Clearing(7)); err != nil || a.Type != model.AcctAsset || a.ChannelID == nil || *a.ChannelID != 7 {
		t.Fatalf("通道科目：%+v %v", a, err)
	}
	// 余额变动必须配分录：Lines 给了空切片（非 nil）而有余额变动，借贷不平
	_, err = l.ChangeAuto(ctx, ledger.ChangeInput{MerchantID: m.ID, Direction: model.DirIncome, Amount: 5, BizType: model.BalAdjust, Lines: []ledger.Line{}})
	if !errors.Is(err, ledger.ErrUnbalanced) {
		t.Fatalf("缺对方科目应拒绝：%v", err)
	}
	if balance(t, pool, m.ID) != 1000 {
		t.Fatal("被拒绝的变更不能改余额")
	}
	testutil.AssertLedger(t, pool)
}

// 每个业务类型都有默认对方科目，或在调用点给出完整分录；不能落进待查明款项。
func TestJournalCounterMapping(t *testing.T) {
	explicit := map[string]bool{ // 调用点总是给出完整分录
		model.BalOrderIncome: true, model.BalRecharge: true, model.BalRefund: true,
		model.BalInnerTransferOut: true, model.BalInnerTransferIn: true,
	}
	all := []string{
		model.BalOrderIncome, model.BalOrderFee, model.BalRefund, model.BalRefundFeeReturn, model.BalSettle, model.BalSettleReturn,
		model.BalTransfer, model.BalTransferReturn, model.BalRecharge, model.BalAdjust, model.BalOrderFreeze, model.BalOrderUnfreeze,
		model.BalInnerTransferOut, model.BalInnerTransferFee, model.BalInnerTransferIn, model.BalGroupBuy, model.BalDepositIn,
		model.BalDepositOut, model.BalInviteRebate, model.BalInviteReverse, model.BalProfitShare, model.BalProfitShareReturn,
		model.BalApplyFee, model.BalApplyFeeReturn,
	}
	for _, b := range all {
		got := ledger.CounterAccount(b, 9)
		if explicit[b] != (got == model.AcctSuspense) {
			t.Errorf("%s 的默认对方科目为 %s", b, got)
		}
	}
	if ledger.CounterAccount(model.BalDepositIn, 9) != "M:9:DEPOSIT" || ledger.CounterAccount(model.BalOrderFreeze, 9) != "M:9:FROZEN" {
		t.Error("商户明细科目映射不正确")
	}
}

// 凭证与分录不可改、不可删；不平衡的凭证在提交时被延迟约束拒绝。
func TestJournalDatabaseGuards(t *testing.T) {
	l, pool, ctx := setup(t)
	m := testutil.NewMerchant(t, pool)
	if _, err := l.ChangeAuto(ctx, ledger.ChangeInput{MerchantID: m.ID, Direction: model.DirIncome, Amount: 100, BizType: model.BalAdjust}); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		`UPDATE journal_lines SET debit = debit + 1 WHERE debit > 0`,
		`DELETE FROM journal_lines`,
		`UPDATE journal_entries SET memo = 'x'`,
		`DELETE FROM journal_entries`,
		`TRUNCATE journal_lines CASCADE`,
		`DELETE FROM ledger_accounts`,
		`UPDATE ledger_accounts SET code = 'X' WHERE code = 'EXP:ADJUST'`,
	} {
		if _, err := pool.Exec(ctx, sql); err == nil {
			t.Errorf("应被拒绝：%s", sql)
		}
	}
	var acct int64
	if err := pool.QueryRow(ctx, `SELECT id FROM ledger_accounts WHERE code = 'EXP:ADJUST'`).Scan(&acct); err != nil {
		t.Fatal(err)
	}
	insert := func(lines ...[2]int64) error {
		return db.InTx(ctx, pool, func(tx pgx.Tx) error {
			var id int64
			if err := tx.QueryRow(ctx, `INSERT INTO journal_entries (entry_no, day, biz_type, amount)
				VALUES ('JTEST' || nextval(pg_get_serial_sequence('journal_entries','id')), CURRENT_DATE, 'test', 100) RETURNING id`).Scan(&id); err != nil {
				return err
			}
			if len(lines) == 0 {
				return nil
			}
			var dr, cr []int64
			for _, ln := range lines {
				dr, cr = append(dr, ln[0]), append(cr, ln[1])
			}
			_, err := tx.Exec(ctx, `INSERT INTO journal_lines (entry_id, account_id, debit, credit)
				SELECT $1, $2, d, c FROM unnest($3::bigint[], $4::bigint[]) AS x(d, c)`, id, acct, dr, cr)
			return err
		})
	}
	if err := insert(); err == nil {
		t.Error("没有分录的凭证应在提交时被拒绝")
	}
	if err := insert([2]int64{100, 0}, [2]int64{0, 99}); err == nil {
		t.Error("借贷不平的凭证应在提交时被拒绝")
	}
	if err := insert([2]int64{90, 0}, [2]int64{0, 90}); err == nil {
		t.Error("分录合计与凭证金额不符应被拒绝")
	}
	if err := insert([2]int64{100, 0}, [2]int64{0, 100}); err != nil {
		t.Errorf("平衡的凭证应能提交：%v", err)
	}
	// 分录必须与凭证一次写全：逐行写入、往已有凭证上追加（即使自身借贷相等）、指向不存在的凭证都被拒绝
	var last int64
	if err := pool.QueryRow(ctx, `SELECT max(id) FROM journal_entries`).Scan(&last); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		`INSERT INTO journal_lines (entry_id, account_id, debit, credit) VALUES ($1, $2, 5, 0), ($1, $2, 0, 5)`,
		`INSERT INTO journal_lines (entry_id, account_id, debit, credit) VALUES ($1 + 1000, $2, 5, 0), ($1 + 1000, $2, 0, 5)`,
	} {
		if _, err := pool.Exec(ctx, sql, last, acct); err == nil {
			t.Errorf("应被拒绝：%s", sql)
		}
	}
	err := db.InTx(ctx, pool, func(tx pgx.Tx) error {
		var id int64
		if err := tx.QueryRow(ctx, `INSERT INTO journal_entries (entry_no, day, biz_type, amount)
			VALUES ('JTEST' || nextval('journal_entries_id_seq'), CURRENT_DATE, 'test', 7) RETURNING id`).Scan(&id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO journal_lines (entry_id, account_id, debit, credit) VALUES ($1, $2, 7, 0)`, id, acct)
		return err
	})
	if err == nil {
		t.Error("逐行写入分录应被拒绝")
	}
	testutil.AssertLedger(t, pool)
}

// 刚启用账本（最早的凭证就在今天、从未日结）时，日结任务应当无事可做，而不是报错。
func TestJournalRollupFirstDayToday(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)
	l := ledger.New(ledger.Deps{Pool: pool, Now: func() time.Time { return model.DateOf(time.Now()).Time().Add(12 * time.Hour) }})
	m := testutil.NewMerchant(t, pool)
	if _, err := l.ChangeAuto(ctx, ledger.ChangeInput{MerchantID: m.ID, Direction: model.DirIncome, Amount: 100, BizType: model.BalAdjust}); err != nil {
		t.Fatal(err)
	}
	res, err := l.Rollup(ctx)
	if err != nil || res.Days != 0 {
		t.Fatalf("首日日结应为空操作：%+v %v", res, err)
	}
}

// 日结前后的科目余额表一致；日结只接受已经结束、且连续的业务日。
func TestJournalRollupAndTrial(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)
	var clock atomic.Int64
	now := func() time.Time { return time.Unix(0, clock.Load()) }
	l := ledger.New(ledger.Deps{Pool: pool, Now: now})
	m := testutil.NewMerchant(t, pool)

	today := model.DateOf(time.Now())
	at := func(d model.Date) { clock.Store(d.Time().Add(12 * time.Hour).UnixNano()) }
	change := func(dir int16, amt money.Amount) {
		t.Helper()
		if _, err := l.ChangeAuto(ctx, ledger.ChangeInput{MerchantID: m.ID, Direction: dir, Amount: amt, BizType: model.BalAdjust}); err != nil {
			t.Fatal(err)
		}
	}
	at(today.AddDays(-3))
	change(model.DirIncome, 1000)
	at(today.AddDays(-2))
	change(model.DirExpense, 300)
	at(today)
	change(model.DirIncome, 50)

	trial := func(from, to model.Date) map[string]ledger.TrialRow {
		t.Helper()
		tb, err := l.Trial(ctx, from, to, 0, nil)
		if err != nil {
			t.Fatal(err)
		}
		if !tb.Balanced {
			t.Fatalf("科目余额表不平衡：%+v", tb.Total)
		}
		out := map[string]ledger.TrialRow{}
		for _, r := range tb.Rows {
			out[r.Code] = r
		}
		return out
	}
	before := trial(today.AddDays(-2), today)
	av := before["M:*:AVAIL"]
	if av.OpenCredit != 1000 || av.PeriodDebit != 300 || av.PeriodCredit != 50 || av.CloseCredit != 750 || av.Accounts != 1 {
		t.Fatalf("可用余额行不符：%+v", av)
	}

	if _, err := l.RollupRange(ctx, today, today); err == nil {
		t.Fatal("不能日结今天")
	}
	if _, err := l.RollupRange(ctx, today.AddDays(-2), today.AddDays(-1)); err == nil {
		t.Fatal("首次日结不能跳过最早的业务日")
	}
	res, err := l.Rollup(ctx)
	if err != nil || res.Days != 3 || res.To != today.AddDays(-1) || res.Entries != 2 {
		t.Fatalf("日结：%+v %v", res, err)
	}
	after := trial(today.AddDays(-2), today)
	for k, v := range before {
		if after[k] != v {
			t.Fatalf("日结前后不一致：%s %+v → %+v", k, v, after[k])
		}
	}
	if len(after) != len(before) {
		t.Fatalf("日结前后科目数不同：%d → %d", len(before), len(after))
	}
	// 只看某个商户：不汇总
	tb, err := l.Trial(ctx, today.AddDays(-2), today, m.ID, nil)
	if err != nil || len(tb.Rows) != 1 || tb.Rows[0].Code != ledger.Avail(m.ID) || tb.Rows[0].CloseCredit != 750 {
		t.Fatalf("单商户余额表：%+v %v", tb, err)
	}
	// 再跑一次：已经日结到最新
	if res, err := l.Rollup(ctx); err != nil || res.Days != 0 {
		t.Fatalf("重复日结：%+v %v", res, err)
	}
	// 重新日结已日结过的日子可以；跳过空档不行
	if _, err := l.RollupRange(ctx, today.AddDays(-2), today.AddDays(-1)); err != nil {
		t.Fatal(err)
	}
	rs, err := l.Rollups(ctx, 10)
	if err != nil || len(rs) != 3 {
		t.Fatalf("日结记录：%+v %v", rs, err)
	}
}

// 对账：一致时通过；有人绕过账本改了余额时报出问题并告警。
func TestJournalReconcile(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)
	var clock atomic.Int64
	clock.Store(time.Now().UnixNano())
	l := ledger.New(ledger.Deps{Pool: pool, Now: func() time.Time { return time.Unix(0, clock.Load()) }})
	var alerts atomic.Int32
	l.SetAlert(func(context.Context, *model.LedgerCheck) { alerts.Add(1) })
	m := testutil.NewMerchant(t, pool)
	if _, err := l.ChangeAuto(ctx, ledger.ChangeInput{MerchantID: m.ID, Direction: model.DirIncome, Amount: 1000, BizType: model.BalAdjust}); err != nil {
		t.Fatal(err)
	}
	clock.Add(int64(ledger.ReconcileSettle + time.Minute)) // 过了稳定期才逐条核对、推进水位
	c, err := l.Reconcile(ctx, "job", "")
	if err != nil || !c.OK || c.TotalDebit != c.TotalCredit || c.TotalDebit < 1000 || c.LastEntryID == 0 || c.LastRecordID == 0 {
		t.Fatalf("对账应通过：%+v %v", c, err)
	}
	if alerts.Load() != 0 {
		t.Fatal("通过时不告警")
	}
	if _, err := pool.Exec(ctx, `UPDATE merchants SET balance = balance + 1 WHERE id = $1`, m.ID); err != nil {
		t.Fatal(err)
	}
	c, err = l.Reconcile(ctx, "admin", "root")
	if err != nil || c.OK {
		t.Fatalf("应发现不一致：%+v %v", c, err)
	}
	var ps []model.LedgerProblem
	if err := json.Unmarshal(c.Problems, &ps); err != nil {
		t.Fatal(err)
	}
	kinds := map[string]bool{}
	for _, p := range ps {
		kinds[p.Kind] = true
	}
	if !kinds[ledger.ProblemAccount] { // 流水衔接是增量检查，没有新流水的商户由科目余额核对兜住
		t.Fatalf("问题种类不符：%+v", ps)
	}
	if alerts.Load() != 1 {
		t.Fatalf("应告警一次：%d", alerts.Load())
	}
	if list, total, err := l.Checks(ctx, store.Page{Page: 1, Size: 10}); err != nil || total != 2 || len(list) != 2 || list[0].ID != c.ID {
		t.Fatalf("对账记录：%+v %v", list, err)
	}
}

// 增量对账水位：取号早、提交晚的凭证 / 流水（低 id 晚提交）不能被水位越过。
// 修复前水位推进到快照里的最大 id，晚提交的低 id 永远不会被逐条核对。
func TestJournalReconcileLateCommit(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)
	var clock atomic.Int64
	clock.Store(time.Now().UnixNano())
	l := ledger.New(ledger.Deps{Pool: pool, Now: func() time.Time { return time.Unix(0, clock.Load()) }})
	m1, m2 := testutil.NewMerchant(t, pool), testutil.NewMerchant(t, pool)

	// 先过一轮对账，让水位落在现有数据之后
	clock.Add(int64(ledger.ReconcileSettle + time.Minute))
	c0, err := l.Reconcile(ctx, "job", "")
	if err != nil || !c0.OK {
		t.Fatalf("初始对账：%+v %v", c0, err)
	}

	// 事务 1 先取号（低 id）但迟迟不提交；其间另一笔（高 id）先提交
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	low, err := l.Change(ctx, tx, ledger.ChangeInput{MerchantID: m1.ID, Direction: model.DirIncome, Amount: 100, BizType: model.BalAdjust})
	if err != nil {
		t.Fatal(err)
	}
	high, err := l.ChangeAuto(ctx, ledger.ChangeInput{MerchantID: m2.ID, Direction: model.DirIncome, Amount: 200, BizType: model.BalAdjust})
	if err != nil {
		t.Fatal(err)
	}
	if *low.EntryID >= *high.EntryID || low.ID >= high.ID {
		t.Fatalf("取号顺序不符：low=%+v high=%+v", low, high)
	}
	// 事务 1 未提交时对账：水位不能越过低 id
	clock.Add(int64(time.Minute))
	c1, err := l.Reconcile(ctx, "job", "")
	if err != nil {
		t.Fatal(err)
	}
	if c1.LastEntryID >= *low.EntryID || c1.LastRecordID >= low.ID {
		t.Fatalf("水位越过了未提交的低 id：entry %d/%d record %d/%d", c1.LastEntryID, *low.EntryID, c1.LastRecordID, low.ID)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	// 过了稳定期再对账：两张凭证都被逐条核对
	clock.Add(int64(ledger.ReconcileSettle + time.Minute))
	c2, err := l.Reconcile(ctx, "job", "")
	if err != nil || !c2.OK {
		t.Fatalf("对账：%+v %v", c2, err)
	}
	if c1.Entries+c2.Entries != 2 || c2.LastEntryID != *high.EntryID || c2.LastRecordID != high.ID {
		t.Fatalf("低 id 凭证应被核对：c1=%d c2=%d last=%d/%d", c1.Entries, c2.Entries, c2.LastEntryID, c2.LastRecordID)
	}
}

// 期初凭证（迁移与导入共用）：账本启用前已有的余额按商户各记一张，之后全局平衡、各科目与业务表一致；可重复执行。
func TestJournalOpening(t *testing.T) {
	pool := testutil.NewDB(t)
	ctx := testutil.Ctx(t)
	m1 := testutil.NewMerchant(t, pool)
	m2 := testutil.NewMerchant(t, pool)
	for _, sql := range []string{
		`UPDATE merchants SET balance = 12345 WHERE id = ` + itoa(m1.ID),
		`UPDATE merchants SET balance = -500 WHERE id = ` + itoa(m2.ID),
		`INSERT INTO merchant_deposits (merchant_id, balance) VALUES (` + itoa(m1.ID) + `, 1000)`,
	} {
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	diffs, err := store.LedgerExpectedDiffs(ctx, pool, 10)
	if err != nil || len(diffs) != 3 {
		t.Fatalf("期初前应有 3 处差异：%+v %v", diffs, err)
	}
	n, err := store.LedgerSyncOpening(ctx, pool, model.JournalOpening, "测试期初")
	if err != nil || n != 2 {
		t.Fatalf("期初凭证：%d %v", n, err)
	}
	testutil.AssertLedger(t, pool)
	if n, err := store.LedgerSyncOpening(ctx, pool, model.JournalOpening, "测试期初"); err != nil || n != 0 {
		t.Fatalf("没有差异时不应再记：%d %v", n, err)
	}
	var codes []string
	rows, err := pool.Query(ctx, `SELECT a.code FROM journal_lines l JOIN ledger_accounts a ON a.id = l.account_id
		JOIN journal_entries e ON e.id = l.entry_id WHERE e.biz_type = 'opening'`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var c string
		_ = rows.Scan(&c)
		codes = append(codes, c)
	}
	rows.Close()
	sort.Strings(codes)
	if len(codes) != 5 { // m1: AVAIL、DEPOSIT、EQ；m2: AVAIL、EQ
		t.Fatalf("期初分录：%v", codes)
	}
}

// 并发：多个商户之间互相转账（一张凭证两边），账本始终平衡、流水衔接。
func TestJournalConcurrentChangeMany(t *testing.T) {
	l, pool, ctx := setup(t)
	var ids []int64
	for range 4 {
		ids = append(ids, testutil.NewMerchant(t, pool).ID)
	}
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 25 {
				a, b := ids[(g+i)%4], ids[(g+i+1)%4]
				if a > b {
					a, b = b, a
				}
				err := db.InTx(ctx, pool, func(tx pgx.Tx) error {
					_, err := l.ChangeMany(ctx, tx, ledger.ChangeSet{
						BizType: model.BalInnerTransferOut, BizNo: "C" + itoa(int64(g*100+i)),
						Changes: []ledger.ChangeInput{
							{MerchantID: a, Direction: model.DirExpense, Amount: 7, BizType: model.BalInnerTransferOut, AllowNegative: true},
							{MerchantID: b, Direction: model.DirIncome, Amount: 5, BizType: model.BalInnerTransferIn},
						},
						Lines: []ledger.Line{ledger.Cr(model.AcctIncTransferFee, 2)},
					})
					return err
				})
				if err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	wg.Wait()
	var sum money.Amount
	for _, id := range ids {
		if err := l.Verify(ctx, pool, id); err != nil {
			t.Fatal(err)
		}
		sum += balance(t, pool, id)
	}
	if sum != -2*200 {
		t.Fatalf("商户余额合计应为 -手续费合计：%s", sum)
	}
	testutil.AssertLedger(t, pool)
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
