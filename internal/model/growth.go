package model

import (
	"net/http"
	"time"

	"github.com/nodeloc/goepay/internal/money"
)

// 商户增值（站内转账、用户组购买、保证金、邀请返利、实名认证）的结构体、枚举、权限点与错误码。
// 追加式：不改动既有定义。

// ---------------------------------------------------------------- 余额流水类型

// 余额流水业务类型（balance_records.biz_type）补充。
const (
	BalInnerTransferOut = "inner_transfer_out" // 站内转账转出（trade_no = 转账单号）
	BalInnerTransferFee = "inner_transfer_fee" // 站内转账手续费
	BalInnerTransferIn  = "inner_transfer_in"  // 站内转账转入
	BalGroupBuy         = "group_buy"          // 购买 / 续费 / 更换用户组（trade_no = 购买单号）
	BalDepositIn        = "deposit_in"         // 余额划入保证金（订单收入划转 / 主动缴纳）
	BalDepositOut       = "deposit_out"        // 保证金转回余额（后台退还 / 抵扣欠款）
	BalInviteRebate     = "invite_rebate"      // 邀请返利入账
	BalInviteReverse    = "invite_reverse"     // 邀请返利冲回（被邀请商户的订单退款）
)

func init() {
	balBizNames[BalInnerTransferOut] = "站内转账转出"
	balBizNames[BalInnerTransferFee] = "站内转账手续费"
	balBizNames[BalInnerTransferIn] = "站内转账转入"
	balBizNames[BalGroupBuy] = "购买用户组"
	balBizNames[BalDepositIn] = "划入保证金"
	balBizNames[BalDepositOut] = "保证金转回"
	balBizNames[BalInviteRebate] = "邀请返利"
	balBizNames[BalInviteReverse] = "邀请返利冲回"
}

// ---------------------------------------------------------------- 权限点

const (
	PermInnerTransferView = "inner_transfer.view" // 查看站内转账记录
	PermDepositView       = "deposit.view"        // 查看保证金账户与流水
	PermDepositOperate    = "deposit.operate"     // 设置应缴额度、退还、抵扣、扣罚保证金
	PermInviteView        = "invite.view"         // 查看邀请关系与返利明细
	PermInviteEdit        = "invite.edit"         // 调整邀请关系、取消未入账返利
	PermRealnameView      = "realname.view"       // 查看实名申请（证件号遮挡）
	PermRealnameReview    = "realname.review"     // 审核实名申请、查看完整证件号、撤销 / 豁免实名
)

func init() {
	RegisterPerms(
		PermDef{PermInnerTransferView, "商户增值", "查看站内转账记录"},
		PermDef{PermDepositView, "商户增值", "查看保证金账户与流水"},
		PermDef{PermDepositOperate, "商户增值", "设置应缴保证金、退还、抵扣欠款、扣罚"},
		PermDef{PermInviteView, "商户增值", "查看邀请关系与返利明细"},
		PermDef{PermInviteEdit, "商户增值", "调整邀请关系、取消未入账的返利"},
		PermDef{PermRealnameView, "商户增值", "查看实名认证申请（证件号遮挡）"},
		PermDef{PermRealnameReview, "商户增值", "审核实名认证、查看完整证件号、撤销或豁免实名"},
	)
}

// ---------------------------------------------------------------- 错误码（1400 段）

const (
	CodeFeatureClosed  = 1401 // 功能未开放
	CodeLimitExceeded  = 1402 // 超出单笔 / 日累计限额
	CodeRequestReplay  = 1403 // 幂等键已被另一笔不同的请求使用
	CodeRealnameNeeded = 1404 // 需要先完成实名认证
)

var (
	ErrFeatureClosed  = &BizError{Code: CodeFeatureClosed, Msg: "该功能暂未开放", HTTPStatus: http.StatusUnprocessableEntity}
	ErrLimitExceeded  = &BizError{Code: CodeLimitExceeded, Msg: "超出限额", HTTPStatus: http.StatusUnprocessableEntity}
	ErrRequestReplay  = &BizError{Code: CodeRequestReplay, Msg: "请求编号已被使用，请刷新页面后重试", HTTPStatus: http.StatusConflict}
	ErrRealnameNeeded = &BizError{Code: CodeRealnameNeeded, Msg: "请先完成实名认证", HTTPStatus: http.StatusUnprocessableEntity}
)

// ---------------------------------------------------------------- 站内转账

// InnerTransfer 对应 inner_transfers。
type InnerTransfer struct {
	TransferNo string       `db:"transfer_no" json:"transfer_no"`
	FromID     int64        `db:"from_id" json:"from_id"`
	ToID       int64        `db:"to_id" json:"to_id"`
	Amount     money.Amount `db:"amount" json:"amount"`
	Fee        money.Amount `db:"fee" json:"fee"`
	RequestID  string       `db:"request_id" json:"request_id"`
	Remark     string       `db:"remark" json:"remark"`
	ClientIP   string       `db:"client_ip" json:"client_ip"`
	TradeDate  Date         `db:"trade_date" json:"trade_date"`
	CreatedAt  time.Time    `db:"created_at" json:"created_at"`
}

// ---------------------------------------------------------------- 用户组购买

// GroupPlan 对应 group_plans：商户组的售卖配置。
type GroupPlan struct {
	GroupID      int64        `db:"group_id" json:"group_id"`
	Buyable      bool         `db:"buyable" json:"buyable"`
	Price        money.Amount `db:"price" json:"price"`
	DurationDays int          `db:"duration_days" json:"duration_days"` // 0 = 永久
	Sort         int          `db:"sort" json:"sort"`
	Description  string       `db:"description" json:"description"`
	UpdatedAt    time.Time    `db:"updated_at" json:"updated_at"`
}

// GroupTerm 对应 merchant_group_terms：商户买来的用户组及其到期时间。
type GroupTerm struct {
	MerchantID      int64        `db:"merchant_id" json:"merchant_id"`
	GroupID         int64        `db:"group_id" json:"group_id"`
	FallbackGroupID int64        `db:"fallback_group_id" json:"fallback_group_id"`
	UnitPrice       money.Amount `db:"unit_price" json:"unit_price"`
	UnitDays        int          `db:"unit_days" json:"unit_days"`
	StartedAt       time.Time    `db:"started_at" json:"started_at"`
	ExpireAt        *time.Time   `db:"expire_at" json:"expire_at"` // nil = 永久
	UpdatedAt       time.Time    `db:"updated_at" json:"updated_at"`
	// PaidValue 是 ValueAt 时剩余时长所值的金额，随时间线性减少到 ExpireAt 为 0；
	// nil = 迁移 0019 之前的记录，按 UnitPrice / UnitDays 折算。
	PaidValue *money.Amount `db:"paid_value" json:"paid_value"`
	ValueAt   *time.Time    `db:"value_at" json:"value_at"`
}

// 用户组购买记录类型（group_orders.kind）。
const (
	GroupOrderBuy    = 1 // 购买
	GroupOrderRenew  = 2 // 续费
	GroupOrderSwitch = 3 // 更换（升级 / 降级）
	GroupOrderExpire = 4 // 到期回落
)

// GroupOrder 对应 group_orders。
type GroupOrder struct {
	OrderNo      string       `db:"order_no" json:"order_no"`
	MerchantID   int64        `db:"merchant_id" json:"merchant_id"`
	Kind         int16        `db:"kind" json:"kind"`
	GroupID      int64        `db:"group_id" json:"group_id"`
	GroupName    string       `db:"group_name" json:"group_name"`
	FromGroupID  int64        `db:"from_group_id" json:"from_group_id"`
	Periods      int          `db:"periods" json:"periods"`
	UnitPrice    money.Amount `db:"unit_price" json:"unit_price"`
	DurationDays int          `db:"duration_days" json:"duration_days"`
	Credit       money.Amount `db:"credit" json:"credit"`
	Amount       money.Amount `db:"amount" json:"amount"`
	ExpireBefore *time.Time   `db:"expire_before" json:"expire_before"`
	ExpireAfter  *time.Time   `db:"expire_after" json:"expire_after"`
	RequestID    string       `db:"request_id" json:"request_id"`
	CreatedAt    time.Time    `db:"created_at" json:"created_at"`
}

// ---------------------------------------------------------------- 保证金

// 保证金流水类型（deposit_records.biz_type）。
const (
	DepOrderHold = "order_hold" // 订单收入按比例划入
	DepPayIn     = "pay_in"     // 商户从余额主动缴纳
	DepRefund    = "refund"     // 后台退还到余额
	DepOffset    = "offset"     // 后台用保证金抵扣余额欠款
	DepPenalty   = "penalty"    // 后台扣罚（归平台）
)

// MerchantDeposit 对应 merchant_deposits。
type MerchantDeposit struct {
	MerchantID int64         `db:"merchant_id" json:"merchant_id"`
	Required   *money.Amount `db:"required" json:"required"` // nil = 使用系统默认额度
	Balance    money.Amount  `db:"balance" json:"balance"`
	UpdatedAt  time.Time     `db:"updated_at" json:"updated_at"`
}

// DepositRecord 对应 deposit_records。
type DepositRecord struct {
	ID            int64        `db:"id" json:"id"`
	MerchantID    int64        `db:"merchant_id" json:"merchant_id"`
	Direction     int16        `db:"direction" json:"direction"`
	Amount        money.Amount `db:"amount" json:"amount"`
	BalanceBefore money.Amount `db:"balance_before" json:"balance_before"`
	BalanceAfter  money.Amount `db:"balance_after" json:"balance_after"`
	BizType       string       `db:"biz_type" json:"biz_type"`
	TradeNo       string       `db:"trade_no" json:"trade_no"`
	RequestID     string       `db:"request_id" json:"-"`
	Remark        string       `db:"remark" json:"remark"`
	Operator      string       `db:"operator" json:"operator"`
	CreatedAt     time.Time    `db:"created_at" json:"created_at"`
}

var depositBizNames = map[string]string{
	DepOrderHold: "订单收入划入", DepPayIn: "主动缴纳", DepRefund: "退还到余额", DepOffset: "抵扣欠款", DepPenalty: "扣罚",
}

// DepositBizName 返回保证金流水类型的中文名。
func DepositBizName(biz string) string {
	if s, ok := depositBizNames[biz]; ok {
		return s
	}
	return biz
}

// ---------------------------------------------------------------- 邀请返利

// 邀请关系来源（invite_relations.source）。
const (
	InviteSourceLegacy = 0 // 历史数据（导入）
	InviteSourceLink   = 1 // 邀请链接（推广码）
	InviteSourceCode   = 2 // 一次性邀请码
	InviteSourceAdmin  = 3 // 后台指定
)

// 返利类型（invite_rebates.kind）。
const (
	RebateOrder = 1 // 订单返利
	RebateGroup = 2 // 用户组购买返利
)

// 返利状态（invite_rebates.status）。
const (
	RebatePending  = 0 // 待入账
	RebateSettled  = 1 // 已入账
	RebateCanceled = 2 // 已取消（入账前订单已全额退款，或被后台取消）
)

// ReferralCode 对应 referral_codes。
type ReferralCode struct {
	MerchantID int64     `db:"merchant_id" json:"merchant_id"`
	Code       string    `db:"code" json:"code"`
	CreatedAt  time.Time `db:"created_at" json:"created_at"`
}

// InviteRelation 对应 invite_relations。
type InviteRelation struct {
	InviteeID   int64        `db:"invitee_id" json:"invitee_id"`
	InviterID   int64        `db:"inviter_id" json:"inviter_id"`
	Source      int16        `db:"source" json:"source"`
	BoundAt     time.Time    `db:"bound_at" json:"bound_at"`
	RebateTotal money.Amount `db:"rebate_total" json:"rebate_total"`
}

// InviteRebate 对应 invite_rebates。
type InviteRebate struct {
	ID              int64        `db:"id" json:"id"`
	InviterID       int64        `db:"inviter_id" json:"inviter_id"`
	InviteeID       int64        `db:"invitee_id" json:"invitee_id"`
	Kind            int16        `db:"kind" json:"kind"`
	TradeNo         string       `db:"trade_no" json:"trade_no"`
	OrderAmount     money.Amount `db:"order_amount" json:"order_amount"`
	BaseAmount      money.Amount `db:"base_amount" json:"base_amount"`
	RateBP          money.BP     `db:"rate_bp" json:"rate_bp"`
	Amount          money.Amount `db:"amount" json:"amount"`
	RefundedBase    money.Amount `db:"refunded_base" json:"refunded_base"`
	Reversed        money.Amount `db:"reversed" json:"reversed"`
	ReversedApplied money.Amount `db:"reversed_applied" json:"reversed_applied"`
	Status          int16        `db:"status" json:"status"`
	SettleAt        time.Time    `db:"settle_at" json:"settle_at"`
	SettledAt       *time.Time   `db:"settled_at" json:"settled_at"`
	Remark          string       `db:"remark" json:"remark"`
	CreatedAt       time.Time    `db:"created_at" json:"created_at"`
	// DebtAt（迁移 0015）非空表示已入账的返利在订单退款后没能从邀请人余额全部扣回：邀请人余额不足，
	// 欠款为 Debt()，记录的是首次发现的时间。欠款扣清后清空。
	DebtAt *time.Time `db:"debt_at" json:"debt_at"`
}

// Net 返回返利净额（返利金额 − 应冲回金额）。
func (r *InviteRebate) Net() money.Amount { return r.Amount - r.Reversed }

// Debt 返回已入账返利上尚未从邀请人余额扣回的冲回金额（未入账的返利没有欠款，冲回在入账时直接少记）。
func (r *InviteRebate) Debt() money.Amount {
	if r.Status != RebateSettled {
		return 0
	}
	return max(r.Reversed-r.ReversedApplied, 0)
}

// RiskRebateDebt 是风控事件类型（risk_events.kind）的补充：邀请返利冲回时邀请人余额不足，欠款待追回。
const RiskRebateDebt = "rebate_debt"

// ---------------------------------------------------------------- 实名认证

// 实名类型（realname_applications.kind）。
const (
	RealnamePersonal = 1 // 个人
	RealnameCorp     = 2 // 企业
	RealnameExempt   = 9 // 后台豁免
)

// 证件类型（realname_applications.id_type）。
const (
	IDTypeResident = 1 // 居民身份证
	IDTypePassport = 2 // 护照
	IDTypeOther    = 3 // 其它证件
)

// 实名申请状态（realname_applications.status）。
const (
	RealnamePending   = 0 // 待审核
	RealnameApproved  = 1 // 已通过
	RealnameRejected  = 2 // 已驳回
	RealnameWithdrawn = 3 // 商户已撤回
	RealnameRevoked   = 4 // 已失效（被新的认证替代或被后台撤销）
)

// RealnameApplication 对应 realname_applications。IDNo / CorpNo 是密文。
type RealnameApplication struct {
	ID         int64      `db:"id" json:"id"`
	MerchantID int64      `db:"merchant_id" json:"merchant_id"`
	Kind       int16      `db:"kind" json:"kind"`
	Name       string     `db:"name" json:"name"`
	IDType     int16      `db:"id_type" json:"id_type"`
	IDNo       string     `db:"id_no" json:"-"` // 密文
	IDNoMask   string     `db:"id_no_mask" json:"id_no_mask"`
	IDNoHash   string     `db:"id_no_hash" json:"-"`
	CorpName   string     `db:"corp_name" json:"corp_name"`
	CorpNo     string     `db:"corp_no" json:"-"` // 密文
	CorpNoMask string     `db:"corp_no_mask" json:"corp_no_mask"`
	CorpNoHash string     `db:"corp_no_hash" json:"-"`
	Status     int16      `db:"status" json:"status"`
	Reason     string     `db:"reason" json:"reason"`
	Reviewer   string     `db:"reviewer" json:"reviewer"`
	ReviewedAt *time.Time `db:"reviewed_at" json:"reviewed_at"`
	CreatedAt  time.Time  `db:"created_at" json:"created_at"`
}

// ---------------------------------------------------------------- 功能门禁

// 门禁类型（merchant_gates.kind）。
const (
	GatePay      = 1 // 收款（merchants.pay_status）
	GateSettle   = 2 // 结算（merchants.settle_status）
	GateTransfer = 3 // 代付（merchants.transfer_enabled）
)

// 门禁原因（merchant_gates.reason 中以逗号连接）。
const (
	GateReasonRealname = "realname"
	GateReasonDeposit  = "deposit"
)

// MerchantGate 对应 merchant_gates。
type MerchantGate struct {
	MerchantID int64     `db:"merchant_id" json:"merchant_id"`
	Kind       int16     `db:"kind" json:"kind"`
	Reason     string    `db:"reason" json:"reason"`
	CreatedAt  time.Time `db:"created_at" json:"created_at"`
}

// ---------------------------------------------------------------- 中文名

var (
	groupOrderKindNames = map[int]string{GroupOrderBuy: "购买", GroupOrderRenew: "续费", GroupOrderSwitch: "更换", GroupOrderExpire: "到期回落"}
	rebateStatusNames   = map[int]string{RebatePending: "待入账", RebateSettled: "已入账", RebateCanceled: "已取消"}
	rebateKindNames     = map[int]string{RebateOrder: "订单返利", RebateGroup: "用户组购买返利"}
	realnameStatusNames = map[int]string{RealnamePending: "待审核", RealnameApproved: "已通过", RealnameRejected: "已驳回", RealnameWithdrawn: "已撤回", RealnameRevoked: "已失效"}
	realnameKindNames   = map[int]string{RealnamePersonal: "个人", RealnameCorp: "企业", RealnameExempt: "后台豁免"}
	inviteSourceNames   = map[int]string{InviteSourceLegacy: "历史数据", InviteSourceLink: "邀请链接", InviteSourceCode: "邀请码", InviteSourceAdmin: "后台指定"}
	idTypeNames         = map[int]string{IDTypeResident: "居民身份证", IDTypePassport: "护照", IDTypeOther: "其它证件"}
	gateKindNames       = map[int]string{GatePay: "收款", GateSettle: "结算", GateTransfer: "代付"}
)

func GroupOrderKindName(v int16) string { return lookup(groupOrderKindNames, v) }
func RebateStatusName(v int16) string   { return lookup(rebateStatusNames, v) }
func RebateKindName(v int16) string     { return lookup(rebateKindNames, v) }
func RealnameStatusName(v int16) string { return lookup(realnameStatusNames, v) }
func RealnameKindName(v int16) string   { return lookup(realnameKindNames, v) }
func InviteSourceName(v int16) string   { return lookup(inviteSourceNames, v) }
func IDTypeName(v int16) string         { return lookup(idTypeNames, v) }
func GateKindName(v int16) string       { return lookup(gateKindNames, v) }
