package wxpayn

import (
	"crypto"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/sha256"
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
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
)

const (
	testAPIKey   = "0123456789abcdef0123456789abcdef" // 虚构的 APIv3 密钥
	testAppID    = "wx0000000000000001"
	testMchID    = "1900000001"
	testSerialNo = "3775B6A45ACD588826D15E583A95F5DD00000001" // 虚构的商户证书序列号
	testPubKeyID = "PUB_KEY_ID_0100000000000000000000000000000001"
	testNotify   = "https://pay.example.com/pay/notify/2026121110000000001"
)

var fixedNow = time.Date(2026, 12, 11, 2, 0, 0, 0, time.UTC) // 北京时间 10:00:00

// 测试密钥只生成一次（2048 位 RSA 生成较慢）。
var (
	keyOnce     sync.Once
	mchKey      *rsa.PrivateKey // 模拟商户 API 私钥
	platKey     *rsa.PrivateKey // 模拟平台证书私钥
	pubModeKey  *rsa.PrivateKey // 模拟「微信支付公钥」对应的私钥
	otherKey    *rsa.PrivateKey // 与通道无关的密钥（伪造者）
	platCertPEM string
	platSerial  = "5157F09EFDC096DE15EBE81A47057A7200000001"
)

func testKeys(tb testing.TB) {
	tb.Helper()
	keyOnce.Do(func() {
		gen := func() *rsa.PrivateKey {
			k, err := rsa.GenerateKey(rand.Reader, 2048)
			if err != nil {
				panic(err)
			}
			return k
		}
		mchKey, platKey, pubModeKey, otherKey = gen(), gen(), gen(), gen()
		platCertPEM = makeCert(platKey, platSerial, fixedNow.Add(-24*time.Hour), fixedNow.Add(5*365*24*time.Hour))
	})
}

// makeCert 生成一张自签证书（模拟微信支付平台证书）。
func makeCert(key *rsa.PrivateKey, serialHex string, notBefore, notAfter time.Time) string {
	sn, _ := new(big.Int).SetString(serialHex, 16)
	tpl := &x509.Certificate{
		SerialNumber: sn,
		Subject:      pkix.Name{CommonName: "test-platform"},
		NotBefore:    notBefore,
		NotAfter:     notAfter,
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		panic(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

func privPEM(k *rsa.PrivateKey) string {
	der, _ := x509.MarshalPKCS8PrivateKey(k)
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
}

func pubPEM(k *rsa.PublicKey) string {
	der, _ := x509.MarshalPKIXPublicKey(k)
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
}

// rawSign 是测试内独立实现的签名（不调用被测代码）：各部分以 \n 连接并以 \n 结尾。
func rawSign(k *rsa.PrivateKey, parts ...string) string {
	h := sha256.Sum256([]byte(strings.Join(parts, "\n") + "\n"))
	sig, err := rsa.SignPKCS1v15(rand.Reader, k, crypto.SHA256, h[:])
	if err != nil {
		panic(err)
	}
	return base64.StdEncoding.EncodeToString(sig)
}

func rawVerify(k *rsa.PublicKey, sig string, parts ...string) bool {
	raw, err := base64.StdEncoding.DecodeString(sig)
	if err != nil {
		return false
	}
	h := sha256.Sum256([]byte(strings.Join(parts, "\n") + "\n"))
	return rsa.VerifyPKCS1v15(k, crypto.SHA256, h[:], raw) == nil
}

// gcmSeal 是测试内独立实现的 AEAD_AES_256_GCM 加密。
func gcmSeal(key, nonce, aad string, plain []byte) string {
	block, err := aes.NewCipher([]byte(key))
	if err != nil {
		panic(err)
	}
	gcm, _ := cipher.NewGCM(block)
	return base64.StdEncoding.EncodeToString(gcm.Seal(nil, []byte(nonce), plain, []byte(aad)))
}

// oaepOpen 用给定私钥解密插件加密的敏感字段。
func oaepOpen(tb testing.TB, k *rsa.PrivateKey, cipherText string) string {
	tb.Helper()
	raw, err := base64.StdEncoding.DecodeString(cipherText)
	if err != nil {
		tb.Fatalf("密文不是 base64: %v", err)
	}
	plain, err := rsa.DecryptOAEP(sha1.New(), nil, k, raw, nil)
	if err != nil {
		tb.Fatalf("OAEP 解密失败: %v", err)
	}
	return string(plain)
}

// oaepSeal 用给定公钥加密（模拟微信下发的敏感字段）。
func oaepSeal(k *rsa.PublicKey, plain string) string {
	ct, err := rsa.EncryptOAEP(sha1.New(), rand.Reader, k, []byte(plain), nil)
	if err != nil {
		panic(err)
	}
	return base64.StdEncoding.EncodeToString(ct)
}

// wxServer 是模拟的微信支付 APIv3：校验请求的 Authorization 签名，按「METHOD 路径」分发，并对应答加签。
type wxServer struct {
	t        testing.TB
	srv      *httptest.Server
	mu       sync.Mutex
	calls    []wxCall
	handlers map[string]func(c wxCall) (status int, body any)

	signKey    *rsa.PrivateKey  // 应答签名私钥，默认平台证书私钥
	signSerial string           // 应答的 Wechatpay-Serial，默认平台证书序列号
	badSign    bool             // 应答签名与内容不符
	noSign     bool             // 应答不带签名头
	tsOffset   time.Duration    // 应答时间戳相对当前时间的偏移
	now        func() time.Time // 服务端时钟，默认 fixedNow
	delay      time.Duration
	certAPIKey string // 加密平台证书所用的密钥，默认 testAPIKey
	certs      []certItem
}

type certItem struct{ serial, pem string }

type wxCall struct {
	Method string
	Path   string
	Query  url.Values
	Body   map[string]any
	Header http.Header
}

// key 返回「METHOD 路径」。
func (c wxCall) key() string { return c.Method + " " + c.Path }

func newWxServer(t testing.TB) *wxServer {
	testKeys(t)
	s := &wxServer{
		t: t, handlers: map[string]func(wxCall) (int, any){},
		signKey: platKey, signSerial: platSerial, certAPIKey: testAPIKey,
		certs: []certItem{{platSerial, platCertPEM}},
		now:   func() time.Time { return fixedNow },
	}
	s.srv = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.srv.Close)
	return s
}

// newPubKeyServer 返回以「微信支付公钥」签名应答的服务端。
func newPubKeyServer(t testing.TB) *wxServer {
	s := newWxServer(t)
	s.signKey, s.signSerial = pubModeKey, testPubKeyID
	return s
}

func (s *wxServer) on(key string, h func(c wxCall) (int, any)) { s.handlers[key] = h }

var authRe = regexp.MustCompile(`^WECHATPAY2-SHA256-RSA2048 mchid="([^"]*)",nonce_str="([^"]*)",signature="([^"]*)",timestamp="([^"]*)",serial_no="([^"]*)"$`)

func (s *wxServer) serve(w http.ResponseWriter, r *http.Request) {
	if s.delay > 0 {
		select {
		case <-time.After(s.delay):
		case <-r.Context().Done():
			return
		}
	}
	raw, _ := io.ReadAll(r.Body)
	m := authRe.FindStringSubmatch(r.Header.Get("Authorization"))
	if m == nil {
		s.t.Errorf("Authorization 头格式不正确: %s %s", r.Method, r.URL.Path)
		s.reply(w, http.StatusUnauthorized, `{"code":"SIGN_ERROR","message":"签名错误"}`)
		return
	}
	// 签名串：方法、带查询串的请求路径、时间戳、随机串、请求体。
	if m[1] != testMchID || m[5] != testSerialNo || m[4] != strconv.FormatInt(s.now().Unix(), 10) ||
		!rawVerify(&mchKey.PublicKey, m[3], r.Method, r.URL.RequestURI(), m[4], m[2], string(raw)) {
		s.t.Errorf("请求签名无效: %s %s", r.Method, r.URL.RequestURI())
		s.reply(w, http.StatusUnauthorized, `{"code":"SIGN_ERROR","message":"签名错误"}`)
		return
	}
	call := wxCall{Method: r.Method, Path: r.URL.Path, Query: r.URL.Query(), Header: r.Header.Clone()}
	if len(raw) > 0 {
		if r.Header.Get("Content-Type") != "application/json" {
			s.t.Errorf("带请求体时 Content-Type 应为 application/json")
		}
		if err := json.Unmarshal(raw, &call.Body); err != nil {
			s.t.Errorf("请求体不是合法 JSON: %v", err)
		}
	}
	s.mu.Lock()
	s.calls = append(s.calls, call)
	h := s.handlers[call.key()]
	s.mu.Unlock()
	if call.key() == "GET /v3/certificates" && h == nil {
		s.reply(w, http.StatusOK, s.certList())
		return
	}
	if h == nil {
		s.reply(w, http.StatusNotFound, `{"code":"RESOURCE_NOT_EXISTS","message":"未注册的接口"}`)
		return
	}
	status, body := h(call)
	switch b := body.(type) {
	case nil:
		s.reply(w, status, "")
	case string:
		s.reply(w, status, b)
	default:
		js, _ := json.Marshal(b)
		s.reply(w, status, string(js))
	}
}

// reply 写出应答并按微信的规则加签（204 等空应答同样带签名）。
func (s *wxServer) reply(w http.ResponseWriter, status int, body string) {
	if !s.noSign {
		ts := strconv.FormatInt(s.now().Add(s.tsOffset).Unix(), 10)
		signed := body
		if s.badSign {
			signed += " "
		}
		w.Header().Set("Wechatpay-Timestamp", ts)
		w.Header().Set("Wechatpay-Nonce", "srvnonce0123456789")
		w.Header().Set("Wechatpay-Serial", s.signSerial)
		w.Header().Set("Wechatpay-Signature", rawSign(s.signKey, ts, "srvnonce0123456789", signed))
	}
	if body != "" {
		w.Header().Set("Content-Type", "application/json")
	}
	w.WriteHeader(status)
	io.WriteString(w, body)
}

// certList 生成 /v3/certificates 的应答：证书用 APIv3 密钥做 AES-GCM 加密。
func (s *wxServer) certList() string {
	var data []map[string]any
	for i, c := range s.certs {
		nonce := "certnonce" + strconv.Itoa(100+i) // 12 字节
		data = append(data, map[string]any{
			"serial_no":      c.serial,
			"effective_time": "2026-12-10T10:00:00+08:00",
			"expire_time":    "2031-12-10T10:00:00+08:00",
			"encrypt_certificate": map[string]string{
				"algorithm": "AEAD_AES_256_GCM", "nonce": nonce, "associated_data": "certificate",
				"ciphertext": gcmSeal(s.certAPIKey, nonce, "certificate", []byte(c.pem)),
			},
		})
	}
	js, _ := json.Marshal(map[string]any{"data": data})
	return string(js)
}

// paths 返回收到的全部请求（「METHOD 路径」以逗号连接）。
func (s *wxServer) paths() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, len(s.calls))
	for i, c := range s.calls {
		out[i] = c.key()
	}
	return strings.Join(out, ",")
}

// count 返回某接口被调用的次数。
func (s *wxServer) count(key string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, c := range s.calls {
		if c.key() == key {
			n++
		}
	}
	return n
}

// last 返回最近一次业务请求（跳过平台证书下载）。
func (s *wxServer) last() wxCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := len(s.calls) - 1; i >= 0; i-- {
		if s.calls[i].Path != "/v3/certificates" {
			return s.calls[i]
		}
	}
	s.t.Fatalf("服务端没有收到任何业务请求")
	return wxCall{}
}

// zeroReader 是确定性的随机源，使请求随机串固定为 32 个 0。
type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 0
	}
	return len(p), nil
}

// clock 是可拨动的时钟。
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func newPlugin(client *http.Client) *Plugin {
	return New(channel.Deps{
		HTTP:   client,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now:    func() time.Time { return fixedNow },
	}, WithRand(zeroReader{}))
}

// certChannel 返回平台证书模式的通道（私钥模拟后台 textarea 粘贴，带 CRLF）。
func certChannel(tb testing.TB, apiBase string, appTypes ...string) *channel.Channel {
	testKeys(tb)
	return &channel.Channel{
		ID: 3, Plugin: "wxpayn", PayType: "wxpay", AppTypes: appTypes,
		Config: map[string]string{
			"appid": testAppID, "appmchid": testMchID, "apiv3_key": testAPIKey, "mch_serial_no": testSerialNo,
			"mch_private_key":       strings.ReplaceAll(privPEM(mchKey), "\n", "\r\n"),
			"transfer_scene_id":     "1005",
			"transfer_scene_report": "岗位类型=推广员\n报酬说明=12月推广佣金",
			"api_base":              apiBase,
		},
	}
}

// pubKeyChannel 返回微信支付公钥模式的通道。
func pubKeyChannel(tb testing.TB, apiBase string, appTypes ...string) *channel.Channel {
	ch := certChannel(tb, apiBase, appTypes...)
	ch.Config["wechatpay_public_key_id"] = testPubKeyID
	ch.Config["wechatpay_public_key"] = pubPEM(&pubModeKey.PublicKey)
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

// paidTransaction 返回一份支付成功的交易对象（查单应答 / 回调解密后的内容）。
func paidTransaction() map[string]any {
	return map[string]any{
		"appid": testAppID, "mchid": testMchID, "out_trade_no": "2026121110000000001",
		"transaction_id": "4200000000202612110000000001", "trade_type": "NATIVE", "trade_state": "SUCCESS",
		"trade_state_desc": "支付成功", "bank_type": "OTHERS", "success_time": "2026-12-11T10:00:05+08:00",
		"payer":  map[string]any{"openid": "oTestOpenid0000000000000001"},
		"amount": map[string]any{"total": 1230, "payer_total": 1230, "currency": "CNY", "payer_currency": "CNY"},
	}
}

// notifyOpt 控制模拟回调的各个环节，用来构造各种异常。
type notifyOpt struct {
	key          *rsa.PrivateKey // 签名私钥，默认平台证书私钥
	serial       string          // Wechatpay-Serial，默认平台证书序列号
	apiKey       string          // 加密 resource 的密钥，默认 testAPIKey
	ts           time.Time       // 时间戳，默认 fixedNow
	originalType string          // 默认 transaction
	algorithm    string          // 默认 AEAD_AES_256_GCM
}

// signedNotify 生成一份加密并签名的回调请求。
func signedNotify(tb testing.TB, ch *channel.Channel, resource any, o notifyOpt) *channel.NotifyRequest {
	testKeys(tb)
	if o.key == nil {
		o.key = platKey
	}
	if o.serial == "" {
		o.serial = platSerial
	}
	if o.apiKey == "" {
		o.apiKey = testAPIKey
	}
	if o.ts.IsZero() {
		o.ts = fixedNow
	}
	if o.originalType == "" {
		o.originalType = "transaction"
	}
	if o.algorithm == "" {
		o.algorithm = "AEAD_AES_256_GCM"
	}
	plain, _ := json.Marshal(resource)
	body, _ := json.Marshal(map[string]any{
		"id": "EV-2026121110000000001", "create_time": "2026-12-11T10:00:06+08:00",
		"event_type": "TRANSACTION.SUCCESS", "resource_type": "encrypt-resource", "summary": "支付成功",
		"resource": map[string]string{
			"algorithm": o.algorithm, "original_type": o.originalType, "nonce": "notifynonce1", "associated_data": "transaction",
			"ciphertext": gcmSeal(o.apiKey, "notifynonce1", "transaction", plain),
		},
	})
	ts := strconv.FormatInt(o.ts.Unix(), 10)
	h := http.Header{}
	h.Set("Wechatpay-Timestamp", ts)
	h.Set("Wechatpay-Nonce", "cbnonce0123456789")
	h.Set("Wechatpay-Serial", o.serial)
	h.Set("Wechatpay-Signature", rawSign(o.key, ts, "cbnonce0123456789", string(body)))
	return &channel.NotifyRequest{Channel: ch, Method: http.MethodPost, Header: h, Body: body, TradeNo: "2026121110000000001"}
}
