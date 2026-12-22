package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/store"
)

// Kind 是会话主体类型。
type Kind string

const (
	KindAdmin    Kind = "admin"
	KindMerchant Kind = "merchant"
)

// Cookie 名。
const (
	CookieAdmin    = "gp_admin"
	CookieMerchant = "gp_merchant"
)

// CSRFHeader 是携带 CSRF 令牌的请求头。
const CSRFHeader = "X-CSRF-Token"

// CookieName 返回某类主体的会话 Cookie 名。
func CookieName(kind Kind) string {
	if kind == KindAdmin {
		return CookieAdmin
	}
	return CookieMerchant
}

// ActorType 返回审计日志使用的操作者类型。
func (k Kind) ActorType() int16 {
	if k == KindAdmin {
		return model.ActorAdmin
	}
	return model.ActorMerchant
}

// Session 是登录会话。Redis 中只以 SHA-256(token) 为 key 保存它的 JSON，令牌本身不落任何存储。
type Session struct {
	Kind      Kind      `json:"kind"`
	SubjectID int64     `json:"subject_id"` // 管理员 ID 或商户 ID
	Name      string    `json:"name"`       // 管理员用户名 / 商户展示名
	IsSuper   bool      `json:"is_super,omitempty"`
	Perms     []string  `json:"perms,omitempty"` // 管理员权限点快照；RequireAdmin 每次请求会换成数据库里的当前值
	Ver       int64     `json:"ver,omitempty"`   // 管理员会话版本号（admin_users.session_version），不一致即失效
	CSRF      string    `json:"csrf"`
	IP        string    `json:"ip"`
	UA        string    `json:"ua"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"` // 绝对过期时间，滑动续期不会超过它

	// 管理员以商户身份登录时非空（仅商户会话）：是哪位管理员、签发时该管理员的会话版本号。
	// 有效期更短；每次请求都重新核对该管理员仍是启用的超级管理员且版本号没有变化（见 GetSession）。
	Impersonator *Impersonator `json:"impersonator,omitempty"`
}

// Impersonator 是以商户身份登录的管理员。
type Impersonator struct {
	AdminID int64  `json:"admin_id"`
	Name    string `json:"name"`
	Ver     int64  `json:"ver"`
}

// 以商户身份登录的会话有效期：够排查一次问题，不长期留在浏览器里。
const (
	impersonateIdle = 30 * time.Minute
	impersonateMax  = time.Hour
)

// HasPerms 判断会话是否拥有全部指定权限（超管恒为 true；商户会话恒为 false）。
func (s *Session) HasPerms(need ...string) bool {
	if s == nil || s.Kind != KindAdmin {
		return false
	}
	return model.HasPerms(s.IsSuper, s.Perms, need...)
}

// ErrNoSession 表示令牌无效或会话已过期/被吊销。
var ErrNoSession = errors.New("auth: 会话不存在")

func randomToken(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func (s *Service) sessKey(kind Kind, hash string) string {
	return s.d.Cache.Key("sess:" + string(kind) + ":" + hash)
}

func (s *Service) idxKey(kind Kind, subjectID int64) string {
	return s.d.Cache.Key("sessidx:" + string(kind) + ":" + strconv.FormatInt(subjectID, 10))
}

func (s *Service) idleTTL(sess *Session) time.Duration {
	if sess.Kind == KindAdmin {
		return s.opts.AdminIdle
	}
	if sess.Impersonator != nil {
		return min(impersonateIdle, s.opts.MerchantIdle)
	}
	return s.opts.MerchantIdle
}

// impersonatorLive 核对以商户身份登录的管理员：仍存在、启用、是超级管理员，且会话版本号没有变化
// （改密、停用、改权限、重置二次验证后立即失效）。没有配置数据库时一律视为失效。
func (s *Service) impersonatorLive(ctx context.Context, im *Impersonator) (bool, error) {
	if s.d.Pool == nil {
		return false, nil
	}
	st, err := store.AdminAuthState(ctx, s.d.Pool, im.AdminID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("auth: 读取管理员状态失败：%w", err)
	}
	return st.Status == model.StatusOn && st.IsSuper && st.SessionVersion == im.Ver, nil
}

// CreateSession 创建会话并返回令牌（256 bit 随机数的 base64url）。调用方只需填 Kind / SubjectID / Name / IsSuper / Perms / IP / UA。
func (s *Service) CreateSession(ctx context.Context, in Session) (token string, sess *Session, err error) {
	if in.Kind != KindAdmin && in.Kind != KindMerchant {
		return "", nil, fmt.Errorf("auth: 未知的会话类型 %q", in.Kind)
	}
	if in.SubjectID <= 0 {
		return "", nil, errors.New("auth: 会话缺少主体 ID")
	}
	if token, err = randomToken(32); err != nil {
		return "", nil, err
	}
	if in.CSRF, err = randomToken(24); err != nil {
		return "", nil, err
	}
	now := s.d.Now()
	in.CreatedAt = now
	in.ExpiresAt = now.Add(s.opts.AbsoluteMax)
	if in.Impersonator != nil {
		if in.Kind != KindMerchant || in.Impersonator.AdminID <= 0 {
			return "", nil, errors.New("auth: 以商户身份登录的会话缺少管理员信息")
		}
		in.ExpiresAt = now.Add(min(impersonateMax, s.opts.AbsoluteMax))
	}
	if len(in.UA) > 200 {
		in.UA = in.UA[:200]
	}
	data, err := json.Marshal(in)
	if err != nil {
		return "", nil, err
	}
	hash := tokenHash(token)
	rdb := s.d.Cache.Client()
	pipe := rdb.TxPipeline()
	pipe.Set(ctx, s.sessKey(in.Kind, hash), data, s.idleTTL(&in))
	pipe.SAdd(ctx, s.idxKey(in.Kind, in.SubjectID), hash)
	pipe.Expire(ctx, s.idxKey(in.Kind, in.SubjectID), s.opts.AbsoluteMax+time.Hour)
	if _, err := pipe.Exec(ctx); err != nil {
		return "", nil, fmt.Errorf("auth: 保存会话失败：%w", err)
	}
	return token, &in, nil
}

// GetSession 按令牌取会话并滑动续期。令牌无效或已过期返回 ErrNoSession；Redis 故障返回其它 error。
func (s *Service) GetSession(ctx context.Context, kind Kind, token string) (*Session, error) {
	if len(token) < 32 || len(token) > 128 {
		return nil, ErrNoSession
	}
	hash := tokenHash(token)
	key := s.sessKey(kind, hash)
	rdb := s.d.Cache.Client()
	data, err := rdb.Get(ctx, key).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, ErrNoSession
	}
	if err != nil {
		return nil, fmt.Errorf("auth: 读取会话失败：%w", err)
	}
	var sess Session
	if err := json.Unmarshal(data, &sess); err != nil || sess.Kind != kind {
		return nil, ErrNoSession
	}
	now := s.d.Now()
	remain := sess.ExpiresAt.Sub(now)
	if remain <= 0 {
		_ = rdb.Del(ctx, key).Err()
		_ = rdb.SRem(ctx, s.idxKey(kind, sess.SubjectID), hash).Err()
		return nil, ErrNoSession
	}
	if sess.Impersonator != nil {
		live, err := s.impersonatorLive(ctx, sess.Impersonator)
		if err != nil {
			return nil, err
		}
		if !live {
			_ = rdb.Del(ctx, key).Err()
			_ = rdb.SRem(ctx, s.idxKey(kind, sess.SubjectID), hash).Err()
			return nil, ErrNoSession
		}
	}
	// 滑动续期：不超过绝对过期时间。续期失败不影响本次请求。
	ttl := min(s.idleTTL(&sess), remain)
	_ = rdb.PExpire(ctx, key, ttl).Err()
	return &sess, nil
}

// DestroySession 注销单个会话（退出登录）。
func (s *Service) DestroySession(ctx context.Context, kind Kind, token string) error {
	if token == "" {
		return nil
	}
	hash := tokenHash(token)
	rdb := s.d.Cache.Client()
	key := s.sessKey(kind, hash)
	if data, err := rdb.Get(ctx, key).Bytes(); err == nil {
		var sess Session
		if json.Unmarshal(data, &sess) == nil {
			_ = rdb.SRem(ctx, s.idxKey(kind, sess.SubjectID), hash).Err()
		}
	}
	return rdb.Del(ctx, key).Err()
}

// RevokeAll 吊销某主体的全部会话（改密、重置密钥、禁用账号、修改权限后调用）。返回吊销的会话数。
func (s *Service) RevokeAll(ctx context.Context, kind Kind, subjectID int64) (int, error) {
	rdb := s.d.Cache.Client()
	idx := s.idxKey(kind, subjectID)
	hashes, err := rdb.SMembers(ctx, idx).Result()
	if err != nil {
		return 0, fmt.Errorf("auth: 吊销会话失败：%w", err)
	}
	keys := make([]string, 0, len(hashes)+1)
	for _, h := range hashes {
		keys = append(keys, s.sessKey(kind, h))
	}
	keys = append(keys, idx)
	if err := rdb.Del(ctx, keys...).Err(); err != nil {
		return 0, fmt.Errorf("auth: 吊销会话失败：%w", err)
	}
	return len(hashes), nil
}

// CookieSecure 报告 Cookie 是否应带 Secure 属性（生产环境为 true）。
func (s *Service) CookieSecure() bool { return s.opts.CookieSecure }

// SetCookie 把会话令牌写入 Cookie：HttpOnly、SameSite=Lax、生产环境 Secure。
func (s *Service) SetCookie(w http.ResponseWriter, kind Kind, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName(kind),
		Value:    token,
		Path:     "/",
		MaxAge:   int(s.opts.AbsoluteMax.Seconds()),
		HttpOnly: true,
		Secure:   s.opts.CookieSecure,
		SameSite: http.SameSiteLaxMode,
	})
}

// ClearCookie 清除会话 Cookie。
func (s *Service) ClearCookie(w http.ResponseWriter, kind Kind) {
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName(kind),
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   s.opts.CookieSecure,
		SameSite: http.SameSiteLaxMode,
	})
}

// TokenFromRequest 从 Cookie 取会话令牌。
func TokenFromRequest(r *http.Request, kind Kind) string {
	c, err := r.Cookie(CookieName(kind))
	if err != nil {
		return ""
	}
	return c.Value
}

// CheckCSRF 校验请求头中的 CSRF 令牌与会话内的一致（常数时间比较）。
func CheckCSRF(r *http.Request, sess *Session) bool {
	got := r.Header.Get(CSRFHeader)
	if got == "" || sess == nil || sess.CSRF == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(sess.CSRF)) == 1
}
