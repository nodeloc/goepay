package auth

import (
	"context"
	"errors"
	"net/http"

	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/logctx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/store"
)

type ctxKey struct{}

// WithSession 把会话放进 context（中间件使用；测试里也可直接构造已登录的请求上下文）。
// 商户会话同时把 merchant_id 写入 logctx，之后用 XxxContext(ctx, …) 记的日志自动带上。
func WithSession(ctx context.Context, sess *Session) context.Context {
	if sess != nil && sess.Kind == KindMerchant {
		ctx = logctx.WithMerchantID(ctx, sess.SubjectID)
	}
	return context.WithValue(ctx, ctxKey{}, sess)
}

// SessionFrom 取出当前请求的会话；未登录返回 nil。
func SessionFrom(ctx context.Context) *Session {
	sess, _ := ctx.Value(ctxKey{}).(*Session)
	return sess
}

// AdminFrom 取出管理员会话；不是管理员会话时返回 nil。
func AdminFrom(ctx context.Context) *Session {
	if sess := SessionFrom(ctx); sess != nil && sess.Kind == KindAdmin {
		return sess
	}
	return nil
}

// MerchantFrom 取出商户会话；不是商户会话时返回 nil。
func MerchantFrom(ctx context.Context) *Session {
	if sess := SessionFrom(ctx); sess != nil && sess.Kind == KindMerchant {
		return sess
	}
	return nil
}

// MerchantID 返回当前登录商户的 ID；未登录返回 0。
func MerchantID(ctx context.Context) int64 {
	if sess := MerchantFrom(ctx); sess != nil {
		return sess.SubjectID
	}
	return 0
}

func safeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}

// authenticate 完成「取 Cookie → 取会话 → 校验 CSRF」，失败时返回可展示的错误。
func (s *Service) authenticate(r *http.Request, kind Kind) (*Session, error) {
	token := TokenFromRequest(r, kind)
	if token == "" {
		return nil, model.ErrUnauthorized
	}
	sess, err := s.GetSession(r.Context(), kind, token)
	if err != nil {
		if errors.Is(err, ErrNoSession) {
			return nil, model.Unauthorized("登录已过期，请重新登录")
		}
		s.d.Logger.ErrorContext(r.Context(), "auth: 读取会话失败", "err", err, "request_id", httpx.GetRequestID(r.Context()))
		return nil, model.NewBizError(http.StatusServiceUnavailable, http.StatusServiceUnavailable, "服务暂时不可用，请稍后再试")
	}
	if !safeMethod(r.Method) && !CheckCSRF(r, sess) {
		return nil, model.ErrCSRF
	}
	return sess, nil
}

// errSessionStale 是管理员会话因账号被删除 / 停用、或会话版本号变化而失效时的提示。
var errSessionStale = model.Unauthorized("登录状态已失效，请重新登录")

// adminLive 用数据库里的当前状态校验管理员会话（每个请求一次主键查询，不缓存：改权限、停用、删除、改密后立即生效）：
// 账号不存在、已停用、或会话版本号与库里不一致时返回 errSessionStale，并删除这个会话；
// 通过时用库里的当前超管身份与权限替换会话里登录时的快照。
// 未配置数据库（只测会话与中间件的单元测试）时不做这项检查。
func (s *Service) adminLive(r *http.Request, sess *Session) error {
	if s.d.Pool == nil {
		return nil
	}
	ctx := r.Context()
	st, err := store.AdminAuthState(ctx, s.d.Pool, sess.SubjectID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		s.d.Logger.Error("auth: 读取管理员状态失败", "err", err, "request_id", httpx.GetRequestID(ctx))
		return model.NewBizError(http.StatusServiceUnavailable, http.StatusServiceUnavailable, "服务暂时不可用，请稍后再试")
	}
	if err != nil || st.Status != model.StatusOn || st.SessionVersion != sess.Ver {
		if token := TokenFromRequest(r, KindAdmin); token != "" {
			if derr := s.DestroySession(ctx, KindAdmin, token); derr != nil {
				s.d.Logger.Warn("auth: 删除已失效的管理员会话失败", "admin_id", sess.SubjectID, "err", derr)
			}
		}
		return errSessionStale
	}
	sess.IsSuper, sess.Perms = st.IsSuper, st.Permissions
	return nil
}

// RequireAdmin 要求管理员已登录，且拥有 perms 中的全部权限点（超管自动通过）。
// 非 GET/HEAD/OPTIONS 请求同时校验 X-CSRF-Token。通过后可用 AdminFrom(ctx) 取会话。
// 权限按数据库里的当前值判断（见 adminLive），不使用登录时的快照。
//
//	r.With(a.RequireAdmin(model.PermOrderRefund)).Post("/orders/{trade_no}/refund", h.refund)
func (s *Service) RequireAdmin(perms ...string) func(http.Handler) http.Handler {
	for _, p := range perms {
		if !model.ValidPerm(p) {
			panic("auth: RequireAdmin 使用了未定义的权限点 " + p)
		}
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sess, err := s.authenticate(r, KindAdmin)
			if err == nil {
				err = s.adminLive(r, sess)
			}
			if err != nil {
				if be, ok := model.AsBizError(err); ok && be.HTTPStatus == http.StatusUnauthorized {
					s.ClearCookie(w, KindAdmin)
				}
				httpx.Fail(w, r, err)
				return
			}
			if !sess.HasPerms(perms...) {
				httpx.Fail(w, r, model.ErrForbidden)
				return
			}
			next.ServeHTTP(w, r.WithContext(WithSession(r.Context(), sess)))
		})
	}
}

// RequireSuper 要求超级管理员（管理管理员账号、查看密钥类配置等）。
func (s *Service) RequireSuper(next http.Handler) http.Handler {
	return s.RequireAdmin()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if sess := AdminFrom(r.Context()); sess == nil || !sess.IsSuper {
			httpx.Fail(w, r, model.Forbidden("仅超级管理员可以执行此操作"))
			return
		}
		next.ServeHTTP(w, r)
	}))
}

// RequireMerchant 要求商户已登录；非安全方法校验 CSRF。通过后可用 MerchantFrom(ctx) / MerchantID(ctx)。
func (s *Service) RequireMerchant(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sess, err := s.authenticate(r, KindMerchant)
		if err != nil {
			if be, ok := model.AsBizError(err); ok && be.HTTPStatus == http.StatusUnauthorized {
				s.ClearCookie(w, KindMerchant)
			}
			httpx.Fail(w, r, err)
			return
		}
		next.ServeHTTP(w, r.WithContext(WithSession(r.Context(), sess)))
	})
}

// Logout 注销当前请求携带的会话并清除 Cookie（退出登录接口直接调用）。
func (s *Service) Logout(w http.ResponseWriter, r *http.Request, kind Kind) {
	if token := TokenFromRequest(r, kind); token != "" {
		if err := s.DestroySession(r.Context(), kind, token); err != nil {
			s.d.Logger.WarnContext(r.Context(), "auth: 注销会话失败", "err", err)
		}
	}
	s.ClearCookie(w, kind)
}
