package account

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/mail"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestGenerateAPIKey(t *testing.T) {
	seen := map[string]bool{}
	counts := map[rune]int{}
	for i := 0; i < 500; i++ {
		k, err := GenerateAPIKey()
		if err != nil {
			t.Fatal(err)
		}
		if len(k) != APIKeyLen {
			t.Fatalf("密钥长度应为 %d，实际 %d", APIKeyLen, len(k))
		}
		for _, r := range k {
			if !strings.ContainsRune(keyAlphabet, r) {
				t.Fatalf("密钥包含非法字符 %q", r)
			}
			counts[r]++
		}
		if seen[k] {
			t.Fatalf("密钥重复")
		}
		seen[k] = true
	}
	// 62 个字符都应出现（16000 个字符里某个字符一次不出现的概率可以忽略）
	if len(counts) != len(keyAlphabet) {
		t.Fatalf("字符分布异常：只出现了 %d 种字符", len(counts))
	}
}

func TestNormalizeEmail(t *testing.T) {
	good := map[string]string{
		" User@Example.COM ":       "user@example.com",
		"a.b+tag@mail.example.com": "a.b+tag@mail.example.com",
	}
	for in, want := range good {
		got, err := NormalizeEmail(in)
		if err != nil || got != want {
			t.Errorf("NormalizeEmail(%q) = %q, %v；期望 %q", in, got, err, want)
		}
	}
	bad := []string{
		"", "plain", "@example.com", "a@", "a@b", "a b@example.com", "a@exa mple.com", "a@-example.com",
		"a@example.com\r\nBcc: x@example.com", "Name <a@example.com>", "a@example.com,b@example.com",
		strings.Repeat("a", 65) + "@example.com", "a@" + strings.Repeat("b", 120) + ".com", "a@例子.com",
	}
	for _, in := range bad {
		if got, err := NormalizeEmail(in); err == nil {
			t.Errorf("NormalizeEmail(%q) 应失败，实际得到 %q", in, got)
		}
	}
}

func TestNormalizePhone(t *testing.T) {
	for _, in := range []string{"13800000000", "+8613800000000", "  123456 "} {
		if _, err := NormalizePhone(in); err != nil {
			t.Errorf("NormalizePhone(%q) 不应失败：%v", in, err)
		}
	}
	if got, err := NormalizePhone(""); err != nil || got != "" {
		t.Errorf("空手机号应原样返回")
	}
	for _, in := range []string{"12345", "1234567890123456", "138-0000-0000", "13800000000a", "++8613800000000", "１３８００００００００"} {
		if _, err := NormalizePhone(in); err == nil {
			t.Errorf("NormalizePhone(%q) 应失败", in)
		}
	}
}

func TestNormalizeAccount(t *testing.T) {
	if a, ok := normalizeAccount(" User@Example.com "); !ok || a != "user@example.com" {
		t.Errorf("邮箱账号应规整为小写：%q %v", a, ok)
	}
	if a, ok := normalizeAccount("13800000000"); !ok || a != "13800000000" {
		t.Errorf("手机号账号：%q %v", a, ok)
	}
	for _, in := range []string{"", "admin", "a@b", "' OR 1=1 --", strings.Repeat("9", 200)} {
		if _, ok := normalizeAccount(in); ok {
			t.Errorf("normalizeAccount(%q) 应返回 false", in)
		}
	}
}

func TestNormalizeDomain(t *testing.T) {
	good := map[string]string{
		"Shop.Example.com":                       "shop.example.com",
		"https://shop.example.com/pay?a=1#x":     "shop.example.com",
		"http://shop.example.com:8080":           "shop.example.com",
		"shop.example.com.":                      "shop.example.com",
		"  a-b.example.co  ":                     "a-b.example.co",
		"xn--fiq228c.example.com":                "xn--fiq228c.example.com",
		"HTTPS://SHOP.EXAMPLE.COM:443/index.php": "shop.example.com",
	}
	for in, want := range good {
		got, err := NormalizeDomain(in)
		if err != nil || got != want {
			t.Errorf("NormalizeDomain(%q) = %q, %v；期望 %q", in, got, err, want)
		}
	}
	bad := []string{
		"", "localhost", "192.0.2.1", "http://192.0.2.1:8080/", "[2001:db8::1]", "*.example.com", "shop_1.example.com",
		"-shop.example.com", "shop-.example.com", "shop..example.com", "user:pass@shop.example.com", "shop.example.com\nevil.example.com",
		"shop example.com", "例子.example.com", "example.123", strings.Repeat("a", 64) + ".example.com", strings.Repeat("a.", 130) + "com",
	}
	for _, in := range bad {
		if got, err := NormalizeDomain(in); err == nil {
			t.Errorf("NormalizeDomain(%q) 应失败，实际得到 %q", in, got)
		}
	}
}

func TestValidNo(t *testing.T) {
	for _, in := range []string{"2026010112000012345", "OUT-123_abc", "a|b.c:d@e"} {
		if !ValidNo(in) {
			t.Errorf("ValidNo(%q) 应为 true", in)
		}
	}
	for _, in := range []string{"", "a b", "a'b", "a%", "a\nb", "中文", strings.Repeat("1", 65), "a/b", "a;b"} {
		if ValidNo(in) {
			t.Errorf("ValidNo(%q) 应为 false", in)
		}
	}
}

func TestQRCodePNG(t *testing.T) {
	png, err := QRCodePNG("http://pay.test.example/paycode/1000", 50)
	if err != nil || !bytes.HasPrefix(png, []byte("\x89PNG")) {
		t.Fatalf("应生成 PNG：%v", err)
	}
	if _, err := QRCodePNG("", 200); err == nil {
		t.Fatalf("空内容应失败")
	}
	if _, err := QRCodePNG(strings.Repeat("x", 2000), 200); err == nil {
		t.Fatalf("超长内容应失败")
	}
	u, err := QRCodeDataURL("otpauth://totp/x", 240)
	if err != nil || !strings.HasPrefix(u, "data:image/png;base64,") {
		t.Fatalf("data URL 不正确：%v", err)
	}
}

func TestMaskEmail(t *testing.T) {
	cases := map[string]string{"alice@example.com": "al****@example.com", "a@example.com": "a****@example.com", "bad": "****"}
	for in, want := range cases {
		if got := maskEmail(in); got != want {
			t.Errorf("maskEmail(%q) = %q；期望 %q", in, got, want)
		}
	}
}

// ---------------------------------------------------------------- 邮件

func parseParts(t *testing.T, raw []byte) (hdr mail.Header, text, html string) {
	t.Helper()
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("不是合法的邮件：%v", err)
	}
	mt, params, err := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	if err != nil {
		t.Fatalf("Content-Type 不合法：%v", err)
	}
	decode := func(r io.Reader) string {
		b, err := io.ReadAll(base64.NewDecoder(base64.StdEncoding, r))
		if err != nil {
			t.Fatalf("正文不是合法的 base64：%v", err)
		}
		return string(b)
	}
	if !strings.HasPrefix(mt, "multipart/") {
		body := decode(msg.Body)
		if mt == "text/html" {
			return msg.Header, "", body
		}
		return msg.Header, body, ""
	}
	mr := multipart.NewReader(msg.Body, params["boundary"])
	for {
		p, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("解析 multipart 失败：%v", err)
		}
		pt, _, _ := mime.ParseMediaType(p.Header.Get("Content-Type"))
		// multipart.Reader 不会自动解 base64
		body := decode(p)
		if pt == "text/html" {
			html = body
		} else {
			text = body
		}
	}
	return msg.Header, text, html
}

func TestBuildMIME(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	longHTML := "<p>" + strings.Repeat("验证码邮件正文。", 60) + "</p>"
	raw, err := buildMIME("noreply@mail.example.com", "测试站点", "user@example.com",
		Message{Subject: "【测试站点】邮箱验证码", HTML: longHTML, Text: "你的验证码是 123456"}, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(raw), "\r\n") {
		if len(line) > 200 {
			t.Fatalf("存在过长的行（%d 字节）", len(line))
		}
	}
	if strings.Contains(strings.ReplaceAll(string(raw), "\r\n", ""), "\n") {
		t.Fatalf("换行必须是 CRLF")
	}
	hdr, text, html := parseParts(t, raw)
	dec := new(mime.WordDecoder)
	if subj, _ := dec.DecodeHeader(hdr.Get("Subject")); subj != "【测试站点】邮箱验证码" {
		t.Fatalf("主题解码后不正确：%q", subj)
	}
	from, err := mail.ParseAddress(hdr.Get("From"))
	if err != nil || from.Address != "noreply@mail.example.com" || from.Name != "测试站点" {
		t.Fatalf("发件人不正确：%v %v", from, err)
	}
	if to, err := mail.ParseAddress(hdr.Get("To")); err != nil || to.Address != "user@example.com" {
		t.Fatalf("收件人不正确：%v", err)
	}
	if !strings.HasSuffix(hdr.Get("Message-ID"), "@mail.example.com>") || hdr.Get("MIME-Version") != "1.0" || hdr.Get("Date") == "" {
		t.Fatalf("邮件头不完整：%v", hdr)
	}
	if text != "你的验证码是 123456" || html != longHTML {
		t.Fatalf("正文往返不一致")
	}

	// 只有纯文本 / 只有 HTML
	raw, _ = buildMIME("a@example.com", "", "b@example.com", Message{Subject: "s", Text: "only text"}, now)
	if _, text, html := parseParts(t, raw); text != "only text" || html != "" {
		t.Fatalf("纯文本邮件不正确")
	}
	raw, _ = buildMIME("a@example.com", "", "b@example.com", Message{Subject: "s", HTML: "<b>x</b>"}, now)
	if _, text, html := parseParts(t, raw); text != "" || html != "<b>x</b>" {
		t.Fatalf("HTML 邮件不正确")
	}
	if _, err := buildMIME("a@example.com", "", "b@example.com", Message{Subject: "s"}, now); err == nil {
		t.Fatalf("空正文应失败")
	}
}

// 主题与显示名里的换行不能变成新的邮件头。
func TestBuildMIMEHeaderInjection(t *testing.T) {
	raw, err := buildMIME("a@example.com", "站点\r\nBcc: evil@example.com", "b@example.com",
		Message{Subject: "hello\r\nBcc: evil@example.com\r\n\r\ninjected body", Text: "body"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	hdr, text, _ := parseParts(t, raw)
	if hdr.Get("Bcc") != "" {
		t.Fatalf("出现了被注入的 Bcc 头")
	}
	if text != "body" {
		t.Fatalf("正文被注入内容污染：%q", text)
	}
}

func TestMemoryMailer(t *testing.T) {
	m := NewMemoryMailer()
	ctx := context.Background()
	_ = m.Send(ctx, Message{To: "a@example.com", Subject: "s1", Text: "验证码是：654321，5 分钟内有效"})
	_ = m.Send(ctx, Message{To: "b@example.com", Subject: "s2", Text: "商户号是 1001"})
	if m.Count() != 2 || m.LastCode("a@example.com") != "654321" || m.LastCode("b@example.com") != "" || m.LastCode("c@example.com") != "" {
		t.Fatalf("MemoryMailer 取验证码不正确")
	}
	boom := errors.New("boom")
	m.FailWith(boom)
	if err := m.Send(ctx, Message{To: "a@example.com"}); !errors.Is(err, boom) || m.Count() != 2 {
		t.Fatalf("FailWith 之后应返回错误且不记录邮件")
	}
	m.FailWith(nil)
	m.Reset()
	if m.Count() != 0 {
		t.Fatalf("Reset 之后应为空")
	}
}

// fakeSMTP 是一个只在本机回环地址上监听的最小 SMTP 服务器（不支持 STARTTLS），用来验证发信流程。
type fakeSMTP struct {
	ln       net.Listener
	mu       sync.Mutex
	auth     string
	from, to string
	data     []byte
	wg       sync.WaitGroup
}

func newFakeSMTP(t *testing.T) *fakeSMTP {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("无法监听本机端口：%v", err)
	}
	s := &fakeSMTP{ln: ln}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			s.serve(conn)
		}
	}()
	t.Cleanup(func() { ln.Close(); s.wg.Wait() })
	return s
}

func (s *fakeSMTP) port() int { return s.ln.Addr().(*net.TCPAddr).Port }

func (s *fakeSMTP) serve(conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	r := bufio.NewReader(conn)
	say := func(line string) { _, _ = conn.Write([]byte(line + "\r\n")) }
	say("220 fake.example.com ESMTP")
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		up := strings.ToUpper(line)
		switch {
		case strings.HasPrefix(up, "EHLO"):
			say("250-fake.example.com")
			say("250 AUTH PLAIN")
		case strings.HasPrefix(up, "AUTH PLAIN"):
			s.mu.Lock()
			s.auth = strings.TrimSpace(line[len("AUTH PLAIN"):])
			s.mu.Unlock()
			say("235 ok")
		case strings.HasPrefix(up, "MAIL FROM:"):
			s.mu.Lock()
			s.from = line[len("MAIL FROM:"):]
			s.mu.Unlock()
			say("250 ok")
		case strings.HasPrefix(up, "RCPT TO:"):
			s.mu.Lock()
			s.to = line[len("RCPT TO:"):]
			s.mu.Unlock()
			say("250 ok")
		case up == "DATA":
			say("354 go ahead")
			var buf bytes.Buffer
			for {
				l, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if l == ".\r\n" {
					break
				}
				buf.WriteString(l)
			}
			s.mu.Lock()
			s.data = buf.Bytes()
			s.mu.Unlock()
			say("250 queued")
		case up == "QUIT":
			say("221 bye")
			return
		default:
			say("502 not implemented")
		}
	}
}

func TestSMTPMailerSend(t *testing.T) {
	srv := newFakeSMTP(t)
	m := NewSMTPMailer(SMTPConfig{
		Host: "127.0.0.1", Port: srv.port(), User: "mailer@example.com", Pass: "smtp-test-pass",
		From: "noreply@example.com", FromName: "测试站点", Timeout: 5 * time.Second,
	})
	err := m.Send(context.Background(), Message{To: "user@example.com", Subject: "邮箱验证码", Text: "验证码 112233", HTML: "<p>验证码 <b>112233</b></p>"})
	if err != nil {
		t.Fatalf("发信失败：%v", err)
	}
	srv.mu.Lock()
	defer srv.mu.Unlock()
	cred, _ := base64.StdEncoding.DecodeString(srv.auth)
	if string(cred) != "\x00mailer@example.com\x00smtp-test-pass" {
		t.Fatalf("认证信息不正确")
	}
	if !strings.Contains(srv.from, "<noreply@example.com>") || !strings.Contains(srv.to, "<user@example.com>") {
		t.Fatalf("信封地址不正确：%q → %q", srv.from, srv.to)
	}
	_, text, html := parseParts(t, srv.data)
	if text != "验证码 112233" || !strings.Contains(html, "<b>112233</b>") {
		t.Fatalf("服务器收到的正文不正确")
	}
}

func TestSMTPMailerRefusals(t *testing.T) {
	srv := newFakeSMTP(t)
	ctx := context.Background()
	msg := Message{To: "user@example.com", Subject: "s", Text: "t"}

	// 要求加密（SSL=true）但服务器不支持 STARTTLS：拒绝在明文连接上发信
	strict := NewSMTPMailer(SMTPConfig{Host: "127.0.0.1", Port: srv.port(), SSL: true, From: "noreply@example.com", Timeout: 5 * time.Second})
	if err := strict.Send(ctx, msg); err == nil || !strings.Contains(err.Error(), "STARTTLS") {
		t.Fatalf("应拒绝明文发信，实际：%v", err)
	}
	srv.mu.Lock()
	if srv.data != nil {
		t.Fatalf("被拒绝时不应发出邮件内容")
	}
	srv.mu.Unlock()

	// 未配置
	if err := NewSMTPMailer(SMTPConfig{}).Send(ctx, msg); err == nil {
		t.Fatalf("未配置时应失败")
	}
	if (SMTPConfig{Host: "smtp.example.com", Port: 465}).Configured() {
		t.Fatalf("缺少发件人时不应视为已配置")
	}
	if !(SMTPConfig{Host: "smtp.example.com", Port: 465, User: "u@example.com"}).Configured() {
		t.Fatalf("发件人缺省取登录账号")
	}
	// 收件人地址非法（含换行）在连接之前就被拒绝
	ok := NewSMTPMailer(SMTPConfig{Host: "127.0.0.1", Port: srv.port(), From: "noreply@example.com", Timeout: 5 * time.Second})
	if err := ok.Send(ctx, Message{To: "user@example.com\r\nRCPT TO:<evil@example.com>", Subject: "s", Text: "t"}); err == nil {
		t.Fatalf("非法收件人应失败")
	}
	// 连接失败时错误信息里不含口令
	down := NewSMTPMailer(SMTPConfig{Host: "127.0.0.1", Port: closedPort(t), User: "u@example.com", Pass: "smtp-test-pass", Timeout: 2 * time.Second})
	if err := down.Send(ctx, msg); err == nil || strings.Contains(err.Error(), "smtp-test-pass") {
		t.Fatalf("连接失败应返回不含口令的错误：%v", err)
	}
}

func closedPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("无法监听本机端口：%v", err)
	}
	p := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	return p
}
