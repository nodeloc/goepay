package stats

// SetAfterSnapshot 设置校准在「算完快照差额、合并之前」调用的钩子（测试并发交错用）。
func SetAfterSnapshot(s *Service, fn func()) { s.afterSnapshot = fn }
