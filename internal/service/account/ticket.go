package account

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/auth"
)

// 登录票据（login_ticket）。
//
// 密码登录遇到二次验证时，前端可以带着同样的账号密码和动态码再提交一次；但短信验证码、第三方授权都是一次性的，
// 无法重放。因此这些登录方式在第一因子通过、仍需动态码时签发一张短时票据：Redis 只保存票据的 SHA-256，
// 5 分钟有效、最多尝试 5 次、登录成功即作废。随后的登录请求只需要 login_ticket + totp_code。

const (
	loginTicketTTL      = 5 * time.Minute
	loginTicketMaxTries = 5
)

// LoginPending 表示第一因子已通过、还需要二次验证。errors.As 可以取出其中的 *model.BizError
// （Code=1002，与密码登录缺动态码时相同）；Ticket 交给前端，用于随后只凭动态码完成登录。
type LoginPending struct {
	Err    *model.BizError
	Ticket string
}

func (e *LoginPending) Error() string { return e.Err.Error() }
func (e *LoginPending) Unwrap() error { return e.Err }

// LoginTicketOf 取出错误里携带的登录票据；没有时返回空串。
func LoginTicketOf(err error) string {
	var lp *LoginPending
	if errors.As(err, &lp) {
		return lp.Ticket
	}
	return ""
}

var errLoginTicket = model.Unauthorized("登录已超时，请重新登录")

type loginTicket struct {
	MerchantID int64  `json:"m"`
	Method     string `json:"k"`
	Acct       string `json:"a"`           // 限速对象的账号
	Scope      string `json:"s,omitempty"` // 限速对象的用途（auth.Scope）；空为登录
}

// subject 还原票据签发时的限速对象。票据内容只来自服务端；用途不认识时按登录处理。
func (t loginTicket) subject() auth.Subject {
	sub := auth.Subject{Kind: auth.KindMerchant, Scope: auth.ScopeLogin, Account: t.Acct}
	switch sc := auth.Scope(t.Scope); sc {
	case auth.ScopeKey, auth.ScopeOAuth:
		sub.Scope = sc
	}
	return sub
}

func loginTicketKey(ticket string) string {
	sum := sha256.Sum256([]byte(ticket))
	return "mlt:" + hex.EncodeToString(sum[:])
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func (s *Service) issueLoginTicket(ctx context.Context, merchantID int64, method string, sub auth.Subject) (string, error) {
	ticket, err := randomHex(32)
	if err != nil {
		return "", err
	}
	raw, _ := json.Marshal(loginTicket{MerchantID: merchantID, Method: method, Acct: sub.Account, Scope: string(sub.Scope)})
	if err := s.d.Cache.Set(ctx, loginTicketKey(ticket), string(raw), loginTicketTTL); err != nil {
		return "", fmt.Errorf("account: 保存登录票据失败：%w", err)
	}
	return ticket, nil
}

// finishWithTicket 与 finishLogin 相同，但在「需要二次验证」时签发登录票据（用于第一因子无法重放的登录方式）。
func (s *Service) finishWithTicket(ctx context.Context, m *model.Merchant, sub auth.Subject, in LoginInput, method string) (*LoginResult, error) {
	res, err := s.finishLogin(ctx, m, sub, in, method)
	if err == nil {
		return res, nil
	}
	if be, ok := model.AsBizError(err); ok && be.Code == model.CodeNeedTOTP {
		ticket, terr := s.issueLoginTicket(ctx, m.ID, method, sub)
		if terr != nil {
			return nil, terr
		}
		return nil, &LoginPending{Err: be, Ticket: ticket}
	}
	return nil, err
}

// loginByTicket 凭登录票据 + 动态码完成登录。
func (s *Service) loginByTicket(ctx context.Context, in LoginInput) (*LoginResult, error) {
	ticket := strings.TrimSpace(in.LoginTicket)
	if len(ticket) != 64 {
		return nil, errLoginTicket
	}
	key := loginTicketKey(ticket)
	raw, ok, err := s.d.Cache.Get(ctx, key)
	if err != nil {
		return nil, fmt.Errorf("account: 读取登录票据失败：%w", err)
	}
	if !ok {
		return nil, errLoginTicket
	}
	var t loginTicket
	if err := json.Unmarshal([]byte(raw), &t); err != nil || t.MerchantID <= 0 {
		return nil, errLoginTicket
	}
	if strings.TrimSpace(in.TOTPCode) == "" {
		return nil, &LoginPending{Err: model.ErrNeedTOTP, Ticket: ticket}
	}
	sub := t.subject()
	if err := s.d.Auth.Check(ctx, sub, in.IP); err != nil {
		return nil, err
	}
	n, err := s.d.Cache.Incr(ctx, key+":try", 1, loginTicketTTL)
	if err != nil {
		return nil, fmt.Errorf("account: 登记登录票据使用次数失败：%w", err)
	}
	if n > loginTicketMaxTries {
		_ = s.d.Cache.Del(ctx, key, key+":try")
		return nil, errLoginTicket
	}
	m, err := s.getMerchant(ctx, t.MerchantID)
	if err != nil {
		return nil, errLoginTicket
	}
	res, err := s.finishLogin(ctx, m, sub, in, t.Method)
	if err != nil {
		if be, ok := model.AsBizError(err); ok && be.Code == model.CodeNeedTOTP {
			return nil, &LoginPending{Err: be, Ticket: ticket} // 动态码不对：票据在次数用尽前仍可继续使用
		}
		return nil, err
	}
	_ = s.d.Cache.Del(ctx, key, key+":try")
	return res, nil
}

// ---------------------------------------------------------------- 第三方登录接入点

// ExternalLoginInput 是第三方身份（微信 / 支付宝）已经确认之后的登录入参。
type ExternalLoginInput struct {
	MerchantID int64
	Method     string // 登录方式，写入登录日志：wechat / alipay
	TOTPCode   string
	IP         string
	UA         string
}

// FinishExternalLogin 在调用方已经确认第三方身份与商户的绑定关系之后创建会话：
// 同样检查账号状态与二次验证（开启 TOTP 的账号返回 *LoginPending，带登录票据），并写登录日志。
func (s *Service) FinishExternalLogin(ctx context.Context, in ExternalLoginInput) (*LoginResult, error) {
	m, err := s.getMerchant(ctx, in.MerchantID)
	if err != nil {
		return nil, err
	}
	// 第三方身份已由调用方确认：限速对象在「第三方登录」用途里，匿名的登录失败碰不到它
	sub := auth.OAuthSubject(auth.KindMerchant, in.Method, m.ID)
	if err := s.d.Auth.Check(ctx, sub, in.IP); err != nil {
		return nil, err
	}
	return s.finishWithTicket(ctx, m, sub, LoginInput{TOTPCode: in.TOTPCode, IP: in.IP, UA: in.UA}, in.Method)
}

// LoginBinder 在登录成功后把一张「待绑定」票据（第三方登录时账号尚未绑定而签发）兑换为绑定关系，
// 返回绑定的身份类型。由 oauthlogin 注入。
type LoginBinder func(ctx context.Context, merchantID int64, bindTicket, ip string) (provider string, err error)

// SetLoginBinder 注入绑定回调；未注入时登录请求里的 bind_ticket 被忽略。
func (s *Service) SetLoginBinder(b LoginBinder) {
	s.mu.Lock()
	s.binder = b
	s.mu.Unlock()
}

// bindAfterLogin 处理登录请求附带的 bind_ticket。绑定失败不影响登录结果，原因放在 LoginResult.BindErr。
func (s *Service) bindAfterLogin(ctx context.Context, res *LoginResult, in LoginInput) {
	s.mu.RLock()
	b := s.binder
	s.mu.RUnlock()
	if b == nil || res == nil || res.Merchant == nil {
		return
	}
	provider, err := b(ctx, res.Merchant.ID, strings.TrimSpace(in.BindTicket), in.IP)
	if err != nil {
		res.BindErr = err
		return
	}
	res.Bound = provider
}
