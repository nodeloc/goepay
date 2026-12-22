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

// withImpersonator 在审计详情里标明「管理员以商户身份操作」是哪位管理员：操作者一栏仍是商户，不能让商户替管理员背书。
func withImpersonator(raw json.RawMessage, im *Impersonator) json.RawMessage {
	d := map[string]any{}
	if len(raw) > 0 && (json.Unmarshal(raw, &d) != nil || d == nil) {
		d = map[string]any{"detail": raw}
	}
	d["impersonated_by"], d["impersonated_by_name"] = im.AdminID, im.Name
	if out, err := json.Marshal(d); err == nil {
		return out
	}
	return raw
}

// AuditAs 写一条指定操作者的审计日志（登录失败等尚无会话的场景，或 worker / CLI）。
// ctx 里是「管理员以商户身份登录」的会话时，详情自动带上该管理员。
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
	if sess := SessionFrom(ctx); sess != nil && sess.Impersonator != nil {
		raw = withImpersonator(raw, sess.Impersonator)
	}
	log := &model.AuditLog{ActorType: actorType, ActorID: actorID, Action: action, Target: target, Detail: raw, IP: ip}
	// 即使请求已取消也要落审计
	if err := store.AuditInsert(context.WithoutCancel(ctx), s.d.Pool, log); err != nil {
		s.d.Logger.ErrorContext(ctx, "auth: 写入审计日志失败", "action", action, "target", target, "err", err)
	}
}
