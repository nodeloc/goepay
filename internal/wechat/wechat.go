// Package wechat 提供微信公众号网页授权与小程序登录的最小实现：只为支付流程拿到 openid。
//
// 全部是无状态函数；接口基础地址可通过 Client 注入（测试或走反向代理时使用）。
// appsecret 会出现在请求 URL 的 query 里，因此本包返回的错误一律不包含 URL。
package wechat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

const (
	defaultOpenBase = "https://open.weixin.qq.com"
	defaultAPIBase  = "https://api.weixin.qq.com"
	maxBody         = 64 << 10
)

// Client 持有接口基础地址。零值即可使用（指向微信官方地址）。
type Client struct {
	OpenBase string // 网页授权页所在域，默认 https://open.weixin.qq.com
	APIBase  string // 服务端接口所在域，默认 https://api.weixin.qq.com
}

// Default 是包级函数使用的客户端。
var Default = Client{}

// Error 是微信接口返回的业务错误（errcode != 0）。
type Error struct {
	Code int
	Msg  string
}

func (e *Error) Error() string { return fmt.Sprintf("微信接口错误 [%d]%s", e.Code, e.Msg) }

// Session 是小程序 code2Session 的结果。
type Session struct {
	OpenID     string
	SessionKey string
	UnionID    string
}

func base(v, def string) string {
	if v = strings.TrimRight(strings.TrimSpace(v), "/"); v != "" {
		return v
	}
	return def
}

// AuthorizeURL 生成公众号网页授权（静默授权 snsapi_base）的跳转地址。
// 买家在微信内打开后会带着 code 与 state 跳回 redirectURI。
//
// 微信对授权链接做严格匹配，参数必须按 appid、redirect_uri、response_type、scope、state 的顺序出现，
// 并以 #wechat_redirect 结尾，所以这里手工拼接而不用 url.Values（它会按字母序重排）。
func (c Client) AuthorizeURL(appid, redirectURI, state string) string {
	return base(c.OpenBase, defaultOpenBase) + "/connect/oauth2/authorize" +
		"?appid=" + url.QueryEscape(appid) +
		"&redirect_uri=" + url.QueryEscape(redirectURI) +
		"&response_type=code&scope=snsapi_base" +
		"&state=" + url.QueryEscape(state) +
		"#wechat_redirect"
}

// CodeToOpenID 用网页授权回调带回的 code 换取买家在该公众号下的 openid。code 只能使用一次。
func (c Client) CodeToOpenID(ctx context.Context, httpClient *http.Client, appid, secret, code string) (string, error) {
	if appid == "" || secret == "" || code == "" {
		return "", errors.New("wechat: appid、secret、code 均不能为空")
	}
	q := url.Values{}
	q.Set("appid", appid)
	q.Set("secret", secret)
	q.Set("code", code)
	q.Set("grant_type", "authorization_code")
	var out struct {
		OpenID  string `json:"openid"`
		ErrCode int    `json:"errcode"`
		ErrMsg  string `json:"errmsg"`
	}
	if err := getJSON(ctx, httpClient, base(c.APIBase, defaultAPIBase)+"/sns/oauth2/access_token?"+q.Encode(), &out); err != nil {
		return "", err
	}
	if out.ErrCode != 0 {
		return "", &Error{Code: out.ErrCode, Msg: out.ErrMsg}
	}
	if out.OpenID == "" {
		return "", errors.New("wechat: 接口未返回 openid")
	}
	return out.OpenID, nil
}

// Code2Session 用小程序 wx.login 得到的 code 换取 openid 与 session_key。
func (c Client) Code2Session(ctx context.Context, httpClient *http.Client, appid, secret, jsCode string) (*Session, error) {
	if appid == "" || secret == "" || jsCode == "" {
		return nil, errors.New("wechat: appid、secret、code 均不能为空")
	}
	q := url.Values{}
	q.Set("appid", appid)
	q.Set("secret", secret)
	q.Set("js_code", jsCode)
	q.Set("grant_type", "authorization_code")
	var out struct {
		OpenID     string `json:"openid"`
		SessionKey string `json:"session_key"`
		UnionID    string `json:"unionid"`
		ErrCode    int    `json:"errcode"`
		ErrMsg     string `json:"errmsg"`
	}
	if err := getJSON(ctx, httpClient, base(c.APIBase, defaultAPIBase)+"/sns/jscode2session?"+q.Encode(), &out); err != nil {
		return nil, err
	}
	if out.ErrCode != 0 {
		return nil, &Error{Code: out.ErrCode, Msg: out.ErrMsg}
	}
	if out.OpenID == "" {
		return nil, errors.New("wechat: 接口未返回 openid")
	}
	return &Session{OpenID: out.OpenID, SessionKey: out.SessionKey, UnionID: out.UnionID}, nil
}

// AuthorizeURL 使用默认地址生成公众号网页授权跳转地址。
func AuthorizeURL(appid, redirectURI, state string) string {
	return Default.AuthorizeURL(appid, redirectURI, state)
}

// CodeToOpenID 使用默认地址换取 openid。
func CodeToOpenID(ctx context.Context, httpClient *http.Client, appid, secret, code string) (string, error) {
	return Default.CodeToOpenID(ctx, httpClient, appid, secret, code)
}

// Code2Session 使用默认地址完成小程序登录。
func Code2Session(ctx context.Context, httpClient *http.Client, appid, secret, jsCode string) (*Session, error) {
	return Default.Code2Session(ctx, httpClient, appid, secret, jsCode)
}

// getJSON 发起 GET 并解析 JSON。错误信息刻意不带 URL（其中含 appsecret）。
func getJSON(ctx context.Context, httpClient *http.Client, rawURL string, out any) error {
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return errors.New("wechat: 接口地址不合法")
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("wechat: 请求微信接口失败: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return fmt.Errorf("wechat: 读取微信接口响应失败: %w", err)
	}
	if len(body) > maxBody {
		return errors.New("wechat: 微信接口响应过大")
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("wechat: 微信接口返回 HTTP %d", resp.StatusCode)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return errors.New("wechat: 微信接口返回数据解析失败")
	}
	return nil
}
