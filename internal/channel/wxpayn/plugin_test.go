package wxpayn

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nodeloc/goepay/internal/channel"
	"github.com/nodeloc/goepay/internal/channel/chutil"
)

// ---------------------------------------------------------------- 签名与加解密

func TestSignMessage(t *testing.T) {
	testKeys(t)
	sig, err := signMessage(mchKey, "GET", "/v3/certificates", "1554208460", "593BEC0C930BF1AFEB40B4A08C8FB242", "")
	if err != nil {
		t.Fatal(err)
	}
	// 用测试内独立实现的验签确认签名串格式：各部分以 \n 连接并以 \n 结尾（空请求体也要有结尾换行）。
	if !rawVerify(&mchKey.PublicKey, sig, "GET", "/v3/certificates", "1554208460", "593BEC0C930BF1AFEB40B4A08C8FB242", "") {
		t.Fatal("签名无法被独立实现验证")
	}
	if rawVerify(&mchKey.PublicKey, sig, "GET", "/v3/certificates", "1554208460", "593BEC0C930BF1AFEB40B4A08C8FB242") {
		t.Error("缺少请求体一行时不应验证通过")
	}
	// 反向：独立实现签出的签名能被 verifyMessage 接受，篡改任一部分则拒绝。
	other := rawSign(platKey, "1700000000", "nonce", `{"a":1}`)
	if !verifyMessage(&platKey.PublicKey, other, "1700000000", "nonce", `{"a":1}`) {
		t.Fatal("合法签名应通过")
	}
	for _, parts := range [][]string{
		{"1700000001", "nonce", `{"a":1}`}, {"1700000000", "nonce2", `{"a":1}`}, {"1700000000", "nonce", `{"a":2}`},
	} {
		if verifyMessage(&platKey.PublicKey, other, parts...) {
			t.Errorf("内容被篡改必须失败: %v", parts)
		}
	}
	if verifyMessage(&otherKey.PublicKey, other, "1700000000", "nonce", `{"a":1}`) {
		t.Error("公钥不同必须失败")
	}
	if verifyMessage(&platKey.PublicKey, "not-base64!!", "1700000000", "nonce", `{"a":1}`) {
		t.Error("签名不是 base64 必须失败")
	}
}

func TestAESGCMDecrypt(t *testing.T) {
	ct := gcmSeal(testAPIKey, "abcdefghijkl", "aad", []byte("机密内容"))
	plain, err := aesGCMDecrypt([]byte(testAPIKey), "abcdefghijkl", "aad", ct)
	if err != nil || string(plain) != "机密内容" {
		t.Fatalf("plain = %q, err = %v", plain, err)
	}
	raw, _ := base64.StdEncoding.DecodeString(ct)
	raw[0] ^= 1
	bad := []struct {
		name, key, nonce, aad, ct string
	}{
		{"密文被篡改", testAPIKey, "abcdefghijkl", "aad", base64.StdEncoding.EncodeToString(raw)},
		{"附加数据不同", testAPIKey, "abcdefghijkl", "aad2", ct},
		{"随机串不同", testAPIKey, "abcdefghijkm", "aad", ct},
		{"密钥不同", strings.Repeat("x", 32), "abcdefghijkl", "aad", ct},
		{"随机串长度错误", testAPIKey, "short", "aad", ct},
		{"密文过短", testAPIKey, "abcdefghijkl", "aad", "AAAA"},
		{"密文不是 base64", testAPIKey, "abcdefghijkl", "aad", "***"},
		{"密钥长度错误", "short", "abcdefghijkl", "aad", ct},
	}
	for _, tc := range bad {
		if _, err := aesGCMDecrypt([]byte(tc.key), tc.nonce, tc.aad, tc.ct); err == nil {
			t.Errorf("%s: 应失败", tc.name)
		}
	}
}

func TestOAEPRoundTrip(t *testing.T) {
	testKeys(t)
	enc, err := oaepEncrypt(&platKey.PublicKey, "张三")
	if err != nil {
		t.Fatal(err)
	}
	if got := oaepOpen(t, platKey, enc); got != "张三" {
		t.Errorf("独立解密得到 %q", got)
	}
	if got, err := oaepDecrypt(mchKey, oaepSeal(&mchKey.PublicKey, "13800000000")); err != nil || got != "13800000000" {
		t.Errorf("oaepDecrypt = %q, %v", got, err)
	}
	if _, err := oaepDecrypt(otherKey, enc); err == nil {
		t.Error("私钥不匹配必须失败")
	}
	if _, err := oaepDecrypt(mchKey, "%%%"); err == nil {
		t.Error("非 base64 必须失败")
	}
	if _, err := oaepEncrypt(&platKey.PublicKey, strings.Repeat("长", 200)); err == nil {
		t.Error("超出 OAEP 长度上限必须失败")
	}
}

func TestLoadConfig(t *testing.T) {
	testKeys(t)
	cases := []struct {
		name    string
		mutate  func(m map[string]string)
		wantErr string
	}{
		{"完整", func(m map[string]string) {}, ""},
		{"缺 appid", func(m map[string]string) { m["appid"] = "" }, "APPID"},
		{"缺商户号", func(m map[string]string) { m["appmchid"] = " " }, "商户号"},
		{"缺 APIv3 密钥", func(m map[string]string) { m["apiv3_key"] = "" }, "APIv3密钥不能为空"},
		{"APIv3 密钥长度错误", func(m map[string]string) { m["apiv3_key"] = "tooshort" }, "32 位"},
		{"公钥ID 前缀错误", func(m map[string]string) { m["wechatpay_public_key_id"] = "ABC" }, "PUB_KEY_ID_"},
		{"有公钥ID 无公钥", func(m map[string]string) { m["wechatpay_public_key_id"] = testPubKeyID }, "微信支付公钥不能为空"},
		{"有公钥 无公钥ID", func(m map[string]string) { m["wechatpay_public_key"] = pubPEM(&pubModeKey.PublicKey) }, "公钥ID"},
		{"公钥格式错误", func(m map[string]string) {
			m["wechatpay_public_key_id"], m["wechatpay_public_key"] = testPubKeyID, "garbage"
		}, "格式不正确"},
		{"接口地址非法", func(m map[string]string) { m["api_base"] = "ftp://x" }, "http"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ch := certChannel(t, "")
			tc.mutate(ch.Config)
			c, err := loadConfig(ch)
			if tc.wantErr == "" {
				if err != nil || c.apiBase != defaultAPIBase {
					t.Fatalf("c = %+v err = %v", c, err)
				}
				return
			}
			var ce *channel.Error
			if !errors.As(err, &ce) || !strings.Contains(ce.Msg, tc.wantErr) {
				t.Fatalf("err = %v, want 含 %q", err, tc.wantErr)
			}
		})
	}
	if _, err := loadConfig(nil); err == nil {
		t.Error("nil 通道应失败")
	}
	// 私钥惰性解析：缺失或格式错误在首次签名时才报错，且错误里不含密钥内容。
	for _, tc := range []struct{ key, val, want string }{
		{"mch_private_key", "", "私钥不能为空"},
		{"mch_private_key", "garbage-private-key", "私钥格式不正确"},
		{"mch_serial_no", "", "序列号不能为空"},
	} {
		ch := certChannel(t, "")
		ch.Config[tc.key] = tc.val
		c, err := loadConfig(ch)
		if err != nil {
			t.Fatal(err)
		}
		_, err = c.signer()
		var ce *channel.Error
		if !errors.As(err, &ce) || !strings.Contains(ce.Msg, tc.want) || strings.Contains(err.Error(), "garbage") {
			t.Errorf("%s=%q: err = %v", tc.key, tc.val, err)
		}
	}
}

// ---------------------------------------------------------------- 下单

func TestSubmitMatrix(t *testing.T) {
	mp := &channel.WxAccount{AppID: "wxmp000000000001", AppSecret: "s"}
	cases := []struct {
		name     string
		method   channel.Method
		device   channel.Device
		apps     []string
		mp       *channel.WxAccount
		openid   string
		cashier  string
		wantType channel.ResultType
		wantErr  error
		wantKind string // 期望请求的下单接口（native / jsapi / h5 / app），空表示不请求上游
	}{
		{name: "PC Native", method: channel.MethodWeb, device: channel.DevicePC, apps: []string{"1", "2"}, wantType: channel.ResultQRCode, wantKind: "native"},
		{name: "PC 仅JSAPI+公众号→收银台二维码", method: channel.MethodWeb, device: channel.DevicePC, apps: []string{"2"}, mp: mp, cashier: "https://pay.example.com/pay/submit/1", wantType: channel.ResultQRCode},
		{name: "PC 仅JSAPI 无收银台地址", method: channel.MethodWeb, device: channel.DevicePC, apps: []string{"2"}, mp: mp, wantErr: channel.ErrNotSupported},
		{name: "PC 仅JSAPI 未绑定公众号", method: channel.MethodWeb, device: channel.DevicePC, apps: []string{"2"}, cashier: "https://pay.example.com/pay/submit/1", wantErr: channel.ErrNotSupported},
		{name: "PC 仅H5", method: channel.MethodWeb, device: channel.DevicePC, apps: []string{"3"}, wantErr: channel.ErrNotSupported},
		{name: "手机 H5", method: channel.MethodWeb, device: channel.DeviceMobile, apps: []string{"1", "3"}, wantType: channel.ResultJump, wantKind: "h5"},
		{name: "手机 无H5→Native", method: channel.MethodWeb, device: channel.DeviceMobile, apps: []string{"1", "2"}, wantType: channel.ResultQRCode, wantKind: "native"},
		{name: "支付宝内选微信→Native", method: channel.MethodWeb, device: channel.DeviceAlipay, apps: []string{"1"}, wantType: channel.ResultQRCode, wantKind: "native"},
		{name: "微信内 JSAPI 无 openid", method: channel.MethodWeb, device: channel.DeviceWechat, apps: []string{"1", "2"}, mp: mp, wantErr: channel.ErrNeedOpenID},
		{name: "微信内 JSAPI 有 openid", method: channel.MethodWeb, device: channel.DeviceWechat, apps: []string{"1", "2"}, mp: mp, openid: "oUser1", wantType: channel.ResultJSAPI, wantKind: "jsapi"},
		{name: "微信内 未绑公众号→Native", method: channel.MethodWeb, device: channel.DeviceWechat, apps: []string{"2", "1"}, wantType: channel.ResultQRCode, wantKind: "native"},
		{name: "微信内 仅JSAPI 未绑公众号", method: channel.MethodWeb, device: channel.DeviceWechat, apps: []string{"2"}, wantErr: channel.ErrNeedOpenID},
		{name: "微信内 仅Native", method: channel.MethodWeb, device: channel.DeviceWechat, apps: []string{"1"}, wantType: channel.ResultQRCode, wantKind: "native"},
		{name: "微信内 仅H5", method: channel.MethodWeb, device: channel.DeviceWechat, apps: []string{"3"}, wantErr: channel.ErrNotSupported},
		{name: "未指定方法按 web", method: "", device: "", apps: []string{"1"}, wantType: channel.ResultQRCode, wantKind: "native"},
		{name: "jump H5", method: channel.MethodJump, device: channel.DeviceMobile, apps: []string{"3"}, wantType: channel.ResultJump, wantKind: "h5"},
		{name: "jump 无H5", method: channel.MethodJump, device: channel.DeviceMobile, apps: []string{"1", "2"}, wantErr: channel.ErrNotSupported},
		{name: "jump 微信内", method: channel.MethodJump, device: channel.DeviceWechat, apps: []string{"3"}, wantErr: channel.ErrNotSupported},
		{name: "jsapi", method: channel.MethodJSAPI, device: channel.DeviceWechat, apps: []string{"2"}, openid: "oUser1", wantType: channel.ResultJSAPI, wantKind: "jsapi"},
		{name: "jsapi 无 openid", method: channel.MethodJSAPI, device: channel.DeviceWechat, apps: []string{"2"}, wantErr: channel.ErrNeedOpenID},
		{name: "jsapi 未启用", method: channel.MethodJSAPI, device: channel.DeviceWechat, apps: []string{"1"}, openid: "oUser1", wantErr: channel.ErrNotSupported},
		{name: "app", method: channel.MethodApp, device: channel.DeviceMobile, apps: []string{"5"}, wantType: channel.ResultApp, wantKind: "app"},
		{name: "app 未启用", method: channel.MethodApp, device: channel.DeviceMobile, apps: []string{"1"}, wantErr: channel.ErrNotSupported},
		{name: "scan APIv3 不支持", method: channel.MethodScan, device: channel.DevicePC, apps: []string{"1", "2", "3", "5"}, wantErr: channel.ErrNotSupported},
		{name: "applet 不支持", method: channel.MethodApplet, device: channel.DeviceWechat, apps: []string{"1", "2", "3", "5"}, wantErr: channel.ErrNotSupported},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newPubKeyServer(t)
			for _, kind := range []string{"native", "jsapi", "h5", "app"} {
				s.on("POST /v3/pay/transactions/"+kind, func(c wxCall) (int, any) {
					return 200, map[string]string{
						"code_url":  "weixin://wxpay/bizpayurl?pr=TestCode",
						"prepay_id": "wx201410272009395522657a690389285100",
						"h5_url":    "https://wx.example.com/cgi-bin/mmpayweb-bin/checkmweb?prepay_id=wx1&package=2",
					}
				})
			}
			p := newPlugin(s.srv.Client())
			ch := pubKeyChannel(t, s.srv.URL, tc.apps...)
			ch.WxMP = tc.mp
			res, err := p.Submit(context.Background(), &channel.PayRequest{
				Channel: ch, Order: testOrder(), Method: tc.method, Device: tc.device,
				NotifyURL: testNotify, ReturnURL: "https://pay.example.com/pay/return/2026121110000000001",
				SiteURL: "https://pay.example.com/", SubOpenID: tc.openid, CashierURL: tc.cashier, AuthCode: "134567890123456789",
			})
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				if s.paths() != "" {
					t.Errorf("不应请求上游, got %s", s.paths())
				}
				return
			}
			if err != nil {
				t.Fatalf("Submit: %v", err)
			}
			if res.Type != tc.wantType {
				t.Fatalf("type = %s, want %s", res.Type, tc.wantType)
			}
			if tc.wantKind == "" {
				if s.paths() != "" || res.QRCode != tc.cashier {
					t.Fatalf("应直接返回收银台地址, got %q paths=%s", res.QRCode, s.paths())
				}
				return
			}
			if got, want := s.paths(), "POST /v3/pay/transactions/"+tc.wantKind; got != want {
				t.Errorf("请求 = %s, want %s", got, want)
			}
			switch res.Type {
			case channel.ResultQRCode:
				if res.QRCode != "weixin://wxpay/bizpayurl?pr=TestCode" {
					t.Errorf("二维码 = %q", res.QRCode)
				}
			case channel.ResultJump:
				want := "https://wx.example.com/cgi-bin/mmpayweb-bin/checkmweb?prepay_id=wx1&package=2&redirect_url=" +
					url.QueryEscape("https://pay.example.com/pay/return/2026121110000000001")
				if res.URL != want {
					t.Errorf("跳转地址 = %q", res.URL)
				}
			}
		})
	}
}

func submitNative(t *testing.T, s *wxServer, ch *channel.Channel, mutate func(r *channel.PayRequest)) (*channel.PayResult, error) {
	t.Helper()
	if s.handlers["POST /v3/pay/transactions/native"] == nil {
		s.on("POST /v3/pay/transactions/native", func(c wxCall) (int, any) {
			return 200, map[string]string{"code_url": "weixin://wxpay/bizpayurl?pr=x"}
		})
	}
	req := &channel.PayRequest{Channel: ch, Order: testOrder(), Method: channel.MethodWeb, Device: channel.DevicePC, NotifyURL: testNotify}
	if mutate != nil {
		mutate(req)
	}
	return newPlugin(s.srv.Client()).Submit(context.Background(), req)
}

func TestOrderFields(t *testing.T) {
	s := newPubKeyServer(t)
	_, err := submitNative(t, s, pubKeyChannel(t, s.srv.URL, "1"), func(r *channel.PayRequest) {
		r.Order.Name = strings.Repeat("会员", 40) // 240 字节，超出 127 字节限制
	})
	if err != nil {
		t.Fatal(err)
	}
	c := s.last()
	want := map[string]any{
		"appid": testAppID, "mchid": testMchID, "out_trade_no": "2026121110000000001",
		"notify_url":  testNotify,
		"time_expire": "2026-12-11T10:30:00+08:00", // 订单过期时间，北京时间 RFC 3339
		"description": strings.Repeat("会员", 21),    // 126 字节：不切断 UTF-8 字符
	}
	for k, v := range want {
		if c.Body[k] != v {
			t.Errorf("%s = %v, want %v", k, c.Body[k], v)
		}
	}
	amount, _ := c.Body["amount"].(map[string]any)
	if amount["total"] != float64(1230) || amount["currency"] != "CNY" {
		t.Errorf("amount = %v", amount)
	}
	scene, _ := c.Body["scene_info"].(map[string]any)
	if scene["payer_client_ip"] != "203.0.113.9" {
		t.Errorf("scene_info = %v", scene)
	}
	if _, ok := c.Body["settle_info"]; ok {
		t.Error("未要求分账时不应带 settle_info")
	}
	// 请求头：公钥模式下声明公钥 ID；随机串来自注入的随机源。
	if got := c.Header.Get("Wechatpay-Serial"); got != testPubKeyID {
		t.Errorf("Wechatpay-Serial = %q", got)
	}
	if !strings.Contains(c.Header.Get("Authorization"), `nonce_str="`+strings.Repeat("0", 32)+`"`) {
		t.Errorf("Authorization = %s", c.Header.Get("Authorization"))
	}
	if c.Header.Get("Accept") != "application/json" {
		t.Errorf("Accept = %q", c.Header.Get("Accept"))
	}
}

func TestOrderDefaults(t *testing.T) {
	s := newPubKeyServer(t)
	_, err := submitNative(t, s, pubKeyChannel(t, s.srv.URL, "1"), func(r *channel.PayRequest) {
		r.Order.Name, r.Order.ClientIP = "  ", ""
		r.Order.ExpireAt = time.Time{}
		r.ProfitSharing = true
	})
	if err != nil {
		t.Fatal(err)
	}
	c := s.last()
	if c.Body["description"] != "2026121110000000001" {
		t.Errorf("商品名为空时应以订单号兜底, got %v", c.Body["description"])
	}
	if c.Body["time_expire"] != "2026-12-11T12:00:00+08:00" {
		t.Errorf("未设置过期时间应取 2 小时, got %v", c.Body["time_expire"])
	}
	if scene, _ := c.Body["scene_info"].(map[string]any); scene["payer_client_ip"] != "127.0.0.1" {
		t.Errorf("scene_info = %v", c.Body["scene_info"])
	}
	// 订单后续要分账：必须让微信冻结资金。
	settle, _ := c.Body["settle_info"].(map[string]any)
	if settle["profit_sharing"] != true {
		t.Errorf("settle_info = %v", c.Body["settle_info"])
	}
	// 过期时间太近时至少留 5 分钟。
	if _, err := submitNative(t, s, pubKeyChannel(t, s.srv.URL, "1"), func(r *channel.PayRequest) {
		r.Order.ExpireAt = fixedNow.Add(time.Minute)
	}); err != nil {
		t.Fatal(err)
	}
	if got := s.last().Body["time_expire"]; got != "2026-12-11T10:05:00+08:00" {
		t.Errorf("time_expire = %v", got)
	}
}

func TestJSAPIParams(t *testing.T) {
	s := newPubKeyServer(t)
	s.on("POST /v3/pay/transactions/jsapi", func(c wxCall) (int, any) {
		return 200, map[string]string{"prepay_id": "wx2612111000000000prepay"}
	})
	p := newPlugin(s.srv.Client())
	cases := []struct {
		name      string
		mutate    func(r *channel.PayRequest)
		wantAppID string
	}{
		{"通道绑定的公众号", func(r *channel.PayRequest) {}, "wxmp000000000001"},
		{"小程序", func(r *channel.PayRequest) { r.IsApplet = true }, "wxmini00000000001"},
		{"商户自带 appid", func(r *channel.PayRequest) { r.SubAppID = "wxsub00000000001" }, "wxsub00000000001"},
		{"未绑定时用通道 appid", func(r *channel.PayRequest) { r.Channel.WxMP = nil }, testAppID},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ch := pubKeyChannel(t, s.srv.URL, "2")
			ch.WxMP = &channel.WxAccount{AppID: "wxmp000000000001"}
			ch.WxMini = &channel.WxAccount{AppID: "wxmini00000000001"}
			req := &channel.PayRequest{Channel: ch, Order: testOrder(), Method: channel.MethodJSAPI, SubOpenID: "oUser1", NotifyURL: testNotify}
			tc.mutate(req)
			res, err := p.Submit(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			c := s.last()
			payer, _ := c.Body["payer"].(map[string]any)
			if c.Body["appid"] != tc.wantAppID || payer["openid"] != "oUser1" {
				t.Errorf("下单 appid = %v payer = %v", c.Body["appid"], payer)
			}
			d, ok := res.Data.(map[string]string)
			if !ok {
				t.Fatalf("Data 类型 = %T", res.Data)
			}
			if d["appId"] != tc.wantAppID || d["package"] != "prepay_id=wx2612111000000000prepay" || d["signType"] != "RSA" ||
				d["timeStamp"] != strconv.FormatInt(fixedNow.Unix(), 10) || len(d["nonceStr"]) != 32 {
				t.Errorf("调起参数 = %v", d)
			}
			// paySign 用商户公钥独立验证：签名串为 appId、timeStamp、nonceStr、package 四行。
			if !rawVerify(&mchKey.PublicKey, d["paySign"], d["appId"], d["timeStamp"], d["nonceStr"], d["package"]) {
				t.Error("paySign 验证失败")
			}
		})
	}
}

func TestAppParams(t *testing.T) {
	s := newPubKeyServer(t)
	s.on("POST /v3/pay/transactions/app", func(c wxCall) (int, any) {
		return 200, map[string]string{"prepay_id": "wx2612111000000000prepay"}
	})
	p := newPlugin(s.srv.Client())
	res, err := p.Submit(context.Background(), &channel.PayRequest{
		Channel: pubKeyChannel(t, s.srv.URL, "5"), Order: testOrder(), Method: channel.MethodApp, NotifyURL: testNotify,
	})
	if err != nil {
		t.Fatal(err)
	}
	d := res.Data.(map[string]string)
	if d["appid"] != testAppID || d["partnerid"] != testMchID || d["prepayid"] != "wx2612111000000000prepay" || d["package"] != "Sign=WXPay" {
		t.Errorf("调起参数 = %v", d)
	}
	// sign 的签名串为 appid、timestamp、noncestr、prepayid 四行。
	if !rawVerify(&mchKey.PublicKey, d["sign"], d["appid"], d["timestamp"], d["noncestr"], d["prepayid"]) {
		t.Error("sign 验证失败")
	}
}

func TestH5Fields(t *testing.T) {
	s := newPubKeyServer(t)
	s.on("POST /v3/pay/transactions/h5", func(c wxCall) (int, any) {
		return 200, map[string]string{"h5_url": "https://wx.example.com/checkmweb"}
	})
	p := newPlugin(s.srv.Client())
	res, err := p.Submit(context.Background(), &channel.PayRequest{
		Channel: pubKeyChannel(t, s.srv.URL, "3"), Order: testOrder(), Method: channel.MethodJump, Device: channel.DeviceMobile,
		NotifyURL: testNotify, ReturnURL: "https://pay.example.com/r?a=1", SiteURL: "https://pay.example.com/",
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := "https://wx.example.com/checkmweb?redirect_url=" + url.QueryEscape("https://pay.example.com/r?a=1"); res.URL != want {
		t.Errorf("URL = %q", res.URL)
	}
	scene, _ := s.last().Body["scene_info"].(map[string]any)
	h5, _ := scene["h5_info"].(map[string]any)
	if h5["type"] != "Wap" || h5["app_name"] != "pay.example.com" || h5["app_url"] != "https://pay.example.com/" {
		t.Errorf("h5_info = %v", h5)
	}
}

func TestSubmitErrors(t *testing.T) {
	cases := []struct {
		name     string
		status   int
		body     any
		wantCode string
		wantMsg  string
		unknown  bool
	}{
		{"参数错误", 400, `{"code":"PARAM_ERROR","message":"参数错误"}`, "PARAM_ERROR", "微信支付下单失败：参数错误", false},
		{"签名错误", 401, `{"code":"SIGN_ERROR","message":"签名错误"}`, "SIGN_ERROR", "签名错误", false},
		{"未返回二维码", 200, `{}`, "", "未返回二维码", false},
		{"系统错误", 500, `{"code":"SYSTEM_ERROR","message":"系统错误"}`, "SYSTEM_ERROR", "系统错误", false},
		{"网关 502", 502, `<html>bad gateway</html>`, "", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newPubKeyServer(t)
			s.on("POST /v3/pay/transactions/native", func(c wxCall) (int, any) { return tc.status, tc.body })
			_, err := submitNative(t, s, pubKeyChannel(t, s.srv.URL, "1"), nil)
			var ce *channel.Error
			if tc.unknown {
				if !chutil.IsUnknownOutcome(err) || errors.As(err, &ce) {
					t.Fatalf("err = %v", err)
				}
				return
			}
			if !errors.As(err, &ce) || ce.Code != tc.wantCode || !strings.Contains(ce.Msg, tc.wantMsg) {
				t.Fatalf("err = %#v", err)
			}
		})
	}
	// 请求不完整。
	p := newPlugin(http.DefaultClient)
	if _, err := p.Submit(context.Background(), nil); err == nil {
		t.Error("nil 请求应失败")
	}
	if _, err := p.Submit(context.Background(), &channel.PayRequest{Channel: certChannel(t, "")}); err == nil {
		t.Error("缺少订单应失败")
	}
}

// ---------------------------------------------------------------- 应答验签

func TestResponseVerification(t *testing.T) {
	cases := []struct {
		name    string
		setup   func(s *wxServer)
		wantErr string // 空表示应成功
	}{
		{"合法应答", func(s *wxServer) {}, ""},
		{"时间戳偏差 4 分钟内可接受", func(s *wxServer) { s.tsOffset = 4 * time.Minute }, ""},
		{"签名与内容不符", func(s *wxServer) { s.badSign = true }, "签名校验失败"},
		{"缺少签名头", func(s *wxServer) { s.noSign = true }, "缺少签名头"},
		{"时间戳过旧", func(s *wxServer) { s.tsOffset = -6 * time.Minute }, "5 分钟"},
		{"时间戳超前", func(s *wxServer) { s.tsOffset = 6 * time.Minute }, "5 分钟"},
		{"伪造者的密钥", func(s *wxServer) { s.signKey = otherKey }, "签名校验失败"},
		{"公钥ID 不一致", func(s *wxServer) { s.signSerial = "PUB_KEY_ID_0199999999999999999999999999999999" }, "公钥ID与通道配置不一致"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newPubKeyServer(t)
			tc.setup(s)
			res, err := submitNative(t, s, pubKeyChannel(t, s.srv.URL, "1"), nil)
			if tc.wantErr == "" {
				if err != nil || res.QRCode == "" {
					t.Fatalf("res = %+v err = %v", res, err)
				}
				return
			}
			// 请求已发出而应答不可信：必须归为结果未知，而不是业务失败。
			var ce *channel.Error
			if !chutil.IsUnknownOutcome(err) || errors.As(err, &ce) || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want 未知结果且含 %q", err, tc.wantErr)
			}
		})
	}
}

// ---------------------------------------------------------------- 平台证书模式

func TestPlatformCertDownloadAndCache(t *testing.T) {
	s := newWxServer(t)
	p := newPlugin(s.srv.Client())
	ch := certChannel(t, s.srv.URL, "1")
	s.on("POST /v3/pay/transactions/native", func(c wxCall) (int, any) {
		return 200, map[string]string{"code_url": "weixin://wxpay/bizpayurl?pr=x"}
	})
	req := &channel.PayRequest{Channel: ch, Order: testOrder(), Method: channel.MethodWeb, Device: channel.DevicePC, NotifyURL: testNotify}
	for i := 0; i < 3; i++ {
		if _, err := p.Submit(context.Background(), req); err != nil {
			t.Fatal(err)
		}
	}
	if n := s.count("GET /v3/certificates"); n != 1 {
		t.Errorf("平台证书应只下载一次, got %d", n)
	}
	// 证书模式的普通请求不带 Wechatpay-Serial（只有含加密字段时才带）。
	if got := s.last().Header.Get("Wechatpay-Serial"); got != "" {
		t.Errorf("Wechatpay-Serial = %q", got)
	}
	// 回调同样使用缓存里的平台证书验签，不再下载。
	res, err := p.Notify(context.Background(), signedNotify(t, ch, paidTransaction(), notifyOpt{}))
	if err != nil || res.Paid == nil {
		t.Fatalf("res = %+v err = %v", res, err)
	}
	if n := s.count("GET /v3/certificates"); n != 1 {
		t.Errorf("回调验签不应再次下载, got %d", n)
	}
}

func TestPlatformCertConcurrentDownload(t *testing.T) {
	s := newWxServer(t)
	p := newPlugin(s.srv.Client())
	ch := certChannel(t, s.srv.URL)
	var wg sync.WaitGroup
	errs := make(chan error, 20)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := p.Notify(context.Background(), signedNotify(t, ch, paidTransaction(), notifyOpt{}))
			if err == nil && res.Paid == nil {
				err = errors.New("未解析出支付结果")
			}
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if n := s.count("GET /v3/certificates"); n != 1 {
		t.Errorf("并发回调应只触发一次下载, got %d", n)
	}
}

func TestPlatformCertRefresh(t *testing.T) {
	s := newWxServer(t)
	clk := &clock{now: fixedNow}
	s.now = clk.Now
	p := newPlugin(s.srv.Client())
	p.deps.Now = clk.Now
	ch := certChannel(t, s.srv.URL)
	notify := func(o notifyOpt) error {
		o.ts = clk.Now()
		_, err := p.Notify(context.Background(), signedNotify(t, ch, paidTransaction(), o))
		return err
	}
	if err := notify(notifyOpt{}); err != nil {
		t.Fatal(err)
	}
	// 微信轮换出一张新证书：缓存里没有它的序列号。
	newSerial := "6257F09EFDC096DE15EBE81A47057A7200000002"
	newCert := makeCert(otherKey, newSerial, fixedNow.Add(-time.Hour), fixedNow.Add(24*time.Hour*365))
	s.certs = append(s.certs, certItem{newSerial, newCert})
	// 刚下载过（1 分钟内）：未知序列号直接拒绝，不重复请求上游——伪造的回调无法借此放大请求。
	if err := notify(notifyOpt{key: otherKey, serial: newSerial}); err == nil || !strings.Contains(err.Error(), "没有该序列号") {
		t.Fatalf("err = %v", err)
	}
	if n := s.count("GET /v3/certificates"); n != 1 {
		t.Fatalf("下载次数 = %d", n)
	}
	// 一分钟后再遇到未知序列号：重新下载并通过。
	clk.add(61 * time.Second)
	if err := notify(notifyOpt{key: otherKey, serial: newSerial}); err != nil {
		t.Fatal(err)
	}
	if n := s.count("GET /v3/certificates"); n != 2 {
		t.Fatalf("下载次数 = %d", n)
	}
	// 缓存超过一小时后整体过期，即使序列号已知也重新下载。
	clk.add(61 * time.Minute)
	if err := notify(notifyOpt{}); err != nil {
		t.Fatal(err)
	}
	if n := s.count("GET /v3/certificates"); n != 3 {
		t.Fatalf("下载次数 = %d", n)
	}
	// 序列号大小写、前导 0 的差异不影响匹配。
	if err := notify(notifyOpt{serial: "00" + strings.ToLower(platSerial)}); err != nil {
		t.Fatal(err)
	}
}

// 下载失败后要间隔一段时间再试；换了密钥则立即重试。
func TestPlatformCertBackoffAfterFailure(t *testing.T) {
	s := newWxServer(t)
	clk := &clock{now: fixedNow}
	s.now = clk.Now
	s.noSign = true
	p := newPlugin(s.srv.Client())
	p.deps.Now = clk.Now
	ch := certChannel(t, s.srv.URL)
	notify := func(ch *channel.Channel) error {
		_, err := p.Notify(context.Background(), signedNotify(t, ch, paidTransaction(), notifyOpt{ts: clk.Now()}))
		return err
	}
	var first error
	for i := 0; i < 5; i++ {
		err := notify(ch)
		if err == nil {
			t.Fatal("应失败")
		}
		if first == nil {
			first = err
		} else if err.Error() != first.Error() {
			t.Fatalf("等待期内应返回同样的原因：%v / %v", err, first)
		}
	}
	if n := s.count("GET /v3/certificates"); n != 1 {
		t.Fatalf("失败后一分钟内不应重复下载, got %d", n)
	}
	// 改过凭证：不必等待
	changed := certChannel(t, s.srv.URL)
	changed.Config["apiv3_key"] = strings.Repeat("k", 32)
	_ = notify(changed)
	if n := s.count("GET /v3/certificates"); n != 2 {
		t.Fatalf("换了凭证应立即重试, got %d", n)
	}
	// 过了间隔、上游恢复：重新下载并通过
	s.noSign = false
	clk.add(61 * time.Second)
	if err := notify(ch); err != nil {
		t.Fatal(err)
	}
	if n := s.count("GET /v3/certificates"); n != 3 {
		t.Fatalf("下载次数 = %d", n)
	}
}

func TestPlatformCertFailures(t *testing.T) {
	cases := []struct {
		name    string
		setup   func(s *wxServer)
		wantErr string
	}{
		{"APIv3 密钥不对→解密失败", func(s *wxServer) { s.certAPIKey = strings.Repeat("k", 32) }, "解密失败"},
		{"证书列表被伪造者签名", func(s *wxServer) { s.signKey = otherKey }, "证书列表验签失败"},
		{"证书列表签名与内容不符", func(s *wxServer) { s.badSign = true }, "证书列表验签失败"},
		{"证书列表未签名", func(s *wxServer) { s.noSign = true }, "证书列表验签失败"},
		{"序列号与证书内容不一致", func(s *wxServer) { s.certs = []certItem{{"ABCDEF", platCertPEM}} }, "与证书内容不一致"},
		{"证书已过期", func(s *wxServer) {
			s.certs = []certItem{{platSerial, makeCert(platKey, platSerial, fixedNow.Add(-48*time.Hour), fixedNow.Add(-time.Hour))}}
		}, "未返回可用"},
		{"列表为空", func(s *wxServer) { s.certs = nil }, "未返回可用"},
		{"接口报错", func(s *wxServer) {
			s.on("GET /v3/certificates", func(c wxCall) (int, any) { return 403, `{"code":"NO_AUTH","message":"商户无权限"}` })
		}, "NO_AUTH"},
		{"内容不是证书", func(s *wxServer) { s.certs = []certItem{{platSerial, "not a pem"}} }, "格式不正确"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newWxServer(t)
			tc.setup(s)
			p := newPlugin(s.srv.Client())
			ch := certChannel(t, s.srv.URL)
			res, err := p.Notify(context.Background(), signedNotify(t, ch, paidTransaction(), notifyOpt{}))
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want 含 %q", err, tc.wantErr)
			}
			if res == nil || res.Paid != nil || res.Ack.Status < 400 {
				t.Fatalf("验签失败时必须返回失败应答, got %+v", res)
			}
			// 回归（安全审查 L7）：内部原因只在 error 里（记日志），不能写进给调用方的应答
			if body := string(res.Ack.Body); strings.Contains(body, tc.wantErr) || !strings.Contains(body, "验签失败") {
				t.Errorf("应答不应包含内部错误：%s", body)
			}
			if strings.Contains(err.Error(), testAPIKey) {
				t.Error("错误信息泄露了 APIv3 密钥")
			}
		})
	}
}

func TestPublicKeyModeFallsBackToPlatformCert(t *testing.T) {
	// 从平台证书切换到微信支付公钥的过渡期：通道已配置公钥，但微信仍用平台证书签名。
	s := newWxServer(t) // 以平台证书签名应答
	res, err := submitNative(t, s, pubKeyChannel(t, s.srv.URL, "1"), nil)
	if err != nil || res.QRCode == "" {
		t.Fatalf("res = %+v err = %v", res, err)
	}
	if n := s.count("GET /v3/certificates"); n != 1 {
		t.Errorf("应下载平台证书完成验签, got %d", n)
	}
}

func TestCertModeRejectsPublicKeySignature(t *testing.T) {
	s := newPubKeyServer(t) // 微信用公钥签名，但通道没有配置公钥
	_, err := submitNative(t, s, certChannel(t, s.srv.URL, "1"), nil)
	if !chutil.IsUnknownOutcome(err) || !strings.Contains(err.Error(), "填写微信支付公钥") {
		t.Fatalf("err = %v", err)
	}
	if n := s.count("GET /v3/certificates"); n != 0 {
		t.Errorf("公钥ID 不应触发平台证书下载, got %d", n)
	}
}

// ---------------------------------------------------------------- 回调

func TestNotify(t *testing.T) {
	with := func(kv ...any) map[string]any {
		m := paidTransaction()
		for i := 0; i+1 < len(kv); i += 2 {
			if kv[i+1] == nil {
				delete(m, kv[i].(string))
			} else {
				m[kv[i].(string)] = kv[i+1]
			}
		}
		return m
	}
	pubOpt := func(o notifyOpt) notifyOpt {
		if o.key == nil {
			o.key = pubModeKey
		}
		if o.serial == "" {
			o.serial = testPubKeyID
		}
		return o
	}
	cases := []struct {
		name     string
		resource map[string]any
		opt      notifyOpt
		mutate   func(r *channel.NotifyRequest)
		wantPaid bool
		wantErr  string
		wantAck  int
	}{
		{name: "支付成功", resource: paidTransaction(), wantPaid: true, wantAck: 200},
		{name: "时间戳 4 分钟前仍可接受", resource: paidTransaction(), opt: notifyOpt{ts: fixedNow.Add(-4 * time.Minute)}, wantPaid: true, wantAck: 200},
		{name: "交易已关闭：只应答", resource: with("trade_state", "CLOSED"), wantAck: 200},
		{name: "未支付：只应答", resource: with("trade_state", "NOTPAY", "transaction_id", nil), wantAck: 200},
		{name: "其它类型的通知：只应答", resource: map[string]any{"out_refund_no": "R1", "refund_status": "SUCCESS"}, opt: notifyOpt{originalType: "refund"}, wantAck: 200},
		{name: "商户自带 appid 仍接受", resource: with("appid", "wxsub00000000001"), wantPaid: true, wantAck: 200},
		{name: "报文被篡改", resource: paidTransaction(), mutate: func(r *channel.NotifyRequest) {
			r.Body = []byte(strings.Replace(string(r.Body), "TRANSACTION.SUCCESS", "TRANSACTION.SUCCESS ", 1))
		}, wantErr: "签名校验失败", wantAck: 401},
		{name: "伪造者签名", resource: paidTransaction(), opt: notifyOpt{key: otherKey}, wantErr: "签名校验失败", wantAck: 401},
		{name: "签名不是 base64", resource: paidTransaction(), mutate: func(r *channel.NotifyRequest) {
			r.Header.Set("Wechatpay-Signature", "WECHATPAY/SIGNTEST/abcdef")
		}, wantErr: "签名校验失败", wantAck: 401},
		{name: "时间戳过旧（重放）", resource: paidTransaction(), opt: notifyOpt{ts: fixedNow.Add(-6 * time.Minute)}, wantErr: "5 分钟", wantAck: 401},
		{name: "时间戳超前", resource: paidTransaction(), opt: notifyOpt{ts: fixedNow.Add(6 * time.Minute)}, wantErr: "5 分钟", wantAck: 401},
		{name: "时间戳不是数字", resource: paidTransaction(), mutate: func(r *channel.NotifyRequest) {
			r.Header.Set("Wechatpay-Timestamp", "abc")
		}, wantErr: "时间戳格式", wantAck: 401},
		{name: "缺少签名头", resource: paidTransaction(), mutate: func(r *channel.NotifyRequest) {
			r.Header.Del("Wechatpay-Signature")
		}, wantErr: "缺少签名头", wantAck: 401},
		{name: "公钥ID 不一致", resource: paidTransaction(), opt: notifyOpt{serial: "PUB_KEY_ID_0199999999999999999999999999999999"}, wantErr: "公钥ID", wantAck: 401},
		{name: "resource 用别的密钥加密", resource: paidTransaction(), opt: notifyOpt{apiKey: strings.Repeat("k", 32)}, wantErr: "解密失败", wantAck: 400},
		{name: "不支持的加密算法", resource: paidTransaction(), opt: notifyOpt{algorithm: "AES-128-CBC"}, wantErr: "加密算法", wantAck: 400},
		{name: "商户号不一致", resource: with("mchid", "1900000002"), wantErr: "商户号", wantAck: 400},
		{name: "缺少商户订单号", resource: with("out_trade_no", nil), wantErr: "商户订单号", wantAck: 400},
		{name: "成功但缺少微信订单号", resource: with("transaction_id", nil), wantErr: "不完整", wantAck: 400},
		{name: "成功但缺少金额", resource: with("amount", nil), wantErr: "金额", wantAck: 400},
		{name: "金额为负", resource: with("amount", map[string]any{"total": -1}), wantErr: "金额", wantAck: 400},
		{name: "报文为空", resource: paidTransaction(), mutate: func(r *channel.NotifyRequest) { r.Body = nil }, wantErr: "为空或过大", wantAck: 400},
		{name: "报文过大", resource: paidTransaction(), mutate: func(r *channel.NotifyRequest) {
			r.Body = []byte(strings.Repeat("x", maxNotifySize+1))
		}, wantErr: "为空或过大", wantAck: 400},
	}
	p := newPlugin(http.DefaultClient) // 公钥模式验签不需要任何出站请求
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ch := pubKeyChannel(t, "https://wxpay.example.com")
			ch.Config["mch_private_key"] = "" // 公钥模式下接收回调不需要商户私钥
			req := signedNotify(t, ch, tc.resource, pubOpt(tc.opt))
			if tc.mutate != nil {
				tc.mutate(req)
			}
			res, err := p.Notify(context.Background(), req)
			if res == nil || res.Ack.Status != tc.wantAck || res.Ack.ContentType == "" {
				t.Fatalf("res = %+v err = %v", res, err)
			}
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want 含 %q", err, tc.wantErr)
				}
				if res.Paid != nil || !strings.Contains(string(res.Ack.Body), `"FAIL"`) {
					t.Fatalf("失败时不得返回支付结果, res = %+v body = %s", res, res.Ack.Body)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(res.Ack.Body), `"SUCCESS"`) {
				t.Errorf("ack = %s", res.Ack.Body)
			}
			if (res.Paid != nil) != tc.wantPaid {
				t.Fatalf("paid = %+v", res.Paid)
			}
			if !tc.wantPaid {
				return
			}
			want := time.Date(2026, 12, 11, 2, 0, 5, 0, time.UTC)
			if res.TradeNo != "2026121110000000001" || res.Paid.APITradeNo != "4200000000202612110000000001" ||
				res.Paid.Buyer != "oTestOpenid0000000000000001" || res.Paid.Amount != 1230 || !res.Paid.PaidAt.Equal(want) {
				t.Errorf("res = %+v paid = %+v", res, res.Paid)
			}
		})
	}
	if res, err := p.Notify(context.Background(), nil); err == nil || res == nil || res.Ack.Status != 400 {
		t.Errorf("nil 请求: res = %+v err = %v", res, err)
	}
	bad := signedNotify(t, pubKeyChannel(t, ""), paidTransaction(), pubOpt(notifyOpt{}))
	bad.Channel.Config["apiv3_key"] = ""
	if res, err := p.Notify(context.Background(), bad); err == nil || res.Ack.Status != 500 {
		t.Errorf("配置错误: res = %+v err = %v", res, err)
	}
}
