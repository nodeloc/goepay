package model

import (
	"net/http"
	"time"

	"github.com/nodeloc/goepay/internal/money"
)

// 分账与子通道（migrations/0003_profit_sharing.sql）追加的结构体、枚举、权限点与错误值。

// ---------------------------------------------------------------- 子通道

// 子通道状态（sub_channels.status）。
const (
	SubChannelOff      = 0 // 停用
	SubChannelOn       = 1 // 启用
	SubChannelPending  = 2 // 待审核（商户自助添加 / 修改后）
	SubChannelRejected = 3 // 已驳回
)

// 子通道来源（sub_channels.source）。
const (
	SubSourceAdmin    = 0 // 后台添加
	SubSourceMerchant = 1 // 商户自助添加
)

// SubChannel 对应 sub_channels：商户自有的通道参数，挂在某个平台通道下。
// Config 是密文 JSON，只含插件声明为「可由子通道覆盖」的输入项。
type SubChannel struct {
	ID         int64         `db:"id" json:"id"`
	ChannelID  int64         `db:"channel_id" json:"channel_id"`
	MerchantID int64         `db:"merchant_id" json:"merchant_id"`
	Name       string        `db:"name" json:"name"`
	Status     int16         `db:"status" json:"status"`
	Weight     int           `db:"weight" json:"weight"`
	PayMin     *money.Amount `db:"pay_min" json:"pay_min"`
	PayMax     *money.Amount `db:"pay_max" json:"pay_max"`
	Config     string        `db:"config" json:"-"` // 密文
	Source     int16         `db:"source" json:"source"`
	Remark     string        `db:"remark" json:"remark"`
	ReviewNote string        `db:"review_note" json:"review_note"`
	CreatedAt  time.Time     `db:"created_at" json:"created_at"`
	UpdatedAt  time.Time     `db:"updated_at" json:"updated_at"`
	// AdminLocked（追加字段，迁移 0006）：被管理员停用。为 true 时商户不能自行重新启用或提交审核，管理员启用时清除。
	AdminLocked bool `db:"admin_locked" json:"admin_locked"`
}

// ---------------------------------------------------------------- 分账

// 分账接收方的配置方（ps_receivers.owner）。
const (
	PSOwnerPlatform = 0 // 平台（管理员）配置
	PSOwnerMerchant = 1 // 商户自行配置
)

// 分账金额的承担方（ps_receivers.bearer）。只影响平台代收通道的商户余额；商户直清通道的资金不经平台账本。
const (
	PSBearerPlatform = 0 // 平台承担：从平台收款账户分出，不动商户余额
	PSBearerMerchant = 1 // 商户承担：订单入账时从商户余额预扣，分账失败 / 取消 / 回退时退回
)

// 分账单状态（ps_orders.status）。
const (
	PSPending    = 0 // 待分账（延迟期内，或等待任务发起）
	PSProcessing = 1 // 处理中（已向上游发起，结果待定）
	PSSuccess    = 2 // 分账成功
	PSFailed     = 3 // 分账失败（上游明确拒绝；资金仍冻结，可重试或取消）
	PSCancelled  = 4 // 已取消（不再分账）
	PSReturned   = 5 // 已回退（已分出的金额全部退回）
)

// 分账明细状态（ps_order_items.status）。
const (
	PSItemPending   = 0
	PSItemSuccess   = 1
	PSItemFailed    = 2
	PSItemCancelled = 3
)

// 剩余资金解冻状态（ps_orders.finish_status）。
const (
	PSFinishNone    = 0 // 无需解冻（分账请求里已带完结标记，或订单已全额退款）
	PSFinishPending = 1 // 待解冻
	PSFinishDone    = 2 // 已解冻
	PSFinishFailed  = 3 // 解冻失败，需人工处理
)

// 分账回退状态（ps_returns.status）。
const (
	PSReturnProcessing = 0
	PSReturnSuccess    = 1
	PSReturnFailed     = 2
)

// 分账回退来源（ps_returns.source）。
const (
	PSReturnByRefund = 0 // 退款联动
	PSReturnByAdmin  = 1 // 后台手动
)

// PSReceiver 对应 ps_receivers。Account / Name 是密文，对外展示用 AccountMask 或由 service 解密后组装。
type PSReceiver struct {
	ID           int64        `db:"id" json:"id"`
	ChannelID    int64        `db:"channel_id" json:"channel_id"`
	SubChannelID int64        `db:"sub_channel_id" json:"sub_channel_id"`
	MerchantID   int64        `db:"merchant_id" json:"merchant_id"`
	Owner        int16        `db:"owner" json:"owner"`
	Bearer       int16        `db:"bearer" json:"bearer"`
	AccountType  string       `db:"account_type" json:"account_type"`
	Account      string       `db:"account" json:"-"` // 密文
	AccountMask  string       `db:"account_mask" json:"account_mask"`
	Name         string       `db:"name" json:"-"` // 密文
	Relation     string       `db:"relation" json:"relation"`
	RateBP       money.BP     `db:"rate_bp" json:"rate_bp"`
	MinAmount    money.Amount `db:"min_amount" json:"min_amount"`
	Status       int16        `db:"status" json:"status"`
	Remark       string       `db:"remark" json:"remark"`
	CreatedAt    time.Time    `db:"created_at" json:"created_at"`
	UpdatedAt    time.Time    `db:"updated_at" json:"updated_at"`
	DeletedAt    *time.Time   `db:"deleted_at" json:"deleted_at"`
}

// PSOrder 对应 ps_orders（分账单）。
type PSOrder struct {
	ShareNo        string       `db:"share_no" json:"share_no"`
	TradeNo        string       `db:"trade_no" json:"trade_no"`
	MerchantID     int64        `db:"merchant_id" json:"merchant_id"`
	ChannelID      int64        `db:"channel_id" json:"channel_id"`
	SubChannelID   int64        `db:"sub_channel_id" json:"sub_channel_id"`
	ChannelMode    int16        `db:"channel_mode" json:"channel_mode"`
	OrderAmount    money.Amount `db:"order_amount" json:"order_amount"`
	Amount         money.Amount `db:"amount" json:"amount"`
	Reserved       money.Amount `db:"reserved" json:"reserved"`
	Returned       money.Amount `db:"returned" json:"returned"`
	Status         int16        `db:"status" json:"status"`
	Attempt        int          `db:"attempt" json:"attempt"`
	APIShareNo     string       `db:"api_share_no" json:"api_share_no"`
	FinishStatus   int16        `db:"finish_status" json:"finish_status"`
	FinishAttempts int          `db:"finish_attempts" json:"finish_attempts"`
	ErrMsg         string       `db:"err_msg" json:"err_msg"`
	Operator       string       `db:"operator" json:"operator"`
	DueAt          time.Time    `db:"due_at" json:"due_at"`
	SubmittedAt    *time.Time   `db:"submitted_at" json:"submitted_at"`
	CheckedAt      *time.Time   `db:"checked_at" json:"checked_at"`
	AlarmedAt      *time.Time   `db:"alarmed_at" json:"alarmed_at"`
	FinishedAt     *time.Time   `db:"finished_at" json:"finished_at"`
	CreatedAt      time.Time    `db:"created_at" json:"created_at"`
	UpdatedAt      time.Time    `db:"updated_at" json:"updated_at"`
}

// RequestNo 返回本次（第 Attempt 次）向上游发起分账所用的请求号：首次为分账单号本身，
// 上游明确失败后人工重试时在末尾追加 R<次数>，保证「同一次尝试重复提交幂等、不同尝试互不混淆」。
func (p *PSOrder) RequestNo() string {
	if p.Attempt <= 0 {
		return p.ShareNo
	}
	return p.ShareNo + "R" + itoa(p.Attempt)
}

// FinishNo 返回完结分账（解冻剩余资金）所用的请求号。
func (p *PSOrder) FinishNo() string { return p.ShareNo + "F" }

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

// PSOrderItem 对应 ps_order_items（分账明细）。
type PSOrderItem struct {
	ID          int64        `db:"id" json:"id"`
	ShareNo     string       `db:"share_no" json:"share_no"`
	ReceiverID  int64        `db:"receiver_id" json:"receiver_id"`
	Owner       int16        `db:"owner" json:"owner"`
	Bearer      int16        `db:"bearer" json:"bearer"`
	AccountType string       `db:"account_type" json:"account_type"`
	Account     string       `db:"account" json:"-"` // 密文
	AccountMask string       `db:"account_mask" json:"account_mask"`
	Name        string       `db:"name" json:"-"` // 密文
	Relation    string       `db:"relation" json:"relation"`
	RateBP      money.BP     `db:"rate_bp" json:"rate_bp"`
	Amount      money.Amount `db:"amount" json:"amount"`
	Reserved    money.Amount `db:"reserved" json:"reserved"`
	Returned    money.Amount `db:"returned" json:"returned"`
	InReturn    money.Amount `db:"in_return" json:"in_return"`
	Status      int16        `db:"status" json:"status"`
	ErrMsg      string       `db:"err_msg" json:"err_msg"`
	// 以下由迁移 0019 追加：退款失败后仍欠接收方的金额（见 profitshare.balanceOwedTx）。
	Short        money.Amount `db:"short" json:"short"`                 // 退款调低后没法恢复的金额：接收方应得 = Amount + Short
	Owed         money.Amount `db:"owed" json:"owed"`                   // 挂在分账待付、仍欠接收方的金额
	OwedMerchant money.Amount `db:"owed_merchant" json:"owed_merchant"` // Owed 中从商户余额扣出的部分
	Resettled    money.Amount `db:"resettled" json:"resettled"`         // 管理员已在系统外补付给接收方的金额
}

// PSReturn 对应 ps_returns（分账回退）。
type PSReturn struct {
	ReturnNo    string       `db:"return_no" json:"return_no"`
	ShareNo     string       `db:"share_no" json:"share_no"`
	ItemID      int64        `db:"item_id" json:"item_id"`
	TradeNo     string       `db:"trade_no" json:"trade_no"`
	MerchantID  int64        `db:"merchant_id" json:"merchant_id"`
	Amount      money.Amount `db:"amount" json:"amount"`
	Status      int16        `db:"status" json:"status"`
	Source      int16        `db:"source" json:"source"`
	APIReturnNo string       `db:"api_return_no" json:"api_return_no"`
	ErrMsg      string       `db:"err_msg" json:"err_msg"`
	Operator    string       `db:"operator" json:"operator"`
	AlarmedAt   *time.Time   `db:"alarmed_at" json:"alarmed_at"`
	CreatedAt   time.Time    `db:"created_at" json:"created_at"`
	FinishedAt  *time.Time   `db:"finished_at" json:"finished_at"`
	// RefundNo（追加字段，迁移 0010）：退款联动回退所属的退款单号；'' 尚未归属，'-' 退款未生成已补偿。
	RefundNo string `db:"refund_no" json:"refund_no"`
}

// ---------------------------------------------------------------- 流水 / 风控 / 权限 / 错误

// 余额流水业务类型（balance_records.biz_type）补充：分账。
const (
	BalProfitShare       = "profit_share"        // 分账预扣：订单入账时按分账计划从商户余额扣出
	BalProfitShareReturn = "profit_share_return" // 分账退回：分账取消 / 失败 / 调低 / 回退成功后退回商户余额
)

// 风控事件类型（risk_events.kind）补充。
const (
	RiskPSReturnFail = "ps_return_fail" // 分账回退失败（退款被拦下，或已放行但分出的钱未追回）
	RiskPSOverShare  = "ps_over_share"  // 退款成功后已分账金额超出应分金额，需人工回退
	RiskPSStuck      = "ps_stuck"       // 分账 / 回退 / 解冻长时间没有结果
)

// 管理员权限点补充。
const (
	PermProfitShareView    = "profitshare.view"    // 查看分账接收方与分账单
	PermProfitShareManage  = "profitshare.manage"  // 管理分账接收方（含查看完整账号）
	PermProfitShareOperate = "profitshare.operate" // 分账单的重试、查询、回退、取消
	PermSubChannelView     = "subchannel.view"     // 查看子通道
	PermSubChannelEdit     = "subchannel.edit"     // 新增 / 编辑 / 审核 / 启停子通道（含密钥参数）
)

// 分账相关的特定业务码（1300 段）。
const (
	CodePSProcessing = 1301 // 分账或分账回退处理中，暂不能执行该操作（稍后重试）
	CodePSReturnFail = 1302 // 分账回退失败
)

// 分账相关的常用错误值。
var (
	ErrPSProcessing = &BizError{Code: CodePSProcessing, Msg: "该订单的分账正在处理中，请稍后再试", HTTPStatus: http.StatusConflict}
	ErrPSReturnFail = &BizError{Code: CodePSReturnFail, Msg: "分账回退失败，暂时无法退款", HTTPStatus: http.StatusUnprocessableEntity}
)

var (
	subChannelStatusNames = map[int]string{SubChannelOff: "已停用", SubChannelOn: "已启用", SubChannelPending: "待审核", SubChannelRejected: "已驳回"}
	psStatusNames         = map[int]string{PSPending: "待分账", PSProcessing: "处理中", PSSuccess: "分账成功", PSFailed: "分账失败", PSCancelled: "已取消", PSReturned: "已回退"}
	psItemStatusNames     = map[int]string{PSItemPending: "待分账", PSItemSuccess: "成功", PSItemFailed: "失败", PSItemCancelled: "已取消"}
	psFinishNames         = map[int]string{PSFinishNone: "无需解冻", PSFinishPending: "待解冻", PSFinishDone: "已解冻", PSFinishFailed: "解冻失败"}
	psReturnStatusNames   = map[int]string{PSReturnProcessing: "处理中", PSReturnSuccess: "成功", PSReturnFailed: "失败"}
	psBearerNames         = map[int]string{PSBearerPlatform: "平台承担", PSBearerMerchant: "商户承担"}
	psOwnerNames          = map[int]string{PSOwnerPlatform: "平台配置", PSOwnerMerchant: "商户配置"}
)

func SubChannelStatusName(v int16) string { return lookup(subChannelStatusNames, v) }
func PSStatusName(v int16) string         { return lookup(psStatusNames, v) }
func PSItemStatusName(v int16) string     { return lookup(psItemStatusNames, v) }
func PSFinishStatusName(v int16) string   { return lookup(psFinishNames, v) }
func PSReturnStatusName(v int16) string   { return lookup(psReturnStatusNames, v) }
func PSBearerName(v int16) string         { return lookup(psBearerNames, v) }
func PSOwnerName(v int16) string          { return lookup(psOwnerNames, v) }

func init() {
	balBizNames[BalProfitShare] = "分账预扣"
	balBizNames[BalProfitShareReturn] = "分账退回"

	RegisterPerms(
		PermDef{PermProfitShareView, "分账", "查看分账接收方与分账单"},
		PermDef{PermProfitShareManage, "分账", "管理分账接收方（含查看完整账号）"},
		PermDef{PermProfitShareOperate, "分账", "分账单重试、查询、回退、取消"},
		PermDef{PermSubChannelView, "通道", "查看子通道"},
		PermDef{PermSubChannelEdit, "通道", "新增/编辑/审核/启停子通道（含密钥参数）"},
	)
}
