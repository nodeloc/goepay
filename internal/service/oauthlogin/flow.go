package oauthlogin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/account"
	"github.com/nodeloc/goepay/internal/store"
)

var (
	jsonMarshal   = json.Marshal
	jsonUnmarshal = json.Unmarshal
)

// state 记录的状态。
const (
	stInit    = "init"    // 已发起，等待第三方回调
	stConfirm = "confirm" // 已拿到身份，等待回调设备上确认（扫码 / 换了浏览器）
	stReady   = "ready"   // 已就绪，等待发起方兑换
	stFailed  = "failed"  // 授权失败或被拒绝
)

// stateRec 是 Redis 里的 state 记录（键为 state 的 SHA-256）。
type stateRec struct {
	Provider    string `json:"p"`
	Purpose     string `json:"u"`
	MerchantID  int64  `json:"m,omitempty"` // purpose=bind：发起绑定的商户
	NonceHash   string `json:"n"`
	Next        string `json:"x,omitempty"` // 登录后跳转（已校验的站内路径）
	Status      string `json:"s"`
	AppID       string `json:"a,omitempty"`
	OpenID      string `json:"o,omitempty"`
	Nickname    string `json:"k,omitempty"`
	ConfirmHash string `json:"c,omitempty"`
	Err         string `json:"e,omitempty"`
	IP          string `json:"i,omitempty"` // 发起方 IP（确认页展示）
	At          int64  `json:"t"`
}

func stateKey(state string) string { return "oauth:st:" + hashOf(state) }

// ---------------------------------------------------------------- 发起

// StartInput 是发起授权的入参。
type StartInput struct {
	Provider   string
	Purpose    string // PurposeLogin / PurposeBind
	MerchantID int64  // purpose=bind 必填
	Password   string // purpose=bind 必填：二次验证登录密码
	Next       string // 可选：登录后跳转的站内路径（只接受 /merchant/ 开头）
	IP         string
	UA         string
}

// StartResult 是发起授权的结果。Nonce 必须由调用方写入 HttpOnly Cookie，不得返回给前端脚本。
type StartResult struct {
	State        string `json:"state"`
	AuthorizeURL string `json:"authorize_url"`
	QRCode       bool   `json:"qrcode"` // true：前端把 authorize_url 渲染成二维码让手机微信扫码，并轮询 finish
	ExpiresIn    int    `json:"expires_in"`
	Nonce        string `json:"-"`
}

// IsWechatBrowser 判断请求是否来自微信内置浏览器。
func IsWechatBrowser(ua string) bool { return strings.Contains(ua, "MicroMessenger") }

// Start 发起第三方授权。
func (s *Service) Start(ctx context.Context, in StartInput) (*StartResult, error) {
	if !ValidProvider(in.Provider) {
		return nil, errProvider
	}
	pc, err := s.load(ctx, in.Provider)
	if err != nil {
		return nil, err
	}
	switch in.Purpose {
	case PurposeLogin:
		in.MerchantID = 0
	case PurposeBind:
		if in.MerchantID <= 0 {
			return nil, model.ErrUnauthorized
		}
		if err := s.d.Account.Reauth(ctx, in.MerchantID, in.Password, in.IP); err != nil {
			return nil, err
		}
		if _, err := store.IdentityOfMerchant(ctx, s.d.Pool, in.MerchantID, in.Provider); err == nil {
			return nil, errAlreadyBound
		} else if !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
	default:
		return nil, model.BadRequest("发起目的无效")
	}
	if s.siteURL(ctx) == "" {
		return nil, model.Rejected("尚未配置站点地址，无法使用快捷登录")
	}
	state, nonce := randHex(32), randHex(32)
	rec := stateRec{
		Provider: in.Provider, Purpose: in.Purpose, MerchantID: in.MerchantID, NonceHash: hashOf(nonce),
		Next: SafeNext(in.Next), Status: stInit, IP: in.IP, At: s.d.Now().Unix(),
	}
	if err := s.d.Cache.SetJSON(ctx, stateKey(state), rec, stateTTL); err != nil {
		return nil, fmt.Errorf("oauthlogin: 保存 state 失败：%w", err)
	}
	res := &StartResult{State: state, Nonce: nonce, ExpiresIn: int(stateTTL.Seconds())}
	redirect := s.callbackURL(ctx, in.Provider)
	switch in.Provider {
	case ProviderWechat:
		res.AuthorizeURL = s.wechatClient().AuthorizeURL(pc.appID, redirect, state)
		res.QRCode = !IsWechatBrowser(in.UA)
	case ProviderAlipay:
		res.AuthorizeURL = s.alipayAuthorizeURL(pc.alipay, redirect, state)
	}
	return res, nil
}

// ---------------------------------------------------------------- 回调

// CallbackInput 是第三方回调的入参。
type CallbackInput struct {
	Provider string
	State    string
	Code     string // 微信 code / 支付宝 auth_code；为空表示用户拒绝授权
	Nonce    string // 回调请求带的 nonce Cookie（可能为空：扫码设备没有）
}

// CallbackResult 是回调处理结果。
type CallbackResult struct {
	State string
	// NeedConfirm 为 true 时回调设备不是发起设备：调用方渲染确认页（带 ConfirmToken），用户确认后才就绪。
	NeedConfirm  bool
	ConfirmToken string
	Provider     string
	Purpose      string
	InitiatorIP  string
	StartedAt    time.Time
}

// Callback 处理第三方回调：校验 state → 用 code 换取外部身份 → 写回 state 记录。
// 返回的错误可以展示给用户（不含第三方原始报文与密钥）；授权失败时 state 被标记为失败，发起方兑换时得到同样的错误。
func (s *Service) Callback(ctx context.Context, in CallbackInput) (*CallbackResult, error) {
	if !ValidProvider(in.Provider) {
		return nil, errProvider
	}
	if !validToken(in.State) {
		return nil, errStateInvalid
	}
	key := stateKey(in.State)
	var rec stateRec
	ok, err := s.d.Cache.GetJSON(ctx, key, &rec)
	if err != nil {
		return nil, err
	}
	if !ok || rec.Provider != in.Provider || rec.Status != stInit {
		return nil, errStateInvalid
	}
	// 同一 state 只处理一次回调（code 也只能用一次）
	claimed, err := s.d.Cache.SetNX(ctx, key+":cb", "1", stateTTL)
	if err != nil {
		return nil, err
	}
	if !claimed {
		return nil, errStateInvalid
	}
	fail := func(msg string) error {
		rec.Status, rec.Err = stFailed, msg
		_ = s.setKeepTTL(ctx, key, rec)
		return model.Rejected("%s", msg)
	}
	if strings.TrimSpace(in.Code) == "" {
		return nil, fail("已取消授权")
	}
	pc, err := s.load(ctx, in.Provider)
	if err != nil {
		be, _ := model.AsBizError(err)
		if be != nil {
			return nil, fail(be.Msg)
		}
		return nil, err
	}
	var openID, nickname string
	switch in.Provider {
	case ProviderWechat:
		openID, err = s.wechatClient().CodeToOpenID(ctx, s.d.HTTP, pc.appID, pc.secret, in.Code)
	case ProviderAlipay:
		openID, nickname, err = s.alipayIdentity(ctx, pc.alipay, in.Code)
	}
	if err != nil {
		// 错误文本由本包 / wechat 包构造，不含 appsecret、私钥与请求地址
		s.d.Logger.WarnContext(ctx, "oauthlogin: 第三方授权换取身份失败", "provider", in.Provider, "err", err)
		return nil, fail(providerTitle(in.Provider) + "授权失败，请重试")
	}
	rec.AppID, rec.OpenID, rec.Nickname = pc.appID, openID, truncateRunes(nickname, 32)
	res := &CallbackResult{
		State: in.State, Provider: rec.Provider, Purpose: rec.Purpose, InitiatorIP: rec.IP, StartedAt: time.Unix(rec.At, 0),
	}
	if in.Nonce != "" && sameHash(hashOf(in.Nonce), rec.NonceHash) {
		rec.Status = stReady
	} else {
		token := randHex(32)
		rec.Status, rec.ConfirmHash = stConfirm, hashOf(token)
		res.NeedConfirm, res.ConfirmToken = true, token
	}
	if err := s.setKeepTTL(ctx, key, rec); err != nil {
		return nil, err
	}
	return res, nil
}

// Confirm 在回调设备上确认（或拒绝）一次跨设备授权。approve=false 时发起方会得到「已取消」。
func (s *Service) Confirm(ctx context.Context, state, token string, approve bool) error {
	if !validToken(state) || !validToken(token) {
		return errStateInvalid
	}
	key := stateKey(state)
	var rec stateRec
	ok, err := s.d.Cache.GetJSON(ctx, key, &rec)
	if err != nil {
		return err
	}
	if !ok || rec.Status != stConfirm || !sameHash(hashOf(token), rec.ConfirmHash) {
		return errStateInvalid
	}
	claimed, err := s.d.Cache.SetNX(ctx, key+":cf", "1", stateTTL)
	if err != nil {
		return err
	}
	if !claimed {
		return errStateInvalid
	}
	rec.ConfirmHash = ""
	if approve {
		rec.Status = stReady
	} else {
		rec.Status, rec.Err, rec.OpenID = stFailed, "已在手机上取消", ""
	}
	return s.setKeepTTL(ctx, key, rec)
}

// ---------------------------------------------------------------- 兑换

// 兑换结果状态。
const (
	FinishPending  = "pending"  // 尚未完成授权（继续轮询）
	FinishLogin    = "login"    // 已登录：Login 有值
	FinishTOTP     = "totp"     // 需要二次验证：LoginTicket 有值，前端调 /auth/login {login_ticket,totp_code}
	FinishUnbound  = "unbound"  // 第三方账号未绑定：BindTicket 有值
	FinishBound    = "bound"    // purpose=bind：绑定成功
	FinishCanceled = "canceled" // 用户取消或授权失败：Message 为原因
)

// FinishInput 是兑换入参。
type FinishInput struct {
	State      string
	Nonce      string // 发起时下发的 nonce Cookie
	MerchantID int64  // 当前有效会话的商户（没有为 0）：purpose=bind 时必须与发起绑定的商户一致
	IP         string
	UA         string
}

// FinishResult 是兑换结果。
type FinishResult struct {
	Status      string
	Provider    string
	Purpose     string
	Next        string
	Login       *account.LoginResult
	LoginTicket string
	BindTicket  string
	Nickname    string
	CanRegister bool
	Message     string
}

// Finish 凭 state + nonce 兑换授权结果。nonce 不匹配一律视为无效（防登录 CSRF / 登录固定）。
func (s *Service) Finish(ctx context.Context, in FinishInput) (*FinishResult, error) {
	if !validToken(in.State) || in.Nonce == "" {
		return nil, errStateInvalid
	}
	key := stateKey(in.State)
	var rec stateRec
	ok, err := s.d.Cache.GetJSON(ctx, key, &rec)
	if err != nil {
		return nil, err
	}
	if !ok || !sameHash(hashOf(in.Nonce), rec.NonceHash) {
		return nil, errStateInvalid
	}
	res := &FinishResult{Provider: rec.Provider, Purpose: rec.Purpose, Next: rec.Next}
	switch rec.Status {
	case stInit, stConfirm:
		res.Status = FinishPending
		return res, nil
	case stFailed, stReady:
	default:
		return nil, errStateInvalid
	}
	if rec.Purpose == PurposeBind && rec.Status == stReady && in.MerchantID != rec.MerchantID {
		return nil, errBindSession // 不消耗 state：换回正确的账号后仍可完成
	}
	// 兑换只能成功一次
	var got stateRec
	ok, err = s.getDel(ctx, key, &got)
	if err != nil {
		return nil, err
	}
	if !ok || got.Status != rec.Status {
		return nil, errStateInvalid
	}
	_ = s.d.Cache.Del(ctx, key+":cb", key+":cf")
	if rec.Status == stFailed {
		res.Status, res.Message = FinishCanceled, rec.Err
		return res, nil
	}

	ident := model.MerchantIdentity{Provider: rec.Provider, AppID: rec.AppID, OpenID: rec.OpenID, Nickname: rec.Nickname}
	if rec.Purpose == PurposeBind {
		if err := s.bind(ctx, rec.MerchantID, ident, in.IP); err != nil {
			return nil, err
		}
		res.Status, res.Nickname = FinishBound, rec.Nickname
		return res, nil
	}

	bound, err := store.IdentityGet(ctx, s.d.Pool, rec.Provider, rec.AppID, rec.OpenID)
	if errors.Is(err, store.ErrNotFound) {
		ticket, err := s.issueBindTicket(ctx, ident)
		if err != nil {
			return nil, err
		}
		res.Status, res.BindTicket, res.Nickname, res.CanRegister = FinishUnbound, ticket, rec.Nickname, s.canRegister(ctx)
		return res, nil
	}
	if err != nil {
		return nil, err
	}
	lr, err := s.d.Account.FinishExternalLogin(ctx, account.ExternalLoginInput{
		MerchantID: bound.MerchantID, Method: rec.Provider, IP: in.IP, UA: in.UA,
	})
	if err != nil {
		if t := account.LoginTicketOf(err); t != "" {
			res.Status, res.LoginTicket = FinishTOTP, t
			return res, nil
		}
		return nil, err
	}
	res.Status, res.Login = FinishLogin, lr
	return res, nil
}

// ---------------------------------------------------------------- 绑定票据

type bindTicket struct {
	Provider string `json:"p"`
	AppID    string `json:"a"`
	OpenID   string `json:"o"`
	Nickname string `json:"k,omitempty"`
}

func bindTicketKey(t string) string { return "oauth:bt:" + hashOf(t) }

func (s *Service) issueBindTicket(ctx context.Context, id model.MerchantIdentity) (string, error) {
	t := randHex(32)
	if err := s.d.Cache.SetJSON(ctx, bindTicketKey(t), bindTicket{
		Provider: id.Provider, AppID: id.AppID, OpenID: id.OpenID, Nickname: id.Nickname,
	}, bindTicketTTL); err != nil {
		return "", fmt.Errorf("oauthlogin: 保存绑定票据失败：%w", err)
	}
	return t, nil
}

// peekBindTicket 读取（不消耗）绑定票据。
func (s *Service) peekBindTicket(ctx context.Context, t string) (*bindTicket, error) {
	if !validToken(t) {
		return nil, errBindTicket
	}
	var bt bindTicket
	ok, err := s.d.Cache.GetJSON(ctx, bindTicketKey(t), &bt)
	if err != nil {
		return nil, err
	}
	if !ok || bt.OpenID == "" {
		return nil, errBindTicket
	}
	return &bt, nil
}

// BindAfterLogin 满足 account.LoginBinder：登录成功后把 bind_ticket 兑换为绑定关系，返回绑定的身份类型。
// 票据是一次性的：无论绑定成功与否都会作废。
func (s *Service) BindAfterLogin(ctx context.Context, merchantID int64, ticket, ip string) (string, error) {
	if !validToken(ticket) {
		return "", errBindTicket
	}
	var bt bindTicket
	ok, err := s.getDel(ctx, bindTicketKey(ticket), &bt)
	if err != nil {
		return "", err
	}
	if !ok || bt.OpenID == "" {
		return "", errBindTicket
	}
	ident := model.MerchantIdentity{Provider: bt.Provider, AppID: bt.AppID, OpenID: bt.OpenID, Nickname: bt.Nickname}
	if err := s.bind(ctx, merchantID, ident, ip); err != nil {
		return "", err
	}
	return bt.Provider, nil
}

// bind 写入绑定关系并审计。唯一冲突时区分「身份已被占用」与「本商户已绑定同类身份」。
func (s *Service) bind(ctx context.Context, merchantID int64, ident model.MerchantIdentity, ip string) error {
	// 登录邮箱从未验证过归属的账号不能绑定第三方登录：否则抢注别人邮箱的人可以给自己留一个登录入口
	if err := s.d.Account.RequireVerifiedEmail(ctx, merchantID); err != nil {
		return err
	}
	ident.MerchantID = merchantID
	if err := store.IdentityInsert(ctx, s.d.Pool, &ident); err != nil {
		if db.IsUniqueViolation(err) {
			if _, e := store.IdentityOfMerchant(ctx, s.d.Pool, merchantID, ident.Provider); e == nil {
				return errAlreadyBound
			}
			return errIdentityTaken
		}
		return fmt.Errorf("oauthlogin: 保存绑定关系失败：%w", err)
	}
	s.audit(ctx, merchantID, ip, ActionBind, map[string]any{"provider": ident.Provider, "nickname": ident.Nickname})
	return nil
}

// ---------------------------------------------------------------- 第三方账号注册

// RegisterInput 是「用第三方账号注册新商户」的入参。
type RegisterInput struct {
	BindTicket string
	Password   string
	InviteCode string
	IP         string
	UA         string
}

// Register 用未绑定的第三方账号注册新商户（需系统允许，见 canRegister），注册成功后直接登录。
// 票据在注册成功后作废；注册失败（如邀请码错误）时票据保留，可修改后重试。
func (s *Service) Register(ctx context.Context, in RegisterInput) (*account.LoginResult, error) {
	if !s.canRegister(ctx) {
		return nil, model.Rejected("暂不支持用第三方账号直接注册，请登录已有账号后绑定")
	}
	bt, err := s.peekBindTicket(ctx, strings.TrimSpace(in.BindTicket))
	if err != nil {
		return nil, err
	}
	m, err := s.d.Account.Register(ctx, account.RegisterInput{
		Password: in.Password, InviteCode: in.InviteCode, IP: in.IP,
		Identity: &model.MerchantIdentity{Provider: bt.Provider, AppID: bt.AppID, OpenID: bt.OpenID, Nickname: bt.Nickname},
	})
	if err != nil {
		return nil, err
	}
	_ = s.d.Cache.Del(ctx, bindTicketKey(strings.TrimSpace(in.BindTicket)))
	return s.d.Account.FinishExternalLogin(ctx, account.ExternalLoginInput{
		MerchantID: m.ID, Method: bt.Provider, IP: in.IP, UA: in.UA,
	})
}

// ---------------------------------------------------------------- 绑定管理

// Binding 是商户某个身份提供方的绑定情况。
type Binding struct {
	Provider string     `json:"provider"`
	Title    string     `json:"title"`
	Enabled  bool       `json:"enabled"` // 平台是否开放该登录方式
	Bound    bool       `json:"bound"`
	Nickname string     `json:"nickname"`
	BoundAt  *time.Time `json:"bound_at"`
}

// Bindings 返回商户在微信 / 支付宝上的绑定情况（固定顺序：wechat、alipay）。
func (s *Service) Bindings(ctx context.Context, merchantID int64) ([]Binding, error) {
	ids, err := store.IdentitiesOfMerchant(ctx, s.d.Pool, merchantID)
	if err != nil {
		return nil, err
	}
	out := make([]Binding, 0, 2)
	for _, p := range []string{ProviderWechat, ProviderAlipay} {
		b := Binding{Provider: p, Title: providerTitle(p), Enabled: s.Enabled(ctx, p)}
		for i := range ids {
			if ids[i].Provider == p {
				at := ids[i].CreatedAt
				b.Bound, b.Nickname, b.BoundAt = true, ids[i].Nickname, &at
			}
		}
		out = append(out, b)
	}
	return out, nil
}

// Unbind 解除绑定：二次验证登录密码。未绑定返回 404。
func (s *Service) Unbind(ctx context.Context, merchantID int64, provider, password, ip string) error {
	if !ValidProvider(provider) {
		return errProvider
	}
	if err := s.d.Account.Reauth(ctx, merchantID, password, ip); err != nil {
		return err
	}
	ok, err := store.IdentityDelete(ctx, s.d.Pool, merchantID, provider)
	if err != nil {
		return err
	}
	if !ok {
		return model.NotFound("尚未绑定%s", providerTitle(provider))
	}
	s.audit(ctx, merchantID, ip, ActionUnbind, map[string]any{"provider": provider})
	return nil
}

// AdminUnbind 由管理员解除商户的第三方绑定（审计由调用方以管理员身份写）。未绑定返回 404。
func (s *Service) AdminUnbind(ctx context.Context, merchantID int64, provider string) error {
	if !ValidProvider(provider) {
		return errProvider
	}
	ok, err := store.IdentityDelete(ctx, s.d.Pool, merchantID, provider)
	if err != nil {
		return err
	}
	if !ok {
		return model.NotFound("该商户尚未绑定%s", providerTitle(provider))
	}
	return nil
}

func truncateRunes(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) > n {
		r = r[:n]
	}
	return string(r)
}
