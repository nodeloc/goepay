package sysconf

// 交易核心与商户 API 追加的配置项。

const (
	KeyOrderLimitMerchantPerMinute = "order_limit_merchant_per_minute" // 同一商户每分钟下单上限
	KeyAPILimitPIDPerMinute        = "api_limit_pid_per_minute"        // 商户 API：同一商户每分钟请求上限
	KeyAPILimitIPPerMinute         = "api_limit_ip_per_minute"         // 商户 API：同一 IP 每分钟请求上限
	KeyAPIKeyLimitIPPerMinute      = "api_key_limit_ip_per_minute"     // 旧版 pid+key 明文接口：同一 IP 每分钟请求上限
	KeyOrderQueryBatch             = "order_query_batch"               // 主动查单每轮最多处理的订单数
	KeyOrderQueryIntervalSeconds   = "order_query_interval_seconds"    // 同一订单两次主动查单的最小间隔
	KeyNotifyLimitIPPerMinute      = "notify_limit_ip_per_minute"      // 上游异步通知入口：同一 IP 每分钟请求上限
)

func init() {
	Register(
		Def{Key: KeyOrderLimitMerchantPerMinute, Group: GroupRisk, Title: "同一商户每分钟下单上限", Type: TypeInt, Default: "0", Min: i64(0),
			Note: "0 表示不限"},
		Def{Key: KeyAPILimitPIDPerMinute, Group: GroupRisk, Title: "商户接口：同一商户每分钟请求上限", Type: TypeInt, Default: "3000", Min: i64(0),
			Note: "适用于全部商户收单接口；0 表示不限"},
		Def{Key: KeyAPILimitIPPerMinute, Group: GroupRisk, Title: "商户接口：同一 IP 每分钟请求上限", Type: TypeInt, Default: "1200", Min: i64(0),
			Note: "适用于全部商户收单接口；0 表示不限"},
		Def{Key: KeyAPIKeyLimitIPPerMinute, Group: GroupRisk, Title: "密钥明文接口：同一 IP 每分钟请求上限", Type: TypeInt, Default: "120", Min: i64(0),
			Note: "适用于以商户 ID + 密钥明文认证的旧版查询接口；0 表示不限"},
		Def{Key: KeyOrderQueryBatch, Group: GroupOrder, Title: "主动查单每轮上限", Type: TypeInt, Default: "50", Min: i64(1), Max: i64(500),
			Note: "每轮最多向上游查询的未支付订单数"},
		Def{Key: KeyOrderQueryIntervalSeconds, Group: GroupOrder, Title: "同一订单查单间隔（秒）", Type: TypeInt, Default: "120", Min: i64(10), Max: i64(3600)},
		Def{Key: KeyNotifyLimitIPPerMinute, Group: GroupRisk, Title: "上游通知：同一 IP 每分钟请求上限", Type: TypeInt, Default: "600", Min: i64(0),
			Note: "适用于 /pay/notify/{订单号}（上游通道的异步通知入口），超限返回 429；上游通常会稍后重发。0 表示不限"},
	)
}
