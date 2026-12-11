package ledger

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/store"
)

// Line 是凭证上的一行分录：借方、贷方二选一（另一个为 0）。
type Line struct {
	Account string // 科目代码，见 model.AcctXxx 与 Avail / Deposit / Frozen / Clearing
	Debit   money.Amount
	Credit  money.Amount
}

// Dr 返回一行借方分录。
func Dr(account string, amount money.Amount) Line { return Line{Account: account, Debit: amount} }

// Cr 返回一行贷方分录。
func Cr(account string, amount money.Amount) Line { return Line{Account: account, Credit: amount} }

// Avail 是商户可用余额科目（负债，余额 = merchants.balance）。
func Avail(merchantID int64) string { return merchantAcct(merchantID, model.AcctKindAvail) }

// Deposit 是商户保证金科目（负债，余额 = merchant_deposits.balance）。
func Deposit(merchantID int64) string { return merchantAcct(merchantID, model.AcctKindDeposit) }

// Frozen 是商户冻结订单款科目（负债）。
func Frozen(merchantID int64) string { return merchantAcct(merchantID, model.AcctKindFrozen) }

// Clearing 是通道待清算款科目（资产：平台代收通道收到、尚未清算出来的钱）。
func Clearing(channelID int64) string { return "CH:" + strconv.FormatInt(channelID, 10) + ":CLEARING" }

func merchantAcct(id int64, kind string) string { return "M:" + strconv.FormatInt(id, 10) + ":" + kind }

// platformAccounts 是平台科目（迁移 0007 已预先建好；名称与类型以这里为准）。
var platformAccounts = map[string]struct {
	name string
	typ  int16
}{
	model.AcctPayoutSettle:   {"结算在途", model.AcctLiability},
	model.AcctPayoutTransfer: {"代付在途", model.AcctLiability},
	model.AcctBankOut:        {"平台出款账户", model.AcctAsset},
	model.AcctPSPayable:      {"分账待付", model.AcctLiability},
	model.AcctIncOrderFee:    {"订单手续费收入", model.AcctIncome},
	model.AcctIncSettleFee:   {"结算手续费收入", model.AcctIncome},
	model.AcctIncTransferFee: {"代付与转账手续费收入", model.AcctIncome},
	model.AcctIncService:     {"服务收入", model.AcctIncome},
	model.AcctIncPenalty:     {"保证金罚没收入", model.AcctIncome},
	model.AcctExpInvite:      {"邀请返利支出", model.AcctExpense},
	model.AcctExpAdjust:      {"后台调账", model.AcctExpense},
	model.AcctExpProfitShare: {"平台承担的分账", model.AcctExpense},
	model.AcctExpPayout:      {"后台发起的代付支出", model.AcctExpense},
	model.AcctEqOpening:      {"期初余额", model.AcctEquity},
	model.AcctSuspense:       {"待查明款项", model.AcctAsset},
}

// AccountOf 解析科目代码，返回科目的名称、类型与归属；不认识的代码返回错误。
func AccountOf(code string) (*model.LedgerAccount, error) {
	if p, ok := platformAccounts[code]; ok {
		return &model.LedgerAccount{Code: code, Name: p.name, Type: p.typ}, nil
	}
	parts := strings.Split(code, ":")
	if len(parts) == 3 {
		id, err := strconv.ParseInt(parts[1], 10, 64)
		if err == nil && id > 0 && strconv.FormatInt(id, 10) == parts[1] {
			switch {
			case parts[0] == "M" && parts[2] == model.AcctKindAvail:
				return &model.LedgerAccount{Code: code, Name: "商户 " + parts[1] + " 可用余额", Type: model.AcctLiability, MerchantID: &id}, nil
			case parts[0] == "M" && parts[2] == model.AcctKindDeposit:
				return &model.LedgerAccount{Code: code, Name: "商户 " + parts[1] + " 保证金", Type: model.AcctLiability, MerchantID: &id}, nil
			case parts[0] == "M" && parts[2] == model.AcctKindFrozen:
				return &model.LedgerAccount{Code: code, Name: "商户 " + parts[1] + " 冻结订单款", Type: model.AcctLiability, MerchantID: &id}, nil
			case parts[0] == "CH" && parts[2] == "CLEARING":
				return &model.LedgerAccount{Code: code, Name: "通道 " + parts[1] + " 待清算", Type: model.AcctAsset, ChannelID: &id}, nil
			}
		}
	}
	return nil, fmt.Errorf("ledger: 未知的科目代码 %q", code)
}

// CounterAccount 返回业务类型的默认对方科目（调用 Change 不给 Lines 时使用）。
// 订单入账、充值、退款、站内转账等需要多行分录的业务必须在调用点给出完整分录；
// 没有映射的业务类型记入「待查明款项」，由对账任务报出。完整的分录表见 docs/architecture.md 3.1。
func CounterAccount(bizType string, merchantID int64) string {
	switch bizType {
	case model.BalOrderFee, model.BalRefundFeeReturn:
		return model.AcctIncOrderFee
	case model.BalSettle, model.BalSettleReturn:
		return model.AcctPayoutSettle
	case model.BalTransfer, model.BalTransferReturn:
		return model.AcctPayoutTransfer
	case model.BalAdjust:
		return model.AcctExpAdjust
	case model.BalInnerTransferFee:
		return model.AcctIncTransferFee
	case model.BalGroupBuy, model.BalApplyFee, model.BalApplyFeeReturn:
		return model.AcctIncService
	case model.BalDepositIn, model.BalDepositOut:
		return Deposit(merchantID)
	case model.BalInviteRebate, model.BalInviteReverse:
		return model.AcctExpInvite
	case model.BalProfitShare, model.BalProfitShareReturn:
		return model.AcctPSPayable
	case model.BalOrderFreeze, model.BalOrderUnfreeze:
		return Frozen(merchantID)
	}
	return model.AcctSuspense
}

// defaultCounter 生成默认对方科目的那一行：商户收入则对方记借方，支出则对方记贷方。
func defaultCounter(in ChangeInput) []Line {
	acct := CounterAccount(in.BizType, in.MerchantID)
	if in.Direction == model.DirIncome {
		return []Line{Dr(acct, in.Amount)}
	}
	return []Line{Cr(acct, in.Amount)}
}

// Entry 是一张记账凭证。
type Entry struct {
	BizType    string
	BizNo      string
	MerchantID int64 // 主要商户，平台凭证为 0
	Memo       string
	ReversalOf int64 // 冲销凭证：被冲销的凭证 id
	Lines      []Line
}

// ErrUnbalanced 表示凭证借贷不平衡或分录不合法（属于调用方的编程错误）。
var ErrUnbalanced = errors.New("ledger: 凭证借贷不平衡")

// normalize 去掉金额为 0 的行，把负数金额换到另一边，并校验每行只有一边有金额。返回借方合计。
func normalize(lines []Line) ([]Line, money.Amount, money.Amount, error) {
	out := make([]Line, 0, len(lines))
	var dr, cr money.Amount
	for _, l := range lines {
		if l.Debit < 0 {
			l.Credit, l.Debit = l.Credit-l.Debit, 0
		}
		if l.Credit < 0 {
			l.Debit, l.Credit = l.Debit-l.Credit, 0
		}
		if l.Debit == 0 && l.Credit == 0 {
			continue
		}
		if l.Debit > 0 && l.Credit > 0 {
			return nil, 0, 0, fmt.Errorf("%w：科目 %s 的一行分录同时有借方和贷方", ErrUnbalanced, l.Account)
		}
		if l.Account == "" {
			return nil, 0, 0, fmt.Errorf("%w：分录缺少科目", ErrUnbalanced)
		}
		dr += l.Debit
		cr += l.Credit
		if dr < 0 || cr < 0 {
			return nil, 0, 0, fmt.Errorf("%w：金额溢出", ErrUnbalanced)
		}
		out = append(out, l)
	}
	return out, dr, cr, nil
}

// Post 在事务 tx 内记一张不涉及商户可用余额变动的凭证（如结算打款完成、分账成功、保证金扣罚）。
// 金额为 0 的行会被去掉；全部为 0 时什么都不记，返回 (0, nil)。借贷不平衡返回 ErrUnbalanced。
// 凭证里出现可用余额科目 M:{id}:AVAIL 会被拒绝：可用余额只能经 Change 变动（要同时改 merchants.balance 并写流水）。
func (s *Service) Post(ctx context.Context, tx pgx.Tx, e Entry) (int64, error) {
	if tx == nil {
		return 0, errors.New("ledger: 必须在事务内调用 Post")
	}
	if e.BizType == "" {
		return 0, errors.New("ledger: 缺少业务类型")
	}
	for _, l := range e.Lines {
		if strings.HasPrefix(l.Account, "M:") && strings.HasSuffix(l.Account, ":"+model.AcctKindAvail) {
			return 0, fmt.Errorf("ledger: 可用余额科目 %s 只能经 Change 变动", l.Account)
		}
	}
	return s.post(ctx, tx, e, nil, s.d.Now())
}

// post 校验分录、解析科目并写入凭证（连同 recs 这些余额流水）。没有非零分录时什么都不写。
func (s *Service) post(ctx context.Context, tx pgx.Tx, e Entry, recs []*model.BalanceRecord, now time.Time) (int64, error) {
	lines, dr, cr, err := normalize(e.Lines)
	if err != nil {
		return 0, err
	}
	if len(lines) == 0 {
		if len(recs) > 0 {
			return 0, fmt.Errorf("%w：有余额变动却没有分录", ErrUnbalanced)
		}
		return 0, nil
	}
	if dr != cr || len(lines) < 2 {
		return 0, fmt.Errorf("%w：%s %s 借方 %s 贷方 %s（%d 行）", ErrUnbalanced, e.BizType, e.BizNo, dr, cr, len(lines))
	}
	jl := make([]model.JournalLine, len(lines))
	for i, l := range lines {
		id, err := s.accountID(ctx, tx, l.Account)
		if err != nil {
			return 0, err
		}
		jl[i] = model.JournalLine{AccountID: id, Debit: l.Debit, Credit: l.Credit}
	}
	day := model.DateOf(now)
	je := &model.JournalEntry{
		Day: day, BizType: e.BizType, BizNo: truncate(e.BizNo, 64), MerchantID: e.MerchantID, Amount: dr,
		Memo: truncate(e.Memo, 200), CreatedAt: now,
	}
	if e.ReversalOf > 0 {
		je.ReversalOf = &e.ReversalOf
	}
	prefix := "J" + strings.ReplaceAll(day.String(), "-", "")
	if err := store.JournalPost(ctx, tx, store.JournalPostInput{Entry: je, Prefix: prefix, Lines: jl, Records: recs}); err != nil {
		return 0, fmt.Errorf("ledger: 写入记账凭证失败：%w", err)
	}
	return je.ID, nil
}

// accountID 返回科目 id：先查进程内缓存，没有则在本事务内查找或创建。只缓存本事务之前就已提交的科目，
// 本事务新建的科目要等下一次使用时（那时已提交）才进缓存，避免事务回滚后缓存里留下不存在的 id。
func (s *Service) accountID(ctx context.Context, tx pgx.Tx, code string) (int64, error) {
	if v, ok := s.accounts.Load(code); ok {
		return v.(int64), nil
	}
	a, err := AccountOf(code)
	if err != nil {
		return 0, err
	}
	id, committed, err := store.LedgerAccountEnsure(ctx, tx, a)
	if err != nil {
		return 0, fmt.Errorf("ledger: 取得科目 %s 失败：%w", code, err)
	}
	if committed {
		s.accounts.Store(code, id)
	}
	return id, nil
}

func truncate(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}
