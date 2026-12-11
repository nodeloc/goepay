package oauthlogin

import (
	"bytes"
	"context"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/sign"
)

// 支付宝登录（开放平台网页授权）。与支付通道完全独立：使用系统设置里单独配置的应用（oauth_alipay_*）。
//
//  1. 授权页：{授权基础地址}/oauth2/publicAppAuthorize.htm?app_id&scope&redirect_uri&state
//     scope=auth_base 静默授权只拿 user_id；auth_user 需用户确认，可再取昵称；
//  2. alipay.system.oauth.token（grant_type=authorization_code, code=auth_code）换取 user_id / open_id 与 access_token；
//  3. 可选 alipay.user.info.share（auth_token=access_token）取昵称。
//
// 请求签名：除 sign 外全部参数按名称升序、k=v 用 & 连接（值不编码），SHA256WithRSA（RSA2）；
// 响应验签：对 xxx_response 节点的原始 JSON 文本验签；未签名的成功响应一律拒绝。

const (
	defaultAlipayAuthBase = "https://openauth.alipay.com"
	alipayMaxBody         = 64 << 10
)

type alipayConf struct {
	appID   string
	gateway string
	priv    *rsa.PrivateKey
	pub     *rsa.PublicKey
	scope   string
}

func (s *Service) alipayConf(ctx context.Context) (*alipayConf, error) {
	c := s.d.Conf
	ac := &alipayConf{
		appID:   strings.TrimSpace(c.GetString(ctx, sysconf.KeyOAuthAlipayAppID)),
		gateway: strings.TrimSpace(c.GetString(ctx, sysconf.KeyOAuthAlipayGateway)),
		scope:   "auth_base",
	}
	if ac.appID == "" {
		return nil, errors.New("未配置应用 APPID")
	}
	if ac.gateway == "" {
		ac.gateway = "https://openapi.alipay.com/gateway.do"
	}
	priv, err := sign.ParsePrivateKey(c.GetString(ctx, sysconf.KeyOAuthAlipayPrivateKey))
	if err != nil {
		return nil, errors.New("应用私钥格式不正确")
	}
	pub, err := sign.ParsePublicKey(c.GetString(ctx, sysconf.KeyOAuthAlipayPublicKey))
	if err != nil {
		return nil, errors.New("支付宝公钥格式不正确")
	}
	ac.priv, ac.pub = priv, pub
	if c.GetBool(ctx, sysconf.KeyOAuthAlipayUserInfo) {
		ac.scope = "auth_user"
	}
	return ac, nil
}

// alipayAuthorizeURL 生成支付宝授权页地址。
func (s *Service) alipayAuthorizeURL(ac *alipayConf, redirectURI, state string) string {
	s.mu.RLock()
	base := s.alipayAuth
	s.mu.RUnlock()
	if base == "" {
		base = defaultAlipayAuthBase
	}
	q := url.Values{}
	q.Set("app_id", ac.appID)
	q.Set("scope", ac.scope)
	q.Set("redirect_uri", redirectURI)
	q.Set("state", state)
	return strings.TrimRight(base, "/") + "/oauth2/publicAppAuthorize.htm?" + q.Encode()
}

// alipaySignContent 生成请求待签名串：剔除 sign 与空值，按名称升序 k=v 用 & 连接。
func alipaySignContent(v url.Values) string {
	keys := make([]string, 0, len(v))
	for k := range v {
		if k == "sign" || v.Get(k) == "" {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for i, k := range keys {
		if i > 0 {
			b.WriteByte('&')
		}
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(v.Get(k))
	}
	return b.String()
}

// alipayError 是支付宝明确返回的业务失败。
type alipayError struct{ Code, Msg, SubCode, SubMsg string }

func (e *alipayError) Error() string {
	if e.SubCode != "" {
		return "[" + e.SubCode + "]" + e.SubMsg
	}
	return "[" + e.Code + "]" + e.Msg
}

// alipayCall 调用支付宝网关：加签 → POST → 验签 → 返回业务节点。
func (s *Service) alipayCall(ctx context.Context, ac *alipayConf, method string, extra map[string]string) (map[string]json.RawMessage, error) {
	v := url.Values{}
	v.Set("app_id", ac.appID)
	v.Set("method", method)
	v.Set("format", "JSON")
	v.Set("charset", "UTF-8")
	v.Set("sign_type", "RSA2")
	v.Set("timestamp", s.d.Now().In(model.Location).Format("2006-01-02 15:04:05"))
	v.Set("version", "1.0")
	for k, val := range extra {
		v.Set(k, val)
	}
	sig, err := sign.RSASign(alipaySignContent(v), ac.priv)
	if err != nil {
		return nil, errors.New("支付宝请求签名失败，请检查应用私钥")
	}
	v.Set("sign", sig)

	endpoint := ac.gateway
	if strings.Contains(endpoint, "?") {
		endpoint += "&charset=UTF-8"
	} else {
		endpoint += "?charset=UTF-8"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(v.Encode()))
	if err != nil {
		return nil, errors.New("支付宝网关地址不合法")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded;charset=utf-8")
	client := s.d.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) && ue.Timeout() {
			return nil, errors.New("请求支付宝网关超时")
		}
		return nil, errors.New("请求支付宝网关失败")
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, alipayMaxBody))
	if err != nil {
		return nil, errors.New("读取支付宝响应失败")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New("支付宝网关返回 HTTP " + http.StatusText(resp.StatusCode))
	}
	return parseAlipayResponse(ac.pub, method, body)
}

// parseAlipayResponse 解析并验签同步响应（待验签内容是业务节点的原始 JSON 文本）。
func parseAlipayResponse(pub *rsa.PublicKey, method string, body []byte) (map[string]json.RawMessage, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil {
		return nil, errors.New("支付宝返回数据解析失败")
	}
	raw, ok := top[strings.ReplaceAll(method, ".", "_")+"_response"]
	if !ok {
		if raw, ok = top["error_response"]; !ok {
			return nil, errors.New("支付宝返回数据缺少业务节点")
		}
	}
	var node map[string]json.RawMessage
	if err := json.Unmarshal(raw, &node); err != nil {
		return nil, errors.New("支付宝返回数据解析失败")
	}
	var sig string
	if rawSig, ok := top["sign"]; ok {
		_ = json.Unmarshal(rawSig, &sig)
	}
	// alipay.system.oauth.token 成功时没有 code 字段：以是否带业务错误码判断
	code := nodeStr(node, "code")
	failed := (code != "" && code != "10000") || nodeStr(node, "sub_code") != ""
	if sig == "" {
		if !failed {
			return nil, errors.New("支付宝返回数据缺少签名")
		}
		return nil, nodeError(node)
	}
	if sign.RSAVerify(string(raw), sig, pub) != nil {
		// 部分网关会把 / 转义成 \/ 后再返回，签名是对未转义文本做的
		if sign.RSAVerify(string(bytes.ReplaceAll(raw, []byte(`\/`), []byte(`/`))), sig, pub) != nil {
			return nil, errors.New("支付宝返回数据验签失败，请检查支付宝公钥配置")
		}
	}
	if failed {
		return nil, nodeError(node)
	}
	return node, nil
}

func nodeStr(node map[string]json.RawMessage, key string) string {
	raw, ok := node[key]
	if !ok {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return string(raw)
}

func nodeError(node map[string]json.RawMessage) *alipayError {
	return &alipayError{Code: nodeStr(node, "code"), Msg: nodeStr(node, "msg"), SubCode: nodeStr(node, "sub_code"), SubMsg: nodeStr(node, "sub_msg")}
}

// alipayIdentity 用 auth_code 换取支付宝用户标识（user_id 优先，其次 open_id）与可选昵称。
func (s *Service) alipayIdentity(ctx context.Context, ac *alipayConf, code string) (openID, nickname string, err error) {
	node, err := s.alipayCall(ctx, ac, "alipay.system.oauth.token", map[string]string{
		"grant_type": "authorization_code", "code": code,
	})
	if err != nil {
		return "", "", err
	}
	openID = nodeStr(node, "user_id")
	if openID == "" {
		openID = nodeStr(node, "open_id")
	}
	if openID == "" {
		return "", "", errors.New("支付宝未返回用户标识")
	}
	if ac.scope == "auth_user" {
		if token := nodeStr(node, "access_token"); token != "" {
			info, ierr := s.alipayCall(ctx, ac, "alipay.user.info.share", map[string]string{"auth_token": token})
			if ierr != nil {
				// 昵称只是展示用：取不到不影响登录
				s.d.Logger.WarnContext(ctx, "oauthlogin: 获取支付宝昵称失败", "err", ierr)
			} else {
				nickname = nodeStr(info, "nick_name")
			}
		}
	}
	return openID, nickname, nil
}
