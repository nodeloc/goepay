package auth

import (
	"context"
	"time"
)

// SetLoginDelayForTest 替换登录渐进延迟的实现（测试用，避免真的等待）。
func (s *Service) SetLoginDelayForTest(fn func(ctx context.Context, d time.Duration)) { s.delay = fn }
