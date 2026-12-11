package model

import (
	"encoding/json"
	"time"

	"github.com/nodeloc/goepay/internal/money"
)

// 复式账本（migrations/0007_ledger_journal.sql，docs/architecture.md 3.1）的结构体、科目与权限点。
// 追加式：不改动既有定义。

// ---------------------------------------------------------------- 科目

// 科目类型（ledger_accounts.type）。资产、费用为借方余额；负债、权益、收入为贷方余额。
const (
	AcctAsset     = 1 // 资产
	AcctLiability = 2 // 负债
	AcctEquity    = 3 // 权益
	AcctIncome    = 4 // 收入
	AcctExpense   = 5 // 费用
)

// AcctTypeName 返回科目类型的中文名。
func AcctTypeName(t int16) string {
	switch t {
	case AcctAsset:
		return "资产"
	case AcctLiability:
		return "负债"
	case AcctEquity:
		return "权益"
	case AcctIncome:
		return "收入"
	case AcctExpense:
		return "费用"
	}
	return "未知"
}

// DebitNormal 判断该类科目是否为借方余额（资产、费用）。
func DebitNormal(t int16) bool { return t == AcctAsset || t == AcctExpense }

// 平台科目代码。商户与通道的明细科目用 AcctMerchant / AcctChannel 生成。
const (
	AcctPayoutSettle   = "PAYOUT:SETTLE"    // 负债：结算在途（申请时挂账，打款完成转出）
	AcctPayoutTransfer = "PAYOUT:TRANSFER"  // 负债：代付在途
	AcctBankOut        = "BANK:OUT"         // 资产：平台出款账户（线下打款）
	AcctPSPayable      = "PS:PAYABLE"       // 负债：分账待付
	AcctIncOrderFee    = "INC:ORDER_FEE"    // 收入：订单手续费
	AcctIncSettleFee   = "INC:SETTLE_FEE"   // 收入：结算手续费
	AcctIncTransferFee = "INC:TRANSFER_FEE" // 收入：代付与站内转账手续费
	AcctIncService     = "INC:SERVICE"      // 收入：用户组、进件等服务收入
	AcctIncPenalty     = "INC:PENALTY"      // 收入：保证金罚没
	AcctExpInvite      = "EXP:INVITE"       // 费用：邀请返利
	AcctExpAdjust      = "EXP:ADJUST"       // 费用：后台调账
	AcctExpProfitShare = "EXP:PROFIT_SHARE" // 费用：由平台承担的分账
	AcctExpPayout      = "EXP:PAYOUT"       // 费用：后台发起（平台出资）的代付
	AcctEqOpening      = "EQ:OPENING"       // 权益：期初
	AcctSuspense       = "SUS:UNMAPPED"     // 资产：待查明款项（业务类型没有映射时的兜底，对账会报出）
)

// 商户明细科目的种类（M:{id}:{kind}）。
const (
	AcctKindAvail   = "AVAIL"   // 负债：应付商户可用余额（= merchants.balance）
	AcctKindDeposit = "DEPOSIT" // 负债：商户保证金（= merchant_deposits.balance）
	AcctKindFrozen  = "FROZEN"  // 负债：冻结订单款
)

// ---------------------------------------------------------------- 凭证业务类型

// 凭证业务类型（journal_entries.biz_type）：与余额流水共用 BalXxx，另有以下只出现在凭证上的类型。
const (
	JournalOpening      = "opening"       // 期初
	JournalOrderRefund  = "refund"        // 与 BalRefund 相同（冻结订单的退款没有余额流水，也用它）
	JournalSettleDone   = "settle_done"   // 结算打款完成
	JournalTransferDone = "transfer_done" // 代付打款成功
	JournalPSShared     = "ps_shared"     // 分账成功（钱从通道分出）
	JournalPSReturned   = "ps_returned"   // 分账回退成功（平台承担的部分）
	JournalDepositFine  = "deposit_fine"  // 保证金扣罚
)

// JournalBizName 返回凭证业务类型的中文名。
func JournalBizName(biz string) string {
	switch biz {
	case JournalOpening:
		return "期初"
	case JournalSettleDone:
		return "结算打款完成"
	case JournalTransferDone:
		return "代付成功"
	case JournalPSShared:
		return "分账成功"
	case JournalPSReturned:
		return "分账回退"
	case JournalDepositFine:
		return "保证金扣罚"
	}
	return BalanceBizName(biz)
}

// ---------------------------------------------------------------- 结构体

// LedgerAccount 对应 ledger_accounts。
type LedgerAccount struct {
	ID         int64     `db:"id" json:"id"`
	Code       string    `db:"code" json:"code"`
	Name       string    `db:"name" json:"name"`
	Type       int16     `db:"type" json:"type"`
	MerchantID *int64    `db:"merchant_id" json:"merchant_id"`
	ChannelID  *int64    `db:"channel_id" json:"channel_id"`
	CreatedAt  time.Time `db:"created_at" json:"created_at"`
}

// JournalEntry 对应 journal_entries。
type JournalEntry struct {
	ID         int64        `db:"id" json:"id"`
	EntryNo    string       `db:"entry_no" json:"entry_no"`
	Day        Date         `db:"day" json:"day"`
	BizType    string       `db:"biz_type" json:"biz_type"`
	BizNo      string       `db:"biz_no" json:"biz_no"`
	MerchantID int64        `db:"merchant_id" json:"merchant_id"`
	Amount     money.Amount `db:"amount" json:"amount"`
	Memo       string       `db:"memo" json:"memo"`
	ReversalOf *int64       `db:"reversal_of" json:"reversal_of"`
	CreatedAt  time.Time    `db:"created_at" json:"created_at"`
}

// JournalLine 对应 journal_lines。
type JournalLine struct {
	ID        int64        `db:"id" json:"id"`
	EntryID   int64        `db:"entry_id" json:"entry_id"`
	AccountID int64        `db:"account_id" json:"account_id"`
	Debit     money.Amount `db:"debit" json:"debit"`
	Credit    money.Amount `db:"credit" json:"credit"`
}

// LedgerDaily 对应 ledger_daily（科目按日发生额）。
type LedgerDaily struct {
	AccountID int64        `db:"account_id" json:"account_id"`
	Day       Date         `db:"day" json:"day"`
	Debit     money.Amount `db:"debit" json:"debit"`
	Credit    money.Amount `db:"credit" json:"credit"`
}

// LedgerRollup 对应 ledger_rollups（已日结的业务日）。
type LedgerRollup struct {
	Day      Date         `db:"day" json:"day"`
	Entries  int64        `db:"entries" json:"entries"`
	Debit    money.Amount `db:"debit" json:"debit"`
	Credit   money.Amount `db:"credit" json:"credit"`
	RolledAt time.Time    `db:"rolled_at" json:"rolled_at"`
}

// LedgerCheck 对应 ledger_checks（一次对账的结果）。
type LedgerCheck struct {
	ID           int64           `db:"id" json:"id"`
	Trigger      string          `db:"trigger" json:"trigger"` // job / admin
	Operator     string          `db:"operator" json:"operator"`
	OK           bool            `db:"ok" json:"ok"`
	TotalDebit   money.Amount    `db:"total_debit" json:"total_debit"`
	TotalCredit  money.Amount    `db:"total_credit" json:"total_credit"`
	Entries      int64           `db:"entries" json:"entries"`
	Merchants    int64           `db:"merchants" json:"merchants"`
	LastEntryID  int64           `db:"last_entry_id" json:"last_entry_id"`
	LastRecordID int64           `db:"last_record_id" json:"last_record_id"`
	Problems     json.RawMessage `db:"problems" json:"problems"`
	DurationMS   int             `db:"duration_ms" json:"duration_ms"`
	CreatedAt    time.Time       `db:"created_at" json:"created_at"`
}

// LedgerProblem 是对账发现的一个问题（ledger_checks.problems 的元素）。
type LedgerProblem struct {
	Kind       string `json:"kind"` // global / entry / account / merchant / record / rollup / suspense
	MerchantID int64  `json:"merchant_id,omitempty"`
	Account    string `json:"account,omitempty"`
	EntryID    int64  `json:"entry_id,omitempty"`
	Msg        string `json:"msg"`
}

// ---------------------------------------------------------------- 权限点

// PermLedgerView 允许查看总账（科目余额表、记账凭证、对账结果）与导出。手动对账另需 system.config。
const PermLedgerView = "ledger.view"

func init() {
	RegisterPerms(PermDef{Key: PermLedgerView, Group: "财务", Title: "查看总账：科目余额表、记账凭证、对账结果"})
}
