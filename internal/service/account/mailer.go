package account

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/mail"
	"net/smtp"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/safego"
	"github.com/nodeloc/goepay/internal/service/sysconf"
)

// Message 是一封待发送的邮件。HTML 与 Text 至少提供一个；两者都有时以 multipart/alternative 发送。
type Message struct {
	To      string
	Subject string
	HTML    string
	Text    string
}

// Mailer 是发信接口。实现必须可并发使用。
type Mailer interface {
	Send(ctx context.Context, msg Message) error
}

// ---------------------------------------------------------------- SMTP

// SMTPConfig 是 SMTP 发信参数（来自系统设置的 smtp_*）。
type SMTPConfig struct {
	Host     string
	Port     int
	SSL      bool   // true：465 端口用隐式 TLS，其它端口强制 STARTTLS；false：服务器支持 STARTTLS 就升级，否则明文
	User     string // 为空则不做认证
	Pass     string
	From     string        // 发件人地址；为空取 User
	FromName string        // 发件人显示名
	Timeout  time.Duration // 整个会话的超时，默认 20 秒
}

// Configured 判断是否已填写了发信所需的最少参数。
func (c SMTPConfig) Configured() bool {
	return c.Host != "" && c.Port > 0 && c.fromAddr() != ""
}

func (c SMTPConfig) fromAddr() string {
	if c.From != "" {
		return c.From
	}
	return c.User
}

// SMTPMailer 用标准库 net/smtp 发信，支持隐式 TLS 与 STARTTLS。每封邮件单独建立连接（验证码邮件量很小）。
type SMTPMailer struct {
	cfg SMTPConfig
}

// NewSMTPMailer 创建 SMTP 发信器。
func NewSMTPMailer(cfg SMTPConfig) *SMTPMailer {
	if cfg.Timeout <= 0 {
		cfg.Timeout = 20 * time.Second
	}
	return &SMTPMailer{cfg: cfg}
}

// Send 发送一封邮件。错误信息不包含口令。
func (m *SMTPMailer) Send(ctx context.Context, msg Message) error {
	cfg := m.cfg
	if !cfg.Configured() {
		return errors.New("smtp: 邮件服务未配置")
	}
	from, err := mail.ParseAddress(cfg.fromAddr())
	if err != nil {
		return fmt.Errorf("smtp: 发件人地址无效：%w", err)
	}
	to, err := mail.ParseAddress(msg.To)
	if err != nil {
		return fmt.Errorf("smtp: 收件人地址无效：%w", err)
	}
	data, err := buildMIME(from.Address, cfg.FromName, to.Address, msg, time.Now())
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, cfg.Timeout)
	defer cancel()
	addr := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return fmt.Errorf("smtp: 连接邮件服务器失败：%w", err)
	}
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	tlsCfg := &tls.Config{ServerName: cfg.Host, MinVersion: tls.VersionTLS12}
	implicit := cfg.SSL && cfg.Port == 465
	if implicit {
		tc := tls.Client(conn, tlsCfg)
		if err := tc.HandshakeContext(ctx); err != nil {
			return fmt.Errorf("smtp: TLS 握手失败：%w", err)
		}
		conn = tc
	}
	c, err := smtp.NewClient(conn, cfg.Host)
	if err != nil {
		return fmt.Errorf("smtp: 握手失败：%w", err)
	}
	defer c.Close()
	if !implicit {
		if ok, _ := c.Extension("STARTTLS"); ok {
			if err := c.StartTLS(tlsCfg); err != nil {
				return fmt.Errorf("smtp: STARTTLS 失败：%w", err)
			}
		} else if cfg.SSL {
			return errors.New("smtp: 服务器不支持 STARTTLS，已拒绝在明文连接上发信")
		}
	}
	if cfg.User != "" {
		// PlainAuth 自身会拒绝在未加密的非本机连接上发送口令
		if err := c.Auth(smtp.PlainAuth("", cfg.User, cfg.Pass, cfg.Host)); err != nil {
			return fmt.Errorf("smtp: 认证失败：%w", err)
		}
	}
	if err := c.Mail(from.Address); err != nil {
		return fmt.Errorf("smtp: MAIL FROM 被拒绝：%w", err)
	}
	if err := c.Rcpt(to.Address); err != nil {
		return fmt.Errorf("smtp: RCPT TO 被拒绝：%w", err)
	}
	w, err := c.Data()
	if err != nil {
		return fmt.Errorf("smtp: DATA 被拒绝：%w", err)
	}
	if _, err := w.Write(data); err != nil {
		return fmt.Errorf("smtp: 写入邮件内容失败：%w", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("smtp: 邮件被拒收：%w", err)
	}
	return c.Quit()
}

// buildMIME 生成 RFC 5322 邮件文本。地址已由 net/mail 解析过；主题与显示名做 RFC 2047 编码并剔除换行，杜绝头注入。
func buildMIME(from, fromName, to string, msg Message, now time.Time) ([]byte, error) {
	if msg.HTML == "" && msg.Text == "" {
		return nil, errors.New("smtp: 邮件内容为空")
	}
	clean := func(s string) string { return strings.NewReplacer("\r", " ", "\n", " ").Replace(s) }
	var idBytes [12]byte
	if _, err := rand.Read(idBytes[:]); err != nil {
		return nil, err
	}
	domain := "localhost"
	if i := strings.LastIndexByte(from, '@'); i >= 0 && i < len(from)-1 {
		domain = from[i+1:]
	}
	var b bytes.Buffer
	fromHdr := (&mail.Address{Name: clean(fromName), Address: from}).String()
	fmt.Fprintf(&b, "From: %s\r\n", fromHdr)
	fmt.Fprintf(&b, "To: <%s>\r\n", to)
	fmt.Fprintf(&b, "Subject: %s\r\n", mime.BEncoding.Encode("utf-8", clean(msg.Subject)))
	fmt.Fprintf(&b, "Date: %s\r\n", now.Format(time.RFC1123Z))
	fmt.Fprintf(&b, "Message-ID: <%s@%s>\r\n", hex.EncodeToString(idBytes[:]), domain)
	b.WriteString("MIME-Version: 1.0\r\n")
	b.WriteString("Auto-Submitted: auto-generated\r\n")

	writePart := func(contentType, body string) {
		fmt.Fprintf(&b, "Content-Type: %s; charset=utf-8\r\n", contentType)
		b.WriteString("Content-Transfer-Encoding: base64\r\n\r\n")
		enc := base64.StdEncoding.EncodeToString([]byte(body))
		for len(enc) > 76 {
			b.WriteString(enc[:76])
			b.WriteString("\r\n")
			enc = enc[76:]
		}
		b.WriteString(enc)
		b.WriteString("\r\n")
	}
	switch {
	case msg.HTML != "" && msg.Text != "":
		boundary := "gp_" + hex.EncodeToString(idBytes[:8])
		fmt.Fprintf(&b, "Content-Type: multipart/alternative; boundary=%q\r\n\r\n", boundary)
		fmt.Fprintf(&b, "--%s\r\n", boundary)
		writePart("text/plain", msg.Text)
		fmt.Fprintf(&b, "--%s\r\n", boundary)
		writePart("text/html", msg.HTML)
		fmt.Fprintf(&b, "--%s--\r\n", boundary)
	case msg.HTML != "":
		writePart("text/html", msg.HTML)
	default:
		writePart("text/plain", msg.Text)
	}
	return b.Bytes(), nil
}

// ---------------------------------------------------------------- 内存实现（测试用）

// MemoryMailer 把邮件保存在内存里，供测试断言；也可以让它模拟发信失败。
type MemoryMailer struct {
	mu   sync.Mutex
	msgs []Message
	err  error
}

// NewMemoryMailer 创建内存发信器。
func NewMemoryMailer() *MemoryMailer { return &MemoryMailer{} }

// Send 记录邮件；设置了 FailWith 时返回该错误且不记录。
func (m *MemoryMailer) Send(_ context.Context, msg Message) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return m.err
	}
	m.msgs = append(m.msgs, msg)
	return nil
}

// FailWith 让之后的发送都返回 err（传 nil 恢复正常）。
func (m *MemoryMailer) FailWith(err error) {
	m.mu.Lock()
	m.err = err
	m.mu.Unlock()
}

// Messages 返回已发送邮件的副本。
func (m *MemoryMailer) Messages() []Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Message(nil), m.msgs...)
}

// Count 返回已发送邮件数。
func (m *MemoryMailer) Count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.msgs)
}

// Reset 清空已记录的邮件。
func (m *MemoryMailer) Reset() {
	m.mu.Lock()
	m.msgs = nil
	m.mu.Unlock()
}

// LastTo 返回发给 to 的最近一封邮件。
func (m *MemoryMailer) LastTo(to string) (Message, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := len(m.msgs) - 1; i >= 0; i-- {
		if strings.EqualFold(m.msgs[i].To, to) {
			return m.msgs[i], true
		}
	}
	return Message{}, false
}

var sixDigits = regexp.MustCompile(`\b\d{6,10}\b`)

// LastCode 从发给 to 的最近一封邮件的纯文本正文里取出验证码（6~10 位数字）；没有则返回空串。
func (m *MemoryMailer) LastCode(to string) string {
	msg, ok := m.LastTo(to)
	if !ok {
		return ""
	}
	return sixDigits.FindString(msg.Text)
}

// ---------------------------------------------------------------- 选择发信方式

type mailMode int

const (
	mailReal    mailMode = iota // 有可用的发信器
	mailDevLog                  // 未配置 SMTP 且非生产环境：验证码写日志
	mailMissing                 // 未配置 SMTP 且为生产环境：拒绝
)

// errMailNotConfigured 是生产环境未配置邮件服务时返回的明确错误。
var errMailNotConfigured = model.NewBizError(503, 503, "邮件服务尚未配置，暂时无法发送邮件，请联系平台管理员")

// smtpConfig 从系统设置读取 SMTP 参数。
func (s *Service) smtpConfig(ctx context.Context) SMTPConfig {
	c := s.d.Conf
	return SMTPConfig{
		Host:     c.GetString(ctx, sysconf.KeySMTPHost),
		Port:     int(c.GetInt(ctx, sysconf.KeySMTPPort)),
		SSL:      c.GetBool(ctx, sysconf.KeySMTPSSL),
		User:     c.GetString(ctx, sysconf.KeySMTPUser),
		Pass:     c.GetString(ctx, sysconf.KeySMTPPass),
		From:     c.GetString(ctx, sysconf.KeySMTPFrom),
		FromName: c.GetString(ctx, sysconf.KeySiteName),
	}
}

// mailerFor 返回当前可用的发信器与发信方式。
func (s *Service) mailerFor(ctx context.Context) (Mailer, mailMode) {
	s.mu.RLock()
	m := s.mailer
	s.mu.RUnlock()
	if m != nil {
		return m, mailReal
	}
	if cfg := s.smtpConfig(ctx); cfg.Configured() {
		return NewSMTPMailer(cfg), mailReal
	}
	if s.d.Cfg != nil && s.d.Cfg.IsProd() {
		return nil, mailMissing
	}
	return nil, mailDevLog
}

// MailReady 判断当前是否能真正发出邮件（已注入发信器或已配置 SMTP）。
func (s *Service) MailReady(ctx context.Context) bool {
	_, mode := s.mailerFor(ctx)
	return mode == mailReal
}

// sendAsync 在后台发送通知类邮件（注册成功、密码已重置等）：失败只记日志，不影响业务结果。
func (s *Service) sendAsync(ctx context.Context, msg Message) {
	m, mode := s.mailerFor(ctx)
	if mode != mailReal {
		return
	}
	s.bg.Add(1)
	safego.Go(s.d.Logger, "account: 发送通知邮件", func() {
		defer s.bg.Done()
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if err := m.Send(sctx, msg); err != nil {
			s.d.Logger.WarnContext(ctx, "account: 邮件发送失败", "subject", msg.Subject, "err", err)
		}
	})
}
