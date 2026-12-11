package wxpayn

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"strconv"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
)

// 本文件把本通道的 APIv3 基础设施（请求签名、应答验签、平台证书 / 微信支付公钥、敏感字段加解密、回调解密）
// 以导出方法的形式提供给支付以外的模块复用，例如服务商「特约商户进件」（internal/applyment/wxpaysp）。
// 这些方法不改变通道插件自身的任何行为。
//
// 返回约定与插件内部一致：
//   - *channel.Error：请求未发出（参数 / 配置问题）；
//   - IsDefinite(err) 为 true：上游明确拒绝（HTTP 4xx 且带标准错误体，且不属于「结果未知」的错误码）；
//   - 其它：网络错误、5xx、被限频、应答验签失败等，结果未知。

// API 以某个通道（商户号）的身份调用微信支付 APIv3。由 (*Plugin).API 创建，只在一次业务操作内使用，不要缓存。
type API struct {
	p *Plugin
	c *config
}

// API 解析通道参数并返回调用器。服务商模式的通道以服务商自己的商户号签名（子商户键被忽略）。
func (p *Plugin) API(ch *channel.Channel) (*API, error) {
	c, err := loadConfig(ch)
	if err != nil {
		return nil, err
	}
	return &API{p: p, c: c}, nil
}

// MchID 返回签名所用的商户号。
func (a *API) MchID() string { return a.c.mchID }

// AppID 返回通道配置的 AppID。
func (a *API) AppID() string { return a.c.appID }

// Call 调用 JSON 接口：签名 → 发送 → 应答验签 → 解析到 out（可为 nil）。
// path 为已转义的路径（如 /v3/applyment4sub/applyment/）；serial 为请求体含加密字段时 Encrypter 返回的公钥标识，可为空。
func (a *API) Call(ctx context.Context, method, path string, query url.Values, body any, serial string, out any) error {
	return a.p.call(ctx, a.c, request{method: method, path: path, query: query, body: body, serial: serial}, out)
}

// Encrypter 用于加密一个请求体里的多个敏感字段：同一请求内必须使用同一把公钥，并在 Wechatpay-Serial 头声明它。
type Encrypter struct {
	a      *API
	ctx    context.Context
	serial string
	inited bool
}

// Encrypter 返回本次请求使用的敏感字段加密器（首次加密时才获取公钥，平台证书模式下可能触发证书下载）。
func (a *API) Encrypter(ctx context.Context) *Encrypter { return &Encrypter{a: a, ctx: ctx} }

// Encrypt 用微信支付公钥 / 平台证书 RSA-OAEP 加密一个敏感字段；空串原样返回空串（可选字段不填）。
// 失败时请求尚未发出，返回 *channel.Error。
func (e *Encrypter) Encrypt(plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	ct, serial, err := e.a.p.encryptField(e.ctx, e.a.c, plain)
	if err != nil {
		return "", err
	}
	if e.inited && serial != e.serial {
		// 加密过程中平台证书恰好轮换：同一请求里的字段必须出自同一把公钥
		return "", channel.NewError("", "微信支付平台证书正在轮换，请稍后重试")
	}
	e.serial, e.inited = serial, true
	return ct, nil
}

// Serial 返回已使用的公钥标识（放入 Wechatpay-Serial 头）；没有加密过任何字段时为空。
func (e *Encrypter) Serial() string { return e.serial }

// Decrypt 用商户 API 私钥解密应答里的敏感字段（如进件查询返回的付款户名、账号）。
func (a *API) Decrypt(cipherText string) (string, error) {
	priv, err := a.c.signer()
	if err != nil {
		return "", err
	}
	return oaepDecrypt(priv, cipherText)
}

// UploadImage 调用 POST /v3/merchant/media/upload 上传图片（进件材料），返回 media_id。
// 微信要求 jpg / png / bmp，且不超过 5MB；签名覆盖的是 meta 的 JSON 文本而不是整个 multipart 请求体。
func (a *API) UploadImage(ctx context.Context, filename, contentType string, data []byte) (string, error) {
	const path = "/v3/merchant/media/upload"
	sum := sha256.Sum256(data)
	meta, err := json.Marshal(map[string]string{"filename": filename, "sha256": hex.EncodeToString(sum[:])})
	if err != nil {
		return "", err
	}
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	mh := textproto.MIMEHeader{}
	mh.Set("Content-Disposition", `form-data; name="meta"`)
	mh.Set("Content-Type", "application/json")
	pw, err := mw.CreatePart(mh)
	if err != nil {
		return "", err
	}
	_, _ = pw.Write(meta)
	fh := textproto.MIMEHeader{}
	fh.Set("Content-Disposition", `form-data; name="file"; filename="`+multipartEscape(filename)+`"`)
	fh.Set("Content-Type", contentType)
	if pw, err = mw.CreatePart(fh); err != nil {
		return "", err
	}
	_, _ = pw.Write(data)
	if err := mw.Close(); err != nil {
		return "", err
	}

	priv, err := a.c.signer()
	if err != nil {
		return "", err
	}
	ts := strconv.FormatInt(a.p.deps.Now().Unix(), 10)
	nonce := a.p.nonce()
	sig, err := signMessage(priv, http.MethodPost, path, ts, nonce, string(meta))
	if err != nil {
		return "", channel.NewError("", "签名失败，商户API私钥不正确")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.c.apiBase+path, &body)
	if err != nil {
		return "", channel.NewError("", "上游接口地址不合法")
	}
	req.Header.Set("Authorization", authSchema+` mchid="`+a.c.mchID+`",nonce_str="`+nonce+`",signature="`+sig+
		`",timestamp="`+ts+`",serial_no="`+a.c.serialNo+`"`)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "goepay-wxpayn")
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if a.c.pubKeyID != "" {
		req.Header.Set("Wechatpay-Serial", a.c.pubKeyID)
	}
	resp, err := chutil.DoFull(a.p.deps.HTTP, req)
	if err != nil {
		return "", err
	}
	if resp.Status < 200 || resp.Status > 299 {
		return "", parseAPIError(resp)
	}
	if err := a.p.verify(ctx, a.c, resp.Header, resp.Body); err != nil {
		return "", &chutil.NetError{Err: errors.New("微信支付应答验签失败：" + err.Error())}
	}
	var out struct {
		MediaID string `json:"media_id"`
	}
	if err := json.Unmarshal(resp.Body, &out); err != nil || out.MediaID == "" {
		return "", &chutil.NetError{Err: errors.New("微信支付返回数据解析失败")}
	}
	return out.MediaID, nil
}

// multipartEscape 转义文件名里的引号与反斜杠（与 mime/multipart 的处理一致）。
func multipartEscape(s string) string {
	var b bytes.Buffer
	for _, r := range s {
		if r == '"' || r == '\\' {
			b.WriteByte('\\')
		}
		if r == '\r' || r == '\n' {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// Event 是验签并解密后的回调通知。
type Event struct {
	ID           string
	EventType    string // 如 VIOLATION.PUNISH
	ResourceType string
	OriginalType string
	Summary      string
	Plain        []byte // resource 解密后的明文 JSON
}

// ParseNotify 校验回调签名（时间戳偏差、按 Wechatpay-Serial 选取公钥）并用 APIv3 密钥解密 resource。
// 返回错误时不要处理该通知（应答非 2xx 让微信重试或丢弃）。
func (a *API) ParseNotify(ctx context.Context, h http.Header, body []byte) (*Event, error) {
	if len(body) == 0 || len(body) > maxNotifySize {
		return nil, errors.New("报文为空或过大")
	}
	if err := a.p.verify(ctx, a.c, h, body); err != nil {
		return nil, errors.New("验签失败：" + err.Error())
	}
	var env struct {
		notifyEnvelope
		Summary string `json:"summary"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, errors.New("报文格式错误")
	}
	if env.Resource.Algorithm != "AEAD_AES_256_GCM" {
		return nil, errors.New("不支持的加密算法")
	}
	plain, err := aesGCMDecrypt(a.c.apiKey, env.Resource.Nonce, env.Resource.AssociatedData, env.Resource.Ciphertext)
	if err != nil {
		return nil, errors.New("通知内容解密失败，请检查商户APIv3密钥")
	}
	return &Event{ID: env.ID, EventType: env.EventType, ResourceType: env.ResourceType,
		OriginalType: env.Resource.OriginalType, Summary: env.Summary, Plain: plain}, nil
}

// NotifyAck 生成给微信的回调应答（2xx 表示已收到）。
func NotifyAck(status int, msg string) channel.Ack { return jsonAck(status, msg) }

// IsDefinite 判断 err 是否为上游明确的拒绝（可以放心地当作「没有受理」处理），并返回错误码与描述。
func IsDefinite(err error) (code, msg string, ok bool) {
	if ae := definiteFailure(err); ae != nil {
		return ae.Code, ae.Msg, true
	}
	return "", "", false
}

// IsNotFound 判断 err 是否为「资源不存在」（如按业务申请编号查询不到进件单）。
func IsNotFound(err error) bool {
	var ae *apiError
	return errors.As(err, &ae) && ae.notFound()
}
