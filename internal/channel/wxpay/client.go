package wxpay

import (
	"context"
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
	"github.com/nodeloc/goepay/internal/money"
)

const (
	defaultAPIBase = "https://api.mch.weixin.qq.com"
	wxTimeLayout   = "20060102150405"
)

// config 是一次调用内解析出的通道参数，用完即弃。
type config struct {
	appID   string
	mchID   string
	key     string
	certPEM string
	keyPEM  string
	apiBase string
}

func loadConfig(ch *channel.Channel) (*config, error) {
	if ch == nil {
		return nil, channel.NewError("", "通道参数缺失")
	}
	c := &config{
		appID:   chutil.Cfg(ch, "appid"),
		mchID:   chutil.Cfg(ch, "appmchid"),
		key:     chutil.Cfg(ch, "appkey"),
		certPEM: chutil.Cfg(ch, "sslcert"),
		keyPEM:  chutil.Cfg(ch, "sslkey"),
	}
	switch {
	case c.appID == "":
		return nil, channel.NewError("", "应用APPID不能为空")
	case c.mchID == "":
		return nil, channel.NewError("", "商户号不能为空")
	case c.key == "":
		return nil, channel.NewError("", "商户API密钥不能为空")
	}
	base, err := chutil.BaseURL(chutil.Cfg(ch, "api_base"), defaultAPIBase)
	if err != nil {
		return nil, err
	}
	c.apiBase = strings.TrimRight(base, "/")
	return c, nil
}

// 金额换算：微信以「分」为单位的整数字符串，与 money.Amount 的内部表示一致，全程不经过浮点。
func fen(a money.Amount) string { return strconv.FormatInt(int64(a), 10) }

func parseFen(s string) (money.Amount, error) {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 || money.Amount(n) > money.MaxAmount {
		return 0, errors.New("wxpay: 上游返回的金额格式不正确")
	}
	return money.Amount(n), nil
}

// signString 生成待签名串：按 key 升序，剔除 sign 与空值，以 k=v 用 & 连接，末尾追加 &key=密钥。
func signString(params map[string]string, key string) string {
	s := chutil.SignString(params, func(k, v string) bool { return k == "sign" || v == "" })
	return s + "&key=" + key
}

// sign 计算签名（大写十六进制）。signType 为 HMAC-SHA256 时使用 HMAC，否则 MD5。
func sign(params map[string]string, key, signType string) string {
	s := signString(params, key)
	if signType == "HMAC-SHA256" {
		m := hmac.New(sha256.New, []byte(key))
		m.Write([]byte(s))
		return strings.ToUpper(hex.EncodeToString(m.Sum(nil)))
	}
	sum := md5.Sum([]byte(s))
	return strings.ToUpper(hex.EncodeToString(sum[:]))
}

// verifySign 以常数时间校验报文签名；签名算法取报文自带的 sign_type（缺省 MD5）。
// 两种算法都需要密钥，由报文指定算法不会降低安全性。
func verifySign(params map[string]string, key string) bool {
	return verifySignAs(params, key, params["sign_type"])
}

// verifySignAs 按指定算法以常数时间校验报文签名。
func verifySignAs(params map[string]string, key, signType string) bool {
	got := params["sign"]
	if got == "" {
		return false
	}
	want := sign(params, key, signType)
	return subtle.ConstantTimeCompare([]byte(strings.ToUpper(got)), []byte(want)) == 1
}

// apiError 是微信明确返回的失败：return_code=FAIL（Code 为空）或 result_code=FAIL（Code 为 err_code）。
type apiError struct {
	Code string
	Msg  string
	Data map[string]string
}

func (e *apiError) Error() string {
	if e.Code != "" {
		return "[" + e.Code + "]" + e.Msg
	}
	return e.Msg
}

// unknownOutcome 判断该错误是否意味着「上游处理结果未知」，官方要求用原单号查询或原参数重试。
func (e *apiError) unknownOutcome() bool {
	switch e.Code {
	case "SYSTEMERROR", "BIZERR_NEED_RETRY", "SEND_FAILED", "BANKERROR":
		return true
	}
	return false
}

// asChannelError 转成可展示给商户的业务错误。
func asChannelError(prefix string, err error) error {
	var ae *apiError
	if errors.As(err, &ae) {
		return channel.NewError(ae.Code, prefix+ae.Msg)
	}
	return err
}

// callOpt 描述各接口在协议上的差异。
type callOpt struct {
	cert     bool // 需要双向 TLS（资金类接口）
	unsigned bool // 应答不带签名（企业付款系列接口）
	bare     bool // 请求不带 sign_type 字段（企业付款系列接口）
	hmac     bool // 请求与应答都使用 HMAC-SHA256 签名（分账系列接口的强制要求）
}

// call 调用微信支付 V2 接口：补随机串 → 加签 → POST XML → 解析 → 验签 → 判断业务结果。
// 注意它会往 params 里写入 nonce_str、sign_type、sign。
// 返回 *apiError 表示上游明确的失败；*chutil.NetError 表示结果未知。
func (p *Plugin) call(ctx context.Context, c *config, path string, params map[string]string, opt callOpt) (map[string]string, error) {
	client := p.deps.HTTP
	if opt.cert {
		if c.certPEM == "" || c.keyPEM == "" {
			return nil, channel.NewError("", "该操作需要微信支付 API 证书：请在通道参数中填写商户证书与证书私钥")
		}
		cc, closeIdle, err := chutil.ClientWithCert(p.deps.HTTP, c.certPEM, c.keyPEM)
		if err != nil {
			return nil, err
		}
		defer closeIdle()
		client = cc
	}
	signType := "MD5"
	if opt.hmac {
		signType = "HMAC-SHA256"
	}
	params["nonce_str"] = p.nonce()
	if !opt.bare {
		params["sign_type"] = signType
	}
	params["sign"] = sign(params, c.key, signType)

	status, body, err := chutil.Post(ctx, client, c.apiBase+path, "text/xml; charset=utf-8", chutil.BuildFlatXML(params))
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, &chutil.NetError{Err: errors.New("微信支付接口返回 HTTP " + strconv.Itoa(status))}
	}
	data, err := chutil.ParseFlatXML(body, chutil.MaxBodySize)
	if err != nil {
		return nil, &chutil.NetError{Err: errors.New("微信支付返回数据解析失败")}
	}
	if data["return_code"] != "SUCCESS" {
		// 通信层失败（签名错误、参数格式错误等），请求未被受理。
		return nil, &apiError{Msg: chutil.FirstNonEmpty(data["return_msg"], "微信支付接口调用失败"), Data: data}
	}
	// 分账接口的应答不回显 sign_type，按请求所用的算法校验。
	respSignType := data["sign_type"]
	if respSignType == "" && opt.hmac {
		respSignType = signType
	}
	if !opt.unsigned && !verifySignAs(data, c.key, respSignType) {
		return nil, &chutil.NetError{Err: errors.New("微信支付返回数据验签失败，请检查商户API密钥")}
	}
	if data["result_code"] != "SUCCESS" {
		return nil, &apiError{
			Code: data["err_code"],
			Msg:  chutil.FirstNonEmpty(data["err_code_des"], data["return_msg"], "未知错误"),
			Data: data,
		}
	}
	return data, nil
}

// base 返回大多数接口共用的身份参数。
func (c *config) base(appID string) map[string]string {
	return map[string]string{"appid": chutil.FirstNonEmpty(appID, c.appID), "mch_id": c.mchID}
}
