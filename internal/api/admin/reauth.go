package admin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/auth"
	"github.com/nodeloc/goepay/internal/store"
)

// 敏感操作的二次验证（re-auth）与审计兜底。
//
// 动钱、改收款去向、改通道密钥、改系统关键配置、管理管理员账号这些操作，只凭一个登录会话不够：
// 会话被盗（XSS、设备无人看管、Cookie 泄露）时攻击者手里没有密码。两档中间件：
//
//   - h.reauth        宽限期模式：本会话最近 reauthGrace 内通过过一次密码校验（登录本身也算）就放行，
//     否则要求请求体带 admin_password。批量处理结算、连续调账时不必每次都输。
//   - h.reauthAlways  每次都要 admin_password；操作者自己开启了二次验证时还要 admin_totp。
//     用于管理员账号管理（新增、改权限、重置密码 / 二次验证、删除）。
//
// 没带密码（且不在宽限期内）时返回 403 + 业务码 model.CodeReauthRequired，data 里说明要不要动态码；
// 前端据此弹出密码框，把 admin_password（及 admin_totp）并入原请求体重发。密码或动态码错误返回
// 422 + model.CodeReauthFailed，失败计入与登录相同的阶梯锁定（见 verifyMyPassword）。
//
// 两档中间件都会把 admin_password / admin_totp 从请求体里摘掉再交给处理函数（BindJSON 不接受未知字段，
// 处理函数的入参结构不必逐个声明它们），并且对审计做兜底（见 auditGuard）。
//
// 宽限标记存在 Redis，键由会话令牌的 SHA-256 派生、值绑定「管理员 ID + 会话版本号」：
// 换一个会话、改密 / 被重置（版本号变化）、退出登录后都不再有效；Redis 不可用时视为不在宽限期内。

// reauthGrace 是一次密码校验之后免再次输入的时长。
const reauthGrace = 5 * time.Minute

// reauthBodyLimit 是带二次验证的请求体上限（这些接口都是小 JSON；通道参数里的证书最多几十 KB）。
const reauthBodyLimit = 1 << 20

func reauthKey(token string) string {
	sum := sha256.Sum256([]byte("admin-reauth|" + token))
	return "admin:reauth:" + hex.EncodeToString(sum[:])
}

func reauthVal(sess *auth.Session) string { return idStr(sess.SubjectID) + ":" + idStr(sess.Ver) }

// markReauth 把会话标记为「刚通过密码校验」。失败只记日志：最坏情况是下一次敏感操作要再输一次密码。
func (h *handler) markReauth(ctx context.Context, token string, sess *auth.Session) {
	if token == "" || sess == nil {
		return
	}
	if err := h.a.Cache.Set(ctx, reauthKey(token), reauthVal(sess), reauthGrace); err != nil {
		h.a.Logger.WarnContext(ctx, "admin: 记录二次验证宽限期失败", "admin_id", sess.SubjectID, "err", err)
	}
}

// clearReauth 清除会话的宽限标记（退出登录时调用）。
func (h *handler) clearReauth(ctx context.Context, token string) {
	if token == "" {
		return
	}
	if err := h.a.Cache.Del(ctx, reauthKey(token)); err != nil {
		h.a.Logger.WarnContext(ctx, "admin: 清除二次验证宽限期失败", "err", err)
	}
}

// reauthFresh 判断当前会话是否仍在宽限期内。
func (h *handler) reauthFresh(r *http.Request) bool {
	token, sess := auth.TokenFromRequest(r, auth.KindAdmin), me(r)
	if token == "" || sess == nil {
		return false
	}
	v, ok, err := h.a.Cache.Get(r.Context(), reauthKey(token))
	if err != nil {
		h.a.Logger.WarnContext(r.Context(), "admin: 读取二次验证宽限期失败，按需要重新验证处理", "admin_id", sess.SubjectID, "err", err)
		return false
	}
	return ok && v == reauthVal(sess)
}

// reauthHint 是「需要二次验证」响应里的 data：告诉前端密码框里要不要动态码、这次验证之后多久内免输。
func reauthHint(totp, always bool) map[string]any {
	grace := int(reauthGrace / time.Second)
	if always {
		grace = 0
	}
	return map[string]any{"reauth": true, "totp_required": totp, "every_time": always, "grace_seconds": grace}
}

// checkReauth 执行二次验证。always 为 false 时宽限期内直接放行。
// 返回的 data 非 nil 时应随错误一起用 httpx.FailData 输出。
func (h *handler) checkReauth(r *http.Request, always bool, password, totp string) (map[string]any, error) {
	ctx := r.Context()
	if password == "" {
		if !always {
			if h.reauthFresh(r) {
				return nil, nil
			}
			return reauthHint(false, false), model.ErrReauthRequired
		}
		admin, err := store.AdminGet(ctx, h.a.Pool, me(r).SubjectID)
		if err != nil {
			return nil, notFound(err, "管理员不存在")
		}
		return reauthHint(admin.TOTPEnabled, true), model.ErrReauthRequired.WithMsg("该操作每次都需要验证你的登录密码")
	}
	admin, err := h.verifyMyPassword(r, password)
	if err != nil {
		return nil, err
	}
	if !always || !admin.TOTPEnabled {
		return nil, nil
	}
	// 管理员账号管理：操作者开启了二次验证时，密码之外还要动态码（会话与密码同时泄露时的最后一道）
	totp = strings.TrimSpace(totp)
	if totp == "" {
		return reauthHint(true, true), model.ErrReauthRequired.WithMsg("请输入动态验证码")
	}
	if d := h.a.Auth.TOTPLocked(ctx, auth.KindAdmin, admin.ID); d > 0 {
		return nil, auth.TOTPLockedErr(d)
	}
	if !h.a.Auth.TOTPVerifySealed(ctx, auth.KindAdmin, admin.ID, admin.TOTPSecret, totp) {
		h.audit(r, actReauthFail, admin.Username, map[string]any{"path": r.URL.Path, "reason": "bad_totp"})
		if d := h.a.Auth.TOTPLocked(ctx, auth.KindAdmin, admin.ID); d > 0 {
			return nil, auth.TOTPLockedErr(d)
		}
		return nil, model.ErrReauthFailed.WithMsg("动态验证码不正确")
	}
	return nil, nil
}

// takeReauthFields 从 JSON 请求体里取出并摘掉 admin_password / admin_totp，把剩下的内容放回 r.Body。
// 没有请求体、不是 JSON 或不是 JSON 对象时原样放回（由处理函数自己报错）。
func takeReauthFields(w http.ResponseWriter, r *http.Request) (password, totp string, err error) {
	if r.Body == nil || r.Body == http.NoBody {
		return "", "", nil
	}
	if mt, _, perr := mime.ParseMediaType(r.Header.Get("Content-Type")); perr != nil || mt != "application/json" {
		return "", "", nil
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, reauthBodyLimit))
	if err != nil {
		return "", "", err
	}
	put := func(b []byte) {
		r.Body = io.NopCloser(bytes.NewReader(b))
		r.ContentLength = int64(len(b))
	}
	put(raw)
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil || obj == nil {
		return "", "", nil
	}
	pw, hasPw := obj["admin_password"]
	tp, hasTp := obj["admin_totp"]
	if !hasPw && !hasTp {
		return "", "", nil
	}
	// 类型不对（不是字符串）时当作没填
	_ = json.Unmarshal(pw, &password)
	_ = json.Unmarshal(tp, &totp)
	delete(obj, "admin_password")
	delete(obj, "admin_totp")
	rest, err := json.Marshal(obj)
	if err != nil {
		return "", "", err
	}
	put(rest)
	return password, totp, nil
}

func (h *handler) reauthWith(always bool, next http.Handler) http.Handler {
	guarded := h.auditGuard(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		password, totp, err := takeReauthFields(w, r)
		if err != nil {
			httpx.Fail(w, r, err)
			return
		}
		if data, err := h.checkReauth(r, always, password, totp); err != nil {
			httpx.FailData(w, r, err, data)
			return
		}
		guarded.ServeHTTP(w, r)
	})
}

// reauth 是宽限期模式的二次验证中间件（挂在 RequireAdmin 之后）。
func (h *handler) reauth(next http.Handler) http.Handler { return h.reauthWith(false, next) }

// reauthAlways 是每次都要密码（及动态码）的二次验证中间件（挂在 RequireSuper 之后）。
func (h *handler) reauthAlways(next http.Handler) http.Handler { return h.reauthWith(true, next) }

// ---------------------------------------------------------------- 审计

// auditState 记录一次请求里审计的写入情况（见 auditGuard）。
type auditState struct {
	failed bool
}

type auditStateKey struct{}

// errAuditFailed 是操作已执行、但审计没有写进去时返回给操作者的错误。
var errAuditFailed = model.Internal("操作已执行，但操作日志写入失败，请立即联系超级管理员核对本次操作")

// auditRow 组装一条以当前管理员为操作者的审计记录。
func (h *handler) auditRow(r *http.Request, action, target string, detail any) *model.AuditLog {
	var actorType int16 = model.ActorSystem
	var actorID int64
	if sess := auth.SessionFrom(r.Context()); sess != nil {
		actorType, actorID = sess.Kind.ActorType(), sess.SubjectID
	}
	var raw json.RawMessage
	if detail != nil {
		b, err := json.Marshal(detail)
		if err != nil {
			h.a.Logger.WarnContext(r.Context(), "admin: 审计详情无法序列化", "action", action, "err", err)
		} else {
			raw = b
		}
	}
	return &model.AuditLog{ActorType: actorType, ActorID: actorID, Action: action, Target: target, Detail: raw, IP: httpx.ClientIP(r)}
}

// audit 写一条审计日志。detail 里不要放密钥、口令等敏感内容。
// 写入失败时把动作、对象与详情记进错误日志（日志里仍留有痕迹）；在 auditGuard 保护的路由上，
// 失败还会让本次请求以 500 结束，而不是悄悄返回成功。
func (h *handler) audit(r *http.Request, action, target string, detail any) {
	row := h.auditRow(r, action, target, detail)
	// 即使请求已取消也要落审计
	err := store.AuditInsert(context.WithoutCancel(r.Context()), h.a.Pool, row)
	if err != nil {
		h.a.Logger.ErrorContext(r.Context(), "admin: 写入审计日志失败", "action", action, "target", target,
			"actor_id", row.ActorID, "ip", row.IP, "detail", string(row.Detail), "err", err)
	}
	if st, _ := r.Context().Value(auditStateKey{}).(*auditState); st != nil && err != nil {
		st.failed = true
	}
}

// auditTx 在事务 tx 内写审计日志：写不进去就返回错误，调用方据此回滚同一事务里的业务改动——
// 没有审计记录，改动就不生效（fail closed）。用于处理函数自己直接写库的高危操作。
func (h *handler) auditTx(r *http.Request, tx db.Querier, action, target string, detail any) error {
	if err := store.AuditInsert(r.Context(), tx, h.auditRow(r, action, target, detail)); err != nil {
		h.a.Logger.ErrorContext(r.Context(), "admin: 写入审计日志失败，操作已回滚", "action", action, "target", target, "err", err)
		return model.Internal("操作日志写入失败，本次操作未生效，请稍后再试")
	}
	return nil
}

// bufferedResponse 先把处理函数的响应攒在内存里，等确认审计已落库后再真正写出。
type bufferedResponse struct {
	http.ResponseWriter
	status int
	buf    bytes.Buffer
}

func (b *bufferedResponse) WriteHeader(code int) {
	if b.status == 0 {
		b.status = code
	}
}

func (b *bufferedResponse) Write(p []byte) (int, error) {
	if b.status == 0 {
		b.status = http.StatusOK
	}
	return b.buf.Write(p)
}

// auditGuard 给敏感路由的审计兜底：处理函数返回了成功，但它写审计时失败了，就把响应换成 500
// 并在日志里留下完整记录——动作由 service 在自己的事务里完成、没法和审计放进同一个事务时，
// 至少保证「没有审计就不报成功」，操作者会立刻知道要去核对。能和审计同事务的写入请用 auditTx。
// 只用于响应是小 JSON 的接口（响应先缓冲在内存里）；一次性返回密钥明文的接口不要用。
func (h *handler) auditGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		st := &auditState{}
		bw := &bufferedResponse{ResponseWriter: w}
		next.ServeHTTP(bw, r.WithContext(context.WithValue(r.Context(), auditStateKey{}, st)))
		ok := bw.status == 0 || (bw.status >= 200 && bw.status < 300)
		if ok && st.failed {
			w.Header().Del("Content-Length")
			httpx.Fail(w, r, errAuditFailed)
			return
		}
		if bw.status != 0 {
			w.WriteHeader(bw.status)
		}
		_, _ = w.Write(bw.buf.Bytes())
	})
}
