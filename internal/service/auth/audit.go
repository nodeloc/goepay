package auth

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/store"
)

// 登录相关的审计动作名。
const (
	ActionLogin          = "login"
	ActionLoginFail      = "login_fail"
	ActionLogout         = "logout"
	ActionPasswordChange = "password.change"
)

// Audit 写一条审计日志：操作者取自请求上下文里的会话（未登录记为系统），IP 取自 httpx.ClientIP。
// detail 会被序列化成 JSON——**不要放入口令、密钥、完整签名串等敏感内容**。
// 审计写入失败只记日志，不影响业务结果。
func (s *Service) Audit(r *http.Request, action, target string, detail any) {
	var actorType int16 = model.ActorSystem
	var actorID int64
	if sess := SessionFrom(r.Context()); sess != nil {
		actorType, actorID = sess.Kind.ActorType(), sess.SubjectID
	}
	s.AuditAs(r.Context(), actorType, actorID, httpx.ClientIP(r), action, target, detail)
}

// AuditAs 写一条指定操作者的审计日志（登录失败等尚无会话的场景，或 worker / CLI）。
func (s *Service) AuditAs(ctx context.Context, actorType int16, actorID int64, ip, action, target string, detail any) {
	var raw json.RawMessage
	if detail != nil {
		b, err := json.Marshal(detail)
		if err != nil {
			s.d.Logger.WarnContext(ctx, "auth: 审计详情无法序列化", "action", action, "err", err)
		} else {
			raw = b
		}
	}
	log := &model.AuditLog{ActorType: actorType, ActorID: actorID, Action: action, Target: target, Detail: raw, IP: ip}
	// 即使请求已取消也要落审计
	if err := store.AuditInsert(context.WithoutCancel(ctx), s.d.Pool, log); err != nil {
		s.d.Logger.ErrorContext(ctx, "auth: 写入审计日志失败", "action", action, "target", target, "err", err)
	}
}
