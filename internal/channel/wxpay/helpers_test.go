package wxpay

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
)

const (
	testKey   = "0123456789abcdef0123456789abcdef"
	testAppID = "wx0000000000000001"
	testMchID = "1900000001"
)

var fixedNow = time.Date(2026, 12, 11, 2, 0, 0, 0, time.UTC) // 北京时间 10:00:00

// 无需签名应答的接口（企业付款系列）。
var unsignedPaths = map[string]bool{
	"/mmpaymkttransfers/promotion/transfers": true,
	"/mmpaymkttransfers/gettransferinfo":     true,
}

// wxServer 是模拟的微信支付接口：校验请求签名，按路径分发，并对应答加签。
type wxServer struct {
	t        testing.TB
	srv      *httptest.Server
	mu       sync.Mutex
	calls    []wxCall
	handlers map[string]func(req map[string]string) map[string]string
	badSign  bool
	delay    time.Duration
}

type wxCall struct {
	Path     string
	Req      map[string]string
	PeerCert bool // 请求是否携带了客户端证书
}

func newWxServer(t testing.TB) *wxServer {
	s := &wxServer{t: t, handlers: map[string]func(map[string]string) map[string]string{}}
	s.srv = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.srv.Close)
	return s
}

// newWxTLSServer 启动要求客户端证书的 TLS 服务，用于验证双向 TLS。
func newWxTLSServer(t testing.TB) *wxServer {
	s := &wxServer{t: t, handlers: map[string]func(map[string]string) map[string]string{}}
	s.srv = httptest.NewUnstartedServer(http.HandlerFunc(s.serve))
	s.srv.TLS = &tls.Config{ClientAuth: tls.RequireAnyClientCert}
	s.srv.StartTLS()
	t.Cleanup(s.srv.Close)
	return s
}

func (s *wxServer) on(path string, h func(req map[string]string) map[string]string) {
	s.handlers[path] = h
}

func (s *wxServer) serve(w http.ResponseWriter, r *http.Request) {
	if s.delay > 0 {
		select {
		case <-time.After(s.delay):
		case <-r.Context().Done():
			return
		}
	}
	raw, _ := io.ReadAll(r.Body)
	req, err := chutil.ParseFlatXML(raw, 0)
	if err != nil {
		s.t.Errorf("请求不是合法 XML: %v", err)
		return
	}
	if !verifySign(req, testKey) {
		s.t.Errorf("请求签名无效: %s", r.URL.Path)
		w.Write(chutil.BuildFlatXML(map[string]string{"return_code": "FAIL", "return_msg": "签名错误"}))
		return
	}
	s.mu.Lock()
	s.calls = append(s.calls, wxCall{Path: r.URL.Path, Req: req, PeerCert: r.TLS != nil && len(r.TLS.PeerCertificates) > 0})
	h := s.handlers[r.URL.Path]
	s.mu.Unlock()
	resp := map[string]string{"return_code": "FAIL", "return_msg": "未注册的接口"}
	if h != nil {
		resp = h(req)
	}
	if resp["return_code"] == "" {
		resp["return_code"] = "SUCCESS"
	}
	if resp["result_code"] == "" && resp["return_code"] == "SUCCESS" {
		resp["result_code"] = "SUCCESS"
	}
	if !unsignedPaths[r.URL.Path] && resp["return_code"] == "SUCCESS" {
		resp["nonce_str"] = "servernonce"
		// 分账系列接口：请求用 HMAC-SHA256，应答也用它签名且不回显 sign_type。
		resp["sign"] = sign(resp, testKey, req["sign_type"])
		if s.badSign {
			resp["sign"] = strings.Repeat("0", 32)
		}
	}
	w.Write(cdataXML(resp))
}

// cdataXML 按微信的真实风格输出（值包在 CDATA 里），顺带覆盖解析器对 CDATA 的处理。
func cdataXML(m map[string]string) []byte {
	var b bytes.Buffer
	b.WriteString("<xml>")
	for k, v := range m {
		b.WriteString("<" + k + "><![CDATA[" + v + "]]></" + k + ">")
	}
	b.WriteString("</xml>")
	return b.Bytes()
}

func (s *wxServer) paths() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, len(s.calls))
	for i, c := range s.calls {
		out[i] = c.Path
	}
	return strings.Join(out, ",")
}

func (s *wxServer) last() wxCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.calls) == 0 {
		s.t.Fatalf("服务端没有收到任何请求")
	}
	return s.calls[len(s.calls)-1]
}

// zeroReader 是确定性的随机源，使 nonce_str 固定为 32 个 0。
type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 0
	}
	return len(p), nil
}

func newPlugin(client *http.Client) *Plugin {
	p := New(channel.Deps{
		HTTP:   client,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now:    func() time.Time { return fixedNow },
	}, WithRand(zeroReader{}))
	p.scanFirstWait, p.scanInterval, p.reverseInterval = time.Millisecond, time.Millisecond, time.Millisecond
	return p
}

func testChannel(apiBase string, appTypes ...string) *channel.Channel {
	return &channel.Channel{
		ID: 2, Plugin: "wxpay", PayType: "wxpay", AppTypes: appTypes,
		Config: map[string]string{"appid": testAppID, "appmchid": testMchID, "appkey": testKey, "api_base": apiBase},
	}
}

func testOrder() *channel.Order {
	return &channel.Order{
		TradeNo:   "2026121110000000001",
		Name:      "VIP会员 <1&2>",
		Amount:    1230,
		ClientIP:  "203.0.113.9",
		CreatedAt: fixedNow,
		ExpireAt:  fixedNow.Add(30 * time.Minute),
	}
}

var (
	certOnce         sync.Once
	clientCertPEM    string
	clientCertKeyPEM string
)

// clientCert 生成一对自签的客户端证书（模拟 apiclient_cert.pem / apiclient_key.pem）。
func clientCert(tb testing.TB) (certPEM, keyPEM string) {
	tb.Helper()
	certOnce.Do(func() {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			panic(err)
		}
		tpl := &x509.Certificate{
			SerialNumber: big.NewInt(1),
			Subject:      pkix.Name{CommonName: "test-merchant"},
			NotBefore:    time.Now().Add(-time.Hour),
			NotAfter:     time.Now().Add(24 * time.Hour),
			KeyUsage:     x509.KeyUsageDigitalSignature,
			ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		}
		der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
		if err != nil {
			panic(err)
		}
		kder, _ := x509.MarshalPKCS8PrivateKey(key)
		clientCertPEM = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
		clientCertKeyPEM = string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kder}))
	})
	return clientCertPEM, clientCertKeyPEM
}

// certChannel 返回配置了 API 证书的通道（证书内容模拟后台 textarea 粘贴，带 CRLF）。
func certChannel(tb testing.TB, apiBase string, appTypes ...string) *channel.Channel {
	ch := testChannel(apiBase, appTypes...)
	cert, key := clientCert(tb)
	ch.Config["sslcert"] = strings.ReplaceAll(cert, "\n", "\r\n")
	ch.Config["sslkey"] = "\n" + key + "\n"
	return ch
}

// signedNotify 生成一份带签名的通知报文。
func signedNotify(fields map[string]string, signType string) []byte {
	m := map[string]string{}
	for k, v := range fields {
		m[k] = v
	}
	if signType != "" && signType != "MD5" {
		m["sign_type"] = signType
	}
	m["sign"] = sign(m, testKey, signType)
	return cdataXML(m)
}

func notifyFields() map[string]string {
	return map[string]string{
		"return_code": "SUCCESS", "result_code": "SUCCESS", "appid": testAppID, "mch_id": testMchID,
		"nonce_str": "5K8264ILTKCH16CQ2502SI8ZNMTM67VS", "openid": "oTestOpenid0000000000000001",
		"trade_type": "NATIVE", "bank_type": "OTHERS", "total_fee": "1230", "cash_fee": "1230",
		"transaction_id": "4200000000202612110000000001", "out_trade_no": "2026121110000000001",
		"time_end": "20261211100005", "is_subscribe": "N",
	}
}
