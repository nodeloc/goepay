package sysconf

// 交易核心与商户 API 追加的配置项。

const (
	KeyOrderLimitMerchantPerMinute = "order_limit_merchant_per_minute" // 同一商户每分钟下单上限
	KeyAPILimitPIDPerMinute        = "api_limit_pid_per_minute"        // 商户 API：同一商户每分钟请求上限
	KeyAPILimitIPPerMinute         = "api_limit_ip_per_minute"         // 商户 API：同一来源每分钟请求上限（验签前，默认不限）
	KeyAPIFailLimitIPPerMinute     = "api_fail_limit_ip_per_minute"    // 商户 API：同一来源每分钟验签失败上限
	KeyAPIKeyLimitIPPerMinute      = "api_key_limit_ip_per_minute"     // 旧版 pid+key 明文接口：同一来源每分钟密钥错误上限
	KeyOrderQueryBatch             = "order_query_batch"               // 主动查单每轮最多处理的订单数
	KeyOrderQueryIntervalSeconds   = "order_query_interval_seconds"    // 同一订单两次主动查单的最小间隔
	KeyNotifyLimitIPPerMinute      = "notify_limit_ip_per_minute"      // 上游异步通知入口：同一来源每分钟验签失败上限
	KeyAPIV2FundsAllowMD5          = "api_v2_funds_allow_md5"          // V2 退款 / 代付接口是否接受 MD5 签名（默认否，只接受 RSA）
)

func init() {
	Register(
		Def{Key: KeyOrderLimitMerchantPerMinute, Group: GroupRisk, Title: "同一商户每分钟下单上限", Type: TypeInt, Default: "0", Min: i64(0),
			Note: "0 表示不限"},
		Def{Key: KeyAPILimitPIDPerMinute, Group: GroupRisk, Title: "商户接口：同一商户每分钟请求上限", Type: TypeInt, Default: "3000", Min: i64(0),
			Note: "验签通过后按商户计数，适用于全部商户收单接口；0 表示不限"},
		Def{Key: KeyAPILimitIPPerMinute, Group: GroupRisk, Title: "商户接口：同一来源每分钟请求上限（验签前）", Type: TypeInt, Default: "0", Min: i64(0),
			Note: "验签之前按来源（IPv4 地址 / IPv6 的 /64）计数，合法请求也会被计入，容易误伤共用出口的商户；" +
				"一般保持 0（不限），依靠「按商户」与「验签失败」两项限制"},
		Def{Key: KeyAPIFailLimitIPPerMinute, Group: GroupRisk, Title: "商户接口：同一来源每分钟验签失败上限", Type: TypeInt, Default: "120", Min: i64(0),
			Note: "只统计没有通过验签的请求（签名错误、商户不存在、缺参数等），超限后该来源本分钟内的请求直接拒绝；0 表示不限"},
		Def{Key: KeyAPIKeyLimitIPPerMinute, Group: GroupRisk, Title: "密钥明文接口：同一来源每分钟密钥错误上限", Type: TypeInt, Default: "120", Min: i64(0),
			Note: "适用于以商户 ID + 密钥明文认证的旧版查询接口（/api.php）：只统计商户 ID 或密钥错误的请求，超限后该来源本分钟内的请求直接拒绝；0 表示不限"},
		Def{Key: KeyOrderQueryBatch, Group: GroupOrder, Title: "主动查单每轮上限", Type: TypeInt, Default: "50", Min: i64(1), Max: i64(500),
			Note: "每轮最多向上游查询的未支付订单数"},
		Def{Key: KeyOrderQueryIntervalSeconds, Group: GroupOrder, Title: "同一订单查单间隔（秒）", Type: TypeInt, Default: "120", Min: i64(10), Max: i64(3600)},
		Def{Key: KeyNotifyLimitIPPerMinute, Group: GroupRisk, Title: "上游通知：同一来源每分钟验签失败上限", Type: TypeInt, Default: "120", Min: i64(0),
			Note: "适用于上游通道 / 进件渠道的异步通知入口：只统计订单不存在、验签失败的请求（真实回调不计数），" +
				"超限后该来源本分钟内的通知直接返回 429；上游通常会稍后重发。0 表示不限"},
		Def{Key: KeyAPIV2FundsAllowMD5, Group: GroupRisk, Title: "V2 退款 / 代付接口允许 MD5 签名", Type: TypeBool, Default: "0", SuperOnly: true,
			Note: "默认关闭：V2 的退款（/api/pay/refund）与代付（/api/transfer/submit、query、balance）只接受 RSA 签名，" +
				"商户的 MD5 密钥泄露后不能直接把余额代付出去。开启后恢复易支付的行为（这些接口同时接受带 timestamp 的 MD5 签名），" +
				"仅在有只支持 MD5 的存量对接、且无法改造时开启；V1 的 /api.php?act=refund 不受此项影响"},
	)
}
