package sysconf

// 商户增值模块追加的配置项（service/growth 使用）：站内转账、用户组购买、保证金、邀请返利、实名认证。

const (
	KeyInnerTransferOpen     = "inner_transfer_open"      // 开放站内转账
	KeyInnerTransferMin      = "inner_transfer_min"       // 单笔最小金额
	KeyInnerTransferMax      = "inner_transfer_max"       // 单笔最大金额，0 = 不限
	KeyInnerTransferDayLimit = "inner_transfer_day_limit" // 付款方单日累计上限，0 = 不限
	KeyInnerTransferRateBP   = "inner_transfer_rate_bp"   // 手续费率（付款方承担）

	KeyGroupBuyOpen       = "group_buy_open"        // 开放用户组购买
	KeyGroupBuyMaxPeriods = "group_buy_max_periods" // 单次最多购买的周期数
	KeyGroupSwitchCredit  = "group_switch_credit"   // 更换用户组时折抵原组剩余时长

	KeyDepositOpen            = "deposit_open"             // 启用保证金
	KeyDepositDefaultRequired = "deposit_default_required" // 默认应缴额度（未单独设置的商户）
	KeyDepositOrderRateBP     = "deposit_order_rate_bp"    // 订单收入划入保证金的比例
	KeyDepositRequireSettle   = "deposit_require_settle"   // 未缴足时关闭结算与代付

	KeyInviteOpen        = "invite_open"          // 启用邀请返利
	KeyInviteRateBP      = "invite_rate_bp"       // 订单返利比例
	KeyInviteBase        = "invite_base"          // 返利基数：profit / fee / amount
	KeyInviteCapProfit   = "invite_cap_profit"    // 单笔返利不超过该订单的平台利润
	KeyInviteValidDays   = "invite_valid_days"    // 返利有效期（天），0 = 长期
	KeyInviteCapAmount   = "invite_cap_amount"    // 每个被邀请商户累计返利上限，0 = 不封顶
	KeyInviteSettleDays  = "invite_settle_days"   // 返利入账延迟（天），至少 InviteSettleMinDays
	KeyInviteGroupRateBP = "invite_group_rate_bp" // 被邀请商户购买用户组的返利比例
	KeyInviteCodeQuota   = "invite_code_quota"    // 每个商户可同时持有的未使用邀请码数量，0 = 不允许自行生成

	KeyRealnameOpen          = "realname_open"           // 开放实名认证
	KeyRealnameCorpOpen      = "realname_corp_open"      // 允许企业认证
	KeyRealnameRequirePay    = "realname_require_pay"    // 未实名禁止收款
	KeyRealnameRequireSettle = "realname_require_settle" // 未实名禁止结算与代付
)

// InviteSettleMinDays 是返利入账延迟的下限（天）。返利进了邀请人余额就能结算提走，而订单之后仍可退款，
// 因此不允许「即时入账」：延迟期内的退款直接冲减待入账的返利。升级前保存的 0 在读取时按本值处理。
const InviteSettleMinDays = 1

// 返利基数（invite_base 的取值）。
const (
	InviteBaseProfit = "profit" // 平台利润
	InviteBaseFee    = "fee"    // 平台手续费（买家实付 − 商户实收）
	InviteBaseAmount = "amount" // 订单金额
)

// 商户增值的配置分组。
const (
	GroupInnerTransfer = "站内转账"
	GroupGroupBuy      = "用户组购买"
	GroupDeposit       = "保证金"
	GroupInvite        = "邀请返利"
	GroupRealname      = "实名认证"
)

func init() {
	Register(
		// ---------------------------------------------------------------- 站内转账
		Def{Key: KeyInnerTransferOpen, Group: GroupInnerTransfer, Title: "开放站内转账", Type: TypeBool, SuperOnly: true, Default: "0",
			Note: "开启后商户之间可以用余额互转；转账需二次验证登录密码"},
		Def{Key: KeyInnerTransferMin, Group: GroupInnerTransfer, Title: "单笔最小金额", Type: TypeAmount, Default: "1.00"},
		Def{Key: KeyInnerTransferMax, Group: GroupInnerTransfer, Title: "单笔最大金额", Type: TypeAmount, Default: "0.00", Note: "0 表示不限"},
		Def{Key: KeyInnerTransferDayLimit, Group: GroupInnerTransfer, Title: "单日累计上限", Type: TypeAmount, Default: "0.00",
			Note: "每个付款商户每个自然日（北京时间）转出金额合计的上限；0 表示不限"},
		Def{Key: KeyInnerTransferRateBP, Group: GroupInnerTransfer, Title: "手续费率（%）", Type: TypeBP, Default: "0.00",
			Note: "按转账金额计算，由付款方在转账金额之外另付；0 表示免费"},

		// ---------------------------------------------------------------- 用户组购买
		Def{Key: KeyGroupBuyOpen, Group: GroupGroupBuy, Title: "开放用户组购买", Type: TypeBool, Default: "0",
			Note: "开启后商户可以用余额购买、续费、更换已设为「可购买」的用户组"},
		Def{Key: KeyGroupBuyMaxPeriods, Group: GroupGroupBuy, Title: "单次最多购买周期数", Type: TypeInt, Default: "12", Min: i64(1), Max: i64(120)},
		Def{Key: KeyGroupSwitchCredit, Group: GroupGroupBuy, Title: "更换用户组时折抵剩余时长", Type: TypeBool, Default: "1",
			Note: "开启：按原组最近一次购买的单价与剩余时长折算金额，抵扣新组价格（不找零）；关闭：原组剩余时长直接作废"},

		// ---------------------------------------------------------------- 保证金
		Def{Key: KeyDepositOpen, Group: GroupDeposit, Title: "启用保证金", Type: TypeBool, Default: "0",
			Note: "关闭时不再从订单收入划转，商户也不能主动缴纳；已缴的保证金与后台操作不受影响"},
		Def{Key: KeyDepositDefaultRequired, Group: GroupDeposit, Title: "默认应缴额度", Type: TypeAmount, Default: "0.00",
			Note: "未单独设置额度的商户按此额度缴纳；0 表示默认不需要保证金"},
		Def{Key: KeyDepositOrderRateBP, Group: GroupDeposit, Title: "订单收入划转比例（%）", Type: TypeBP, Default: "10.00",
			Note: "保证金未缴足时，每笔订单收入按此比例划入保证金，直到缴足；0 表示不自动划转（只能主动缴纳）"},
		Def{Key: KeyDepositRequireSettle, Group: GroupDeposit, Title: "未缴足时关闭结算与代付", Type: TypeBool, Default: "0",
			Note: "开启后，保证金未缴足的商户的结算与代付开关会被系统自动关闭，缴足后自动恢复（约 1 分钟内生效）"},

		// ---------------------------------------------------------------- 邀请返利
		Def{Key: KeyInviteOpen, Group: GroupInvite, Title: "启用邀请返利", Type: TypeBool, SuperOnly: true, Default: "0",
			Note: "关闭时仍会记录邀请关系，但不产生新的返利"},
		Def{Key: KeyInviteRateBP, Group: GroupInvite, Title: "订单返利比例（%）", Type: TypeBP, SuperOnly: true, Default: "0.00",
			Note: "被邀请商户的订单入账后，按「返利基数 × 比例」给邀请人记返利"},
		Def{Key: KeyInviteBase, Group: GroupInvite, Title: "返利基数", Type: TypeSelect, SuperOnly: true, Default: InviteBaseProfit,
			Options: []Option{{InviteBaseProfit, "平台利润"}, {InviteBaseFee, "平台手续费（买家实付 − 商户实收）"}, {InviteBaseAmount, "订单金额"}}},
		Def{Key: KeyInviteCapProfit, Group: GroupInvite, Title: "单笔返利不超过平台利润", Type: TypeBool, SuperOnly: true, Default: "1",
			Note: "开启后，单笔返利最多等于该订单的平台利润，利润不为正的订单不返利"},
		Def{Key: KeyInviteValidDays, Group: GroupInvite, Title: "返利有效期（天）", Type: TypeInt, Default: "0", Min: i64(0), Max: i64(36500),
			Note: "从建立邀请关系起算，超过后该商户的订单不再返利；0 表示长期有效"},
		Def{Key: KeyInviteCapAmount, Group: GroupInvite, Title: "单个被邀请商户累计返利上限", Type: TypeAmount, SuperOnly: true, Default: "0.00", Note: "0 表示不封顶"},
		Def{Key: KeyInviteSettleDays, Group: GroupInvite, Title: "返利入账延迟（天）", Type: TypeInt, Default: "7", Min: i64(InviteSettleMinDays), Max: i64(365),
			Note: "返利先记为「待入账」，到期后才计入邀请人余额；期间订单退款的部分直接扣减。至少 1 天，建议不短于订单的常见退款周期：" +
				"入账后才发生的退款只能从邀请人余额扣回，余额不足的部分会成为欠款并记风控事件"},
		Def{Key: KeyInviteGroupRateBP, Group: GroupInvite, Title: "用户组购买返利比例（%）", Type: TypeBP, SuperOnly: true, Default: "0.00",
			Note: "被邀请商户用余额购买用户组时，按实付金额给邀请人返利；0 表示不返"},
		Def{Key: KeyInviteCodeQuota, Group: GroupInvite, Title: "商户可持有的邀请码数量", Type: TypeInt, Default: "0", Min: i64(0), Max: i64(100),
			Note: "「注册需要邀请码」开启时，商户可自行生成的未使用邀请码上限；0 表示只能由后台发放"},

		// ---------------------------------------------------------------- 实名认证
		Def{Key: KeyRealnameOpen, Group: GroupRealname, Title: "开放实名认证", Type: TypeBool, Default: "0",
			Note: "开启后商户可以提交实名资料，由后台人工审核"},
		Def{Key: KeyRealnameCorpOpen, Group: GroupRealname, Title: "允许企业认证", Type: TypeBool, Default: "1"},
		Def{Key: KeyRealnameRequirePay, Group: GroupRealname, Title: "未实名禁止收款", Type: TypeBool, Default: "0",
			Note: "开启后，未通过实名的商户的收款开关会被系统自动关闭，通过后自动恢复（约 1 分钟内生效）"},
		Def{Key: KeyRealnameRequireSettle, Group: GroupRealname, Title: "未实名禁止结算与代付", Type: TypeBool, Default: "0",
			Note: "开启后，未通过实名的商户的结算与代付开关会被系统自动关闭，通过后自动恢复"},
	)
}
