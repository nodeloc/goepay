package sysconf

// 结算与代付模块追加的配置项（service/payout 使用）。

const (
	KeySettleAutoHour    = "settle_auto_hour"     // 每日自动结算的起始小时（业务时区）
	KeySettleAutoLastDay = "settle_auto_last_day" // 最近一次完成自动结算的业务日（内部标记）

	KeyTransferChannelAlipay = "transfer_channel_alipay" // 代付到支付宝使用的通道 ID，0 = 自动
	KeyTransferChannelWxpay  = "transfer_channel_wxpay"
	KeyTransferChannelBank   = "transfer_channel_bank"
)

func init() {
	Register(
		Def{Key: KeySettleAutoHour, Group: GroupSettle, Title: "自动结算时间（小时）", Type: TypeInt, Default: "2", Min: i64(0), Max: i64(23),
			Note: "开启每日自动结算后，每天从该整点（北京时间）起为达到门槛的商户生成结算单，每个商户每天最多一单"},
		Def{Key: KeySettleAutoLastDay, Group: GroupInternal, Title: "最近一次自动结算日期", Type: TypeString, Hidden: true},

		Def{Key: KeyTransferChannelAlipay, Group: GroupTransfer, Title: "支付宝代付通道 ID", Type: TypeInt, SuperOnly: true, Default: "0", Min: i64(0),
			Note: "未指定通道的代付（商户 API、结算打款）使用该通道；0 表示自动选择第一个支持支付宝代付的已开启通道"},
		Def{Key: KeyTransferChannelWxpay, Group: GroupTransfer, Title: "微信代付通道 ID", Type: TypeInt, SuperOnly: true, Default: "0", Min: i64(0),
			Note: "0 表示自动选择第一个支持微信代付的已开启通道"},
		Def{Key: KeyTransferChannelBank, Group: GroupTransfer, Title: "银行卡代付通道 ID", Type: TypeInt, SuperOnly: true, Default: "0", Min: i64(0),
			Note: "0 表示自动选择第一个支持银行卡代付的已开启通道"},
	)
}
