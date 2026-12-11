package store_test

import "github.com/nodeloc/goepay/internal/model"

// 迁移 0004（商户增值）新增的表登记到「表 → 结构体」对照表，接受与 0001 相同的一致性校验。
func init() {
	tableModels["inner_transfers"] = model.InnerTransfer{}
	tableModels["group_plans"] = model.GroupPlan{}
	tableModels["merchant_group_terms"] = model.GroupTerm{}
	tableModels["group_orders"] = model.GroupOrder{}
	tableModels["merchant_deposits"] = model.MerchantDeposit{}
	tableModels["deposit_records"] = model.DepositRecord{}
	tableModels["referral_codes"] = model.ReferralCode{}
	tableModels["invite_relations"] = model.InviteRelation{}
	tableModels["invite_rebates"] = model.InviteRebate{}
	tableModels["realname_applications"] = model.RealnameApplication{}
	tableModels["merchant_gates"] = model.MerchantGate{}
}
