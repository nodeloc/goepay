package store_test

import "github.com/nodeloc/goepay/internal/model"

// 迁移 0008（进件）新增的表登记到「表 → 结构体」对照表，接受与 0001 相同的一致性校验。
func init() {
	tableModels["apply_channels"] = model.ApplyChannel{}
	tableModels["apply_merchants"] = model.ApplyMerchant{}
	tableModels["apply_files"] = model.ApplyFile{}
	tableModels["mch_risks"] = model.MchRisk{}
}
