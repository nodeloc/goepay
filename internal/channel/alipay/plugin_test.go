package alipay

import (
	"context"
	"crypto/md5"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
	"github.com/nodeloc/goepay/internal/money"
)

// ---------------------------------------------------------------- 密钥与证书

func wrap64(s string) string {
	var b strings.Builder
	for len(s) > 64 {
		b.WriteString(s[:64] + "\n")
		s = s[64:]
	}
	b.WriteString(s)
	return b.String()
}

func TestParsePrivateKeyFormats(t *testing.T) {
	testKeys(t)
	pkcs8 := pkcs8B64(appKey)
	pkcs1 := base64.StdEncoding.EncodeToString(x509.MarshalPKCS1PrivateKey(appKey))
	cases := map[string]string{
		"pkcs8 裸 base64":     pkcs8,
		"pkcs8 带换行":          wrap64(pkcs8),
		"pkcs8 Windows 换行":   strings.ReplaceAll(wrap64(pkcs8), "\n", "\r\n"),
		"pkcs8 PEM":          "-----BEGIN PRIVATE KEY-----\n" + wrap64(pkcs8) + "\n-----END PRIVATE KEY-----\n",
		"pkcs8 PEM 粘成一行":     "-----BEGIN PRIVATE KEY-----" + pkcs8 + "-----END PRIVATE KEY-----",
		"pkcs1 裸 base64":     pkcs1,
		"pkcs1 PEM":          "-----BEGIN RSA PRIVATE KEY-----\n" + wrap64(pkcs1) + "\n-----END RSA PRIVATE KEY-----",
		"pkcs1 误用 pkcs8 头":   "-----BEGIN PRIVATE KEY-----\n" + wrap64(pkcs1) + "\n-----END PRIVATE KEY-----",
		"首尾空白":               "  \n" + pkcs8 + "\n\t ",
		"pkcs8 去掉 base64 填充": strings.TrimRight(pkcs8, "="),
	}
	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			k, err := chutil.ParseRSAPrivateKey(in)
			if err != nil {
				t.Fatalf("解析失败: %v", err)
			}
			if !k.Equal(appKey) {
				t.Fatal("解析出的私钥与原私钥不一致")
			}
		})
	}
	for _, bad := range []string{"", "not-base64!!", base64.StdEncoding.EncodeToString([]byte("garbage"))} {
		if _, err := chutil.ParseRSAPrivateKey(bad); err == nil {
			t.Errorf("非法私钥 %q 应解析失败", bad)
		}
	}
}

func TestParsePublicKeyFormats(t *testing.T) {
	testKeys(t)
	pkix := pkixB64(&alipayKey.PublicKey)
	pkcs1 := base64.StdEncoding.EncodeToString(x509.MarshalPKCS1PublicKey(&alipayKey.PublicKey))
	cases := map[string]string{
		"pkix 裸 base64": pkix,
		"pkix PEM":      "-----BEGIN PUBLIC KEY-----\n" + wrap64(pkix) + "\n-----END PUBLIC KEY-----",
		"pkcs1":         pkcs1,
		"误粘贴证书":         aliCertPEM,
	}
	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			k, err := chutil.ParseRSAPublicKey(in)
			if err != nil {
				t.Fatalf("解析失败: %v", err)
			}
			if !k.Equal(&alipayKey.PublicKey) {
				t.Fatal("解析出的公钥不一致")
			}
		})
	}
	if _, err := chutil.ParseRSAPublicKey("abc"); err == nil {
		t.Error("非法公钥应解析失败")
	}
}

func md5hex(s string) string {
	sum := md5.Sum([]byte(s))
	return hex.EncodeToString(sum[:])
}

func TestCertSN(t *testing.T) {
	testKeys(t)
	// 证书内 RDN 顺序为 C,O,OU,CN；序列号算法要求逆序输出。
	const issuer = "CN=Ant Financial Certification Authority Class 2 R1,OU=Certification Authority,O=Ant Financial,C=CN"
	got, err := appCertSN(appCertPEM)
	if err != nil {
		t.Fatal(err)
	}
	if want := md5hex(issuer + "20240101"); got != want {
		t.Errorf("app_cert_sn = %s, want %s", got, want)
	}
	// Windows 换行、证书前后有多余文本都不影响结果。
	messy := "some text\r\n" + strings.ReplaceAll(appCertPEM, "\n", "\r\n") + "\r\n"
	if got2, err := appCertSN(messy); err != nil || got2 != got {
		t.Errorf("带噪声的证书文本: got %s err %v", got2, err)
	}

	// 根证书：三张证书中第二张是 ECDSA 签名，必须被跳过。
	const root = "CN=Ant Root R1,O=Ant Financial,C=CN"
	gotRoot, err := rootCertSN(rootPEM)
	if err != nil {
		t.Fatal(err)
	}
	if want := md5hex(root+"1001") + "_" + md5hex(root+"1003"); gotRoot != want {
		t.Errorf("alipay_root_cert_sn = %s, want %s", gotRoot, want)
	}

	if _, err := appCertSN("not a cert"); err == nil {
		t.Error("非法证书应报错")
	}
	onlyEC := selfSignedECOnly(t)
	if _, err := rootCertSN(onlyEC); err == nil {
		t.Error("不含 RSA 证书的根证书应报错")
	}
}

func TestIssuerStringKeepsCertOrder(t *testing.T) {
	// DN 顺序非常规（CN 在最前）的证书：必须按证书内的原始顺序逆序输出，而不是套用固定顺序。
	testKeys(t)
	der := mustDER(t, appCertPEM)
	c, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	s, err := issuerString(c.RawIssuer)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(s, "CN=") || !strings.HasSuffix(s, ",C=CN") {
		t.Errorf("issuer = %q", s)
	}
}

func mustDER(t *testing.T, p string) []byte {
	t.Helper()
	blk, _ := pem.Decode([]byte(p))
	if blk == nil {
		t.Fatal("bad pem")
	}
	return blk.Bytes
}

func selfSignedECOnly(t *testing.T) string {
	t.Helper()
	ders := chutil.PEMCertificates(rootPEM)
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ders[1]}))
}

// ---------------------------------------------------------------- 签名串

func TestSignContent(t *testing.T) {
	v := url.Values{}
	v.Set("b", "2")
	v.Set("a", "1 &=中文")
	v.Set("empty", "")
	v.Set("blank", "  ")
	v.Set("sign", "xxx")
	v.Set("sign_type", "RSA2")
	if got, want := signContent(v), "a=1 &=中文&b=2&sign_type=RSA2"; got != want {
		t.Errorf("请求签名串 = %q, want %q", got, want)
	}
	if got, want := signContent(v, "sign_type"), "a=1 &=中文&b=2"; got != want {
		t.Errorf("通知签名串 = %q, want %q", got, want)
	}
}

func TestSignVerifyRoundTrip(t *testing.T) {
	testKeys(t)
	sig, err := rsa2Sign(appKey, "a=1&b=2")
	if err != nil {
		t.Fatal(err)
	}
	if err := rsa2Verify(&appKey.PublicKey, []byte("a=1&b=2"), sig); err != nil {
		t.Fatalf("验签失败: %v", err)
	}
	if rsa2Verify(&appKey.PublicKey, []byte("a=1&b=3"), sig) == nil {
		t.Error("内容被篡改后验签必须失败")
	}
	if rsa2Verify(&alipayKey.PublicKey, []byte("a=1&b=2"), sig) == nil {
		t.Error("换一把公钥验签必须失败")
	}
	if rsa2Verify(&appKey.PublicKey, []byte("a=1&b=2"), "!!!") == nil {
		t.Error("非法 base64 必须失败")
	}
}

// ---------------------------------------------------------------- 下单

func TestSubmitMatrix(t *testing.T) {
	const qr = "https://qr.example.com/bax00000test"
	cases := []struct {
		name     string
		method   channel.Method
		device   channel.Device
		apps     []string
		openid   string
		cashier  string
		wantType channel.ResultType
		wantErr  error  // 期望的哨兵错误
		wantMsg  string // 期望的业务错误片段
		wantAPI  string // 期望调用的上游接口，空表示不请求上游
	}{
		{name: "PC 电脑网站", method: channel.MethodWeb, device: channel.DevicePC, apps: []string{"1", "2"}, wantType: channel.ResultHTML},
		{name: "PC 仅当面付", method: channel.MethodWeb, device: channel.DevicePC, apps: []string{"3"}, wantType: channel.ResultQRCode, wantAPI: "alipay.trade.precreate"},
		{name: "PC 仅手机网站→收银台二维码", method: channel.MethodWeb, device: channel.DevicePC, apps: []string{"2"}, cashier: "https://pay.example.com/pay/submit/1", wantType: channel.ResultQRCode},
		{name: "PC 仅手机网站→网关链接二维码", method: channel.MethodWeb, device: channel.DevicePC, apps: []string{"2"}, wantType: channel.ResultQRCode},
		{name: "PC 仅APP", method: channel.MethodWeb, device: channel.DevicePC, apps: []string{"6"}, wantErr: channel.ErrNotSupported},
		{name: "手机 手机网站", method: channel.MethodWeb, device: channel.DeviceMobile, apps: []string{"1", "2", "3"}, wantType: channel.ResultHTML},
		{name: "手机 仅当面付", method: channel.MethodWeb, device: channel.DeviceMobile, apps: []string{"3"}, wantType: channel.ResultQRCode, wantAPI: "alipay.trade.precreate"},
		{name: "手机 仅电脑网站", method: channel.MethodWeb, device: channel.DeviceMobile, apps: []string{"1"}, wantType: channel.ResultHTML},
		{name: "手机 仅JSAPI", method: channel.MethodWeb, device: channel.DeviceMobile, apps: []string{"7"}, wantErr: channel.ErrNotSupported},
		{name: "支付宝内 手机网站", method: channel.MethodWeb, device: channel.DeviceAlipay, apps: []string{"2", "3"}, wantType: channel.ResultHTML},
		{name: "支付宝内 当面付跳转", method: channel.MethodWeb, device: channel.DeviceAlipay, apps: []string{"3"}, wantType: channel.ResultJump, wantAPI: "alipay.trade.precreate"},
		{name: "支付宝内 JSAPI", method: channel.MethodWeb, device: channel.DeviceAlipay, apps: []string{"7"}, openid: "2088102100000001", wantType: channel.ResultJSAPI, wantAPI: "alipay.trade.create"},
		{name: "支付宝内 JSAPI 缺用户标识", method: channel.MethodWeb, device: channel.DeviceAlipay, apps: []string{"7"}, wantMsg: "sub_openid"},
		{name: "微信内 当面付二维码", method: channel.MethodWeb, device: channel.DeviceWechat, apps: []string{"1", "2", "3"}, wantType: channel.ResultQRCode, wantAPI: "alipay.trade.precreate"},
		{name: "微信内 线上配置(1,2)→收银台二维码", method: channel.MethodWeb, device: channel.DeviceWechat, apps: []string{"1", "2"}, cashier: "https://pay.example.com/pay/submit/1", wantType: channel.ResultQRCode},
		{name: "微信内 无可用产品", method: channel.MethodWeb, device: channel.DeviceWechat, apps: []string{"6", "7"}, wantErr: channel.ErrNotSupported},
		{name: "未指定方法按 web", method: "", device: channel.DevicePC, apps: []string{"1"}, wantType: channel.ResultHTML},
		{name: "jump PC", method: channel.MethodJump, device: channel.DevicePC, apps: []string{"1", "2"}, wantType: channel.ResultJump},
		{name: "jump 手机", method: channel.MethodJump, device: channel.DeviceMobile, apps: []string{"1", "2"}, wantType: channel.ResultJump},
		{name: "jump 仅当面付", method: channel.MethodJump, device: channel.DeviceMobile, apps: []string{"3"}, wantType: channel.ResultJump, wantAPI: "alipay.trade.precreate"},
		{name: "jump 无产品", method: channel.MethodJump, device: channel.DevicePC, apps: []string{"6"}, wantErr: channel.ErrNotSupported},
		{name: "app", method: channel.MethodApp, device: channel.DeviceMobile, apps: []string{"6"}, wantType: channel.ResultApp},
		{name: "app 未启用", method: channel.MethodApp, device: channel.DeviceMobile, apps: []string{"1"}, wantErr: channel.ErrNotSupported},
		{name: "jsapi openid", method: channel.MethodJSAPI, device: channel.DeviceAlipay, apps: []string{"7"}, openid: "074a1CcTG1LelxKe4xQC0zgNdId0nxi95b5lsNpazWYoCo5", wantType: channel.ResultJSAPI, wantAPI: "alipay.trade.create"},
		{name: "jsapi 未启用", method: channel.MethodJSAPI, device: channel.DeviceAlipay, apps: []string{"1"}, openid: "2088102100000001", wantErr: channel.ErrNotSupported},
		{name: "applet 不支持", method: channel.MethodApplet, device: channel.DeviceAlipay, apps: []string{"1", "2", "3", "6", "7"}, wantErr: channel.ErrNotSupported},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := newGateway(t)
			g.on("alipay.trade.precreate", func(c gwCall) string {
				return `{"code":"10000","msg":"Success","out_trade_no":"` + c.Biz["out_trade_no"].(string) + `","qr_code":"` + strings.ReplaceAll(qr, "/", `\/`) + `"}`
			})
			g.on("alipay.trade.create", func(c gwCall) string {
				return `{"code":"10000","msg":"Success","trade_no":"2026121122001400001000000001"}`
			})
			p := newPlugin(g.srv.Client())
			res, err := p.Submit(context.Background(), &channel.PayRequest{
				Channel: keyChannel(g.srv.URL, tc.apps...), Order: testOrder(),
				Method: tc.method, Device: tc.device,
				NotifyURL: "https://pay.example.com/pay/notify/2026121110000000001",
				ReturnURL: "https://pay.example.com/pay/return/2026121110000000001",
				SiteURL:   "https://pay.example.com/", SubOpenID: tc.openid, CashierURL: tc.cashier,
			})
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				return
			}
			if tc.wantMsg != "" {
				var ce *channel.Error
				if !errors.As(err, &ce) || !strings.Contains(ce.Msg, tc.wantMsg) {
					t.Fatalf("err = %v, want 业务错误含 %q", err, tc.wantMsg)
				}
				return
			}
			if err != nil {
				t.Fatalf("Submit: %v", err)
			}
			if res.Type != tc.wantType {
				t.Fatalf("type = %s, want %s", res.Type, tc.wantType)
			}
			if got := strings.Join(g.methods(), ","); got != tc.wantAPI {
				t.Errorf("调用的上游接口 = %q, want %q", got, tc.wantAPI)
			}
			switch res.Type {
			case channel.ResultQRCode:
				switch {
				case tc.wantAPI != "":
					if res.QRCode != qr {
						t.Errorf("二维码 = %q（\\/ 应被还原）", res.QRCode)
					}
				case tc.cashier != "":
					if res.QRCode != tc.cashier {
						t.Errorf("二维码应为收银台地址, got %q", res.QRCode)
					}
				default:
					assertSignedURL(t, res.QRCode, g.srv.URL, "alipay.trade.wap.pay")
				}
			case channel.ResultJump:
				if tc.wantAPI != "" {
					if res.URL != qr {
						t.Errorf("跳转地址 = %q", res.URL)
					}
				} else {
					want := "alipay.trade.page.pay"
					if tc.device != channel.DevicePC {
						want = "alipay.trade.wap.pay"
					}
					assertSignedURL(t, res.URL, g.srv.URL, want)
				}
			case channel.ResultHTML:
				if !strings.Contains(res.HTML, `action="`+g.srv.URL+`?charset=UTF-8"`) || !strings.Contains(res.HTML, `name="sign"`) {
					t.Errorf("表单内容不正确: %s", res.HTML)
				}
			case channel.ResultJSAPI:
				if res.Data != "2026121122001400001000000001" {
					t.Errorf("JSAPI 数据 = %v", res.Data)
				}
			}
		})
	}
}

// assertSignedURL 校验网关 GET 链接：前缀、接口名与签名。
func assertSignedURL(t *testing.T, raw, gatewayURL, method string) url.Values {
	t.Helper()
	if !strings.HasPrefix(raw, gatewayURL+"?") {
		t.Fatalf("链接 %q 不以网关地址开头", raw)
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if q.Get("method") != method {
		t.Errorf("method = %s, want %s", q.Get("method"), method)
	}
	if err := rsa2Verify(&appKey.PublicKey, []byte(signContent(q)), q.Get("sign")); err != nil {
		t.Errorf("链接签名无效: %v", err)
	}
	return q
}

func TestSubmitRequestFields(t *testing.T) {
	g := newGateway(t)
	g.on("alipay.trade.precreate", func(c gwCall) string {
		return `{"code":"10000","msg":"Success","qr_code":"https://qr.example.com/x"}`
	})
	p := newPlugin(g.srv.Client())
	ch := keyChannel(g.srv.URL, "3")
	ch.Config["appmchid"] = "2088000000000009"
	_, err := p.Submit(context.Background(), &channel.PayRequest{
		Channel: ch, Order: testOrder(), Method: channel.MethodWeb, Device: channel.DevicePC,
		NotifyURL: "https://pay.example.com/pay/notify/1",
	})
	if err != nil {
		t.Fatal(err)
	}
	c := g.last()
	wantForm := map[string]string{
		"app_id": "2021000000000001", "method": "alipay.trade.precreate", "format": "JSON", "charset": "UTF-8",
		"sign_type": "RSA2", "version": "1.0", "timestamp": "2026-12-11 10:00:00",
		"notify_url": "https://pay.example.com/pay/notify/1",
	}
	for k, want := range wantForm {
		if got := c.Form.Get(k); got != want {
			t.Errorf("公共参数 %s = %q, want %q", k, got, want)
		}
	}
	if c.Form.Get("app_cert_sn") != "" {
		t.Error("密钥模式不应携带证书序列号")
	}
	wantBiz := map[string]string{
		"out_trade_no": "2026121110000000001",
		"total_amount": "12.30", // 1230 分 → 元字符串，定点换算
		"subject":      "VIP会员 <1&2>",
		"time_expire":  "2026-12-11 10:30:00",
		"seller_id":    "2088000000000009",
	}
	for k, want := range wantBiz {
		if got, _ := c.Biz[k].(string); got != want {
			t.Errorf("biz_content.%s = %q, want %q", k, got, want)
		}
	}
	if bp, _ := c.Biz["business_params"].(map[string]any); bp["mc_create_trade_ip"] != "203.0.113.9" {
		t.Errorf("business_params = %v", c.Biz["business_params"])
	}
	// biz_content 不应把 < & 转义成 unicode 转义序列，否则与官方 SDK 的签名内容不一致。
	if strings.Contains(c.Form.Get("biz_content"), "\\"+"u003c") {
		t.Error("biz_content 不应转义 HTML 字符")
	}
}

func TestExpireFallbacks(t *testing.T) {
	testKeys(t)
	p := newPlugin(http.DefaultClient)
	o := testOrder()
	o.ExpireAt = time.Time{}
	if got := p.expireAt(o); got != "2026-12-11 12:00:00" {
		t.Errorf("未设置过期时间应为 2 小时后, got %s", got)
	}
	o.ExpireAt = fixedNow.Add(-time.Hour)
	if got := p.expireAt(o); got != "2026-12-11 10:01:00" {
		t.Errorf("已过期订单至少留 1 分钟, got %s", got)
	}
}

func TestFormEscapesValues(t *testing.T) {
	g := newGateway(t)
	p := newPlugin(g.srv.Client())
	o := testOrder()
	o.Name = `"><script>alert(1)</script>`
	res, err := p.Submit(context.Background(), &channel.PayRequest{
		Channel: keyChannel(g.srv.URL, "1"), Order: o, Method: channel.MethodWeb, Device: channel.DevicePC,
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(res.HTML, "<script>alert(1)") {
		t.Errorf("商品名未被转义: %s", res.HTML)
	}
}

func TestAppPayOrderString(t *testing.T) {
	g := newGateway(t)
	p := newPlugin(g.srv.Client())
	res, err := p.Submit(context.Background(), &channel.PayRequest{
		Channel: certChannel(g.srv.URL, "6"), Order: testOrder(), Method: channel.MethodApp,
		NotifyURL: "https://pay.example.com/pay/notify/1",
	})
	if err != nil {
		t.Fatal(err)
	}
	s, ok := res.Data.(string)
	if !ok {
		t.Fatalf("Data 应为订单串, got %T", res.Data)
	}
	q, err := url.ParseQuery(s)
	if err != nil {
		t.Fatal(err)
	}
	if q.Get("method") != "alipay.trade.app.pay" {
		t.Errorf("method = %s", q.Get("method"))
	}
	if err := rsa2Verify(&appKey.PublicKey, []byte(signContent(q)), q.Get("sign")); err != nil {
		t.Errorf("订单串签名无效: %v", err)
	}
	// 证书模式必须带上两个证书序列号，且它们参与签名。
	wantApp, _ := appCertSN(appCertPEM)
	wantRoot, _ := rootCertSN(rootPEM)
	if q.Get("app_cert_sn") != wantApp || q.Get("alipay_root_cert_sn") != wantRoot {
		t.Errorf("证书序列号不正确: %s / %s", q.Get("app_cert_sn"), q.Get("alipay_root_cert_sn"))
	}
	if len(g.methods()) != 0 {
		t.Error("APP 支付不应请求上游")
	}
}

func TestSubmitUpstreamError(t *testing.T) {
	g := newGateway(t)
	g.on("alipay.trade.precreate", func(c gwCall) string {
		return `{"code":"40004","msg":"Business Failed","sub_code":"ACQ.ACCESS_FORBIDDEN","sub_msg":"无权限使用接口"}`
	})
	p := newPlugin(g.srv.Client())
	_, err := p.Submit(context.Background(), &channel.PayRequest{
		Channel: keyChannel(g.srv.URL, "3"), Order: testOrder(), Method: channel.MethodWeb, Device: channel.DevicePC,
	})
	var ce *channel.Error
	if !errors.As(err, &ce) || ce.Code != "ACQ.ACCESS_FORBIDDEN" || !strings.Contains(ce.Msg, "无权限使用接口") {
		t.Fatalf("err = %#v", err)
	}
}

func TestSubmitConfigErrors(t *testing.T) {
	testKeys(t)
	p := newPlugin(http.DefaultClient)
	cases := []struct {
		name   string
		mutate func(ch *channel.Channel)
		want   string
	}{
		{"缺 appid", func(ch *channel.Channel) { ch.Config["appid"] = " " }, "APPID"},
		{"私钥错误", func(ch *channel.Channel) { ch.Config["appsecret"] = "MIIxxxx" }, "应用私钥格式不正确"},
		{"公钥为空", func(ch *channel.Channel) { ch.Config["appkey"] = "" }, "支付宝公钥不能为空"},
		{"公钥错误", func(ch *channel.Channel) { ch.Config["appkey"] = "MIIxxxx" }, "支付宝公钥格式不正确"},
		{"网关地址非法", func(ch *channel.Channel) { ch.Config["gateway_url"] = "ftp://x" }, "http"},
		{"证书模式缺证书", func(ch *channel.Channel) { ch.Config["sign_type"] = "1" }, "证书"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ch := keyChannel("http://127.0.0.1:1", "1")
			tc.mutate(ch)
			_, err := p.Submit(context.Background(), &channel.PayRequest{Channel: ch, Order: testOrder(), Method: channel.MethodWeb, Device: channel.DevicePC})
			var ce *channel.Error
			if !errors.As(err, &ce) || !strings.Contains(ce.Msg, tc.want) {
				t.Fatalf("err = %v, want 含 %q", err, tc.want)
			}
			if strings.Contains(err.Error(), "MIIxxxx") {
				t.Error("错误信息不得包含密钥内容")
			}
		})
	}
}

// ---------------------------------------------------------------- 付款码

func TestScanPay(t *testing.T) {
	paidNode := `{"code":"10000","msg":"Success","trade_no":"2026121122001400001000000002","out_trade_no":"2026121110000000001","buyer_user_id":"2088102100000001","total_amount":"12.30","gmt_payment":"2026-12-11 10:00:05","send_pay_date":"2026-12-11 10:00:05","trade_status":"TRADE_SUCCESS"}`
	waiting := `{"code":"10003","msg":"order success pay inprocess","trade_no":"x","out_trade_no":"2026121110000000001"}`

	t.Run("直接成功", func(t *testing.T) {
		g := newGateway(t)
		g.on("alipay.trade.pay", func(c gwCall) string { return paidNode })
		p := newPlugin(g.srv.Client())
		res, err := p.Submit(context.Background(), &channel.PayRequest{Channel: keyChannel(g.srv.URL), Order: testOrder(), Method: channel.MethodScan, AuthCode: "281234567890123456"})
		if err != nil {
			t.Fatal(err)
		}
		want := channel.PaidInfo{APITradeNo: "2026121122001400001000000002", Buyer: "2088102100000001", Amount: 1230,
			PaidAt: time.Date(2026, 12, 11, 10, 0, 5, 0, chutil.Beijing)}
		if res.Type != channel.ResultScan || res.Paid == nil || res.Paid.APITradeNo != want.APITradeNo ||
			res.Paid.Buyer != want.Buyer || res.Paid.Amount != want.Amount || !res.Paid.PaidAt.Equal(want.PaidAt) {
			t.Fatalf("res = %+v paid = %+v", res, res.Paid)
		}
		c := g.last()
		if c.Biz["auth_code"] != "281234567890123456" || c.Biz["scene"] != "bar_code" {
			t.Errorf("biz = %v", c.Biz)
		}
	})

	t.Run("等待输入密码后轮询成功", func(t *testing.T) {
		g := newGateway(t)
		n := 0
		g.on("alipay.trade.pay", func(c gwCall) string { return waiting })
		g.on("alipay.trade.query", func(c gwCall) string {
			n++
			if n < 3 {
				return `{"code":"10000","msg":"Success","trade_status":"WAIT_BUYER_PAY"}`
			}
			return paidNode
		})
		p := newPlugin(g.srv.Client())
		res, err := p.Submit(context.Background(), &channel.PayRequest{Channel: keyChannel(g.srv.URL), Order: testOrder(), Method: channel.MethodScan, AuthCode: "28"})
		if err != nil {
			t.Fatal(err)
		}
		if res.Paid == nil || res.Paid.Amount != 1230 || n != 3 {
			t.Fatalf("paid = %+v, 查询次数 %d", res.Paid, n)
		}
	})

	t.Run("轮询超时后撤销", func(t *testing.T) {
		g := newGateway(t)
		g.on("alipay.trade.pay", func(c gwCall) string { return waiting })
		g.on("alipay.trade.query", func(c gwCall) string {
			return `{"code":"10000","msg":"Success","trade_status":"WAIT_BUYER_PAY"}`
		})
		g.on("alipay.trade.cancel", func(c gwCall) string { return `{"code":"10000","msg":"Success","action":"close"}` })
		p := newPlugin(g.srv.Client())
		p.scanAttempts = 2
		_, err := p.Submit(context.Background(), &channel.PayRequest{Channel: keyChannel(g.srv.URL), Order: testOrder(), Method: channel.MethodScan, AuthCode: "28"})
		var ce *channel.Error
		if !errors.As(err, &ce) || !strings.Contains(ce.Msg, "超时") {
			t.Fatalf("err = %v", err)
		}
		if got := strings.Join(g.methods(), ","); got != "alipay.trade.pay,alipay.trade.query,alipay.trade.query,alipay.trade.cancel" {
			t.Errorf("调用序列 = %s", got)
		}
	})

	t.Run("买家取消", func(t *testing.T) {
		g := newGateway(t)
		g.on("alipay.trade.pay", func(c gwCall) string { return waiting })
		g.on("alipay.trade.query", func(c gwCall) string {
			return `{"code":"10000","msg":"Success","trade_status":"TRADE_CLOSED"}`
		})
		// 交易关闭后同样撤销（官方要求非成功终态撤销），撤销成功才返回失败。
		g.on("alipay.trade.cancel", func(c gwCall) string { return `{"code":"10000","msg":"Success","action":"close"}` })
		p := newPlugin(g.srv.Client())
		_, err := p.Submit(context.Background(), &channel.PayRequest{Channel: keyChannel(g.srv.URL), Order: testOrder(), Method: channel.MethodScan, AuthCode: "28"})
		var ce *channel.Error
		if !errors.As(err, &ce) {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("明确失败与缺付款码", func(t *testing.T) {
		g := newGateway(t)
		g.on("alipay.trade.pay", func(c gwCall) string {
			return `{"code":"40004","msg":"Business Failed","sub_code":"ACQ.PAYMENT_AUTH_CODE_INVALID","sub_msg":"支付失败，获取顾客账户信息失败"}`
		})
		p := newPlugin(g.srv.Client())
		_, err := p.Submit(context.Background(), &channel.PayRequest{Channel: keyChannel(g.srv.URL), Order: testOrder(), Method: channel.MethodScan, AuthCode: "28"})
		var ce *channel.Error
		if !errors.As(err, &ce) || ce.Code != "ACQ.PAYMENT_AUTH_CODE_INVALID" {
			t.Fatalf("err = %v", err)
		}
		_, err = p.Submit(context.Background(), &channel.PayRequest{Channel: keyChannel(g.srv.URL), Order: testOrder(), Method: channel.MethodScan})
		if !errors.As(err, &ce) || !strings.Contains(ce.Msg, "付款码") {
			t.Fatalf("err = %v", err)
		}
	})
}

// ---------------------------------------------------------------- 通知

func notifyFields() map[string]string {
	return map[string]string{
		"app_id": "2021000000000001", "notify_type": "trade_status_sync", "notify_id": "abc",
		"out_trade_no": "2026121110000000001", "trade_no": "2026121122001400001000000002",
		"trade_status": "TRADE_SUCCESS", "total_amount": "12.30", "buyer_id": "2088102100000001",
		"seller_id": "2088000000000009", "gmt_payment": "2026-12-11 10:00:05", "subject": "VIP会员 <1&2>",
	}
}

func TestNotify(t *testing.T) {
	testKeys(t)
	p := newPlugin(http.DefaultClient)
	cases := []struct {
		name     string
		ch       func() *channel.Channel
		build    func() url.Values
		wantErr  string
		wantPaid bool
		wantAck  string
	}{
		{name: "支付成功", build: func() url.Values { return signedNotify(notifyFields()) }, wantPaid: true, wantAck: "success"},
		{name: "证书模式", ch: func() *channel.Channel { return certChannel("") }, build: func() url.Values { return signedNotify(notifyFields()) }, wantPaid: true, wantAck: "success"},
		{name: "TRADE_FINISHED", build: func() url.Values {
			f := notifyFields()
			f["trade_status"] = "TRADE_FINISHED"
			return signedNotify(f)
		}, wantPaid: true, wantAck: "success"},
		{name: "等待付款", build: func() url.Values {
			f := notifyFields()
			f["trade_status"] = "WAIT_BUYER_PAY"
			return signedNotify(f)
		}, wantAck: "success"},
		{name: "交易关闭", build: func() url.Values {
			f := notifyFields()
			f["trade_status"] = "TRADE_CLOSED"
			return signedNotify(f)
		}, wantAck: "success"},
		{name: "金额被篡改", build: func() url.Values {
			v := signedNotify(notifyFields())
			v.Set("total_amount", "0.01")
			return v
		}, wantErr: "签名验证失败", wantAck: "fail"},
		{name: "订单号被篡改", build: func() url.Values {
			v := signedNotify(notifyFields())
			v.Set("out_trade_no", "2026121110000000002")
			return v
		}, wantErr: "签名验证失败", wantAck: "fail"},
		{name: "追加未签名字段", build: func() url.Values {
			v := signedNotify(notifyFields())
			v.Set("buyer_open_id", "evil")
			return v
		}, wantErr: "签名验证失败", wantAck: "fail"},
		{name: "缺少签名", build: func() url.Values {
			v := signedNotify(notifyFields())
			v.Del("sign")
			return v
		}, wantErr: "缺少签名", wantAck: "fail"},
		{name: "签名不是 base64", build: func() url.Values {
			v := signedNotify(notifyFields())
			v.Set("sign", "%%%")
			return v
		}, wantErr: "签名验证失败", wantAck: "fail"},
		{name: "别的应用的通知（签名有效）", build: func() url.Values {
			f := notifyFields()
			f["app_id"] = "2021000000009999"
			return signedNotify(f)
		}, wantErr: "app_id", wantAck: "fail"},
		{name: "卖家不一致", ch: func() *channel.Channel { return certChannel("") }, build: func() url.Values {
			f := notifyFields()
			f["seller_id"] = "2088000000000001"
			return signedNotify(f)
		}, wantErr: "seller_id", wantAck: "fail"},
		{name: "用应用私钥伪造", build: func() url.Values {
			v := signedNotify(notifyFields())
			sign, _ := rsa2Sign(appKey, signContent(v, "sign_type"))
			v.Set("sign", sign)
			return v
		}, wantErr: "签名验证失败", wantAck: "fail"},
		{name: "金额格式非法", build: func() url.Values {
			f := notifyFields()
			f["total_amount"] = "12.345"
			return signedNotify(f)
		}, wantErr: "金额", wantAck: "fail"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ch := keyChannel("")
			if tc.ch != nil {
				ch = tc.ch()
			}
			res, err := p.Notify(context.Background(), &channel.NotifyRequest{Channel: ch, Method: "POST", Form: tc.build()})
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want 含 %q", err, tc.wantErr)
				}
			} else if err != nil {
				t.Fatalf("Notify: %v", err)
			}
			if res == nil || string(res.Ack.Body) != tc.wantAck {
				t.Fatalf("ack = %+v, want %q", res, tc.wantAck)
			}
			if (res.Paid != nil) != tc.wantPaid {
				t.Fatalf("paid = %+v, wantPaid %v", res.Paid, tc.wantPaid)
			}
			if tc.wantPaid {
				if res.TradeNo != "2026121110000000001" || res.Paid.Amount != money.Amount(1230) ||
					res.Paid.APITradeNo != "2026121122001400001000000002" || res.Paid.Buyer != "2088102100000001" ||
					!res.Paid.PaidAt.Equal(time.Date(2026, 12, 11, 2, 0, 5, 0, time.UTC)) {
					t.Errorf("res = %+v paid = %+v", res, res.Paid)
				}
			}
		})
	}
}

func TestNotifyFromRawBody(t *testing.T) {
	testKeys(t)
	p := newPlugin(http.DefaultClient)
	body := signedNotify(notifyFields()).Encode()
	res, err := p.Notify(context.Background(), &channel.NotifyRequest{Channel: keyChannel(""), Body: []byte(body)})
	if err != nil || res.Paid == nil {
		t.Fatalf("res = %+v err = %v", res, err)
	}
}

func TestNotifyWorksWithBrokenPrivateKey(t *testing.T) {
	// 应用私钥配置损坏不应影响验签回调（验签只用支付宝公钥）。
	testKeys(t)
	p := newPlugin(http.DefaultClient)
	ch := keyChannel("")
	ch.Config["appsecret"] = "broken"
	res, err := p.Notify(context.Background(), &channel.NotifyRequest{Channel: ch, Form: signedNotify(notifyFields())})
	if err != nil || res.Paid == nil {
		t.Fatalf("res = %+v err = %v", res, err)
	}
}

func TestReturn(t *testing.T) {
	testKeys(t)
	p := newPlugin(http.DefaultClient)
	fields := map[string]string{
		"app_id": "2021000000000001", "auth_app_id": "2021000000000001", "charset": "UTF-8", "method": "alipay.trade.page.pay.return",
		"out_trade_no": "2026121110000000001", "trade_no": "2026121122001400001000000002", "total_amount": "12.30",
		"seller_id": "2088000000000009", "timestamp": "2026-12-11 10:00:09", "version": "1.0",
	}
	q := signedNotify(fields)
	res, err := p.Return(context.Background(), &channel.NotifyRequest{Channel: keyChannel(""), Method: "GET", Query: q})
	if err != nil {
		t.Fatal(err)
	}
	// 同步跳转只验签、给出订单号，不据此判定支付成功（由网关随后主动查单确认）
	if res.TradeNo != "2026121110000000001" || res.Paid != nil {
		t.Fatalf("res = %+v", res)
	}
	q.Set("total_amount", "0.01")
	if _, err := p.Return(context.Background(), &channel.NotifyRequest{Channel: keyChannel(""), Query: q}); err == nil {
		t.Fatal("被篡改的同步跳转参数必须验签失败")
	}
}

// ---------------------------------------------------------------- 查单 / 关单

func TestQuery(t *testing.T) {
	cases := []struct {
		name     string
		node     string
		wantPaid bool
		wantErr  bool
	}{
		{"已支付", `{"code":"10000","msg":"Success","trade_no":"T1","buyer_open_id":"oid_1","total_amount":"12.30","trade_status":"TRADE_SUCCESS","send_pay_date":"2026-12-11 10:00:05"}`, true, false},
		{"已完结", `{"code":"10000","msg":"Success","trade_no":"T1","buyer_user_id":"2088","total_amount":"12.30","trade_status":"TRADE_FINISHED"}`, true, false},
		{"等待付款", `{"code":"10000","msg":"Success","trade_status":"WAIT_BUYER_PAY"}`, false, false},
		{"已关闭", `{"code":"10000","msg":"Success","trade_status":"TRADE_CLOSED"}`, false, false},
		{"交易不存在", `{"code":"40004","msg":"Business Failed","sub_code":"ACQ.TRADE_NOT_EXIST","sub_msg":"交易不存在"}`, false, false},
		{"其它错误", `{"code":"40004","msg":"Business Failed","sub_code":"ACQ.INVALID_PARAMETER","sub_msg":"参数无效"}`, false, true},
		{"金额异常", `{"code":"10000","msg":"Success","trade_no":"T1","total_amount":"abc","trade_status":"TRADE_SUCCESS"}`, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := newGateway(t)
			g.on("alipay.trade.query", func(c gwCall) string { return tc.node })
			p := newPlugin(g.srv.Client())
			paid, err := p.Query(context.Background(), keyChannel(g.srv.URL), testOrder())
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if (paid != nil) != tc.wantPaid {
				t.Fatalf("paid = %+v", paid)
			}
			if tc.wantPaid && (paid.APITradeNo != "T1" || paid.Amount != 1230) {
				t.Errorf("paid = %+v", paid)
			}
			if g.last().Biz["out_trade_no"] != "2026121110000000001" {
				t.Errorf("biz = %v", g.last().Biz)
			}
		})
	}
}

func TestClose(t *testing.T) {
	cases := []struct {
		name    string
		node    string
		wantErr bool
	}{
		{"成功", `{"code":"10000","msg":"Success"}`, false},
		{"交易不存在视为成功", `{"code":"40004","msg":"Business Failed","sub_code":"ACQ.TRADE_NOT_EXIST","sub_msg":"交易不存在"}`, false},
		{"已支付不能关闭", `{"code":"40004","msg":"Business Failed","sub_code":"ACQ.TRADE_STATUS_ERROR","sub_msg":"交易状态不合法"}`, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := newGateway(t)
			g.on("alipay.trade.close", func(c gwCall) string { return tc.node })
			p := newPlugin(g.srv.Client())
			err := p.Close(context.Background(), keyChannel(g.srv.URL), testOrder())
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

// ---------------------------------------------------------------- 退款

func refundReq(ch *channel.Channel) *channel.RefundRequest {
	o := testOrder()
	o.APITradeNo = "2026121122001400001000000002"
	return &channel.RefundRequest{Channel: ch, Order: o, RefundNo: "R2026121110000000001", Amount: 500, Reason: "测试退款"}
}

func TestRefund(t *testing.T) {
	cases := []struct {
		name       string
		node       string
		wantStatus channel.RefundStatus
		wantMsg    string
		unknown    bool // 期望返回「结果未知」的 error
	}{
		{name: "成功", node: `{"code":"10000","msg":"Success","trade_no":"2026121122001400001000000002","refund_fee":"5.00","fund_change":"Y"}`, wantStatus: channel.StatusSuccess},
		{name: "重复请求资金未变动→处理中", node: `{"code":"10000","msg":"Success","trade_no":"2026121122001400001000000002","refund_fee":"5.00","fund_change":"N"}`, wantStatus: channel.StatusProcessing},
		{name: "余额不足→失败", node: `{"code":"40004","msg":"Business Failed","sub_code":"ACQ.SELLER_BALANCE_NOT_ENOUGH","sub_msg":"卖家余额不足"}`, wantStatus: channel.StatusFailed, wantMsg: "[ACQ.SELLER_BALANCE_NOT_ENOUGH]卖家余额不足"},
		{name: "系统异常→未知", node: `{"code":"20000","msg":"Service Currently Unavailable","sub_code":"aop.unknow-error","sub_msg":"系统繁忙"}`, unknown: true},
		{name: "ACQ.SYSTEM_ERROR→未知", node: `{"code":"40004","msg":"Business Failed","sub_code":"ACQ.SYSTEM_ERROR","sub_msg":"系统错误"}`, unknown: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := newGateway(t)
			g.on("alipay.trade.refund", func(c gwCall) string { return tc.node })
			p := newPlugin(g.srv.Client())
			res, err := p.Refund(context.Background(), refundReq(keyChannel(g.srv.URL)))
			if tc.unknown {
				var ce *channel.Error
				if err == nil || errors.As(err, &ce) || res != nil {
					t.Fatalf("结果未知时应返回非业务错误, got res=%+v err=%v", res, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if res.Status != tc.wantStatus || res.Msg != tc.wantMsg {
				t.Fatalf("res = %+v", res)
			}
			// 幂等参数：out_request_no 必须等于平台退款单号，金额为元字符串。
			biz := g.last().Biz
			if biz["out_request_no"] != "R2026121110000000001" || biz["refund_amount"] != "5.00" ||
				biz["trade_no"] != "2026121122001400001000000002" || biz["refund_reason"] != "测试退款" {
				t.Errorf("biz = %v", biz)
			}
		})
	}
}

func TestRefundIdempotentParams(t *testing.T) {
	// 同一退款单重复调用，发往上游的幂等键与金额必须完全相同。
	g := newGateway(t)
	g.on("alipay.trade.refund", func(c gwCall) string { return `{"code":"10000","msg":"Success","fund_change":"Y"}` })
	p := newPlugin(g.srv.Client())
	req := refundReq(keyChannel(g.srv.URL))
	req.Order.APITradeNo = "" // 没有支付宝交易号时退回用平台订单号定位
	for i := 0; i < 2; i++ {
		if _, err := p.Refund(context.Background(), req); err != nil {
			t.Fatal(err)
		}
	}
	a, b := g.calls[0].Biz, g.calls[1].Biz
	for _, k := range []string{"out_request_no", "refund_amount", "out_trade_no"} {
		if a[k] != b[k] || a[k] == nil {
			t.Errorf("%s 两次请求不一致: %v / %v", k, a[k], b[k])
		}
	}
	if _, ok := a["trade_no"]; ok {
		t.Error("无上游交易号时不应发送 trade_no")
	}
}

func TestRefundInvalid(t *testing.T) {
	testKeys(t)
	p := newPlugin(http.DefaultClient)
	req := refundReq(keyChannel("http://127.0.0.1:1"))
	req.Amount = 0
	var ce *channel.Error
	if _, err := p.Refund(context.Background(), req); !errors.As(err, &ce) {
		t.Fatalf("err = %v", err)
	}
	req = refundReq(keyChannel("http://127.0.0.1:1"))
	req.RefundNo = ""
	if _, err := p.Refund(context.Background(), req); !errors.As(err, &ce) {
		t.Fatalf("err = %v", err)
	}
}

func TestRefundQuery(t *testing.T) {
	cases := []struct {
		name string
		node string
		want channel.RefundStatus
	}{
		{"退款成功", `{"code":"10000","msg":"Success","trade_no":"T1","out_request_no":"R2026121110000000001","refund_amount":"5.00","refund_status":"REFUND_SUCCESS"}`, channel.StatusSuccess},
		{"未返回状态→失败", `{"code":"10000","msg":"Success"}`, channel.StatusFailed},
		{"交易不存在→失败", `{"code":"40004","msg":"Business Failed","sub_code":"ACQ.TRADE_NOT_EXIST","sub_msg":"交易不存在"}`, channel.StatusFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := newGateway(t)
			g.on("alipay.trade.fastpay.refund.query", func(c gwCall) string { return tc.node })
			p := newPlugin(g.srv.Client())
			res, err := p.RefundQuery(context.Background(), refundReq(keyChannel(g.srv.URL)))
			if err != nil {
				t.Fatal(err)
			}
			if res.Status != tc.want {
				t.Fatalf("res = %+v", res)
			}
			// 查不到（未返回状态 / 交易不存在）要与明确失败区分开，交易核心对刚发起的退款按处理中处理
			if res.NotFound != (tc.want == channel.StatusFailed) {
				t.Errorf("NotFound = %v", res.NotFound)
			}
			if g.last().Biz["out_request_no"] != "R2026121110000000001" {
				t.Errorf("biz = %v", g.last().Biz)
			}
		})
	}
	t.Run("系统异常→未知", func(t *testing.T) {
		g := newGateway(t)
		g.on("alipay.trade.fastpay.refund.query", func(c gwCall) string {
			return `{"code":"20000","msg":"Service Currently Unavailable"}`
		})
		p := newPlugin(g.srv.Client())
		if res, err := p.RefundQuery(context.Background(), refundReq(keyChannel(g.srv.URL))); err == nil || res != nil {
			t.Fatalf("res = %+v err = %v", res, err)
		}
	})
}

// ---------------------------------------------------------------- 响应验签与网络错误

func TestResponseVerification(t *testing.T) {
	ok := func(c gwCall) string {
		return `{"code":"10000","msg":"Success","fund_change":"Y"}`
	}
	t.Run("响应被篡改", func(t *testing.T) {
		g := newGateway(t)
		g.tamper = true
		g.on("alipay.trade.refund", ok)
		p := newPlugin(g.srv.Client())
		res, err := p.Refund(context.Background(), refundReq(keyChannel(g.srv.URL)))
		if err == nil || res != nil || !strings.Contains(err.Error(), "验签失败") {
			t.Fatalf("res = %+v err = %v", res, err)
		}
		if !chutil.IsUnknownOutcome(err) {
			t.Error("验签失败应归类为结果未知")
		}
	})
	t.Run("未签名的成功响应不被接受", func(t *testing.T) {
		g := newGateway(t)
		g.unsigned = true
		g.on("alipay.trade.refund", ok)
		p := newPlugin(g.srv.Client())
		if res, err := p.Refund(context.Background(), refundReq(keyChannel(g.srv.URL))); err == nil || res != nil {
			t.Fatalf("res = %+v err = %v", res, err)
		}
	})
	t.Run("未签名的网关级错误可作为失败展示", func(t *testing.T) {
		g := newGateway(t)
		g.unsigned = true
		g.on("alipay.trade.precreate", func(c gwCall) string {
			return `{"code":"40002","msg":"Invalid Arguments","sub_code":"isv.invalid-app-id","sub_msg":"无效的AppID参数"}`
		})
		p := newPlugin(g.srv.Client())
		_, err := p.Submit(context.Background(), &channel.PayRequest{Channel: keyChannel(g.srv.URL, "3"), Order: testOrder(), Method: channel.MethodWeb, Device: channel.DevicePC})
		var ce *channel.Error
		if !errors.As(err, &ce) || ce.Code != "isv.invalid-app-id" {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("支付宝公钥配错", func(t *testing.T) {
		g := newGateway(t)
		g.on("alipay.trade.refund", ok)
		p := newPlugin(g.srv.Client())
		ch := keyChannel(g.srv.URL)
		ch.Config["appkey"] = pkixB64(&appKey.PublicKey) // 误填成应用公钥
		if _, err := p.Refund(context.Background(), refundReq(ch)); err == nil || !strings.Contains(err.Error(), "验签失败") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("签名基于未转义文本而响应把斜杠转义了", func(t *testing.T) {
		g := newGateway(t)
		g.escape = true
		g.on("alipay.trade.precreate", func(c gwCall) string {
			return `{"code":"10000","msg":"Success","qr_code":"https://qr.example.com/escaped"}`
		})
		p := newPlugin(g.srv.Client())
		res, err := p.Submit(context.Background(), &channel.PayRequest{Channel: keyChannel(g.srv.URL, "3"), Order: testOrder(), Method: channel.MethodWeb, Device: channel.DevicePC})
		if err != nil || res.QRCode != "https://qr.example.com/escaped" {
			t.Fatalf("res = %+v err = %v", res, err)
		}
	})
	t.Run("非 JSON 响应", func(t *testing.T) {
		testKeys(t)
		if _, err := parseResponse(&alipayKey.PublicKey, "alipay.trade.query", []byte("<html>502</html>")); !chutil.IsUnknownOutcome(err) {
			t.Fatalf("err = %v", err)
		}
		if _, err := parseResponse(&alipayKey.PublicKey, "alipay.trade.query", []byte(`{"foo":1}`)); !chutil.IsUnknownOutcome(err) {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestTimeoutIsUnknownAndLeaksNothing(t *testing.T) {
	g := newGateway(t)
	g.delay = 300 * time.Millisecond
	client := g.srv.Client()
	client.Timeout = 50 * time.Millisecond
	p := newPlugin(client)
	ch := keyChannel(g.srv.URL)
	res, err := p.Refund(context.Background(), refundReq(ch))
	if err == nil || res != nil {
		t.Fatalf("res = %+v err = %v", res, err)
	}
	var ne *chutil.NetError
	if !errors.As(err, &ne) || !ne.Timeout() {
		t.Fatalf("应为超时错误, got %T %v", err, err)
	}
	var ce *channel.Error
	if errors.As(err, &ce) {
		t.Error("超时不能被当作明确的业务失败")
	}
	for _, secret := range []string{ch.Config["appsecret"][:40], "sign=", "biz_content"} {
		if strings.Contains(err.Error(), secret) {
			t.Errorf("错误信息泄露了敏感内容: %q", secret)
		}
	}

	// context 取消同样归为结果未知。
	p2 := newPlugin(g.srv.Client())
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := p2.Query(ctx, ch, testOrder()); !chutil.IsUnknownOutcome(err) {
		t.Fatalf("err = %v", err)
	}
}

func TestHTTPStatusError(t *testing.T) {
	testKeys(t)
	g := newGateway(t)
	g.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad gateway", http.StatusBadGateway)
	})
	p := newPlugin(g.srv.Client())
	if _, err := p.Refund(context.Background(), refundReq(keyChannel(g.srv.URL))); !chutil.IsUnknownOutcome(err) {
		t.Fatalf("err = %v", err)
	}
}

func TestOversizedResponse(t *testing.T) {
	testKeys(t)
	g := newGateway(t)
	g.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(strings.Repeat("a", chutil.MaxBodySize+10)))
	})
	p := newPlugin(g.srv.Client())
	if _, err := p.Query(context.Background(), keyChannel(g.srv.URL), testOrder()); err == nil || !strings.Contains(err.Error(), "1MB") {
		t.Fatalf("err = %v", err)
	}
}

// ---------------------------------------------------------------- 代付

func transferReq(ch *channel.Channel) *channel.TransferRequest {
	return &channel.TransferRequest{Channel: ch, BizNo: "T2026121110000000001", Type: "alipay",
		Account: "user@example.com", Name: "张三", Amount: 10000, Remark: "结算打款"}
}

func TestTransferRequiresCertMode(t *testing.T) {
	g := newGateway(t)
	p := newPlugin(g.srv.Client())
	ch := keyChannel(g.srv.URL)
	var ce *channel.Error
	if _, err := p.Transfer(context.Background(), transferReq(ch)); !errors.As(err, &ce) || !strings.Contains(ce.Msg, "证书模式") {
		t.Fatalf("Transfer err = %v", err)
	}
	if _, err := p.TransferQuery(context.Background(), transferReq(ch)); !errors.As(err, &ce) || !strings.Contains(ce.Msg, "证书模式") {
		t.Fatalf("TransferQuery err = %v", err)
	}
	if _, err := p.Balance(context.Background(), ch); !errors.As(err, &ce) || !strings.Contains(ce.Msg, "证书模式") {
		t.Fatalf("Balance err = %v", err)
	}
	if len(g.methods()) != 0 {
		t.Error("密钥模式下不应请求上游")
	}
}

func TestTransfer(t *testing.T) {
	cases := []struct {
		name       string
		mutate     func(r *channel.TransferRequest)
		node       string
		wantStatus channel.RefundStatus
		wantMsg    string
		unknown    bool
		wantBizErr string
		check      func(t *testing.T, biz map[string]any)
	}{
		{name: "登录号成功", node: `{"code":"10000","msg":"Success","out_biz_no":"T2026121110000000001","order_id":"O1","pay_fund_order_id":"F1","status":"SUCCESS","trans_date":"2026-12-11 10:00:07"}`,
			wantStatus: channel.StatusSuccess, check: func(t *testing.T, biz map[string]any) {
				payee := biz["payee_info"].(map[string]any)
				if payee["identity_type"] != "ALIPAY_LOGON_ID" || payee["identity"] != "user@example.com" || payee["name"] != "张三" {
					t.Errorf("payee = %v", payee)
				}
				if biz["out_biz_no"] != "T2026121110000000001" || biz["trans_amount"] != "100.00" ||
					biz["product_code"] != "TRANS_ACCOUNT_NO_PWD" || biz["biz_scene"] != "DIRECT_TRANSFER" || biz["remark"] != "结算打款" {
					t.Errorf("biz = %v", biz)
				}
			}},
		{name: "user_id", mutate: func(r *channel.TransferRequest) { r.Account = "2088102100000001"; r.Name = "" },
			node: `{"code":"10000","msg":"Success","order_id":"O1","status":"SUCCESS"}`, wantStatus: channel.StatusSuccess,
			check: func(t *testing.T, biz map[string]any) {
				payee := biz["payee_info"].(map[string]any)
				if payee["identity_type"] != "ALIPAY_USER_ID" {
					t.Errorf("payee = %v", payee)
				}
				if _, ok := payee["name"]; ok {
					t.Error("未提供姓名时不应发送 name")
				}
			}},
		{name: "open_id", mutate: func(r *channel.TransferRequest) { r.Account = "074a1CcTG1LelxKe4xQC0zgNdId0nxi95b5lsNpazWYoCo5" },
			node: `{"code":"10000","msg":"Success","order_id":"O1","status":"SUCCESS"}`, wantStatus: channel.StatusSuccess,
			check: func(t *testing.T, biz map[string]any) {
				if biz["payee_info"].(map[string]any)["identity_type"] != "ALIPAY_OPEN_ID" {
					t.Errorf("payee = %v", biz["payee_info"])
				}
			}},
		{name: "银行卡处理中", mutate: func(r *channel.TransferRequest) { r.Type = "bank"; r.Account = "6222020000000000001" },
			node: `{"code":"10000","msg":"Success","order_id":"O1","status":"DEALING"}`, wantStatus: channel.StatusProcessing,
			check: func(t *testing.T, biz map[string]any) {
				payee := biz["payee_info"].(map[string]any)
				if biz["product_code"] != "TRANS_BANKCARD_NO_PWD" || payee["identity_type"] != "BANKCARD_ACCOUNT" {
					t.Errorf("biz = %v", biz)
				}
			}},
		{name: "余额不足→失败", node: `{"code":"40004","msg":"Business Failed","sub_code":"PAYER_BALANCE_NOT_ENOUGH","sub_msg":"付款方余额不足"}`,
			wantStatus: channel.StatusFailed, wantMsg: "[PAYER_BALANCE_NOT_ENOUGH]付款方余额不足"},
		{name: "系统异常→未知", node: `{"code":"40004","msg":"Business Failed","sub_code":"SYSTEM_ERROR","sub_msg":"系统繁忙"}`, unknown: true},
		{name: "处理中的错误码→未知", node: `{"code":"40004","msg":"Business Failed","sub_code":"REQUEST_PROCESSING","sub_msg":"系统处理中，请稍后再试"}`, unknown: true},
		{name: "没有业务错误码→未知", node: `{"code":"40004","msg":"Business Failed"}`, unknown: true},
		{name: "没有见过的状态→未知", node: `{"code":"10000","msg":"Success","order_id":"O1","status":"AUDITING"}`, unknown: true},
		{name: "银行卡缺姓名", mutate: func(r *channel.TransferRequest) { r.Type = "bank"; r.Name = "" }, wantBizErr: "姓名"},
		{name: "不支持的方式", mutate: func(r *channel.TransferRequest) { r.Type = "wxpay" }, wantBizErr: "不支持"},
		{name: "金额为 0", mutate: func(r *channel.TransferRequest) { r.Amount = 0 }, wantBizErr: "金额"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := newGateway(t)
			g.on("alipay.fund.trans.uni.transfer", func(c gwCall) string { return tc.node })
			p := newPlugin(g.srv.Client())
			req := transferReq(certChannel(g.srv.URL))
			if tc.mutate != nil {
				tc.mutate(req)
			}
			res, err := p.Transfer(context.Background(), req)
			var ce *channel.Error
			switch {
			case tc.wantBizErr != "":
				if !errors.As(err, &ce) || !strings.Contains(ce.Msg, tc.wantBizErr) {
					t.Fatalf("err = %v", err)
				}
				if len(g.methods()) != 0 {
					t.Error("参数错误不应请求上游")
				}
				return
			case tc.unknown:
				if err == nil || errors.As(err, &ce) || res != nil {
					t.Fatalf("res = %+v err = %v", res, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if res.Status != tc.wantStatus || res.Msg != tc.wantMsg {
				t.Fatalf("res = %+v", res)
			}
			c := g.last()
			if c.Form.Get("app_cert_sn") == "" || c.Form.Get("alipay_root_cert_sn") == "" {
				t.Error("证书模式请求必须携带证书序列号")
			}
			if tc.check != nil {
				tc.check(t, c.Biz)
			}
		})
	}
}

func TestTransferQuery(t *testing.T) {
	cases := []struct {
		name    string
		node    string
		want    channel.RefundStatus
		wantMsg string
	}{
		{"成功", `{"code":"10000","msg":"Success","order_id":"O1","pay_fund_order_id":"F1","status":"SUCCESS","pay_date":"2026-12-11 10:00:07"}`, channel.StatusSuccess, ""},
		{"处理中", `{"code":"10000","msg":"Success","status":"DEALING"}`, channel.StatusProcessing, ""},
		{"失败", `{"code":"10000","msg":"Success","status":"FAIL","error_code":"PAYEE_NOT_EXIST","fail_reason":"收款账号不存在"}`, channel.StatusFailed, "[PAYEE_NOT_EXIST]收款账号不存在"},
		{"退票", `{"code":"10000","msg":"Success","status":"REFUND","fail_reason":"银行退票"}`, channel.StatusFailed, "银行退票"},
		{"查无此单→处理中", `{"code":"40004","msg":"Business Failed","sub_code":"ORDER_NOT_EXIST","sub_msg":"转账订单不存在"}`, channel.StatusProcessing, "查无此转账单"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := newGateway(t)
			g.on("alipay.fund.trans.common.query", func(c gwCall) string { return tc.node })
			p := newPlugin(g.srv.Client())
			res, err := p.TransferQuery(context.Background(), transferReq(certChannel(g.srv.URL)))
			if err != nil {
				t.Fatal(err)
			}
			if res.Status != tc.want || !strings.Contains(res.Msg, tc.wantMsg) {
				t.Fatalf("res = %+v", res)
			}
			if g.last().Biz["out_biz_no"] != "T2026121110000000001" {
				t.Errorf("biz = %v", g.last().Biz)
			}
		})
	}
}

// 没有见过的单据状态不能当作失败（失败会把钱退回商户余额）。
func TestTransferQueryUnknownStatus(t *testing.T) {
	g := newGateway(t)
	g.on("alipay.fund.trans.common.query", func(c gwCall) string { return `{"code":"10000","msg":"Success","status":"AUDITING"}` })
	res, err := newPlugin(g.srv.Client()).TransferQuery(context.Background(), transferReq(certChannel(g.srv.URL)))
	if res != nil || !chutil.IsUnknownOutcome(err) {
		t.Fatalf("res = %+v err = %v", res, err)
	}
}

func TestBalance(t *testing.T) {
	g := newGateway(t)
	g.on("alipay.fund.account.query", func(c gwCall) string {
		return `{"code":"10000","msg":"Success","available_amount":"10086.50","freeze_amount":"0.00"}`
	})
	p := newPlugin(g.srv.Client())
	amt, err := p.Balance(context.Background(), certChannel(g.srv.URL))
	if err != nil || amt != 1008650 {
		t.Fatalf("amt = %d err = %v", amt, err)
	}
	if g.last().Biz["alipay_user_id"] != "2088000000000009" {
		t.Errorf("biz = %v", g.last().Biz)
	}
	ch := certChannel(g.srv.URL)
	ch.Config["appmchid"] = ""
	var ce *channel.Error
	if _, err := p.Balance(context.Background(), ch); !errors.As(err, &ce) {
		t.Fatalf("err = %v", err)
	}
}

func TestInfoAndCapabilities(t *testing.T) {
	p := New(channel.Deps{})
	info := p.Info()
	if info.Name != "alipay" || len(info.AppTypes) != 5 {
		t.Fatalf("info = %+v", info)
	}
	keys := map[string]channel.Input{}
	for _, in := range info.Inputs {
		keys[in.Key] = in
	}
	for _, k := range []string{"sign_type", "appid", "appsecret", "appkey", "app_cert", "alipay_cert", "root_cert", "appmchid", "gateway_url"} {
		if _, ok := keys[k]; !ok {
			t.Errorf("缺少参数 %s", k)
		}
	}
	if !keys["appsecret"].Secret || keys["app_cert"].Type != channel.InputTextarea || keys["app_cert"].ShowIf != "sign_type=1" {
		t.Errorf("参数定义不正确: %+v", keys)
	}
	caps := channel.CapsOf(p)
	if !caps.Query || !caps.Refund || !caps.Close || !caps.Transfer || !caps.Complaint || !caps.ProfitShare {
		t.Errorf("caps = %+v", caps)
	}
}

// ---------------------------------------------------------------- 基准

func BenchmarkRSA2Sign(b *testing.B) {
	testKeys(b)
	content := "app_id=2021000000000001&biz_content={\"out_trade_no\":\"2026121110000000001\",\"total_amount\":\"12.30\"}&charset=UTF-8&method=alipay.trade.precreate&sign_type=RSA2&timestamp=2026-12-11 10:00:00&version=1.0"
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := rsa2Sign(appKey, content); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRSA2Verify(b *testing.B) {
	testKeys(b)
	content := []byte("app_id=2021000000000001&out_trade_no=2026121110000000001&total_amount=12.30&trade_status=TRADE_SUCCESS")
	sig, _ := rsa2Sign(alipayKey, string(content))
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if err := rsa2Verify(&alipayKey.PublicKey, content, sig); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkNotifyVerify 衡量一次完整的通知验签（含每次从通道参数解析公钥，插件不缓存密钥）。
func BenchmarkNotifyVerify(b *testing.B) {
	testKeys(b)
	p := newPlugin(http.DefaultClient)
	ch := keyChannel("")
	form := signedNotify(notifyFields())
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := p.Notify(context.Background(), &channel.NotifyRequest{Channel: ch, Form: form}); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkBuildParams 衡量一次下单参数组装 + 加签（含解析私钥）。
func BenchmarkBuildParams(b *testing.B) {
	testKeys(b)
	p := newPlugin(http.DefaultClient)
	ch := keyChannel("", "6")
	req := &channel.PayRequest{Channel: ch, Order: testOrder(), Method: channel.MethodApp, NotifyURL: "https://pay.example.com/n"}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := p.Submit(context.Background(), req); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkCertSN(b *testing.B) {
	testKeys(b)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := rootCertSN(rootPEM); err != nil {
			b.Fatal(err)
		}
	}
}
