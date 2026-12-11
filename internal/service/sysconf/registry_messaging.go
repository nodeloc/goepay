package sysconf

// 账户与触达的配置项：短信验证码、第三方快捷登录、消息通知。

const (
	// 注册方式
	KeyRegMode = "reg_mode"

	// 短信
	KeySMSProvider        = "sms_provider"
	KeySMSKeyID           = "sms_key_id"
	KeySMSKeySecret       = "sms_key_secret"
	KeySMSAppID           = "sms_app_id"
	KeySMSRegion          = "sms_region"
	KeySMSSignName        = "sms_sign_name"
	KeySMSTplCode         = "sms_tpl_code"
	KeySMSTplRegister     = "sms_tpl_register"
	KeySMSTplLogin        = "sms_tpl_login"
	KeySMSTplReset        = "sms_tpl_reset"
	KeySMSTplBind         = "sms_tpl_bind"
	KeySMSLoginOpen       = "sms_login_open"
	KeySMSPhoneDailyLimit = "sms_phone_daily_limit"
	KeySMSIPDailyLimit    = "sms_ip_daily_limit"
	KeySMSDailyLimit      = "sms_daily_limit"

	// 快捷登录
	KeyOAuthWechatOpen       = "oauth_wechat_open"
	KeyOAuthWechatAccountID  = "oauth_wechat_account_id"
	KeyOAuthAlipayOpen       = "oauth_alipay_open"
	KeyOAuthAlipayAppID      = "oauth_alipay_app_id"
	KeyOAuthAlipayPrivateKey = "oauth_alipay_private_key"
	KeyOAuthAlipayPublicKey  = "oauth_alipay_public_key"
	KeyOAuthAlipayGateway    = "oauth_alipay_gateway"
	KeyOAuthAlipayUserInfo   = "oauth_alipay_userinfo"
	KeyOAuthUnboundMode      = "oauth_unbound_mode"

	// 消息通知
	KeyNoticeOpen          = "notice_open"
	KeyNoticeMerchantKinds = "notice_merchant_kinds"
	KeyNoticeReceiverLimit = "notice_receiver_limit"
	KeyNoticeKeepDays      = "notice_keep_days"
	KeyNoticeTelegramBase  = "notice_telegram_api_base"
)

// 注册方式取值（reg_mode）。
const (
	RegModeEmail = "email"
	RegModePhone = "phone"
	RegModeBoth  = "both"
)

// 短信服务商取值 off 表示关闭短信功能；其余取值为 internal/sms 里注册的服务商名。
const SMSProviderOff = "off"

// 第三方账号未绑定商户时的处理方式（oauth_unbound_mode）。
const (
	OAuthUnboundBind     = "bind"     // 引导登录已有账号并绑定
	OAuthUnboundRegister = "register" // 自动注册新商户
)

// 分组。
const (
	GroupSMS    = "短信"
	GroupOAuth  = "快捷登录"
	GroupNotice = "消息通知"
)

func init() {
	Register(
		// ---------------------------------------------------------------- 注册方式
		Def{Key: KeyRegMode, Group: GroupAccount, Title: "注册方式", Type: TypeSelect, Default: RegModeEmail,
			Options: []Option{{RegModeEmail, "邮箱注册"}, {RegModePhone, "手机号注册"}, {RegModeBoth, "邮箱或手机号均可"}},
			Note:    "手机号注册必须通过短信验证码，需先配置短信服务"},

		// ---------------------------------------------------------------- 短信
		Def{Key: KeySMSProvider, Group: GroupSMS, Title: "短信服务商", Type: TypeSelect, SuperOnly: true, Default: SMSProviderOff,
			Options: []Option{{SMSProviderOff, "关闭"}, {"aliyun", "阿里云短信"}, {"tencent", "腾讯云短信"}, {"smsbao", "短信宝"}}},
		Def{Key: KeySMSKeyID, Group: GroupSMS, Title: "账号 / AccessKey ID", Type: TypeString, SuperOnly: true,
			Note: "阿里云 AccessKey ID、腾讯云 SecretId、短信宝用户名"},
		Def{Key: KeySMSKeySecret, Group: GroupSMS, Title: "密钥 / AccessKey Secret", Type: TypeString, Secret: true,
			Note: "阿里云 AccessKey Secret、腾讯云 SecretKey、短信宝密码或 ApiKey"},
		Def{Key: KeySMSAppID, Group: GroupSMS, Title: "应用 ID", Type: TypeString, Note: "仅腾讯云需要：短信应用的 SdkAppId"},
		Def{Key: KeySMSRegion, Group: GroupSMS, Title: "地域", Type: TypeString,
			Note: "留空使用默认值：阿里云 cn-hangzhou、腾讯云 ap-guangzhou"},
		Def{Key: KeySMSSignName, Group: GroupSMS, Title: "短信签名", Type: TypeString, Note: "已在服务商处审核通过的签名，不含【】"},
		Def{Key: KeySMSTplCode, Group: GroupSMS, Title: "验证码模板（通用）", Type: TypeString,
			Note: "阿里云填模板 CODE（变量名 code），腾讯云填模板 ID（只含一个变量），短信宝填正文（用 {code} 表示验证码）"},
		Def{Key: KeySMSTplRegister, Group: GroupSMS, Title: "注册验证码模板", Type: TypeString, Note: "留空使用通用模板"},
		Def{Key: KeySMSTplLogin, Group: GroupSMS, Title: "登录验证码模板", Type: TypeString, Note: "留空使用通用模板"},
		Def{Key: KeySMSTplReset, Group: GroupSMS, Title: "找回密码验证码模板", Type: TypeString, Note: "留空使用通用模板"},
		Def{Key: KeySMSTplBind, Group: GroupSMS, Title: "绑定手机验证码模板", Type: TypeString, Note: "留空使用通用模板"},
		Def{Key: KeySMSLoginOpen, Group: GroupSMS, Title: "允许短信验证码登录", Type: TypeBool, Default: "0",
			Note: "只有已通过短信验证的手机号可以用验证码登录；开启二次验证的账号仍需输入动态码"},
		Def{Key: KeySMSPhoneDailyLimit, Group: GroupSMS, Title: "单个手机号每日上限", Type: TypeInt, Default: "10", Min: i64(1), Max: i64(1000)},
		Def{Key: KeySMSIPDailyLimit, Group: GroupSMS, Title: "单个 IP 每日上限", Type: TypeInt, Default: "20", Min: i64(1), Max: i64(100000)},
		Def{Key: KeySMSDailyLimit, Group: GroupSMS, Title: "全站每日上限", Type: TypeInt, Default: "1000", Min: i64(0), Max: i64(10000000),
			Note: "防止被恶意刷量造成损失；0 表示不限"},

		// ---------------------------------------------------------------- 快捷登录
		Def{Key: KeyOAuthWechatOpen, Group: GroupOAuth, Title: "开启微信快捷登录", Type: TypeBool, Default: "0"},
		Def{Key: KeyOAuthWechatAccountID, Group: GroupOAuth, Title: "微信登录使用的公众号 ID", Type: TypeInt, SuperOnly: true, Default: "0", Min: i64(0),
			Note: "「公众号 / 小程序」里登记的服务号 ID；需在公众号后台把本站域名设为网页授权域名"},
		Def{Key: KeyOAuthAlipayOpen, Group: GroupOAuth, Title: "开启支付宝快捷登录", Type: TypeBool, Default: "0"},
		Def{Key: KeyOAuthAlipayAppID, Group: GroupOAuth, Title: "支付宝应用 APPID", Type: TypeString, SuperOnly: true,
			Note: "独立于支付通道的应用；授权回调地址填写：站点地址 + merchant/api/auth/oauth/alipay/callback"},
		Def{Key: KeyOAuthAlipayPrivateKey, Group: GroupOAuth, Title: "支付宝应用私钥", Type: TypeText, Secret: true},
		Def{Key: KeyOAuthAlipayPublicKey, Group: GroupOAuth, Title: "支付宝公钥", Type: TypeText, SuperOnly: true,
			Note: "密钥模式下的「支付宝公钥」，用于校验接口响应"},
		Def{Key: KeyOAuthAlipayGateway, Group: GroupOAuth, Title: "支付宝网关地址", Type: TypeString, SuperOnly: true,
			Default: "https://openapi.alipay.com/gateway.do"},
		Def{Key: KeyOAuthAlipayUserInfo, Group: GroupOAuth, Title: "获取支付宝昵称", Type: TypeBool, Default: "0",
			Note: "开启后授权范围为 auth_user（用户需手动确认授权），用于在绑定列表里显示昵称；关闭时为静默授权"},
		Def{Key: KeyOAuthUnboundMode, Group: GroupOAuth, Title: "第三方账号未绑定时", Type: TypeSelect, Default: OAuthUnboundBind,
			Options: []Option{{OAuthUnboundBind, "引导登录已有账号并绑定"}, {OAuthUnboundRegister, "自动注册新商户"}},
			Note:    "选择自动注册时，若系统未开放注册则按「引导绑定」处理；开启了强制邀请码时注册仍需填写邀请码"},

		// ---------------------------------------------------------------- 消息通知
		Def{Key: KeyNoticeOpen, Group: GroupNotice, Title: "开启消息通知", Type: TypeBool, Default: "1",
			Note: "关闭后不再采集事件与投递消息"},
		Def{Key: KeyNoticeMerchantKinds, Group: GroupNotice, Title: "商户可用的通知渠道", Type: TypeString,
			Default: "email,wecom,dingtalk,telegram,webhook",
			Note:    "逗号分隔：email 邮件、wecom 企业微信群机器人、dingtalk 钉钉群机器人、telegram、webhook 通用 Webhook"},
		Def{Key: KeyNoticeReceiverLimit, Group: GroupNotice, Title: "每个商户的接收地址上限", Type: TypeInt, Default: "5", Min: i64(1), Max: i64(50)},
		Def{Key: KeyNoticeKeepDays, Group: GroupNotice, Title: "通知与短信记录保留天数", Type: TypeInt, Default: "30", Min: i64(7), Max: i64(3650)},
		Def{Key: KeyNoticeTelegramBase, Group: GroupNotice, Title: "Telegram Bot API 地址", Type: TypeString, SuperOnly: true,
			Note: "留空使用 https://api.telegram.org；服务器无法直连时可填自建的 Bot API 反向代理"},
	)
}
