package alipay

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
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

// 支付宝公钥证书轮换：证书模式下同步响应带 alipay_cert_sn，与配置的支付宝公钥证书不一致时，
// 调用 alipay.open.app.alipaycert.download 下载新证书，用支付宝根证书校验签发链后再验签。
// 依据：支付宝开放平台「公钥证书方式」/「支付宝公钥证书更换」与 alipay.open.app.alipaycert.download 接口说明；
// 官方 Java SDK DefaultAlipayClient 在证书模式下的同名逻辑（alipay_cert_sn 不一致时下载并校验后验签）。

type testCA struct {
	cert *x509.Certificate
	key  *rsa.PrivateKey
	pem  string
}

var (
	rotOnce                         sync.Once
	rotRoot, rotInter, rogueRoot    *testCA
	rotOldKey, rotNewKey            *rsa.PrivateKey
	rotOldPEM, rotNewPEM, rotExpPEM string // 叶子证书（各自带中间证书）
	rotOldSN, rotNewSN, rotExpSN    string
	rogueLeafPEM, rogueSN           string
	rotSerial                       int64
	rotSerialMu                     sync.Mutex
)

var (
	rotNotBefore = time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	rotNotAfter  = time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
)

func nextSerial() *big.Int {
	rotSerialMu.Lock()
	defer rotSerialMu.Unlock()
	rotSerial++
	return big.NewInt(880000 + rotSerial)
}

func certPEM(der []byte) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

func newCA(name string, parent *testCA) *testCA {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	tpl := &x509.Certificate{
		SerialNumber:          nextSerial(),
		Subject:               pkix.Name{Country: []string{"CN"}, Organization: []string{"Ant Financial"}, OrganizationalUnit: []string{"Certification Authority"}, CommonName: name},
		NotBefore:             rotNotBefore,
		NotAfter:              rotNotAfter,
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		SignatureAlgorithm:    x509.SHA256WithRSA,
	}
	signer, signerKey := tpl, key
	if parent != nil {
		signer, signerKey = parent.cert, parent.key
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, signer, &key.PublicKey, signerKey)
	if err != nil {
		panic(err)
	}
	c, _ := x509.ParseCertificate(der)
	return &testCA{cert: c, key: key, pem: certPEM(der)}
}

// alipaySubject 是测试里「支付宝公钥证书」的主体；换证后通用名可以不同，组织信息不变。
func alipaySubject(cn string) pkix.Name {
	return pkix.Name{Country: []string{"CN"}, Organization: []string{"Test Alipay"}, OrganizationalUnit: []string{"Alipay.com"}, CommonName: cn}
}

// issueLeaf 用 CA 签发一张「支付宝公钥证书」，返回 证书 + 中间证书 的 PEM（与支付宝下发的文件结构一致）与其 SN。
func issueLeaf(ca *testCA, key *rsa.PrivateKey, notAfter time.Time) (string, string) {
	return issueLeafFor(ca, key, notAfter, alipaySubject("test-alipay-public-key"), false)
}

// issueLeafFor 签发主体为 subject 的证书；isCA 为 true 时签成 CA 证书。
func issueLeafFor(ca *testCA, key *rsa.PrivateKey, notAfter time.Time, subject pkix.Name, isCA bool) (string, string) {
	tpl := &x509.Certificate{
		SerialNumber: nextSerial(),
		Subject:      subject,
		NotBefore:    rotNotBefore,
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
	}
	if isCA {
		tpl.IsCA, tpl.BasicConstraintsValid = true, true
		tpl.KeyUsage |= x509.KeyUsageCertSign
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		panic(err)
	}
	sn, err := certSNOf(der)
	if err != nil {
		panic(err)
	}
	return certPEM(der) + ca.pem, sn
}

func rotationKeys(tb testing.TB) {
	tb.Helper()
	testKeys(tb)
	rotOnce.Do(func() {
		rotRoot = newCA("Test Alipay Root R1", nil)
		rotInter = newCA("Test Alipay Class 1 R1", rotRoot)
		rogueRoot = newCA("Rogue Root", nil)
		var err error
		if rotOldKey, err = rsa.GenerateKey(rand.Reader, 2048); err != nil {
			panic(err)
		}
		if rotNewKey, err = rsa.GenerateKey(rand.Reader, 2048); err != nil {
			panic(err)
		}
		rotOldPEM, rotOldSN = issueLeaf(rotInter, rotOldKey, rotNotAfter)
		rotNewPEM, rotNewSN = issueLeaf(rotInter, rotNewKey, rotNotAfter)
		rotExpPEM, rotExpSN = issueLeaf(rotInter, rotNewKey, fixedNow.Add(-time.Hour)) // 已过期
		rogueLeafPEM, rogueSN = issueLeaf(rogueRoot, rotNewKey, rotNotAfter)           // 不是配置的根证书签发的
	})
}

// rotGateway 模拟证书轮换后的支付宝网关：响应用 signKey 加签，并在顶层带 alipay_cert_sn。
type rotGateway struct {
	srv      *httptest.Server
	mu       sync.Mutex
	methods  []string
	signKey  *rsa.PrivateKey
	certSN   string
	download func(sn string) (content string, signKey *rsa.PrivateKey, certSN string)
}

func newRotGateway(t *testing.T) *rotGateway {
	g := &rotGateway{signKey: rotNewKey, certSN: rotNewSN}
	g.download = func(sn string) (string, *rsa.PrivateKey, string) { return rotNewPEM, rotNewKey, rotNewSN }
	g.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		method := r.PostForm.Get("method")
		if err := rsa2Verify(&appKey.PublicKey, []byte(signContent(r.PostForm)), r.PostForm.Get("sign")); err != nil {
			t.Errorf("请求签名无效: %s", method)
		}
		g.mu.Lock()
		g.methods = append(g.methods, method)
		g.mu.Unlock()
		key, sn := g.signKey, g.certSN
		var node string
		switch method {
		case "alipay.open.app.alipaycert.download":
			if !strings.Contains(r.PostForm.Get("biz_content"), `"alipay_cert_sn":"`+g.certSN+`"`) {
				t.Errorf("下载请求的 biz_content = %s", r.PostForm.Get("biz_content"))
			}
			var content string
			content, key, sn = g.download(g.certSN)
			node = `{"code":"10000","msg":"Success","alipay_cert_content":"` + base64.StdEncoding.EncodeToString([]byte(content)) + `"}`
		case "alipay.trade.query":
			node = `{"code":"10000","msg":"Success","trade_no":"2026121122001400001000000002","out_trade_no":"2026121110000000001","total_amount":"12.30","send_pay_date":"2026-12-11 10:00:05","trade_status":"TRADE_SUCCESS"}`
		default:
			node = `{"code":"40004","msg":"Business Failed","sub_code":"ACQ.TEST_NO_HANDLER","sub_msg":"未注册的接口"}`
		}
		sign, _ := rsa2Sign(key, node)
		name := strings.ReplaceAll(method, ".", "_") + "_response"
		io.WriteString(w, `{"`+name+`":`+node+`,"alipay_cert_sn":"`+sn+`","sign":"`+sign+`"}`)
	}))
	t.Cleanup(g.srv.Close)
	return g
}

func (g *rotGateway) count(method string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := 0
	for _, m := range g.methods {
		if m == method {
			n++
		}
	}
	return n
}

func rotChannel(gw string) *channel.Channel {
	ch := certChannel(gw)
	ch.Config["alipay_cert"] = rotOldPEM
	ch.Config["root_cert"] = rootPEM + rotRoot.pem // 根证书文件可能是多张证书拼接
	return ch
}

// rotConfig 解析通道参数（只为拿到轮换相关的字段，不解析私钥）。
func rotConfig(t *testing.T, ch *channel.Channel) *config {
	t.Helper()
	c, err := loadConfig(ch, false)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

type logBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *logBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

func rotPlugin(client *http.Client) (*Plugin, *logBuf) {
	lb := &logBuf{}
	p := New(channel.Deps{
		HTTP:   client,
		Logger: slog.New(slog.NewTextHandler(lb, nil)),
		Now:    func() time.Time { return fixedNow },
	})
	return p, lb
}

func TestAlipayCertRotation(t *testing.T) {
	rotationKeys(t)
	t.Run("新证书校验通过后验签成功并缓存", func(t *testing.T) {
		g := newRotGateway(t)
		p, logs := rotPlugin(g.srv.Client())
		ch := rotChannel(g.srv.URL)
		for i := 0; i < 2; i++ {
			paid, err := p.Query(context.Background(), ch, testOrder())
			if err != nil || paid == nil || paid.Amount != 1230 {
				t.Fatalf("第 %d 次查单: paid = %+v err = %v", i+1, paid, err)
			}
		}
		if n := g.count("alipay.open.app.alipaycert.download"); n != 1 {
			t.Errorf("新证书应只下载一次（之后用缓存），实际 %d 次", n)
		}
		out := logs.String()
		if !strings.Contains(out, "level=WARN") || !strings.Contains(out, "支付宝公钥证书已轮换") || !strings.Contains(out, rotNewSN) {
			t.Errorf("应以 Warn 级别告警证书轮换: %s", out)
		}
		if strings.Contains(out, "BEGIN CERTIFICATE") || strings.Contains(out, base64.StdEncoding.EncodeToString([]byte(rotNewPEM))[:40]) {
			t.Error("日志不应包含证书全文")
		}
		// 异步通知：配置的旧证书验签失败后，可以用缓存的新证书再试。
		v := map[string]string{"app_id": "2021000000000001", "out_trade_no": "2026121110000000001", "trade_status": "TRADE_SUCCESS"}
		params := signedNotify(v)
		sig, _ := rsa2Sign(rotNewKey, signContent(params, "sign_type"))
		params.Set("sign", sig)
		cfg := rotConfig(t, ch)
		if err := p.verifyWithRotated(cfg, params); err != nil {
			t.Errorf("用轮换后的证书验签通知失败: %v", err)
		}
		// 缓存的证书只在同一份信任依据（appid + 配置的支付宝公钥证书 + 根证书）下可见。
		otherApp := rotChannel(g.srv.URL)
		otherApp.Config["appid"] = "2021000000000002"
		if err := p.verifyWithRotated(rotConfig(t, otherApp), params); err == nil {
			t.Error("缓存的证书只能用于同一个应用")
		}
		otherRoot := rotChannel(g.srv.URL)
		otherRoot.Config["root_cert"] = rogueRoot.pem
		if err := p.verifyWithRotated(rotConfig(t, otherRoot), params); err == nil {
			t.Error("根证书不同的通道不能用到别的通道校验过的证书")
		}
		otherCert := rotChannel(g.srv.URL)
		otherCert.Config["alipay_cert"] = rotExpPEM
		if err := p.verifyWithRotated(rotConfig(t, otherCert), params); err == nil {
			t.Error("配置的支付宝公钥证书不同的通道不能用到别的通道校验过的证书")
		}
		params.Set("trade_status", "TRADE_CLOSED")
		if err := p.verifyWithRotated(cfg, params); err == nil {
			t.Error("篡改后的通知不应验签通过")
		}
	})
	t.Run("根证书不匹配：拒绝新证书，结果未知", func(t *testing.T) {
		g := newRotGateway(t)
		g.download = func(string) (string, *rsa.PrivateKey, string) { return rogueLeafPEM, rotNewKey, rotNewSN }
		g.certSN = rogueSN
		p, _ := rotPlugin(g.srv.Client())
		_, err := p.Query(context.Background(), rotChannel(g.srv.URL), testOrder())
		if err == nil || !chutil.IsUnknownOutcome(err) {
			t.Fatalf("err = %v，want 结果未知的网络错误", err)
		}
		if p.alipayCerts.len() != 0 {
			t.Error("未通过校验的证书不能缓存")
		}
	})
	t.Run("下载到的证书序列号与响应不一致：拒绝", func(t *testing.T) {
		g := newRotGateway(t)
		g.download = func(string) (string, *rsa.PrivateKey, string) { return rotOldPEM, rotNewKey, rotNewSN }
		p, _ := rotPlugin(g.srv.Client())
		if _, err := p.Query(context.Background(), rotChannel(g.srv.URL), testOrder()); err == nil || !chutil.IsUnknownOutcome(err) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("新证书已过期：拒绝", func(t *testing.T) {
		g := newRotGateway(t)
		g.certSN = rotExpSN
		g.download = func(string) (string, *rsa.PrivateKey, string) { return rotExpPEM, rotNewKey, rotExpSN }
		p, _ := rotPlugin(g.srv.Client())
		if _, err := p.Query(context.Background(), rotChannel(g.srv.URL), testOrder()); err == nil || !chutil.IsUnknownOutcome(err) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("响应不是新证书签的：验签失败", func(t *testing.T) {
		g := newRotGateway(t)
		g.signKey = alipayKey // 声称是新证书，实际用别的密钥签名
		p, _ := rotPlugin(g.srv.Client())
		if _, err := p.Query(context.Background(), rotChannel(g.srv.URL), testOrder()); err == nil || !chutil.IsUnknownOutcome(err) {
			t.Fatalf("err = %v", err)
		}
	})
	for name, sn := range map[string]string{"序列号与配置一致": "old", "序列号不同但配置的证书能验签": "new"} {
		t.Run(name+"：不下载", func(t *testing.T) {
			g := newRotGateway(t)
			g.signKey, g.certSN = rotOldKey, rotOldSN
			if sn == "new" {
				g.certSN = rotNewSN
			}
			p, _ := rotPlugin(g.srv.Client())
			if _, err := p.Query(context.Background(), rotChannel(g.srv.URL), testOrder()); err != nil {
				t.Fatal(err)
			}
			if g.count("alipay.open.app.alipaycert.download") != 0 {
				t.Error("配置的证书能验签时不应下载")
			}
		})
	}
}

// 只校验签发链不够：支付宝根证书同样签发商户的应用公钥证书。轮换后的证书必须是签给支付宝的非 CA 证书，
// 即主体（国家 / 组织 / 部门）与通道配置的支付宝公钥证书一致。
func TestAlipayCertRotationPinsSubject(t *testing.T) {
	rotationKeys(t)
	merchant := pkix.Name{Country: []string{"CN"}, Organization: []string{"Example Merchant Ltd"}, OrganizationalUnit: []string{"Alipay.com"}, CommonName: "2088000000000001-2021000000000009"}
	cases := map[string]struct {
		subject pkix.Name
		isCA    bool
		ok      bool
	}{
		"同一主体、通用名不同：接受":   {alipaySubject("test-alipay-public-key-2031"), false, true},
		"同一个根签给别的主体：拒绝":   {merchant, false, false},
		"部门不同：拒绝":         {pkix.Name{Country: []string{"CN"}, Organization: []string{"Test Alipay"}, OrganizationalUnit: []string{"Other"}, CommonName: "x"}, false, false},
		"主体一致但是 CA 证书：拒绝": {alipaySubject("test-alipay-public-key"), true, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			leafPEM, sn := issueLeafFor(rotInter, rotNewKey, rotNotAfter, tc.subject, tc.isCA)
			g := newRotGateway(t)
			g.certSN = sn
			g.download = func(string) (string, *rsa.PrivateKey, string) { return leafPEM, rotNewKey, sn }
			p, _ := rotPlugin(g.srv.Client())
			paid, err := p.Query(context.Background(), rotChannel(g.srv.URL), testOrder())
			if tc.ok {
				if err != nil || paid == nil || paid.Amount != 1230 {
					t.Fatalf("paid = %+v err = %v", paid, err)
				}
				return
			}
			if err == nil || !chutil.IsUnknownOutcome(err) {
				t.Fatalf("err = %v，want 结果未知", err)
			}
			if p.alipayCerts.len() != 0 {
				t.Error("未通过校验的证书不能缓存")
			}
		})
	}

	// 直接核对 verifyAlipayCert 的判定与原因。
	pinned := rotConfig(t, rotChannel("https://alipay.example.com/gateway.do")).alipayCert
	root := rootPEM + rotRoot.pem
	if _, err := verifyAlipayCert(rotNewPEM, root, rotNewSN, pinned, fixedNow); err != nil {
		t.Fatalf("正常轮换的证书应通过: %v", err)
	}
	appLeaf, appSN := issueLeafFor(rotInter, rotNewKey, rotNotAfter, merchant, false)
	if _, err := verifyAlipayCert(appLeaf, root, appSN, pinned, fixedNow); err == nil || !strings.Contains(err.Error(), "主体") {
		t.Errorf("签给别的主体的证书应因主体不一致被拒: %v", err)
	}
	if _, err := verifyAlipayCert(rotNewPEM, root, rotNewSN, nil, fixedNow); err == nil {
		t.Error("没有可比对的配置证书时应拒绝")
	}
	if _, err := verifyAlipayCert(rotNewPEM, root, rotNewSN, &x509.Certificate{}, fixedNow); err == nil {
		t.Error("配置证书没有组织信息时应拒绝")
	}
}

func TestAlipayCertCacheBounded(t *testing.T) {
	testKeys(t)
	c := newCertCache()
	for i := 0; i < certCacheMax+10; i++ {
		c.put("app", strings.Repeat("x", i+1), &alipayKey.PublicKey, rotNotAfter)
	}
	if c.len() > certCacheMax {
		t.Errorf("缓存超过上限: %d", c.len())
	}
	c.put("app", "expired", &alipayKey.PublicKey, fixedNow.Add(-time.Second))
	if c.get("app", "expired", fixedNow) != nil {
		t.Error("过期证书不应命中")
	}
}
