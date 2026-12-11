package notice

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/mail"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nodeloc/goepay/internal/httpx"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/secret"
)

// 渠道：接收地址配置的校验、遮挡摘要与发送实现。
//
// 企业微信与钉钉只保存机器人的 key / access_token，请求地址由服务端用固定的官方域名拼出，
// 不接受任意 URL——这两个渠道因此不存在 SSRF 面；通用 Webhook 与 Telegram（地址可由后台改为自建反代）
// 走防 SSRF 的安全客户端。任何错误信息都不包含 Token、密钥或带密钥的地址。

// ReceiverConfig 是接收地址的配置（加密后存入 notice_receivers.config）。
type ReceiverConfig struct {
	Email  string `json:"email,omitempty"`   // email：收件地址
	Key    string `json:"key,omitempty"`     // wecom：机器人 key；dingtalk：access_token
	Secret string `json:"secret,omitempty"`  // dingtalk：加签密钥（可空）；webhook：HMAC 签名密钥
	URL    string `json:"url,omitempty"`     // webhook：接收地址
	Token  string `json:"token,omitempty"`   // telegram：Bot Token
	ChatID string `json:"chat_id,omitempty"` // telegram：会话 ID
}

// Kinds 是全部渠道，按展示顺序。
var Kinds = []KindInfo{
	{model.NoticeEmail, "邮件", "收件邮箱"},
	{model.NoticeWecom, "企业微信群机器人", "机器人 Webhook 地址（或其中的 key）"},
	{model.NoticeDingtalk, "钉钉群机器人", "机器人 Webhook 地址（或其中的 access_token），安全设置选「加签」时填写密钥"},
	{model.NoticeTelegram, "Telegram Bot", "Bot Token 与会话 ID（chat_id）"},
	{model.NoticeWebhook, "通用 Webhook", "HTTPS 地址；请求体为 JSON，带 HMAC-SHA256 签名头"},
}

// KindInfo 描述一个渠道。
type KindInfo struct {
	Kind  string `json:"kind"`
	Title string `json:"title"`
	Note  string `json:"note"`
}

func validKind(k string) bool {
	for _, i := range Kinds {
		if i.Kind == k {
			return true
		}
	}
	return false
}

var (
	reRobotKey = regexp.MustCompile(`^[A-Za-z0-9_\-]{8,128}$`)
	reChatID   = regexp.MustCompile(`^(-?[0-9]{1,20}|@[A-Za-z0-9_]{5,64})$`)
	reBotToken = regexp.MustCompile(`^[0-9]{3,20}:[A-Za-z0-9_\-]{20,64}$`)
)

// robotKey 从完整的机器人地址或裸 key 中取出 key（企业微信取 key 参数，钉钉取 access_token 参数）。
func robotKey(input, param string) string {
	input = strings.TrimSpace(input)
	if strings.Contains(input, "://") {
		u, err := url.Parse(input)
		if err != nil {
			return ""
		}
		return u.Query().Get(param)
	}
	return input
}

// normalize 校验并规范化配置；old 为修改前的配置（email、url、key、secret、token 留空表示沿用）。
func normalize(kind string, in ReceiverConfig, old *ReceiverConfig) (ReceiverConfig, error) {
	keep := func(v, prev string) string {
		if strings.TrimSpace(v) == "" && old != nil {
			return prev
		}
		return strings.TrimSpace(v)
	}
	var out ReceiverConfig
	switch kind {
	case model.NoticeEmail:
		addr, err := mail.ParseAddress(keep(strings.TrimSpace(in.Email), oldField(old, func(c *ReceiverConfig) string { return c.Email })))
		if err != nil || addr.Name != "" || len(addr.Address) > 128 || !strings.Contains(addr.Address, ".") {
			return out, model.BadRequest("收件邮箱格式不正确")
		}
		out.Email = strings.ToLower(addr.Address)
	case model.NoticeWecom:
		k := in.Key
		if k == "" {
			k = in.URL
		}
		out.Key = keep(robotKey(k, "key"), oldField(old, func(c *ReceiverConfig) string { return c.Key }))
		if !reRobotKey.MatchString(out.Key) {
			return out, model.BadRequest("请填写企业微信机器人的 Webhook 地址或 key")
		}
	case model.NoticeDingtalk:
		k := in.Key
		if k == "" {
			k = in.URL
		}
		out.Key = keep(robotKey(k, "access_token"), oldField(old, func(c *ReceiverConfig) string { return c.Key }))
		if !reRobotKey.MatchString(out.Key) {
			return out, model.BadRequest("请填写钉钉机器人的 Webhook 地址或 access_token")
		}
		out.Secret = keep(in.Secret, oldField(old, func(c *ReceiverConfig) string { return c.Secret }))
		if in.Secret == "-" { // 显式清除加签密钥
			out.Secret = ""
		}
		if len(out.Secret) > 128 {
			return out, model.BadRequest("加签密钥过长")
		}
	case model.NoticeTelegram:
		out.Token = keep(in.Token, oldField(old, func(c *ReceiverConfig) string { return c.Token }))
		if !reBotToken.MatchString(out.Token) {
			return out, model.BadRequest("Bot Token 格式不正确")
		}
		out.ChatID = strings.TrimSpace(in.ChatID)
		if !reChatID.MatchString(out.ChatID) {
			return out, model.BadRequest("chat_id 格式不正确（数字 ID 或 @频道名）")
		}
	case model.NoticeWebhook:
		out.URL = keep(strings.TrimSpace(in.URL), oldField(old, func(c *ReceiverConfig) string { return c.URL }))
		if len(out.URL) > 500 || httpx.CheckURL(out.URL) != nil {
			return out, model.BadRequest("Webhook 地址必须是 http(s) 地址，且不能带账号口令")
		}
		out.Secret = keep(in.Secret, oldField(old, func(c *ReceiverConfig) string { return c.Secret }))
		if len(out.Secret) < 16 || len(out.Secret) > 128 {
			return out, model.BadRequest("签名密钥长度需为 16～128 个字符")
		}
	default:
		return out, model.BadRequest("通知渠道无效")
	}
	return out, nil
}

func oldField(old *ReceiverConfig, f func(*ReceiverConfig) string) string {
	if old == nil {
		return ""
	}
	return f(old)
}

// hint 返回配置的遮挡摘要（只用于展示）。
func hint(kind string, c ReceiverConfig) string {
	switch kind {
	case model.NoticeEmail:
		at := strings.IndexByte(c.Email, '@')
		if at <= 0 {
			return "****"
		}
		local := c.Email[:at]
		if len(local) > 2 {
			local = local[:2]
		}
		return local + "****" + c.Email[at:]
	case model.NoticeWecom:
		return "key " + secret.Mask(c.Key, 4)
	case model.NoticeDingtalk:
		h := "access_token " + secret.Mask(c.Key, 4)
		if c.Secret != "" {
			h += "（已加签）"
		}
		return h
	case model.NoticeTelegram:
		return "chat " + c.ChatID + "，bot " + secret.Mask(c.Token, 3)
	case model.NoticeWebhook:
		u, err := url.Parse(c.URL)
		if err != nil {
			return "****"
		}
		return u.Scheme + "://" + u.Host + "/…"
	}
	return ""
}

// ---------------------------------------------------------------- 发送

// Message 是一条渲染好的消息。
type Message struct {
	Event      string            // 事件种类
	EventTitle string            // 事件名称
	Title      string            // 标题
	Content    string            // 正文（纯文本）
	MerchantID int64             // 接收方：0 = 平台
	DeliveryID int64             // 投递记录 ID（Webhook 的幂等标识；测试发送为 0）
	Data       map[string]string // 结构化数据（Webhook 用）
	At         time.Time
}

// sendError 是可以记入投递记录的失败原因（不含密钥）。
type sendError struct{ msg string }

func (e *sendError) Error() string { return e.msg }

func failf(format string, a ...any) error { return &sendError{fmt.Sprintf(format, a...)} }

// errText 返回可以写入投递记录的失败原因。
func errText(err error) string {
	var se *sendError
	if errors.As(err, &se) {
		return se.msg
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "请求超时"
	}
	return "发送失败"
}

const maxRespBody = 16 << 10

// deliver 按渠道发送一条消息。
func (s *Service) deliver(ctx context.Context, kind string, c ReceiverConfig, msg Message) error {
	ep := s.endpoints(ctx)
	switch kind {
	case model.NoticeEmail:
		fn := s.mailFunc()
		if fn == nil {
			return failf("邮件服务不可用")
		}
		if err := fn(ctx, c.Email, msg.Title, msg.Content); err != nil {
			// 原始 SMTP 错误可能含内网发信服务器的地址与应答：只写服务端日志与平台级投递记录，不回显给商户
			s.d.Logger.WarnContext(ctx, "notice: 邮件发送失败", "merchant_id", msg.MerchantID, "err", trimErr(err.Error()))
			if msg.MerchantID > 0 {
				return failf("邮件发送失败，请稍后再试或联系平台")
			}
			return failf("邮件发送失败：%s", trimErr(err.Error()))
		}
		return nil
	case model.NoticeWecom:
		body := map[string]any{"msgtype": "markdown", "markdown": map[string]any{
			"content": "**" + mdEscape(msg.Title) + "**\n" + clip(msg.Content, 3500)}}
		return s.postRobot(ctx, strings.TrimRight(ep.Wecom, "/")+"/cgi-bin/webhook/send?key="+url.QueryEscape(c.Key), body, "企业微信")
	case model.NoticeDingtalk:
		u := strings.TrimRight(ep.Dingtalk, "/") + "/robot/send?access_token=" + url.QueryEscape(c.Key)
		if c.Secret != "" {
			ts, sign := dingtalkSign(c.Secret, msg.At)
			u += "&timestamp=" + ts + "&sign=" + url.QueryEscape(sign)
		}
		body := map[string]any{"msgtype": "markdown", "markdown": map[string]any{
			"title": clip(msg.Title, 60), "text": "### " + mdEscape(msg.Title) + "\n\n" + strings.ReplaceAll(clip(msg.Content, 3500), "\n", "  \n")}}
		return s.postRobot(ctx, u, body, "钉钉")
	case model.NoticeTelegram:
		u := strings.TrimRight(ep.Telegram, "/") + "/bot" + c.Token + "/sendMessage"
		body := map[string]any{"chat_id": c.ChatID, "text": clip(msg.Title+"\n\n"+msg.Content, 4000), "disable_web_page_preview": true}
		status, resp, err := s.postJSON(ctx, u, body, nil)
		if err != nil {
			return err
		}
		var out struct {
			OK          bool   `json:"ok"`
			Description string `json:"description"`
		}
		if json.Unmarshal(resp, &out) != nil {
			return failf("Telegram 返回了无法识别的响应（HTTP %d）", status)
		}
		if !out.OK {
			return failf("Telegram 拒绝：%s", trimErr(strings.ReplaceAll(out.Description, c.Token, "***")))
		}
		return nil
	case model.NoticeWebhook:
		return s.postWebhook(ctx, c, msg)
	}
	return failf("未知的通知渠道")
}

// postRobot 发送企业微信 / 钉钉机器人消息：两者都以 errcode = 0 表示成功。
func (s *Service) postRobot(ctx context.Context, u string, body any, name string) error {
	status, resp, err := s.postJSON(ctx, u, body, nil)
	if err != nil {
		return err
	}
	var out struct {
		ErrCode *int   `json:"errcode"`
		ErrMsg  string `json:"errmsg"`
	}
	if json.Unmarshal(resp, &out) != nil || out.ErrCode == nil {
		return failf("%s返回了无法识别的响应（HTTP %d）", name, status)
	}
	if *out.ErrCode != 0 {
		return failf("%s拒绝：[%d]%s", name, *out.ErrCode, trimErr(out.ErrMsg))
	}
	return nil
}

// WebhookPayload 是通用 Webhook 的请求体。
type WebhookPayload struct {
	Event      string            `json:"event"`
	EventTitle string            `json:"event_title"`
	Title      string            `json:"title"`
	Content    string            `json:"content"`
	MerchantID int64             `json:"merchant_id"`
	DeliveryID int64             `json:"delivery_id"`
	Data       map[string]string `json:"data"`
	Timestamp  int64             `json:"timestamp"`
}

// 通用 Webhook 的请求头。
const (
	HeaderEvent     = "X-GoePay-Event"
	HeaderTimestamp = "X-GoePay-Timestamp"
	HeaderSignature = "X-GoePay-Signature"
)

// WebhookSignature 计算通用 Webhook 签名：hex(HMAC-SHA256(secret, timestamp + "." + body))。
func WebhookSignature(secretKey, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secretKey))
	mac.Write([]byte(timestamp))
	mac.Write([]byte("."))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *Service) postWebhook(ctx context.Context, c ReceiverConfig, msg Message) error {
	data := msg.Data
	if data == nil {
		data = map[string]string{}
	}
	ts := strconv.FormatInt(msg.At.Unix(), 10)
	p := WebhookPayload{
		Event: msg.Event, EventTitle: msg.EventTitle, Title: msg.Title, Content: msg.Content,
		MerchantID: msg.MerchantID, DeliveryID: msg.DeliveryID, Data: data, Timestamp: msg.At.Unix(),
	}
	body, err := marshal(p)
	if err != nil {
		return err
	}
	hdr := map[string]string{
		HeaderEvent: msg.Event, HeaderTimestamp: ts, HeaderSignature: WebhookSignature(c.Secret, ts, body),
	}
	status, _, err := s.postRaw(ctx, c.URL, body, hdr)
	if err != nil {
		return err
	}
	if status < 200 || status > 299 {
		return failf("Webhook 返回 HTTP %d", status)
	}
	return nil
}

func marshal(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

func (s *Service) postJSON(ctx context.Context, u string, v any, hdr map[string]string) (int, []byte, error) {
	body, err := marshal(v)
	if err != nil {
		return 0, nil, err
	}
	return s.postRaw(ctx, u, body, hdr)
}

// postRaw 发出 POST 请求。返回的错误不包含请求地址（其中可能带 Token）。
func (s *Service) postRaw(ctx context.Context, u string, body []byte, hdr map[string]string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		return 0, nil, failf("接收地址不合法")
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("User-Agent", "GoePay-Notice/1.0")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := s.d.HTTP.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			if ue.Timeout() {
				return 0, nil, failf("请求超时")
			}
			err = ue.Err
		}
		switch {
		case errors.Is(err, httpx.ErrBlockedAddress):
			return 0, nil, failf("目标地址不允许访问（内网或保留地址）")
		case errors.Is(err, httpx.ErrTooManyRedirects):
			return 0, nil, failf("跳转次数过多")
		}
		return 0, nil, failf("网络错误，无法连接接收地址")
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, maxRespBody))
	return resp.StatusCode, b, nil
}

// dingtalkSign 计算钉钉机器人加签：sign = Base64(HMAC-SHA256(secret, timestamp + "\n" + secret))，timestamp 为毫秒。
func dingtalkSign(secretKey string, at time.Time) (ts, sign string) {
	ts = strconv.FormatInt(at.UnixMilli(), 10)
	mac := hmac.New(sha256.New, []byte(secretKey))
	mac.Write([]byte(ts + "\n" + secretKey))
	return ts, base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

func mdEscape(s string) string {
	return strings.NewReplacer("*", "\\*", "_", "\\_", "`", "\\`").Replace(s)
}

// clip 按字符截断。
func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n]) + "…"
}

func trimErr(s string) string { return clip(strings.TrimSpace(s), 200) }
