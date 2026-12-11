package account

import (
	"context"

	"github.com/nodeloc/goepay/internal/model"
)

// RegisteredHook 在商户注册成功（创建商户的事务已提交）之后同步调用，用于扩展功能接入注册流程
// （如按邀请码 / 推广码建立邀请关系）。它不能改变注册结果：实现应自行处理并记录失败，不得 panic。
// in 是注册入参（含 InviteCode、Ref），不要记录其中的口令与验证码。
type RegisteredHook func(ctx context.Context, m *model.Merchant, in RegisterInput)

// OnRegistered 注册一个注册成功后的钩子。应在进程启动、开始接收请求之前调用。
func (s *Service) OnRegistered(fn RegisteredHook) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onReg = append(s.onReg, fn)
}

func (s *Service) runRegistered(ctx context.Context, m *model.Merchant, in RegisterInput) {
	s.mu.RLock()
	list := s.onReg
	s.mu.RUnlock()
	for _, fn := range list {
		func() {
			defer func() {
				if r := recover(); r != nil {
					s.d.Logger.ErrorContext(ctx, "account: 注册钩子异常", "merchant_id", m.ID, "panic", r)
				}
			}()
			fn(ctx, m, in)
		}()
	}
}
