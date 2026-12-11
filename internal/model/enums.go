package model

// ---------------------------------------------------------------- 通用

// 通用开关状态（pay_types / channels / channel_rolls / wx_accounts / announcements / admin_users）。
const (
	StatusOff = 0 // 关闭 / 禁用
	StatusOn  = 1 // 开启 / 正常
)

// 审计日志的操作者类型（audit_logs.actor_type）。
const (
	ActorSystem   = 0
	ActorAdmin    = 1
	ActorMerchant = 2
)

// ---------------------------------------------------------------- 支付方式 / 通道

// 支付方式适用设备（pay_types.device）。
const (
	PayDeviceAll    = 0
	PayDevicePC     = 1
	PayDeviceMobile = 2
)

// 公众号 / 小程序（wx_accounts.kind）。
const (
	WxKindMP   = 0 // 公众号
	WxKindMini = 1 // 小程序
)

// 通道资金模式（channels.mode / orders.channel_mode）。
const (
	ChannelModePlatform = 0 // 平台代收：支付成功后入商户余额
	ChannelModeDirect   = 1 // 商户直清：仅从余额扣服务费
)

// 轮询组类型（channel_rolls.kind）。
const (
	RollSequential = 0 // 顺序轮询
	RollWeighted   = 1 // 权重随机
)

// 商户组支付规则（group_pay_rules.mode）。
const (
	RuleOff     = 0 // 关闭该支付方式
	RuleAuto    = 1 // 自动：随机可用通道
	RuleChannel = 2 // 指定通道
	RuleRoll    = 3 // 指定轮询组
)

// ---------------------------------------------------------------- 商户

// 商户状态（merchants.status）。
const (
	MerchantBanned  = 0
	MerchantNormal  = 1
	MerchantPending = 2 // 待审核
)

// 签名密钥类型（merchants.key_type）。
const (
	KeyTypeAny     = 0 // 允许 MD5 与 RSA
	KeyTypeRSAOnly = 1 // 仅 RSA
)

// 手续费承担方（merchants.fee_mode / 下单参数 fee_mode）。
const (
	FeeModeMerchant = 0 // 商户承担
	FeeModeBuyer    = 1 // 买家承担（加价）
)

// 结算收款方式（merchants.settle_type / settlements.settle_type）。
const (
	SettleAlipay = 1
	SettleWxpay  = 2
	SettleQQ     = 3
	SettleBank   = 4
)

// 授权域名状态（merchant_domains.status）。
const (
	DomainPending  = 0
	DomainApproved = 1
	DomainRejected = 2
)

// 邀请码状态（invite_codes.status）。
const (
	InviteUnused = 0
	InviteUsed   = 1
)

// ---------------------------------------------------------------- 订单 / 退款 / 回调

// 订单状态（orders.status）。关闭用 closed_at 表达，对外仍是未支付。
const (
	OrderUnpaid   = 0
	OrderPaid     = 1
	OrderRefunded = 2 // 已退款（含部分退款，看 refunded）
	OrderFrozen   = 3
)

// 订单业务类型（orders.biz_type）。
const (
	BizAPI      = 0 // 商户 API 订单
	BizRecharge = 2 // 余额充值
	BizQRCode   = 3 // 收款码
	BizTest     = 9 // 测试支付
)

// 下单接口版本（orders.sign_version），决定回调签名方式。
const (
	SignV1 = 0 // MD5
	SignV2 = 1 // RSA
)

// 退款状态（refunds.status）。
const (
	RefundProcessing = 0
	RefundSuccess    = 1
	RefundFailed     = 2
)

// 退款来源（refunds.source）。
const (
	RefundSourceAPI      = 0
	RefundSourceMerchant = 1 // 商户后台
	RefundSourceAdmin    = 2 // 管理后台
	RefundSourceSystem   = 3 // 系统（如黑名单自动退款）
)

// 回调任务状态（notify_tasks.status）。
const (
	NotifyPending   = 0
	NotifySuccess   = 1
	NotifyAbandoned = 2
)

// ---------------------------------------------------------------- 资金

// 余额流水方向（balance_records.direction）。
const (
	DirIncome  = 1
	DirExpense = 2
)

// 余额流水业务类型（balance_records.biz_type）。
const (
	BalOrderIncome     = "order_income"      // 订单收入
	BalOrderFee        = "order_fee"         // 订单服务费（直清通道）
	BalRefund          = "refund"            // 订单退款
	BalRefundFeeReturn = "refund_fee_return" // 退款失败退回 / 服务费退回
	BalSettle          = "settle"            // 结算
	BalSettleReturn    = "settle_return"     // 结算驳回退回
	BalTransfer        = "transfer"          // 代付
	BalTransferReturn  = "transfer_return"   // 代付失败退回
	BalRecharge        = "recharge"          // 余额充值
	BalAdjust          = "adjust"            // 后台调账
)

// 结算单状态（settlements.status）。
const (
	SettlePending    = 0 // 待结算
	SettleDone       = 1 // 已完成
	SettleProcessing = 2 // 处理中（打款中）
	SettleRejected   = 3 // 已驳回（退回余额）
)

// 结算批次状态（settle_batches.status）。
const (
	BatchOpen = 0
	BatchDone = 1
)

// 代付状态（transfers.status）。
const (
	TransferProcessing = 0
	TransferSuccess    = 1
	TransferFailed     = 2
)

// 代付来源（transfers.source）。
const (
	TransferSourceAPI      = 0
	TransferSourceMerchant = 1
	TransferSourceAdmin    = 2
	TransferSourceSettle   = 3 // 结算打款
)

// ---------------------------------------------------------------- 风控 / 投诉 / 任务

// 黑名单类型（blacklist.kind）。
const (
	BlackBuyer = 0 // 支付账号
	BlackIP    = 1
)

// 风控事件类型（risk_events.kind）。
const (
	RiskKeyword        = "keyword"
	RiskBlacklist      = "blacklist"
	RiskDomain         = "domain"
	RiskRateLimit      = "rate_limit"
	RiskNotifyFail     = "notify_fail"
	RiskAmountMismatch = "amount_mismatch"
)

// 投诉状态（complaints.status）。
const (
	ComplaintPending    = 0
	ComplaintProcessing = 1
	ComplaintDone       = 2
)

// 投诉回复作者类型（complaint_replies.author_type）。
const (
	AuthorSystem   = 0
	AuthorAdmin    = 1
	AuthorMerchant = 2
	AuthorUser     = 3
)

// 任务最近一次运行结果（jobs.last_status）。
const (
	JobNeverRun = 0
	JobSuccess  = 1
	JobFailed   = 2
)

// ---------------------------------------------------------------- 中文名

func lookup(m map[int]string, v int16) string {
	if s, ok := m[int(v)]; ok {
		return s
	}
	return "未知"
}

var (
	orderStatusNames    = map[int]string{OrderUnpaid: "未支付", OrderPaid: "已支付", OrderRefunded: "已退款", OrderFrozen: "已冻结"}
	bizTypeNames        = map[int]string{BizAPI: "API订单", BizRecharge: "余额充值", BizQRCode: "收款码", BizTest: "测试支付"}
	refundStatusNames   = map[int]string{RefundProcessing: "处理中", RefundSuccess: "退款成功", RefundFailed: "退款失败"}
	refundSourceNames   = map[int]string{RefundSourceAPI: "API", RefundSourceMerchant: "商户后台", RefundSourceAdmin: "管理后台", RefundSourceSystem: "系统"}
	notifyStatusNames   = map[int]string{NotifyPending: "待投递", NotifySuccess: "成功", NotifyAbandoned: "已放弃"}
	merchantStatusNames = map[int]string{MerchantBanned: "已封禁", MerchantNormal: "正常", MerchantPending: "待审核"}
	settleTypeNames     = map[int]string{SettleAlipay: "支付宝", SettleWxpay: "微信", SettleQQ: "QQ钱包", SettleBank: "银行卡"}
	settleStatusNames   = map[int]string{SettlePending: "待结算", SettleDone: "已完成", SettleProcessing: "处理中", SettleRejected: "已驳回"}
	transferStatusNames = map[int]string{TransferProcessing: "处理中", TransferSuccess: "成功", TransferFailed: "失败"}
	transferSourceNames = map[int]string{TransferSourceAPI: "API", TransferSourceMerchant: "商户后台", TransferSourceAdmin: "管理后台", TransferSourceSettle: "结算打款"}
	complaintNames      = map[int]string{ComplaintPending: "待处理", ComplaintProcessing: "处理中", ComplaintDone: "已完成"}
	domainStatusNames   = map[int]string{DomainPending: "待审核", DomainApproved: "已通过", DomainRejected: "已拒绝"}
	channelModeNames    = map[int]string{ChannelModePlatform: "平台代收", ChannelModeDirect: "商户直清"}
	ruleModeNames       = map[int]string{RuleOff: "关闭", RuleAuto: "自动", RuleChannel: "指定通道", RuleRoll: "轮询组"}
	rollKindNames       = map[int]string{RollSequential: "顺序轮询", RollWeighted: "权重随机"}
	feeModeNames        = map[int]string{FeeModeMerchant: "商户承担", FeeModeBuyer: "买家承担"}
	directionNames      = map[int]string{DirIncome: "收入", DirExpense: "支出"}
	blackKindNames      = map[int]string{BlackBuyer: "支付账号", BlackIP: "IP地址"}
	jobStatusNames      = map[int]string{JobNeverRun: "未运行", JobSuccess: "成功", JobFailed: "失败"}
	actorNames          = map[int]string{ActorSystem: "系统", ActorAdmin: "管理员", ActorMerchant: "商户"}
	balBizNames         = map[string]string{
		BalOrderIncome: "订单收入", BalOrderFee: "订单服务费", BalRefund: "订单退款", BalRefundFeeReturn: "退款退回",
		BalSettle: "余额结算", BalSettleReturn: "结算退回", BalTransfer: "代付转账", BalTransferReturn: "代付退回",
		BalRecharge: "余额充值", BalAdjust: "后台调账",
	}
)

func OrderStatusName(v int16) string     { return lookup(orderStatusNames, v) }
func BizTypeName(v int16) string         { return lookup(bizTypeNames, v) }
func RefundStatusName(v int16) string    { return lookup(refundStatusNames, v) }
func RefundSourceName(v int16) string    { return lookup(refundSourceNames, v) }
func NotifyStatusName(v int16) string    { return lookup(notifyStatusNames, v) }
func MerchantStatusName(v int16) string  { return lookup(merchantStatusNames, v) }
func SettleTypeName(v int16) string      { return lookup(settleTypeNames, v) }
func SettleStatusName(v int16) string    { return lookup(settleStatusNames, v) }
func TransferStatusName(v int16) string  { return lookup(transferStatusNames, v) }
func TransferSourceName(v int16) string  { return lookup(transferSourceNames, v) }
func ComplaintStatusName(v int16) string { return lookup(complaintNames, v) }
func DomainStatusName(v int16) string    { return lookup(domainStatusNames, v) }
func ChannelModeName(v int16) string     { return lookup(channelModeNames, v) }
func RuleModeName(v int16) string        { return lookup(ruleModeNames, v) }
func RollKindName(v int16) string        { return lookup(rollKindNames, v) }
func FeeModeName(v int16) string         { return lookup(feeModeNames, v) }
func DirectionName(v int16) string       { return lookup(directionNames, v) }
func BlackKindName(v int16) string       { return lookup(blackKindNames, v) }
func JobStatusName(v int16) string       { return lookup(jobStatusNames, v) }
func ActorTypeName(v int16) string       { return lookup(actorNames, v) }

// BalanceBizName 返回余额流水业务类型的中文名。
func BalanceBizName(biz string) string {
	if s, ok := balBizNames[biz]; ok {
		return s
	}
	return biz
}

// ValidSettleType 判断结算方式取值是否合法。
func ValidSettleType(v int16) bool { return v >= SettleAlipay && v <= SettleBank }
