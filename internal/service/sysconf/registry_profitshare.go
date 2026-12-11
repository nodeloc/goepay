package sysconf

// 分账与子通道追加的配置项（service/profitshare、service/subchannel 使用）。

// 设置页分组。
const (
	GroupProfitShare = "分账"
	GroupSubChannel  = "子通道"
)

const (
	KeyPSDelayMinutes       = "ps_delay_minutes"         // 订单入账后延迟多少分钟发起分账
	KeyPSMaxRate            = "ps_max_rate"              // 单笔订单各接收方分账比例合计的上限
	KeyPSMerchantReceiver   = "ps_merchant_receiver"     // 允许商户自行配置分账接收方
	KeyPSRefundOnReturnFail = "ps_refund_on_return_fail" // 分账回退失败时仍放行退款
	KeyPSAlarmHours         = "ps_alarm_hours"           // 分账 / 回退 / 解冻超过多少小时没有结果时告警
	KeyPSDesc               = "ps_desc"                  // 分账描述（传给上游）

	KeySubChannelSelfService = "sub_channel_self_service" // 允许商户自助添加子通道
	KeySubChannelReview      = "sub_channel_review"       // 商户自助添加 / 修改的子通道需要审核
)

func init() {
	Register(
		Def{Key: KeyPSDelayMinutes, Group: GroupProfitShare, Title: "分账延迟（分钟）", Type: TypeInt, Default: "1", Min: i64(0), Max: i64(43200),
			Note: "订单支付成功后等待多久再向上游发起分账；期间发生的退款会直接取消或按比例调低分账，无需回退。只影响之后入账的订单"},
		Def{Key: KeyPSMaxRate, Group: GroupProfitShare, Title: "分账比例上限", Type: TypeBP, SuperOnly: true, Default: "30.00",
			Note: "同一笔订单各接收方的分账比例合计不得超过该值；微信支付通道另受上游 30% 的限制（取两者中较小的）"},
		Def{Key: KeyPSMerchantReceiver, Group: GroupProfitShare, Title: "允许商户配置分账接收方", Type: TypeBool, SuperOnly: true, Default: "0",
			Note: "开启后商户可在商户中心为已开启分账的通道添加自己的分账接收方；这类分账金额由商户承担（平台代收通道从商户余额扣）"},
		Def{Key: KeyPSRefundOnReturnFail, Group: GroupProfitShare, Title: "分账回退失败时仍允许退款", Type: TypeBool, SuperOnly: true, Default: "0",
			Note: "关闭（推荐）：已分账的订单退款前必须先把分出的钱回退成功，否则拒绝退款。开启：回退失败也继续退款，并记一条风控事件，分出的钱需人工追回"},
		Def{Key: KeyPSAlarmHours, Group: GroupProfitShare, Title: "分账超时告警（小时）", Type: TypeInt, Default: "24", Min: i64(1), Max: i64(720),
			Note: "分账、分账回退、资金解冻超过该时长仍无结果（或失败后无人处理）时记一条风控事件，每张分账单只告警一次"},
		Def{Key: KeyPSDesc, Group: GroupProfitShare, Title: "分账描述", Type: TypeString, Default: "",
			Note: "发给上游的分账说明，留空使用通道默认文案"},

		Def{Key: KeySubChannelSelfService, Group: GroupSubChannel, Title: "允许商户自助添加子通道", Type: TypeBool, Default: "0",
			Note: "开启后，商户可在商户中心为「允许自助添加子通道」的商户直清通道填写自己的收款参数；关闭时只能由管理员添加"},
		Def{Key: KeySubChannelReview, Group: GroupSubChannel, Title: "商户自助的子通道需要审核", Type: TypeBool, Default: "1",
			Note: "开启后，商户新增或修改参数的子通道先进入待审核，管理员通过后才参与收款"},
	)
}
