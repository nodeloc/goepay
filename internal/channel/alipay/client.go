package alipay

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
)

const defaultGateway = "https://openapi.alipay.com/gateway.do"

// config 是一次调用内解析出的通道参数，用完即弃（插件不缓存密钥）。
type config struct {
	appID     string
	sellerID  string
	gateway   string
	certMode  bool
	priv      *rsa.PrivateKey // 仅在需要加签时解析
	alipayPub *rsa.PublicKey
	appSN     string
	rootSN    string

	// appAuthToken 是第三方应用代商户调用时的商户授权令牌（服务商模式），为空表示自调用。
	appAuthToken string
}

// loadConfig 解析通道参数。needSign=false 时（验签回调）不解析应用私钥，
// 这样私钥配置有误也不影响接收通知。
func loadConfig(ch *channel.Channel, needSign bool) (*config, error) {
	if ch == nil {
		return nil, channel.NewError("", "通道参数缺失")
	}
	c := &config{
		appID:    chutil.Cfg(ch, "appid"),
		sellerID: chutil.Cfg(ch, "appmchid"),
		certMode: chutil.Cfg(ch, "sign_type") == "1",

		appAuthToken: chutil.Cfg(ch, "app_auth_token"),
	}
	if c.appID == "" {
		return nil, channel.NewError("", "应用APPID不能为空")
	}
	gw, err := chutil.BaseURL(chutil.Cfg(ch, "gateway_url"), defaultGateway)
	if err != nil {
		return nil, err
	}
	c.gateway = gw

	if c.certMode {
		alipayCert := chutil.Cfg(ch, "alipay_cert")
		if alipayCert == "" {
			return nil, channel.NewError("", "证书模式下支付宝公钥证书不能为空")
		}
		if c.alipayPub, err = chutil.RSAPublicKeyFromCert(alipayCert); err != nil {
			return nil, channel.NewError("", "支付宝公钥证书格式不正确")
		}
	} else {
		pub := chutil.Cfg(ch, "appkey")
		if pub == "" {
			return nil, channel.NewError("", "支付宝公钥不能为空")
		}
		if c.alipayPub, err = chutil.ParseRSAPublicKey(pub); err != nil {
			return nil, channel.NewError("", "支付宝公钥格式不正确")
		}
	}
	if !needSign {
		return c, nil
	}

	priv := chutil.Cfg(ch, "appsecret")
	if priv == "" {
		return nil, channel.NewError("", "应用私钥不能为空")
	}
	if c.priv, err = chutil.ParseRSAPrivateKey(priv); err != nil {
		return nil, channel.NewError("", "应用私钥格式不正确")
	}
	if c.certMode {
		if c.appSN, err = appCertSN(chutil.Cfg(ch, "app_cert")); err != nil {
			return nil, channel.NewError("", "应用公钥证书格式不正确")
		}
		if c.rootSN, err = rootCertSN(chutil.Cfg(ch, "root_cert")); err != nil {
			return nil, channel.NewError("", "支付宝根证书格式不正确")
		}
	}
	return c, nil
}

// signContent 生成待签名串：按 key 升序，剔除 sign、空白值与 skip 中的键，以 k=v 用 & 连接（值不做 URL 编码）。
func signContent(params url.Values, skip ...string) string {
	return chutil.SignString(chutil.Flatten(params), func(k, v string) bool {
		if k == "sign" || strings.TrimSpace(v) == "" {
			return true
		}
		for _, s := range skip {
			if k == s {
				return true
			}
		}
		return false
	})
}

// rsa2Sign 计算 SHA256WithRSA 签名（PKCS#1 v1.5，确定性），返回 base64。
func rsa2Sign(priv *rsa.PrivateKey, content string) (string, error) {
	h := sha256.Sum256([]byte(content))
	sig, err := rsa.SignPKCS1v15(nil, priv, crypto.SHA256, h[:])
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(sig), nil
}

// rsa2Verify 校验 SHA256WithRSA 签名。
func rsa2Verify(pub *rsa.PublicKey, content []byte, sign string) error {
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(sign))
	if err != nil {
		return err
	}
	h := sha256.Sum256(content)
	return rsa.VerifyPKCS1v15(pub, crypto.SHA256, h[:], sig)
}

// verifyParams 校验异步通知 / 同步跳转参数的签名（sign、sign_type 不参与签名）。
func verifyParams(pub *rsa.PublicKey, params url.Values) error {
	sign := params.Get("sign")
	if sign == "" {
		return errors.New("缺少签名")
	}
	if rsa2Verify(pub, []byte(signContent(params, "sign_type")), sign) != nil {
		return errors.New("签名验证失败")
	}
	return nil
}

// marshalBiz 序列化 biz_content：不转义 HTML 字符与中文，与官方 SDK 输出一致。
func marshalBiz(biz map[string]any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(biz); err != nil {
		return "", err
	}
	return strings.TrimRight(buf.String(), "\n"), nil
}

// buildParams 组装公共参数并加签。extra 为 notify_url / return_url 等顶层参数。
// 配置了商户授权令牌时带上公共参数 app_auth_token（第三方应用代商户调用）；所有业务请求都经过这里。
func (p *Plugin) buildParams(c *config, method string, biz map[string]any, extra map[string]string) (url.Values, error) {
	v := url.Values{}
	v.Set("app_id", c.appID)
	v.Set("method", method)
	v.Set("format", "JSON")
	v.Set("charset", "UTF-8")
	v.Set("sign_type", "RSA2")
	v.Set("timestamp", p.deps.Now().In(chutil.Beijing).Format("2006-01-02 15:04:05"))
	v.Set("version", "1.0")
	if c.certMode {
		v.Set("app_cert_sn", c.appSN)
		v.Set("alipay_root_cert_sn", c.rootSN)
	}
	if c.appAuthToken != "" {
		v.Set("app_auth_token", c.appAuthToken)
	}
	for k, val := range extra {
		if val != "" {
			v.Set(k, val)
		}
	}
	if biz != nil {
		s, err := marshalBiz(biz)
		if err != nil {
			return nil, err
		}
		v.Set("biz_content", s)
	}
	sign, err := rsa2Sign(c.priv, signContent(v))
	if err != nil {
		return nil, channel.NewError("", "签名失败，应用私钥不正确")
	}
	v.Set("sign", sign)
	return v, nil
}

// apiError 是支付宝明确返回的业务错误（HTTP 正常、code != 10000）。
type apiError struct {
	Code    string
	Msg     string
	SubCode string
	SubMsg  string
}

func (e *apiError) Error() string {
	if e.SubCode != "" {
		return "[" + e.SubCode + "]" + e.SubMsg
	}
	return "[" + e.Code + "]" + e.Msg
}

// code 返回最具体的错误码。
func (e *apiError) code() string { return chutil.FirstNonEmpty(e.SubCode, e.Code) }

// text 返回最具体的错误描述。
func (e *apiError) text() string { return chutil.FirstNonEmpty(e.SubMsg, e.Msg, "未知错误") }

// unknownOutcome 判断该错误是否意味着「上游处理结果未知」：
// 20000 为网关服务不可用，SYSTEM_ERROR / aop.unknow-error 为支付宝系统异常，官方要求用原单号查询或重试。
func (e *apiError) unknownOutcome() bool {
	if e.Code == "20000" {
		return true
	}
	return strings.HasSuffix(e.SubCode, "SYSTEM_ERROR") || strings.HasSuffix(e.SubCode, "unknow-error")
}

// asChannelError 转成可展示给商户的业务错误。
func asChannelError(prefix string, err error) error {
	var ae *apiError
	if errors.As(err, &ae) {
		return channel.NewError(ae.code(), prefix+ae.text())
	}
	return err
}

// response 是同步接口返回的业务节点。
type response map[string]json.RawMessage

// str 取字符串字段；非字符串值返回其 JSON 文本。
func (r response) str(key string) string {
	raw, ok := r[key]
	if !ok {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return string(raw)
}

// execute 调用支付宝同步接口：加签 → POST → 验签 → 返回业务节点。
// 返回 *apiError 表示上游明确的业务失败；*chutil.NetError 等其它错误表示结果未知。
func (p *Plugin) execute(ctx context.Context, c *config, method string, biz map[string]any, extra map[string]string) (response, error) {
	params, err := p.buildParams(c, method, biz, extra)
	if err != nil {
		return nil, err
	}
	status, body, err := chutil.PostForm(ctx, p.deps.HTTP, c.gateway+"?charset=UTF-8", params)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, &chutil.NetError{Err: errors.New("支付宝网关返回 HTTP " + http.StatusText(status))}
	}
	return parseResponse(c.alipayPub, method, body)
}

// parseResponse 解析并验签同步响应。
//
// 待验签内容是 xxx_response 节点的**原始 JSON 文本**（不能重新序列化），
// json.RawMessage 恰好保留原始字节。
func parseResponse(pub *rsa.PublicKey, method string, body []byte) (response, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil {
		return nil, &chutil.NetError{Err: errors.New("支付宝返回数据解析失败")}
	}
	nodeName := strings.ReplaceAll(method, ".", "_") + "_response"
	raw, ok := top[nodeName]
	if !ok {
		if raw, ok = top["error_response"]; !ok {
			return nil, &chutil.NetError{Err: errors.New("支付宝返回数据缺少业务节点")}
		}
	}
	var node response
	if err := json.Unmarshal(raw, &node); err != nil {
		return nil, &chutil.NetError{Err: errors.New("支付宝返回数据解析失败")}
	}
	var sign string
	if s, ok := top["sign"]; ok {
		_ = json.Unmarshal(s, &sign)
	}
	// alipay.system.oauth.token 等少数接口成功时没有 code 字段，这里统一按 code 判断业务结果。
	success := node.str("code") == "10000"

	if sign == "" {
		// 网关级错误（如应用未上线、签名错误）不带签名：可以作为失败展示，但绝不接受未签名的「成功」。
		if success {
			return nil, &chutil.NetError{Err: errors.New("支付宝返回数据缺少签名")}
		}
		return nil, nodeError(node)
	}
	if rsa2Verify(pub, raw, sign) != nil {
		// 部分网关会把 / 转义成 \/ 后再返回，签名是对未转义文本做的。
		unescaped := bytes.ReplaceAll(raw, []byte(`\/`), []byte(`/`))
		if rsa2Verify(pub, unescaped, sign) != nil {
			return nil, &chutil.NetError{Err: errors.New("对返回数据使用支付宝公钥验签失败，请检查支付宝公钥配置")}
		}
	}
	if !success {
		return nil, nodeError(node)
	}
	return node, nil
}

func nodeError(node response) *apiError {
	return &apiError{
		Code:    node.str("code"),
		Msg:     node.str("msg"),
		SubCode: node.str("sub_code"),
		SubMsg:  node.str("sub_msg"),
	}
}
