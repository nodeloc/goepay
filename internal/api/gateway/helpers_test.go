package gateway_test

import (
	"bytes"
	"context"
	"crypto"
	"crypto/md5"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/nodeloc/goepay/internal/api/gateway"
	"github.com/nodeloc/goepay/internal/app"
	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/mock"
	"github.com/nodeloc/goepay/internal/model"
	"github.com/nodeloc/goepay/internal/money"
	"github.com/nodeloc/goepay/internal/service/ledger"
	"github.com/nodeloc/goepay/internal/service/sysconf"
	"github.com/nodeloc/goepay/internal/store"
	"github.com/nodeloc/goepay/internal/testutil"
	"github.com/nodeloc/goepay/internal/testutil/apptest"
	"github.com/nodeloc/goepay/internal/worker"
)

const mockSecret = "mock-notify-secret-for-gateway-tests-01"

// ---------------------------------------------------------------- 商户侧签名（按协议文档独立实现，不依赖被测代码）

// signContent 生成待签名串：去掉 sign、sign_type 与空值，按参数名升序，k=v 用 & 连接。
func signContent(p map[string]string) string {
	keys := make([]string, 0, len(p))
	for k, v := range p {
		if k == "sign" || k == "sign_type" || v == "" {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+p[k])
	}
	return strings.Join(parts, "&")
}

// merchantMD5 是 V1 签名：md5(待签名串 + 商户密钥) 的小写十六进制。
func merchantMD5(p map[string]string, key string) string {
	sum := md5.Sum([]byte(signContent(p) + key))
	return hex.EncodeToString(sum[:])
}

// merchantRSASign 是 V2 签名：SHA256WithRSA，结果 base64。
func merchantRSASign(t testing.TB, p map[string]string, priv *rsa.PrivateKey) string {
	t.Helper()
	h := sha256.Sum256([]byte(signContent(p)))
	sig, err := rsa.SignPKCS1v15(rand.Reader, priv, crypto.SHA256, h[:])
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(sig)
}

// merchantRSAVerify 用平台公钥验证 V2 的响应与回调签名。
func merchantRSAVerify(p map[string]string, pub *rsa.PublicKey, sig string) bool {
	raw, err := base64.StdEncoding.DecodeString(sig)
	if err != nil {
		return false
	}
	h := sha256.Sum256([]byte(signContent(p)))
	return rsa.VerifyPKCS1v15(pub, crypto.SHA256, h[:], raw) == nil
}

func valuesMap(v url.Values) map[string]string {
	m := make(map[string]string, len(v))
	for k := range v {
		m[k] = v.Get(k)
	}
	return m
}

var (
	keyOnce         sync.Once
	merchantPriv    *rsa.PrivateKey
	merchantPubText string // base64(PKIX DER)，商户在后台登记的公钥格式
	mockOnce        sync.Once
)

func merchantKey(t testing.TB) (*rsa.PrivateKey, string) {
	t.Helper()
	keyOnce.Do(func() {
		k, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			panic(err)
		}
		der, err := x509.MarshalPKIXPublicKey(&k.PublicKey)
		if err != nil {
			panic(err)
		}
		merchantPriv, merchantPubText = k, base64.StdEncoding.EncodeToString(der)
	})
	return merchantPriv, merchantPubText
}

// ---------------------------------------------------------------- 测试环境

type env struct {
	t       testing.TB
	a       *app.App
	ctx     context.Context
	srv     *httptest.Server
	ms      *testutil.MerchantServer
	m       *model.Merchant
	ch      *model.Channel
	priv    *rsa.PrivateKey
	platPub *rsa.PublicKey
	client  *http.Client
}

// newEnv 装配 App、挂上网关路由并启动 HTTP 服务；造一个登记了 RSA 公钥的商户与一条 mock 支付宝通道（商户费率 99%）。
func newEnv(t testing.TB, mOpts ...func(*model.Merchant)) *env {
	t.Helper()
	mockOnce.Do(func() {
		if _, ok := channel.Get("mock"); !ok {
			channel.Register(mock.New(channel.Deps{}))
		}
	})
	a := apptest.New(t)
	e := &env{t: t, a: a, ctx: testutil.Ctx(t), ms: testutil.NewMerchantServer(t)}
	var pub string
	e.priv, pub = merchantKey(t)
	e.m = e.merchant(append([]func(*model.Merchant){func(m *model.Merchant) { m.PublicKey = pub }}, mOpts...)...)
	e.ch = testutil.NewChannel(t, a.Pool, func(c *model.Channel) {
		c.Config = `{"secret":"` + mockSecret + `"}`
		c.RateBP = 9900
	})
	a.Trade.InvalidateChannels(e.ctx)

	// 平台公钥：商户从后台复制的 base64(DER)
	der, err := base64.StdEncoding.DecodeString(a.Conf.PlatformPublicKey(e.ctx))
	if err != nil {
		t.Fatalf("平台公钥不是 base64：%v", err)
	}
	k, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		t.Fatalf("解析平台公钥：%v", err)
	}
	e.platPub = k.(*rsa.PublicKey)

	r := chi.NewRouter()
	gateway.Mount(r, a)
	e.srv = httptest.NewServer(r)
	t.Cleanup(e.srv.Close)
	e.client = &http.Client{
		Timeout:       20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return e
}

func (e *env) merchant(opts ...func(*model.Merchant)) *model.Merchant {
	e.t.Helper()
	return testutil.NewMerchant(e.t, e.a.Pool, opts...)
}

func (e *env) setConf(key, val string) {
	e.t.Helper()
	if err := e.a.Conf.Set(e.ctx, key, val); err != nil {
		e.t.Fatalf("设置 %s：%v", key, err)
	}
}

func (e *env) noOrderLimit() { e.setConf(sysconf.KeyOrderLimitPerMinute, "0") }

// needOpenID 把通道改成「必须有买家 openid 才能下单」。
func (e *env) needOpenID() {
	e.t.Helper()
	e.exec(`UPDATE channels SET config = $1 WHERE id = $2`, `{"secret":"`+mockSecret+`","need_openid":"1"}`, e.ch.ID)
	e.a.Trade.InvalidateChannels(e.ctx)
}

func (e *env) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.a.Pool.Exec(e.ctx, sql, args...); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) count(sql string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.a.Pool.QueryRow(e.ctx, sql, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e *env) balance(merchantID int64) money.Amount {
	e.t.Helper()
	b, err := e.a.Ledger.Balance(e.ctx, merchantID)
	if err != nil {
		e.t.Fatal(err)
	}
	return b
}

func (e *env) give(merchantID int64, amount money.Amount) {
	e.t.Helper()
	if _, err := e.a.Ledger.ChangeAuto(e.ctx, ledger.ChangeInput{
		MerchantID: merchantID, Direction: model.DirIncome, Amount: amount, BizType: model.BalAdjust, Remark: "测试加款",
	}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) order(tradeNo string) *model.Order {
	e.t.Helper()
	o, err := store.OrderGet(e.ctx, e.a.Pool, tradeNo)
	if err != nil {
		e.t.Fatalf("OrderGet(%s)：%v", tradeNo, err)
	}
	return o
}

func (e *env) verifyLedger(merchantID int64) {
	e.t.Helper()
	if err := e.a.Ledger.Verify(e.ctx, e.a.Pool, merchantID); err != nil {
		e.t.Fatalf("账本不自洽：%v", err)
	}
}

// deliver 跑一轮商户回调投递。
func (e *env) deliver() int {
	e.t.Helper()
	n, err := worker.NewNotifier(e.a).RunOnce(e.ctx)
	if err != nil {
		e.t.Fatalf("投递回调：%v", err)
	}
	return n
}

// ---------------------------------------------------------------- HTTP

type resp struct {
	Status int
	Header http.Header
	Body   string
	JSON   map[string]any
}

// code 返回 JSON 里的 code；不是 JSON 时为 -999。
func (r resp) code() int {
	n, ok := r.JSON["code"].(json.Number)
	if !ok {
		return -999
	}
	v, _ := strconv.Atoi(n.String())
	return v
}

// str 取 JSON 字段的文本形式（字符串原样、数字取字面量、其余为空）。
func (r resp) str(k string) string {
	switch t := r.JSON[k].(type) {
	case string:
		return t
	case json.Number:
		return t.String()
	}
	return ""
}

func (r resp) msg() string { return r.str("msg") }

func (r resp) list(k string) []map[string]any {
	arr, _ := r.JSON[k].([]any)
	out := make([]map[string]any, 0, len(arr))
	for _, it := range arr {
		if m, ok := it.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func (e *env) do(req *http.Request) resp {
	e.t.Helper()
	res, err := e.client.Do(req)
	if err != nil {
		e.t.Fatalf("%s %s：%v", req.Method, req.URL.Path, err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	out := resp{Status: res.StatusCode, Header: res.Header, Body: string(body)}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var m map[string]any
	if dec.Decode(&m) == nil {
		out.JSON = m
	}
	return out
}

func toValues(p map[string]string) url.Values {
	v := url.Values{}
	for k, val := range p {
		v.Set(k, val)
	}
	return v
}

func (e *env) post(path string, p map[string]string) resp {
	e.t.Helper()
	return e.postValues(path, toValues(p))
}

func (e *env) postValues(path string, v url.Values) resp {
	e.t.Helper()
	req, _ := http.NewRequest(http.MethodPost, e.srv.URL+path, strings.NewReader(v.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return e.do(req)
}

func (e *env) postJSON(path string, body any) resp {
	e.t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		e.t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodPost, e.srv.URL+path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	return e.do(req)
}

func (e *env) get(path string, p map[string]string) resp {
	e.t.Helper()
	u := e.srv.URL + path
	if len(p) > 0 {
		sep := "?"
		if strings.Contains(path, "?") {
			sep = "&"
		}
		u += sep + toValues(p).Encode()
	}
	req, _ := http.NewRequest(http.MethodGet, u, nil)
	return e.do(req)
}

// ---------------------------------------------------------------- 商户侧请求构造

func pidOf(m *model.Merchant) string { return strconv.FormatInt(m.ID, 10) }

// v1Sign 给参数加上 pid 与 MD5 签名。
func (e *env) v1Sign(p map[string]string) map[string]string {
	out := map[string]string{"pid": pidOf(e.m)}
	for k, v := range p {
		out[k] = v
	}
	out["sign"] = merchantMD5(out, testutil.TestAPIKey)
	out["sign_type"] = "MD5"
	return out
}

// v2Used 记录已签发过的 V2 签名：真实 SDK 每次调用都会重新签名，而写接口在时间窗内拒绝
// 重复使用的签名（防重放），所以测试里的“重试”也要是一次新的签名——同一秒内参数相同时，
// 把 timestamp 往前挪一秒再签，直到得到一个没用过的签名。
var v2Used sync.Map

// v2Sign 给参数加上 pid、timestamp 与 RSA 签名。
func (e *env) v2Sign(p map[string]string) map[string]string {
	e.t.Helper()
	for ts := time.Now().Unix(); ; ts-- {
		out := map[string]string{"pid": pidOf(e.m), "timestamp": strconv.FormatInt(ts, 10)}
		for k, v := range p {
			out[k] = v
		}
		out["sign"] = merchantRSASign(e.t, out, e.priv)
		if _, dup := v2Used.LoadOrStore(out["sign"], true); dup {
			continue
		}
		out["sign_type"] = "RSA"
		return out
	}
}

// v2 发起一次 V2 请求；成功（code=0）时用平台公钥校验响应签名。
func (e *env) v2(path string, p map[string]string) resp {
	e.t.Helper()
	r := e.post(path, e.v2Sign(p))
	if r.code() == 0 {
		e.verifyResp(r)
	}
	return r
}

// verifyResp 是商户侧对 V2 成功响应的验签：标量字段参与，数组 / 对象 / null / 空串不参与。
func (e *env) verifyResp(r resp) {
	e.t.Helper()
	p := map[string]string{}
	for k := range r.JSON {
		p[k] = r.str(k)
	}
	if p["sign_type"] != "RSA" || p["timestamp"] == "" || p["sign"] == "" {
		e.t.Fatalf("V2 成功响应缺少签名字段：%s", r.Body)
	}
	if !merchantRSAVerify(p, e.platPub, p["sign"]) {
		e.t.Fatalf("V2 响应的平台签名校验失败：%s", r.Body)
	}
	ts, _ := strconv.ParseInt(p["timestamp"], 10, 64)
	if d := time.Now().Unix() - ts; d < -5 || d > 60 {
		e.t.Fatalf("V2 响应的时间戳不正确：%s", p["timestamp"])
	}
}

// api 调用 /api.php?act=...（pid + key）。
func (e *env) api(method, act string, p map[string]string) resp {
	e.t.Helper()
	all := map[string]string{"pid": pidOf(e.m), "key": testutil.TestAPIKey}
	for k, v := range p {
		all[k] = v
	}
	if method == http.MethodGet {
		all["act"] = act
		return e.get("/api.php", all)
	}
	return e.post("/api.php?act="+act, all)
}

// orderParams 返回一组下单参数（未签名）。
func (e *env) orderParams(money string) map[string]string {
	return map[string]string{
		"type": "alipay", "out_trade_no": "G" + testutil.NewNo(), "notify_url": e.ms.NotifyURL(), "return_url": e.ms.ReturnURL(),
		"name": "测试商品", "money": money, "clientip": "192.0.2.10", "device": "pc",
	}
}

// upstream 模拟上游通道向 /pay/notify/{trade_no} 发送支付成功通知。
func (e *env) upstream(tradeNo string, amount money.Amount) resp {
	e.t.Helper()
	return e.postValues("/pay/notify/"+tradeNo, mock.SignNotify(mockSecret, tradeNo, amount, "MOCK"+tradeNo, "buyer@example.com"))
}

func wantCode(t testing.TB, r resp, code int, msgPart string) {
	t.Helper()
	if r.code() != code || !strings.Contains(r.msg(), msgPart) {
		t.Fatalf("期望 code=%d、msg 含 %q，得到 HTTP %d：%s", code, msgPart, r.Status, r.Body)
	}
}

func wantField(t testing.TB, r resp, key, want string) {
	t.Helper()
	if got := r.str(key); got != want {
		t.Fatalf("字段 %s 期望 %q，得到 %q：%s", key, want, got, r.Body)
	}
}
