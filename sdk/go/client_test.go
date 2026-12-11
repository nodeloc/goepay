package goepay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fake 是一个本地的假平台，用来检验客户端：请求的形状与签名、响应验签、错误处理。
type fake struct {
	t      *testing.T
	v      *vectors
	srv    *httptest.Server
	client *Client

	mu   sync.Mutex
	seen []seenReq
}

type seenReq struct {
	Method, Path, RawQuery, ContentType string
	Params                              Params
}

// reply 描述假平台的一次应答。JSON 非空时输出 JSON；Sign 为 true 时附加 timestamp / sign_type / sign（平台私钥）。
type reply struct {
	Status int
	Header map[string]string
	JSON   map[string]any
	Sign   bool
	TS     int64
	Body   string
}

func (f *fake) platformSign(fields map[string]any) string {
	p := Params{}
	for k, v := range fields {
		switch t := v.(type) {
		case string:
			p[k] = t
		case int:
			p[k] = strconv.Itoa(t)
		}
	}
	priv, err := ParsePrivateKey(f.v.RSA.Platform.PrivateKey)
	if err != nil {
		f.t.Fatal(err)
	}
	sig, err := RSASign(p, priv)
	if err != nil {
		f.t.Fatal(err)
	}
	return sig
}

func newFake(t *testing.T, handler func(r seenReq) reply) *fake {
	t.Helper()
	f := &fake{t: t, v: loadVectors(t)}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		req := seenReq{Method: r.Method, Path: r.URL.Path, RawQuery: r.URL.RawQuery, ContentType: r.Header.Get("Content-Type"), Params: ParamsFromValues(r.PostForm)}
		f.mu.Lock()
		f.seen = append(f.seen, req)
		f.mu.Unlock()
		out := handler(req)
		for k, v := range out.Header {
			w.Header().Set(k, v)
		}
		if out.Status == 0 {
			out.Status = http.StatusOK
		}
		if out.JSON == nil {
			w.WriteHeader(out.Status)
			_, _ = w.Write([]byte(out.Body))
			return
		}
		if out.Sign {
			if out.TS == 0 {
				out.TS = time.Now().Unix()
			}
			out.JSON["timestamp"] = strconv.FormatInt(out.TS, 10)
			out.JSON["sign_type"] = "RSA"
			out.JSON["sign"] = f.platformSign(out.JSON)
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(out.Status)
		_ = json.NewEncoder(w).Encode(out.JSON)
	}))
	t.Cleanup(f.srv.Close)
	f.client = mustClient(t, Config{
		BaseURL: f.srv.URL, PID: "1000", Key: f.v.MD5Key,
		PrivateKey: f.v.RSA.Merchant.PrivateKey, PlatformPublicKey: f.v.RSA.Platform.PublicKey, Timeout: 2 * time.Second,
	})
	return f
}

func TestV2Create(t *testing.T) {
	var f *fake
	f = newFake(t, func(r seenReq) reply {
		pub, _ := ParsePublicKey(f.v.RSA.Merchant.PublicKey)
		if !RSAVerify(r.Params, pub) {
			t.Error("请求签名应能用商户公钥验证")
		}
		return reply{Sign: true, JSON: map[string]any{"code": 0, "trade_no": "2026010112000012345", "pay_type": "qrcode", "pay_info": "https://qr.example.com/abc"}}
	})
	res, err := f.client.Create(context.Background(), Params{
		"method": "web", "type": "alipay", "out_trade_no": "T1", "notify_url": "https://shop.example.com/notify",
		"name": "测试 A+B&C", "money": "1.00", "clientip": "192.0.2.10", "param": "",
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Str("trade_no") != "2026010112000012345" || res.Str("pay_type") != "qrcode" {
		t.Fatalf("返回值不正确：%v", res)
	}
	if code, ok := res.Int("code"); !ok || code != 0 {
		t.Fatalf("code：%v", res["code"])
	}
	r := f.seen[0]
	if r.Method != http.MethodPost || r.Path != "/api/pay/create" || r.ContentType != "application/x-www-form-urlencoded" {
		t.Fatalf("请求形状不正确：%+v", r)
	}
	if r.Params["pid"] != "1000" || r.Params["sign_type"] != "RSA" || r.Params["name"] != "测试 A+B&C" {
		t.Fatalf("请求参数不正确：%v", r.Params)
	}
	if _, has := r.Params["param"]; has {
		t.Fatal("空值参数不应发送")
	}
	ts, _ := strconv.ParseInt(r.Params["timestamp"], 10, 64)
	if d := time.Now().Unix() - ts; d < -5 || d > 5 {
		t.Fatalf("timestamp 应为当前时间：%s", r.Params["timestamp"])
	}
}

func TestV2Paths(t *testing.T) {
	f := newFake(t, func(seenReq) reply {
		return reply{Sign: true, JSON: map[string]any{"code": 0, "msg": "ok", "data": []any{map[string]any{"trade_no": "1"}}}}
	})
	ctx := context.Background()
	c := f.client
	calls := []func() (Result, error){
		func() (Result, error) { return c.Query(ctx, Params{"out_trade_no": "T1"}) },
		func() (Result, error) {
			return c.Refund(ctx, Params{"trade_no": "1", "money": "1.00", "out_refund_no": "R1"})
		},
		func() (Result, error) { return c.RefundQuery(ctx, Params{"out_refund_no": "R1"}) },
		func() (Result, error) { return c.Close(ctx, Params{"trade_no": "1"}) },
		func() (Result, error) { return c.MerchantInfo(ctx) },
		func() (Result, error) {
			return c.MerchantOrders(ctx, Params{"offset": "0", "limit": "50", "status": "1"})
		},
		func() (Result, error) {
			return c.TransferSubmit(ctx, Params{"type": "alipay", "account": "payee@example.com", "money": "2.00", "out_biz_no": "B1"})
		},
		func() (Result, error) { return c.TransferQuery(ctx, Params{"out_biz_no": "B1"}) },
		func() (Result, error) { return c.TransferBalance(ctx) },
	}
	var res Result
	for i, call := range calls {
		r, err := call()
		if err != nil {
			t.Fatalf("第 %d 个调用：%v", i, err)
		}
		res = r
	}
	if rows := res.List("data"); len(rows) != 1 || rows[0].Str("trade_no") != "1" {
		t.Fatalf("List：%v", res)
	}
	want := []string{
		"/api/pay/query", "/api/pay/refund", "/api/pay/refundquery", "/api/pay/close", "/api/merchant/info", "/api/merchant/orders",
		"/api/transfer/submit", "/api/transfer/query", "/api/transfer/balance",
	}
	for i, w := range want {
		if f.seen[i].Path != w {
			t.Errorf("第 %d 个请求的路径：got %s want %s", i, f.seen[i].Path, w)
		}
	}
}

func TestV2ResponseVerification(t *testing.T) {
	mode := "tamper"
	var f *fake
	f = newFake(t, func(seenReq) reply {
		switch mode {
		case "unsigned":
			return reply{JSON: map[string]any{"code": 0, "status": 1}}
		case "stale":
			return reply{Sign: true, TS: time.Now().Unix() - 3600, JSON: map[string]any{"code": 0, "status": 1}}
		}
		j := map[string]any{"code": 0, "status": 0, "money": "1.00", "timestamp": strconv.FormatInt(time.Now().Unix(), 10), "sign_type": "RSA"}
		j["sign"] = f.platformSign(j)
		j["status"] = 1 // 签名之后被改动
		return reply{JSON: j}
	})
	for _, mode = range []string{"tamper", "unsigned", "stale"} {
		if _, err := f.client.Query(context.Background(), Params{"trade_no": "1"}); !errors.Is(err, ErrSignature) {
			t.Errorf("%s：应返回 ErrSignature，得到 %v", mode, err)
		}
	}
}

func TestAPIErrorAndResponseError(t *testing.T) {
	mode := "biz"
	f := newFake(t, func(seenReq) reply {
		switch mode {
		case "limited":
			return reply{Status: 429, Header: map[string]string{"Retry-After": "60"}, JSON: map[string]any{"code": -1, "msg": "请求过于频繁，请稍后再试"}}
		case "html":
			return reply{Status: 502, Body: "<html>Bad Gateway</html>"}
		}
		return reply{JSON: map[string]any{"code": -3, "msg": "RSA签名校验失败"}}
	})
	ctx := context.Background()
	var ae *APIError
	_, err := f.client.Query(ctx, Params{"trade_no": "1"})
	if !errors.As(err, &ae) || ae.Code != -3 || ae.Msg != "RSA签名校验失败" || ae.HTTPStatus != 200 || ae.RetryAfter != 0 {
		t.Fatalf("业务失败：%v", err)
	}
	mode = "limited"
	_, err = f.client.V1Create(ctx, Params{"money": "1.00"})
	if !errors.As(err, &ae) || ae.Code != -1 || ae.HTTPStatus != 429 || ae.RetryAfter != 60 {
		t.Fatalf("限速：%v", err)
	}
	mode = "html"
	var re *ResponseError
	if _, err = f.client.MerchantInfo(ctx); !errors.As(err, &re) || re.HTTPStatus != 502 {
		t.Fatalf("非 JSON 响应：%v", err)
	}
}

func TestV1(t *testing.T) {
	var f *fake
	f = newFake(t, func(r seenReq) reply {
		if r.Path == "/mapi.php" {
			if !MD5Verify(r.Params, f.v.MD5Key) {
				t.Error("mapi.php 的请求应带正确的 MD5 签名")
			}
			return reply{JSON: map[string]any{"code": 1, "trade_no": "2026010112000012345", "qrcode": "https://qr.example.com/abc"}}
		}
		if strings.Contains(r.RawQuery, f.v.MD5Key) || r.Params["key"] != f.v.MD5Key {
			t.Error("密钥应在请求体里，不应出现在地址中")
		}
		if r.RawQuery == "act=refund" {
			return reply{JSON: map[string]any{"code": 0, "msg": "退款成功！退款金额¥1.00"}}
		}
		return reply{JSON: map[string]any{"code": 1, "msg": "succ", "status": 1}}
	})
	ctx := context.Background()
	res, err := f.client.V1Create(ctx, Params{"type": "alipay", "out_trade_no": "T1", "notify_url": "https://shop.example.com/notify", "name": "测试", "money": "1.00", "clientip": "192.0.2.10"})
	if err != nil || res.Str("qrcode") != "https://qr.example.com/abc" || f.seen[0].Params["sign_type"] != "MD5" {
		t.Fatalf("V1Create：%v %v", res, err)
	}
	if res, err = f.client.V1QueryOrder(ctx, Params{"out_trade_no": "T1"}); err != nil || res.Str("status") != "1" {
		t.Fatalf("V1QueryOrder：%v %v", res, err)
	}
	if res, err = f.client.V1Refund(ctx, Params{"out_trade_no": "T1", "money": "1.00"}); err != nil || res.Str("code") != "0" {
		t.Fatalf("V1Refund：%v %v", res, err)
	}
	if _, err = f.client.V1MerchantInfo(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = f.client.V1Orders(ctx, Params{"limit": "10", "page": "2"}); err != nil {
		t.Fatal(err)
	}
	if _, err = f.client.V1Settlements(ctx, nil); err != nil {
		t.Fatal(err)
	}
	var acts []string
	for _, r := range f.seen[1:] {
		acts = append(acts, r.RawQuery)
	}
	if got := strings.Join(acts, ","); got != "act=order,act=refund,act=query,act=orders,act=settle" {
		t.Fatalf("act 顺序：%s", got)
	}
}

func TestSubmitParamsAndURL(t *testing.T) {
	v := loadVectors(t)
	c := mustClient(t, Config{BaseURL: "https://pay.example.com", PID: "1000", Key: v.MD5Key, PrivateKey: v.RSA.Merchant.PrivateKey})
	order := Params{"type": "alipay", "out_trade_no": "T1", "notify_url": "https://shop.example.com/notify", "return_url": "https://shop.example.com/return", "name": "测试 A+B", "money": "1.00"}

	p1, err := c.V1SubmitParams(order)
	if err != nil || p1["sign"] != MD5Sign(with(order, "pid", "1000"), v.MD5Key) || p1["sign_type"] != "MD5" {
		t.Fatalf("V1SubmitParams：%v %v", p1, err)
	}
	if _, has := order["sign"]; has {
		t.Fatal("不应修改调用方传入的参数表")
	}
	raw, err := c.V1SubmitURL(order)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(raw)
	if u.Scheme+"://"+u.Host+u.Path != c.V1SubmitEndpoint() || c.V1SubmitEndpoint() != "https://pay.example.com/submit.php" {
		t.Fatalf("V1SubmitURL：%s", raw)
	}
	if !MD5Verify(ParamsFromValues(u.Query()), v.MD5Key) {
		t.Fatal("V1 跳转地址里的签名应可验证")
	}

	raw, err = c.SubmitURL(order)
	if err != nil {
		t.Fatal(err)
	}
	u, _ = url.Parse(raw)
	p2 := ParamsFromValues(u.Query())
	pub, _ := ParsePublicKey(v.RSA.Merchant.PublicKey)
	if u.Path != "/api/pay/submit" || p2["sign_type"] != "RSA" || p2["name"] != "测试 A+B" || !RSAVerify(p2, pub) {
		t.Fatalf("SubmitURL：%s", raw)
	}
}

func TestParamAndConfigErrors(t *testing.T) {
	v := loadVectors(t)
	c := mustClient(t, Config{BaseURL: "https://pay.example.com", PID: "1000", Key: v.MD5Key})
	for _, m := range []string{"1.234", "-1", "1e2", " 1.00", "1.", ".5", "１.00"} {
		if _, err := c.V1SubmitParams(Params{"money": m}); !errors.Is(err, ErrInvalidParam) {
			t.Errorf("金额 %q 应被拒绝：%v", m, err)
		}
	}
	for _, m := range []string{"1", "1.5", "1.50", "0.01"} {
		if _, err := c.V1SubmitParams(Params{"money": m}); err != nil {
			t.Errorf("金额 %q 应被接受：%v", m, err)
		}
	}
	ctx := context.Background()
	if _, err := c.SubmitParams(Params{"money": "1.00"}); !errors.Is(err, ErrConfig) {
		t.Errorf("没有私钥时 V2 应报配置错误：%v", err)
	}
	if _, err := c.Query(ctx, Params{"trade_no": "1"}); !errors.Is(err, ErrConfig) {
		t.Errorf("没有平台公钥时 V2 应报配置错误：%v", err)
	}
	noKey := mustClient(t, Config{BaseURL: "https://pay.example.com", PID: "1000"})
	if _, err := noKey.V1SubmitParams(Params{"money": "1.00"}); !errors.Is(err, ErrConfig) {
		t.Errorf("没有密钥时 V1 应报配置错误：%v", err)
	}
	if _, err := noKey.V1MerchantInfo(ctx); !errors.Is(err, ErrConfig) {
		t.Errorf("没有密钥时 V1 应报配置错误：%v", err)
	}
	const bad = "AAAASECRETSECRETSECRET"
	for _, cfg := range []Config{
		{BaseURL: "pay.example.com", PID: "1000"},
		{BaseURL: "https://pay.example.com", PID: "abc"},
		{BaseURL: "https://pay.example.com", PID: "1000", PrivateKey: bad},
		{BaseURL: "https://pay.example.com", PID: "1000", PlatformPublicKey: bad},
	} {
		if _, err := New(cfg); !errors.Is(err, ErrConfig) || strings.Contains(err.Error(), bad) {
			t.Errorf("配置 %+v 应被拒绝且错误信息不含密钥：%v", cfg.BaseURL, err)
		}
	}
}

func TestTimeoutAndRedirect(t *testing.T) {
	v := loadVectors(t)
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
		}
	}))
	defer slow.Close()
	c := mustClient(t, Config{BaseURL: slow.URL, PID: "1000", Key: v.MD5Key, Timeout: 200 * time.Millisecond})
	start := time.Now()
	if _, err := c.V1MerchantInfo(context.Background()); err == nil || time.Since(start) > 2*time.Second {
		t.Fatalf("应在超时后返回错误：%v（%s）", err, time.Since(start))
	}

	// 不跟随重定向：凭据不会被带到别的地址
	var hits int
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits++ }))
	defer target.Close()
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer redir.Close()
	c = mustClient(t, Config{BaseURL: redir.URL, PID: "1000", Key: v.MD5Key})
	var re *ResponseError
	if _, err := c.V1MerchantInfo(context.Background()); !errors.As(err, &re) || hits != 0 {
		t.Fatalf("重定向不应被跟随：%v（命中 %d 次）", err, hits)
	}
}

func TestClientDoesNotPrintKeys(t *testing.T) {
	v := loadVectors(t)
	c := mustClient(t, Config{BaseURL: "https://pay.example.com", PID: "1000", Key: v.MD5Key, PrivateKey: v.RSA.Merchant.PrivateKey})
	for _, s := range []string{fmt.Sprintf("%v", c), fmt.Sprintf("%+v", c), fmt.Sprintf("%#v", c), fmt.Sprintf("%s", c), fmt.Sprintf("%v", *c), fmt.Sprintf("%+v", *c), fmt.Sprintf("%#v", *c)} {
		if strings.Contains(s, v.MD5Key) || strings.Contains(s, "priv") {
			t.Errorf("打印客户端不应带出密钥：%s", s)
		}
	}
}
