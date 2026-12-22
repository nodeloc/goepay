package bepusdt

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
)

// BEpusdt 的订单状态。
const (
	statusWaiting    = "1" // 等待支付
	statusSuccess    = "2" // 支付成功（链上已确认）
	statusExpired    = "3" // 已过期
	statusCanceled   = "4" // 已取消
	statusConfirming = "5" // 已发现转账，等待链上确认
	statusFailed     = "6" // 链上确认失败
)

// BEpusdt 接受的订单超时范围（秒）；超出范围的值会被它静默换成自己的默认值，所以这里自己收到边界上。
const (
	minTimeout   = 180
	maxTimeout   = 3600
	timeoutRange = "180 ~ 3600"
)

var (
	tradeTypeRe = regexp.MustCompile(`^[a-z0-9]{2,12}\.[a-z0-9]{2,12}$`)
	rateRe      = regexp.MustCompile(`^[~+-]?[0-9]{1,6}(\.[0-9]{1,6})?$`)
	addressRe   = regexp.MustCompile(`^[0-9A-Za-z:_-]{20,128}$`)
	signRe      = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

// config 是一次调用内解析出的通道参数，用完即弃。
type config struct {
	apiURL    string // 不带结尾的 /
	token     string
	tradeType string
	fiat      string
	rate      string
	address   string
	timeout   int64 // 0 表示未设置
}

func (p *Plugin) loadConfig(ch *channel.Channel) (*config, error) {
	if ch == nil {
		return nil, channel.NewError("", "通道参数缺失")
	}
	c := &config{
		token:     chutil.Cfg(ch, "token"),
		tradeType: strings.ToLower(chutil.Cfg(ch, "trade_type")),
		fiat:      strings.ToUpper(chutil.FirstNonEmpty(chutil.Cfg(ch, "fiat"), "CNY")),
		rate:      chutil.Cfg(ch, "rate"),
		address:   chutil.Cfg(ch, "address"),
	}
	raw := chutil.Cfg(ch, "apiurl")
	switch {
	case raw == "":
		return nil, channel.NewError("", "接口地址不能为空")
	case c.token == "":
		return nil, channel.NewError("", "对接令牌不能为空")
	}
	base, err := chutil.BaseURL(raw, "")
	if err != nil {
		return nil, err
	}
	// 查单接口没有签名，回调地址与收银台地址也都经这条链路往来：只能靠 TLS 保证机密与完整。
	// 非生产环境（Deps.AllowInsecureHTTP）才放行 http，便于对接本机的 BEpusdt。
	if !p.deps.AllowInsecureHTTP && !strings.HasPrefix(strings.ToLower(base), "https://") {
		return nil, channel.NewError("", "接口地址必须使用 https://")
	}
	c.apiURL = strings.TrimRight(base, "/")

	if c.tradeType == "" {
		c.tradeType = defaultTradeType
		// 从易支付迁移来的通道：支付方式的调用值就是交易类型
		if pt := strings.ToLower(ch.PayType); strings.Contains(pt, ".") {
			c.tradeType = pt
		}
	}
	if !tradeTypeRe.MatchString(c.tradeType) {
		return nil, channel.NewError("", "交易类型格式不正确，应为「币种.网络」，如 usdt.trc20")
	}
	okFiat := false
	for _, f := range fiats {
		okFiat = okFiat || f.Value == c.fiat
	}
	if !okFiat {
		return nil, channel.NewError("", "计价法币只支持人民币 (CNY)：平台订单金额是人民币，请把通道参数「计价法币」改为 CNY")
	}
	if c.rate != "" && !rateRe.MatchString(c.rate) {
		return nil, channel.NewError("", "订单汇率格式不正确，示例：7.4、~1.02、+0.3")
	}
	if c.address != "" && !addressRe.MatchString(c.address) {
		return nil, channel.NewError("", "指定收款钱包的格式不正确")
	}
	if s := chutil.Cfg(ch, "timeout"); s != "" {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n < 0 {
			return nil, channel.NewError("", "支付超时应为 "+timeoutRange+" 之间的整数（秒）")
		}
		// 0 等同于留空；超出范围的收到边界上（从易支付迁移来的通道可能填过范围外的值，不因此让通道不可用）
		switch {
		case n == 0:
		case n < minTimeout:
			n = minTimeout
		case n > maxTimeout:
			n = maxTimeout
		}
		c.timeout = n
	}
	return c, nil
}

// errNested 表示报文里出现了协议没有的嵌套结构（对象 / 数组）。
var errNested = errors.New("bepusdt: 报文含有不支持的嵌套字段")

// signText 返回一个字段参与签名的文本；ok 为 false 表示该字段不参与签名（空值）。
//
// BEpusdt 用 Go 实现：它把 JSON 解成 map[string]any 之后按 fmt 的 %v 输出每个值，数字因此是 float64 的
// 默认格式（28.88、42、1e+06）。这里照同样的规则输出，才能与它逐字节一致。
func signText(v any) (text string, ok bool, err error) {
	switch t := v.(type) {
	case nil:
		return "", false, nil
	case string:
		return t, t != "", nil
	case bool:
		return strconv.FormatBool(t), true, nil
	case float64:
		return fmt.Sprintf("%v", t), true, nil
	case json.Number:
		f, err := t.Float64()
		if err != nil {
			return "", false, errors.New("bepusdt: 报文里的数字不合法")
		}
		return fmt.Sprintf("%v", f), true, nil
	}
	return "", false, errNested
}

// sign 计算签名：剔除 signature 与空值，按参数名升序以 k=v 用 & 连接，末尾直接拼接对接令牌后取 MD5（小写十六进制）。
func sign(fields map[string]any, token string) (string, error) {
	keys := make([]string, 0, len(fields))
	for k := range fields {
		if k != "signature" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		text, ok, err := signText(fields[k])
		if err != nil {
			return "", err
		}
		if !ok {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte('&')
		}
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(text)
	}
	b.WriteString(token)
	sum := md5.Sum([]byte(b.String()))
	return hex.EncodeToString(sum[:]), nil
}

// decodeObject 把 JSON 对象解成 map，数字保留原文（json.Number）。
func decodeObject(raw []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil || m == nil {
		return nil, errors.New("bepusdt: 报文不是 JSON 对象")
	}
	if dec.More() {
		return nil, errors.New("bepusdt: 报文不是 JSON 对象")
	}
	return m, nil
}

// verify 以常数时间校验报文签名。
func verify(fields map[string]any, token string) bool {
	got, _ := fields["signature"].(string)
	if !signRe.MatchString(got) {
		return false
	}
	want, err := sign(fields, token)
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

// signedBody 返回补上 signature 的请求报文。
//
// 签名针对「对方解析后看到的内容」计算：先序列化再解析一遍，与 BEpusdt 收到请求后的处理完全一致。
func signedBody(fields map[string]any, token string) ([]byte, error) {
	raw, err := json.Marshal(fields)
	if err != nil {
		return nil, err
	}
	seen, err := decodeObject(raw)
	if err != nil {
		return nil, err
	}
	sig, err := sign(seen, token)
	if err != nil {
		return nil, err
	}
	out := make(map[string]any, len(fields)+1)
	for k, v := range fields {
		out[k] = v
	}
	out["signature"] = sig
	return json.Marshal(out)
}

// text 接收 JSON 里的字符串或数字，统一成文本（BEpusdt 各接口对同一字段的类型并不一致）。
type text string

func (t *text) UnmarshalJSON(b []byte) error {
	if len(b) == 0 || string(b) == "null" {
		*t = ""
		return nil
	}
	if b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		*t = text(s)
		return nil
	}
	if b[0] == '{' || b[0] == '[' {
		return errors.New("bepusdt: 字段类型不正确")
	}
	*t = text(b)
	return nil
}

// envelope 是 BEpusdt 接口的统一应答。
type envelope struct {
	StatusCode int             `json:"status_code"`
	Message    string          `json:"message"`
	Data       json.RawMessage `json:"data"`
}

func (e *envelope) ok() bool { return e.StatusCode == http.StatusOK }

// trade 是创建交易 / 查询订单返回的订单数据。
type trade struct {
	TradeID      text `json:"trade_id"`
	OrderID      text `json:"order_id"`
	Status       text `json:"status"`
	Amount       text `json:"amount"`        // 创建交易：法币金额
	Money        text `json:"money"`         // 查询订单：法币金额
	ActualAmount text `json:"actual_amount"` // 加密货币数量
	Fiat         text `json:"fiat"`
	Token        text `json:"token"` // 收款地址
	PaymentURL   text `json:"payment_url"`
}

// call 调用 BEpusdt 接口并解析统一应答。接口无论成败都返回 HTTP 200，业务结果在 status_code 里；
// 取不到合法应答（网络错误、5xx、不是 JSON）一律算作结果未知的网络错误。
func (p *Plugin) call(ctx context.Context, c *config, path string, body []byte) (*envelope, error) {
	status, raw, err := chutil.Post(ctx, p.deps.HTTP, c.apiURL+path, "application/json", body)
	if err != nil {
		return nil, err
	}
	if status >= http.StatusInternalServerError {
		return nil, &chutil.NetError{Err: errors.New("上游接口返回 HTTP 5xx")}
	}
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil || env.StatusCode == 0 {
		return nil, &chutil.NetError{Err: errors.New("上游返回的不是 BEpusdt 接口应答，请检查接口地址")}
	}
	return &env, nil
}

// info 按交易 ID 查询订单；订单不存在返回 (nil, nil)。
//
// 该接口是 BEpusdt 收银台页面用的，没有签名，应答也没有签名：真实性只靠 TLS（loadConfig 已要求 https），
// 调用方必须再核对订单号与金额。
func (p *Plugin) info(ctx context.Context, c *config, tradeID string) (*trade, error) {
	body, err := json.Marshal(map[string]string{"trade_id": tradeID})
	if err != nil {
		return nil, err
	}
	env, err := p.call(ctx, c, "/api/v1/pay/info", body)
	if err != nil {
		return nil, err
	}
	if !env.ok() {
		msg := strings.ToLower(env.Message)
		if strings.Contains(msg, "not found") || strings.Contains(msg, "不存在") {
			return nil, nil
		}
		return nil, channel.NewError("", "BEpusdt 查单失败："+chutil.FirstNonEmpty(env.Message, "未知错误"))
	}
	var t trade
	if err := json.Unmarshal(env.Data, &t); err != nil {
		return nil, &chutil.NetError{Err: errors.New("上游返回数据解析失败")}
	}
	return &t, nil
}
