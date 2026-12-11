package store_test

import "github.com/nodeloc/goepay/internal/model"

// 迁移 0009（统计补全）新增的表登记到「表 → 结构体」对照表。
func init() {
	tableModels["stats_region_daily"] = model.StatsRegionDaily{}
}
