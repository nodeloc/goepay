package sysconf

// 商户中心相关的配置项（由 account 服务与商户中心 API 使用）。

const (
	KeyRechargeOpen       = "recharge_open"
	KeyRechargeMinAmount  = "recharge_min_amount"
	KeyRechargeMaxAmount  = "recharge_max_amount"
	KeyMerchantRefundOpen = "merchant_refund_open"
)

// GroupMerchant 是商户中心功能开关的分组。
const GroupMerchant = "商户中心"

func init() {
	Register(
		Def{Key: KeyMerchantRefundOpen, Group: GroupMerchant, Title: "允许商户自助退款", Type: TypeBool, Default: "1",
			Note: "关闭后商户中心不能发起退款（商户 API 的退款接口不受影响，仍由商户的退款开关控制）"},
		Def{Key: KeyRechargeOpen, Group: GroupMerchant, Title: "开放余额充值", Type: TypeBool, Default: "0",
			Note: "开启后商户可在商户中心在线充值余额（用于代付、直清通道服务费等）"},
		Def{Key: KeyRechargeMinAmount, Group: GroupMerchant, Title: "单笔最小充值金额", Type: TypeAmount, Default: "1.00"},
		Def{Key: KeyRechargeMaxAmount, Group: GroupMerchant, Title: "单笔最大充值金额", Type: TypeAmount, Default: "0.00",
			Note: "0 表示不限"},
	)
}
