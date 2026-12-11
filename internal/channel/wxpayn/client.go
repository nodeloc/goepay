package wxpayn

import (
	"bytes"
	"context"
	"crypto"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
	"github.com/nodeloc/goepay/internal/money"
)

const (
	defaultAPIBase = "https://api.mch.weixin.qq.com"
	authSchema     = "WECHATPAY2-SHA256-RSA2048"
	pubKeyIDPrefix = "PUB_KEY_ID_"

	// maxClockSkew 是应答 / 回调时间戳与本机时间允许的最大偏差，超过即拒绝（防重放）。
	maxClockSkew = 5 * time.Minute
)

// config 是一次调用内解析出的通道参数，用完即弃（插件不缓存商户密钥）。
type config struct {
	appID    string
	mchID    string
	apiKey   []byte // APIv3 密钥
	serialNo string // 商户 API 证书序列号
	privText string
	priv     *rsa.PrivateKey // 首次需要签名时才解析，见 signer
	pubKeyID string          // 微信支付公钥 ID；为空表示平台证书模式
	pub      *rsa.PublicKey  // 微信支付公钥
	apiBase  string

	sceneID     string
	sceneReport string

	// 服务商模式（见 partner.go）。spMode 为 false 时 subMchID / subAppID 恒为空。
	spMode   bool
	subMchID string
	subAppID string
}

// loadConfig 解析通道参数。商户私钥在首次签名时才解析：
// 公钥模式下验签回调不需要私钥，私钥配置有误也不影响接收通知。
func loadConfig(ch *channel.Channel) (*config, error) {
	if ch == nil {
		return nil, channel.NewError("", "通道参数缺失")
	}
	c := &config{
		appID:       chutil.Cfg(ch, "appid"),
		mchID:       chutil.Cfg(ch, "appmchid"),
		apiKey:      []byte(chutil.Cfg(ch, "apiv3_key")),
		serialNo:    chutil.Cfg(ch, "mch_serial_no"),
		privText:    chutil.Cfg(ch, "mch_private_key"),
		pubKeyID:    chutil.Cfg(ch, "wechatpay_public_key_id"),
		sceneID:     chutil.Cfg(ch, "transfer_scene_id"),
		sceneReport: chutil.Cfg(ch, "transfer_scene_report"),
	}
	switch {
	case c.appID == "":
		return nil, channel.NewError("", "应用APPID不能为空")
	case c.mchID == "":
		return nil, channel.NewError("", "商户号不能为空")
	case len(c.apiKey) == 0:
		return nil, channel.NewError("", "商户APIv3密钥不能为空")
	case len(c.apiKey) != 32:
		return nil, channel.NewError("", "商户APIv3密钥必须是 32 位")
	}
	pubText := chutil.Cfg(ch, "wechatpay_public_key")
	switch {
	case c.pubKeyID != "":
		if !strings.HasPrefix(c.pubKeyID, pubKeyIDPrefix) {
			return nil, channel.NewError("", "微信支付公钥ID应以 "+pubKeyIDPrefix+" 开头")
		}
		if pubText == "" {
			return nil, channel.NewError("", "填写了微信支付公钥ID时，微信支付公钥不能为空")
		}
		pub, err := chutil.ParseRSAPublicKey(pubText)
		if err != nil {
			return nil, channel.NewError("", "微信支付公钥格式不正确")
		}
		c.pub = pub
	case pubText != "":
		return nil, channel.NewError("", "填写了微信支付公钥时，必须同时填写微信支付公钥ID")
	}
	if err := c.loadPartner(ch); err != nil {
		return nil, err
	}
	base, err := chutil.BaseURL(chutil.Cfg(ch, "api_base"), defaultAPIBase)
	if err != nil {
		return nil, err
	}
	c.apiBase = strings.TrimRight(base, "/")
	return c, nil
}

// signer 返回商户 API 私钥（惰性解析）。
func (c *config) signer() (*rsa.PrivateKey, error) {
	if c.priv != nil {
		return c.priv, nil
	}
	switch {
	case c.serialNo == "":
		return nil, channel.NewError("", "商户API证书序列号不能为空")
	case c.privText == "":
		return nil, channel.NewError("", "商户API私钥不能为空")
	}
	k, err := chutil.ParseRSAPrivateKey(c.privText)
	if err != nil {
		return nil, channel.NewError("", "商户API私钥格式不正确")
	}
	c.priv = k
	return k, nil
}

// 金额换算：微信以「分」为单位的整数，与 money.Amount 的内部表示一致，全程不经过浮点。
func fen(a money.Amount) int64 { return int64(a) }

func parseFen(n int64) (money.Amount, error) {
	if n < 0 || money.Amount(n) > money.MaxAmount {
		return 0, errors.New("wxpayn: 上游返回的金额超出范围")
	}
	return money.Amount(n), nil
}

// truncateRunes 把 s 截断到不超过 n 个字符（微信的描述类字段按字符数限长）。
func truncateRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// ---------------------------------------------------------------- 签名与加解密

// signMessage 计算 SHA256-RSA2048 签名：各部分以换行连接并以换行结尾，PKCS#1 v1.5，返回 base64。
func signMessage(priv *rsa.PrivateKey, parts ...string) (string, error) {
	h := sha256.Sum256([]byte(strings.Join(parts, "\n") + "\n"))
	sig, err := rsa.SignPKCS1v15(nil, priv, crypto.SHA256, h[:])
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(sig), nil
}

// verifyMessage 校验 signMessage 格式的签名。
func verifyMessage(pub *rsa.PublicKey, signature string, parts ...string) bool {
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(signature))
	if err != nil {
		return false
	}
	h := sha256.Sum256([]byte(strings.Join(parts, "\n") + "\n"))
	return rsa.VerifyPKCS1v15(pub, crypto.SHA256, h[:], sig) == nil
}

// oaepEncrypt 用微信支付公钥 / 平台证书公钥加密敏感字段（RSA-OAEP，SHA-1，微信的固定约定），返回 base64。
func oaepEncrypt(pub *rsa.PublicKey, plain string) (string, error) {
	ct, err := rsa.EncryptOAEP(sha1.New(), rand.Reader, pub, []byte(plain), nil)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(ct), nil
}

// oaepDecrypt 用商户私钥解密微信下发的敏感字段（如投诉人手机号）。
func oaepDecrypt(priv *rsa.PrivateKey, cipherText string) (string, error) {
	ct, err := base64.StdEncoding.DecodeString(strings.TrimSpace(cipherText))
	if err != nil {
		return "", err
	}
	plain, err := rsa.DecryptOAEP(sha1.New(), nil, priv, ct, nil)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

// aesGCMDecrypt 用 APIv3 密钥解密 AEAD_AES_256_GCM 密文（回调 resource、平台证书）。
// 密文末尾 16 字节是认证标签：解密成功即证明内容出自持有 APIv3 密钥的一方且未被篡改。
func aesGCMDecrypt(key []byte, nonce, associatedData, cipherText string) ([]byte, error) {
	ct, err := base64.StdEncoding.DecodeString(cipherText)
	if err != nil {
		return nil, errors.New("密文不是合法的 base64")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, errors.New("APIv3 密钥长度不正确")
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	if len(nonce) != gcm.NonceSize() || len(ct) <= gcm.Overhead() {
		return nil, errors.New("密文格式不正确")
	}
	plain, err := gcm.Open(nil, []byte(nonce), ct, []byte(associatedData))
	if err != nil {
		return nil, errors.New("解密失败")
	}
	return plain, nil
}

// ---------------------------------------------------------------- 错误

// apiError 是微信明确返回的失败（HTTP 非 2xx 且带 code / message）。
type apiError struct {
	Status int
	Code   string
	Msg    string
}

func (e *apiError) Error() string { return "[" + e.Code + "]" + e.Msg }

// is 判断错误码是否为其中之一。
func (e *apiError) is(codes ...string) bool {
	for _, c := range codes {
		if e.Code == c {
			return true
		}
	}
	return false
}

// unknownOutcome 判断该错误是否意味着「上游处理结果未知」：5xx 与系统类错误码，官方要求用原单号、原参数重试；
// 被限频（429）时请求是否已进入处理同样无法确认，资金类操作一律从严按未知处理。
func (e *apiError) unknownOutcome() bool {
	if e.Status >= 500 || e.Status == http.StatusTooManyRequests {
		return true
	}
	return e.is("SYSTEM_ERROR", "SYSTEMERROR", "BANK_ERROR", "BANKERROR", "FREQUENCY_LIMITED", "RATELIMIT_EXCEEDED")
}

// notFound 判断是否为「资源不存在」。
func (e *apiError) notFound() bool {
	return e.Status == http.StatusNotFound || e.is("RESOURCE_NOT_EXISTS", "NOT_FOUND", "ORDER_NOT_EXIST", "ORDERNOTEXIST")
}

// asChannelError 把上游明确的失败转成可展示给商户的业务错误；其它错误原样返回。
func asChannelError(prefix string, err error) error {
	var ae *apiError
	if errors.As(err, &ae) {
		return channel.NewError(ae.Code, prefix+ae.Msg)
	}
	return err
}

// definiteFailure 返回上游明确的失败（排除结果未知的情形）；不是则返回 nil。
func definiteFailure(err error) *apiError {
	var ae *apiError
	if errors.As(err, &ae) && !ae.unknownOutcome() {
		return ae
	}
	return nil
}

// notSent 把「业务请求发出之前」的准备阶段错误（如下载平台证书失败）统一成可展示的业务错误，
// 这样调用方不会把它误判为结果未知。
func notSent(prefix string, err error) error {
	var ce *channel.Error
	if errors.As(err, &ce) {
		return ce
	}
	return channel.NewError("", prefix+err.Error())
}

// ---------------------------------------------------------------- HTTP

// request 描述一次接口调用。
type request struct {
	method string
	path   string     // 已转义的路径（参与签名），如 /v3/pay/transactions/native
	query  url.Values // 可为空
	body   any        // 非 nil 时序列化为 JSON
	serial string     // 请求体含加密字段时，加密所用公钥的标识（放入 Wechatpay-Serial 头）
}

// do 签名并发送请求，返回原始应答（不验签、不判断状态码）。
func (p *Plugin) do(ctx context.Context, c *config, r request) (*chutil.Response, error) {
	priv, err := c.signer()
	if err != nil {
		return nil, err
	}
	var payload []byte
	if r.body != nil {
		if payload, err = json.Marshal(r.body); err != nil {
			return nil, err
		}
	}
	target := r.path
	if len(r.query) > 0 {
		target += "?" + r.query.Encode()
	}
	ts := strconv.FormatInt(p.deps.Now().Unix(), 10)
	nonce := p.nonce()
	sig, err := signMessage(priv, r.method, target, ts, nonce, string(payload))
	if err != nil {
		return nil, channel.NewError("", "签名失败，商户API私钥不正确")
	}
	req, err := http.NewRequestWithContext(ctx, r.method, c.apiBase+target, bytes.NewReader(payload))
	if err != nil {
		return nil, channel.NewError("", "上游接口地址不合法")
	}
	req.Header.Set("Authorization", authSchema+` mchid="`+c.mchID+`",nonce_str="`+nonce+`",signature="`+sig+
		`",timestamp="`+ts+`",serial_no="`+c.serialNo+`"`)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "goepay-wxpayn")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	// 公钥模式下每个请求都声明公钥 ID，微信据此用同一把公钥对应答签名。
	if serial := chutil.FirstNonEmpty(r.serial, c.pubKeyID); serial != "" {
		req.Header.Set("Wechatpay-Serial", serial)
	}
	return chutil.DoFull(p.deps.HTTP, req)
}

// parseAPIError 解析非 2xx 应答。带标准错误体的是上游明确的失败；否则（网关页面等）按结果未知处理。
func parseAPIError(resp *chutil.Response) error {
	var e struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if json.Unmarshal(resp.Body, &e) != nil || e.Code == "" {
		return &chutil.NetError{Err: errors.New("微信支付接口返回 HTTP " + strconv.Itoa(resp.Status))}
	}
	return &apiError{Status: resp.Status, Code: e.Code, Msg: chutil.FirstNonEmpty(e.Message, "未知错误")}
}

// call 调用接口：签名 → 发送 → 判断状态码 → 应答验签 → 解析到 out（可为 nil）。
// 返回 *apiError 表示上游明确的失败；*chutil.NetError 表示结果未知。
func (p *Plugin) call(ctx context.Context, c *config, r request, out any) error {
	resp, err := p.do(ctx, c, r)
	if err != nil {
		return err
	}
	if resp.Status < 200 || resp.Status > 299 {
		return parseAPIError(resp)
	}
	// 请求已被受理，此后的任何异常都只能算「结果未知」。
	if err := p.verify(ctx, c, resp.Header, resp.Body); err != nil {
		return &chutil.NetError{Err: errors.New("微信支付应答验签失败：" + err.Error())}
	}
	if out != nil && len(resp.Body) > 0 {
		if err := json.Unmarshal(resp.Body, out); err != nil {
			return &chutil.NetError{Err: errors.New("微信支付返回数据解析失败")}
		}
	}
	return nil
}

// verify 校验应答 / 回调的签名头：时间戳偏差、平台公钥（按 Wechatpay-Serial 选取）、签名。
func (p *Plugin) verify(ctx context.Context, c *config, h http.Header, body []byte) error {
	return verifySigned(h, body, p.deps.Now(), func(serial string) (*rsa.PublicKey, error) {
		return p.platformKey(ctx, c, serial)
	})
}

// verifySigned 是验签的核心逻辑，keyOf 按序列号返回用于验签的公钥。
func verifySigned(h http.Header, body []byte, now time.Time, keyOf func(serial string) (*rsa.PublicKey, error)) error {
	ts, nonce := h.Get("Wechatpay-Timestamp"), h.Get("Wechatpay-Nonce")
	sig, serial := h.Get("Wechatpay-Signature"), h.Get("Wechatpay-Serial")
	if ts == "" || nonce == "" || sig == "" || serial == "" {
		return errors.New("缺少签名头")
	}
	sec, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return errors.New("时间戳格式不正确")
	}
	if d := now.Sub(time.Unix(sec, 0)); d > maxClockSkew || d < -maxClockSkew {
		return errors.New("时间戳与当前时间偏差超过 5 分钟")
	}
	pub, err := keyOf(serial)
	if err != nil {
		return err
	}
	if !verifyMessage(pub, sig, ts, nonce, string(body)) {
		return errors.New("签名校验失败")
	}
	return nil
}

// platformKey 按应答头里的序列号选取验签公钥。
func (p *Plugin) platformKey(ctx context.Context, c *config, serial string) (*rsa.PublicKey, error) {
	isKeyID := strings.HasPrefix(serial, pubKeyIDPrefix)
	if c.pub != nil {
		if serial == c.pubKeyID {
			return c.pub, nil
		}
		if isKeyID {
			return nil, errors.New("微信支付公钥ID与通道配置不一致")
		}
		// 从平台证书切换到微信支付公钥的过渡期内，微信仍可能用平台证书签名：退回平台证书校验。
	} else if isKeyID {
		return nil, errors.New("该商户号使用微信支付公钥签名，请在通道参数中填写微信支付公钥与公钥ID")
	}
	pub, _, err := p.certs.lookup(ctx, p, c, serial)
	return pub, err
}

// encryptor 返回加密敏感字段所用的公钥及其标识：公钥模式用微信支付公钥，否则用最新生效的平台证书。
func (p *Plugin) encryptor(ctx context.Context, c *config) (*rsa.PublicKey, string, error) {
	if c.pub != nil {
		return c.pub, c.pubKeyID, nil
	}
	return p.certs.lookup(ctx, p, c, "")
}

// encryptField 加密一个敏感字段，返回密文与应放入 Wechatpay-Serial 头的公钥标识。
// 失败时请求尚未发出，统一返回可展示的业务错误。
func (p *Plugin) encryptField(ctx context.Context, c *config, plain string) (cipherText, serial string, err error) {
	pub, serial, err := p.encryptor(ctx, c)
	if err != nil {
		return "", "", notSent("获取微信支付平台公钥失败：", err)
	}
	if cipherText, err = oaepEncrypt(pub, plain); err != nil {
		return "", "", channel.NewError("", "敏感信息加密失败：内容过长或平台公钥不可用")
	}
	return cipherText, serial, nil
}
