package sysconf

// 后台任务（商户回调投递、主动查单）追加的配置项。

const (
	KeyNotifyFirstTimeoutSeconds = "notify_first_timeout_seconds" // 商户回调首次投递的超时
	KeyNotifySuccessMatch        = "notify_success_match"         // 商户回调应答的成功判定方式
	KeyOrderQueryClosedMinutes   = "order_query_closed_minutes"   // 主动查单也覆盖最近 N 分钟内关闭的未支付订单
	KeyOrderQueryConcurrency     = "order_query_concurrency"      // 主动查单同时向上游发起的请求数
)

func init() {
	Register(
		Def{Key: KeyNotifyFirstTimeoutSeconds, Group: GroupOrder, Title: "回调首次投递超时（秒）", Type: TypeInt, Default: "3", Min: i64(1), Max: i64(30),
			Note: "第一次投递用较短的超时，避免个别商户的回调地址无响应时拖住投递队列；重试时使用「回调超时」。取两者中较小的值"},
		Def{Key: KeyNotifySuccessMatch, Group: GroupOrder, Title: "回调成功判定", Type: TypeSelect, Default: "0",
			Options: []Option{{"0", "响应中包含 success / SUCCESS / Success（与易支付一致）"}, {"1", "响应去掉空白后以 success 开头（不区分大小写，更严格）"}},
			Note:    "商户 notify_url 的应答满足该条件即视为已收到通知，不再重试"},
		Def{Key: KeyOrderQueryClosedMinutes, Group: GroupOrder, Title: "主动查单：已关闭订单回看（分钟）", Type: TypeInt, Default: "30", Min: i64(0), Max: i64(1440),
			Note: "对最近 N 分钟内关闭的未支付订单也向上游查单（买家在关单前一刻付款、上游通知丢失时补单）；0 表示不查已关闭订单"},
		Def{Key: KeyOrderQueryConcurrency, Group: GroupOrder, Title: "主动查单并发数", Type: TypeInt, Default: "4", Min: i64(1), Max: i64(16),
			Note: "每轮主动查单同时向上游发起的查询数"},
	)
}
