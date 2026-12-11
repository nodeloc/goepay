package admin

// SetOrderCountCap 临时调小订单列表的计数上限，返回恢复函数（测试用）。
func SetOrderCountCap(n int64) (restore func()) {
	old := orderCountCap
	orderCountCap = n
	return func() { orderCountCap = old }
}
