package ledger

import (
	"context"
	"errors"
	"sort"
	"strings"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/store"
)

// TrialRow 是科目余额表（试算平衡表）的一行。商户明细科目在不指定商户时按种类汇总成一行（Code 形如 M:*:AVAIL）。
// 余额按科目逐个计算后再汇总：某个商户欠款（可用余额为借方）不会与其它商户的贷方余额相互抵消。
type TrialRow struct {
	Code         string       `json:"code"`
	Name         string       `json:"name"`
	Type         int16        `json:"type"`
	TypeName     string       `json:"type_name"`
	Accounts     int          `json:"accounts"` // 汇总的科目数
	OpenDebit    money.Amount `json:"open_debit"`
	OpenCredit   money.Amount `json:"open_credit"`
	PeriodDebit  money.Amount `json:"period_debit"`
	PeriodCredit money.Amount `json:"period_credit"`
	CloseDebit   money.Amount `json:"close_debit"`
	CloseCredit  money.Amount `json:"close_credit"`
}

// TrialBalance 是科目余额表。
type TrialBalance struct {
	From          model.Date `json:"from"`
	To            model.Date `json:"to"`
	MerchantID    int64      `json:"merchant_id"`
	RolledThrough model.Date `json:"rolled_through"` // 已日结到的业务日（之后的日子直接汇总分录）
	Rows          []TrialRow `json:"rows"`
	Total         TrialRow   `json:"total"`
	Balanced      bool       `json:"balanced"` // 期初、本期、期末的借贷合计都相等
}

// 汇总行的名称。
var merchantGroupNames = map[string]string{
	model.AcctKindAvail:   "应付商户可用余额",
	model.AcctKindDeposit: "商户保证金",
	model.AcctKindFrozen:  "商户冻结订单款",
}

// Trial 计算 [from, to]（业务日闭区间）的科目余额表。merchantID 非 0 时只看该商户的明细科目（不汇总）。
// channelNames 用于给通道科目补上通道名称（可为 nil）。
func (s *Service) Trial(ctx context.Context, from, to model.Date, merchantID int64, channelNames map[int64]string) (*TrialBalance, error) {
	if !from.IsZero() && !to.IsZero() && to.Before(from) {
		return nil, model.BadRequest("日期范围不正确")
	}
	rows, err := store.LedgerBalances(ctx, s.d.Pool, from, to, merchantID)
	if err != nil {
		return nil, err
	}
	w, err := store.LedgerRolledThrough(ctx, s.d.Pool)
	if err != nil {
		return nil, err
	}
	out := &TrialBalance{From: from, To: to, MerchantID: merchantID, RolledThrough: w, Rows: []TrialRow{}}
	idx := map[string]int{}
	for _, r := range rows {
		code, name := r.Code, r.Name
		if merchantID == 0 && r.MerchantID != nil {
			kind := code[strings.LastIndexByte(code, ':')+1:]
			code, name = "M:*:"+kind, merchantGroupNames[kind]
		}
		if r.ChannelID != nil && channelNames[*r.ChannelID] != "" {
			name = "通道「" + channelNames[*r.ChannelID] + "」待清算"
		}
		i, ok := idx[code]
		if !ok {
			i = len(out.Rows)
			idx[code] = i
			out.Rows = append(out.Rows, TrialRow{Code: code, Name: name, Type: r.Type, TypeName: model.AcctTypeName(r.Type)})
		}
		t := &out.Rows[i]
		t.Accounts++
		open := r.OpenDebit - r.OpenCredit
		close := open + r.PeriodDebit - r.PeriodCredit
		t.OpenDebit += max(open, 0)
		t.OpenCredit += max(-open, 0)
		t.PeriodDebit += r.PeriodDebit
		t.PeriodCredit += r.PeriodCredit
		t.CloseDebit += max(close, 0)
		t.CloseCredit += max(-close, 0)
	}
	sort.SliceStable(out.Rows, func(i, j int) bool {
		if out.Rows[i].Type != out.Rows[j].Type {
			return out.Rows[i].Type < out.Rows[j].Type
		}
		return out.Rows[i].Code < out.Rows[j].Code
	})
	tot := &out.Total
	tot.Code, tot.Name = "", "合计"
	for _, r := range out.Rows {
		tot.Accounts += r.Accounts
		tot.OpenDebit += r.OpenDebit
		tot.OpenCredit += r.OpenCredit
		tot.PeriodDebit += r.PeriodDebit
		tot.PeriodCredit += r.PeriodCredit
		tot.CloseDebit += r.CloseDebit
		tot.CloseCredit += r.CloseCredit
	}
	out.Balanced = tot.OpenDebit == tot.OpenCredit && tot.PeriodDebit == tot.PeriodCredit && tot.CloseDebit == tot.CloseCredit
	return out, nil
}

// EntryView 是凭证列表的一行。
type EntryView struct {
	model.JournalEntry
	BizName string `json:"biz_name"`
}

// EntryDetail 是凭证详情：凭证、分录与冲销关系。
type EntryDetail struct {
	EntryView
	Lines []store.JournalLineView `json:"lines"`
}

// EntryFilter 是凭证列表的过滤条件。Account 为科目代码（只看涉及该科目的凭证）。
type EntryFilter struct {
	From, To   model.Date
	BizType    string
	BizNo      string
	MerchantID int64
	Account    string
}

// errNoAccount 表示过滤条件里的科目不存在（结果必然为空）。
var errNoAccount = errors.New("ledger: no such account")

func (s *Service) storeFilter(ctx context.Context, f EntryFilter) (store.JournalFilter, error) {
	sf := store.JournalFilter{From: f.From, To: f.To, BizType: f.BizType, BizNo: f.BizNo, MerchantID: f.MerchantID}
	if f.Account != "" {
		a, err := store.LedgerAccountByCode(ctx, s.d.Pool, f.Account)
		if errors.Is(err, store.ErrNotFound) {
			return sf, errNoAccount
		}
		if err != nil {
			return sf, err
		}
		sf.AccountID = a.ID
	}
	return sf, nil
}

// Entries 分页查询凭证（按 id 倒序）。
func (s *Service) Entries(ctx context.Context, f EntryFilter, p store.Page) ([]EntryView, int64, error) {
	sf, err := s.storeFilter(ctx, f)
	if errors.Is(err, errNoAccount) {
		return []EntryView{}, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	list, total, err := store.JournalEntryList(ctx, s.d.Pool, sf, p)
	if err != nil {
		return nil, 0, err
	}
	out := make([]EntryView, len(list))
	for i := range list {
		out[i] = EntryView{JournalEntry: list[i], BizName: model.JournalBizName(list[i].BizType)}
	}
	return out, total, nil
}

// EachEntry 遍历凭证及其分录（导出用，按 id 倒序，最多 limit 张）。分录按 500 张一批读取。
func (s *Service) EachEntry(ctx context.Context, f EntryFilter, limit int, fn func(e *model.JournalEntry, lines []store.JournalLineView) error) error {
	sf, err := s.storeFilter(ctx, f)
	if errors.Is(err, errNoAccount) {
		return nil
	}
	if err != nil {
		return err
	}
	var batch []model.JournalEntry
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		ids := make([]int64, len(batch))
		for i := range batch {
			ids[i] = batch[i].ID
		}
		lines, err := store.JournalLinesOf(ctx, s.d.Pool, ids)
		if err != nil {
			return err
		}
		by := map[int64][]store.JournalLineView{}
		for _, l := range lines {
			by[l.EntryID] = append(by[l.EntryID], l)
		}
		for i := range batch {
			if err := fn(&batch[i], by[batch[i].ID]); err != nil {
				return err
			}
		}
		batch = batch[:0]
		return nil
	}
	err = store.JournalEntryEach(ctx, s.d.Pool, sf, limit, func(e *model.JournalEntry) error {
		batch = append(batch, *e)
		if len(batch) >= 500 {
			return flush()
		}
		return nil
	})
	if err != nil {
		return err
	}
	return flush()
}

// Entry 返回凭证详情；key 为凭证 id 或凭证号。
func (s *Service) Entry(ctx context.Context, key string) (*EntryDetail, error) {
	var (
		e   *model.JournalEntry
		err error
	)
	if strings.HasPrefix(key, "J") {
		e, err = store.JournalEntryByNo(ctx, s.d.Pool, key)
	} else if id, perr := parseID(key); perr == nil {
		e, err = store.JournalEntryGet(ctx, s.d.Pool, id)
	} else {
		err = store.ErrNotFound
	}
	if errors.Is(err, store.ErrNotFound) {
		return nil, model.NotFound("凭证不存在")
	}
	if err != nil {
		return nil, err
	}
	lines, err := store.JournalLinesOf(ctx, s.d.Pool, []int64{e.ID})
	if err != nil {
		return nil, err
	}
	return &EntryDetail{EntryView: EntryView{JournalEntry: *e, BizName: model.JournalBizName(e.BizType)}, Lines: lines}, nil
}

func parseID(s string) (int64, error) {
	var n int64
	if s == "" || len(s) > 18 {
		return 0, errors.New("bad id")
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, errors.New("bad id")
		}
		n = n*10 + int64(c-'0')
	}
	return n, nil
}

// Checks 分页查询对账结果（最新在前）。
func (s *Service) Checks(ctx context.Context, p store.Page) ([]model.LedgerCheck, int64, error) {
	return store.LedgerCheckList(ctx, s.d.Pool, p)
}

// Rollups 返回最近 limit 个已日结的业务日。
func (s *Service) Rollups(ctx context.Context, limit int) ([]model.LedgerRollup, error) {
	return store.LedgerRollupList(ctx, s.d.Pool, limit)
}
