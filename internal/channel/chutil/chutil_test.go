package chutil

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
)

// ---------------------------------------------------------------- HTTP

func TestDoStripsURLFromErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(300 * time.Millisecond):
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	client := srv.Client()
	client.Timeout = 30 * time.Millisecond
	_, _, err := Get(context.Background(), client, srv.URL+"/api?key=TOPSECRET")
	var ne *NetError
	if !errors.As(err, &ne) || !ne.Timeout() || !IsUnknownOutcome(err) {
		t.Fatalf("err = %T %v", err, err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Error("超时错误应能被 errors.Is(context.DeadlineExceeded) 识别")
	}
	if strings.Contains(err.Error(), "TOPSECRET") || strings.Contains(err.Error(), "/api") {
		t.Errorf("错误信息包含 URL: %v", err)
	}
	if _, _, err := Get(context.Background(), client, "http://[::1"); err == nil || strings.Contains(err.Error(), "::1") {
		t.Errorf("非法地址的错误不应回显地址: %v", err)
	}
	if IsUnknownOutcome(channel.NewError("X", "业务错误")) {
		t.Error("业务错误不是结果未知")
	}
}

func TestDoLimitsBody(t *testing.T) {
	size := MaxBodySize
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(bytes.Repeat([]byte("a"), size))
	}))
	defer srv.Close()
	status, body, err := PostForm(context.Background(), srv.Client(), srv.URL, url.Values{"a": {"1"}})
	if err != nil || status != 200 || len(body) != MaxBodySize {
		t.Fatalf("恰好 1MB 应成功: %d %d %v", status, len(body), err)
	}
	size = MaxBodySize + 1
	if _, _, err := Get(context.Background(), srv.Client(), srv.URL); err == nil || !strings.Contains(err.Error(), "1MB") {
		t.Fatalf("超过 1MB 应失败: %v", err)
	}
}

func TestPostSendsBodyAndContentType(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		io.WriteString(w, r.Method+"|"+r.Header.Get("Content-Type")+"|"+string(b))
	}))
	defer srv.Close()
	_, body, err := PostForm(context.Background(), srv.Client(), srv.URL, url.Values{"b": {"2 3"}, "a": {"中"}})
	if err != nil || string(body) != "POST|application/x-www-form-urlencoded;charset=utf-8|a=%E4%B8%AD&b=2+3" {
		t.Fatalf("body = %s err = %v", body, err)
	}
}

func selfSignedPair(t *testing.T) (certPEM, keyPEM string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: "client"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kder, _ := x509.MarshalPKCS8PrivateKey(key)
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kder}))
}

func TestClientWithCert(t *testing.T) {
	var sawCert bool
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawCert = len(r.TLS.PeerCertificates) == 1 && r.TLS.PeerCertificates[0].Subject.CommonName == "client"
	}))
	srv.TLS = &tls.Config{ClientAuth: tls.RequireAnyClientCert}
	srv.StartTLS()
	defer srv.Close()

	base := srv.Client()
	base.Timeout = 5 * time.Second
	if _, _, err := Get(context.Background(), base, srv.URL); err == nil {
		t.Fatal("不带客户端证书的请求应被服务端拒绝")
	}
	cert, key := selfSignedPair(t)
	// 模拟后台粘贴：CRLF 换行 + 首尾空白。
	c, closeIdle, err := ClientWithCert(base, "  "+strings.ReplaceAll(cert, "\n", "\r\n"), key+"\n\n")
	if err != nil {
		t.Fatal(err)
	}
	defer closeIdle()
	if c.Timeout != base.Timeout {
		t.Error("应保留模板客户端的超时设置")
	}
	if c.Transport == base.Transport {
		t.Error("不得修改模板客户端的 Transport")
	}
	if status, _, err := Get(context.Background(), c, srv.URL); err != nil || status != 200 || !sawCert {
		t.Fatalf("status = %d err = %v sawCert = %v", status, err, sawCert)
	}
	if base.Transport.(*http.Transport).TLSClientConfig.Certificates != nil {
		t.Error("模板客户端被附加了证书")
	}

	var ce *channel.Error
	if _, _, err := ClientWithCert(base, "", ""); !errors.As(err, &ce) {
		t.Errorf("未配置证书: %v", err)
	}
	if _, _, err := ClientWithCert(base, cert, "not a key SECRETKEY"); !errors.As(err, &ce) || strings.Contains(err.Error(), "SECRETKEY") {
		t.Errorf("证书格式错误: %v", err)
	}
	_, otherKey := selfSignedPair(t)
	if _, _, err := ClientWithCert(base, cert, otherKey); !errors.As(err, &ce) {
		t.Errorf("证书与私钥不匹配: %v", err)
	}
	if _, _, err := ClientWithCert(&http.Client{Transport: roundTripper{}}, cert, key); err == nil {
		t.Error("自定义 RoundTripper 无法附加证书，应报错")
	}
	// nil / 无 Transport 的客户端以默认 Transport 为模板。
	if c, _, err := ClientWithCert(nil, cert, key); err != nil || c.Transport == nil {
		t.Errorf("nil 客户端: %v", err)
	}
}

// 插件实际拿到的是 Deps.WithMetrics 包了一层指标埋点的客户端：附加证书时要拆开包装、改底层 Transport 再包回去，
// 而不是因为 Transport 类型不是 *http.Transport 就报错（这曾让微信 V2 退款等双向 TLS 接口全部失败）。
func TestClientWithCertThroughMetricsWrapper(t *testing.T) {
	var sawCert bool
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawCert = len(r.TLS.PeerCertificates) == 1 && r.TLS.PeerCertificates[0].Subject.CommonName == "client"
	}))
	srv.TLS = &tls.Config{ClientAuth: tls.RequireAnyClientCert}
	srv.StartTLS()
	defer srv.Close()

	d := channel.Deps{HTTP: srv.Client()}.WithMetrics("certtest")
	if _, ok := d.HTTP.Transport.(channel.TransportWrapper); !ok {
		t.Fatal("WithMetrics 应返回可拆开的包装 Transport")
	}
	cert, key := selfSignedPair(t)
	c, closeIdle, err := ClientWithCert(d.HTTP, cert, key)
	if err != nil {
		t.Fatalf("经指标包装的客户端附加证书失败：%v", err)
	}
	defer closeIdle()
	if _, ok := c.Transport.(channel.TransportWrapper); !ok {
		t.Error("附加证书后应保留指标包装层")
	}
	if status, _, err := Get(context.Background(), c, srv.URL); err != nil || status != 200 || !sawCert {
		t.Fatalf("status = %d err = %v sawCert = %v", status, err, sawCert)
	}
	// 原客户端不受影响：仍是不带证书的请求，被服务端拒绝
	if _, _, err := Get(context.Background(), d.HTTP, srv.URL); err == nil {
		t.Error("模板客户端被附加了证书")
	}
}

type roundTripper struct{}

func (roundTripper) RoundTrip(*http.Request) (*http.Response, error) { return nil, errors.New("x") }

// ---------------------------------------------------------------- XML

func TestParseFlatXML(t *testing.T) {
	got, err := ParseFlatXML([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<xml>
  <return_code><![CDATA[SUCCESS]]></return_code>
  <total_fee>1230</total_fee>
  <attach><![CDATA[a<b>&c]]></attach>
  <esc>1 &lt; 2 &amp; 3</esc>
  <empty></empty>
</xml>`), 0)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"return_code": "SUCCESS", "total_fee": "1230", "attach": "a<b>&c", "esc": "1 < 2 & 3", "empty": ""}
	if len(got) != len(want) {
		t.Fatalf("got = %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}

	bad := map[string]string{
		"空":       ``,
		"非 XML":   `hello`,
		"未闭合":     `<xml><a>1</a>`,
		"嵌套":      `<xml><a><b>1</b></a></xml>`,
		"无字段":     `<xml></xml>`,
		"DOCTYPE": `<!DOCTYPE foo><xml><a>1</a></xml>`,
		"外部实体":    `<?xml version="1.0"?><!DOCTYPE x [<!ENTITY xxe SYSTEM "file:///etc/hostname">]><xml><a>&xxe;</a></xml>`,
		"实体膨胀":    `<!DOCTYPE x [<!ENTITY a "aaaaaaaaaa"><!ENTITY b "&a;&a;&a;&a;">]><xml><a>&b;</a></xml>`,
		"未声明实体":   `<xml><a>&undefined;</a></xml>`,
		"超过自定义上限": `<xml><a>` + strings.Repeat("x", 200) + `</a></xml>`,
	}
	for name, in := range bad {
		max := 0
		if name == "超过自定义上限" {
			max = 100
		}
		if _, err := ParseFlatXML([]byte(in), max); err == nil {
			t.Errorf("%s: 应解析失败", name)
		}
	}
	if _, err := ParseFlatXML([]byte("<xml><a>"+strings.Repeat("x", MaxXMLSize)+"</a></xml>"), 0); err == nil {
		t.Error("超过默认上限应失败")
	}
	var many strings.Builder
	many.WriteString("<xml>")
	for i := 0; i < maxXMLFields+1; i++ {
		many.WriteString("<k" + strings.Repeat("a", i%7) + big.NewInt(int64(i)).String() + ">1</k" + strings.Repeat("a", i%7) + big.NewInt(int64(i)).String() + ">")
	}
	many.WriteString("</xml>")
	if _, err := ParseFlatXML([]byte(many.String()), MaxBodySize); err == nil {
		t.Error("字段过多应失败")
	}
}

func TestBuildFlatXMLRoundTrip(t *testing.T) {
	in := map[string]string{"b": "2", "a": `x<y>&"z"]]>`, "skip": "", "body": "中文 商品"}
	out := BuildFlatXML(in)
	if !bytes.HasPrefix(out, []byte("<xml><a>")) || bytes.Contains(out, []byte("<skip>")) {
		t.Errorf("out = %s", out)
	}
	back, err := ParseFlatXML(out, 0)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range in {
		if v != "" && back[k] != v {
			t.Errorf("%s 往返后 = %q, want %q", k, back[k], v)
		}
	}
	if string(BuildFlatXML(in)) != string(out) {
		t.Error("输出应稳定")
	}
}

// ---------------------------------------------------------------- 密钥

func TestKeyParsing(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p8, _ := x509.MarshalPKCS8PrivateKey(key)
	p1 := x509.MarshalPKCS1PrivateKey(key)
	for name, in := range map[string]string{
		"pkcs8 裸":   base64.StdEncoding.EncodeToString(p8),
		"pkcs8 PEM": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: p8})),
		"pkcs1 PEM": string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: p1})),
		"一行 PEM":    "-----BEGIN RSA PRIVATE KEY-----" + base64.StdEncoding.EncodeToString(p1) + "-----END RSA PRIVATE KEY-----",
	} {
		got, err := ParseRSAPrivateKey(in)
		if err != nil || !got.Equal(key) {
			t.Errorf("%s: %v", name, err)
		}
	}
	pub, _ := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if got, err := ParseRSAPublicKey(base64.StdEncoding.EncodeToString(pub)); err != nil || !got.Equal(&key.PublicKey) {
		t.Errorf("公钥: %v", err)
	}
	// 非 RSA 密钥应被拒绝，且错误信息不回显密钥内容。
	ec, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	ecDER, _ := x509.MarshalPKCS8PrivateKey(ec)
	ecB64 := base64.StdEncoding.EncodeToString(ecDER)
	if _, err := ParseRSAPrivateKey(ecB64); err == nil || strings.Contains(err.Error(), ecB64[:20]) {
		t.Errorf("EC 私钥: %v", err)
	}
	ecPub, _ := x509.MarshalPKIXPublicKey(&ec.PublicKey)
	if _, err := ParseRSAPublicKey(base64.StdEncoding.EncodeToString(ecPub)); err == nil {
		t.Error("EC 公钥应被拒绝")
	}
	for _, bad := range []string{"", "   ", "***", "QUJD"} {
		if _, err := ParseRSAPrivateKey(bad); err == nil {
			t.Errorf("私钥 %q 应解析失败", bad)
		}
		if _, err := ParseRSAPublicKey(bad); err == nil {
			t.Errorf("公钥 %q 应解析失败", bad)
		}
	}
	if len(PEMCertificates("no cert here")) != 0 {
		t.Error("没有证书时应返回空")
	}
	if _, err := RSAPublicKeyFromCert("-----BEGIN CERTIFICATE-----\nQUJD\n-----END CERTIFICATE-----"); err == nil {
		t.Error("非法证书应失败")
	}
}

// ---------------------------------------------------------------- 表单与杂项

func TestAutoSubmitForm(t *testing.T) {
	html := AutoSubmitForm(`https://gw.example.com/pay?a=1&b="2"`, "POST", "点击<继续>", url.Values{
		"name": {`"><script>alert(1)</script>`}, "empty": {""}, "a": {"1"},
	})
	for _, want := range []string{
		`action="https://gw.example.com/pay?a=1&amp;b=&#34;2&#34;"`, `method="POST"`,
		`name="name" value="&#34;&gt;&lt;script&gt;alert(1)&lt;/script&gt;"`,
		`<button type="submit">点击&lt;继续&gt;</button>`, `document.getElementById("paysubmit").submit()`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("表单缺少 %s\n%s", want, html)
		}
	}
	if strings.Contains(html, `name="empty"`) {
		t.Error("空值不应输出")
	}
	if strings.Index(html, `name="a"`) > strings.Index(html, `name="name"`) {
		t.Error("字段应按名称排序，保证输出稳定")
	}
}

func TestSignString(t *testing.T) {
	m := map[string]string{"b": "2", "a": "1&=x", "c": "", "sign": "s"}
	got := SignString(m, func(k, v string) bool { return k == "sign" || v == "" })
	if got != "a=1&=x&b=2" {
		t.Errorf("got %q", got)
	}
	if SignString(map[string]string{"z": "", "y": "1"}, nil) != "y=1&z=" {
		t.Error("skip 为 nil 时不应跳过任何字段")
	}
	f := Flatten(url.Values{"a": {"1", "2"}, "b": {}})
	if f["a"] != "1" || len(f) != 1 {
		t.Errorf("Flatten = %v", f)
	}
}

func TestMisc(t *testing.T) {
	if got := TruncateBytes("会员会员", 7); got != "会员" {
		t.Errorf("TruncateBytes = %q", got)
	}
	if got := TruncateBytes("abc", 10); got != "abc" {
		t.Errorf("TruncateBytes = %q", got)
	}
	if got := TruncateBytes("会", 2); got != "" {
		t.Errorf("TruncateBytes = %q", got)
	}
	n := NewNonce(nil)
	a, b := n(), n()
	if len(a) != 32 || a == b {
		t.Errorf("nonce = %s / %s", a, b)
	}
	if got := NewNonce(bytes.NewReader(bytes.Repeat([]byte{0xab}, 16)))(); got != strings.Repeat("ab", 16) {
		t.Errorf("注入随机源后 nonce = %s", got)
	}
	if u, err := BaseURL("", "https://d.example.com"); err != nil || u != "https://d.example.com" {
		t.Errorf("BaseURL 默认值: %s %v", u, err)
	}
	for _, bad := range []string{"ftp://x", "javascript:alert(1)", "//x", "x.example.com"} {
		if _, err := BaseURL(bad, ""); err == nil {
			t.Errorf("BaseURL(%q) 应失败", bad)
		}
	}
	tm := ParseBeijing("2006-01-02 15:04:05", "2026-12-11 10:00:05")
	if !tm.Equal(time.Date(2026, 12, 11, 2, 0, 5, 0, time.UTC)) {
		t.Errorf("ParseBeijing = %v", tm)
	}
	if !ParseBeijing("2006-01-02", "bad").IsZero() || !ParseBeijing("2006-01-02", "").IsZero() {
		t.Error("解析失败应返回零值")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := Sleep(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Errorf("Sleep 应随 context 结束: %v", err)
	}
	if err := Sleep(context.Background(), time.Millisecond); err != nil {
		t.Errorf("Sleep: %v", err)
	}
	if Cfg(nil, "a") != "" || Cfg(&channel.Channel{Config: map[string]string{"a": " v\n"}}, "a") != "v" {
		t.Error("Cfg 应去除空白并容忍 nil")
	}
	if FirstNonEmpty("", "", "x", "y") != "x" || FirstNonEmpty() != "" {
		t.Error("FirstNonEmpty")
	}
}

// 回归（安全审查 D6）：子通道的密钥由商户自己填写，超过 4096 位的 RSA 密钥一律拒绝
// （上游的密钥与证书都在 2048~4096 位之间）。
func TestRSAKeySizeLimit(t *testing.T) {
	fake := func(bits int) *big.Int {
		n, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), uint(bits-1)))
		if err != nil {
			t.Fatal(err)
		}
		n.SetBit(n, bits-1, 1)
		n.SetBit(n, 0, 1)
		return n
	}
	b64 := base64.StdEncoding.EncodeToString
	ok, _ := x509.MarshalPKIXPublicKey(&rsa.PublicKey{N: fake(4096), E: 65537})
	if _, err := ParseRSAPublicKey(b64(ok)); err != nil {
		t.Fatalf("4096 位公钥应接受：%v", err)
	}
	for _, bits := range []int{4097, 16384, 48000} {
		pub := &rsa.PublicKey{N: fake(bits), E: 65537}
		pkix, _ := x509.MarshalPKIXPublicKey(pub)
		if _, err := ParseRSAPublicKey(b64(pkix)); err == nil || !strings.Contains(err.Error(), "4096") {
			t.Errorf("%d 位公钥应被拒绝：%v", bits, err)
		}
		if _, err := ParseRSAPublicKey(b64(x509.MarshalPKCS1PublicKey(pub))); err == nil || !strings.Contains(err.Error(), "4096") {
			t.Errorf("%d 位 PKCS#1 公钥应被拒绝：%v", bits, err)
		}
	}
}
