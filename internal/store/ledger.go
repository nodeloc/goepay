package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
)

// 复式账本（ledger_accounts / journal_entries / journal_lines / ledger_daily / ledger_rollups / ledger_checks）。
// 凭证与分录只能由 service/ledger 写入；表上有不可变触发器与提交时的借贷平衡校验（见 0007）。

func init() {
	RegisterIdentityTable("ledger_accounts", "id")
}

// LedgerAccountEnsure 返回科目 id，不存在时创建。committed 为 true 表示该科目行早于本事务就已存在（已提交），
// 调用方可以放心缓存 id；本事务刚创建的科目（created_at = 本事务开始时间）在事务回滚后会消失，不能缓存。
func LedgerAccountEnsure(ctx context.Context, q db.Querier, a *model.LedgerAccount) (id int64, committed bool, err error) {
	const sql = `
		WITH ins AS (
			INSERT INTO ledger_accounts (code, name, type, merchant_id, channel_id) VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (code) DO NOTHING RETURNING id, created_at
		)
		SELECT id, created_at < now() FROM ins
		UNION ALL
		SELECT id, created_at < now() FROM ledger_accounts WHERE code = $1
		LIMIT 1`
	for attempt := 0; attempt < 2; attempt++ {
		err = q.QueryRow(ctx, sql, a.Code, a.Name, a.Type, a.MerchantID, a.ChannelID).Scan(&id, &committed)
		if err == nil {
			return id, committed, nil
		}
		// 并发事务在本语句的快照之后才提交了同一科目：INSERT 冲突、SELECT 又看不到，换一个快照重试
		if !errors.Is(err, pgx.ErrNoRows) {
			return 0, false, err
		}
	}
	return 0, false, fmt.Errorf("store: 无法取得科目 %s", a.Code)
}

// LedgerAccountGet 按 id 查询科目。
func LedgerAccountGet(ctx context.Context, q db.Querier, id int64) (*model.LedgerAccount, error) {
	return getOne[model.LedgerAccount](ctx, q, `SELECT `+cols[model.LedgerAccount]()+` FROM ledger_accounts WHERE id = $1`, id)
}

// LedgerAccountByCode 按代码查询科目。
func LedgerAccountByCode(ctx context.Context, q db.Querier, code string) (*model.LedgerAccount, error) {
	return getOne[model.LedgerAccount](ctx, q, `SELECT `+cols[model.LedgerAccount]()+` FROM ledger_accounts WHERE code = $1`, code)
}

// MerchantAddBalance 给商户余额加上 delta（可为负）并返回变更前后的余额；UPDATE 持有该商户行锁直到事务结束。
// noNegative 为 true 时变更后余额不能小于 0。商户不存在或余额不足时 ok 为 false（余额与锁都不变）。
// 只供 service/ledger 调用（余额只能经账本变更）。
func MerchantAddBalance(ctx context.Context, q db.Querier, id int64, delta money.Amount, noNegative bool) (before, after money.Amount, ok bool, err error) {
	err = q.QueryRow(ctx, `
		UPDATE merchants SET balance = balance + $2, updated_at = now()
		WHERE id = $1 AND (NOT $3 OR balance + $2 >= 0)
		RETURNING balance - $2, balance`, id, delta, noNegative).Scan(&before, &after)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, 0, false, nil
	}
	return before, after, err == nil, err
}

// JournalPostInput 是一次记账要写入的全部数据：凭证、分录与随凭证生成的余额流水。
type JournalPostInput struct {
	Entry   *model.JournalEntry    // 回填 ID、EntryNo
	Prefix  string                 // 凭证号前缀（J + 业务日 YYYYMMDD）
	Lines   []model.JournalLine    // AccountID / Debit / Credit
	Records []*model.BalanceRecord // 回填 ID、EntryID、CreatedAt；可为空
}

// JournalPost 用一条语句写入凭证、分录与余额流水（流水的 entry_id 指向本凭证）。必须在事务内调用；
// 借贷平衡在提交时由延迟约束触发器再校验一次。
func JournalPost(ctx context.Context, q db.Querier, in JournalPostInput) error {
	e := in.Entry
	acct := make([]int64, len(in.Lines))
	dr := make([]int64, len(in.Lines))
	cr := make([]int64, len(in.Lines))
	for i, l := range in.Lines {
		acct[i], dr[i], cr[i] = l.AccountID, int64(l.Debit), int64(l.Credit)
	}
	n := len(in.Records)
	mid, amt, bb, ba := make([]int64, n), make([]int64, n), make([]int64, n), make([]int64, n)
	dir := make([]int16, n)
	bt, tn, rm := make([]string, n), make([]string, n), make([]string, n)
	for i, r := range in.Records {
		mid[i], dir[i], amt[i], bb[i], ba[i] = r.MerchantID, r.Direction, int64(r.Amount), int64(r.BalanceBefore), int64(r.BalanceAfter)
		bt[i], tn[i], rm[i] = r.BizType, r.TradeNo, r.Remark
	}
	var ids []int64
	err := q.QueryRow(ctx, `
		WITH s AS (SELECT nextval('journal_entries_id_seq') AS id),
		e AS (
			INSERT INTO journal_entries (id, entry_no, day, biz_type, biz_no, merchant_id, amount, memo, reversal_of, created_at)
			SELECT s.id, $1 || lpad(s.id::text, 12, '0'), $2, $3, $4, $5, $6, $7, $8, $9 FROM s
			RETURNING id, entry_no
		),
		l AS (
			INSERT INTO journal_lines (entry_id, account_id, debit, credit)
			SELECT e.id, x.a, x.d, x.c FROM e, unnest($10::bigint[], $11::bigint[], $12::bigint[]) AS x(a, d, c)
		),
		r AS (
			INSERT INTO balance_records (merchant_id, direction, amount, balance_before, balance_after, biz_type, trade_no, remark, created_at, entry_id)
			SELECT x.m, x.dir, x.amt, x.bb, x.ba, x.bt, x.tn, x.rm, $9, e.id
			FROM e, unnest($13::bigint[], $14::smallint[], $15::bigint[], $16::bigint[], $17::bigint[], $18::text[], $19::text[], $20::text[])
				WITH ORDINALITY AS x(m, dir, amt, bb, ba, bt, tn, rm, ord)
			ORDER BY x.ord
			RETURNING id
		)
		SELECT e.id, e.entry_no, COALESCE((SELECT array_agg(id ORDER BY id) FROM r), '{}') FROM e`,
		in.Prefix, e.Day, e.BizType, e.BizNo, e.MerchantID, int64(e.Amount), e.Memo, e.ReversalOf, e.CreatedAt,
		acct, dr, cr, mid, dir, amt, bb, ba, bt, tn, rm,
	).Scan(&e.ID, &e.EntryNo, &ids)
	if err != nil {
		return err
	}
	if len(ids) != n {
		return fmt.Errorf("store: 写入余额流水 %d 条，返回 %d 条", n, len(ids))
	}
	for i, r := range in.Records {
		id := e.ID
		r.ID, r.EntryID, r.CreatedAt = ids[i], &id, e.CreatedAt
	}
	return nil
}

// JournalEntryGet 按 id 查询凭证。
func JournalEntryGet(ctx context.Context, q db.Querier, id int64) (*model.JournalEntry, error) {
	return getOne[model.JournalEntry](ctx, q, `SELECT `+cols[model.JournalEntry]()+` FROM journal_entries WHERE id = $1`, id)
}

// JournalEntryByNo 按凭证号查询凭证。
func JournalEntryByNo(ctx context.Context, q db.Querier, no string) (*model.JournalEntry, error) {
	return getOne[model.JournalEntry](ctx, q, `SELECT `+cols[model.JournalEntry]()+` FROM journal_entries WHERE entry_no = $1`, no)
}

// JournalEntryFirstByBiz 返回某业务类型 + 业务单号的第一张凭证（找冲销对象用）；没有返回 ErrNotFound。
func JournalEntryFirstByBiz(ctx context.Context, q db.Querier, bizType, bizNo string) (*model.JournalEntry, error) {
	return getOne[model.JournalEntry](ctx, q, `
		SELECT `+cols[model.JournalEntry]()+` FROM journal_entries
		WHERE biz_no = $2 AND biz_no <> '' AND biz_type = $1 ORDER BY id LIMIT 1`, bizType, bizNo)
}

// JournalLineView 是带科目信息的分录（凭证详情、导出用）。
type JournalLineView struct {
	ID          int64        `db:"id" json:"id"`
	EntryID     int64        `db:"entry_id" json:"entry_id"`
	AccountID   int64        `db:"account_id" json:"account_id"`
	AccountCode string       `db:"account_code" json:"account_code"`
	AccountName string       `db:"account_name" json:"account_name"`
	AccountType int16        `db:"account_type" json:"account_type"`
	Debit       money.Amount `db:"debit" json:"debit"`
	Credit      money.Amount `db:"credit" json:"credit"`
}

const journalLineViewSQL = `
	SELECT l.id, l.entry_id, l.account_id, COALESCE(a.code, '?') AS account_code, COALESCE(a.name, '') AS account_name,
	       COALESCE(a.type, 0)::smallint AS account_type, l.debit, l.credit
	FROM journal_lines l LEFT JOIN ledger_accounts a ON a.id = l.account_id`

// JournalLinesOf 返回若干凭证的分录（按凭证、行 id 升序）。
func JournalLinesOf(ctx context.Context, q db.Querier, entryIDs []int64) ([]JournalLineView, error) {
	if len(entryIDs) == 0 {
		return []JournalLineView{}, nil
	}
	return getAll[JournalLineView](ctx, q, journalLineViewSQL+` WHERE l.entry_id = ANY($1) ORDER BY l.entry_id, l.id`, entryIDs)
}

// JournalFilter 是凭证列表的过滤条件。不带业务单号时请带日期范围（命中 journal_entries_day_idx）。
type JournalFilter struct {
	From, To   model.Date // 业务日闭区间，零值不限
	BizType    string
	BizNo      string // 命中 journal_entries_biz_idx
	MerchantID int64
	AccountID  int64 // 只看涉及该科目的凭证（命中 journal_lines_account_idx）
}

func (f JournalFilter) where() *where {
	var w where
	if !f.From.IsZero() {
		w.add("e.day >= ?", f.From)
	}
	if !f.To.IsZero() {
		w.add("e.day <= ?", f.To)
	}
	if f.BizType != "" {
		w.add("e.biz_type = ?", f.BizType)
	}
	if f.BizNo != "" {
		w.add("e.biz_no = ?", f.BizNo)
	}
	if f.MerchantID != 0 {
		w.add("e.merchant_id = ?", f.MerchantID)
	}
	if f.AccountID != 0 {
		w.add("e.id IN (SELECT entry_id FROM journal_lines WHERE account_id = ?)", f.AccountID)
	}
	return &w
}

// JournalEntryList 分页查询凭证，按 id 倒序。
func JournalEntryList(ctx context.Context, q db.Querier, f JournalFilter, p Page) ([]model.JournalEntry, int64, error) {
	return listPage[model.JournalEntry](ctx, q, colsAs[model.JournalEntry]("e"), "journal_entries e", f.where(), " ORDER BY e.id DESC", p)
}

// JournalEntryEach 按 id 倒序遍历凭证（导出用），最多 limit 张。
func JournalEntryEach(ctx context.Context, q db.Querier, f JournalFilter, limit int, fn func(*model.JournalEntry) error) error {
	w := f.where()
	rows, err := q.Query(ctx, `SELECT `+colsAs[model.JournalEntry]("e")+` FROM journal_entries e`+w.sql()+
		` ORDER BY e.id DESC LIMIT `+w.next(limit), w.args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		e, err := pgx.RowToAddrOfStructByName[model.JournalEntry](rows)
		if err != nil {
			return err
		}
		if err := fn(e); err != nil {
			return err
		}
	}
	return rows.Err()
}

// ---------------------------------------------------------------- 余额与日结

// LedgerRolledThrough 返回已日结到的业务日（没有日结过时为零值）。
func LedgerRolledThrough(ctx context.Context, q db.Querier) (model.Date, error) {
	var d model.Date
	err := q.QueryRow(ctx, `SELECT max(day) FROM ledger_rollups`).Scan(&d)
	return d, err
}

// LedgerFirstDay 返回最早一张凭证的业务日（没有凭证时为零值）。
func LedgerFirstDay(ctx context.Context, q db.Querier) (model.Date, error) {
	var d model.Date
	err := q.QueryRow(ctx, `SELECT min(day) FROM journal_entries`).Scan(&d)
	return d, err
}

// LedgerRollupDay 重算某个业务日的科目发生额（先删后插，可重复执行），并登记日结。返回该日的凭证数。应在事务内调用。
func LedgerRollupDay(ctx context.Context, q db.Querier, day model.Date) (int64, error) {
	if _, err := q.Exec(ctx, `DELETE FROM ledger_daily WHERE day = $1`, day); err != nil {
		return 0, err
	}
	if _, err := q.Exec(ctx, `
		INSERT INTO ledger_daily (account_id, day, debit, credit)
		SELECT l.account_id, $1, sum(l.debit), sum(l.credit)
		FROM journal_entries e JOIN journal_lines l ON l.entry_id = e.id
		WHERE e.day = $1 GROUP BY l.account_id`, day); err != nil {
		return 0, err
	}
	var n int64
	err := q.QueryRow(ctx, `
		INSERT INTO ledger_rollups (day, entries, debit, credit, rolled_at)
		SELECT $1, (SELECT count(*) FROM journal_entries WHERE day = $1),
		       COALESCE(sum(debit), 0), COALESCE(sum(credit), 0), now()
		FROM ledger_daily WHERE day = $1
		ON CONFLICT (day) DO UPDATE SET entries = EXCLUDED.entries, debit = EXCLUDED.debit,
			credit = EXCLUDED.credit, rolled_at = EXCLUDED.rolled_at
		RETURNING entries`, day).Scan(&n)
	return n, err
}

// LedgerRollupList 返回最近的日结记录（按日期倒序）。
func LedgerRollupList(ctx context.Context, q db.Querier, limit int) ([]model.LedgerRollup, error) {
	return getAll[model.LedgerRollup](ctx, q, `SELECT `+cols[model.LedgerRollup]()+` FROM ledger_rollups ORDER BY day DESC LIMIT $1`, limit)
}

// LedgerBalanceRow 是科目余额表的一行：期初（from 之前的累计）与本期（[from, to]）的借贷发生额。
type LedgerBalanceRow struct {
	AccountID    int64        `db:"account_id"`
	Code         string       `db:"code"`
	Name         string       `db:"name"`
	Type         int16        `db:"type"`
	MerchantID   *int64       `db:"merchant_id"`
	ChannelID    *int64       `db:"channel_id"`
	OpenDebit    money.Amount `db:"open_debit"`
	OpenCredit   money.Amount `db:"open_credit"`
	PeriodDebit  money.Amount `db:"period_debit"`
	PeriodCredit money.Amount `db:"period_credit"`
}

// movementsSQL 是「截至 $to 的全部发生额（account_id, day, debit, credit）」：已日结的日子取 ledger_daily，
// 之后的日子直接汇总分录。$w 为已日结到的业务日（NULL 表示没有日结过）。
func movementsSQL(to, w string) string {
	return `
		SELECT ld.account_id, ld.day, ld.debit, ld.credit FROM ledger_daily ld
		WHERE ld.day <= ` + to + ` AND ld.day <= COALESCE(` + w + `::date, '-infinity'::date)
		UNION ALL
		SELECT l.account_id, e.day, l.debit, l.credit
		FROM journal_entries e JOIN journal_lines l ON l.entry_id = e.id
		WHERE e.day <= ` + to + ` AND e.day > COALESCE(` + w + `::date, '-infinity'::date)`
}

// LedgerBalances 汇总每个科目的期初与本期发生额。merchantID 非 0 时只看该商户的明细科目。
// to 为零值表示截至今天以后的全部。
func LedgerBalances(ctx context.Context, q db.Querier, from, to model.Date, merchantID int64) ([]LedgerBalanceRow, error) {
	w, err := LedgerRolledThrough(ctx, q)
	if err != nil {
		return nil, err
	}
	var wArg, toArg any
	if !w.IsZero() {
		wArg = w
	}
	toArg = "infinity"
	if !to.IsZero() {
		toArg = to.String()
	}
	fromArg := "-infinity"
	if !from.IsZero() {
		fromArg = from.String()
	}
	cond := ""
	args := []any{toArg, wArg, fromArg}
	if merchantID != 0 {
		cond = " WHERE a.merchant_id = $4"
		args = append(args, merchantID)
	}
	return getAll[LedgerBalanceRow](ctx, q, `
		WITH mv AS (`+movementsSQL("$1::date", "$2")+`),
		agg AS (
			SELECT account_id,
				COALESCE(sum(debit) FILTER (WHERE day < $3::date), 0)::bigint AS open_debit,
				COALESCE(sum(credit) FILTER (WHERE day < $3::date), 0)::bigint AS open_credit,
				COALESCE(sum(debit) FILTER (WHERE day >= $3::date), 0)::bigint AS period_debit,
				COALESCE(sum(credit) FILTER (WHERE day >= $3::date), 0)::bigint AS period_credit
			FROM mv GROUP BY account_id
		)
		SELECT a.id AS account_id, a.code, a.name, a.type, a.merchant_id, a.channel_id,
			agg.open_debit, agg.open_credit, agg.period_debit, agg.period_credit
		FROM agg JOIN ledger_accounts a ON a.id = agg.account_id`+cond+`
		ORDER BY a.type, a.code`, args...)
}

// LedgerAccountBalance 返回某科目当前的借方、贷方累计。
func LedgerAccountBalance(ctx context.Context, q db.Querier, accountID int64) (debit, credit money.Amount, err error) {
	w, err := LedgerRolledThrough(ctx, q)
	if err != nil {
		return 0, 0, err
	}
	var wArg any
	if !w.IsZero() {
		wArg = w
	}
	err = q.QueryRow(ctx, `
		SELECT COALESCE(sum(debit), 0)::bigint, COALESCE(sum(credit), 0)::bigint FROM (
			SELECT debit, credit FROM ledger_daily WHERE account_id = $1 AND day <= COALESCE($2::date, '-infinity'::date)
			UNION ALL
			SELECT l.debit, l.credit FROM journal_lines l JOIN journal_entries e ON e.id = l.entry_id
			WHERE l.account_id = $1 AND e.day > COALESCE($2::date, '-infinity'::date)
		) x`, accountID, wArg).Scan(&debit, &credit)
	return debit, credit, err
}

// ---------------------------------------------------------------- 对账

// LedgerTotals 返回全部分录的借方、贷方合计。
func LedgerTotals(ctx context.Context, q db.Querier) (debit, credit money.Amount, err error) {
	w, err := LedgerRolledThrough(ctx, q)
	if err != nil {
		return 0, 0, err
	}
	var wArg any
	if !w.IsZero() {
		wArg = w
	}
	err = q.QueryRow(ctx, `SELECT COALESCE(sum(debit), 0)::bigint, COALESCE(sum(credit), 0)::bigint FROM (`+
		movementsSQL("'infinity'::date", "$1")+`) mv`, wArg).Scan(&debit, &credit)
	return debit, credit, err
}

// LedgerDiff 是「由业务表决定余额的科目」的一处不一致（见迁移里的 ledger_expected_diffs）。
type LedgerDiff struct {
	Code       string       `db:"acct_code"`
	Name       string       `db:"acct_name"`
	MerchantID int64        `db:"owner_id"`
	Expected   money.Amount `db:"expected"`
	Actual     money.Amount `db:"actual"`
}

// LedgerExpectedDiffs 列出账本余额与业务表不一致的科目（商户可用余额、保证金、冻结款、结算 / 代付在途、分账待付）。
func LedgerExpectedDiffs(ctx context.Context, q db.Querier, limit int) ([]LedgerDiff, error) {
	return getAll[LedgerDiff](ctx, q, `SELECT acct_code, acct_name, owner_id, expected, actual FROM ledger_expected_diffs()
		ORDER BY owner_id, acct_code LIMIT $1`, limit)
}

// LedgerSyncOpening 为账本与业务表的差额生成期初凭证（导入器用），返回生成的凭证数。
func LedgerSyncOpening(ctx context.Context, q db.Querier, bizType, memo string) (int, error) {
	return scalar[int](ctx, q, `SELECT ledger_sync_opening($1, $2)`, bizType, memo)
}

// LedgerBadEntries 返回 after < id <= upto 的凭证中借贷不平衡、分录不足两行或金额与分录不符的凭证 id（最多 limit 个）。
// upto <= 0 表示不设上限。
func LedgerBadEntries(ctx context.Context, q db.Querier, after, upto int64, limit int) ([]int64, error) {
	rows, err := q.Query(ctx, `
		SELECT e.id FROM journal_entries e
		LEFT JOIN LATERAL (
			SELECT count(*) AS n, COALESCE(sum(debit), 0) AS d, COALESCE(sum(credit), 0) AS c
			FROM journal_lines WHERE entry_id = e.id
		) x ON true
		WHERE e.id > $1 AND ($3 <= 0 OR e.id <= $3) AND (x.n < 2 OR x.d <> x.c OR x.d <> e.amount)
		ORDER BY e.id LIMIT $2`, after, limit, upto)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

// LedgerSafeMark 返回增量对账可以安全推进到的水位：created_at 早于 before 的行里最大的 id（table 为
// journal_entries 或 balance_records），不小于 after。只按自增 id 推进会漏掉「先取号、后提交」的行——
// 对账快照里看到了 id 更大的行，id 更小的那行所在事务还没提交，下次又只从更大的 id 往后看。
// 调用方保证 before 足够早，使所有 id 不超过返回值的行都已提交（见 ledger.Reconcile）。走主键倒序扫描。
func LedgerSafeMark(ctx context.Context, q db.Querier, table string, before time.Time, after int64) (int64, error) {
	if table != "journal_entries" && table != "balance_records" {
		return 0, fmt.Errorf("store: LedgerSafeMark 不支持的表 %s", table)
	}
	var id int64
	err := q.QueryRow(ctx, `SELECT COALESCE((SELECT id FROM `+table+` WHERE created_at < $1 ORDER BY id DESC LIMIT 1), 0)`, before).Scan(&id)
	return max(id, after), err
}

// LedgerEntryRange 返回 after < id <= upto 的凭证数。
func LedgerEntryRange(ctx context.Context, q db.Querier, after, upto int64) (n int64, err error) {
	err = q.QueryRow(ctx, `SELECT count(*) FROM journal_entries WHERE id > $1 AND id <= $2`, after, upto).Scan(&n)
	return n, err
}

// LedgerOrphanLines 返回 after < entry_id <= upto 的分录中引用了不存在科目的分录 id（最多 limit 个）。
func LedgerOrphanLines(ctx context.Context, q db.Querier, after, upto int64, limit int) ([]int64, error) {
	rows, err := q.Query(ctx, `
		SELECT l.id FROM journal_lines l LEFT JOIN ledger_accounts a ON a.id = l.account_id
		WHERE l.entry_id > $1 AND l.entry_id <= $3 AND a.id IS NULL ORDER BY l.id LIMIT $2`, after, limit, upto)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

// LedgerRollupMismatch 返回 [from, to] 内日结发生额与分录重算不一致的「科目 id, 业务日」（最多 limit 个）。
func LedgerRollupMismatch(ctx context.Context, q db.Querier, from, to model.Date, limit int) ([]model.LedgerDaily, error) {
	return getAll[model.LedgerDaily](ctx, q, `
		WITH live AS (
			SELECT l.account_id, e.day, sum(l.debit)::bigint AS debit, sum(l.credit)::bigint AS credit
			FROM journal_entries e JOIN journal_lines l ON l.entry_id = e.id
			WHERE e.day BETWEEN $1 AND $2 GROUP BY l.account_id, e.day
		), rolled AS (
			SELECT account_id, day, debit, credit FROM ledger_daily WHERE day BETWEEN $1 AND $2
		)
		SELECT COALESCE(a.account_id, b.account_id) AS account_id, COALESCE(a.day, b.day) AS day,
		       COALESCE(a.debit, 0) AS debit, COALESCE(a.credit, 0) AS credit
		FROM rolled a FULL JOIN live b ON a.account_id = b.account_id AND a.day = b.day
		WHERE COALESCE(a.debit, -1) <> COALESCE(b.debit, -1) OR COALESCE(a.credit, -1) <> COALESCE(b.credit, -1)
		LIMIT $3`, from, to, limit)
}

// RecordGap 是余额流水不衔接的一处。
type RecordGap struct {
	MerchantID int64  `db:"merchant_id"`
	RecordID   int64  `db:"id"`
	Msg        string `db:"msg"`
}

// BalanceRecordGaps 核对 after < id <= upto 的余额流水：每条的变更前余额 = 同商户上一条的变更后余额，变更后余额 = 前 ± 金额；
// 有新流水的商户，其最后一条的变更后余额 = merchants.balance。返回问题（最多 limit 个）。
func BalanceRecordGaps(ctx context.Context, q db.Querier, after, upto int64, limit int) ([]RecordGap, error) {
	maxID := upto
	if maxID <= after {
		return nil, nil
	}
	gaps, err := getAll[RecordGap](ctx, q, `
		WITH r AS (
			SELECT b.id, b.merchant_id, b.direction, b.amount, b.balance_before, b.balance_after,
			       lag(b.balance_after) OVER w AS prev, row_number() OVER w AS rn,
			       row_number() OVER (PARTITION BY b.merchant_id ORDER BY b.id DESC) AS rn_desc
			FROM balance_records b WHERE b.id > $1 AND b.id <= $2
			WINDOW w AS (PARTITION BY b.merchant_id ORDER BY b.id)
		)
		SELECT r.merchant_id, r.id, CASE
			WHEN r.balance_after <> r.balance_before + CASE WHEN r.direction = 1 THEN r.amount ELSE -r.amount END
				THEN '变更前后余额与金额不符'
			WHEN r.balance_before <> CASE WHEN r.rn = 1 THEN COALESCE(a.balance_after, 0) ELSE r.prev END
				THEN '变更前余额与上一条流水的变更后余额不衔接'
			ELSE '最后一条流水的变更后余额与商户当前余额不一致' END AS msg
		FROM r
		LEFT JOIN LATERAL (
			SELECT p.balance_after FROM balance_records p
			WHERE p.merchant_id = r.merchant_id AND p.id <= $1 ORDER BY p.id DESC LIMIT 1
		) a ON r.rn = 1
		LEFT JOIN merchants m ON m.id = r.merchant_id AND r.rn_desc = 1
		WHERE r.balance_after <> r.balance_before + CASE WHEN r.direction = 1 THEN r.amount ELSE -r.amount END
		   OR r.balance_before <> CASE WHEN r.rn = 1 THEN COALESCE(a.balance_after, 0) ELSE r.prev END
		   OR (r.rn_desc = 1 AND m.id IS NOT NULL AND m.balance <> r.balance_after
		       AND NOT EXISTS (SELECT 1 FROM balance_records x WHERE x.merchant_id = r.merchant_id AND x.id > $2))
		ORDER BY r.id LIMIT $3`, after, maxID, limit)
	return gaps, err
}

// LedgerCheckInsert 写入一次对账结果并回填 c。
func LedgerCheckInsert(ctx context.Context, q db.Querier, c *model.LedgerCheck) error {
	row, err := getOne[model.LedgerCheck](ctx, q, `
		INSERT INTO ledger_checks (trigger, operator, ok, total_debit, total_credit, entries, merchants,
			last_entry_id, last_record_id, problems, duration_ms, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10::jsonb, $11, COALESCE($12, now()))
		RETURNING `+cols[model.LedgerCheck](),
		c.Trigger, c.Operator, c.OK, c.TotalDebit, c.TotalCredit, c.Entries, c.Merchants,
		c.LastEntryID, c.LastRecordID, jsonOr(c.Problems, "[]"), c.DurationMS, nullTime(c.CreatedAt))
	if err != nil {
		return err
	}
	*c = *row
	return nil
}

// LedgerCheckLatest 返回最近一次对账结果；没有时返回 (nil, nil)。
func LedgerCheckLatest(ctx context.Context, q db.Querier) (*model.LedgerCheck, error) {
	return optional(getOne[model.LedgerCheck](ctx, q, `SELECT `+cols[model.LedgerCheck]()+` FROM ledger_checks ORDER BY id DESC LIMIT 1`))
}

// LedgerCheckList 分页查询对账结果（按 id 倒序）。
func LedgerCheckList(ctx context.Context, q db.Querier, p Page) ([]model.LedgerCheck, int64, error) {
	var w where
	return listPage[model.LedgerCheck](ctx, q, cols[model.LedgerCheck](), "ledger_checks", &w, " ORDER BY id DESC", p)
}

// MerchantCount 返回商户总数。
func MerchantCount(ctx context.Context, q db.Querier) (int64, error) {
	return scalar[int64](ctx, q, `SELECT count(*) FROM merchants`)
}
