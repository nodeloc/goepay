package account

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/nodeloc/goepay/internal/db"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/secret"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/sign"
	"github.com/nodeloc/goepay/internal/store"
)

// ---------------------------------------------------------------- API 密钥

// MaskedAPIKey 返回密钥的掩码（首尾各 4 位），用于页面展示；解密失败或未设置时返回空串。
func (s *Service) MaskedAPIKey(m *model.Merchant) string {
	plain, err := s.d.Secret.Open(m.APIKey)
	if err != nil || plain == "" {
		return ""
	}
	return secret.Mask(plain, 4)
}

// RevealAPIKey 在二次验证登录密码后返回商户 MD5 密钥明文，并写审计日志。
func (s *Service) RevealAPIKey(ctx context.Context, merchantID int64, password, ip string) (string, error) {
	m, err := s.reauth(ctx, merchantID, password, ip)
	if err != nil {
		return "", err
	}
	plain, err := s.d.Secret.Open(m.APIKey)
	if err != nil {
		return "", fmt.Errorf("account: 商户密钥解密失败：%w", err)
	}
	s.audit(ctx, merchantID, ip, ActionKeyView, midStr(merchantID), nil)
	return plain, nil
}

// ResetAPIKey 在二次验证登录密码后重新生成商户 MD5 密钥：旧密钥立即失效，新密钥仅本次返回。
// 同时下线其它会话（可能是用旧密钥登录的），并广播商户缓存失效。
func (s *Service) ResetAPIKey(ctx context.Context, merchantID int64, password, ip, keepToken string) (string, error) {
	if _, err := s.reauth(ctx, merchantID, password, ip); err != nil {
		return "", err
	}
	key, err := GenerateAPIKey()
	if err != nil {
		return "", err
	}
	sealed, err := s.d.Secret.Seal(key)
	if err != nil {
		return "", err
	}
	if _, err := store.MerchantUpdate(ctx, s.d.Pool, merchantID, store.Fields{"api_key": sealed}); err != nil {
		return "", fmt.Errorf("account: 保存新密钥失败：%w", err)
	}
	s.invalidateMerchant(ctx, merchantID)
	s.revokeOthers(ctx, merchantID, keepToken)
	s.audit(ctx, merchantID, ip, ActionKeyReset, midStr(merchantID), nil)
	return key, nil
}

// SetPublicKey 设置 / 更换商户 RSA 公钥（V2 接口验签用）。接受 PEM 或 base64(DER)，必须是 2048~4096 位、指数 65537 的 RSA 公钥；
// 落库为规整后的 base64(PKIX DER)。传空串表示清除——仅当签名方式不是「仅 RSA」时允许。
func (s *Service) SetPublicKey(ctx context.Context, merchantID int64, publicKey, password, ip string) (*model.Merchant, error) {
	publicKey = strings.TrimSpace(publicKey)
	if len(publicKey) > 8192 {
		return nil, model.BadRequest("公钥内容过长")
	}
	norm := ""
	if publicKey != "" {
		var err error
		if norm, err = sign.NormalizePublicKey(publicKey); err != nil {
			switch {
			case errors.Is(err, sign.ErrWeakKey):
				return nil, model.BadRequest("RSA 公钥长度不足，至少需要 2048 位")
			case errors.Is(err, sign.ErrKeyTooLarge):
				return nil, model.BadRequest("RSA 公钥过长，最多支持 4096 位")
			case errors.Is(err, sign.ErrKeyExponent):
				return nil, model.BadRequest("RSA 公钥的指数必须是 65537（OpenSSL 等工具的默认值）")
			}
			return nil, model.BadRequest("不是合法的 RSA 公钥，请粘贴 PEM 或 Base64 格式的公钥")
		}
	}
	m, err := s.reauth(ctx, merchantID, password, ip)
	if err != nil {
		return nil, err
	}
	if norm == "" && m.KeyType == model.KeyTypeRSAOnly {
		return nil, model.Rejected("当前签名方式为「仅 RSA」，不能清除公钥；请先切换签名方式")
	}
	if _, err := store.MerchantUpdate(ctx, s.d.Pool, merchantID, store.Fields{"public_key": norm}); err != nil {
		return nil, fmt.Errorf("account: 保存公钥失败：%w", err)
	}
	s.invalidateMerchant(ctx, merchantID)
	s.audit(ctx, merchantID, ip, ActionPublicKey, midStr(merchantID), map[string]any{"cleared": norm == ""})
	return s.getMerchant(ctx, merchantID)
}

// SetKeyType 切换签名方式：0 允许 MD5 与 RSA；1 仅 RSA（需要已配置 RSA 公钥）。
func (s *Service) SetKeyType(ctx context.Context, merchantID int64, keyType int16, password, ip string) (*model.Merchant, error) {
	if keyType != model.KeyTypeAny && keyType != model.KeyTypeRSAOnly {
		return nil, model.BadRequest("签名方式取值无效")
	}
	m, err := s.reauth(ctx, merchantID, password, ip)
	if err != nil {
		return nil, err
	}
	if keyType == model.KeyTypeRSAOnly && m.PublicKey == "" {
		return nil, model.Rejected("请先配置商户 RSA 公钥，再切换为「仅 RSA」")
	}
	if m.KeyType != keyType {
		if _, err := store.MerchantUpdate(ctx, s.d.Pool, merchantID, store.Fields{"key_type": keyType}); err != nil {
			return nil, fmt.Errorf("account: 保存签名方式失败：%w", err)
		}
		s.invalidateMerchant(ctx, merchantID)
		s.audit(ctx, merchantID, ip, ActionKeyType, midStr(merchantID), map[string]any{"key_type": keyType})
		m.KeyType = keyType
	}
	return m, nil
}

// SetKeyLogin 开启 / 关闭「商户 ID + 密钥」登录（还受系统总开关 key_login_open 控制）。
func (s *Service) SetKeyLogin(ctx context.Context, merchantID int64, enabled bool, password, ip string) (*model.Merchant, error) {
	m, err := s.reauth(ctx, merchantID, password, ip)
	if err != nil {
		return nil, err
	}
	if enabled && !m.KeyLogin {
		if err := s.requireVerifiedEmail(ctx, m); err != nil {
			return nil, err
		}
	}
	if m.KeyLogin != enabled {
		if _, err := store.MerchantUpdate(ctx, s.d.Pool, merchantID, store.Fields{"key_login": enabled}); err != nil {
			return nil, fmt.Errorf("account: 保存密钥登录设置失败：%w", err)
		}
		s.audit(ctx, merchantID, ip, ActionKeyLogin, midStr(merchantID), map[string]any{"enabled": enabled})
		m.KeyLogin = enabled
	}
	return m, nil
}

// ---------------------------------------------------------------- 授权域名

// MaxDomains 是单个商户最多可登记的授权域名数。
const MaxDomains = 20

// Domains 返回商户的全部授权域名。
func (s *Service) Domains(ctx context.Context, merchantID int64) ([]model.MerchantDomain, error) {
	return store.DomainsOfMerchant(ctx, s.d.Pool, merchantID)
}

// AddDomain 提交一个授权域名（待审核）。输入可以带协议 / 端口 / 路径，落库为小写主机名。
func (s *Service) AddDomain(ctx context.Context, merchantID int64, input, ip string) (*model.MerchantDomain, error) {
	domain, err := NormalizeDomain(input)
	if err != nil {
		return nil, err
	}
	list, err := store.DomainsOfMerchant(ctx, s.d.Pool, merchantID)
	if err != nil {
		return nil, err
	}
	for _, d := range list {
		if d.Domain == domain {
			return nil, model.Conflict("该域名已提交过")
		}
	}
	if len(list) >= MaxDomains {
		return nil, model.Rejected("最多只能登记 %d 个授权域名，请先删除不再使用的域名", MaxDomains)
	}
	d := &model.MerchantDomain{MerchantID: merchantID, Domain: domain, Status: model.DomainPending}
	if err := store.DomainInsert(ctx, s.d.Pool, d); err != nil {
		if db.IsUniqueViolation(err) {
			return nil, model.Conflict("该域名已提交过")
		}
		return nil, fmt.Errorf("account: 保存授权域名失败：%w", err)
	}
	s.audit(ctx, merchantID, ip, ActionDomainAdd, domain, nil)
	return d, nil
}

// DeleteDomain 删除自己的授权域名；不属于该商户（或不存在）时返回 404。
func (s *Service) DeleteDomain(ctx context.Context, merchantID, id int64, ip string) error {
	d, err := store.DomainGet(ctx, s.d.Pool, id)
	if errors.Is(err, store.ErrNotFound) || (err == nil && d.MerchantID != merchantID) {
		return model.NotFound("域名不存在")
	}
	if err != nil {
		return err
	}
	hit, err := store.DomainDelete(ctx, s.d.Pool, id, merchantID)
	if err != nil {
		return err
	}
	if !hit {
		return model.NotFound("域名不存在")
	}
	s.invalidateMerchant(ctx, merchantID)
	s.audit(ctx, merchantID, ip, ActionDomainDelete, d.Domain, nil)
	return nil
}

// ---------------------------------------------------------------- 支付方式与费率

// PayRate 是某支付方式对该商户的可用性与费率。Rate 是商户分成比例（商户实得 = 订单金额 × Rate），
// FeeRate = 100% − Rate 即手续费率。通道费率不一致时给出区间（RateMin ≤ RateMax）。
type PayRate struct {
	PayTypeID int      `json:"pay_type_id"`
	Name      string   `json:"name"`      // 调用值：alipay / wxpay …
	ShowName  string   `json:"show_name"` // 显示名
	Device    int16    `json:"device"`    // 0 全部 1 PC 2 移动端
	Available bool     `json:"available"` // 当前是否有可用通道
	RateMin   money.BP `json:"rate_min"`
	RateMax   money.BP `json:"rate_max"`
	FeeMin    money.BP `json:"fee_rate_min"`
	FeeMax    money.BP `json:"fee_rate_max"`
}

// PayRates 返回商户可用的支付方式与费率（按商户组规则与通道费率推算，仅用于展示，实际以下单时选中的通道为准）。
func (s *Service) PayRates(ctx context.Context, merchantID int64) ([]PayRate, error) {
	m, err := s.getMerchant(ctx, merchantID)
	if err != nil {
		return nil, err
	}
	types, err := store.PayTypeList(ctx, s.d.Pool, true)
	if err != nil {
		return nil, err
	}
	rules, err := store.GroupRulesList(ctx, s.d.Pool, m.GroupID)
	if err != nil {
		return nil, err
	}
	ruleOf := map[int]*model.GroupPayRule{}
	for i := range rules {
		ruleOf[rules[i].PayTypeID] = &rules[i]
	}
	channels, err := store.ChannelsAll(ctx, s.d.Pool)
	if err != nil {
		return nil, err
	}
	chanByID := map[int64]*model.Channel{}
	chansOf := map[int][]*model.Channel{}
	for i := range channels {
		c := &channels[i]
		chanByID[c.ID] = c
		if c.Status == model.StatusOn {
			chansOf[c.PayTypeID] = append(chansOf[c.PayTypeID], c)
		}
	}
	rolls, err := store.RollsAll(ctx, s.d.Pool)
	if err != nil {
		return nil, err
	}
	rollByID := map[int64]*model.ChannelRoll{}
	for i := range rolls {
		rollByID[rolls[i].ID] = &rolls[i]
	}

	out := make([]PayRate, 0, len(types))
	for _, t := range types {
		pr := PayRate{PayTypeID: t.ID, Name: t.Name, ShowName: t.ShowName, Device: t.Device}
		rule := ruleOf[t.ID]
		var cands []*model.Channel
		switch {
		case rule == nil || rule.Mode == model.RuleAuto:
			cands = chansOf[t.ID]
		case rule.Mode == model.RuleChannel:
			if rule.ChannelID != nil {
				if c := chanByID[*rule.ChannelID]; c != nil && c.Status == model.StatusOn {
					cands = []*model.Channel{c}
				}
			}
		case rule.Mode == model.RuleRoll:
			if rule.RollID != nil {
				if r := rollByID[*rule.RollID]; r != nil && r.Status == model.StatusOn {
					for _, it := range r.Items {
						if c := chanByID[it.ChannelID]; c != nil && c.Status == model.StatusOn {
							cands = append(cands, c)
						}
					}
				}
			}
		}
		if (rule != nil && rule.Mode == model.RuleOff) || len(cands) == 0 {
			out = append(out, pr)
			continue
		}
		pr.Available = true
		if rule != nil && rule.RateBP != nil {
			pr.RateMin, pr.RateMax = *rule.RateBP, *rule.RateBP
		} else {
			pr.RateMin, pr.RateMax = cands[0].RateBP, cands[0].RateBP
			for _, c := range cands[1:] {
				pr.RateMin, pr.RateMax = min(pr.RateMin, c.RateBP), max(pr.RateMax, c.RateBP)
			}
		}
		pr.FeeMin, pr.FeeMax = money.FullBP-pr.RateMax, money.FullBP-pr.RateMin
		out = append(out, pr)
	}
	return out, nil
}

// PlatformPublicKey 返回平台 RSA 公钥（base64 DER 与 PEM 两种形式），商户用它校验 V2 接口响应与回调的签名。
func (s *Service) PlatformPublicKey(ctx context.Context) (b64, pem string) {
	b64 = s.d.Conf.PlatformPublicKey(ctx)
	if b64 == "" {
		return "", ""
	}
	pem, err := sign.ToPEM(b64, "PUBLIC KEY")
	if err != nil {
		return b64, ""
	}
	return b64, pem
}

// DomainCheckEnabled 返回系统是否开启了授权域名校验。
func (s *Service) DomainCheckEnabled(ctx context.Context) bool {
	return s.d.Conf.GetBool(ctx, sysconf.KeyDomainCheck)
}
