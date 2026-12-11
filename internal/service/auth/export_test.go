package auth

import (
	"context"
	"time"
)

// SetLoginDelayForTest 替换登录渐进延迟的实现（测试用，避免真的等待）。
func (s *Service) SetLoginDelayForTest(fn func(ctx context.Context, d time.Duration)) { s.delay = fn }

// FillArgonSlotsForTest 占满 argon2id 的并发名额，返回释放函数（测试「排队时响应取消」用）。
func FillArgonSlotsForTest() (release func()) {
	n := cap(argonSem)
	for i := 0; i < n; i++ {
		argonSem <- struct{}{}
	}
	return func() {
		for i := 0; i < n; i++ {
			<-argonSem
		}
	}
}
