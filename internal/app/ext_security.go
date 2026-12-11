package app

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/service/notice"
)

// buildSecurity 把认证服务的安全告警（账号因登录失败过多被锁定、动态验证码连续错误）接到消息通知的
// 「安全告警」平台事件。需在消息通知服务构造之后调用。
func (a *App) buildSecurity() {
	a.Auth.SetAlert(func(ctx context.Context, al auth.SecurityAlert) {
		a.SecurityAlert(ctx, SecurityNotice{
			Action: securityActionName(al), Target: securityTarget(al), Operator: "-", IP: al.IP,
			Detail: fmt.Sprintf("累计失败 %d 次，锁定 %d 分钟；管理员可在后台手动解除", al.Fails, int(al.LockedFor/time.Minute)),
		})
	})
}

// SecurityNotice 是一条「安全告警」通知的内容。
type SecurityNotice struct {
	Action   string // 事件，如「设置商户 RSA 公钥」
	Target   string // 对象，如「商户 10001」
	Operator string // 操作人（管理员用户名）；系统触发为 "-"
	IP       string
	Detail   string
}

// SecurityAlert 登记一条「安全告警」平台事件。只是通知，失败只写日志，不影响业务。
func (a *App) SecurityAlert(ctx context.Context, n SecurityNotice) {
	if a.Notice == nil {
		return
	}
	ip := n.IP
	if ip == "" {
		ip = "-"
	}
	key := "admin_security:" + strconv.FormatInt(a.Now().UnixNano(), 36) + ":" + n.Action + ":" + n.Target
	if err := a.Notice.Emit(ctx, notice.EventAdminSecurity, 0, key, map[string]string{
		"action": n.Action, "target": n.Target, "operator": n.Operator, "ip": ip, "detail": n.Detail,
	}); err != nil {
		a.Logger.Warn("app: 登记安全告警通知失败", "action", n.Action, "err", err)
	}
}

func securityActionName(al auth.SecurityAlert) string {
	who := "商户"
	if al.Kind == auth.KindAdmin {
		who = "管理员"
	}
	switch al.Event {
	case auth.AlertAccountLocked:
		return who + "账号登录失败次数过多，可能正在被尝试破解密码（失败过的来源已被拒绝，近期登录过的来源不受影响）"
	case auth.AlertTOTPLocked:
		return who + "动态验证码连续错误，已暂停动态码输入"
	}
	return who + "账号安全事件"
}

func securityTarget(al auth.SecurityAlert) string {
	if al.Event == auth.AlertTOTPLocked {
		if al.Kind == auth.KindAdmin {
			return "管理员 #" + al.Account
		}
		return "商户 " + al.Account
	}
	return al.Account
}
