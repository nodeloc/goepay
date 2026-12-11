package alipay

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
)

// 测试密钥只生成一次（2048 位 RSA 生成较慢）。
var (
	keyOnce    sync.Once
	appKey     *rsa.PrivateKey // 模拟商户应用密钥
	alipayKey  *rsa.PrivateKey // 模拟支付宝密钥
	appCertPEM string
	aliCertPEM string
	rootPEM    string
)

func testKeys(tb testing.TB) {
	tb.Helper()
	keyOnce.Do(func() {
		var err error
		if appKey, err = rsa.GenerateKey(rand.Reader, 2048); err != nil {
			panic(err)
		}
		if alipayKey, err = rsa.GenerateKey(rand.Reader, 2048); err != nil {
			panic(err)
		}
		issuer := pkix.Name{Country: []string{"CN"}, Organization: []string{"Ant Financial"},
			OrganizationalUnit: []string{"Certification Authority"}, CommonName: "Ant Financial Certification Authority Class 2 R1"}
		appCertPEM = selfSigned(issuer, big.NewInt(20240101), appKey, &appKey.PublicKey, x509.SHA256WithRSA)
		aliCertPEM = selfSigned(issuer, big.NewInt(20240102), alipayKey, &alipayKey.PublicKey, x509.SHA256WithRSA)
		ec, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		root := pkix.Name{Country: []string{"CN"}, Organization: []string{"Ant Financial"}, CommonName: "Ant Root R1"}
		rootPEM = selfSigned(root, big.NewInt(1001), alipayKey, &alipayKey.PublicKey, x509.SHA256WithRSA) +
			selfSigned(root, big.NewInt(1002), ec, &ec.PublicKey, x509.ECDSAWithSHA256) + // 模拟被跳过的非 RSA 证书
			selfSigned(root, big.NewInt(1003), alipayKey, &alipayKey.PublicKey, x509.SHA1WithRSA)
	})
}

func selfSigned(name pkix.Name, serial *big.Int, priv any, pub any, alg x509.SignatureAlgorithm) string {
	tpl := &x509.Certificate{
		SerialNumber:       serial,
		Subject:            name,
		Issuer:             name,
		NotBefore:          time.Unix(1700000000, 0),
		NotAfter:           time.Unix(2000000000, 0),
		SignatureAlgorithm: alg,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, pub, priv)
	if err != nil {
		panic(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

func pkcs8B64(k *rsa.PrivateKey) string {
	der, _ := x509.MarshalPKCS8PrivateKey(k)
	return base64.StdEncoding.EncodeToString(der)
}

func pkixB64(k *rsa.PublicKey) string {
	der, _ := x509.MarshalPKIXPublicKey(k)
	return base64.StdEncoding.EncodeToString(der)
}

var fixedNow = time.Date(2026, 12, 11, 2, 0, 0, 0, time.UTC) // 北京时间 10:00:00

// gateway 是模拟的支付宝网关：校验请求签名，按 method 分发，并用「支付宝私钥」对响应加签。
type gateway struct {
	t        testing.TB
	srv      *httptest.Server
	mu       sync.Mutex
	calls    []gwCall
	handlers map[string]func(c gwCall) string // 返回业务节点 JSON
	tamper   bool                             // 加签后篡改响应
	escape   bool                             // 加签后把 / 转义成 \/（模拟部分网关的输出）
	unsigned bool                             // 不返回签名
	delay    time.Duration
}

type gwCall struct {
	Method string
	Form   url.Values
	Biz    map[string]any
}

func newGateway(t testing.TB) *gateway {
	testKeys(t)
	g := &gateway{t: t, handlers: map[string]func(gwCall) string{}}
	g.srv = httptest.NewServer(http.HandlerFunc(g.serve))
	t.Cleanup(g.srv.Close)
	return g
}

func (g *gateway) on(method string, h func(c gwCall) string) { g.handlers[method] = h }

func (g *gateway) serve(w http.ResponseWriter, r *http.Request) {
	if g.delay > 0 {
		select {
		case <-time.After(g.delay):
		case <-r.Context().Done():
			return
		}
	}
	_ = r.ParseForm()
	form := r.PostForm
	method := form.Get("method")
	node := strings.ReplaceAll(method, ".", "_") + "_response"
	if err := rsa2Verify(&appKey.PublicKey, []byte(signContent(form)), form.Get("sign")); err != nil {
		g.t.Errorf("网关收到的请求签名无效: method=%s", method)
		io.WriteString(w, `{"error_response":{"code":"40002","msg":"Invalid Arguments","sub_code":"isv.invalid-signature","sub_msg":"无效签名"}}`)
		return
	}
	call := gwCall{Method: method, Form: form}
	if bc := form.Get("biz_content"); bc != "" {
		if err := json.Unmarshal([]byte(bc), &call.Biz); err != nil {
			g.t.Errorf("biz_content 不是合法 JSON: %v", err)
		}
	}
	g.mu.Lock()
	g.calls = append(g.calls, call)
	h := g.handlers[method]
	g.mu.Unlock()
	body := `{"code":"40004","msg":"Business Failed","sub_code":"ACQ.TEST_NO_HANDLER","sub_msg":"未注册的接口"}`
	if h != nil {
		body = h(call)
	}
	sign, _ := rsa2Sign(alipayKey, body)
	if g.tamper {
		body = strings.Replace(body, `"10000"`, `"10000" `, 1)
	}
	if g.escape {
		body = strings.ReplaceAll(body, "/", `\/`)
	}
	if g.unsigned {
		io.WriteString(w, `{"`+node+`":`+body+`}`)
		return
	}
	io.WriteString(w, `{"`+node+`":`+body+`,"sign":"`+sign+`"}`)
}

func (g *gateway) methods() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]string, len(g.calls))
	for i, c := range g.calls {
		out[i] = c.Method
	}
	return out
}

func (g *gateway) last() gwCall {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.calls) == 0 {
		g.t.Fatalf("网关没有收到任何请求")
	}
	return g.calls[len(g.calls)-1]
}

func newPlugin(client *http.Client) *Plugin {
	p := New(channel.Deps{
		HTTP:   client,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now:    func() time.Time { return fixedNow },
	})
	p.scanFirstWait, p.scanInterval, p.cancelInterval = time.Millisecond, time.Millisecond, time.Millisecond
	return p
}

// keyChannel 返回密钥模式的通道。
func keyChannel(gatewayURL string, appTypes ...string) *channel.Channel {
	return &channel.Channel{
		ID: 1, Plugin: "alipay", PayType: "alipay", AppTypes: appTypes,
		Config: map[string]string{
			"sign_type":   "0",
			"appid":       "2021000000000001",
			"appsecret":   pkcs8B64(appKey),
			"appkey":      pkixB64(&alipayKey.PublicKey),
			"gateway_url": gatewayURL,
		},
	}
}

// certChannel 返回证书模式的通道。
func certChannel(gatewayURL string, appTypes ...string) *channel.Channel {
	ch := keyChannel(gatewayURL, appTypes...)
	ch.Config["sign_type"] = "1"
	ch.Config["appkey"] = ""
	ch.Config["app_cert"] = appCertPEM
	ch.Config["alipay_cert"] = aliCertPEM
	ch.Config["root_cert"] = rootPEM
	ch.Config["appmchid"] = "2088000000000009"
	return ch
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

// signedNotify 用「支付宝私钥」生成一份通知参数。
func signedNotify(fields map[string]string) url.Values {
	v := url.Values{}
	for k, val := range fields {
		v.Set(k, val)
	}
	v.Set("sign_type", "RSA2")
	sign, _ := rsa2Sign(alipayKey, signContent(v, "sign_type"))
	v.Set("sign", sign)
	return v
}
