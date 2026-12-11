// Package alipayauth 实现支付宝「第三方应用授权」进件：平台的第三方应用（服务商）获得商户授权后代其收款。
//
// 流程：
//  1. 提交：生成授权链接 {auth_url}?app_id=…&redirect_uri=…&state=…，状态为「待签约（待授权）」；
//  2. 商户用支付宝账号打开链接确认授权，支付宝把浏览器重定向到 redirect_uri（本平台 /applyment/notify/{id}），
//     带上 app_auth_code 与原样返回的 state；
//  3. 回调里校验 state（平台签发、不可伪造，能找回是哪一张申请）与 app_id，调用 alipay.open.auth.token.app
//     用授权码换取 app_auth_token，进件即「已完成」，并以 app_auth_token 覆盖关联通道参数创建子通道；
//  4. 查询进度：alipay.open.auth.token.app.query 检查令牌是否仍然有效，商户解除授权后置为「已冻结」。
//
// 关联的支付通道必须是「支付宝官方支付」，填写第三方应用自己的 APPID 与密钥；redirect_uri 需在支付宝开放平台
// 该应用的「授权回调地址」中登记。令牌只保存在加密的申请数据与子通道参数中，不会出现在接口输出与日志里。
package alipayauth

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"net/http"
	"net/url"
	"strings"

	"github.com/nodeloc/goepay/internal/applyment"
	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/alipay"
	"github.com/nodeloc/goepay/internal/channel/chutil"
)

// DefaultAuthURL 是支付宝第三方应用授权页地址。
const DefaultAuthURL = "https://openauth.alipay.com/oauth2/appToAppAuth.htm"

// MchTypeMerchant 是唯一的主体类型：已有支付宝商家账号的商户。
const MchTypeMerchant = "ALIPAY_MERCHANT"

// Plugin 是支付宝第三方应用授权进件插件。
type Plugin struct {
	ali  *alipay.Plugin
	deps channel.Deps
}

// New 创建插件。ali 为空时用 deps 新建一个 alipay 实例（复用其签名与验签工具）。
func New(deps channel.Deps, ali *alipay.Plugin) *Plugin {
	deps = deps.WithDefaults()
	if ali == nil {
		ali = alipay.New(deps)
	}
	return &Plugin{ali: ali, deps: deps}
}

var (
	_ applyment.Plugin   = (*Plugin)(nil)
	_ applyment.Notifier = (*Plugin)(nil)
)

// Info 返回插件描述。
func (p *Plugin) Info() applyment.Info {
	return applyment.Info{
		Name:           "alipay_auth",
		Title:          "支付宝第三方应用授权",
		ChannelPlugins: []string{"alipay"},
		Inputs: []channel.Input{
			{Key: "auth_url", Label: "授权页地址", Type: channel.InputText,
				Note: "可留空，默认 " + DefaultAuthURL + "；沙箱环境填写沙箱的授权页地址"},
		},
		MchTypes: []channel.Option{{Value: MchTypeMerchant, Label: "支付宝商家"}},
		Note: "关联的支付通道必须是「支付宝官方支付」，填写服务商第三方应用的 APPID 与密钥。" +
			"请在支付宝开放平台该应用的「授权回调地址」中登记本进件渠道的回调地址（详情页可见）。" +
			"商户确认授权后即完成进件，并自动创建带商户授权令牌的子通道。",
	}
}

// Form 返回进件表单：授权无需提交资料，只记录商户名称与联系信息。
func (p *Plugin) Form(_ context.Context, _ *applyment.Env, mchType string) (*applyment.Form, error) {
	if mchType != MchTypeMerchant {
		return nil, channel.NewError("", "不支持的主体类型")
	}
	return &applyment.Form{Steps: []applyment.Step{{Title: "商户信息", Fields: []applyment.Field{
		{Key: "tips", Label: "提交后会生成支付宝授权链接，请用商户的支付宝账号打开并确认授权。", Type: applyment.FieldTips},
		{Key: "merchant_name", Label: "商户名称", Type: applyment.FieldText, Required: true, MaxLen: 64},
		{Key: "contact_mobile", Label: "联系手机", Type: applyment.FieldText, Sensitive: true,
			Pattern: `^1\d{10}$`, PatternMsg: "请填写 11 位手机号码"},
	}}}}, nil
}

func authURL(env *applyment.Env) (string, error) {
	base := strings.TrimSpace(env.Cfg("auth_url"))
	if base == "" {
		return DefaultAuthURL, nil
	}
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return "", channel.NewError("", "授权页地址不正确")
	}
	return base, nil
}

// Submit 生成授权链接（不调用上游，结果总是明确的）。
func (p *Plugin) Submit(_ context.Context, req *applyment.SubmitRequest) (*applyment.Result, error) {
	if req == nil || req.App == nil || req.Env == nil || req.Env.State == nil {
		return nil, channel.NewError("", "进件申请不完整")
	}
	api, err := p.ali.API(req.Env.Channel)
	if err != nil {
		return nil, err
	}
	base, err := authURL(req.Env)
	if err != nil {
		return nil, err
	}
	if req.Env.NotifyURL == "" {
		return nil, channel.NewError("", "未配置站点地址，无法生成授权回调地址")
	}
	q := url.Values{}
	q.Set("app_id", api.AppID())
	q.Set("redirect_uri", req.Env.NotifyURL)
	q.Set("state", req.Env.State(req.App.ApplyNo))
	sep := "?"
	if strings.Contains(base, "?") {
		sep = "&"
	}
	link := base + sep + q.Encode()
	return &applyment.Result{Status: 3, SignURL: link, Ext: map[string]any{"sign_url": link}}, nil
}

// Operations 返回详情页的操作按钮。
func (p *Plugin) Operations(app *applyment.Application) []applyment.Operation {
	if app == nil {
		return nil
	}
	if u, _ := app.Ext["sign_url"].(string); u != "" && (app.Status == 3 || app.Status == 7) {
		return []applyment.Operation{{Key: "authorize", Label: "去授权", Type: "link", URL: u}}
	}
	return nil
}

// str 读取业务节点里的字符串字段。
func str(node map[string]json.RawMessage, key string) string {
	raw, ok := node[key]
	if !ok {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return strings.Trim(string(raw), `"`)
}

// Query 检查授权令牌是否仍然有效。还没有令牌（商户尚未授权）时保持待授权。
func (p *Plugin) Query(ctx context.Context, req *applyment.QueryRequest) (*applyment.Result, error) {
	if req == nil || req.App == nil {
		return nil, channel.NewError("", "进件申请不完整")
	}
	token := req.App.Secrets["app_auth_token"]
	if token == "" {
		return &applyment.Result{Status: 3}, nil
	}
	api, err := p.ali.API(req.Env.Channel)
	if err != nil {
		return nil, err
	}
	node, err := api.Execute(ctx, "alipay.open.auth.token.app.query", map[string]any{"app_auth_token": token})
	if err != nil {
		if code, msg, ok := alipay.IsDefinite(err); ok {
			if strings.Contains(code, "INVALID_APP_AUTH_TOKEN") || strings.Contains(code, "APP_AUTH_TOKEN_NOT_EXIST") {
				return &applyment.Result{Status: 7, Reason: "商户已解除授权或授权已失效，请重新授权"}, nil
			}
			return nil, channel.NewError(code, "查询失败："+msg)
		}
		return nil, err
	}
	if st := str(node, "status"); st != "" && st != "valid" {
		return &applyment.Result{Status: 7, Reason: "商户已解除授权或授权已失效，请重新授权"}, nil
	}
	res := &applyment.Result{Status: 4, SubConfig: map[string]string{"app_auth_token": token},
		Ext: map[string]any{"auth_end": str(node, "auth_end")}}
	if uid := str(node, "user_id"); uid != "" {
		res.SubMchID = uid
	}
	return res, nil
}

// tokenInfo 是换取令牌的结果。
type tokenInfo struct {
	UserID          string `json:"user_id"`
	AuthAppID       string `json:"auth_app_id"`
	AppAuthToken    string `json:"app_auth_token"`
	AppRefreshToken string `json:"app_refresh_token"`
}

// exchange 用授权码换取 app_auth_token。新版应答的令牌在 tokens 数组里，旧版直接在业务节点上。
func exchange(ctx context.Context, api *alipay.API, code string) (*tokenInfo, error) {
	node, err := api.Execute(ctx, "alipay.open.auth.token.app", map[string]any{"grant_type": "authorization_code", "code": code})
	if err != nil {
		return nil, err
	}
	var t tokenInfo
	if raw, ok := node["tokens"]; ok {
		var list []tokenInfo
		if err := json.Unmarshal(raw, &list); err != nil || len(list) == 0 {
			return nil, &chutil.NetError{Err: errors.New("支付宝返回的授权令牌格式不正确")}
		}
		t = list[0]
	} else {
		t = tokenInfo{UserID: str(node, "user_id"), AuthAppID: str(node, "auth_app_id"),
			AppAuthToken: str(node, "app_auth_token"), AppRefreshToken: str(node, "app_refresh_token")}
	}
	if t.AppAuthToken == "" {
		return nil, &chutil.NetError{Err: errors.New("支付宝未返回授权令牌")}
	}
	return &t, nil
}

// page 生成回调页面（浏览器直接看到的结果页）。
func page(status int, title, msg string) channel.Ack {
	body := `<!DOCTYPE html><html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">` +
		`<title>` + html.EscapeString(title) + `</title></head><body style="font-family:sans-serif;text-align:center;padding:48px 16px">` +
		`<h2>` + html.EscapeString(title) + `</h2><p>` + html.EscapeString(msg) + `</p></body></html>`
	return channel.Ack{Status: status, ContentType: "text/html; charset=utf-8", Body: []byte(body)}
}

// Notify 处理商户授权后浏览器回到平台的请求：校验 state 与 app_id，用授权码换取令牌。
func (p *Plugin) Notify(ctx context.Context, env *applyment.Env, req *channel.NotifyRequest) (*applyment.NotifyResult, error) {
	fail := func(status int, msg string, err error) (*applyment.NotifyResult, error) {
		return &applyment.NotifyResult{Ack: page(status, "授权未完成", msg)}, err
	}
	if req == nil || env == nil || env.CheckState == nil {
		return fail(http.StatusBadRequest, "请求不完整", errors.New("alipayauth: 请求不完整"))
	}
	q := req.Query
	code, state, appID := q.Get("app_auth_code"), q.Get("state"), q.Get("app_id")
	applyNo, ok := env.CheckState(state)
	if !ok || code == "" || len(code) > 128 {
		return fail(http.StatusBadRequest, "授权链接无效或已过期，请回到商户中心重新发起授权", errors.New("alipayauth: state 校验失败"))
	}
	api, err := p.ali.API(env.Channel)
	if err != nil {
		return fail(http.StatusInternalServerError, "进件渠道配置错误，请联系平台", err)
	}
	if appID != "" && appID != api.AppID() {
		return fail(http.StatusBadRequest, "授权的应用与平台配置不一致", errors.New("alipayauth: app_id 不一致"))
	}
	t, err := exchange(ctx, api, code)
	if err != nil {
		if _, msg, ok := alipay.IsDefinite(err); ok {
			return fail(http.StatusOK, "支付宝拒绝了授权码："+msg+"。请回到商户中心重新发起授权", err)
		}
		return fail(http.StatusOK, "暂时无法确认授权结果，请稍后回到商户中心重新发起授权", err)
	}
	return &applyment.NotifyResult{
		Ack:     page(http.StatusOK, "授权成功", "已完成支付宝授权，可以关闭本页面并回到商户中心查看。"),
		ApplyNo: applyNo,
		Update: &applyment.Result{
			Status: 4, SubMchID: t.UserID,
			Ext:       map[string]any{"auth_app_id": t.AuthAppID},
			Secrets:   map[string]string{"app_auth_token": t.AppAuthToken, "app_refresh_token": t.AppRefreshToken},
			SubConfig: map[string]string{"app_auth_token": t.AppAuthToken},
		},
	}, nil
}
