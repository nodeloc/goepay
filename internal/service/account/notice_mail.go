package account

import (
	"context"
	"errors"
)

// ErrMailUnavailable 表示生产环境尚未配置邮件服务，无法投递通知邮件。
var ErrMailUnavailable = errors.New("邮件服务尚未配置")

// SendNoticeMail 同步发送一封通知类纯文本邮件（供消息通知服务的「邮件」渠道使用），复用账户的发信配置。
//
// 与验证码邮件相同的发信器选择规则：已注入发信器或已配置 SMTP 时真实发送；未配置时生产环境返回
// ErrMailUnavailable，其它环境只写一条日志（不含正文）并视为成功，便于本地联调。
func (s *Service) SendNoticeMail(ctx context.Context, to, subject, text string) error {
	m, mode := s.mailerFor(ctx)
	switch mode {
	case mailMissing:
		return ErrMailUnavailable
	case mailDevLog:
		s.d.Logger.InfoContext(ctx, "account: 未配置邮件服务，通知邮件仅记录日志（开发环境）", "subject", subject)
		return nil
	}
	return m.Send(ctx, Message{To: to, Subject: subject, Text: text})
}
