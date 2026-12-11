package sysconf

// 核心功能的配置项。扩展功能（短信、分账、消息通知……）请在各自的 registry_<模块>.go 里用 Register 追加，不要改这个文件。

// 配置项 Key（代码里一律引用常量）。
const (
	KeySiteName = "site_name"
	KeySiteURL  = "site_url"

	KeyOrderExpireMinutes   = "order_expire_minutes"
	KeyOrderQueryMinutes    = "order_query_minutes"
	KeyPayMinAmount         = "pay_min_amount"
	KeyPayMaxAmount         = "pay_max_amount"
	KeyRefundFeeType        = "refund_fee_type"
	KeyNotifyMaxAttempts    = "notify_max_attempts"
	KeyNotifyTimeoutSeconds = "notify_timeout_seconds"

	KeySettleOpen      = "settle_open"
	KeySettleMinAmount = "settle_min_amount"
	KeySettleRateBP    = "settle_rate_bp"
	KeySettleFeeMin    = "settle_fee_min"
	KeySettleFeeMax    = "settle_fee_max"
	KeySettleTypes     = "settle_types"

	KeyTransferOpen      = "transfer_open"
	KeyTransferRateBP    = "transfer_rate_bp"
	KeyTransferFeeMin    = "transfer_fee_min"
	KeyTransferMinAmount = "transfer_min_amount"
	KeyTransferMaxAmount = "transfer_max_amount"

	KeyRegOpen           = "reg_open"
	KeyRegInviteRequired = "reg_invite_required"
	KeyRegEmailVerify    = "reg_email_verify"
	KeyRegNeedReview     = "reg_need_review"
	KeyRegDefaultGroup   = "reg_default_group"
	KeyKeyLoginOpen      = "key_login_open"

	KeyBlockedKeywords     = "blocked_keywords"
	KeyBlockedAlert        = "blocked_alert"
	KeyDomainCheck         = "domain_check"
	KeyOrderLimitPerMinute = "order_limit_per_minute"
	KeyBlacklistAutoRefund = "blacklist_auto_refund"

	KeySMTPHost = "smtp_host"
	KeySMTPPort = "smtp_port"
	KeySMTPSSL  = "smtp_ssl"
	KeySMTPUser = "smtp_user"
	KeySMTPPass = "smtp_pass"
	KeySMTPFrom = "smtp_from"

	KeyCleanupUnpaidDays = "cleanup_unpaid_days"
	KeyCleanupNotifyDays = "cleanup_notify_days"
	KeyCleanupLogDays    = "cleanup_log_days"
	KeyCleanupRiskDays   = "cleanup_risk_days"

	KeyTestPayOpen       = "test_pay_open"
	KeyTestPayMerchantID = "test_pay_merchant_id"

	KeyPlatformPrivateKey = "platform_private_key"
	KeyPlatformPublicKey  = "platform_public_key"
)

// 配置分组（设置页的选项卡）。
const (
	GroupSite     = "站点"
	GroupOrder    = "订单与回调"
	GroupSettle   = "结算"
	GroupTransfer = "代付"
	GroupAccount  = "注册与登录"
	GroupRisk     = "风控"
	GroupMail     = "邮件"
	GroupCleanup  = "数据清理"
	GroupTest     = "测试支付"
	GroupInternal = "内部"
)

func init() {
	Register(
		// ---------------------------------------------------------------- 站点
		Def{Key: KeySiteName, Group: GroupSite, Title: "站点名称", Type: TypeString, Default: "GoePay",
			Note: "显示在收银台、商户中心与邮件中"},
		Def{Key: KeySiteURL, Group: GroupSite, Title: "站点地址", Type: TypeString, SuperOnly: true, Validate: validateSiteURL,
			Note: "对外访问的根地址（含 https://，生产环境必须是 https）；留空则使用启动配置 GOEPAY_SITE_URL。支付页、异步通知与邮件里的链接都用它"},

		// ---------------------------------------------------------------- 订单与回调
		Def{Key: KeyOrderExpireMinutes, Group: GroupOrder, Title: "订单有效期（分钟）", Type: TypeInt, Default: "30", Min: i64(1), Max: i64(1440),
			Note: "超过该时间未支付的订单会被自动关闭"},
		Def{Key: KeyOrderQueryMinutes, Group: GroupOrder, Title: "主动查单窗口（分钟）", Type: TypeInt, Default: "10", Min: i64(0), Max: i64(1440),
			Note: "对最近 N 分钟内未支付的订单向上游查单补单；0 表示关闭"},
		Def{Key: KeyPayMinAmount, Group: GroupOrder, Title: "单笔最小金额", Type: TypeAmount, Default: "0.01",
			Note: "全站下限；商户与通道可各自设置更严格的范围"},
		Def{Key: KeyPayMaxAmount, Group: GroupOrder, Title: "单笔最大金额", Type: TypeAmount, Default: "0.00",
			Note: "全站上限；0 表示不限"},
		Def{Key: KeyRefundFeeType, Group: GroupOrder, Title: "全额退款扣款方式", Type: TypeSelect, Default: "0",
			Options: []Option{{"0", "扣除商户实收金额（手续费由平台退回）"}, {"1", "扣除买家实付金额（手续费由商户承担）"}},
			Note:    "部分退款始终按退款金额扣除"},
		Def{Key: KeyNotifyMaxAttempts, Group: GroupOrder, Title: "回调最大尝试次数", Type: TypeInt, Default: "5", Min: i64(1), Max: i64(5),
			Note: "重试间隔依次为：立即、1 分钟、9 分钟、40 分钟、1 小时"},
		Def{Key: KeyNotifyTimeoutSeconds, Group: GroupOrder, Title: "回调超时（秒）", Type: TypeInt, Default: "10", Min: i64(1), Max: i64(30)},

		// ---------------------------------------------------------------- 结算
		Def{Key: KeySettleOpen, Group: GroupSettle, Title: "结算方式", Type: TypeSelect, Default: "0",
			Options: []Option{{"0", "关闭结算"}, {"1", "每日自动结算"}, {"2", "商户手动申请"}, {"3", "自动结算 + 手动申请"}}},
		Def{Key: KeySettleMinAmount, Group: GroupSettle, Title: "最低结算金额", Type: TypeAmount, Default: "10.00"},
		Def{Key: KeySettleRateBP, Group: GroupSettle, Title: "结算手续费率（%）", Type: TypeBP, Default: "0.00"},
		Def{Key: KeySettleFeeMin, Group: GroupSettle, Title: "单笔手续费下限", Type: TypeAmount, Default: "0.00"},
		Def{Key: KeySettleFeeMax, Group: GroupSettle, Title: "单笔手续费上限", Type: TypeAmount, Default: "0.00", Note: "0 表示不封顶"},
		Def{Key: KeySettleTypes, Group: GroupSettle, Title: "允许的收款方式", Type: TypeString, Default: "1,2,4",
			Note: "逗号分隔：1 支付宝、2 微信、3 QQ 钱包、4 银行卡"},

		// ---------------------------------------------------------------- 代付
		Def{Key: KeyTransferOpen, Group: GroupTransfer, Title: "开放商户代付", Type: TypeBool, SuperOnly: true, Default: "0",
			Note: "开启后，已单独授权（代付开关）的商户可通过接口或商户中心发起代付"},
		Def{Key: KeyTransferRateBP, Group: GroupTransfer, Title: "代付手续费率（%）", Type: TypeBP, Default: "0.00"},
		Def{Key: KeyTransferFeeMin, Group: GroupTransfer, Title: "单笔手续费下限", Type: TypeAmount, Default: "0.00"},
		Def{Key: KeyTransferMinAmount, Group: GroupTransfer, Title: "单笔最小金额", Type: TypeAmount, Default: "1.00"},
		Def{Key: KeyTransferMaxAmount, Group: GroupTransfer, Title: "单笔最大金额", Type: TypeAmount, Default: "0.00", Note: "0 表示不限"},

		// ---------------------------------------------------------------- 注册与登录
		Def{Key: KeyRegOpen, Group: GroupAccount, Title: "开放商户注册", Type: TypeBool, Default: "0",
			Note: "关闭时只能由管理员在后台添加商户"},
		Def{Key: KeyRegInviteRequired, Group: GroupAccount, Title: "注册需要邀请码", Type: TypeBool, Default: "0"},
		Def{Key: KeyRegEmailVerify, Group: GroupAccount, Title: "注册需要邮箱验证码", Type: TypeBool, Default: "0", Note: "需先配置邮件服务。从未保存过本项时，配置了邮件服务即视为开启"},
		Def{Key: KeyRegNeedReview, Group: GroupAccount, Title: "新商户需要审核", Type: TypeBool, Default: "0"},
		Def{Key: KeyRegDefaultGroup, Group: GroupAccount, Title: "新商户默认用户组 ID", Type: TypeInt, Default: "0", Min: i64(0)},
		Def{Key: KeyKeyLoginOpen, Group: GroupAccount, Title: "允许商户 ID + 密钥登录", Type: TypeBool, SuperOnly: true, Default: "0",
			Note: "全局开关；开启后仍需商户自己启用密钥登录"},

		// ---------------------------------------------------------------- 风控
		Def{Key: KeyBlockedKeywords, Group: GroupRisk, Title: "商品名违禁词", Type: TypeText,
			Note: "每行一个（也可用 | 分隔）；商品名包含任一关键词时拒绝下单"},
		Def{Key: KeyBlockedAlert, Group: GroupRisk, Title: "违禁词拦截提示", Type: TypeString, Default: "该商品禁止出售"},
		Def{Key: KeyDomainCheck, Group: GroupRisk, Title: "校验授权支付域名", Type: TypeBool, Default: "0",
			Note: "开启后，页面跳转下单的来源域名必须在商户已审核通过的域名列表内"},
		Def{Key: KeyOrderLimitPerMinute, Group: GroupRisk, Title: "同一 IP 每分钟下单上限", Type: TypeInt, Default: "60", Min: i64(0),
			Note: "0 表示不限"},
		Def{Key: KeyBlacklistAutoRefund, Group: GroupRisk, Title: "黑名单买家自动退款", Type: TypeBool, Default: "0",
			Note: "买家账号在黑名单内时，支付成功后拦截商户回调并原路退款"},

		// ---------------------------------------------------------------- 邮件
		Def{Key: KeySMTPHost, Group: GroupMail, Title: "SMTP 服务器", Type: TypeString, SuperOnly: true},
		Def{Key: KeySMTPPort, Group: GroupMail, Title: "SMTP 端口", Type: TypeInt, SuperOnly: true, Default: "465", Min: i64(1), Max: i64(65535)},
		Def{Key: KeySMTPSSL, Group: GroupMail, Title: "使用 SSL/TLS", Type: TypeBool, SuperOnly: true, Default: "1"},
		Def{Key: KeySMTPUser, Group: GroupMail, Title: "SMTP 账号", Type: TypeString, SuperOnly: true},
		Def{Key: KeySMTPPass, Group: GroupMail, Title: "SMTP 密码", Type: TypeString, Secret: true},
		Def{Key: KeySMTPFrom, Group: GroupMail, Title: "发件人地址", Type: TypeString, SuperOnly: true, Note: "留空则使用 SMTP 账号"},

		// ---------------------------------------------------------------- 数据清理
		Def{Key: KeyCleanupUnpaidDays, Group: GroupCleanup, Title: "未支付订单保留天数", Type: TypeInt, Default: "7", Min: i64(1), Max: i64(3650)},
		Def{Key: KeyCleanupNotifyDays, Group: GroupCleanup, Title: "通知记录保留天数", Type: TypeInt, Default: "90", Min: i64(1), Max: i64(3650)},
		Def{Key: KeyCleanupLogDays, Group: GroupCleanup, Title: "操作日志保留天数", Type: TypeInt, SuperOnly: true, Default: "180", Min: i64(90), Max: i64(3650),
			Note: "操作日志是事后追查的依据，至少保留 90 天；此前保存的更小的值按 90 天执行"},
		Def{Key: KeyCleanupRiskDays, Group: GroupCleanup, Title: "风控记录保留天数", Type: TypeInt, Default: "180", Min: i64(1), Max: i64(3650)},

		// ---------------------------------------------------------------- 测试支付
		Def{Key: KeyTestPayOpen, Group: GroupTest, Title: "开放测试支付", Type: TypeBool, SuperOnly: true, Default: "0",
			Note: "开启后首页与商户中心可发起小额测试支付"},
		Def{Key: KeyTestPayMerchantID, Group: GroupTest, Title: "测试支付收款商户 ID", Type: TypeInt, SuperOnly: true, Default: "0", Min: i64(0),
			Note: "测试支付的款项计入该商户；0 表示未配置"},

		// ---------------------------------------------------------------- 内部（不在设置页展示）
		Def{Key: KeyPlatformPrivateKey, Group: GroupInternal, Title: "平台 RSA 私钥", Type: TypeText, Secret: true, Hidden: true},
		Def{Key: KeyPlatformPublicKey, Group: GroupInternal, Title: "平台 RSA 公钥", Type: TypeText, Hidden: true},
	)
}
