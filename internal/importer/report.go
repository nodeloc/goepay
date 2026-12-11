package importer

import (
	"fmt"
	"io"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/nodeloc/goepay/internal/money"
)

// TableStat 是一张源表的导入结果。
type TableStat struct {
	Source   string // 源表（不带前缀）
	Target   string // 目标表
	Present  bool   // 源库是否有这张表
	Read     int64  // 源行数
	Imported int64  // 写入目标的行数
	Skipped  int64  // 被跳过的行数
	InTarget int64  // 导入后目标表的实际行数（校验用）
	Mismatch bool   // 目标行数与预期不符

	extra     int64  // 导入器补记的行数（如期初流水），计入目标行数的预期值
	countSQL  string // 统计目标行数的 SQL；空表示不校验行数
	countArgs []any
}

// MoneyCheck 是一项金额合计的对比。Expect = 源合计 − 被跳过记录的金额，应当等于 Target。
type MoneyCheck struct {
	Name    string
	Source  money.Amount
	Skipped money.Amount
	Target  money.Amount
}

// OK 判断该项是否一致。
func (m MoneyCheck) OK() bool { return m.Source-m.Skipped == m.Target }

// MerchantCheck 是单个商户的余额与账本校验结果。
type MerchantCheck struct {
	ID            int64
	SourceBalance money.Amount
	TargetBalance money.Amount
	Records       int64  // 导入的流水条数（含补记的期初流水）
	Opening       bool   // 是否补记了期初流水
	LedgerErr     string // 账本自洽性校验的错误；空 = 通过
}

// Note 是报告里的一条说明。Key 是记录标识（订单号、商户 ID、配置 key 名等），不含任何密钥或个人信息。
type Note struct {
	Table string
	Key   string
	Msg   string
}

// Report 是一次导入（或演练）的校验报告。
type Report struct {
	DryRun    bool
	Committed bool
	StartedAt time.Time
	Duration  time.Duration

	Tables    []*TableStat
	Money     []MoneyCheck
	Merchants []MerchantCheck

	Skipped   []Note // 被跳过的记录
	Rewritten []Note // 被改写的记录
	Warnings  []Note // 需要人工关注的事项

	UnmappedConfig   []string           // 无法映射的系统配置 key
	UnmappedChannel  map[int64][]string // 通道 ID → 无法映射的参数名
	NotMigratedTable map[string]int64   // 不迁移但有数据的源表 → 行数
	Counters         map[string]int64   // 其它计数（回调任务、统计行等）
	tableIdx         map[string]*TableStat
}

func newReport(now time.Time, dryRun bool) *Report {
	return &Report{
		DryRun: dryRun, StartedAt: now,
		UnmappedChannel: map[int64][]string{}, NotMigratedTable: map[string]int64{},
		Counters: map[string]int64{}, tableIdx: map[string]*TableStat{},
	}
}

// table 取（或登记）一张源表的统计。
func (r *Report) table(source, target string) *TableStat {
	if t, ok := r.tableIdx[source]; ok {
		return t
	}
	t := &TableStat{Source: source, Target: target}
	r.tableIdx[source] = t
	r.Tables = append(r.Tables, t)
	return t
}

// Table 返回某张源表的统计；没有登记过返回 nil。
func (r *Report) Table(source string) *TableStat { return r.tableIdx[source] }

func (r *Report) skip(table, key, msg string) {
	r.Skipped = append(r.Skipped, Note{table, key, msg})
}

func (r *Report) rewrite(table, key, msg string) {
	r.Rewritten = append(r.Rewritten, Note{table, key, msg})
}

func (r *Report) warn(table, key, msg string) {
	r.Warnings = append(r.Warnings, Note{table, key, msg})
}

// Problems 返回导致校验不通过的问题：行数或金额对不上（说明导入过程本身有误，事务会被回滚）。
// 源数据自身的问题（如历史流水不自洽）不在其中，只体现在报告里。
func (r *Report) Problems() []string {
	var out []string
	for _, t := range r.Tables {
		if t.Mismatch {
			out = append(out, fmt.Sprintf("表 %s：预期写入 %d 行，目标表 %s 实际 %d 行", t.Source, t.Imported, t.Target, t.InTarget))
		}
	}
	for _, m := range r.Money {
		if !m.OK() {
			out = append(out, fmt.Sprintf("金额合计「%s」不一致：源 %s − 跳过 %s ≠ 目标 %s", m.Name, m.Source, m.Skipped, m.Target))
		}
	}
	for _, m := range r.Merchants {
		if m.SourceBalance != m.TargetBalance {
			out = append(out, fmt.Sprintf("商户 %d 余额不一致：源 %s，目标 %s", m.ID, m.SourceBalance, m.TargetBalance))
		}
	}
	return out
}

// LedgerFailures 返回账本自洽性校验未通过的商户数。
func (r *Report) LedgerFailures() int {
	n := 0
	for _, m := range r.Merchants {
		if m.LedgerErr != "" {
			n++
		}
	}
	return n
}

// maxNotesShown 限制每类清单打印的条数，其余只给出总数。
const maxNotesShown = 200

// WriteText 输出人读的校验报告。报告不包含密钥、口令或配置值，只有计数、金额合计、记录标识与参数名。
func (r *Report) WriteText(w io.Writer) {
	title := "易支付数据导入校验报告"
	if r.DryRun {
		title += "（演练：未写入任何数据）"
	}
	fmt.Fprintf(w, "== %s ==\n", title)
	fmt.Fprintf(w, "开始时间 %s，耗时 %s\n\n", r.StartedAt.Format("2006-01-02 15:04:05"), r.Duration.Round(time.Millisecond))

	fmt.Fprintln(w, "-- 各表行数")
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "源表\t目标表\t源行数\t写入\t跳过\t目标行数\t结论")
	for _, t := range r.Tables {
		if !t.Present {
			fmt.Fprintf(tw, "%s\t%s\t-\t-\t-\t-\t源库无此表\n", t.Source, t.Target)
			continue
		}
		verdict := "一致"
		if t.Mismatch {
			verdict = "不一致"
		}
		fmt.Fprintf(tw, "%s\t%s\t%d\t%d\t%d\t%d\t%s\n", t.Source, t.Target, t.Read, t.Imported, t.Skipped, t.InTarget, verdict)
	}
	tw.Flush()
	if t := r.Table("config"); t != nil && t.Present {
		fmt.Fprintln(w, "注：config 一行的「写入」是写入的目标配置项个数，「跳过」是没有对应项的源配置项个数；"+
			"多个源配置项可能合并成一个目标项，因此两者之和不等于源行数。")
	}

	if len(r.Money) > 0 {
		fmt.Fprintln(w, "\n-- 金额合计（元）")
		tw = tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "项目\t源合计\t跳过部分\t目标合计\t结论")
		for _, m := range r.Money {
			verdict := "一致"
			if !m.OK() {
				verdict = "不一致"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", m.Name, m.Source, m.Skipped, m.Target, verdict)
		}
		tw.Flush()
	}

	if len(r.Merchants) > 0 {
		fmt.Fprintln(w, "\n-- 商户余额与账本自洽性")
		tw = tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "商户ID\t源余额\t目标余额\t流水条数\t账本校验")
		for _, m := range r.Merchants {
			verdict := "通过"
			if m.LedgerErr != "" {
				verdict = "未通过：" + m.LedgerErr
			}
			if m.Opening {
				verdict += "（已补记期初流水）"
			}
			fmt.Fprintf(tw, "%d\t%s\t%s\t%d\t%s\n", m.ID, m.SourceBalance, m.TargetBalance, m.Records, verdict)
		}
		tw.Flush()
		if n := r.LedgerFailures(); n > 0 {
			fmt.Fprintf(w, "有 %d 个商户的历史流水本身不自洽（常见原因：源站清理过流水、直接改过余额）。数据已按源库原样导入，未做任何凑平处理。\n", n)
		}
	}

	if len(r.Counters) > 0 {
		fmt.Fprintln(w, "\n-- 其它")
		keys := make([]string, 0, len(r.Counters))
		for k := range r.Counters {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(w, "%s：%d\n", k, r.Counters[k])
		}
	}

	writeNotes(w, "被跳过的记录", r.Skipped)
	writeNotes(w, "被改写的记录", r.Rewritten)
	writeNotes(w, "需要关注的事项", r.Warnings)

	if len(r.UnmappedConfig) > 0 {
		fmt.Fprintf(w, "\n-- 未迁移的系统配置项（%d 个，仅列出名称）\n%s\n", len(r.UnmappedConfig), strings.Join(r.UnmappedConfig, ", "))
	}
	if len(r.UnmappedChannel) > 0 {
		fmt.Fprintln(w, "\n-- 无法映射的通道参数（仅列出参数名）")
		ids := make([]int64, 0, len(r.UnmappedChannel))
		for id := range r.UnmappedChannel {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
		for _, id := range ids {
			fmt.Fprintf(w, "通道 %d：%s\n", id, strings.Join(r.UnmappedChannel[id], ", "))
		}
	}
	if len(r.NotMigratedTable) > 0 {
		fmt.Fprintln(w, "\n-- 不迁移但含有数据的源表")
		names := make([]string, 0, len(r.NotMigratedTable))
		for n := range r.NotMigratedTable {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			fmt.Fprintf(w, "%s：%d 行\n", n, r.NotMigratedTable[n])
		}
	}

	fmt.Fprintln(w)
	problems := r.Problems()
	switch {
	case len(problems) > 0:
		fmt.Fprintln(w, "结论：校验未通过，未写入任何数据。")
		for _, p := range problems {
			fmt.Fprintln(w, "  - "+p)
		}
	case r.DryRun:
		fmt.Fprintln(w, "结论：演练通过。去掉 --dry-run 即可正式导入。")
	case r.Committed:
		fmt.Fprintln(w, "结论：导入完成，事务已提交。")
	default:
		fmt.Fprintln(w, "结论：导入中止，事务已回滚，没有写入任何数据（以上为中止前的进度）。")
	}
}

func writeNotes(w io.Writer, title string, notes []Note) {
	if len(notes) == 0 {
		return
	}
	fmt.Fprintf(w, "\n-- %s（%d 条）\n", title, len(notes))
	for i, n := range notes {
		if i >= maxNotesShown {
			fmt.Fprintf(w, "……其余 %d 条从略\n", len(notes)-maxNotesShown)
			break
		}
		switch {
		case n.Key != "":
			fmt.Fprintf(w, "[%s %s] %s\n", n.Table, n.Key, n.Msg)
		default:
			fmt.Fprintf(w, "[%s] %s\n", n.Table, n.Msg)
		}
	}
}
